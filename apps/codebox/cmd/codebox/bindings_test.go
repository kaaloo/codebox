package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

// TestParseOptionalBindingKindRejectsOpenAICompatible pins the Codex P2 on PR #87:
// `bindings revoke openai-compatible` must not strip the mandatory inference
// proxy registration, so the CLI validates the kind as an optional binding
// before touching approvals or runtime state.
func TestParseOptionalBindingKindRejectsOpenAICompatible(t *testing.T) {
	if _, err := codebox.ParseOptionalBindingKind("openai-compatible"); err == nil {
		t.Fatal("the required openai-compatible binding must be rejected")
	}
	if _, err := codebox.ParseOptionalBindingKind("gitlab"); err == nil {
		t.Fatal("an unknown kind must be rejected")
	}
	for _, ok := range []string{"github", "context7"} {
		if kind, err := codebox.ParseOptionalBindingKind(ok); err != nil || string(kind) != ok {
			t.Fatalf("optional kind %q: %q, %v", ok, kind, err)
		}
	}
}

// TestBindingsCmdRejectsRequiredKind covers the command surface itself, so a
// future refactor that bypasses the validation is caught here.
func TestBindingsCmdRejectsRequiredKind(t *testing.T) {
	for _, sub := range []string{"approve", "revoke"} {
		if code, err := bindingsCmd([]string{sub, "openai-compatible"}, "cb-test"); code != 2 || err == nil {
			t.Fatalf("bindings %s openai-compatible: code %d, err %v; want 2, error", sub, code, err)
		}
	}
}

func TestProjectGitHubRemoteRequiresHostLocalApproval(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://x-access-token:secret@github.com/owner/repo.git"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	project, err := codebox.DiscoverProject(root)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	remote, err := projectGitHubRemote(root, stateDir, project.InstanceName())
	if err != nil || remote.URL != "" {
		t.Fatalf("unapproved repository remote activated GitHub: remote=%#v err=%v", remote, err)
	}
	approvalPath := codebox.BindingApprovalsPath(stateDir, project.InstanceName())
	if err := codebox.ApproveBinding(codebox.DefaultFS, approvalPath, codebox.CredentialGithub); err != nil {
		t.Fatal(err)
	}
	remote, err = projectGitHubRemote(root, stateDir, project.InstanceName())
	if err != nil {
		t.Fatal(err)
	}
	if remote.URL != "https://github.com/owner/repo.git" || remote.Repo != "owner/repo" {
		t.Fatalf("approved origin = %#v", remote)
	}
}

// TestResolveCredentialRefReadsTheProjectRoot pins the Codex P1 on PR #87:
// invoked from a subdirectory of a worktree, the manifest must be read from
// the discovered project root, not from cwd, or the project's credentialRef
// is silently ignored and the user-level credential is injected instead.
func TestResolveCredentialRefReadsTheProjectRoot(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "pkg", "deep")
	if err := os.MkdirAll(codebox.ProjectStateDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := []byte(`{"schemaVersion":9,"providers":[{"id":"openai-compatible","kind":"openai-compatible","name":"OpenAI Compatible","baseURL":"https://api.openai.com/v1","credentialRef":"openai-compatible:api.openai.com"}]}` + "\n")
	if err := os.WriteFile(codebox.ProjectManifestPath(root), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	// From the project root the manifest is found.
	if got := resolveCredentialRef(root); got != "openai-compatible:api.openai.com" {
		t.Fatalf("root resolution = %q", got)
	}
	// The env override still wins.
	t.Setenv("CODEBOX_CREDENTIAL_REF", "env-key")
	if got := resolveCredentialRef(root); got != "env-key" {
		t.Fatalf("env override = %q", got)
	}
}

func TestBindingsRevokeRoutesThroughCoreRevokeInstanceBinding(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("LOCALAPPDATA", stateDir)

	instance := "cb-synth-binding"
	approvalsPath := codebox.BindingApprovalsPath(codebox.DefaultStateDir(), instance)
	if err := codebox.ApproveBinding(codebox.DefaultFS, approvalsPath, codebox.CredentialGithub); err != nil {
		t.Fatalf("ApproveBinding: %v", err)
	}

	synth := &syntheticRuntimePlugin{
		id:           "synthetic-proxy",
		transport:    plugins.SecretTransportProxy,
		revokeResult: plugins.RevokeResult{LiveRevoked: []string{instance}, RevokedEnvs: []string{"GITHUB_TOKEN"}},
	}
	reg := plugins.NewRegistry()
	if err := reg.RegisterRuntime(synth); err != nil {
		t.Fatalf("RegisterRuntime: %v", err)
	}
	inv := InvocationContext{Registry: reg}

	var code int
	var err error
	out := captureStdout(t, func() {
		code, err = bindingsCmdWithInvocation(inv, []string{"revoke", "github"}, instance)
	})
	if code != 0 || err != nil {
		t.Fatalf("bindingsCmdWithInvocation(revoke github) = (%d, %v), want (0, nil)", code, err)
	}
	if !strings.Contains(out, "Binding github revoked on running instance "+instance) {
		t.Fatalf("unexpected revoke output (en): %q", out)
	}
	approvals, err := codebox.ReadBindingApprovals(codebox.DefaultFS, approvalsPath)
	if err != nil {
		t.Fatalf("ReadBindingApprovals: %v", err)
	}
	if approvals.Approves(codebox.CredentialGithub) {
		t.Fatal("github approval should be removed after bindings revoke")
	}
	if len(synth.revokeLiveCalls) != 1 {
		t.Fatalf("expected 1 single-instance revoke call on synthetic proxy runtime, got %+v", synth.revokeLiveCalls)
	}
	call := synth.revokeLiveCalls[0]
	if call.Instance != instance || call.Kind != plugins.CredentialKind("github") || len(call.GuestEnvs) != 1 || call.GuestEnvs[0] != "GITHUB_TOKEN" {
		t.Fatalf("unexpected revoke request = %+v", call)
	}

	// Lookup failures from the runtime plugin surface cleanly through bindings revoke.
	synth.revokeErr = plugins.ErrRuntimeLookupFailed
	code, err = bindingsCmdWithInvocation(inv, []string{"revoke", "github"}, instance)
	if code != 1 || err == nil || !errors.Is(err, codebox.ErrLookupFailed) {
		t.Fatalf("bindings revoke on lookup failure = (%d, %v), want (1, ErrLookupFailed)", code, err)
	}
}

func TestBindingsListLocaleOutput(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("LOCALAPPDATA", stateDir)

	enOut := captureStdout(t, func() {
		if code, err := bindingsCmd([]string{"list"}, "cb-locale"); code != 0 || err != nil {
			t.Fatalf("bindings list (en): code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(enOut, "Credential bindings for cb-locale:") || !strings.Contains(enOut, "not approved") {
		t.Fatalf("bindings list (en) = %q", enOut)
	}

	t.Run("french", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)
		frOut := captureStdout(t, func() {
			if code, err := bindingsCmd([]string{"list"}, "cb-locale"); code != 0 || err != nil {
				t.Fatalf("bindings list (fr): code=%d err=%v", code, err)
			}
		})
		if !strings.Contains(frOut, "Liaisons d'identifiants pour cb-locale :") || !strings.Contains(frOut, "non approuvé") {
			t.Fatalf("bindings list (fr) = %q", frOut)
		}
	})
}
