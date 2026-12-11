//go:build !windows

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
)

var (
	builtCodeboxBin string
	repoRootDir     string
)

func TestMain(m *testing.M) {
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: resolve working directory: %v\n", err)
		os.Exit(2)
	}
	appsCodeboxDir := filepath.Clean(filepath.Join(wd, "..", ".."))
	repoRootDir = filepath.Clean(filepath.Join(appsCodeboxDir, "..", ".."))

	binDir, err := os.MkdirTemp("", "codebox-e2e-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: create temp bin dir: %v\n", err)
		os.Exit(2)
	}
	builtCodeboxBin = filepath.Join(binDir, "codebox")
	build := exec.Command("go", "build", "-o", builtCodeboxBin, "./cmd/codebox")
	build.Dir = appsCodeboxDir
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "e2e: build real codebox binary failed: %v\n%s\n", err, string(out))
		_ = os.RemoveAll(binDir)
		os.Exit(1)
	}

	code := m.Run()
	_ = os.RemoveAll(binDir)
	os.Exit(code)
}

// TestE2EPipedInstallHomeDirGuardAndRecovery exercises the real `curl | sh`
// piped installer seam into the real compiled `codebox` binary when invoked
// from `$HOME`. It verifies:
//   - scripts/install.sh resolves a real PTY slave device and invokes bare `codebox`
//   - the real binary renders Huh step [1/6] with the `$HOME` confirmation guard
//   - pressing Enter selects default `Non` and aborts cleanly
//   - scripts/install.sh checks real `codebox setup --check-complete` (exit 1)
//     and prints the unfinished-setup recovery hint with `~/.local/bin/codebox`
func TestE2EPipedInstallHomeDirGuardAndRecovery(t *testing.T) {
	env := newJourneyEnv(t)
	fakeBin := makeFakeCurlBin(t, env.root, builtCodeboxBin)

	session := startPipedInstallerPTY(t, env, env.home, fakeBin)
	_ = session.waitForAll(20*time.Second, "home directory (~)", "No")
	session.write("\r") // default answer is No

	exitCode, fullOut := session.waitExit(15 * time.Second)
	if exitCode == 0 {
		t.Fatalf("expected non-zero exit when aborting in $HOME, got 0:\n%s", fullOut)
	}
	for _, want := range []string{
		"Installing codebox",
		"Starting setup...",
		"[1/6] Welcome to codebox",
		"configuration cancelled",
		"codebox is installed, but setup is not complete.",
		"Resume anytime: ~/.local/bin/codebox",
	} {
		if !strings.Contains(fullOut, want) {
			t.Errorf("piped install in $HOME missing %q:\n%s", want, fullOut)
		}
	}
	if _, err := os.Stat(codebox.ProjectManifestPath(env.home)); !os.IsNotExist(err) {
		t.Fatalf("aborted $HOME launch must not create a project manifest (stat err=%v)", err)
	}
}

// TestE2EPipedInstallAlreadyConfiguredPreservesSetup verifies that when the
// machine setup is already complete (`codebox setup --check-complete` exits 0),
// a piped `curl | sh` install installs the binary and preserves the existing
// configuration without reopening the first-run wizard.
func TestE2EPipedInstallAlreadyConfiguredPreservesSetup(t *testing.T) {
	env := newJourneyEnv(t)
	seedCompletedMachine(t, env)
	project := initGitProject(t, filepath.Join(env.root, "already-setup-proj"))
	fakeBin := makeFakeCurlBin(t, env.root, builtCodeboxBin)

	session := startPipedInstallerPTY(t, env, project, fakeBin)
	exitCode, fullOut := session.waitExit(20 * time.Second)
	if exitCode != 0 {
		t.Fatalf("piped install on already-configured machine exited %d:\n%s", exitCode, fullOut)
	}
	for _, want := range []string{
		"Installing codebox",
		"Installed to ~/.local/bin/codebox",
		"Existing configuration kept.",
	} {
		if !strings.Contains(fullOut, want) {
			t.Errorf("already-configured install output missing %q:\n%s", want, fullOut)
		}
	}
	if strings.Contains(fullOut, "Starting setup...") {
		t.Errorf("already-configured install unexpectedly launched first-run setup:\n%s", fullOut)
	}
}

// TestE2EPipedInstallSixStepWizardAndPostSetupFailure exercises the full
// `curl | sh` -> real compiled `codebox` -> 6-step Huh wizard -> manifest write
// -> `CompleteSetup` -> launch failure -> `setup --check-complete` -> post-setup
// recovery message journey (#506, #560) inside a real PTY with zero mocks inside
// codebox.
func TestE2EPipedInstallSixStepWizardAndPostSetupFailure(t *testing.T) {
	env := newJourneyEnv(t)
	seedResumableSetupJournal(t, env)
	project := initGitProject(t, filepath.Join(env.root, "mon-projet"))
	fakeBin := makeFakeCurlBin(t, env.root, builtCodeboxBin)

	session := startPipedInstallerPTY(t, env, project, fakeBin)
	driveCombinedSixScreens(session, true, false)

	// Launch proceeds after writing `.codebox/project.json` and completing
	// machine setup, then exits non-zero because outbound network (runtime
	// download) is blocked in this hermetic test.
	exitCode, fullOut := session.waitExit(30 * time.Second)
	if exitCode == 0 {
		t.Fatalf("expected non-zero exit when runtime launch cannot download in offline test:\n%s", fullOut)
	}

	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(project))
	if err != nil {
		t.Fatalf("real 6-step wizard did not write a readable project manifest: %v\noutput:\n%s", err, fullOut)
	}
	if manifest.Runtime != "microsandbox" {
		t.Errorf("manifest.Runtime = %q, want microsandbox", manifest.Runtime)
	}
	if manifest.Isolation != "full" {
		t.Errorf("manifest.Isolation = %q, want full", manifest.Isolation)
	}
	if manifest.Harness != "" && manifest.Harness != "opencode" {
		t.Errorf("manifest.Harness = %q, want opencode (or empty default)", manifest.Harness)
	}
	if manifest.Model != "openai-compatible/gpt-4.1" {
		t.Errorf("manifest.Model = %q, want openai-compatible/gpt-4.1", manifest.Model)
	}
	if len(manifest.Providers) == 0 || manifest.Providers[0].Kind != codebox.ProviderOpenAICompatible {
		t.Errorf("manifest.Providers = %+v, want OpenAI-compatible provider", manifest.Providers)
	}

	// Verify the installed binary's setup completion probe agrees with install.sh.
	installedBin := filepath.Join(env.home, ".local", "bin", "codebox")
	if out, err := runCodebox(env, project, installedBin, "setup", "--check-complete"); err != nil {
		t.Fatalf("installed binary setup --check-complete failed after completed wizard: %v\n%s", err, out)
	}
	for _, want := range []string{
		"codebox is installed and configured, but startup failed.",
		"Relaunch it anytime: ~/.local/bin/codebox",
	} {
		if !strings.Contains(fullOut, want) {
			t.Errorf("post-setup launch failure missing %q:\n%s", want, fullOut)
		}
	}
	if strings.Contains(fullOut, "setup is not complete") {
		t.Errorf("post-setup launch failure falsely claimed setup is unfinished:\n%s", fullOut)
	}
}

// TestE2ERealBinaryInitReconfigureAndReplaceInPTY drives the real compiled
// `codebox init` and `codebox init --replace` flows inside a PTY against an
// already-configured project. This covers the real interactive init seam
// implicated in #563 so future changes to existing-project confirmation are
// verified end-to-end against real Huh screens and on-disk manifests.
func TestE2ERealBinaryInitReconfigureAndReplaceInPTY(t *testing.T) {
	env := newJourneyEnv(t)
	seedCompletedMachine(t, env)
	project := initGitProject(t, filepath.Join(env.root, "existing-project"))

	if out, err := runCodebox(env, project, builtCodeboxBin, "init", "--root", project, "--yes"); err != nil {
		t.Fatalf("initial codebox init --yes failed: %v\n%s", err, out)
	}
	initialBytes, err := os.ReadFile(codebox.ProjectManifestPath(project))
	if err != nil {
		t.Fatalf("read initial manifest: %v", err)
	}

	// Running `codebox init` without `--replace` asks upfront before running the
	// 6 screens (#563). Declining (n) exits cleanly without showing step [1/6]
	// or mutating `.codebox/project.json`.
	declineReplace := startCommandPTY(t, env, project, builtCodeboxBin, "init")
	_ = declineReplace.waitForAll(20*time.Second, "Replace the configuration?", "This project is already configured", "n No")
	declineReplace.write("n\r")
	code, out := declineReplace.waitExit(20 * time.Second)
	if code != 0 {
		t.Fatalf("declining upfront replacement failed (exit %d):\n%s", code, out)
	}
	if strings.Contains(out, "[1/6] Welcome to codebox") {
		t.Fatalf("declining upfront replacement still entered the 6-step wizard:\n%s", out)
	}
	afterDecline, err := os.ReadFile(codebox.ProjectManifestPath(project))
	if err != nil {
		t.Fatalf("read manifest after decline: %v", err)
	}
	if !bytes.Equal(initialBytes, afterDecline) {
		t.Fatalf("declining upfront replacement mutated project.json")
	}

	// Passing --lang fr renders the same interactive Huh prompt in French.
	declineFrench := startCommandPTY(t, env, project, builtCodeboxBin, "--lang", "fr", "init")
	_ = declineFrench.waitForAll(20*time.Second, "Remplacer la configuration ?", "Ce projet est déjà configuré", "n Non")
	declineFrench.write("n\r")
	code, out = declineFrench.waitExit(20 * time.Second)
	if code != 0 {
		t.Fatalf("declining French upfront replacement failed (exit %d):\n%s", code, out)
	}

	// Accepting the upfront confirmation proceeds through the 6 screens and
	// saves the updated manifest without losing choices at the end (#563).
	acceptReplace := startCommandPTY(t, env, project, builtCodeboxBin, "init")
	_ = acceptReplace.waitForAll(20*time.Second, "Replace the configuration?", "This project is already configured", "enter continue")
	acceptReplace.write("\r")
	driveCombinedSixScreens(acceptReplace, false, true)
	code, out = acceptReplace.waitExit(20 * time.Second)
	if code != 0 {
		t.Fatalf("codebox init after accepting upfront replacement failed (exit %d):\n%s", code, out)
	}
	updated, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(project))
	if err != nil {
		t.Fatalf("read replaced manifest: %v", err)
	}
	if updated.Harness != "pi" {
		t.Fatalf("updated manifest.Harness = %q, want pi\nPTY output:\n%s", updated.Harness, out)
	}

	// Running `codebox init --replace` skips the upfront confirmation and opens
	// step [1/6] directly.
	withReplace := startCommandPTY(t, env, project, builtCodeboxBin, "init", "--replace")
	driveCombinedSixScreens(withReplace, false, false)
	code, out = withReplace.waitExit(20 * time.Second)
	if code != 0 {
		t.Fatalf("codebox init --replace failed (exit %d):\n%s", code, out)
	}
	if strings.Contains(out, "Replace the configuration?") {
		t.Fatalf("codebox init --replace unexpectedly asked upfront confirmation:\n%s", out)
	}
}

// TestE2EDefaultProjectsPortSurfaceAndDotenvIsolation verifies two freshly
// initialized default projects through the real CLI binary:
//   - a synthetic `.env` canary is never loaded into `codebox auth status` or echoed
//   - `codebox ports list|add|remove` round-trips real manifest state cleanly
//   - both default projects produce readable, distinct manifests (exercising
//     the default-project seam referenced by #562)
func TestE2EDefaultProjectsPortSurfaceAndDotenvIsolation(t *testing.T) {
	env := newJourneyEnv(t)
	projectA := initGitProject(t, filepath.Join(env.root, "proj-a"))
	projectB := initGitProject(t, filepath.Join(env.root, "proj-b"))

	var instanceNames []string
	for _, dir := range []string{projectA, projectB} {
		if out, err := runCodebox(env, dir, builtCodeboxBin, "init", "--root", dir, "--yes"); err != nil {
			t.Fatalf("codebox init --yes in %s failed: %v\n%s", dir, err, out)
		}
		if _, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(dir)); err != nil {
			t.Fatalf("manifest unreadable in %s: %v", dir, err)
		}
		pc, err := codebox.DiscoverProject(dir)
		if err != nil {
			t.Fatalf("discover project %s: %v", dir, err)
		}
		instanceNames = append(instanceNames, pc.InstanceName())
	}
	if instanceNames[0] == instanceNames[1] {
		t.Fatalf("two distinct default projects resolved to the same instance name %q", instanceNames[0])
	}

	const secretCanary = "synthetic-dotenv-canary-must-never-load"
	const runtimeDotenvCanary = "dotenv-invalid-runtime-canary"
	const runtimeEnvCanary = "env-invalid-runtime-canary"
	dotenvContent := "OPENAI_COMPATIBLE_API_KEY=" + secretCanary + "\nCODEBOX_RUNTIME=" + runtimeDotenvCanary + "\n"
	if err := os.WriteFile(filepath.Join(projectA, ".env"), []byte(dotenvContent), 0o600); err != nil {
		t.Fatalf("write .env canary: %v", err)
	}

	// Positive control: explicitly setting CODEBOX_RUNTIME in the process
	// environment must be consumed by `codebox doctor` and rejected by the
	// runtime plugin registry.
	posEnv := env.withExtra("CODEBOX_RUNTIME=" + runtimeEnvCanary)
	posOut, posErr := runCodebox(posEnv, projectA, builtCodeboxBin, "doctor")
	if posErr == nil {
		t.Fatalf("positive control failed: codebox doctor accepted invalid CODEBOX_RUNTIME=%s:\n%s", runtimeEnvCanary, posOut)
	}
	if !strings.Contains(posOut, runtimeEnvCanary) || !strings.Contains(posOut, "microsandbox") {
		t.Fatalf("positive control output did not report registry rejection for %q:\n%s", runtimeEnvCanary, posOut)
	}

	// Negative assertion: with clean process env and CODEBOX_RUNTIME set only
	// inside `.env`, `codebox doctor` must NOT hit runtime rejection and must
	// never echo the dotenv secret canary.
	negOut, _ := runCodebox(env, projectA, builtCodeboxBin, "doctor")
	if strings.Contains(negOut, runtimeDotenvCanary) {
		t.Fatalf("codebox doctor implicitly loaded CODEBOX_RUNTIME from .env:\n%s", negOut)
	}
	if strings.Contains(negOut, secretCanary) {
		t.Fatalf("dotenv secret canary leaked into doctor output:\n%s", negOut)
	}

	// Verify the sealed native credential store adapter prevents host keychain
	// reads while still exercising `codebox auth status`.
	authOut, err := runCodebox(env, projectA, builtCodeboxBin, "auth", "status")
	if err != nil {
		t.Fatalf("codebox auth status failed: %v\n%s", err, authOut)
	}
	if strings.Contains(authOut, secretCanary) {
		t.Fatalf("dotenv canary leaked into auth status output:\n%s", authOut)
	}

	portsOut, err := runCodebox(env, projectA, builtCodeboxBin, "ports", "list")
	if err != nil {
		t.Fatalf("codebox ports list failed: %v\n%s", err, portsOut)
	}
	if strings.Contains(portsOut, secretCanary) {
		t.Fatalf("dotenv canary leaked into ports output:\n%s", portsOut)
	}
	if !strings.Contains(portsOut, "No preview ports published by default") {
		t.Errorf("unexpected default ports output:\n%s", portsOut)
	}

	if out, err := runCodebox(env, projectA, builtCodeboxBin, "ports", "add", "3100:3000"); err != nil {
		t.Fatalf("codebox ports add failed: %v\n%s", err, out)
	}
	portsOut, err = runCodebox(env, projectA, builtCodeboxBin, "ports", "list")
	if err != nil {
		t.Fatalf("codebox ports list after add failed: %v\n%s", err, portsOut)
	}
	if !strings.Contains(portsOut, "127.0.0.1:3100 -> sandbox:3000 (TCP)") {
		t.Errorf("ports list missing added mapping:\n%s", portsOut)
	}
	if out, err := runCodebox(env, projectA, builtCodeboxBin, "ports", "remove", "3100"); err != nil {
		t.Fatalf("codebox ports remove failed: %v\n%s", err, out)
	}
	portsOut, err = runCodebox(env, projectA, builtCodeboxBin, "ports", "list")
	if err != nil {
		t.Fatalf("codebox ports list after remove failed: %v\n%s", err, portsOut)
	}
	if !strings.Contains(portsOut, "No preview ports published by default") {
		t.Errorf("ports list after removing last mapping = %q, want empty notice", portsOut)
	}
}

// TestE2ENonTTYRefusesInteractiveWizardWithoutWrites verifies that both bare
// `codebox` and `codebox init` fail closed without writing `.codebox/project.json`
// when invoked without a TTY and without `--yes`.
func TestE2ENonTTYRefusesInteractiveWizardWithoutWrites(t *testing.T) {
	env := newJourneyEnv(t)
	project := initGitProject(t, filepath.Join(env.root, "headless-proj"))

	for _, args := range [][]string{nil, {"init", "--root", project}} {
		out, err := runCodebox(env, project, builtCodeboxBin, args...)
		if err == nil {
			t.Fatalf("codebox %v unexpectedly succeeded without a TTY:\n%s", args, out)
		}
		if !strings.Contains(out, "--yes") {
			t.Errorf("codebox %v non-TTY refusal did not suggest --yes:\n%s", args, out)
		}
		if _, statErr := os.Stat(codebox.ProjectManifestPath(project)); !os.IsNotExist(statErr) {
			t.Fatalf("codebox %v non-TTY refusal wrote a project manifest", args)
		}
	}
}

func driveCombinedSixScreens(session *ptySession, expectDefaultModelScreen, selectPi bool) {
	session.t.Helper()
	_ = session.waitForAll(20*time.Second, "[1/6] Welcome to codebox", "enter continue")
	session.write("\r")

	_ = session.waitForAll(15*time.Second, "[2/6] Provider and key", "enter continue")
	session.write("\r")

	_ = session.waitForAll(15*time.Second, "[2/6] Select models to use", "enter continue")
	session.write("\r")

	if expectDefaultModelScreen {
		_ = session.waitForAll(15*time.Second, "[2/6] Default model", "enter continue")
		session.write("\r")
	}

	_ = session.waitForAll(15*time.Second, "[3/6] Agent", "Pi", "enter continue")
	if selectPi {
		session.write("\x1b[B") // move cursor from OpenCode to Pi
	}
	session.write("\r")

	_ = session.waitForAll(15*time.Second, "[4/6] Sandbox", "enter continue")
	session.write("\r")

	// Offline test blocks GitHub skills catalogue fetches, so step [5/6] is
	// skipped gracefully and step [6/6] MCP follows directly.
	_ = session.waitForAll(15*time.Second, "[6/6] MCP (optional)", "enter continue")
	session.write("\r")
}

type journeyEnv struct {
	root string
	home string
	env  []string
}

func (e journeyEnv) withExtra(extra ...string) journeyEnv {
	merged := make([]string, 0, len(e.env)+len(extra))
	merged = append(merged, e.env...)
	merged = append(merged, extra...)
	return journeyEnv{root: e.root, home: e.home, env: merged}
}

func newJourneyEnv(t *testing.T) journeyEnv {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	sealedBin := filepath.Join(root, "sealed-bin")
	for _, dir := range []string{
		home,
		sealedBin,
		filepath.Join(home, ".config"),
		filepath.Join(home, ".local", "share"),
		filepath.Join(home, ".local", "state"),
		filepath.Join(home, ".cache"),
		filepath.Join(home, ".microsandbox"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	// Seal native host credential store CLIs so ordinary `go test ./...` runs
	// on a developer Mac or Linux desktop never read the real login Keychain /
	// gnome-keyring or block on an interactive OS keychain prompt.
	securityStub := "#!/bin/sh\nprintf 'security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.\\n' >&2\nexit 44\n"
	secretToolStub := "#!/bin/sh\nprintf 'secret-tool: Cannot autolaunch D-Bus without X11 $DISPLAY\\n' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(sealedBin, "security"), []byte(securityStub), 0o755); err != nil {
		t.Fatalf("write sealed security stub: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sealedBin, "secret-tool"), []byte(secretToolStub), 0o755); err != nil {
		t.Fatalf("write sealed secret-tool stub: %v", err)
	}

	gitConfig := "[user]\n\tname = Test User\n\temail = test@example.gouv.fr\n[init]\n\tdefaultBranch = main\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(gitConfig), 0o600); err != nil {
		t.Fatalf("write .gitconfig: %v", err)
	}

	basePath := os.Getenv("PATH")
	if basePath == "" {
		basePath = "/usr/local/bin:/usr/bin:/bin"
	}
	env := []string{
		"HOME=" + home,
		"USER=codebox-e2e",
		"LOGNAME=codebox-e2e",
		"PATH=" + sealedBin + ":" + filepath.Join(home, ".local", "bin") + ":" + basePath,
		"SHELL=/bin/zsh",
		"TERM=xterm-256color",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"MSB_HOME=" + filepath.Join(home, ".microsandbox"),
		"GIT_CONFIG_GLOBAL=" + filepath.Join(home, ".gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1",
		// Block all outbound HTTP/HTTPS fast (ECONNREFUSED) so no test ever
		// touches real remote inference or GitHub endpoints.
		"HTTP_PROXY=http://127.0.0.1:1",
		"HTTPS_PROXY=http://127.0.0.1:1",
		"NO_PROXY=127.0.0.1,localhost",
	}
	return journeyEnv{root: root, home: home, env: env}
}

func userConfigBaseFor(home string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support")
	}
	return filepath.Join(home, ".config")
}

func seedCompletedMachine(t *testing.T, env journeyEnv) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, builtCodeboxBin, "auth", "add", "openai-compatible", "--stdin", "--fallback")
	cmd.Dir = env.home
	cmd.Env = env.env
	cmd.Stdin = strings.NewReader("synthetic-e2e-openai-compat-key-not-a-secret\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed fallback OpenAI-compatible credential: %v\n%s", err, string(out))
	}

	settingsPath := filepath.Join(userConfigBaseFor(env.home), "codebox", "settings.json")
	settings := codebox.UserSettings{
		SchemaVersion:     3,
		DefaultModel:      "openai-compatible/deepseek-v4-flash",
		Models:            []string{"openai-compatible/deepseek-v4-flash"},
		Providers:         codebox.DefaultProviderSettings(),
		GitName:           "Test User",
		GitEmail:          "test@example.gouv.fr",
		StatsEnabled:      false,
		StatsConsentAsked: true,
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, settings); err != nil {
		t.Fatalf("write user settings: %v", err)
	}
	if out, err := runCodebox(env, env.home, builtCodeboxBin, "setup", "--check-complete"); err != nil {
		t.Fatalf("seeded machine setup --check-complete failed: %v\n%s", err, out)
	}
}

// seedResumableSetupJournal stores a synthetic OpenAI-compatible key in the
// consented file store and writes an in-progress setup journal past preflight,
// matching an interrupted first-run setup. Before launch,
// `codebox setup --check-complete` exits 1 so `install.sh` launches bare
// `codebox`; completing the 6-step wizard removes the journal so
// `setup --check-complete` exits 0 afterward.
func seedResumableSetupJournal(t *testing.T, env journeyEnv) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, builtCodeboxBin, "auth", "add", "openai-compatible", "--stdin", "--fallback")
	cmd.Dir = env.home
	cmd.Env = env.env
	cmd.Stdin = strings.NewReader("synthetic-e2e-openai-compat-key-not-a-secret\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed fallback OpenAI-compatible credential: %v\n%s", err, string(out))
	}

	stateDir := filepath.Join(env.home, ".local", "state", "codebox")
	journal := codebox.SetupJournal{
		SchemaVersion:   1,
		Stage:           codebox.StageCredential,
		CredentialKinds: []string{string(codebox.CredentialOpenAICompatible)},
		Platforms: []codebox.SetupPlatform{{
			Kind:    string(codebox.ProviderOpenAICompatible),
			Name:    codebox.DefaultOpenAICompatibleName,
			BaseURL: codebox.DefaultOpenAICompatibleBaseURL,
		}},
		StoreKind: "file",
		GitName:   "Test User",
		GitEmail:  "test@example.gouv.fr",
	}
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, journal); err != nil {
		t.Fatalf("write setup journal: %v", err)
	}
	if _, err := runCodebox(env, env.home, builtCodeboxBin, "setup", "--check-complete"); err == nil {
		t.Fatalf("precondition failed: setup --check-complete must fail while setup-journal.json exists")
	}
}

func initGitProject(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir project %s: %v", dir, err)
	}
	runGit := func(args ...string) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"HOME=" + filepath.Dir(dir),
			"PATH=" + os.Getenv("PATH"),
			"GIT_AUTHOR_NAME=Test User",
			"GIT_AUTHOR_EMAIL=test@example.gouv.fr",
			"GIT_COMMITTER_NAME=Test User",
			"GIT_COMMITTER_EMAIL=test@example.gouv.fr",
			"GIT_CONFIG_NOSYSTEM=1",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# e2e test project\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "init")
	return dir
}

func runCodebox(env journeyEnv, cwd, binary string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = cwd
	cmd.Env = env.env
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func makeFakeCurlBin(t *testing.T, root, binaryPath string) string {
	t.Helper()
	binBytes, err := os.ReadFile(binaryPath)
	if err != nil {
		t.Fatalf("read compiled codebox binary: %v", err)
	}
	sum := sha256.Sum256(binBytes)
	hexSum := hex.EncodeToString(sum[:])

	sumsPath := filepath.Join(root, "SHA256SUMS")
	var sums strings.Builder
	for _, asset := range []string{
		"codebox-linux-x64",
		"codebox-linux-arm64",
		"codebox-darwin-arm64",
	} {
		fmt.Fprintf(&sums, "%s  %s\n", hexSum, asset)
	}
	if err := os.WriteFile(sumsPath, []byte(sums.String()), 0o644); err != nil {
		t.Fatalf("write SHA256SUMS: %v", err)
	}

	fakeBin := filepath.Join(root, "fake-bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatalf("mkdir fake-bin: %v", err)
	}
	curlScript := fmt.Sprintf(`#!/bin/sh
set -eu
output=''
url=''
while [ "$#" -gt 0 ]; do
	case "$1" in
		-o|--output) output=$2; shift 2 ;;
		-w|--write-out) shift 2 ;;
		-*) shift ;;
		*) url=$1; shift ;;
	esac
done
case "$url" in
	*/releases/latest)
		printf 'https://github.com/etalab-ia/codebox/releases/tag/codebox-v9.9.9'
		;;
	*/SHA256SUMS)
		cp %q "$output"
		;;
	*/codebox-linux-x64|*/codebox-linux-arm64|*/codebox-darwin-arm64)
		cp %q "$output"
		;;
	*)
		printf 'unexpected curl URL in e2e test: %%s\n' "$url" >&2
		exit 22
		;;
esac
`, sumsPath, binaryPath)
	curlPath := filepath.Join(fakeBin, "curl")
	if err := os.WriteFile(curlPath, []byte(curlScript), 0o755); err != nil {
		t.Fatalf("write fake curl: %v", err)
	}
	return fakeBin
}

type ptySession struct {
	t          *testing.T
	cmd        *exec.Cmd
	ptmx       *os.File
	mu         sync.Mutex
	output     strings.Builder
	waited     int
	readerDone chan struct{}
	done       chan struct{}
	runErr     error
	closed     bool
}

func startCommandPTY(t *testing.T, env journeyEnv, cwd, binary string, args ...string) *ptySession {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = cwd
	cmd.Env = env.env
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 100, Rows: 32})
	if err != nil {
		t.Fatalf("start PTY for %s %v: %v", binary, args, err)
	}
	return attachPTYSession(t, cmd, ptmx)
}

func startPipedInstallerPTY(t *testing.T, env journeyEnv, cwd, fakeBin string) *ptySession {
	t.Helper()
	installerPath := filepath.Join(repoRootDir, "scripts", "install.sh")
	scriptBytes, err := os.ReadFile(installerPath)
	if err != nil {
		t.Fatalf("read scripts/install.sh: %v", err)
	}

	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatalf("open PTY pair: %v", err)
	}
	if err := pty.Setsize(ptmx, &pty.Winsize{Cols: 100, Rows: 32}); err != nil {
		_ = ptmx.Close()
		_ = pts.Close()
		t.Fatalf("set PTY size: %v", err)
	}

	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		_ = ptmx.Close()
		_ = pts.Close()
		t.Fatalf("create stdin pipe: %v", err)
	}

	cmdEnv := make([]string, 0, len(env.env)+2)
	for _, entry := range env.env {
		if strings.HasPrefix(entry, "PATH=") {
			cmdEnv = append(cmdEnv, "PATH="+fakeBin+":"+strings.TrimPrefix(entry, "PATH="))
			continue
		}
		cmdEnv = append(cmdEnv, entry)
	}
	cmdEnv = append(cmdEnv,
		"CODEBOX_NIXOS_MARKER="+filepath.Join(env.root, "absent-nixos"),
		"CODEBOX_NIX_LD_LOADER="+filepath.Join(env.root, "absent-nix-ld"),
	)

	cmd := exec.Command("/bin/sh")
	cmd.Dir = cwd
	cmd.Env = cmdEnv
	cmd.Stdin = pipeR
	cmd.Stdout = pts
	cmd.Stderr = pts
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    1, // stdout is the controlling PTY slave, matching `curl | sh`
	}

	if err := cmd.Start(); err != nil {
		_ = pipeR.Close()
		_ = pipeW.Close()
		_ = ptmx.Close()
		_ = pts.Close()
		t.Fatalf("start piped installer: %v", err)
	}
	_ = pipeR.Close()
	_ = pts.Close()

	go func() {
		_, _ = io.Copy(pipeW, bytes.NewReader(scriptBytes))
		_ = pipeW.Close()
	}()

	return attachPTYSession(t, cmd, ptmx)
}

func attachPTYSession(t *testing.T, cmd *exec.Cmd, ptmx *os.File) *ptySession {
	t.Helper()
	s := &ptySession{
		t:          t,
		cmd:        cmd,
		ptmx:       ptmx,
		readerDone: make(chan struct{}),
		done:       make(chan struct{}),
	}
	t.Cleanup(s.close)
	go s.readLoop()
	go func() {
		s.runErr = cmd.Wait()
		close(s.done)
	}()
	return s
}

func (s *ptySession) readLoop() {
	defer close(s.readerDone)
	buf := make([]byte, 4096)
	for {
		_ = s.ptmx.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.output.Write(buf[:n])
			s.mu.Unlock()
		}
		if err != nil && !os.IsTimeout(err) {
			return
		}
	}
}

func (s *ptySession) waitFor(fragment string, timeout time.Duration) string {
	return s.waitForAll(timeout, fragment)
}

func (s *ptySession) waitForAll(timeout time.Duration, fragments ...string) string {
	s.t.Helper()
	allPresent := func(view string) bool {
		for _, fragment := range fragments {
			if !strings.Contains(view, fragment) {
				return false
			}
		}
		return true
	}
	deadline := time.Now().Add(timeout)
	for {
		s.mu.Lock()
		raw := s.output.String()
		start := s.waited
		if start > len(raw) {
			start = len(raw)
		}
		view := ansi.Strip(raw[start:])
		s.mu.Unlock()
		if allPresent(view) {
			// Advance past the current raw length so the next prompt matches
			// newly rendered output rather than stale scrollback.
			s.mu.Lock()
			s.waited = len(raw)
			s.mu.Unlock()
			return view
		}
		select {
		case <-s.done:
			// Drain briefly so final buffered PTY bytes are visible in failure logs.
			time.Sleep(150 * time.Millisecond)
			s.mu.Lock()
			finalView := ansi.Strip(s.output.String()[start:])
			full := ansi.Strip(s.output.String())
			s.mu.Unlock()
			if allPresent(finalView) {
				return finalView
			}
			s.t.Fatalf("process exited (%v) before rendering %q\nfull PTY output:\n%s", s.runErr, fragments, full)
		default:
		}
		if time.Now().After(deadline) {
			s.mu.Lock()
			full := ansi.Strip(s.output.String())
			s.mu.Unlock()
			s.t.Fatalf("timed out after %s waiting for %q\nfull PTY output:\n%s", timeout, fragments, full)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (s *ptySession) write(input string) {
	s.t.Helper()
	if _, err := io.WriteString(s.ptmx, input); err != nil {
		s.t.Fatalf("write %q to PTY: %v", input, err)
	}
}

func (s *ptySession) waitExit(timeout time.Duration) (int, string) {
	s.t.Helper()
	select {
	case <-s.done:
	case <-time.After(timeout):
		_ = s.cmd.Process.Kill()
		<-s.done
		s.mu.Lock()
		full := ansi.Strip(s.output.String())
		s.mu.Unlock()
		s.t.Fatalf("process did not exit within %s\nfull PTY output:\n%s", timeout, full)
	}
	// Close the master side once the child has exited so the reader finishes cleanly.
	time.Sleep(150 * time.Millisecond)
	_ = s.ptmx.Close()
	<-s.readerDone
	s.closed = true

	s.mu.Lock()
	full := ansi.Strip(s.output.String())
	s.mu.Unlock()

	if s.runErr == nil {
		return 0, full
	}
	var exitErr *exec.ExitError
	if errors.As(s.runErr, &exitErr) {
		return exitErr.ExitCode(), full
	}
	s.t.Fatalf("unexpected process error: %v\noutput:\n%s", s.runErr, full)
	return -1, full
}

func (s *ptySession) close() {
	if s.closed {
		return
	}
	s.closed = true
	select {
	case <-s.done:
	default:
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		<-s.done
	}
	_ = s.ptmx.Close()
	<-s.readerDone
}
