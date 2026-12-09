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

func TestPluginGuestClientRoutesGuestSessionAndForbidsLifecycle(t *testing.T) {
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

	c := &pluginGuestClient{inst: inst, sealedVerified: true}

	// Exec, ExecCapture, ExecCaptureStdin, and WriteFile route cleanly through plugin.GuestSession.
	code, stderr, err := c.Exec(ctx, "cb-proj", "echo hi")
	if err != nil || code != 0 || stderr != "ok-err" {
		t.Fatalf("Exec = (%d, %q, %v), want (0, ok-err, nil)", code, stderr, err)
	}
	stdout, stderr, code, err := c.ExecCapture(ctx, "cb-proj", "echo cap")
	if err != nil || code != 0 || stdout != "ok-out" || stderr != "ok-err" {
		t.Fatalf("ExecCapture = (%q, %q, %d, %v)", stdout, stderr, code, err)
	}
	stdout, stderr, code, err = c.ExecCaptureStdin(ctx, "cb-proj", "cat", []byte("secret-digest"))
	if err != nil || code != 0 || stdout != "ok-out" || len(baseSess.stdinCalls) != 1 || baseSess.stdinCalls[0].stdin != "secret-digest" {
		t.Fatalf("ExecCaptureStdin = (%q, %q, %d, %v) calls=%+v", stdout, stderr, code, err, baseSess.stdinCalls)
	}
	if err := c.WriteFile(ctx, "cb-proj", "/workspace/a.txt", []byte("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if len(baseSess.writeCalls) != 1 || baseSess.writeCalls[0].path != "/workspace/a.txt" || baseSess.writeCalls[0].data != "hello" {
		t.Fatalf("writeCalls = %+v", baseSess.writeCalls)
	}

	// Sealed workspace verification delegates to plugin.SealedWorkspaceChecker.
	if mnt, err := c.WorkspaceMount(ctx, "cb-proj"); err != nil || mnt != "" {
		t.Fatalf("WorkspaceMount = (%q, %v), want ('', nil)", mnt, err)
	}
	if owned, err := c.WorkspaceOwned(ctx, "cb-proj"); err != nil || !owned {
		t.Fatalf("WorkspaceOwned = (%v, %v), want (true, nil)", owned, err)
	}
	if inst.sealedHits != 2 {
		t.Fatalf("VerifySealedWorkspace calls = %d, want 2", inst.sealedHits)
	}
	inst.sealedErr = errors.New("host bind mount detected")
	if _, err := c.WorkspaceMount(ctx, "cb-proj"); !errors.Is(err, inst.sealedErr) {
		t.Fatalf("WorkspaceMount error = %v, want %v", err, inst.sealedErr)
	}
	if owned, err := c.WorkspaceOwned(ctx, "cb-proj"); owned || !errors.Is(err, inst.sealedErr) {
		t.Fatalf("WorkspaceOwned = (%v, %v), want (false, %v)", owned, err, inst.sealedErr)
	}

	// A session lacking plugin.StdinExecutor must fail closed rather than leaking data into argv.
	inst.sess = baseSess
	if _, _, _, err := c.ExecCaptureStdin(ctx, "cb-proj", "cat", []byte("digest")); err == nil || !strings.Contains(err.Error(), "stdin") {
		t.Fatalf("ExecCaptureStdin without StdinExecutor = %v, want fail-closed stdin error", err)
	}

	// Every direct SDK lifecycle method must fail closed with errBridgeLifecycleForbidden.
	lifecycleChecks := []struct {
		name string
		err  error
	}{
		{"EnsureInstalled", c.EnsureInstalled(ctx)},
		{"Doctor", func() error { _, err := c.Doctor(ctx); return err }()},
		{"Create", c.Create(ctx, msbSandboxSpec{})},
		{"Start", c.Start(ctx, "cb-proj")},
		{"Stop", c.Stop(ctx, "cb-proj")},
		{"Remove", c.Remove(ctx, "cb-proj")},
		{"Shell", c.Shell("cb-proj")},
		{"List", func() error { _, err := c.List(ctx); return err }()},
		{"ServerPortForwarded", func() error { _, err := c.ServerPortForwarded(ctx, "cb-proj"); return err }()},
		{"StartScript", func() error { _, err := c.StartScript(ctx, "cb-proj"); return err }()},
		{"Env", func() error { _, err := c.Env(ctx, "cb-proj"); return err }()},
		{"PersistedSecretRefs", func() error { _, err := c.PersistedSecretRefs(ctx, "cb-proj"); return err }()},
		{"AppliedPortMappings", func() error { _, err := c.AppliedPortMappings(ctx, "cb-proj"); return err }()},
		{"ModifyNextStart", c.ModifyNextStart(ctx, "cb-proj", nil, nil, nil)},
		{"RotateSecretsLive", c.RotateSecretsLive(ctx, "cb-proj", nil)},
		{"RemoveSecrets", c.RemoveSecrets(ctx, "cb-proj", nil, false)},
		{"AttachInteractive", func() error { _, err := c.AttachInteractive(ctx, "cb-proj", "", nil, ""); return err }()},
	}
	for _, tc := range lifecycleChecks {
		if !errors.Is(tc.err, errBridgeLifecycleForbidden) {
			t.Errorf("%s error = %v, want errBridgeLifecycleForbidden", tc.name, tc.err)
		}
	}
}

func TestValidateStoredGitHubOriginReadsRuntimeNamespacedMicrosandboxState(t *testing.T) {
	isolateHostState(t)

	stateDir := DefaultStateDir()
	instance := "cb-origin-guard"
	msbStatePath := filepath.Join(InstanceStateDir(stateDir, instance), "microsandbox.json")
	if err := WriteInstanceState(DefaultFS, msbStatePath, InstanceState{
		SchemaVersion: instanceStateSchemaVersion,
		Instance:      instance,
		GitHubOrigin:  "https://github.com/owner/original.git",
	}); err != nil {
		t.Fatalf("WriteInstanceState: %v", err)
	}

	m := NewMicrosandboxRuntimeForInstance(Config{
		GitHubRemote: GitHubRemote{
			URL:  "https://github.com/owner/different.git",
			Repo: "owner/different",
		},
	}, instance)
	bindings := []resolvedBinding{{
		msbSecretBinding: msbSecretBinding{Kind: CredentialGithub, GuestEnv: "GITHUB_TOKEN"},
	}}
	if err := m.validateStoredGitHubOrigin(bindings); err == nil {
		t.Fatal("validateStoredGitHubOrigin allowed repository change when microsandbox.json recorded original origin")
	}

	// Matching origin succeeds.
	m.cfg.GitHubRemote = GitHubRemote{
		URL:  "https://github.com/owner/original.git",
		Repo: "owner/original",
	}
	if err := m.validateStoredGitHubOrigin(bindings); err != nil {
		t.Fatalf("validateStoredGitHubOrigin(matching) = %v, want nil", err)
	}
}
