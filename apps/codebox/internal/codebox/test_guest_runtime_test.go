package codebox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/packages/plugins"
)

// fakeGuestRuntime is a runtime-faithful test double implementing
// plugin.RuntimeInstance, plugin.SealedWorkspaceChecker, plugin.GuestSession,
// and plugin.StdinExecutor for SealedGuestHost service tests.
type fakeGuestRuntime struct {
	name   string
	status string
	exists bool

	lookupErr error
	mount     string
	mountErr  error
	owned     *bool
	ownedErr  error

	calls []string

	execResults        []fakeMSBExecResult
	execDefault        *fakeMSBExecResult
	execCaptureResults []fakeMSBExecCaptureResult
	execCaptureDefault *fakeMSBExecCaptureResult

	written  []fakeMSBWrite
	writeErr error
}

type fakeMSBExecResult struct {
	code   int
	stderr string
	err    error
}

type fakeMSBExecCaptureResult struct {
	stdout string
	stderr string
	code   int
	err    error
}

type fakeMSBWrite struct {
	guestPath string
	data      []byte
}

func (f *fakeGuestRuntime) instanceName() string {
	if f.name != "" {
		return f.name
	}
	return msbSandbox
}

func (f *fakeGuestRuntime) record(call string) { f.calls = append(f.calls, call) }

func (f *fakeGuestRuntime) PluginID() string                         { return "microsandbox" }
func (f *fakeGuestRuntime) InstanceName() string                     { return f.instanceName() }
func (f *fakeGuestRuntime) Start(context.Context) error              { return nil }
func (f *fakeGuestRuntime) Stop(context.Context) error               { return nil }
func (f *fakeGuestRuntime) Restart(context.Context) error            { return nil }
func (f *fakeGuestRuntime) Recreate(context.Context) error           { return nil }
func (f *fakeGuestRuntime) Clean(context.Context) error              { return nil }
func (f *fakeGuestRuntime) Doctor(context.Context) error             { return nil }
func (f *fakeGuestRuntime) Logs(context.Context, bool) error         { return nil }
func (f *fakeGuestRuntime) Shell(context.Context) error              { return nil }
func (f *fakeGuestRuntime) Endpoint(context.Context) (string, error) { return "", nil }
func (f *fakeGuestRuntime) Status(context.Context) (string, error)   { return f.status, nil }
func (f *fakeGuestRuntime) WaitReady(context.Context) error          { return nil }

func (f *fakeGuestRuntime) IsRunning(context.Context) (bool, error) {
	f.record("lookup " + f.instanceName())
	if f.lookupErr != nil {
		return false, f.lookupErr
	}
	return f.exists && f.status == "running", nil
}

func (f *fakeGuestRuntime) VerifySealedWorkspace(context.Context) error {
	f.record("verify-sealed " + f.instanceName())
	if f.lookupErr != nil {
		return f.lookupErr
	}
	if !f.exists {
		return fmt.Errorf("la sandbox %s n'existe pas encore", f.instanceName())
	}
	if f.mountErr != nil {
		return fmt.Errorf("impossible de vérifier l'isolation du workspace de %s : %w", f.instanceName(), f.mountErr)
	}
	if f.mount != "" {
		return fmt.Errorf("%s a toujours un workspace monté depuis le poste (%s) dans %s : cet environnement est antérieur au modèle de workspace scellé", f.instanceName(), f.mount, msbGuestWorkspace)
	}
	if f.ownedErr != nil {
		return fmt.Errorf("impossible de vérifier l'isolation du workspace de %s : %w", f.instanceName(), f.ownedErr)
	}
	if f.owned != nil && !*f.owned {
		return fmt.Errorf("l'isolation du workspace de %s ne peut pas être prouvée : %s n'est pas un stockage propre à la sandbox", f.instanceName(), msbGuestWorkspace)
	}
	return nil
}

func (f *fakeGuestRuntime) Session(context.Context) (plugins.GuestSession, error) {
	return f, nil
}

func (f *fakeGuestRuntime) WorkspacePath() string { return msbGuestWorkspace }

func (f *fakeGuestRuntime) Exec(ctx context.Context, cmd string, args ...string) (plugins.ExecResult, error) {
	return f.ExecShell(ctx, strings.Join(append([]string{cmd}, args...), " "))
}

// isShellMutation distinguishes fire-and-forget guestShell mutations from
// guestExecCapture probes so tests with separate execResults /
// execCaptureResults fixtures exercise the unified plugin.GuestSession.ExecShell
// surface deterministically.
func isShellMutation(command string) bool {
	switch {
	case strings.HasPrefix(command, "mkdir -p "):
		return true
	case strings.HasPrefix(command, "umask 077; : > "):
		return true
	case strings.HasPrefix(command, "mv -f "), strings.HasPrefix(command, "rm -f "):
		return true
	case strings.Contains(command, "stat -c %a") && strings.Contains(command, "mv -f "):
		return true
	case strings.Contains(command, "grep -qxF") && strings.Contains(command, "rm -f"):
		return true
	case strings.Contains(command, "tar -xzf ") && strings.Contains(command, "rm -f ") && !strings.Contains(command, guestRecoveryBasePrefix):
		return true
	case strings.Contains(command, "git init -q") && strings.Contains(command, "commit -q -m"):
		return true
	case strings.Contains(command, "codebox_install_gh()"):
		return true
	case strings.Contains(command, "codebox.github-workflow-origin") && !strings.Contains(command, "--get"):
		return true
	case strings.Contains(command, "skill-staging") || strings.Contains(command, "project-skills.json\""):
		return !strings.Contains(command, "cat -- \"$index\"")
	case strings.Contains(command, "le répertoire de skill géré est absent") || strings.Contains(command, "la version pinnée du skill géré diffère"):
		return true
	default:
		return false
	}
}

func (f *fakeGuestRuntime) ExecShell(_ context.Context, command string) (plugins.ExecResult, error) {
	if isShellMutation(command) {
		f.record("exec " + f.instanceName() + " " + command)
		if len(f.execResults) > 0 {
			r := f.execResults[0]
			f.execResults = f.execResults[1:]
			return plugins.ExecResult{ExitCode: r.code, Stderr: r.stderr}, r.err
		}
		if f.execDefault != nil {
			return plugins.ExecResult{ExitCode: f.execDefault.code, Stderr: f.execDefault.stderr}, f.execDefault.err
		}
		return plugins.ExecResult{}, nil
	}
	f.record("execcapture " + f.instanceName() + " " + command)
	if len(f.execCaptureResults) > 0 {
		r := f.execCaptureResults[0]
		f.execCaptureResults = f.execCaptureResults[1:]
		return plugins.ExecResult{Stdout: r.stdout, Stderr: r.stderr, ExitCode: r.code}, r.err
	}
	if f.execCaptureDefault != nil {
		return plugins.ExecResult{
			Stdout:   f.execCaptureDefault.stdout,
			Stderr:   f.execCaptureDefault.stderr,
			ExitCode: f.execCaptureDefault.code,
		}, f.execCaptureDefault.err
	}
	return plugins.ExecResult{}, nil
}

func (f *fakeGuestRuntime) ExecShellStdin(_ context.Context, command string, _ []byte) (plugins.ExecResult, error) {
	f.record("execcapturestdin " + f.instanceName() + " " + command)
	if len(f.execCaptureResults) > 0 {
		r := f.execCaptureResults[0]
		f.execCaptureResults = f.execCaptureResults[1:]
		return plugins.ExecResult{Stdout: r.stdout, Stderr: r.stderr, ExitCode: r.code}, r.err
	}
	if f.execCaptureDefault != nil {
		return plugins.ExecResult{
			Stdout:   f.execCaptureDefault.stdout,
			Stderr:   f.execCaptureDefault.stderr,
			ExitCode: f.execCaptureDefault.code,
		}, f.execCaptureDefault.err
	}
	return plugins.ExecResult{}, nil
}

func (f *fakeGuestRuntime) ExecInteractive(context.Context, string, map[string]string, string, ...string) error {
	return nil
}

func (f *fakeGuestRuntime) CopyFile(_ context.Context, hostPath, guestPath string, mode os.FileMode) error {
	data, err := os.ReadFile(hostPath)
	if err != nil {
		return err
	}
	return f.WriteBytes(context.Background(), data, guestPath, mode)
}

func (f *fakeGuestRuntime) WriteBytes(_ context.Context, data []byte, guestPath string, _ os.FileMode) error {
	f.record("writefile " + f.instanceName() + " " + guestPath)
	if f.writeErr != nil {
		return f.writeErr
	}
	cp := append([]byte(nil), data...)
	f.written = append(f.written, fakeMSBWrite{guestPath: guestPath, data: cp})
	return nil
}

// newTestSealedGuestHost constructs a SealedGuestHost wired to a
// fakeGuestRuntime with isolated test workspace and state directories.
func newTestSealedGuestHost(t *testing.T, rt *fakeGuestRuntime) *SealedGuestHost {
	t.Helper()
	if rt == nil {
		rt = &fakeGuestRuntime{}
	}
	h := NewSealedGuestHost(Config{
		APIKey:       "key",
		WorkspaceDir: t.TempDir(),
		Username:     "opencode",
		Password:     "pw",
	}, rt.name, ManagedOverlay{}, rt, true)
	h.StateDir = t.TempDir()
	h.launchRetryDelay = time.Millisecond
	if rt.execCaptureDefault == nil {
		rt.execCaptureDefault = &fakeMSBExecCaptureResult{stdout: "yes"}
	}
	return h
}

func testBindings(value string) []resolvedBinding {
	b, _ := bindingForKind(CredentialOpenAICompatible)
	return []resolvedBinding{{msbSecretBinding: b, source: bindingSourceEnv, value: value}}
}

func hasCall(rt *fakeGuestRuntime, prefix string) bool {
	for _, call := range rt.calls {
		if strings.HasPrefix(call, prefix) {
			return true
		}
	}
	return false
}

func countCalls(rt *fakeGuestRuntime, prefix string) int {
	n := 0
	for _, c := range rt.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func isolateHostState(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	// os.UserHomeDir reads USERPROFILE on Windows.
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("AppData", filepath.Join(home, "AppData"))
}

// captureStdout runs fn with os.Stdout redirected and returns what it wrote.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	original := os.Stdout
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = write
	defer func() { os.Stdout = original }()

	done := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(read)
		done <- string(data)
	}()

	fn()
	write.Close()
	out := <-done
	read.Close()
	return out
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	original := os.Stderr
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = write
	defer func() { os.Stderr = original }()

	done := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(read)
		done <- string(data)
	}()

	fn()
	write.Close()
	out := <-done
	read.Close()
	return out
}

// writeStoredInstanceMetadataForTest persists minimal runtime state JSON under
// microsandbox.json for SealedGuestHost tests (e.g. GitHub origin guards).
func writeStoredInstanceMetadataForTest(t *testing.T, stateDir, instance string, meta storedInstanceMetadata) string {
	t.Helper()
	if meta.SchemaVersion == 0 {
		meta.SchemaVersion = maxSupportedStoredInstanceSchema
	}
	path := filepath.Join(InstanceStateDir(stateDir, instance), string(RuntimeMicrosandbox)+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf(`{"schemaVersion":%d`, meta.SchemaVersion))
	if meta.GitHubOrigin != "" {
		sb.WriteString(fmt.Sprintf(`,"githubOrigin":%q`, meta.GitHubOrigin))
	}
	if len(meta.BoundCredentials) > 0 {
		sb.WriteString(`,"boundCredentials":[`)
		for i, c := range meta.BoundCredentials {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(fmt.Sprintf(`%q`, c))
		}
		sb.WriteByte(']')
	}
	sb.WriteString("}\n")
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

var errFakeTestSentinel = errors.New("test error")
