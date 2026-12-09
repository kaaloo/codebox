package codebox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

type bridgeTestSession struct {
	shellCalls  []string
	stdinCalls  []struct{ script, stdin string }
	writeCalls  []struct{ path, data string }
	shellResult plugin.ExecResult
	shellErr    error
}

func (s *bridgeTestSession) WorkspacePath() string { return "/workspace" }
func (s *bridgeTestSession) Exec(context.Context, string, ...string) (plugin.ExecResult, error) {
	return plugin.ExecResult{}, nil
}
func (s *bridgeTestSession) ExecShell(_ context.Context, script string) (plugin.ExecResult, error) {
	s.shellCalls = append(s.shellCalls, script)
	return s.shellResult, s.shellErr
}
func (s *bridgeTestSession) ExecInteractive(context.Context, string, map[string]string, string, ...string) error {
	return nil
}
func (s *bridgeTestSession) CopyFile(context.Context, string, string, os.FileMode) error { return nil }
func (s *bridgeTestSession) WriteBytes(_ context.Context, data []byte, guestPath string, _ os.FileMode) error {
	s.writeCalls = append(s.writeCalls, struct{ path, data string }{path: guestPath, data: string(data)})
	return nil
}

type bridgeTestStdinSession struct {
	*bridgeTestSession
}

func (s *bridgeTestStdinSession) ExecShellStdin(_ context.Context, script string, stdin []byte) (plugin.ExecResult, error) {
	s.stdinCalls = append(s.stdinCalls, struct{ script, stdin string }{script: script, stdin: string(stdin)})
	return s.shellResult, s.shellErr
}

type bridgeTestInstance struct {
	id         string
	name       string
	running    bool
	sealedErr  error
	sealedHits int
	sess       plugin.GuestSession
}

func (i *bridgeTestInstance) PluginID() string                         { return i.id }
func (i *bridgeTestInstance) InstanceName() string                     { return i.name }
func (i *bridgeTestInstance) Start(context.Context) error              { return nil }
func (i *bridgeTestInstance) Stop(context.Context) error               { return nil }
func (i *bridgeTestInstance) Restart(context.Context) error            { return nil }
func (i *bridgeTestInstance) Recreate(context.Context) error           { return nil }
func (i *bridgeTestInstance) Clean(context.Context) error              { return nil }
func (i *bridgeTestInstance) Doctor(context.Context) error             { return nil }
func (i *bridgeTestInstance) Logs(context.Context, bool) error         { return nil }
func (i *bridgeTestInstance) Shell(context.Context) error              { return nil }
func (i *bridgeTestInstance) IsRunning(context.Context) (bool, error)  { return i.running, nil }
func (i *bridgeTestInstance) Endpoint(context.Context) (string, error) { return "", nil }
func (i *bridgeTestInstance) Status(context.Context) (string, error)   { return "running", nil }
func (i *bridgeTestInstance) WaitReady(context.Context) error          { return nil }
func (i *bridgeTestInstance) Session(context.Context) (plugin.GuestSession, error) {
	return i.sess, nil
}
func (i *bridgeTestInstance) VerifySealedWorkspace(context.Context) error {
	i.sealedHits++
	return i.sealedErr
}

func TestSealedGuestHostRoutesDirectlyThroughPluginGuestSession(t *testing.T) {
	ctx := context.Background()
	baseSess := &bridgeTestSession{
		shellResult: plugin.ExecResult{Stdout: "ok-out", Stderr: "ok-err", ExitCode: 0},
	}
	stdinSess := &bridgeTestStdinSession{bridgeTestSession: baseSess}
	inst := &bridgeTestInstance{
		id:      "synth-vm",
		name:    "cb-proj",
		running: true,
		sess:    stdinSess,
	}

	h := NewSealedGuestHost(Config{}, "cb-proj", ManagedOverlay{}, inst, true)

	// Exec, ExecCapture, ExecCaptureStdin, and WriteFile route directly through plugin.GuestSession.
	code, stderr, err := h.guestExec(ctx, "echo hi")
	if err != nil || code != 0 || stderr != "ok-err" {
		t.Fatalf("guestExec = (%d, %q, %v), want (0, ok-err, nil)", code, stderr, err)
	}
	stdout, stderr, code, err := h.guestExecCapture(ctx, "echo cap")
	if err != nil || code != 0 || stdout != "ok-out" || stderr != "ok-err" {
		t.Fatalf("guestExecCapture = (%q, %q, %d, %v)", stdout, stderr, code, err)
	}
	stdout, stderr, code, err = h.guestExecCaptureStdin(ctx, "cat", []byte("secret-digest"))
	if err != nil || code != 0 || stdout != "ok-out" || len(baseSess.stdinCalls) != 1 || baseSess.stdinCalls[0].stdin != "secret-digest" {
		t.Fatalf("guestExecCaptureStdin = (%q, %q, %d, %v) calls=%+v", stdout, stderr, code, err, baseSess.stdinCalls)
	}
	if err := h.guestWriteFile(ctx, "/workspace/a.txt", []byte("hello")); err != nil {
		t.Fatalf("guestWriteFile: %v", err)
	}
	if len(baseSess.writeCalls) != 1 || baseSess.writeCalls[0].path != "/workspace/a.txt" || baseSess.writeCalls[0].data != "hello" {
		t.Fatalf("writeCalls = %+v", baseSess.writeCalls)
	}

	// Sealed workspace verification delegates directly to plugin.SealedWorkspaceChecker.
	if err := h.requireSealedWorkspace(ctx); err != nil {
		t.Fatalf("requireSealedWorkspace = %v, want nil", err)
	}
	if inst.sealedHits != 1 {
		t.Fatalf("VerifySealedWorkspace calls = %d, want 1", inst.sealedHits)
	}
	inst.sealedErr = errors.New("host bind mount detected")
	if err := h.requireSealedWorkspace(ctx); !errors.Is(err, inst.sealedErr) {
		t.Fatalf("requireSealedWorkspace error = %v, want %v", err, inst.sealedErr)
	}

	// A session lacking plugin.StdinExecutor must fail closed rather than leaking data into argv.
	inst.sess = baseSess
	if _, _, _, err := h.guestExecCaptureStdin(ctx, "cat", []byte("digest")); err == nil || !strings.Contains(err.Error(), "stdin") {
		t.Fatalf("guestExecCaptureStdin without StdinExecutor = %v, want fail-closed stdin error", err)
	}
}

func TestValidateStoredGitHubOriginReadsRuntimeNamespacedMicrosandboxState(t *testing.T) {
	isolateHostState(t)

	stateDir := DefaultStateDir()
	instance := "cb-origin-guard"
	writeStoredInstanceMetadataForTest(t, stateDir, instance, storedInstanceMetadata{
		GitHubOrigin: "https://github.com/owner/original.git",
	})

	h := NewSealedGuestHost(Config{
		GitHubRemote: GitHubRemote{
			URL:  "https://github.com/owner/different.git",
			Repo: "owner/different",
		},
	}, instance, ManagedOverlay{}, nil, true)
	bindings := []resolvedBinding{{
		msbSecretBinding: msbSecretBinding{Kind: CredentialGithub, GuestEnv: "GITHUB_TOKEN"},
	}}
	if err := h.validateStoredGitHubOrigin(bindings); err == nil {
		t.Fatal("validateStoredGitHubOrigin allowed repository change when microsandbox.json recorded original origin")
	}

	// Matching origin succeeds.
	h.cfg.GitHubRemote = GitHubRemote{
		URL:  "https://github.com/owner/original.git",
		Repo: "owner/original",
	}
	if err := h.validateStoredGitHubOrigin(bindings); err != nil {
		t.Fatalf("validateStoredGitHubOrigin(matching) = %v, want nil", err)
	}

	// Legacy reconcile.json fallback is also honored when microsandbox.json is absent.
	legacyInstance := "cb-origin-legacy"
	legacyPath := filepath.Join(InstanceStateDir(stateDir, legacyInstance), "reconcile.json")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(`{"schemaVersion":2,"githubOrigin":"https://github.com/owner/legacy.git"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hLegacy := NewSealedGuestHost(Config{
		GitHubRemote: GitHubRemote{
			URL:  "https://github.com/owner/different.git",
			Repo: "owner/different",
		},
	}, legacyInstance, ManagedOverlay{}, nil, true)
	if err := hLegacy.validateStoredGitHubOrigin(bindings); err == nil {
		t.Fatal("validateStoredGitHubOrigin allowed repository change when legacy reconcile.json recorded original origin")
	}
}
