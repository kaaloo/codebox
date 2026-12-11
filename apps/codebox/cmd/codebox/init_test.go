package main

import (
	"bufio"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
)

// stubCatalogueCheck replaces the catalogue validator for one test. The real
// one needs an OpenAI-compatible credential and a reachable (or cached)
// catalogue, so a test that exercises it fails on a machine that has those —
// which is exactly how this seam came to exist.
func stubCatalogueCheck(t *testing.T, fn func(root, model string) (string, error)) {
	t.Helper()
	orig := catalogueModelWarningFn
	catalogueModelWarningFn = fn
	t.Cleanup(func() { catalogueModelWarningFn = orig })
}

func stubProjectSkills(t *testing.T) {
	t.Helper()
	original := projectSkillCatalogueFn
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) {
		return []codebox.ProjectSkill{{ID: "official/example", Name: "example", Description: "fixture"}}, nil
	}
	t.Cleanup(func() { projectSkillCatalogueFn = original })
}

func stubInitSkillResolver(t *testing.T) {
	t.Helper()
	originalResolve, originalVerify := resolveInitProjectSkillsFn, verifyInitProjectSkillsFn
	resolveInitProjectSkillsFn = func(_ context.Context, ids []string) ([]codebox.ProjectSkill, map[string]codebox.SkillLock, error) {
		entries := make([]codebox.ProjectSkill, 0, len(ids))
		locks := make(map[string]codebox.SkillLock, len(ids))
		for _, id := range ids {
			entries = append(entries, codebox.ProjectSkill{ID: id, Name: strings.TrimPrefix(id, "official/")})
			locks[id] = codebox.SkillLock{
				Repository: "https://github.com/etalab-ia/skills.git",
				Revision:   strings.Repeat("a", 40),
				SHA256:     strings.Repeat("b", 64),
			}
		}
		return entries, locks, nil
	}
	verifyInitProjectSkillsFn = func([]string, map[string]codebox.SkillLock) error { return nil }
	t.Cleanup(func() {
		resolveInitProjectSkillsFn, verifyInitProjectSkillsFn = originalResolve, originalVerify
	})
}

func TestPrintInitIntroShowsProjectAndSteps(t *testing.T) {
	root := filepath.Join(t.TempDir(), "qa-codebox-scratch")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if !printInitIntro(root, bufio.NewReader(strings.NewReader("\n"))) {
			t.Fatal("empty Enter line should start init")
		}
	})
	for _, want := range []string{
		"Project configuration: qa-codebox-scratch",
		"Folder: " + root,
		"Microsandbox (recommended) works on a filtered copy",
		"your .env files",
		"Other sandbox types",
		"advanced settings.",
		"1. Agent",
		"2. Sandbox",
		"3. Skills (optional)",
		"4. MCP (optional)",
		"5. GitHub (optional)",
		"The configuration is saved at the end of these steps",
		"Press Enter to begin, or Ctrl+C to quit.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("intro is missing %q; output:\n%s", want, out)
		}
	}
	if strings.Contains(out, "git-ignored files are never copied") {
		t.Fatalf("intro overstates workspace filtering for mounted runtimes: %s", out)
	}
}

func TestInitInteractiveUsesDisplayedDirectoryWithoutPrompting(t *testing.T) {
	got := initOptionsWithDisplayedRoot(initOptions{Set: map[string]bool{}})
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got.Root != cwd || !got.Set["root"] {
		t.Fatalf("interactive root = %q, root supplied = %v; want %q and true", got.Root, got.Set["root"], cwd)
	}

	root := t.TempDir()
	got = initOptionsWithDisplayedRoot(initOptions{Root: root, Set: map[string]bool{}})
	if got.Root != root || !got.Set["root"] {
		t.Fatalf("explicit root = %q, root supplied = %v; want %q and true", got.Root, got.Set["root"], root)
	}
}

func TestPrintInitIntroEOFStopsBeforeInit(t *testing.T) {
	out := captureStdout(t, func() {
		if printInitIntro(t.TempDir(), bufio.NewReader(strings.NewReader(""))) {
			t.Fatal("EOF must cancel init")
		}
	})
	if !strings.Contains(out, "The configuration is saved at the end of these steps") {
		t.Fatalf("intro was not shown before cancellation: %q", out)
	}
}

func TestInitSetupOfferRunsSetupBeforeContinuing(t *testing.T) {
	originalCheck, originalSetup := initProviderCredentialCheckFn, runInitSetupFn
	initProviderCredentialCheckFn = func() error { return codebox.ErrCredentialNotFound }
	setupCalled := false
	runInitSetupFn = func(bool) (int, error) {
		setupCalled = true
		return 0, nil
	}
	t.Cleanup(func() {
		initProviderCredentialCheckFn, runInitSetupFn = originalCheck, originalSetup
	})

	out := captureStdout(t, func() {
		proceed, code, err := ensureInitSetup(bufio.NewReader(strings.NewReader("\n")))
		if !proceed || code != 0 || err != nil {
			t.Fatalf("ensureInitSetup = %v, %d, %v", proceed, code, err)
		}
	})
	if !setupCalled {
		t.Fatal("missing global configuration must run setup before the project wizard")
	}
	if !strings.Contains(out, "Run 'codebox setup' first? [Y/n]") || strings.Contains(out, "[O/n]") {
		t.Fatalf("setup offer must use English [Y/n] prompt by default, got: %q", out)
	}
}

func TestInitSetupOfferCanBeDeclinedWithoutError(t *testing.T) {
	originalCheck, originalSetup := initProviderCredentialCheckFn, runInitSetupFn
	initProviderCredentialCheckFn = func() error { return codebox.ErrCredentialNotFound }
	runInitSetupFn = func(bool) (int, error) {
		t.Fatal("declining must not launch setup")
		return 1, nil
	}
	t.Cleanup(func() {
		initProviderCredentialCheckFn, runInitSetupFn = originalCheck, originalSetup
	})

	out := captureStdout(t, func() {
		proceed, code, err := ensureInitSetup(bufio.NewReader(strings.NewReader("n\n")))
		if proceed || code != 0 || err != nil {
			t.Fatalf("declined setup = %v, %d, %v; want clean stop", proceed, code, err)
		}
	})
	if !strings.Contains(out, "You can run 'codebox setup'") {
		t.Fatalf("decline guidance missing: %q", out)
	}
}

func TestInitSetupCheckUsesDefaultOpenAICompatibleCredentialNotNamedReferences(t *testing.T) {
	_, settingsPath := setupTestEnv(t)
	root := t.TempDir()
	if err := os.MkdirAll(codebox.ProjectStateDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{CredentialRef: "missing-project-ref"}); err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{CredentialRef: "missing-user-ref"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "test-openai-key")
	t.Chdir(root)

	for _, tc := range []struct {
		name string
		ref  string
	}{
		{name: "environment named reference", ref: "missing-env-ref"},
		{name: "user settings named reference", ref: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CODEBOX_CREDENTIAL_REF", tc.ref)
			needed, err := initSetupNeeded()
			if err != nil || needed {
				t.Fatalf("setup needed = %v, err = %v; usable default OpenAI-compatible key should mean setup is complete", needed, err)
			}
		})
	}
}

func TestInitCmdRejectsInvalidOptionsBeforeOfferingSetup(t *testing.T) {
	originalTTY, originalStdoutTTY := initTTYFn, initStdoutTTYFn
	originalCredentialCheck := initProviderCredentialCheckFn
	initTTYFn = func() bool { return true }
	initStdoutTTYFn = func() bool { return true }
	setupCheckCalled := false
	initProviderCredentialCheckFn = func() error {
		setupCheckCalled = true
		return codebox.ErrCredentialNotFound
	}
	t.Cleanup(func() {
		initTTYFn, initStdoutTTYFn = originalTTY, originalStdoutTTY
		initProviderCredentialCheckFn = originalCredentialCheck
	})

	code, err := initCmd([]string{"--runtime", "unknown"})
	if code != 2 || err == nil || !strings.Contains(err.Error(), "--runtime microsandbox") {
		t.Fatalf("initCmd invalid runtime = %d, %v; want validation error before interaction", code, err)
	}
	if setupCheckCalled {
		t.Fatal("invalid options must be rejected before the global setup offer")
	}
}

// stubWizardHuh forces the line-based wizard path. The scripted tests drive
// initRun with tty=true and a string reader; the seam's production probe
// would be false there (stdout is a pipe), but pinning it keeps the tests
// independent of what the test binary's streams happen to be.
func stubWizardHuh(t *testing.T) {
	orig := wizardHuhFn
	wizardHuhFn = func() bool { return false }
	t.Cleanup(func() { wizardHuhFn = orig })
}

func stubCombinedFirstRunLegacy(t *testing.T) {
	t.Helper()
	original := combinedFirstRunFn
	combinedFirstRunFn = func(opts initOptions, in *bufio.Reader) (int, error) {
		return initRun(opts, in, true)
	}
	t.Cleanup(func() { combinedFirstRunFn = original })
}

func initTestProject(t *testing.T) string {
	t.Helper()
	stubWizardHuh(t)
	originalInstallHint := runtimeInstallHintFn
	runtimeInstallHintFn = func(codebox.Runtime) (bool, string) { return true, "" }
	t.Cleanup(func() { runtimeInstallHintFn = originalInstallHint })
	// The wizard resolves the GitHub origin, the stored credential and its
	// rights before offering the approval question (#155, #169). Stub both
	// seams so the scripted tests stay hermetic: the real ones read the host
	// keychain and a real git remote. Tests that exercise GitHub behavior
	// install their own stub. Both are sealed here because the flag path and
	// the interactive path each consult one of them, so leaving either real
	// makes the helper depend on what the host happens to have.
	originalProbe, originalPreflight := githubInitProbeFn, githubInitPreflightFn
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		return codebox.GitHubProjectStatus{
			Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin: true,
			HasToken:  true,
			Login:     "owner",
			Rights:    codebox.GitHubRepoRightsOK,
		}
	}
	githubInitPreflightFn = func(string) (codebox.GitHubRemote, error) {
		return codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"}, nil
	}
	t.Cleanup(func() { githubInitProbeFn, githubInitPreflightFn = originalProbe, originalPreflight })
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 32, MemoryMB: 262144}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func stubMCPBindingStateDir(t *testing.T) string {
	t.Helper()
	stateDir := t.TempDir()
	original := mcpBindingStateDirFn
	mcpBindingStateDirFn = func() string { return stateDir }
	t.Cleanup(func() { mcpBindingStateDirFn = original })
	return stateDir
}

// TestParseInitArgs pins the flag surface, including the two numeric options.
func TestParseInitArgs(t *testing.T) {
	opts, err := parseInitArgs([]string{
		"--root", "/tmp/p", "--runtime", "agent-vm", "--isolation", "backend", "--agent", "pi",
		"--model", "openai-compatible/x", "--cpus", "4", "--memory-mb", "2048",
		"--credential-ref", "work", "--github", "--skill", "official/rgaa",
		"--skill", "experimental/rag-parse", "--local-only-skills", "--replace", "--yes",
	})
	if err != nil {
		t.Fatalf("parseInitArgs: %v", err)
	}
	if opts.Root != "/tmp/p" || opts.Runtime != "agent-vm" || opts.Isolation != "backend" || opts.Harness != "pi" ||
		opts.Model != "openai-compatible/x" || opts.CPUs != 4 || opts.MemoryMB != 2048 ||
		opts.CredentialRef != "work" || !opts.GitHub || !opts.Replace || !opts.Yes ||
		len(opts.Skills) != 2 || !opts.SkillsLocalOnly {
		t.Fatalf("options = %+v", opts)
	}
	if _, err := parseInitArgs([]string{"--small-model", "openai-compatible/ministral-3-8b-instruct-2512"}); err == nil {
		t.Fatalf("--small-model must be rejected once dropped")
	}
	if _, err := parseInitArgs([]string{"--harness", "pi"}); err == nil || !strings.Contains(err.Error(), "--agent") {
		t.Fatalf("--harness must be rejected with guidance to --agent, got %v", err)
	}
	if !opts.Set["root"] || !opts.Set["cpus"] || !opts.Set["memory-mb"] || !opts.Set["github"] ||
		!opts.Set["skills"] || !opts.Set["skills-storage"] || !opts.Set["harness"] {
		t.Fatalf("every supplied field must be recorded as set: %v", opts.Set)
	}
	for _, args := range [][]string{{"--agent", "claude"}, {"--agent", "Pi"}} {
		if _, err := parseInitArgs(args); err == nil {
			t.Fatalf("%v must be rejected: the stored value is exact", args)
		}
	}
	readableMemory, err := parseInitArgs([]string{"--memory-mb", "2.5G"})
	if err != nil || readableMemory.MemoryMB != 2560 {
		t.Fatalf("--memory-mb 2.5G parsed as %d MiB, err=%v; want 2560", readableMemory.MemoryMB, err)
	}
	duplicate, err := parseInitArgs([]string{"--skill", "official/rgaa", "--skill", "official/rgaa"})
	if err != nil {
		t.Fatal(err)
	}
	if err := validateInitOptions(duplicate); err == nil || !strings.Contains(err.Error(), "selected more than once") {
		t.Fatalf("duplicate skill selection error = %v", err)
	}
	for _, args := range [][]string{{"--cpus", "many"}, {"--memory-mb", "x"}, {"--root"}, {"--bogus"}} {
		if _, err := parseInitArgs(args); err == nil {
			t.Fatalf("%v must be rejected", args)
		}
	}
}

func TestInitFlagsCannotExceedHostResourceCap(t *testing.T) {
	root := initTestProject(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	for _, tc := range []struct {
		name string
		opts initOptions
	}{
		{"CPU", initOptions{Root: root, CPUs: 9, Set: map[string]bool{"root": true, "cpus": true}}},
		{"memory", initOptions{Root: root, MemoryMB: 16385, Set: map[string]bool{"root": true, "memory-mb": true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code, err := initRun(tc.opts, bufio.NewReader(strings.NewReader("")), false); code == 0 || err == nil || !strings.Contains(err.Error(), "exceeds the detected host capacity") {
				t.Fatalf("initRun = %d, %v; want host capacity rejection", code, err)
			}
		})
	}
}

func TestNonInteractiveHighResourceAllocationRequiresYes(t *testing.T) {
	root := initTestProject(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	options := initOptions{
		Root: root, CPUs: 8, MemoryMB: 4096,
		Set: map[string]bool{"root": true, "cpus": true, "memory-mb": true},
	}
	code, err := initRun(options, bufio.NewReader(strings.NewReader("")), false)
	if code == 0 || err == nil || !strings.Contains(err.Error(), "requires explicit confirmation") || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("non-interactive full-CPU setup = %d, %v; want explicit confirmation error", code, err)
	}
	if _, statErr := os.Stat(codebox.ProjectManifestPath(root)); !os.IsNotExist(statErr) {
		t.Fatalf("configuration was written without confirmation (stat error: %v)", statErr)
	}
}

func TestInitKeepsImplicitDefaultsOnSingleCPUHost(t *testing.T) {
	root := initTestProject(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 1, MemoryMB: 6000}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	opts := initOptions{Root: root, Yes: true, Set: map[string]bool{"root": true}}
	if code, err := initRun(opts, bufio.NewReader(strings.NewReader("")), false); code != 0 || err != nil {
		t.Fatalf("initRun = %d, %v", code, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.CPUs != 0 || manifest.MemoryMB != 0 {
		t.Fatalf("single-choice defaults = %d CPUs / %d MiB, want both implicit", manifest.CPUs, manifest.MemoryMB)
	}
}

func TestInitAutoSelectsSingleCPUWithoutPrompting(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	writeManifest(t, root, codebox.ProjectManifest{Runtime: string(codebox.RuntimeMicrosandbox), Isolation: string(codebox.IsolationFull), CPUs: 2, MemoryMB: 4096})
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 1, MemoryMB: 6000}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	var (
		code int
		err  error
	)
	// harness, VM, skills, no-skill confirmation, storage, MCPs, GitHub
	input := strings.Join([]string{"", "", "", "y", "", "", "n"}, "\n") + "\n"
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if code != 0 || err != nil {
		t.Fatalf("initRun: code=%d err=%v out=\n%s", code, err, out)
	}
	if !strings.Contains(out, "selected automatically") || strings.Contains(out, "CPUs [") {
		t.Fatalf("the sole CPU value must be stated without prompting: %q", out)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.CPUs != 0 || manifest.MemoryMB != 4096 {
		t.Fatalf("single CPU repair should reset only the CPU to its implicit default, got %d CPUs / %d MiB", manifest.CPUs, manifest.MemoryMB)
	}
}

func TestInitGitHubApprovalStaysOutOfProjectManifest(t *testing.T) {
	root := initTestProject(t)
	originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
	var probeRoot, approvedRoot string
	githubInitProbeFn = func(gotRoot string) codebox.GitHubProjectStatus {
		probeRoot = gotRoot
		return codebox.GitHubProjectStatus{
			Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin: true,
			HasToken:  true,
			Login:     "owner",
			Rights:    codebox.GitHubRepoRightsOK,
		}
	}
	approveGitHubForProjectFn = func(gotRoot string) error {
		approvedRoot = gotRoot
		return nil
	}
	t.Cleanup(func() {
		githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove
	})
	out := captureStdout(t, func() {
		code, err := initRun(initOptions{
			Root: root, GitHub: true, Yes: true,
			Set: map[string]bool{"root": true, "github": true},
		}, bufio.NewReader(strings.NewReader("")), false)
		if code != 0 || err != nil {
			t.Fatalf("initRun: code=%d err=%v", code, err)
		}
	})
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if probeRoot != root || approvedRoot != canonicalRoot {
		t.Fatalf("verification root = %q, approval root = %q, want %q and canonical %q", probeRoot, approvedRoot, root, canonicalRoot)
	}
	if !strings.Contains(out, "owner/repo") || !strings.Contains(out, "pull request") || !strings.Contains(out, "GitHub approval saved") {
		t.Fatalf("review must identify the repo and host-local approval: %q", out)
	}
	manifest, err := os.ReadFile(codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(manifest)), "github") {
		t.Fatalf("GitHub approval or origin leaked into project manifest: %s", manifest)
	}
}

func TestInitGitHubWorkflowRejectsNonMicrosandboxRuntime(t *testing.T) {
	root := initTestProject(t)
	originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		return codebox.GitHubProjectStatus{
			Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin: true,
			HasToken:  true,
			Login:     "owner",
			Rights:    codebox.GitHubRepoRightsOK,
		}
	}
	approved := false
	approveGitHubForProjectFn = func(string) error { approved = true; return nil }
	t.Cleanup(func() {
		githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove
	})
	code, err := initRun(initOptions{
		Root: root, Runtime: "agent-vm", GitHub: true, Yes: true,
		Set: map[string]bool{"root": true, "runtime": true, "github": true},
	}, bufio.NewReader(strings.NewReader("")), false)
	if code == 0 || err == nil {
		t.Fatalf("non-Microsandbox GitHub workflow: code=%d err=%v", code, err)
	}
	lowerErr := strings.ToLower(err.Error())
	if runtime.GOOS == "windows" {
		if !strings.Contains(lowerErr, "macos/linux") {
			t.Fatalf("non-Microsandbox GitHub workflow on Windows: code=%d err=%v", code, err)
		}
	} else if !strings.Contains(lowerErr, "microsandbox") || !strings.Contains(lowerErr, "github") {
		t.Fatalf("non-Microsandbox GitHub workflow: code=%d err=%v", code, err)
	}
	if approved {
		t.Fatal("GitHub approval must not be persisted after runtime validation fails")
	}
}

// TestInitNoOriginShowsCase2Screen pins #169 case 2: a project not linked to
// GitHub gets its own screen and continues by default. It also pins #155: the
// run completes instead of failing after the last screen with the answers lost.
func TestInitNoOriginShowsCase2Screen(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		return codebox.GitHubProjectStatus{}
	}
	approved := false
	approveGitHubForProjectFn = func(string) error { approved = true; return nil }
	t.Cleanup(func() { githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove })
	// Skills, no-skill confirmation, storage, MCPs, GitHub (continue), apply.
	input := strings.Join([]string{"", "", "", "", "", "", ""}, "\n") + "\n"
	var (
		code int
		err  error
	)
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if code != 0 || err != nil {
		t.Fatalf("initRun: code=%d err=%v out=\n%s", code, err, out)
	}
	if !strings.Contains(out, "This project is not linked to GitHub.") {
		t.Fatalf("the case-2 screen must appear: %q", out)
	}
	if strings.Contains(out, "permissions verified") {
		t.Fatalf("no approval screen may appear without an origin: %q", out)
	}
	if approved {
		t.Fatal("no approval may be recorded when there is no GitHub link")
	}
	if _, err := os.Stat(codebox.ProjectManifestPath(root)); err != nil {
		t.Fatalf("the project must still be configured: %v", err)
	}
}

// TestInitNoTokenShowsCase3Screen pins #169 case 3: a project with a repo but
// no stored token gets its own screen and defers by default.
func TestInitNoTokenShowsCase3Screen(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		return codebox.GitHubProjectStatus{
			Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin: true,
		}
	}
	approved := false
	approveGitHubForProjectFn = func(string) error { approved = true; return nil }
	t.Cleanup(func() { githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove })
	// Skills, no-skill confirmation, storage, MCPs, GitHub (later), apply.
	input := strings.Join([]string{"", "", "", "", "", "", ""}, "\n") + "\n"
	var code int
	var err error
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if code != 0 || err != nil {
		t.Fatalf("initRun: code=%d err=%v out=\n%s", code, err, out)
	}
	if !strings.Contains(out, "No GitHub token is stored on this host.") {
		t.Fatalf("the case-3 screen must appear: %q", out)
	}
	if approved {
		t.Fatal("no approval may be recorded without a stored token")
	}
}

// TestInitApprovedGitHubShowsCase1Screen pins #169 case 1: with a usable origin
// and a token that can read and push, the approved screen is shown, defaults to
// Yes, and a Yes completes the run with the approval recorded on this host only
// (never in the manifest).
func TestInitApprovedGitHubShowsCase1Screen(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
	var probeRoots []string
	githubInitProbeFn = func(gotRoot string) codebox.GitHubProjectStatus {
		probeRoots = append(probeRoots, gotRoot)
		return codebox.GitHubProjectStatus{
			Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin: true,
			HasToken:  true,
			Login:     "kai",
			Rights:    codebox.GitHubRepoRightsOK,
		}
	}
	approved := false
	approveGitHubForProjectFn = func(string) error { approved = true; return nil }
	t.Cleanup(func() { githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove })
	// Harness, VM, skills, no-skill confirmation, storage, MCPs, GitHub (y).
	input := strings.Join([]string{"", "", "", "y", "", "", "y"}, "\n") + "\n"
	var code int
	var err error
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if code != 0 || err != nil {
		t.Fatalf("a Yes with verified rights must complete the run: code=%d err=%v out=\n%s", code, err, out)
	}
	if !strings.Contains(out, "Detected repo: github.com/owner/repo") || !strings.Contains(out, "GitHub token: account kai, permissions verified on this repo ✅") {
		t.Fatalf("the approved case-1 screen must show the repo and verified account: %q", out)
	}
	if !approved {
		t.Fatal("a Yes must record the host-local approval")
	}
	if len(probeRoots) < 1 {
		t.Fatalf("the origin must be verified at question time, got %d calls", len(probeRoots))
	}
	if _, err := os.Stat(codebox.ProjectManifestPath(root)); err != nil {
		t.Fatalf("the project must still be configured: %v", err)
	}
}

// TestInitCase4InsufficientRightsAllowsReverify pins #169 case 4: a token
// without the needed rights shows the cause-specific screen, and [R] re-probes
// without leaving the wizard. After the fix it proceeds to the approved screen.
func TestInitCase4InsufficientRightsAllowsReverify(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
	calls := 0
	status := codebox.GitHubProjectStatus{
		Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
		HasOrigin: true,
		HasToken:  true,
		Login:     "kai",
		Rights:    codebox.GitHubRepoRightsInsufficient,
	}
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		calls++
		if calls >= 2 {
			status.Rights = codebox.GitHubRepoRightsOK
		}
		return status
	}
	approved := false
	approveGitHubForProjectFn = func(string) error { approved = true; return nil }
	t.Cleanup(func() { githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove })
	// Harness, VM, skills, no-skill confirmation, storage, MCPs, GitHub (R then y).
	input := strings.Join([]string{"", "", "", "y", "", "", "r", "y"}, "\n") + "\n"
	var code int
	var err error
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if code != 0 || err != nil {
		t.Fatalf("a re-verify followed by a Yes must complete the run: code=%d err=%v out=\n%s", code, err, out)
	}
	if !strings.Contains(out, "Your token does not have the required permissions.") {
		t.Fatalf("the case-4 cause must be stated: %q", out)
	}
	if !approved {
		t.Fatal("after re-verify approves, the host-local approval must be recorded")
	}
	if calls < 2 {
		t.Fatalf("Recheck must re-probe without leaving the wizard, got %d probes", calls)
	}
}

// TestInitCase4ContinueWithoutGitHub pins the case-4 exit: continuing without
// GitHub keeps the run going and records no approval.
func TestInitCase4ContinueWithoutGitHub(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		return codebox.GitHubProjectStatus{
			Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin: true,
			HasToken:  true,
			Login:     "kai",
			Rights:    codebox.GitHubRepoRightsInsufficient,
		}
	}
	approved := false
	approveGitHubForProjectFn = func(string) error { approved = true; return nil }
	t.Cleanup(func() { githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove })
	// Harness, VM, skills, no-skill confirmation, storage, MCPs, GitHub (continue).
	input := strings.Join([]string{"", "", "", "y", "", "", "c"}, "\n") + "\n"
	var code int
	var err error
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if code != 0 || err != nil {
		t.Fatalf("continuing without GitHub must complete the run: code=%d err=%v out=\n%s", code, err, out)
	}
	if !strings.Contains(out, "Your token does not have the required permissions.") {
		t.Fatalf("the case-4 cause must be stated: %q", out)
	}
	if approved {
		t.Fatal("no approval may be recorded when the user continues without GitHub")
	}
}

// TestInitGitHubFlagFailsLoudlyWithoutOrigin pins the flag contract: an
// explicit --github is an error, never a silent skip.
func TestInitGitHubFlagFailsLoudlyWithoutOrigin(t *testing.T) {
	assertFlagRefused := func(t *testing.T, status codebox.GitHubProjectStatus, want string) {
		t.Helper()
		root := initTestProject(t)
		originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
		githubInitProbeFn = func(string) codebox.GitHubProjectStatus { return status }
		approved := false
		approveGitHubForProjectFn = func(string) error { approved = true; return nil }
		t.Cleanup(func() { githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove })
		code, err := initRun(initOptions{
			Root: root, GitHub: true, Yes: true,
			Set: map[string]bool{"root": true, "github": true},
		}, bufio.NewReader(strings.NewReader("")), false)
		if code == 0 || err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("--github must fail with %q: code=%d err=%v", want, code, err)
		}
		if approved {
			t.Fatal("a refused --github must not record a host-local approval")
		}
		if _, statErr := os.Stat(codebox.ProjectManifestPath(root)); !os.IsNotExist(statErr) {
			t.Fatalf("a refused --github must leave nothing on disk (stat error: %v)", statErr)
		}
	}

	remote := codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"}
	assertFlagRefused(t, codebox.GitHubProjectStatus{}, "no readable remote origin")
	assertFlagRefused(t, codebox.GitHubProjectStatus{Remote: remote, HasOrigin: true}, "no GitHub token is stored")
	assertFlagRefused(t, codebox.GitHubProjectStatus{
		Remote: remote, HasOrigin: true, HasToken: true, Rights: codebox.GitHubRepoRightsInsufficient,
	}, "required permissions")
}

// TestAskInitQuestionsHuhOffersGitHubOnlyWhenUsable pins the huh form's half
// of #155: the approval field is built only when the preflight resolves, and
// a failed preflight forces the workflow off instead of letting the post-form
// check destroy the session. huhRun is stubbed, so this exercises the
// construction logic without a terminal.
func TestAskInitQuestionsHuhOffersGitHubOnlyWhenUsable(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalRun := huhRun
	huhRun = func(*huh.Form) error { return nil }
	t.Cleanup(func() { huhRun = originalRun })
	originalProbe := githubInitProbeFn
	t.Cleanup(func() { githubInitProbeFn = originalProbe })
	opts := initOptions{
		Root: root, Set: map[string]bool{"root": true},
		hostCPUs: 8, hostMemoryMB: 16384, maxCPUs: 8, maxMemoryMB: 16384,
	}

	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		return codebox.GitHubProjectStatus{}
	}
	answers, err := askInitQuestionsHuh(opts, codebox.InitAnswers{Root: root})
	if err != nil {
		t.Fatalf("askInitQuestionsHuh: %v", err)
	}
	if answers.GitHubWorkflow || answers.GitHubRemote.Repo != "" {
		t.Fatalf("an unusable origin must leave the workflow off with no stashed remote: %+v", answers)
	}

	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		return codebox.GitHubProjectStatus{
			Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin: true,
			HasToken:  true,
			Login:     "kai",
			Rights:    codebox.GitHubRepoRightsOK,
		}
	}
	answers, err = askInitQuestionsHuh(opts, codebox.InitAnswers{Root: root})
	if err != nil {
		t.Fatalf("askInitQuestionsHuh: %v", err)
	}
	if answers.GitHubRemote.Repo != "owner/repo" {
		t.Fatalf("a usable origin must be stashed for the review, got %+v", answers)
	}
}

// huhRun is stubbed, so this pins the construction and write-back logic the
// form runs: a fresh initialization (no manifest) preselects the curated
// default exactly like the line wizard, and a manifest holding withdrawn ids
// (context7, playwright) survives the form instead of being silently wiped —
// huh rebuilds a MultiSelect's value from its options on submit, so the
// withdrawn ids must come back as retained options (#242 review).
func TestAskInitQuestionsHuhMCPSeedingAndWithdrawnRetention(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalRun := huhRun
	huhRun = func(*huh.Form) error { return nil }
	t.Cleanup(func() { huhRun = originalRun })
	opts := initOptions{
		Root: root, Set: map[string]bool{"root": true},
		hostCPUs: 8, hostMemoryMB: 16384, maxCPUs: 8, maxMemoryMB: 16384,
	}

	// Fresh project: the default selection is the seeded baseline, so an
	// accepted form submission keeps it implicit (MCPsSet false).
	answers, err := askInitQuestionsHuh(opts, codebox.InitAnswers{Root: root})
	if err != nil {
		t.Fatalf("askInitQuestionsHuh: %v", err)
	}
	if !equalStringSlices(answers.MCPConnectors, codebox.DefaultFreshMCPIDs) {
		t.Fatalf("fresh init must preselect %v, got %v", codebox.DefaultFreshMCPIDs, answers.MCPConnectors)
	}
	if answers.MCPsSet {
		t.Fatal("an accepted default must stay implicit (MCPsSet false)")
	}

	// Existing manifest with withdrawn ids: the selection survives the form
	// unchanged, and stays implicit so --replace preserves the manifest.
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		MCPConnectors:   []string{"context7", "playwright"},
		SkillsLocalOnly: true,
	}); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	answers, err = askInitQuestionsHuh(opts, codebox.InitAnswers{Root: root})
	if err != nil {
		t.Fatalf("askInitQuestionsHuh with manifest: %v", err)
	}
	if !equalStringSlices(answers.MCPConnectors, []string{"context7", "playwright"}) {
		t.Fatalf("withdrawn manifest ids must be retained through the form, got %v", answers.MCPConnectors)
	}
	if answers.MCPsSet {
		t.Fatal("an unchanged legacy selection must not be flagged as a new selection (MCPsSet false)")
	}

	// A manifest deliberately written with zero MCPs triggers the
	// zero-selection confirmation before any write-back. The skills form, the
	// empty-skills confirmation and the MCP form must all succeed first; the
	// abort is injected only when the zero-MCP confirmation is actually shown.
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		MCPConnectors:   []string{},
		SkillsLocalOnly: true,
	}); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	formCalls := 0
	zeroMCPConfirmation := false
	huhRun = func(form *huh.Form) error {
		formCalls++
		form.Init()
		if strings.Contains(strings.ToLower(ansi.Strip(form.View())), "without mcp") {
			zeroMCPConfirmation = true
			return huh.ErrUserAborted
		}
		return nil
	}
	if _, err = askInitQuestionsHuh(opts, codebox.InitAnswers{Root: root}); !errors.Is(err, huh.ErrUserAborted) {
		t.Fatalf("a zero-MCP manifest must trigger the confirmation and an abort must surface, got %v", err)
	}
	if !zeroMCPConfirmation || formCalls != 6 {
		t.Fatalf("the abort must come from the zero-MCP confirmation after all preceding forms (reached=%v, calls=%d)", zeroMCPConfirmation, formCalls)
	}
}

// The zero-selection confirmation must read through the wizard's buffered
// reader: wrapping it in a fresh bufio.Reader prefetches the queued answers
// and the init aborted with "no answer" right after `none` (#242 review).
func TestPromptNoMCPConfirmationSharesWizardReader(t *testing.T) {
	input := bufio.NewReader(strings.NewReader("none\ny\nroot\n"))
	if _, ok := promptLine(input, "mcps: "); !ok {
		t.Fatal("expected the mcps answer to be consumed first")
	}
	if !promptNoMCPConfirmation(input) {
		t.Fatal("expected the confirmation to accept the queued y")
	}
	next, ok := promptLine(input, "next: ")
	if !ok || strings.TrimSpace(next) != "root" {
		t.Fatalf("the answer queued behind the confirmation must survive, got %q (ok=%v)", next, ok)
	}
}

// TestInitNonTTYNamesWhatIsMissing pins the P12 acceptance item: with no
// terminal the command must never wait. It fails and says which input is
// missing, so a script can supply it next time.
func TestInitNonTTYNamesWhatIsMissing(t *testing.T) {
	root := initTestProject(t)
	// Run FROM the project so the "nothing was written" assertion checks the
	// directory a regressed run would actually write to, instead of the test
	// package directory inside the real checkout.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()

	// No --root: the one answer that cannot be defaulted from nothing.
	code, err := initRun(initOptions{Set: map[string]bool{}}, bufio.NewReader(strings.NewReader("")), false)
	if code != 1 || err == nil {
		t.Fatalf("a non-TTY run without --root must fail: code=%d err=%v", code, err)
	}
	for _, want := range []string{"no terminal available", "--root", "--yes", "--isolation"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the failure must mention %q: %v", want, err)
		}
	}
	// And nothing was written.
	if _, err := os.Stat(filepath.Join(root, ".codebox")); !os.IsNotExist(err) {
		t.Fatalf("a failed run must not write anything (stat err = %v)", err)
	}
}

func TestSeedInitAnswersFromMissingManifestResetsPreviousProjectValues(t *testing.T) {
	root := initTestProject(t)
	previous := codebox.InitAnswers{
		Root: root, Runtime: codebox.RuntimeAgentVM, Isolation: codebox.IsolationBackend,
		Model: "previous/model", CPUs: 4, MemoryMB: 8192, CredentialRef: "previous",
		GitHubWorkflow: true, GitHubRemote: codebox.GitHubRemote{Repo: "previous/repo"},
		MCPConnectors: []string{"context7"}, MCPsSet: true,
		Skills: []string{"official/rgaa"}, SkillsSet: true,
		SkillsLocalOnly: true, SkillsLocalOnlySet: true,
	}
	got := seedInitAnswersFromManifest(initOptions{Set: map[string]bool{}}, previous)
	if got.Runtime != "" || got.Isolation != "" || got.Model != "" || got.CPUs != 0 || got.MemoryMB != 0 || got.CredentialRef != "" ||
		got.GitHubWorkflow || got.GitHubRemote.Repo != "" || len(got.MCPConnectors) != 0 || got.MCPsSet ||
		len(got.Skills) != 0 || got.SkillsSet || got.SkillsLocalOnly || got.SkillsLocalOnlySet {
		t.Fatalf("answers from previous project leaked into unconfigured root: %+v", got)
	}
}

// TestInitNonTTYWithAllInputsWritesTheManifest pins the scriptable path: every
// answer on the command line, no terminal, no prompt.
func TestInitNonTTYWithAllInputsWritesTheManifest(t *testing.T) {
	stubCatalogueCheck(t, func(string, string) (string, error) { return "", nil })
	root := initTestProject(t)
	out := captureStdout(t, func() {
		code, err := initRun(initOptions{
			Root: root, Isolation: "backend", CPUs: 4, MemoryMB: 2048,
			Model:   "openai-compatible/ministral-3-8b-instruct-2512",
			Replace: true, Yes: true,
			MCPConnectors: []string{"chrome-devtools", "data-gouv"},
			Set:           map[string]bool{"root": true, "isolation": true, "model": true, "cpus": true, "memory-mb": true, "mcps": true},
		}, bufio.NewReader(strings.NewReader("")), false)
		if code != 0 || err != nil {
			t.Fatalf("initRun: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "Project configuration summary:") {
		t.Fatalf("the review must be printed even without a terminal: %q", out)
	}
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatalf("the manifest must be written and readable: %v", err)
	}
	if pm.CPUs != 4 || pm.MemoryMB != 2048 || pm.Isolation != string(codebox.IsolationBackend) || pm.Model != "openai-compatible/ministral-3-8b-instruct-2512" {
		t.Fatalf("manifest = %+v", pm)
	}
	if strings.Join(pm.MCPConnectors, ",") != "chrome-devtools,data-gouv" {
		t.Fatalf("MCP connectors = %v", pm.MCPConnectors)
	}
}

func TestParseInitMCPFlags(t *testing.T) {
	opts, err := parseInitArgs([]string{"--root", ".", "--mcp", "context7", "--mcp", "data-gouv"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.Set["mcps"] || strings.Join(opts.MCPConnectors, ",") != "context7,data-gouv" {
		t.Fatalf("options = %+v", opts)
	}
	if _, err := parseInitArgs([]string{"--clear-mcps", "--mcp", "context7"}); err == nil {
		t.Fatal("--clear-mcps and --mcp must be mutually exclusive")
	}
}

func TestClearingContext7SelectionRevokesItsHostApproval(t *testing.T) {
	originalRevoke := revokeMCPBindingFn
	guestRevoked := false
	revokeMCPBindingFn = func(context.Context, string, codebox.CredentialKind) (bool, bool, error) {
		guestRevoked = true
		return false, false, nil
	}
	t.Cleanup(func() { revokeMCPBindingFn = originalRevoke })
	root := initTestProject(t)
	stateDir := stubMCPBindingStateDir(t)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{MCPConnectors: []string{"context7"}}); err != nil {
		t.Fatal(err)
	}
	project, err := codebox.DiscoverProject(root)
	if err != nil {
		t.Fatal(err)
	}
	instance := project.InstanceName()
	approvalPath := codebox.BindingApprovalsPath(stateDir, instance)
	if err := codebox.ApproveBinding(codebox.DefaultFS, approvalPath, codebox.CredentialContext7); err != nil {
		t.Fatal(err)
	}
	code, err := initRun(initOptions{
		Root: root, Replace: true, Yes: true,
		Set: map[string]bool{"root": true, "mcps": true, "clear-mcps": true},
	}, bufio.NewReader(strings.NewReader("")), false)
	if code != 0 || err != nil {
		t.Fatalf("initRun: code=%d err=%v", code, err)
	}
	approvals, err := codebox.ReadBindingApprovals(codebox.DefaultFS, approvalPath)
	if err != nil {
		t.Fatal(err)
	}
	if approvals.Approves(codebox.CredentialContext7) {
		t.Fatal("Context7 approval remained after the selected connector was removed")
	}
	if !guestRevoked {
		t.Fatal("guest Context7 binding was not revoked")
	}
}

func TestContext7RevocationFailureKeepsSelectionForRetry(t *testing.T) {
	originalRevoke := revokeMCPBindingFn
	callCount := 0
	revokeMCPBindingFn = func(context.Context, string, codebox.CredentialKind) (bool, bool, error) {
		callCount++
		if callCount == 1 {
			return false, false, fmt.Errorf("simulated guest revoke failure")
		}
		return true, true, nil
	}
	t.Cleanup(func() { revokeMCPBindingFn = originalRevoke })
	root := initTestProject(t)
	stateDir := stubMCPBindingStateDir(t)
	manifestPath := codebox.ProjectManifestPath(root)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, manifestPath, codebox.ProjectManifest{MCPConnectors: []string{"context7"}}); err != nil {
		t.Fatal(err)
	}
	project, err := codebox.DiscoverProject(root)
	if err != nil {
		t.Fatal(err)
	}
	approvalPath := codebox.BindingApprovalsPath(stateDir, project.InstanceName())
	if err := codebox.ApproveBinding(codebox.DefaultFS, approvalPath, codebox.CredentialContext7); err != nil {
		t.Fatal(err)
	}
	clear := initOptions{
		Root: root, Replace: true, Yes: true,
		Set: map[string]bool{"root": true, "mcps": true, "clear-mcps": true},
	}
	if code, err := initRun(clear, bufio.NewReader(strings.NewReader("")), false); code == 0 || err == nil {
		t.Fatalf("failed revocation should fail init, got code=%d err=%v", code, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, manifestPath)
	if err != nil || !containsConnector(manifest.MCPConnectors, "context7") {
		t.Fatalf("selection after failed revocation = %v, %v; want context7 retained for retry", manifest.MCPConnectors, err)
	}
	if code, err := initRun(clear, bufio.NewReader(strings.NewReader("")), false); code != 0 || err != nil {
		t.Fatalf("retry init: code=%d err=%v", code, err)
	}
	manifest, err = codebox.ReadProjectManifest(codebox.DefaultFS, manifestPath)
	if err != nil || containsConnector(manifest.MCPConnectors, "context7") || callCount != 2 {
		t.Fatalf("selection after successful retry = %v, calls=%d, err=%v", manifest.MCPConnectors, callCount, err)
	}
}

// TestClearingContext7OnNonMicrosandboxRuntimeStillAttemptsGuestRevocation
// pins that deselection attempts the guest revoke even when the recorded
// runtime is not Microsandbox: the recorded runtime can lag a runtime switch,
// and a preserved sandbox from the previous runtime would otherwise keep its
// stale proxy registration. The revoke itself reports revoked=false for a
// nonexistent instance, so the attempt is safe.
func TestClearingContext7OnNonMicrosandboxRuntimeStillAttemptsGuestRevocation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agent-vm is not supported on Windows")
	}
	originalRevoke := revokeMCPBindingFn
	revokeCalls := 0
	revokeMCPBindingFn = func(context.Context, string, codebox.CredentialKind) (bool, bool, error) {
		revokeCalls++
		return false, false, nil
	}
	t.Cleanup(func() { revokeMCPBindingFn = originalRevoke })
	root := initTestProject(t)
	stateDir := stubMCPBindingStateDir(t)
	manifestPath := codebox.ProjectManifestPath(root)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, manifestPath, codebox.ProjectManifest{
		Runtime: string(codebox.RuntimeAgentVM), MCPConnectors: []string{"context7"},
	}); err != nil {
		t.Fatal(err)
	}
	project, err := codebox.DiscoverProject(root)
	if err != nil {
		t.Fatal(err)
	}
	approvalPath := codebox.BindingApprovalsPath(stateDir, project.InstanceName())
	if err := codebox.ApproveBinding(codebox.DefaultFS, approvalPath, codebox.CredentialContext7); err != nil {
		t.Fatal(err)
	}
	code, err := initRun(initOptions{
		Root: root, Replace: true, Yes: true,
		Set: map[string]bool{"root": true, "mcps": true, "clear-mcps": true},
	}, bufio.NewReader(strings.NewReader("")), false)
	if code != 0 || err != nil || revokeCalls != 1 {
		t.Fatalf("non-Microsandbox deselection: code=%d err=%v revoke calls=%d", code, err, revokeCalls)
	}
	approvals, err := codebox.ReadBindingApprovals(codebox.DefaultFS, approvalPath)
	if err != nil || approvals.Approves(codebox.CredentialContext7) {
		t.Fatalf("Context7 approval after deselection = %+v, %v", approvals, err)
	}
}

// TestClearingContext7WhenControlPlaneUnreachableProceedsWithWarning pins
// the availability contract: an agent-vm-only user with no reachable Microsandbox
// control plane must still be able to deselect the connector. The host
// approval revocation is the primary authorization, and the stale guest
// registration is inert without it, so an unverifiable lookup must warn and
// proceed rather than block the deselection forever.
func TestClearingContext7WhenControlPlaneUnreachableProceedsWithWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agent-vm is not supported on Windows")
	}
	originalRevoke := revokeMCPBindingFn
	revokeMCPBindingFn = func(context.Context, string, codebox.CredentialKind) (bool, bool, error) {
		return false, false, fmt.Errorf("%w: Microsandbox control plane unavailable", codebox.ErrLookupFailed)
	}
	t.Cleanup(func() { revokeMCPBindingFn = originalRevoke })
	root := initTestProject(t)
	stateDir := stubMCPBindingStateDir(t)
	manifestPath := codebox.ProjectManifestPath(root)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, manifestPath, codebox.ProjectManifest{
		Runtime: string(codebox.RuntimeAgentVM), MCPConnectors: []string{"context7"},
	}); err != nil {
		t.Fatal(err)
	}
	project, err := codebox.DiscoverProject(root)
	if err != nil {
		t.Fatal(err)
	}
	approvalPath := codebox.BindingApprovalsPath(stateDir, project.InstanceName())
	if err := codebox.ApproveBinding(codebox.DefaultFS, approvalPath, codebox.CredentialContext7); err != nil {
		t.Fatal(err)
	}
	code, err := initRun(initOptions{
		Root: root, Replace: true, Yes: true,
		Set: map[string]bool{"root": true, "mcps": true, "clear-mcps": true},
	}, bufio.NewReader(strings.NewReader("")), false)
	if code != 0 || err != nil {
		t.Fatalf("unreachable control plane must not block deselection: code=%d err=%v", code, err)
	}
	approvals, err := codebox.ReadBindingApprovals(codebox.DefaultFS, approvalPath)
	if err != nil || approvals.Approves(codebox.CredentialContext7) {
		t.Fatalf("Context7 approval after deselection = %+v, %v", approvals, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, manifestPath)
	if err != nil || containsConnector(manifest.MCPConnectors, "context7") {
		t.Fatalf("selection after deselection = %v, %v; want context7 removed", manifest.MCPConnectors, err)
	}
}

// TestInitPartialWizardKeepsSuppliedAnswers pins the partial-wizard rule
// without a review screen (#333): with root, storage, MCP and GitHub supplied,
// only the harness, VM and skills steps ask, and the run applies directly while
// the supplied choices stay in the manifest.
func TestInitPartialWizardKeepsSuppliedAnswers(t *testing.T) {
	root := initTestProject(t)
	originalCatalogue := projectSkillCatalogueFn
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) {
		return initSkillFixtureCatalogue(), nil
	}
	t.Cleanup(func() { projectSkillCatalogueFn = originalCatalogue })
	stubInitSkillResolver(t)
	opts := initOptions{
		Root: root, MCPConnectors: []string{},
		Set: map[string]bool{"root": true, "skills-storage": true, "mcps": true, "github": true},
	}
	// Harness and VM keep their defaults; the skills answer is the only
	// decision this run takes.
	input := "\n\nsecurite-developpement\n"
	code, err := initRun(opts, bufio.NewReader(strings.NewReader(input)), true)
	if code != 0 || err != nil {
		t.Fatalf("partial wizard: code=%d err=%v", code, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil || len(manifest.Skills) != 1 || manifest.Skills[0] != "official/securite-developpement" || len(manifest.MCPConnectors) != 0 || manifest.SkillsLocalOnly {
		t.Fatalf("supplied choices were not retained: %+v, %v", manifest, err)
	}
}

// TestInitInteractiveUsesDefaultsOnEmptyAnswers pins that pressing enter
// through the questions is a valid path: every question has a default, and the
// engine's defaults are what get written. The expert settings (runtime,
// isolation, resources) are not part of this path at all: they open with
// --advanced (#333), and the answers apply without a review screen.
func TestInitInteractiveUsesDefaultsOnEmptyAnswers(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	input := root + "\n\n\n\n\n\n\n\n" // root, harness, VM, skills, no-skill confirmation, storage, MCPs, GitHub continue
	out := captureStdout(t, func() {
		code, err := initRun(initOptions{Set: map[string]bool{}}, bufio.NewReader(strings.NewReader(input)), true)
		if code != 0 || err != nil {
			t.Fatalf("initRun: code=%d err=%v", code, err)
		}
	})
	if strings.Contains(out, "Advanced settings") || strings.Contains(out, "Isolation mode:") || strings.Contains(out, "CPUs [") || strings.Contains(out, "memory [") {
		t.Fatalf("the expert settings must not be asked in the default path (#170): %q", out)
	}
	if strings.Contains(out, "Apply?") || strings.Contains(out, "Appliquer ?") {
		t.Fatalf("no review gate may be shown (#333): %q", out)
	}
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if pm.Isolation != string(codebox.IsolationFull) {
		t.Fatalf("an empty answer must take the default, got %q", pm.Isolation)
	}
	if pm.CPUs != 0 || pm.MemoryMB != 0 {
		t.Fatalf("the default sizing must be left unset in the manifest, got %d/%d", pm.CPUs, pm.MemoryMB)
	}
	if strings.Join(pm.MCPConnectors, ",") != "data-gouv" {
		t.Fatalf("a fresh project must default to the data-gouv MCP, got %v", pm.MCPConnectors)
	}
}

// TestInitAdvancedFlagOpensExpertSettings pins the #333 entry point: --advanced
// opens the expert settings (isolation, resources, models) after the questions,
// and the edited values apply directly, without a review screen.
func TestInitAdvancedFlagOpensExpertSettings(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	stubInitSkillResolver(t)
	originalCatalogue := projectSkillCatalogueFn
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) {
		return initSkillFixtureCatalogue(), nil
	}
	t.Cleanup(func() { projectSkillCatalogueFn = originalCatalogue })
	stubCatalogueCheck(t, func(string, string) (string, error) { return "", nil })
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	originalInstallHint := runtimeInstallHintFn
	runtimeInstallHintFn = func(codebox.Runtime) (bool, string) { return true, "" }
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources; runtimeInstallHintFn = originalInstallHint })
	input := strings.Join([]string{
		"", "microsandbox", "", "projet", "chrome-devtools", "n", // harness, VM, skills, storage, MCPs, GitHub
		"backend", "3", "2048", // isolation, cpus, memory
		"gpt-4o", // main-model override
	}, "\n") + "\n"
	code, err := initRun(initOptions{Root: root, Advanced: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	if code != 0 || err != nil {
		t.Fatalf("initRun: code=%d err=%v", code, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Runtime != "microsandbox" || manifest.Isolation != "backend" || manifest.CPUs != 3 || manifest.MemoryMB != 2048 || strings.Join(manifest.MCPConnectors, ",") != "chrome-devtools" {
		t.Fatalf("the advanced settings must reach the manifest: %+v", manifest)
	}
	if manifest.Model != "openai-compatible/gpt-4o" || manifest.CredentialRef != "" {
		t.Fatalf("main model must be configurable; credential reference remains CLI-only: %+v", manifest)
	}
}

func TestInitRepairsInvalidInheritedAdvancedSettings(t *testing.T) {
	for _, kind := range []string{"cpus", "memory", "model", "runtime", "tart-removed", "tart-default-enter", "agent-vm-windows"} {
		t.Run(kind, func(t *testing.T) {
			if strings.HasSuffix(kind, "-windows") && runtime.GOOS != "windows" {
				t.Skip("host-incompatible runtime cases run on Windows CI")
			}
			root := initTestProject(t)
			manifest := codebox.ProjectManifest{Runtime: "microsandbox", Isolation: "full", CPUs: 2, MemoryMB: 4096, CredentialRef: "openai-compatible:api.openai.com"}
			switch kind {
			case "cpus":
				manifest.CPUs = 64
			case "memory":
				manifest.MemoryMB = 524288
			case "model":
				manifest.Model = "openai-compatible/removed"
			case "runtime":
				manifest.Runtime = "removed-runtime"
			case "tart-removed", "tart-default-enter":
				manifest.Runtime = "tart"
			case "agent-vm-windows":
				manifest.Runtime = "agent-vm"
			}
			writeManifest(t, root, manifest)
			stubCatalogueCheck(t, func(_, model string) (string, error) {
				if model == "openai-compatible/removed" {
					return "", fmt.Errorf("model removed from catalogue")
				}
				return "", nil
			})
			opts := initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true, "github": true, "skills": true, "skills-storage": true, "mcps": true}}
			// The harness step always asks; an invalid runtime reopens the VM step,
			// anything else reopens the expert settings (isolation, CPUs, memory,
			// main model). The run then applies without a review.
			input := "\n\n\n2\n4G\ndéfaut\n" // harness, VM, isolation, CPUs, memory, main model
			// The repair screen follows the same rule as the code: an unusable
			// runtime reopens the VM step (removed runtimes such as tart on all
			// hosts, and agent-vm on Windows), anything else reopens the expert
			// settings.
			if _, runtimeErr := codebox.ResolveRuntime("", manifest.Runtime); runtimeErr != nil {
				input = "\nmicrosandbox\n" // harness, VM
				if kind == "tart-default-enter" {
					input = "\n\n" // harness, pressing Enter defaults to microsandbox without looping
				}
			}
			code, err := initRun(opts, bufio.NewReader(strings.NewReader(input)), true)
			if err != nil || code != 0 {
				t.Fatalf("inherited %s cannot be repaired: code=%d, %v", kind, code, err)
			}
			got, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
			if err != nil || got.Runtime != "microsandbox" || got.CPUs != 2 || got.MemoryMB != 4096 || got.Model != "" || got.CredentialRef != "openai-compatible:api.openai.com" {
				t.Fatalf("repair not applied: %+v, %v", got, err)
			}
		})
	}
}

func TestCatalogueValidationAcceptsCuratedVisionAndRejectsOCR(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-openai-key" {
			t.Errorf("catalogue request missing the configured credential")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4.1-mini","type":"image-text-to-text","max_context_length":1047576,"aliases":["openai-mini"]},{"id":"lightonocr-2-1b","type":"image-text-to-text","max_context_length":16384,"aliases":[]}]}`))
	}))
	defer server.Close()
	setupTestEnv(t)
	originalKey, originalFetch := catalogueModelAPIKeyFn, catalogueModelFetchFn
	catalogueModelAPIKeyFn = func(string) (string, error) { return "test-openai-key", nil }
	catalogueModelFetchFn = func(ctx context.Context, client *http.Client, apiKey, _ string) (codebox.Catalogue, error) {
		return codebox.FetchCatalogue(ctx, client, apiKey, server.URL)
	}
	t.Cleanup(func() {
		catalogueModelAPIKeyFn, catalogueModelFetchFn = originalKey, originalFetch
	})
	for _, tc := range []struct {
		model string
		valid bool
	}{
		{model: "gpt-4.1-mini", valid: true},
		{model: "openai-compatible/gpt-4.1-mini", valid: true},
		{model: "lightonocr-2-1b", valid: false},
	} {
		_, err := catalogueModelWarningForRoot(t.TempDir(), tc.model)
		if (err == nil) != tc.valid {
			t.Errorf("model %q validation error = %v, want valid=%v", tc.model, err, tc.valid)
		}
	}
}

func TestInitInvalidInheritedSettingsStillRejectNonInteractiveAndEOF(t *testing.T) {
	for _, mode := range []string{"non-interactive", "yes", "eof"} {
		t.Run(mode, func(t *testing.T) {
			root := initTestProject(t)
			before := codebox.ProjectManifest{Runtime: "microsandbox", Isolation: "full", CPUs: 64, MemoryMB: 4096}
			writeManifest(t, root, before)
			opts := initOptions{Root: root, Replace: true, Yes: mode == "yes", Set: map[string]bool{"root": true, "github": true, "skills": true, "skills-storage": true, "mcps": true}}
			code, err := initRun(opts, bufio.NewReader(strings.NewReader("")), mode != "non-interactive")
			if code == 0 || err == nil {
				t.Fatal("invalid inherited setting must not be silently accepted")
			}
			if mode == "eof" && !strings.Contains(err.Error(), "no answer") {
				t.Fatalf("expected EOF cancellation, got %v", err)
			}
			got, readErr := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
			if readErr != nil || got.CPUs != before.CPUs {
				t.Fatalf("rejected configuration modified manifest: %+v, %v", got, readErr)
			}
		})
	}
}

// TestInitAdvancedLineWarnsOnSharedFolderRuntime pins two #170 acceptance
// points on the line path: picking agent-vm displays the shared-folder
// consequence, and a runtime that is not installed is flagged with the command
// that installs it.
func TestInitAdvancedLineWarnsOnSharedFolderRuntime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agent-vm is not a supported Windows runtime")
	}
	root := initTestProject(t)
	stubProjectSkills(t)
	originalInstallHint := runtimeInstallHintFn
	runtimeInstallHintFn = func(rt codebox.Runtime) (bool, string) {
		if rt == codebox.RuntimeAgentVM {
			return false, "brew install lima"
		}
		return true, ""
	}
	t.Cleanup(func() { runtimeInstallHintFn = originalInstallHint })
	// root, harness, VM=agent-vm, skills, storage, MCPs, GitHub, then --advanced
	// opens once: isolation, cpus, memory, model, small model. The run applies
	// without a review.
	input := strings.Join([]string{root, "", "agent-vm", "", "y", "", "", "", "", "", "", "", ""}, "\n") + "\n"
	out := captureStdout(t, func() {
		code, err := initRun(initOptions{Advanced: true, Set: map[string]bool{}}, bufio.NewReader(strings.NewReader(input)), true)
		if code != 0 || err != nil {
			t.Fatalf("initRun: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(strings.ToLower(out), "including .env") {
		t.Fatalf("the shared-folder consequence must be displayed: %q", out)
	}
	if !strings.Contains(strings.ToLower(out), "not installed") || !strings.Contains(out, "brew install lima") {
		t.Fatalf("an uninstalled runtime must name its install command: %q", out)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Runtime != "agent-vm" {
		t.Fatalf("runtime = %q, want agent-vm", manifest.Runtime)
	}
}

// TestInitNonTTYAcceptsFreshDefaultMCPWithoutPrompt pins that supplying --mcp
// data-gouv keeps the scriptable path at the original answer count: the MCP
// question is skipped, so the remaining prompts line up without an extra
// newline.
func TestInitNonTTYAcceptsFreshDefaultMCPWithoutPrompt(t *testing.T) {
	stubCatalogueCheck(t, func(string, string) (string, error) { return "", nil })
	root := initTestProject(t)
	out := captureStdout(t, func() {
		code, err := initRun(initOptions{
			Root: root, Isolation: "backend", CPUs: 4, MemoryMB: 2048,
			Replace: true, Yes: true,
			MCPConnectors: []string{"data-gouv"},
			Set:           map[string]bool{"root": true, "isolation": true, "cpus": true, "memory-mb": true, "mcps": true},
		}, bufio.NewReader(strings.NewReader("")), false)
		if code != 0 || err != nil {
			t.Fatalf("initRun: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "Project configuration summary:") {
		t.Fatalf("the review must be printed even without a terminal: %q", out)
	}
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatalf("the manifest must be written and readable: %v", err)
	}
	if strings.Join(pm.MCPConnectors, ",") != "data-gouv" {
		t.Fatalf("MCP connectors = %v", pm.MCPConnectors)
	}
}

// TestInitRefusesWithdrawnMCPFlagValue pins that a withdrawn connector passed
// on the command line is rejected before any question runs.
func TestInitRefusesWithdrawnMCPFlagValue(t *testing.T) {
	root := initTestProject(t)
	code, err := initRun(initOptions{
		Root:          root,
		MCPConnectors: []string{"context7"},
		Set:           map[string]bool{"root": true, "mcps": true},
	}, bufio.NewReader(strings.NewReader("")), false)
	if code != 2 || err == nil {
		t.Fatalf("initRun with a withdrawn --mcp value: code=%d err=%v, want refusal before the first prompt", code, err)
	}
}

func TestInitBrowserMCPDoesNotEmitP03ConseilLine(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	stubInitSkillResolver(t)
	stubCatalogueCheck(t, func(string, string) (string, error) { return "", nil })
	origHost, origHuh, origRun, origGH, origSkills := detectHostResourcesFn, wizardHuhFn, huhRun, githubInitProbeFn, projectSkillCatalogueFn
	t.Cleanup(func() {
		detectHostResourcesFn, wizardHuhFn, huhRun, githubInitProbeFn, projectSkillCatalogueFn = origHost, origHuh, origRun, origGH, origSkills
	})
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 36864}, nil
	}
	wizardHuhFn = func() bool { return true }
	huhRun = func(*huh.Form) error { return nil }
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus { return codebox.GitHubProjectStatus{} }
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) { return nil, nil }

	var code int
	var err error
	var stderr string
	stdout := captureStdout(t, func() {
		stderr = captureStderr(t, func() {
			code, err = initRun(initOptions{
				Root:          root,
				Combined:      true,
				MCPConnectors: []string{"chrome-devtools"},
				Providers:     []codebox.ProviderSettings{{Kind: codebox.ProviderOpenAICompatible}},
				Set:           map[string]bool{"root": true, "providers": true, "mcps": true},
			}, bufio.NewReader(strings.NewReader("")), true)
		})
	})
	if code != 0 || err != nil {
		t.Fatalf("initRun(chrome-devtools) = (%d, %v)", code, err)
	}
	for _, unwanted := range []string{"Conseil :", "Tip:", "Mesure P03", "P03 measurement", "aucune augmentation de mémoire", "no memory increase"} {
		if strings.Contains(stdout, unwanted) || strings.Contains(stderr, unwanted) {
			t.Fatalf("init with chrome-devtools must not emit %q:\nstdout=%s\nstderr=%s", unwanted, stdout, stderr)
		}
	}
}

func TestInitSkillPromptShowsSixChoicesAndConfirmsEmptySelection(t *testing.T) {
	root := initTestProject(t)
	originalCatalogue := projectSkillCatalogueFn
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) {
		return []codebox.ProjectSkill{
			{ID: "official/securite-developpement"},
			{ID: "official/anssi-guides"},
			{ID: "official/rgaa"},
			{ID: "official/react-dsfr"},
			{ID: "official/lasuite-ui-kit"},
			{ID: "official/datagouv-apis"},
			{ID: "experimental/example", Name: "example", Description: "fixture", Experimental: true},
			{ID: "experimental/un-identifiant-vraiment-tres-long", Name: "long", Experimental: true,
				Description: "Rechercher sémantiquement dans une base de connaissances indexée — description volontairement très longue et accentuée pour dépasser quatre-vingts colonnes."},
		}, nil
	}
	t.Cleanup(func() { projectSkillCatalogueFn = originalCatalogue })
	answers := codebox.InitAnswers{Root: root}
	set := map[string]bool{
		"root": true, "runtime": true, "isolation": true, "model": true,
		"cpus": true, "memory-mb": true, "credential-ref": true, "github": true,
		"mcps": true,
	}
	input := "\nnone\nn\nrgaa\nversioned\n" // harness, then skills, confirmation, storage
	var got codebox.InitAnswers
	out := captureStdout(t, func() {
		var err error
		got, err = askInitQuestions(bufio.NewReader(strings.NewReader(input)), initOptions{Set: set}, answers)
		if err != nil {
			t.Fatalf("askInitQuestions: %v", err)
		}
	})
	if !got.SkillsSet || len(got.Skills) != 1 || got.Skills[0] != "official/rgaa" {
		t.Fatalf("selected skills = %+v", got)
	}
	secDesc := initSkillDescription("official/securite-developpement")
	if secDesc == "" {
		t.Fatal("initSkillDescription returned empty string for official/securite-developpement")
	}
	for _, want := range []string{
		"Skills (optional)", "[x] securite-developpement", "[ ] anssi-guides",
		"[ ] rgaa", "[ ] react-dsfr", "[ ] lasuite-ui-kit", "[ ] datagouv-apis",
		"No skills selected. Continue without skills?",
		"Where should skills be saved?", secDesc,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("skills flow missing %q: %s", want, out)
		}
	}
	for _, unwanted := range []string{"experimental/presentation-docs", "experimental/example", "usage-ia-agents-etat"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("skills screen must not offer %q: %s", unwanted, out)
		}
	}
}

func TestInitLineWizardDefaultsSecuritySkillForNewProject(t *testing.T) {
	root := initTestProject(t)
	originalCatalogue := projectSkillCatalogueFn
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) {
		return initSkillFixtureCatalogue(), nil
	}
	t.Cleanup(func() { projectSkillCatalogueFn = originalCatalogue })
	set := map[string]bool{
		"root": true, "runtime": true, "isolation": true, "model": true,
		"cpus": true, "memory-mb": true, "credential-ref": true, "github": true,
		"mcps": true, "skills-storage": true,
	}
	var got codebox.InitAnswers
	out := captureStdout(t, func() {
		var err error
		got, err = askInitQuestions(bufio.NewReader(strings.NewReader("\n\n")), initOptions{Set: set}, codebox.InitAnswers{Root: root})
		if err != nil {
			t.Fatalf("askInitQuestions: %v", err)
		}
	})
	if !got.SkillsSet || !equalStringSlices(got.Skills, []string{"official/securite-developpement"}) {
		t.Fatalf("new-project default selection = %+v", got)
	}
	if !strings.Contains(out, "[x] securite-developpement") || !strings.Contains(out, "1 skill selected.") {
		t.Fatalf("default skill and count not shown: %s", out)
	}
}

func TestInitLineSkillPromptRetriesTyposAndRetainsOlderPins(t *testing.T) {
	root := initTestProject(t)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root),
		codebox.ProjectManifest{Skills: []string{"experimental/old-tool"}}); err != nil {
		t.Fatal(err)
	}
	originalCatalogue := projectSkillCatalogueFn
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) {
		return initSkillFixtureCatalogue(), nil
	}
	t.Cleanup(func() { projectSkillCatalogueFn = originalCatalogue })
	set := map[string]bool{
		"root": true, "runtime": true, "isolation": true, "model": true,
		"cpus": true, "memory-mb": true, "credential-ref": true, "github": true,
		"mcps": true, "skills-storage": true,
	}
	var got codebox.InitAnswers
	out := captureStdout(t, func() {
		var err error
		got, err = askInitQuestions(bufio.NewReader(strings.NewReader("\nnot-a-skill\nrgaa\n")), initOptions{Set: set}, codebox.InitAnswers{Root: root})
		if err != nil {
			t.Fatalf("askInitQuestions: %v", err)
		}
	})
	if !equalStringSlices(got.Skills, []string{"official/rgaa", "experimental/old-tool"}) {
		t.Fatalf("replacement selection = %v", got.Skills)
	}
	if !equalStringSlices(got.RetainedSkills, []string{"experimental/old-tool"}) {
		t.Fatalf("retained skills = %v, want the out-of-catalogue pin", got.RetainedSkills)
	}
	for _, want := range []string{"unknown skill \"not-a-skill\"", "experimental/old-tool", "kept if you enter new names"} {
		if !strings.Contains(out, want) {
			t.Errorf("retry or retention message missing %q: %s", want, out)
		}
	}
}

func TestInitLineSkillPromptSkipsUnavailableCatalogue(t *testing.T) {
	root := initTestProject(t)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root),
		codebox.ProjectManifest{Skills: []string{"official/rgaa"}}); err != nil {
		t.Fatal(err)
	}
	originalCatalogue := projectSkillCatalogueFn
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) {
		return nil, errors.New("offline")
	}
	t.Cleanup(func() { projectSkillCatalogueFn = originalCatalogue })
	set := map[string]bool{
		"root": true, "runtime": true, "isolation": true, "model": true,
		"cpus": true, "memory-mb": true, "credential-ref": true, "github": true,
		"mcps": true,
	}
	var got codebox.InitAnswers
	out := captureStdout(t, func() {
		var err error
		got, err = askInitQuestions(bufio.NewReader(strings.NewReader("\nversioned\n")), initOptions{Set: set}, codebox.InitAnswers{Root: root})
		if err != nil {
			t.Fatalf("askInitQuestions: %v", err)
		}
	})
	if got.SkillsSet || !equalStringSlices(got.Skills, []string{"official/rgaa"}) {
		t.Fatalf("unavailable catalogue changed the current skills: %+v", got)
	}
	if !strings.Contains(out, "The current selection is kept") || strings.Contains(out, "[ ] securite-developpement") {
		t.Fatalf("unavailable catalogue should skip skill choices: %s", out)
	}
}

func TestConfirmNoInitSkillsRequiresAnAnswer(t *testing.T) {
	if proceed, err := confirmNoInitSkills(bufio.NewReader(strings.NewReader("\n"))); err != nil || !proceed {
		t.Fatalf("empty answer should accept the default yes: proceed=%v err=%v", proceed, err)
	}
	if proceed, err := confirmNoInitSkills(bufio.NewReader(strings.NewReader("n\n"))); err != nil || proceed {
		t.Fatalf("no answer should return to selection: proceed=%v err=%v", proceed, err)
	}
	if proceed, err := confirmNoInitSkills(bufio.NewReader(strings.NewReader(""))); err == nil || proceed {
		t.Fatalf("EOF must not count as confirmation: proceed=%v err=%v", proceed, err)
	}
}

func initSkillFixtureCatalogue() []codebox.ProjectSkill {
	catalogue := make([]codebox.ProjectSkill, 0, len(initSkillOrder))
	for _, id := range initSkillOrder {
		catalogue = append(catalogue, codebox.ProjectSkill{ID: id})
	}
	return catalogue
}

func TestPrintProjectSkillsFitsEightyColumns(t *testing.T) {
	entries := []codebox.ProjectSkill{
		{ID: "official/short", Description: "courte"},
		{ID: "experimental/un-identifiant-vraiment-tres-long", Experimental: true,
			Description: "Rechercher sémantiquement dans une base de connaissances indexée\net même sur plusieurs lignes — description volontairement très longue et accentuée pour dépasser quatre-vingts colonnes."},
		{ID: "wide/cjk", Description: strings.Repeat("é", 60)},
		{ID: "wide/cjk", Description: strings.Repeat("宽", 60)},
	}
	out := captureStdout(t, func() { printProjectSkills(entries) })
	if !utf8.ValidString(out) {
		t.Fatalf("truncated catalogue output must stay valid UTF-8: %q", out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != len(entries) {
		t.Fatalf("one line per entry, got %d for %d entries: %q", len(lines), len(entries), out)
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > 78 {
			t.Fatalf("catalogue line exceeds the 80-column terminal: %q", line)
		}
	}
}

func TestInitSeedsUnspecifiedAnswersFromExistingManifest(t *testing.T) {
	root := initTestProject(t)
	wizard := codebox.InitWizard{}
	plan, err := wizard.Plan(codebox.InitAnswers{
		Root: root, Runtime: codebox.RuntimeMicrosandbox, Isolation: codebox.IsolationBackend,
		Model: "openai-compatible/test-model", CPUs: 3, MemoryMB: 2048, CredentialRef: "work",
		MCPConnectors: []string{"data-gouv"}, MCPsSet: true,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if err := wizard.Apply(plan, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got := seedInitAnswersFromManifest(initOptions{Set: map[string]bool{}}, codebox.InitAnswers{Root: root})
	if got.Runtime != codebox.RuntimeMicrosandbox || got.Isolation != codebox.IsolationBackend || got.Model != "openai-compatible/test-model" || got.CPUs != 3 || got.MemoryMB != 2048 || got.CredentialRef != "work" || strings.Join(got.MCPConnectors, ",") != "data-gouv" {
		t.Fatalf("seeded answers = %+v", got)
	}
}

// TestInitRefusesToReplaceWithoutTheFlag pins the guard at the CLI level: the
// engine refuses too, but the message has to reach the user before anything is
// written.
func TestInitRefusesToReplaceWithoutTheFlag(t *testing.T) {
	root := initTestProject(t)
	if _, err := (codebox.InitWizard{}).Plan(codebox.InitAnswers{Root: root}); err != nil {
		t.Fatal(err)
	}
	// First run creates the manifest.
	if _, err := initRun(initOptions{Root: root, Yes: true, Set: map[string]bool{"root": true}},
		bufio.NewReader(strings.NewReader("")), false); err != nil {
		t.Fatalf("first init: %v", err)
	}
	// Second run must refuse without --replace and must not print a misleading
	// "sera REMPLACÉ" review before refusing (#563).
	var err error
	var code int
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Yes: true, Set: map[string]bool{"root": true}},
			bufio.NewReader(strings.NewReader("")), false)
	})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Fatalf("a second run must refuse without --replace: code=%d err=%v", code, err)
	}
	if strings.Contains(out, "REPLACED") || strings.Contains(out, "sera REMPLACÉ") || strings.Contains(out, codebox.ProjectManifestPath(root)) {
		t.Fatalf("refused init must not print replacement review before failing:\n%s", out)
	}
	// With --replace it goes through.
	if _, err := initRun(initOptions{Root: root, Yes: true, Replace: true, Set: map[string]bool{"root": true}},
		bufio.NewReader(strings.NewReader("")), false); err != nil {
		t.Fatalf("init --replace: %v", err)
	}
}

func TestInitCombinedReplaceWarnsRecreateWhenHarnessChanges(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	stubInitSkillResolver(t)
	stubCatalogueCheck(t, func(string, string) (string, error) { return "", nil })
	// Existing manifest omits harness (implicit default OpenCode).
	initial := codebox.ProjectManifest{
		SchemaVersion: 8,
		Runtime:       string(codebox.RuntimeMicrosandbox),
		Isolation:     string(codebox.IsolationFull),
		Model:         "openai-compatible/deepseek-v4-flash",
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0]},
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), initial); err != nil {
		t.Fatal(err)
	}
	origHost, origHuh, origRun, origGH, origSkills := detectHostResourcesFn, wizardHuhFn, huhRun, githubInitProbeFn, projectSkillCatalogueFn
	t.Cleanup(func() {
		detectHostResourcesFn, wizardHuhFn, huhRun, githubInitProbeFn, projectSkillCatalogueFn = origHost, origHuh, origRun, origGH, origSkills
	})
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 4, MemoryMB: 8192}, nil
	}
	wizardHuhFn = func() bool { return true }
	huhRun = func(*huh.Form) error { return nil }
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus { return codebox.GitHubProjectStatus{} }
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) { return nil, nil }

	opts := initOptions{
		Root:      root,
		Combined:  true,
		Replace:   true,
		Harness:   string(codebox.HarnessPi),
		Runtime:   string(codebox.RuntimeMicrosandbox),
		Isolation: string(codebox.IsolationFull),
		Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderOpenAICompatible}},
		Set: map[string]bool{
			"root": true, "harness": true, "runtime": true, "isolation": true,
			"providers": true, "skills": true, "mcp": true, "github": true,
		},
	}
	var code int
	var err error
	out := captureStdout(t, func() {
		code, err = initRun(opts, bufio.NewReader(strings.NewReader("")), true)
	})
	if code != 0 || err != nil {
		t.Fatalf("initRun(--replace, Combined) failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(out, "recreate") {
		t.Fatalf("concise combined --replace changing OpenCode -> Pi must inform user that sandbox will be recreated, got:\n%s", out)
	}
}

func TestInitOnExistingProjectConfirmsBeforeRunningWizard(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	initial := codebox.ProjectManifest{
		SchemaVersion: 8,
		Runtime:       string(codebox.RuntimeMicrosandbox),
		Isolation:     string(codebox.IsolationFull),
		Harness:       string(codebox.HarnessOpenCode),
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), initial); err != nil {
		t.Fatal(err)
	}
	origTTY, origStdoutTTY, origCombined, origConfirm := initTTYFn, initStdoutTTYFn, combinedFirstRunFn, confirmInitReplaceFn
	t.Cleanup(func() {
		initTTYFn, initStdoutTTYFn, combinedFirstRunFn, confirmInitReplaceFn = origTTY, origStdoutTTY, origCombined, origConfirm
	})
	initTTYFn = func() bool { return true }
	initStdoutTTYFn = func() bool { return true }

	t.Run("declining stops before screens and leaves manifest untouched", func(t *testing.T) {
		confirmCalls := 0
		confirmInitReplaceFn = func(string) (bool, error) {
			confirmCalls++
			return false, nil
		}
		combinedFirstRunFn = func(initOptions, *bufio.Reader) (int, error) {
			t.Fatal("declining replace must not launch the 6-step wizard")
			return 1, nil
		}
		var code int
		var err error
		out := captureStdout(t, func() {
			code, err = initCmd([]string{"--root", root})
		})
		if code != 0 || err != nil {
			t.Fatalf("declined initCmd = (%d, %v), want (0, nil)", code, err)
		}
		if confirmCalls != 1 {
			t.Fatalf("confirmCalls = %d, want 1", confirmCalls)
		}
		if !strings.Contains(out, "nothing was modified") {
			t.Fatalf("expected cancellation notice, got %q", out)
		}
	})

	t.Run("aborting propagates error before screens", func(t *testing.T) {
		confirmInitReplaceFn = func(string) (bool, error) { return false, huh.ErrUserAborted }
		combinedFirstRunFn = func(initOptions, *bufio.Reader) (int, error) {
			t.Fatal("aborted replace confirm must not launch the 6-step wizard")
			return 1, nil
		}
		code, err := initCmd([]string{"--root", root})
		if code != 1 || !errors.Is(err, huh.ErrUserAborted) {
			t.Fatalf("aborted initCmd = (%d, %v), want (1, ErrUserAborted)", code, err)
		}
	})

	t.Run("confirming sets Replace=true so answers are saved", func(t *testing.T) {
		confirmCalls := 0
		confirmInitReplaceFn = func(string) (bool, error) {
			confirmCalls++
			return true, nil
		}
		var received initOptions
		combinedFirstRunFn = func(opts initOptions, _ *bufio.Reader) (int, error) {
			received = opts
			return 0, nil
		}
		code, err := initCmd([]string{"--root", root})
		if code != 0 || err != nil {
			t.Fatalf("confirmed initCmd = (%d, %v), want (0, nil)", code, err)
		}
		if confirmCalls != 1 {
			t.Fatalf("confirmCalls = %d, want 1", confirmCalls)
		}
		if !received.Replace {
			t.Fatal("confirmed initCmd must pass Replace=true to combinedFirstRunFn so answers are not dropped at the end")
		}
	})

	t.Run("explicit --replace skips upfront confirmation", func(t *testing.T) {
		confirmInitReplaceFn = func(string) (bool, error) {
			t.Fatal("--replace must not ask confirmation again")
			return false, nil
		}
		var received initOptions
		combinedFirstRunFn = func(opts initOptions, _ *bufio.Reader) (int, error) {
			received = opts
			return 0, nil
		}
		code, err := initCmd([]string{"--root", root, "--replace"})
		if code != 0 || err != nil {
			t.Fatalf("initCmd --replace = (%d, %v), want (0, nil)", code, err)
		}
		if !received.Replace {
			t.Fatal("initCmd --replace must preserve Replace=true")
		}
	})
}

func TestInitAdvancedOnExistingProjectOpensExpertSettingsDirectly(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	stubInitSkillResolver(t)
	stubCatalogueCheck(t, func(string, string) (string, error) { return "", nil })
	initial := codebox.ProjectManifest{
		SchemaVersion: 8,
		Runtime:       string(codebox.RuntimeMicrosandbox),
		Isolation:     string(codebox.IsolationFull),
		Harness:       string(codebox.HarnessOpenCode),
		Model:         "openai-compatible/deepseek-v4-flash",
		Models:        []string{"deepseek-ai/DeepSeek-V4-Flash-0731", "openai/gpt-oss-120b"},
		CPUs:          2,
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), initial); err != nil {
		t.Fatal(err)
	}
	origTTY, origStdoutTTY, origHuh, origCombined, origAdv, origHost := initTTYFn, initStdoutTTYFn, wizardHuhFn, combinedFirstRunFn, runInitAdvancedForm, detectHostResourcesFn
	t.Cleanup(func() {
		initTTYFn, initStdoutTTYFn, wizardHuhFn, combinedFirstRunFn, runInitAdvancedForm, detectHostResourcesFn = origTTY, origStdoutTTY, origHuh, origCombined, origAdv, origHost
	})
	initTTYFn = func() bool { return true }
	initStdoutTTYFn = func() bool { return true }
	wizardHuhFn = func() bool { return true }
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	combinedFirstRunFn = func(initOptions, *bufio.Reader) (int, error) {
		t.Fatal("interactive init --advanced on an existing project must not repeat the 6-screen first-run wizard")
		return 1, nil
	}
	calls := 0
	runInitAdvancedForm = func(form *huh.Form) (bool, error) {
		calls++
		field := form.GetFocusedField()
		field.Focus()
		switch calls {
		case 1:
			// Option 0: isolation, Option 1: cpus.
			field.Update(tea.KeyPressMsg{Code: tea.KeyDown})
			field.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		case 2:
			// Clear seeded "2" and enter "4".
			field.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
			field.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
		case 3:
			return true, nil
		default:
			t.Fatal("unexpected extra advanced form")
		}
		return false, nil
	}
	code, err := initCmd([]string{"--advanced", "--root", root})
	if err != nil || code != 0 {
		t.Fatalf("interactive init --advanced on existing project failed: code=%d err=%v", code, err)
	}
	if calls != 3 {
		t.Fatalf("advanced form calls = %d, want 3", calls)
	}
	updated, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if updated.CPUs != 4 {
		t.Fatalf("updated CPUs = %d, want 4", updated.CPUs)
	}
	if updated.Model != initial.Model || len(updated.Models) != len(initial.Models) {
		t.Fatalf("existing model settings were not preserved: %+v", updated)
	}
}

// TestInitHelpNeedsNoTerminal pins that the help path is answered without a
// prompt, since it is the one thing a user reaches for when the questions are
// unclear.
func TestInitHelpNeedsNoTerminal(t *testing.T) {
	out := captureStdout(t, func() {
		if code, err := initCmd([]string{"--help"}); code != 0 || err != nil {
			t.Fatalf("init --help: code=%d err=%v", code, err)
		}
	})
	for _, want := range []string{"--root", "--isolation", "--replace", "Without a terminal"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the help must document %q: %q", want, out)
		}
	}
}

// TestIsTTYTreatsDevNullAsNonInteractive pins the script idiom: /dev/null is a
// character device, so a naive check calls it a terminal, and
// `init --yes < /dev/null` would then silently configure whatever directory
// the script happened to run from.
func TestIsTTYTreatsDevNullAsNonInteractive(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Skipf("cannot open %s: %v", os.DevNull, err)
	}
	defer func() { _ = devNull.Close() }()
	orig := os.Stdin
	os.Stdin = devNull
	defer func() { os.Stdin = orig }()
	if isTTY() {
		t.Fatalf("%s must not be reported as a terminal", os.DevNull)
	}
}

// TestInitSkipsQuestionsAnsweredByFlags pins that the flag surface and the
// prompts are one coherent path: a supplied flag is not re-asked, and the
// displayed default is the value that will actually be used.
func TestInitSkipsQuestionsAnsweredByFlags(t *testing.T) {
	stubCatalogueCheck(t, func(string, string) (string, error) { return "", nil })
	root := initTestProject(t)
	input := "\n\n\n" // harness default, then MCPs, then GitHub defaults to off
	out := captureStdout(t, func() {
		code, err := initRun(initOptions{
			Root: root, Runtime: "microsandbox", Isolation: "backend", Model: "openai-compatible/x",
			CPUs: 4, MemoryMB: 2048, CredentialRef: "openai-compatible:api.openai.com",
			Set: map[string]bool{"root": true, "runtime": true, "isolation": true, "model": true, "cpus": true, "memory-mb": true, "credential-ref": true, "skills": true, "skills-storage": true},
		}, bufio.NewReader(strings.NewReader(input)), true)
		if code != 0 || err != nil {
			t.Fatalf("initRun: code=%d err=%v", code, err)
		}
	})
	for _, asked := range []string{"root:", "sandbox [", "isolation [", "main model [", "CPUs [", "memory [", "Selected skills"} {
		if strings.Contains(out, asked) {
			t.Fatalf("a question already answered by a flag must not be asked (%q): %q", asked, out)
		}
	}
	if strings.Contains(out, "Apply?") || strings.Contains(out, "Appliquer ?") {
		t.Fatalf("no review screen may be shown (#333): %q", out)
	}
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	// The flag values are what got written: the prompt must not have been able
	// to override them, and no engine default may have leaked in.
	if pm.Isolation != "backend" || pm.CPUs != 4 || pm.MemoryMB != 2048 || pm.CredentialRef != "openai-compatible:api.openai.com" {
		t.Fatalf("manifest = %+v", pm)
	}
}

// TestInitLineEOFDoesNotApply pins that a closed input cancels the line
// wizard instead of applying defaults. Every other question is answered, so
// the harness prompt is the only one left: EOF there used to keep the default
// and reach the write, replacing an existing configuration under --replace
// without anyone re-confirming it (#333).
func TestInitLineEOFDoesNotApply(t *testing.T) {
	root := initTestProject(t)
	writeManifest(t, root, codebox.ProjectManifest{Runtime: "microsandbox", Isolation: "full", CPUs: 3, MemoryMB: 4096})
	before, err := os.ReadFile(codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	opts := initOptions{
		Root: root, Replace: true, Runtime: "microsandbox",
		Set: map[string]bool{"root": true, "runtime": true, "github": true, "skills": true, "skills-storage": true, "mcps": true},
	}
	code, err := initRun(opts, bufio.NewReader(strings.NewReader("")), true)
	if code == 0 || err == nil {
		t.Fatalf("EOF must cancel instead of applying: code=%d err=%v", code, err)
	}
	if !errors.Is(err, errInitNoAnswer) || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("the cancellation must return errInitNoAnswer and say nothing was saved: %v", err)
	}
	after, readErr := os.ReadFile(codebox.ProjectManifestPath(root))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(before) != string(after) {
		t.Fatal("EOF must leave the existing configuration untouched")
	}
}

// TestInitValidatesFlagsBeforeAsking pins that a bad flag value is reported
// immediately: making someone answer six prompts to learn about a typo is a
// needless cost.
func TestInitValidatesFlagsBeforeAsking(t *testing.T) {
	root := initTestProject(t)
	for _, tc := range []struct {
		name string
		opts initOptions
		want string
	}{
		{"bad runtime", initOptions{Root: root, Runtime: "podman", Set: map[string]bool{"root": true, "runtime": true}}, "microsandbox"},
		{"bad isolation", initOptions{Root: root, Isolation: "sometimes", Set: map[string]bool{"root": true, "isolation": true}}, "isolation"},
		{"zero cpus", initOptions{Root: root, CPUs: 0, Set: map[string]bool{"root": true, "cpus": true}}, "--cpus must be an integer from 1 to"},
		{"huge memory", initOptions{Root: root, MemoryMB: codebox.MaxSandboxMemoryMB + 1, Set: map[string]bool{"root": true, "memory-mb": true}}, "--memory-mb must be an integer from 1 to"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			_ = captureStdout(t, func() {
				_, err = initRun(tc.opts, bufio.NewReader(strings.NewReader("")), true)
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// TestParseInitArgsRejectsAFlagAsValue pins that `--root --yes` is a missing
// value, not a directory named "--yes".
func TestParseInitArgsRejectsAFlagAsValue(t *testing.T) {
	_, err := parseInitArgs([]string{"--root", "--yes"})
	if err == nil || !strings.Contains(err.Error(), "requires a value") {
		t.Fatalf("error = %v, want a missing-value error", err)
	}
}

// TestInitStopsOnAModelTheCatalogueDoesNotList pins both halves of the model
// rule at the CLI level: a listing that does not contain the model stops the
// setup (the answer must change), while an unreachable catalogue only warns.
func TestInitStopsOnAModelTheCatalogueDoesNotList(t *testing.T) {
	root := initTestProject(t)
	stubCatalogueCheck(t, func(string, string) (string, error) {
		return "", fmt.Errorf("model %q is not in the catalogue", "openai-compatible/gone")
	})
	var err error
	_ = captureStdout(t, func() {
		_, err = initRun(initOptions{Root: root, Model: "openai-compatible/gone", Yes: true, Set: map[string]bool{"root": true, "model": true}},
			bufio.NewReader(strings.NewReader("")), false)
	})
	if err == nil || !strings.Contains(err.Error(), "catalogue") {
		t.Fatalf("a model the catalogue does not list must stop the setup: %v", err)
	}
	if _, err := os.Stat(codebox.ProjectManifestPath(root)); !os.IsNotExist(err) {
		t.Fatalf("a refused model must leave nothing on disk (stat err = %v)", err)
	}

	// Unreachable catalogue: a warning, and the setup proceeds.
	stubCatalogueCheck(t, func(string, string) (string, error) {
		return "model saved without verification: catalogue is unreachable", nil
	})
	out := captureStdout(t, func() {
		code, err := initRun(initOptions{Root: root, Model: "openai-compatible/deepseek-v4-flash", Yes: true, Set: map[string]bool{"root": true, "model": true}},
			bufio.NewReader(strings.NewReader("")), false)
		if code != 0 || err != nil {
			t.Fatalf("initRun: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "without verification") {
		t.Fatalf("the warning must reach the user: %q", out)
	}
}

// TestInitRejectsATypedZero pins parity with the flag in the advanced
// settings screen (#170): an empty answer means "use the default", so a typed
// 0 is an out-of-range value — and the screen re-asks instead of aborting,
// so a typo never loses the answers already given.
func TestInitRejectsATypedZero(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalInstallHint := runtimeInstallHintFn
	runtimeInstallHintFn = func(codebox.Runtime) (bool, string) { return true, "" }
	t.Cleanup(func() { runtimeInstallHintFn = originalInstallHint })
	// root, harness, VM, skills, no-skill confirmation, storage, MCPs, GitHub,
	// then --advanced opens once: isolation, cpus "0" rejected then a kept
	// default, memory, main model, small model.
	input := strings.Join([]string{
		"", "", "", "y", "", "", "", // harness, VM, skills, no-skill confirmation, storage, MCPs, GitHub
		"", "0", "", "", "", "", // isolation, cpus "0" rejected then kept default, memory, main model, small model
	}, "\n") + "\n"
	out := captureStdout(t, func() {
		_, _ = initRun(initOptions{Advanced: true, Set: map[string]bool{"root": true}, Root: root}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if !strings.Contains(out, "At least 1 CPU.") {
		t.Fatalf("a typed 0 must be rejected in the advanced screen without leaving it: %q", out)
	}
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatalf("the run must apply once the advanced screen keeps its default: %v", err)
	}
	if pm.CPUs != 0 {
		t.Fatalf("a rejected 0 must leave the implicit default, got %d CPUs", pm.CPUs)
	}
}

// TestOfferProjectInitSkipsWhenConfigured pins the first rule: a project that
// already has a configuration is never asked about it, so a normal launch
// takes no new step.
func TestOfferProjectInitSkipsWhenConfigured(t *testing.T) {
	root := initTestProject(t)
	if _, err := (codebox.InitWizard{}).Plan(codebox.InitAnswers{Root: root}); err != nil {
		t.Fatal(err)
	}
	if code, err := initRun(initOptions{Root: root, Yes: true, Set: map[string]bool{"root": true}},
		bufio.NewReader(strings.NewReader("")), false); err != nil || code != 0 {
		t.Fatalf("precondition: init must write a manifest: code=%d err=%v", code, err)
	}
	configured, code, err := offerProjectInit(root, parsedArgs{action: "attach"})
	if !configured || code != 0 || err != nil {
		t.Fatalf("a configured project must proceed: configured=%v code=%d err=%v", configured, code, err)
	}
}

func clearLaunchChoiceEnv(t *testing.T) {
	t.Helper()
	// The launch offer correctly treats exported CODEBOX_* choices as supplied
	// answers. These tests exercise the no-env path, so isolate them from a
	// developer shell that may export CODEBOX_RUNTIME, CODEBOX_AGENT, or CODEBOX_ISOLATION.
	t.Setenv("CODEBOX_RUNTIME", "")
	t.Setenv("CODEBOX_AGENT", "")
	t.Setenv("CODEBOX_ISOLATION", "")
}

// TestOfferProjectInitWithNoTerminalNamesTheCommand pins the non-TTY contract
// on the launch path: nothing waits, and the failure says exactly what to run.
func TestOfferProjectInitWithNoTerminalNamesTheCommand(t *testing.T) {
	clearLaunchChoiceEnv(t)
	root := initTestProject(t)
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Skipf("cannot open %s: %v", os.DevNull, err)
	}
	defer func() { _ = devNull.Close() }()
	orig := os.Stdin
	os.Stdin = devNull
	defer func() { os.Stdin = orig }()

	configured, code, err := offerProjectInit(root, parsedArgs{action: "attach"})
	if configured {
		t.Fatal("an unconfigured project must not proceed silently without a terminal")
	}
	if code != 1 || err == nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	for _, want := range []string{"--root", "--yes", codebox.ProjectManifestPath(root)} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the failure must mention %q: %v", want, err)
		}
	}
	if _, err := os.Stat(codebox.ProjectManifestPath(root)); !os.IsNotExist(err) {
		t.Fatalf("nothing may be written without an answer (stat err = %v)", err)
	}
}

// TestOfferProjectInitRespectsExplicitChoices pins that a launch already
// carrying its own runtime, agent, or isolation flags is not asked to
// configure a project: those flags are the answer the offer would collect.
func TestOfferProjectInitRespectsExplicitChoices(t *testing.T) {
	clearLaunchChoiceEnv(t)
	root := initTestProject(t)
	for _, parsed := range []parsedArgs{
		{action: "start", runtime: "agent-vm"},
		{action: "start", agent: "pi"},
		{action: "start", isolation: "backend"},
	} {
		configured, _, err := offerProjectInit(root, parsed)
		if !configured || err != nil {
			t.Fatalf("an explicit choice must skip the offer: configured=%v err=%v", configured, err)
		}
	}
}

// TestOfferProjectInitAppliesWhatItWrote pins that accepting the offer is not
// cosmetic: the manifest written by the offer is what the launch then applies.
func TestOfferProjectInitAppliesWhatItWrote(t *testing.T) {
	clearLaunchChoiceEnv(t)
	stubCombinedFirstRunLegacy(t)
	stubCatalogueCheck(t, func(string, string) (string, error) { return "", nil })
	stubProjectSkills(t)
	root := initTestProject(t)
	// harness, VM, skills, no-skill confirmation, storage, MCPs, GitHub.
	// The offer no longer adds separate confirmation and intro prompts (#461).
	input := "\n\n\ny\n\nchrome-devtools\n\n"
	devNullLike := bufio.NewReader(strings.NewReader(input))

	// Drive the offer with the same answers a user would give.
	var configured bool
	var err error
	_ = captureStdout(t, func() {
		configured, _, err = offerProjectInitWithReader(root, parsedArgs{action: "attach"}, devNullLike, true)
	})
	if err != nil || !configured {
		t.Fatalf("the offer must go through: configured=%v err=%v", configured, err)
	}
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatalf("the offer must write the manifest: %v", err)
	}
	if strings.Join(pm.MCPConnectors, ",") != "chrome-devtools" {
		t.Fatalf("MCP connectors = %v, want the answer given to the offer", pm.MCPConnectors)
	}
	runtimeChoice, isolationChoice := projectRuntimeIsolation(root)
	if runtimeChoice != codebox.RuntimeMicrosandbox || isolationChoice != codebox.IsolationFull {
		t.Fatalf("the launch must resolve what the offer wrote: %q / %q", runtimeChoice, isolationChoice)
	}
}

// TestOfferProjectInitSkipsWhenTheEnvironmentDecides pins that a choice made
// through the documented CODEBOX_* environment variables counts as an answer:
// a CI run exporting CODEBOX_RUNTIME, CODEBOX_AGENT, or CODEBOX_ISOLATION has
// no terminal to be asked with, and asking anyway would turn a working launch
// into a failure.
func TestOfferProjectInitSkipsWhenTheEnvironmentDecides(t *testing.T) {
	for _, tc := range []struct {
		env, val string
	}{
		{"CODEBOX_RUNTIME", "microsandbox"},
		{"CODEBOX_AGENT", "pi"},
		{"CODEBOX_ISOLATION", "backend"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			clearLaunchChoiceEnv(t)
			root := initTestProject(t)
			t.Setenv(tc.env, tc.val)
			devNull, err := os.Open(os.DevNull)
			if err != nil {
				t.Skipf("cannot open %s: %v", os.DevNull, err)
			}
			defer func() { _ = devNull.Close() }()
			orig := os.Stdin
			os.Stdin = devNull
			defer func() { os.Stdin = orig }()

			configured, code, err := offerProjectInit(root, parsedArgs{action: "start"})
			if !configured || code != 0 || err != nil {
				t.Fatalf("an environment-carried choice must skip the offer: configured=%v code=%d err=%v", configured, code, err)
			}
		})
	}
	// An empty exported value selects nothing, so it is not a choice.
	root := initTestProject(t)
	clearLaunchChoiceEnv(t)
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Skipf("cannot open %s: %v", os.DevNull, err)
	}
	defer func() { _ = devNull.Close() }()
	orig := os.Stdin
	os.Stdin = devNull
	defer func() { os.Stdin = orig }()
	if configured, _, _ := offerProjectInit(root, parsedArgs{action: "start"}); configured {
		t.Fatal("an empty exported value must not silently stand in for a configuration")
	}
}

// TestOfferProjectInitWarnsOnABrokenManifest pins that a manifest the launch
// cannot read is not passed over in silence: the launch readers tolerate the
// error, so this is the only place holding it.
func TestOfferProjectInitWarnsOnABrokenManifest(t *testing.T) {
	root := initTestProject(t)
	if err := os.MkdirAll(filepath.Dir(codebox.ProjectManifestPath(root)), 0o755); err != nil {
		t.Fatal(err)
	}
	// A secret-looking field is rejected by the reader, like a broken one.
	if err := os.WriteFile(codebox.ProjectManifestPath(root), []byte(`{"schemaVersion":1,"apiKey":"leak"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var configured bool
	var err error
	stderr := captureStderr(t, func() {
		configured, _, err = offerProjectInit(root, parsedArgs{action: "attach"})
	})
	if err != nil || !configured {
		t.Fatalf("a broken manifest must not block the launch: configured=%v err=%v", configured, err)
	}
	if !strings.Contains(stderr, "is unreadable") || !strings.Contains(stderr, "--replace") {
		t.Fatalf("the user must be told the manifest is ignored and how to fix it: %q", stderr)
	}
	// And the broken file is left alone: the offer must not replace it.
	raw, readErr := os.ReadFile(codebox.ProjectManifestPath(root))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(raw), "leak") {
		t.Fatalf("the offer must not rewrite the manifest: %s", raw)
	}
}

// TestIsLaunchActionPinsTheGuestBuildingSet keeps the one action set the launch
// flow shares from drifting: the offer, the malformed-config gate and the guest
// sizing gate all key off it, and a read-only action must never be gated on a
// configuration the user may have come to inspect because it is broken.
func TestIsLaunchActionPinsTheGuestBuildingSet(t *testing.T) {
	for _, action := range []string{"attach", "start", "restart", "recreate"} {
		if !isLaunchAction(action) {
			t.Fatalf("%q builds a guest and must be a launch action", action)
		}
	}
	for _, action := range []string{"stop", "logs", "shell", "check", "doctor", "clean", "help", "version", "config", "auth", "bindings", "workspace", "init", "trust", "models"} {
		if isLaunchAction(action) {
			t.Fatalf("%q does not build a guest and must not be gated on the project configuration", action)
		}
	}
}

// TestGitHubRightsMessagesAreDistinct pins the #169 case-4 criterion that the
// four failure causes are told apart on screen, in plain language, and that no
// internal term leaks into any of them.
func TestGitHubRightsMessagesAreDistinct(t *testing.T) {
	remote := codebox.GitHubRemote{URL: "https://github.com/etalab-ia/mon-projet.git", Repo: "etalab-ia/mon-projet"}
	cases := []struct {
		rights codebox.GitHubRepoRights
		want   string
	}{
		{codebox.GitHubRepoRightsNoAccess, "Your token does not have access to etalab-ia/mon-projet. Add this repo to the token on GitHub."},
		{codebox.GitHubRepoRightsInsufficient, "Your token does not have the required permissions. It needs read and write access to Contents and Pull requests."},
		{codebox.GitHubRepoRightsOrgPending, "Organization etalab-ia has not yet approved your token."},
		{codebox.GitHubRepoRightsInvalid, "Your token is no longer accepted by GitHub."},
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		got := gitHubRightsMessage(codebox.GitHubProjectStatus{Remote: remote, HasOrigin: true, HasToken: true, Rights: tc.rights})
		if !strings.Contains(got, tc.want) {
			t.Fatalf("rights %v message = %q, want it to contain %q", tc.rights, got, tc.want)
		}
		if seen[got] {
			t.Fatalf("rights %v shares its message with another cause: %q", tc.rights, got)
		}
		seen[got] = true
	}
}

// TestGitHubScreensAvoidInternalTerms pins the #169 criterion that no internal
// term appears in any of the four screens or their transcript. The terms are
// the ones the epic names: the guest, a grant, the secret proxy, a binding, and
// the workflow nickname the earlier screens used.
func TestGitHubScreensAvoidInternalTerms(t *testing.T) {
	remote := codebox.GitHubRemote{URL: "https://github.com/etalab-ia/mon-projet.git", Repo: "etalab-ia/mon-projet"}
	screens := []string{
		gitHubApprovedScreen(codebox.GitHubProjectStatus{Remote: remote, HasOrigin: true, HasToken: true, Login: "kaaloo", Rights: codebox.GitHubRepoRightsOK}, "[5/5] GitHub (optional)"),
		gitHubNoOriginScreen("[5/5] GitHub (optional)"),
		gitHubNoTokenScreen(codebox.GitHubProjectStatus{Remote: remote, HasOrigin: true}, "[5/5] GitHub (optional)"),
		gitHubInsufficientScreen(codebox.GitHubProjectStatus{Remote: remote, HasOrigin: true, HasToken: true, Rights: codebox.GitHubRepoRightsOrgPending}, "[5/5] GitHub (optional)"),
		gitHubStoreErrorScreen(errors.New("secret-service locked"), "[5/5] GitHub (optional)"),
		gitHubRuntimeScreen(codebox.RuntimeAgentVM, "[5/5] GitHub (optional)"),
	}
	// The failure surfaces reach the user too, so they are held to the same
	// register as the screens themselves.
	for _, rights := range []codebox.GitHubRepoRights{
		codebox.GitHubRepoRightsNoAccess, codebox.GitHubRepoRightsInsufficient,
		codebox.GitHubRepoRightsOrgPending, codebox.GitHubRepoRightsSSO,
		codebox.GitHubRepoRightsInvalid, codebox.GitHubRepoRightsUnknown,
	} {
		screens = append(screens, gitHubRightsMessage(codebox.GitHubProjectStatus{Remote: remote, HasOrigin: true, HasToken: true, Rights: rights}))
	}
	forbidden := []string{"guest", "grant", "granted", "secret proxy", "binding", "workflow", "P09", "P22", "token approval"}
	for _, screen := range screens {
		lower := strings.ToLower(screen)
		for _, term := range forbidden {
			if strings.Contains(lower, strings.ToLower(term)) {
				t.Fatalf("screen uses the internal term %q:\n%s", term, screen)
			}
		}
	}
}

// TestInitRendersGitHubStepAfterSkillsAndMCP pins the on-screen step order:
// the GitHub screen must not be printed before skills and MCP. A displayed
// root does not suppress the beginner counters (#312).
func TestInitRendersGitHubStepAfterSkillsAndMCP(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	input := strings.Join([]string{"", "", "", "", "", "", "", "", "", "", "", ""}, "\n") + "\n"
	var (
		code int
		err  error
	)
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if code != 0 || err != nil {
		t.Fatalf("initRun: code=%d err=%v out=\n%s", code, err, out)
	}
	skillsAt := strings.Index(out, "Skills (optional)")
	mcpAt := strings.Index(out, codebox.MCPStepTitle())
	githubAt := strings.Index(out, "[5/5] GitHub (optional)")
	if skillsAt < 0 || mcpAt < 0 || githubAt < 0 {
		t.Fatalf("all three step screens must be rendered (skills %d, MCP %d, GitHub %d):\n%s", skillsAt, mcpAt, githubAt, out)
	}
	if !(skillsAt < mcpAt && mcpAt < githubAt) {
		t.Fatalf("step order must be skills then MCP then GitHub, got skills %d, MCP %d, GitHub %d", skillsAt, mcpAt, githubAt)
	}
}

// TestGitHubApprovedScreenWithoutLogin pins the fallback when GitHub reports a
// valid token but no login: the screen must still read as a completed check,
// never as "account ," with an empty name.
func TestGitHubApprovedScreenWithoutLogin(t *testing.T) {
	remote := codebox.GitHubRemote{URL: "https://github.com/etalab-ia/mon-projet.git", Repo: "etalab-ia/mon-projet"}
	screen := gitHubApprovedScreen(codebox.GitHubProjectStatus{Remote: remote, HasOrigin: true, HasToken: true, Login: "", Rights: codebox.GitHubRepoRightsOK}, "[5/5] GitHub (optional)")
	if strings.Contains(screen, "account ,") || strings.Contains(screen, "account  ,") {
		t.Fatalf("an unknown login must not render an empty account name:\n%s", screen)
	}
	if !strings.Contains(screen, "permissions verified on this repo ✅") {
		t.Fatalf("the verified check must still be stated:\n%s", screen)
	}
}

// TestInitReopensQuestionsWhenGitHubChangesBeforeWriting pins #155 for the
// interactive path: if the GitHub situation changes between the answer and the
// write (a token revoked meanwhile), the run reopens the questions with the
// answers intact instead of failing after the last screen. Only a
// non-interactive run fails outright, because it has nobody to re-ask.
func TestInitReopensQuestionsWhenGitHubChangesBeforeWriting(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })
	originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
	probes := 0
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		probes++
		// The step's own probes (there is one per screen) approve; the
		// pre-write re-check finds the token no longer usable.
		if probes == 1 {
			return codebox.GitHubProjectStatus{
				Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
				HasOrigin: true,
				HasToken:  true,
				Login:     "kai",
				Rights:    codebox.GitHubRepoRightsOK,
			}
		}
		return codebox.GitHubProjectStatus{
			Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin: true,
			HasToken:  true,
			Login:     "kai",
			Rights:    codebox.GitHubRepoRightsInvalid,
		}
	}
	approved := false
	approveGitHubForProjectFn = func(string) error { approved = true; return nil }
	t.Cleanup(func() { githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove })

	// First pass: harness, VM, skills, no-skill confirmation, storage, MCPs,
	// then Yes to GitHub. The pre-write re-check then finds it unusable, so the
	// questions reopen (harness and VM included) and the second pass continues
	// without GitHub.
	input := strings.Join([]string{
		"", "", "", "y", "", "", "y",
		"", "", "", "y", "", "", "c",
	}, "\n") + "\n"
	var (
		code int
		err  error
	)
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if !strings.Contains(out, "The GitHub status changed since your answer") {
		t.Fatalf("the changed situation must be explained and the questions reopened:\n%s", out)
	}
	if code != 0 || err != nil {
		t.Fatalf("a reopened run must still finish: code=%d err=%v out=\n%s", code, err, out)
	}
	if approved {
		t.Fatal("no approval may be recorded when the re-check never approved")
	}
}

func TestInitReopensGitHubAfterAdvancedEdit(t *testing.T) {
	root := initTestProject(t)
	originalProbe, originalApprove := githubInitProbeFn, approveGitHubForProjectFn
	t.Cleanup(func() { githubInitProbeFn, approveGitHubForProjectFn = originalProbe, originalApprove })
	probes := 0
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		probes++
		if probes > 4 {
			t.Fatal("GitHub retry did not return to the questions")
		}
		rights := codebox.GitHubRepoRightsOK
		if probes > 2 {
			rights = codebox.GitHubRepoRightsInvalid
		}
		return codebox.GitHubProjectStatus{Remote: codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"}, HasOrigin: true, HasToken: true, Login: "owner", Rights: rights}
	}
	approveGitHubForProjectFn = func(string) error { t.Fatal("revoked credential must not be approved"); return nil }
	// Harness and VM defaults, GitHub yes, then --advanced opens once
	// (isolation, CPU=3, memory, model, small model). The re-check then reopens
	// the questions (harness and VM again, no approval) and the run applies.
	input := "\n\no\n\n3\n\n\n\n\n\nc\n"
	opts := initOptions{Root: root, Advanced: true, Set: map[string]bool{"root": true, "skills": true, "skills-storage": true, "mcps": true}}
	code, err := initRun(opts, bufio.NewReader(strings.NewReader(input)), true)
	if err != nil || code != 0 {
		t.Fatalf("GitHub retry after advanced failed: code=%d err=%v", code, err)
	}
	got, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil || got.CPUs != 3 {
		t.Fatalf("advanced edit lost during GitHub retry: %+v, %v", got, err)
	}
	if probes != 4 {
		t.Fatalf("expected initial step, two checks and reopened GitHub, got %d probes", probes)
	}
}

// TestInitGitHubStepExplainsUnsupportedRuntime pins the #155 class of failure on
// the runtime axis: the GitHub workflow needs Microsandbox, so choosing
// agent-vm and then approving it used to fail only at the end, discarding every
// answer. The step now states the limitation on its own screen and the run
// completes without an approval.
func TestInitGitHubStepExplainsUnsupportedRuntime(t *testing.T) {
	const runtimeName = "agent-vm"
	root := initTestProject(t)
	stubProjectSkills(t)
	originalApprove := approveGitHubForProjectFn
	approved := false
	approveGitHubForProjectFn = func(string) error { approved = true; return nil }
	t.Cleanup(func() { approveGitHubForProjectFn = originalApprove })

	// Skills, no-skill confirmation, storage, MCPs, GitHub, apply.
	input := strings.Join([]string{"", "", "", "", "", "", ""}, "\n") + "\n"
	opts := initOptions{
		Root: root, Runtime: runtimeName, Replace: true,
		Set: map[string]bool{"root": true, "runtime": true},
	}
	var (
		code int
		err  error
	)
	out := captureStdout(t, func() {
		code, err = initRun(opts, bufio.NewReader(strings.NewReader(input)), true)
	})
	// agent-vm is macOS/Linux only, so on Windows the run is refused before
	// the GitHub step for an unrelated reason. Asserting here would
	// only pin that gate, not this screen.
	if runtime.GOOS == "windows" {
		return
	}
	if code != 0 || err != nil {
		t.Fatalf("choosing %s then continuing must complete the run: code=%d err=%v out=\n%s", runtimeName, code, err, out)
	}
	if !strings.Contains(out, "is not available with "+runtimeName) {
		t.Fatalf("the screen must name the runtime limitation:\n%s", out)
	}
	if approved {
		t.Fatal("no approval may be recorded for a runtime that cannot support it")
	}
	if _, statErr := os.Stat(codebox.ProjectManifestPath(root)); statErr != nil {
		t.Fatalf("the project must still be configured: %v", statErr)
	}
}

// TestInitGitHubFlagFailsInsteadOfReopening pins the --github escape hatch: with
// the flag set the GitHub step never runs, so reopening the questions on a
// failed re-check would re-ask everything and block again, forever. The flag
// path must fail once with the cause named.
func TestInitGitHubFlagFailsInsteadOfReopening(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalProbe := githubInitProbeFn
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		return codebox.GitHubProjectStatus{
			Remote:    codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin: true,
			HasToken:  true,
			Login:     "kai",
			Rights:    codebox.GitHubRepoRightsInvalid,
		}
	}
	t.Cleanup(func() { githubInitProbeFn = originalProbe })

	input := strings.Repeat("\n", 20)
	var (
		code int
		err  error
	)
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, GitHub: true, Set: map[string]bool{"root": true, "github": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if code == 0 || err == nil {
		t.Fatalf("--github with unusable rights must fail: code=%d err=%v\n%s", code, err, out)
	}
	if strings.Count(out, "Reopening the questions") > 0 {
		t.Fatalf("--github must not reopen the questions: it would loop forever\n%s", out)
	}
	if _, statErr := os.Stat(codebox.ProjectManifestPath(root)); statErr == nil {
		t.Fatal("nothing may be written when the re-check blocks")
	}
}

// TestInitLockedStoreOffersContinuingWithoutGitHub pins that an unreadable
// credential store is a screen with a way out, not an abort: GitHub is
// optional, so a locked keychain must not cost every other answer.
func TestInitLockedStoreOffersContinuingWithoutGitHub(t *testing.T) {
	root := initTestProject(t)
	stubProjectSkills(t)
	originalProbe := githubInitProbeFn
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus {
		return codebox.GitHubProjectStatus{
			Remote:     codebox.GitHubRemote{URL: "https://github.com/owner/repo.git", Repo: "owner/repo"},
			HasOrigin:  true,
			TokenError: errors.New("secret-service locked"),
		}
	}
	t.Cleanup(func() { githubInitProbeFn = originalProbe })

	// Eleven blank answers reach the GitHub screen; Enter continues without it.
	input := strings.Repeat("\n", 14)
	var (
		code int
		err  error
	)
	out := captureStdout(t, func() {
		code, err = initRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(input)), true)
	})
	if code != 0 || err != nil {
		t.Fatalf("a locked store must not abort the run: code=%d err=%v\n%s", code, err, out)
	}
	// The sentence wraps across two lines in the rendered screen, so match a
	// phrase that stays on one line.
	if !strings.Contains(out, "locked") || !strings.Contains(out, "Continue without GitHub") {
		t.Fatalf("the store screen must explain the lock and offer a way out:\n%s", out)
	}
	if strings.Contains(out, "No GitHub token is stored") {
		t.Fatalf("a locked store must not be reported as a missing token:\n%s", out)
	}
	if _, statErr := os.Stat(codebox.ProjectManifestPath(root)); statErr != nil {
		t.Fatalf("the project must still be configured: %v", statErr)
	}
}

// TestGitHubAccountLabelAlwaysNamesSomething pins the shared label: an accepted
// token with no reported login must still read as a completed check in both
// UIs, never as "account ,".
func TestGitHubAccountLabelAlwaysNamesSomething(t *testing.T) {
	withLogin := codebox.GitHubProjectStatus{Login: "kai"}
	if got := gitHubAccountLabel(withLogin); got != "account kai" {
		t.Fatalf("label with login = %q", got)
	}
	withoutLogin := codebox.GitHubProjectStatus{}
	if got := gitHubAccountLabel(withoutLogin); got != "token accepted" {
		t.Fatalf("label without login = %q", got)
	}
	if strings.Contains(gitHubAccountLabel(withoutLogin), "account") {
		t.Fatal("an unknown login must not render an empty account name")
	}
}

// TestGitHubRightsMessageCoversEveryCause pins that each rights verdict has its
// own sentence and its own remedy: a throttled probe must not tell the user to
// change a token, and SSO must not tell them to wait for an approval.
func TestGitHubRightsMessageCoversEveryCause(t *testing.T) {
	remote := codebox.GitHubRemote{URL: "https://github.com/etalab-ia/mon-projet.git", Repo: "etalab-ia/mon-projet"}
	cases := map[codebox.GitHubRepoRights][]string{
		codebox.GitHubRepoRightsNoAccess:     {"access"},
		codebox.GitHubRepoRightsInsufficient: {"Contents", "Pull requests"},
		codebox.GitHubRepoRightsOrgPending:   {"not yet approved"},
		codebox.GitHubRepoRightsSSO:          {"Single sign-on"},
		codebox.GitHubRepoRightsInvalid:      {"no longer accepted"},
		codebox.GitHubRepoRightsUnknown:      {"network"},
	}
	seen := make(map[string]codebox.GitHubRepoRights, len(cases))
	for rights, wants := range cases {
		msg := gitHubRightsMessage(codebox.GitHubProjectStatus{Remote: remote, HasOrigin: true, HasToken: true, Rights: rights})
		for _, want := range wants {
			if !strings.Contains(msg, want) {
				t.Fatalf("rights %d message %q must mention %q", rights, msg, want)
			}
		}
		if prev, dup := seen[msg]; dup {
			t.Fatalf("rights %d and %d share a message: %q", prev, rights, msg)
		}
		seen[msg] = rights
	}
}

// TestInitIntroOmitsLegacyRuntimes: the default intro presents Microsandbox
// only; agent-vm stays explained in the advanced settings (#312).
func TestInitIntroOmitsLegacyRuntimes(t *testing.T) {
	out := captureStdout(t, func() {
		if !printInitIntro(t.TempDir(), bufio.NewReader(strings.NewReader("\n"))) {
			t.Fatal("the intro must accept Enter")
		}
	})
	for _, unwanted := range []string{"Tart", "agent-vm"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("the default intro must not name %s:\n%s", unwanted, out)
		}
	}
	if !strings.Contains(out, "advanced settings") {
		t.Errorf("the intro must point at the advanced settings for the other runtimes:\n%s", out)
	}
	if !strings.Contains(out, ".env") {
		t.Errorf("the .env filtering note must stay in the intro:\n%s", out)
	}
}

// TestInitStepPrefixCounters pins the counter rule (#312, renumbered to five
// steps by #333): the beginner path numbers the steps, and any flag-provided
// expert setting hides the numbers instead of showing a misleading one.
func TestInitStepPrefixCounters(t *testing.T) {
	assertBeginner := func(name string, opts initOptions) {
		t.Helper()
		if got := initHarnessStepTitle(opts); got != "[1/5] Agent" {
			t.Errorf("%s: harness title = %q", name, got)
		}
		if got := initVMStepTitle(opts); got != "[2/5] Sandbox" {
			t.Errorf("%s: VM title = %q", name, got)
		}
		if got := initSkillsStepTitle(opts); got != "[3/5] " {
			t.Errorf("%s: skills prefix = %q", name, got)
		}
		if got := initMCPStepTitle(opts); got != "[4/5] MCP (optional)" {
			t.Errorf("%s: MCP title = %q", name, got)
		}
		if got := initGitHubStepTitle(opts); got != "[5/5] GitHub (optional)" {
			t.Errorf("%s: GitHub title = %q", name, got)
		}
	}
	assertBeginner("no options", initOptions{Set: map[string]bool{}})
	displayed := initOptionsWithDisplayedRoot(initOptions{Set: map[string]bool{}})
	if !displayed.Set["root"] {
		t.Fatal("the displayed root must still be recorded in the options")
	}
	assertBeginner("displayed root", displayed)
	assertBeginner("explicit root", initOptions{Set: map[string]bool{"root": true}})
	for _, field := range []string{"runtime", "github", "model", "skills", "mcps"} {
		expert := initOptions{Set: map[string]bool{field: true}}
		if got := initSkillsStepTitle(expert); got != "" {
			t.Errorf("with --%s, skills prefix = %q, want no counter", field, got)
		}
		if got := initMCPStepTitle(expert); got != "MCP (optional)" {
			t.Errorf("with --%s, MCP title = %q, want no counter", field, got)
		}
		if got := initGitHubStepTitle(expert); got != "GitHub (optional)" {
			t.Errorf("with --%s, GitHub title = %q, want no counter", field, got)
		}
	}
}

// Rerunning init on a configured project must preserve its agent unless the
// user says otherwise: a non-interactive `init --replace --yes` used to write
// OpenCode back over a Pi project, because the harness was the one project
// setting the wizard never reseeded from the manifest.
func TestSeedInitAnswersFromManifestKeepsTheHarness(t *testing.T) {
	root := initTestProject(t)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		Runtime: "microsandbox", Isolation: "full", Model: "openai-compatible/qwen3-coder", Harness: "pi",
	}); err != nil {
		t.Fatal(err)
	}

	seeded := seedInitAnswersFromManifest(initOptions{Root: root}, codebox.InitAnswers{Root: root})
	if seeded.Harness != "pi" {
		t.Fatalf("seeded harness = %q, want the manifest's pi", seeded.Harness)
	}
	if seeded.Model != "openai-compatible/qwen3-coder" || seeded.Isolation != "full" {
		t.Fatalf("the rest of the manifest must still be seeded: %+v", seeded)
	}

	// An explicit --harness is the user's answer and must win. The flag
	// reaches the answers before seeding, so that is what the answers carry.
	flagged := seedInitAnswersFromManifest(
		initOptions{Root: root, Harness: "opencode", Set: map[string]bool{"harness": true}},
		codebox.InitAnswers{Root: root, Harness: "opencode"})
	if flagged.Harness != "opencode" {
		t.Fatalf("an explicit --harness was overwritten by the manifest: %q", flagged.Harness)
	}

	// A root without a manifest leaves the answer empty, so the wizard asks
	// rather than inheriting the previous project's agent.
	other := initTestProject(t)
	empty := seedInitAnswersFromManifest(initOptions{}, codebox.InitAnswers{Root: other, Harness: "pi"})
	if empty.Harness != "" {
		t.Fatalf("a project change carried the previous harness over: %q", empty.Harness)
	}
}

type stubInitGitHubStore struct {
	kind   string
	stored map[codebox.CredentialKind]string
}

func (s *stubInitGitHubStore) Kind() string                 { return s.kind }
func (s *stubInitGitHubStore) Verify(context.Context) error { return nil }
func (s *stubInitGitHubStore) Put(_ context.Context, kind codebox.CredentialKind, value string) error {
	if s.stored == nil {
		s.stored = map[codebox.CredentialKind]string{}
	}
	s.stored[kind] = value
	return nil
}

// TestInitGitHubAddWizardStoresWithoutEmptyStateDirOrJournal pins #509: adding
// a GitHub token inside `codebox init` must populate StateDir (avoiding
// `mkdir : no such file or directory`), record the credential store in StateDir
// rather than CWD, and skip writing setup-journal.json so standalone init never
// reopens setup on the next launch.
func TestInitGitHubAddWizardStoresWithoutEmptyStateDirOrJournal(t *testing.T) {
	stateDir := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Chdir(cwd)

	w := initGitHubAddWizard()
	if w.StateDir == "" {
		t.Fatal("initGitHubAddWizard left StateDir empty")
	}
	if !w.SkipJournal {
		t.Fatal("initGitHubAddWizard must set SkipJournal")
	}
	store := &stubInitGitHubStore{kind: "keychain"}
	w.Store = func(context.Context) (codebox.SetupStore, error) { return store, nil }

	if err := w.PutCredential(context.Background(), codebox.CredentialGithub, "github_pat_test_value"); err != nil {
		t.Fatalf("PutCredential failed: %v", err)
	}
	if store.stored[codebox.CredentialGithub] != "github_pat_test_value" {
		t.Fatalf("token was not stored: %+v", store.stored)
	}
	if got := codebox.RecordedCredentialStoreForKind(w.StateDir, codebox.CredentialGithub); got != "keychain" {
		t.Fatalf("recorded store = %q, want keychain", got)
	}
	if _, err := os.Stat(filepath.Join(w.StateDir, "setup-journal.json")); !os.IsNotExist(err) {
		t.Fatalf("standalone init GitHub token add must not create setup-journal.json: err=%v", err)
	}
	entries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("PutCredential created stray files in CWD: %v", entries)
	}
}

func TestGitHubTokenLoopAcceptsTokenAndLegacyWording(t *testing.T) {
	for _, input := range []string{"add a token now\n", "add\n", "ajouter un token maintenant\n", "ajouter un jeton maintenant\n", "a\n"} {
		addNow, err := gitHubTokenLoop(bufio.NewReader(strings.NewReader(input)))
		if err != nil || !addNow {
			t.Fatalf("gitHubTokenLoop(%q) = (%v, %v), want (true, nil)", input, addNow, err)
		}
	}
	for _, input := range []string{"later\n", "l\n", "plus tard\n", "p\n"} {
		addNow, err := gitHubTokenLoop(bufio.NewReader(strings.NewReader(input)))
		if err != nil || addNow {
			t.Fatalf("gitHubTokenLoop(%q) = (%v, %v), want (false, nil)", input, addNow, err)
		}
	}
}

func TestInitRunReplaceRegeneratesLegacyV8Manifest(t *testing.T) {
	setupTestEnv(t)
	origHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = origHostResources })

	root := t.TempDir()
	if err := os.MkdirAll(codebox.ProjectStateDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	manifestPath := codebox.ProjectManifestPath(root)
	legacyV8 := []byte(`{"schemaVersion":8,"runtime":"microsandbox","harness":"opencode","isolation":"full"}`)
	if err := os.WriteFile(manifestPath, legacyV8, 0o644); err != nil {
		t.Fatal(err)
	}

	// Without --replace, initRun must fail closed on legacy v8.
	optsNoReplace, err := parseInitArgs([]string{
		"--root", root, "--runtime", "microsandbox", "--agent", "opencode",
		"--isolation", "full", "--clear-skills", "--clear-mcps", "--yes",
	})
	if err != nil {
		t.Fatal(err)
	}
	code, err := initRun(optsNoReplace, bufio.NewReader(strings.NewReader("")), false)
	if code == 0 || !errors.Is(err, codebox.ErrLegacySchema) {
		t.Fatalf("initRun without --replace = (%d, %v), want ErrLegacySchema", code, err)
	}

	// With --replace --yes, initRun must regenerate a valid v9 manifest.
	optsReplace, err := parseInitArgs([]string{
		"--root", root, "--runtime", "microsandbox", "--agent", "opencode",
		"--isolation", "full", "--clear-skills", "--clear-mcps", "--replace", "--yes",
	})
	if err != nil {
		t.Fatal(err)
	}
	code, err = initRun(optsReplace, bufio.NewReader(strings.NewReader("")), false)
	if code != 0 || err != nil {
		t.Fatalf("initRun with --replace --yes = (%d, %v), want (0, nil)", code, err)
	}
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, manifestPath)
	if err != nil {
		t.Fatalf("ReadProjectManifest after --replace failed: %v", err)
	}
	if pm.SchemaVersion != 9 || pm.Runtime != "microsandbox" || pm.Harness != "opencode" {
		t.Fatalf("unexpected regenerated manifest: %+v", pm)
	}
}

func TestRunForwardsGlobalPluginFlagsToInit(t *testing.T) {
	setupTestEnv(t)
	origHostResources := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = origHostResources })
	origTTY := initTTYFn
	initTTYFn = func() bool { return false }
	t.Cleanup(func() { initTTYFn = origTTY })

	root := t.TempDir()
	code, err := run([]string{
		"--agent", "pi",
		"--runtime", "microsandbox",
		"--isolation", "full",
		"init", "--root", root, "--clear-skills", "--clear-mcps", "--yes",
	})
	if code != 0 || err != nil {
		t.Fatalf("run(--agent pi ... init): code=%d err=%v", code, err)
	}
	pm, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatalf("ReadProjectManifest: %v", err)
	}
	if pm.Harness != "pi" || pm.Runtime != "microsandbox" || pm.Isolation != "full" {
		t.Fatalf("global flags were not forwarded to init: %+v", pm)
	}

	// Conflicting global and subcommand --agent flags must be rejected.
	code, err = run([]string{
		"--agent", "pi",
		"init", "--agent", "opencode", "--root", root, "--replace", "--yes",
	})
	if code != 2 || err == nil {
		t.Fatalf("conflicting --agent flags = (%d, %v), want (2, error)", code, err)
	}
}

func TestCatalogueValidationResolvesCustomOpenAICompatibleInstance(t *testing.T) {
	setupTestEnv(t)
	origFetch := catalogueModelFetchFn
	t.Cleanup(func() { catalogueModelFetchFn = origFetch })

	t.Setenv(codebox.OpenAICompatibleAPIKeyEnv, "default-openai-key")
	t.Setenv("CODEBOX_PROVIDER_OPENROUTER_API_KEY", "openrouter-key")

	openRouterPS := codebox.ProviderSettings{
		ID:      "openrouter",
		Kind:    codebox.ProviderOpenAICompatible,
		Name:    "OpenRouter",
		BaseURL: "https://openrouter.ai/api/v1",
	}
	defaultOpenAIPS := codebox.ProviderSettings{
		ID:      "openai-compatible",
		Kind:    codebox.ProviderOpenAICompatible,
		Name:    codebox.DefaultOpenAICompatibleName,
		BaseURL: codebox.DefaultOpenAICompatibleBaseURL,
	}
	customLocalPS := codebox.ProviderSettings{
		ID:      "ollama",
		Kind:    codebox.ProviderLocal,
		Name:    "Ollama",
		BaseURL: "http://127.0.0.1:11434/v1",
	}

	type fetchCall struct {
		url    string
		apiKey string
	}
	var calls []fetchCall
	catalogueModelFetchFn = func(_ context.Context, _ *http.Client, apiKey, url string) (codebox.Catalogue, error) {
		calls = append(calls, fetchCall{url: url, apiKey: apiKey})
		switch url {
		case "https://openrouter.ai/api/v1/models":
			return codebox.Catalogue{
				Models: []codebox.CatalogueModel{
					{ID: "gpt-4.1", Type: "text-generation"},
					{ID: "anthropic/claude-sonnet", Type: "text-generation"},
					{ID: "text-embedding-3-small", Type: "embedding"},
				},
			}, nil
		case codebox.DefaultOpenAICompatibleCatalogueURL():
			return codebox.Catalogue{
				Models: []codebox.CatalogueModel{
					{ID: "gpt-4.1-mini", Type: "text-generation"},
				},
			}, nil
		default:
			t.Errorf("unexpected catalogue fetch URL %q", url)
			return codebox.Catalogue{}, nil
		}
	}

	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("custom-only openrouter instance validates stripped model ID against openrouter catalogue", func(t *testing.T) {
		calls = nil
		if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
			SchemaVersion: 3,
			Providers:     []codebox.ProviderSettings{openRouterPS},
		}); err != nil {
			t.Fatal(err)
		}
		root := initTestProject(t)

		for _, validModel := range []string{"openrouter/gpt-4.1", "openrouter/anthropic/claude-sonnet"} {
			warn, err := catalogueModelWarningForRoot(root, validModel)
			if err != nil || warn != "" {
				t.Fatalf("catalogueModelWarningForRoot(%q) = (%q, %v), want (\"\", nil)", validModel, warn, err)
			}
		}
		if _, err := catalogueModelWarningForRoot(root, "openrouter/missing-model"); err == nil {
			t.Fatal("expected absent custom-instance model to be rejected")
		}
		if _, err := catalogueModelWarningForRoot(root, "openrouter/text-embedding-3-small"); err == nil {
			t.Fatal("expected non-chat custom-instance model to be rejected")
		}
		for i, c := range calls {
			if c.url != "https://openrouter.ai/api/v1/models" || c.apiKey != "openrouter-key" {
				t.Fatalf("fetch[%d] = %+v, want openrouter URL and openrouter-key", i, c)
			}
		}

		// End-to-end initRun must accept the custom-instance default returned by firstRunDefaultModel.
		origHost := detectHostResourcesFn
		detectHostResourcesFn = func() (codebox.HostResources, error) {
			return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
		}
		t.Cleanup(func() { detectHostResourcesFn = origHost })
		opts := initOptions{
			Root:         root,
			DefaultModel: "openrouter/gpt-4.1",
			Providers:    []codebox.ProviderSettings{openRouterPS},
			Yes:          true,
			Set:          map[string]bool{"root": true, "providers": true, "github": true, "skills": true, "skills-storage": true, "mcps": true},
		}
		code, err := initRun(opts, bufio.NewReader(strings.NewReader("")), false)
		if code != 0 || err != nil {
			t.Fatalf("initRun(openrouter/gpt-4.1) = (%d, %v), want (0, nil)", code, err)
		}
	})

	t.Run("multi-instance routes each model to its own endpoint and credential", func(t *testing.T) {
		for _, order := range [][]codebox.ProviderSettings{
			{defaultOpenAIPS, openRouterPS, customLocalPS},
			{openRouterPS, defaultOpenAIPS, customLocalPS},
		} {
			calls = nil
			if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
				SchemaVersion: 3,
				Providers:     order,
			}); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()

			warn, err := catalogueModelWarningForRoot(root, "openrouter/gpt-4.1")
			if err != nil || warn != "" {
				t.Fatalf("order %+v: openrouter/gpt-4.1 = (%q, %v), want (\"\", nil)", order, warn, err)
			}
			if len(calls) != 1 || calls[0].url != "https://openrouter.ai/api/v1/models" || calls[0].apiKey != "openrouter-key" {
				t.Fatalf("order %+v: openrouter calls = %+v, want single openrouter fetch with openrouter-key", order, calls)
			}

			calls = nil
			warn, err = catalogueModelWarningForRoot(root, "openai-compatible/gpt-4.1-mini")
			if err != nil || warn != "" {
				t.Fatalf("order %+v: openai-compatible/gpt-4.1-mini = (%q, %v), want (\"\", nil)", order, warn, err)
			}
			if len(calls) > 0 && (calls[0].url != codebox.DefaultOpenAICompatibleCatalogueURL() || calls[0].apiKey != "default-openai-key") {
				t.Fatalf("order %+v: default openai calls = %+v, want default URL and default-openai-key", order, calls)
			}

			// Custom non-OpenAI instance (ollama) must NOT trigger OpenAI-compatible validation.
			calls = nil
			warn, err = catalogueModelWarningForRoot(root, "ollama/qwen2.5:3b")
			if err != nil || warn != "" {
				t.Fatalf("order %+v: ollama/qwen2.5:3b = (%q, %v), want (\"\", nil)", order, warn, err)
			}
			if len(calls) != 0 {
				t.Fatalf("order %+v: custom local model triggered OpenAI-compatible fetch: %+v", order, calls)
			}
		}
	})

	t.Run("re-init replacing project providers validates against new providers instead of stale manifest", func(t *testing.T) {
		calls = nil
		if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
			SchemaVersion: 3,
			Providers:     []codebox.ProviderSettings{defaultOpenAIPS, openRouterPS},
		}); err != nil {
			t.Fatal(err)
		}
		root := initTestProject(t)
		writeManifest(t, root, codebox.ProjectManifest{
			Runtime:   "microsandbox",
			Isolation: "full",
			Model:     "openai-compatible/gpt-4.1-mini",
			Providers: []codebox.ProviderSettings{defaultOpenAIPS},
		})
		origHost := detectHostResourcesFn
		detectHostResourcesFn = func() (codebox.HostResources, error) {
			return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
		}
		t.Cleanup(func() { detectHostResourcesFn = origHost })

		opts := initOptions{
			Root:         root,
			Replace:      true,
			Yes:          true,
			DefaultModel: "openrouter/gpt-4.1",
			Providers:    []codebox.ProviderSettings{openRouterPS},
			Set:          map[string]bool{"root": true, "providers": true, "github": true, "skills": true, "skills-storage": true, "mcps": true},
		}
		code, err := initRun(opts, bufio.NewReader(strings.NewReader("")), false)
		if code != 0 || err != nil {
			t.Fatalf("initRun(replace->openrouter) = (%d, %v), want (0, nil)", code, err)
		}
		pm, readErr := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if pm.Model != "openrouter/gpt-4.1" {
			t.Fatalf("manifest.Model = %q, want openrouter/gpt-4.1", pm.Model)
		}
	})
}

func TestInitLocalizationENAndFR(t *testing.T) {
	remote := codebox.GitHubRemote{URL: "https://github.com/etalab-ia/mon-projet.git", Repo: "etalab-ia/mon-projet"}
	statusOK := codebox.GitHubProjectStatus{Remote: remote, HasOrigin: true, HasToken: true, Login: "kai", Rights: codebox.GitHubRepoRightsOK}

	t.Run("English rendering", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		usage := captureStdout(t, func() { initUsage() })
		for _, want := range []string{"Usage: codebox init [options]", "Without a terminal"} {
			if !strings.Contains(usage, want) {
				t.Errorf("EN initUsage missing %q:\n%s", want, usage)
			}
		}

		intro := captureStdout(t, func() {
			printInitIntro(t.TempDir(), bufio.NewReader(strings.NewReader("\n")))
		})
		if !strings.Contains(intro, "Project configuration:") || !strings.Contains(intro, "Press Enter to begin") {
			t.Errorf("EN printInitIntro unexpected:\n%s", intro)
		}

		if got := initSkillsCountLabel(1); got != "1 skill selected." {
			t.Errorf("EN initSkillsCountLabel(1) = %q", got)
		}
		if got := initSkillsCountLabel(2); got != "2 skills selected." {
			t.Errorf("EN initSkillsCountLabel(2) = %q", got)
		}
		if got := isolationDisplayName(codebox.IsolationFull); got != "full" {
			t.Errorf("EN isolationDisplayName(full) = %q", got)
		}
		if got := isolationDisplayName(codebox.IsolationBackend); got != "partial" {
			t.Errorf("EN isolationDisplayName(backend) = %q", got)
		}
		if got := gitHubAccountLabel(statusOK); got != "account kai" {
			t.Errorf("EN gitHubAccountLabel = %q", got)
		}
		if got := errInitNoAnswer.Error(); got != "no answer; nothing was saved" {
			t.Errorf("EN errInitNoAnswer = %q", got)
		}
		if !errors.Is(errInitNoAnswer, errInitNoAnswer) {
			t.Error("errInitNoAnswer sentinel identity broken")
		}
	})

	t.Run("French rendering", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		usage := captureStdout(t, func() { initUsage() })
		for _, want := range []string{"Usage : codebox init [options]", "Sans terminal"} {
			if !strings.Contains(usage, want) {
				t.Errorf("FR initUsage missing %q:\n%s", want, usage)
			}
		}

		intro := captureStdout(t, func() {
			printInitIntro(t.TempDir(), bufio.NewReader(strings.NewReader("\n")))
		})
		if !strings.Contains(intro, "Configuration du projet :") || !strings.Contains(intro, "Appuyez sur Entrée pour commencer") {
			t.Errorf("FR printInitIntro unexpected:\n%s", intro)
		}

		origCheck, origSetup := initProviderCredentialCheckFn, runInitSetupFn
		initProviderCredentialCheckFn = func() error { return codebox.ErrCredentialNotFound }
		runInitSetupFn = func(bool) (int, error) { return 0, nil }
		t.Cleanup(func() { initProviderCredentialCheckFn, runInitSetupFn = origCheck, origSetup })
		setupOut := captureStdout(t, func() {
			_, _, _ = ensureInitSetup(bufio.NewReader(strings.NewReader("n\n")))
		})
		if !strings.Contains(setupOut, "[O/n]") || !strings.Contains(setupOut, "Vous pourrez lancer 'codebox setup'") {
			t.Errorf("FR ensureInitSetup unexpected:\n%s", setupOut)
		}

		if got := initSkillsCountLabel(1); got != "1 skill sélectionnée." {
			t.Errorf("FR initSkillsCountLabel(1) = %q", got)
		}
		if got := initSkillsCountLabel(2); got != "2 skills sélectionnées." {
			t.Errorf("FR initSkillsCountLabel(2) = %q", got)
		}
		if got := isolationDisplayName(codebox.IsolationFull); got != "complet" {
			t.Errorf("FR isolationDisplayName(full) = %q", got)
		}
		if got := isolationDisplayName(codebox.IsolationBackend); got != "partiel" {
			t.Errorf("FR isolationDisplayName(backend) = %q", got)
		}
		if got := gitHubAccountLabel(statusOK); got != "compte kai" {
			t.Errorf("FR gitHubAccountLabel = %q", got)
		}
		if screen := gitHubApprovedScreen(statusOK, "[5/5] GitHub (facultatif)"); !strings.Contains(screen, "droits vérifiés sur ce repo ✅") {
			t.Errorf("FR gitHubApprovedScreen unexpected:\n%s", screen)
		}
		if got := errInitNoAnswer.Error(); got != "aucune réponse ; rien n'a été enregistré" {
			t.Errorf("FR errInitNoAnswer = %q", got)
		}
	})

	t.Run("interactive inputs accept EN and FR in any locale", func(t *testing.T) {
		for _, loc := range i18n.SupportedTags() {
			i18ntest.UseLocale(t, loc)
			for _, v := range []string{"none", "off", "aucun", "aucune", "NONE", "AUCUN"} {
				if !isClearLocalServerValue(v) || !isClearSelectionValue(v) {
					t.Errorf("locale %v: %q must clear selection/local-server", loc, v)
				}
			}
			_ = captureStdout(t, func() {
				for _, yes := range []string{"y\n", "yes\n", "o\n", "oui\n"} {
					ok, err := gitHubYesDefault(bufio.NewReader(strings.NewReader(yes)))
					if err != nil || !ok {
						t.Errorf("locale %v: gitHubYesDefault(%q) = (%v, %v), want (true, nil)", loc, yes, ok, err)
					}
					if !promptNoMCPConfirmation(bufio.NewReader(strings.NewReader(yes))) {
						t.Errorf("locale %v: promptNoMCPConfirmation(%q) = false, want true", loc, yes)
					}
					proceed, err := confirmNoInitSkills(bufio.NewReader(strings.NewReader(yes)))
					if err != nil || !proceed {
						t.Errorf("locale %v: confirmNoInitSkills(%q) = (%v, %v), want (true, nil)", loc, yes, proceed, err)
					}
				}
				for _, no := range []string{"n\n", "no\n", "non\n"} {
					ok, err := gitHubYesDefault(bufio.NewReader(strings.NewReader(no)))
					if err != nil || ok {
						t.Errorf("locale %v: gitHubYesDefault(%q) = (%v, %v), want (false, nil)", loc, no, ok, err)
					}
					if promptNoMCPConfirmation(bufio.NewReader(strings.NewReader(no))) {
						t.Errorf("locale %v: promptNoMCPConfirmation(%q) = true, want false", loc, no)
					}
					proceed, err := confirmNoInitSkills(bufio.NewReader(strings.NewReader(no)))
					if err != nil || proceed {
						t.Errorf("locale %v: confirmNoInitSkills(%q) = (%v, %v), want (false, nil)", loc, no, proceed, err)
					}
				}
				for _, cont := range []string{"continue\n", "continuer\n", "c\n"} {
					quit, err := gitHubContinueLoop(bufio.NewReader(strings.NewReader(cont)))
					if err != nil || quit {
						t.Errorf("locale %v: gitHubContinueLoop(%q) = (%v, %v), want (false, nil)", loc, cont, quit, err)
					}
				}
				for _, q := range []string{"q\n", "quit\n", "quitter\n"} {
					quit, err := gitHubContinueLoop(bufio.NewReader(strings.NewReader(q)))
					if err != nil || !quit {
						t.Errorf("locale %v: gitHubContinueLoop(%q) = (%v, %v), want (true, nil)", loc, q, quit, err)
					}
				}
				for _, r := range []string{"r\n", "recheck\n", "reverify\n", "revérifier\n"} {
					recheck, err := gitHubRightsLoop(bufio.NewReader(strings.NewReader(r)))
					if err != nil || !recheck {
						t.Errorf("locale %v: gitHubRightsLoop(%q) = (%v, %v), want (true, nil)", loc, r, recheck, err)
					}
				}
			})
		}
	})
}
