package agentvm_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/agentvm"
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/rtutil"
)

type recordedCall struct {
	name  string
	args  []string
	stdin string
}

type fakeRunner struct {
	mu      sync.Mutex
	calls   []recordedCall
	handler func(name string, args []string, stdin string) (plugins.ExecResult, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (plugins.ExecResult, error) {
	return f.dispatch(name, args, "")
}

func (f *fakeRunner) RunEnv(_ context.Context, _ []string, name string, args ...string) (plugins.ExecResult, error) {
	return f.dispatch(name, args, "")
}

func (f *fakeRunner) RunStdin(_ context.Context, stdin io.Reader, name string, args ...string) (plugins.ExecResult, error) {
	var data []byte
	if stdin != nil {
		data, _ = io.ReadAll(stdin)
	}
	return f.dispatch(name, args, string(data))
}

func (f *fakeRunner) dispatch(name string, args []string, stdin string) (plugins.ExecResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{name: name, args: append([]string(nil), args...), stdin: stdin})
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(name, args, stdin)
	}
	return plugins.ExecResult{}, nil
}

type fakeStarter struct {
	mu    sync.Mutex
	calls []recordedCall
}

func (f *fakeStarter) Start(_ io.Reader, logPath, name string, args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, recordedCall{name: name, args: append([]string(nil), args...), stdin: logPath})
	return nil
}

func TestEmbeddedBasePrepMatchesLegacyAsset(t *testing.T) {
	t.Parallel()

	legacyPath := filepath.Join("..", "..", "..", "..", "assets", "agentvm-base-prep.sh")
	legacyBytes, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatalf("read legacy asset: %v", err)
	}
	if agentvm.BasePrepScript() != string(legacyBytes) {
		t.Fatalf("embedded agentvm-base-prep.sh diverged from apps/codebox/assets/agentvm-base-prep.sh")
	}
}

func TestPluginMetadataCapabilitiesAndCheckInstalled(t *testing.T) {
	t.Parallel()

	p := agentvm.New(agentvm.WithLookPath(func(file string) (string, error) {
		if file == "limactl" {
			return "/usr/local/bin/limactl", nil
		}
		return "", exec.ErrNotFound
	}))

	meta := p.Meta()
	if meta.ID != "agent-vm" || !meta.SupportsPlatform("darwin") || !meta.SupportsPlatform("linux") || meta.SupportsPlatform("windows") {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	caps := p.Capabilities()
	if caps.WorkspaceMode != plugins.WorkspaceMounted || caps.SecretTransport != plugins.SecretTransportPlaintext || caps.SupportsNonTTYStream || caps.SupportsHostLoopback || caps.SupportsReconcile {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
	if installed, hint := p.CheckInstalled(context.Background()); !installed || hint != "brew install lima" {
		t.Fatalf("CheckInstalled() = (%v, %q), want (true, brew install lima)", installed, hint)
	}
	if _, err := p.GuestLoopbackURL(11434); err == nil {
		t.Fatal("expected error for GuestLoopbackURL on agent-vm")
	}
}

func TestOpenRejectsInvalidConfigAndMissingFields(t *testing.T) {
	t.Parallel()

	p := agentvm.New()
	if _, err := p.Open(plugins.RuntimeOpenSpec{InstanceName: "p", ProjectRoot: t.TempDir(), RuntimeConfig: json.RawMessage(`{"unknown":1}`)}); err == nil {
		t.Fatal("expected error for unknown config field")
	}
	if _, err := p.Open(plugins.RuntimeOpenSpec{InstanceName: "p", ProjectRoot: t.TempDir(), RuntimeConfig: json.RawMessage(`{"cpus":0}`)}); err == nil {
		t.Fatal("expected error for cpus=0")
	}
	if _, err := p.Open(plugins.RuntimeOpenSpec{ProjectRoot: t.TempDir()}); err == nil {
		t.Fatal("expected error for missing instance name")
	}
	if _, err := p.Open(plugins.RuntimeOpenSpec{InstanceName: "p"}); err == nil {
		t.Fatal("expected error for missing project root")
	}
}

func TestStartEnforcesPlaintextAcknowledgementAndWorkspaceGate(t *testing.T) {
	t.Parallel()

	projectDir := t.TempDir()
	stateDir := t.TempDir()
	secretVal := "sk-super-secret-value-12345"

	var gateCalled bool
	runner := &fakeRunner{}
	p := agentvm.New(
		agentvm.WithRunner(runner),
		agentvm.WithStarter(&fakeStarter{}),
		agentvm.WithOutput(io.Discard, io.Discard),
		agentvm.WithWorkspaceGate(func(_ context.Context, root string) error {
			gateCalled = true
			if root != projectDir {
				t.Errorf("gate root = %q, want %q", root, projectDir)
			}
			return errors.New("secret détecté dans le dossier projet")
		}),
	)

	// Without GuestCredentialsAcknowledged -> fails closed before touching gate or Lima.
	inst, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName: "proj-a",
		ProjectRoot:  projectDir,
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		ResolvedBindings: []plugins.ResolvedSecretBinding{{
			Binding:   plugins.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
			Value:     secretVal,
			Source:    "store",
			Store:     "keychain",
			Reference: "openai-compatible:api.example.com",
		}},
		GuestCredentialsAcknowledged: false,
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := inst.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "--acknowledge-guest-credentials") {
		t.Fatalf("expected acknowledgement refusal, got %v", err)
	}
	if gateCalled || len(runner.calls) != 0 {
		t.Fatalf("expected zero side effects when unacknowledged, gateCalled=%v calls=%d", gateCalled, len(runner.calls))
	}

	// With acknowledgement -> WorkspaceGate blocks before calling limactl.
	inst2, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName: "proj-a",
		ProjectRoot:  projectDir,
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		ResolvedBindings: []plugins.ResolvedSecretBinding{{
			Binding: plugins.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
			Value:   secretVal,
			Source:  "store",
			Store:   "keychain",
		}},
		GuestCredentialsAcknowledged: true,
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := inst2.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "secret détecté") {
		t.Fatalf("expected workspace gate failure, got %v", err)
	}
	if !gateCalled || len(runner.calls) != 0 {
		t.Fatalf("expected gate called and zero limactl calls, gateCalled=%v calls=%d", gateCalled, len(runner.calls))
	}
}

func TestStartLifecyclePushes0600EnvWithoutLeakingSecretInArgvAndRunsSession(t *testing.T) {
	t.Parallel()

	projectDir := t.TempDir()
	stateDir := t.TempDir()
	secretVal := "sk-live-secret'with$specials"

	// Mark owned base template as already ready.
	marker := filepath.Join(stateDir, "agent-vm-template-"+agentvm.DefaultTemplate+".ready")
	if err := os.WriteFile(marker, []byte(agentvm.DefaultTemplate+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	vmRunning := false
	var copiedEnvContent string
	var prepRan bool
	var interactiveCalls []recordedCall

	runner := &fakeRunner{
		handler: func(name string, args []string, stdin string) (plugins.ExecResult, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, secretVal) {
				t.Errorf("secret value leaked into process argv: %s %s", name, joined)
			}
			switch {
			case len(args) >= 1 && args[0] == "list":
				status := "Stopped"
				if vmRunning {
					return plugins.ExecResult{Stdout: agentvm.DefaultTemplate + "|Stopped\nopencode-proj-a|Running\n"}, nil
				}
				return plugins.ExecResult{Stdout: agentvm.DefaultTemplate + "|" + status + "\n"}, nil
			case len(args) >= 1 && args[0] == "clone":
				return plugins.ExecResult{}, nil
			case len(args) >= 1 && args[0] == "edit":
				return plugins.ExecResult{}, nil
			case len(args) >= 3 && args[0] == "copy":
				data, err := os.ReadFile(args[1])
				if err != nil {
					t.Errorf("limactl copy source missing: %v", err)
				} else {
					info, _ := os.Stat(args[1])
					if runtime.GOOS != "windows" && info != nil && info.Mode().Perm() != 0o600 {
						t.Errorf("staged env file mode = %o, want 0600", info.Mode().Perm())
					}
					copiedEnvContent = string(data)
				}
				return plugins.ExecResult{}, nil
			case len(args) >= 3 && args[0] == "shell" && args[2] == "true":
				vmRunning = true
				return plugins.ExecResult{}, nil
			case len(args) >= 4 && args[0] == "shell" && args[2] == "sh" && args[3] == "-c" && strings.Contains(args[4], "test -f /ready"):
				if !prepRan {
					return plugins.ExecResult{ExitCode: 1}, nil
				}
				return plugins.ExecResult{}, nil
			case len(args) >= 4 && args[0] == "shell" && args[2] == "sh" && args[3] == "-s":
				if strings.Contains(stdin, "echo PREP-OK") {
					prepRan = true
				}
				return plugins.ExecResult{Stdout: "ran"}, nil
			default:
				return plugins.ExecResult{}, nil
			}
		},
	}
	starter := &fakeStarter{}

	p := agentvm.New(
		agentvm.WithRunner(runner),
		agentvm.WithStarter(starter),
		agentvm.WithWorkspaceGate(func(context.Context, string) error { return nil }),
		agentvm.WithInteractive(func(_ context.Context, _ []string, name string, args ...string) error {
			interactiveCalls = append(interactiveCalls, recordedCall{name: name, args: append([]string(nil), args...)})
			return nil
		}),
		agentvm.WithOutput(io.Discard, io.Discard),
		agentvm.WithTimings(0, 5, 0, 2),
	)

	inst, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName: "proj-a",
		ProjectRoot:  projectDir,
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		AgentID:      "pi",
		AgentSpec: plugins.AgentGuestSpec{
			BootEnv:        map[string]string{"CODEBOX_AGENT_MARKER": "v1"},
			PrepScript:     "echo PREP-OK\n",
			ReadinessProbe: "test -f /ready",
		},
		ResolvedBindings: []plugins.ResolvedSecretBinding{{
			Binding:   plugins.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
			Value:     secretVal,
			Source:    "store",
			Store:     "keychain",
			Reference: "openai-compatible:api.example.com",
		}},
		GuestCredentialsAcknowledged: true,
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if inst.InstanceName() != "opencode-proj-a" {
		t.Fatalf("InstanceName() = %q, want opencode-proj-a", inst.InstanceName())
	}

	ctx := context.Background()
	if err := inst.Start(ctx); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if !prepRan {
		t.Fatal("expected AgentSpec.PrepScript to execute inside Lima guest")
	}
	if !strings.Contains(copiedEnvContent, "CODEBOX_AGENT_MARKER='v1'") {
		t.Fatalf("BootEnv missing from pushed guest env: %q", copiedEnvContent)
	}
	if !strings.Contains(copiedEnvContent, "OPENAI_COMPATIBLE_API_KEY="+rtutil.ShellQuote(secretVal)) {
		t.Fatalf("secret not safely single-quoted in pushed guest env: %q", copiedEnvContent)
	}
	// Verify persisted state records metadata WITHOUT raw secret value under agent-vm.json.
	stateBytes, err := os.ReadFile(rtutil.RuntimeInstanceStatePath(stateDir, agentvm.PluginID, "proj-a"))
	if err != nil {
		t.Fatalf("persisted state missing: %v", err)
	}
	if strings.Contains(string(stateBytes), secretVal) {
		t.Fatalf("raw secret value leaked into persisted state file: %s", stateBytes)
	}

	sess, err := inst.Session(ctx)
	if err != nil {
		t.Fatalf("Session(): %v", err)
	}
	if _, ok := sess.(plugins.StreamExecutor); ok {
		t.Fatal("agent-vm GuestSession must not implement StreamExecutor")
	}
	if sess.WorkspacePath() != projectDir {
		t.Fatalf("WorkspacePath() = %q, want %q", sess.WorkspacePath(), projectDir)
	}
	if err := sess.WriteBytes(ctx, []byte("hello"), "/tmp/test.bin", 0o640); err != nil {
		t.Fatalf("WriteBytes(): %v", err)
	}
	if err := sess.ExecInteractive(ctx, projectDir, map[string]string{"FOO": "bar"}, "pi", "--continue"); err != nil {
		t.Fatalf("ExecInteractive(): %v", err)
	}
	if len(interactiveCalls) != 1 || !strings.Contains(strings.Join(interactiveCalls[0].args, " "), "export FOO='bar'") {
		t.Fatalf("unexpected interactive call: %+v", interactiveCalls)
	}
}

func TestCloneEditFailureRollsBackIncompleteVM(t *testing.T) {
	t.Parallel()

	projectDir := t.TempDir()
	stateDir := t.TempDir()
	marker := filepath.Join(stateDir, "agent-vm-template-"+agentvm.DefaultTemplate+".ready")
	if err := os.WriteFile(marker, []byte(agentvm.DefaultTemplate+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	deleted := false
	runner := &fakeRunner{
		handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
			switch args[0] {
			case "list":
				return plugins.ExecResult{Stdout: agentvm.DefaultTemplate + "|Stopped\n"}, nil
			case "clone":
				return plugins.ExecResult{}, nil
			case "edit":
				return plugins.ExecResult{ExitCode: 1, Stderr: "invalid yaml"}, nil
			case "delete":
				if args[1] == "opencode-proj-b" {
					deleted = true
				}
				return plugins.ExecResult{}, nil
			default:
				return plugins.ExecResult{}, nil
			}
		},
	}

	p := agentvm.New(
		agentvm.WithRunner(runner),
		agentvm.WithStarter(&fakeStarter{}),
		agentvm.WithWorkspaceGate(func(context.Context, string) error { return nil }),
		agentvm.WithOutput(io.Discard, io.Discard),
	)
	inst, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName: "proj-b",
		ProjectRoot:  projectDir,
		StateDir:     stateDir,
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := inst.Start(context.Background()); err == nil || !deleted {
		t.Fatalf("expected rollback delete on edit failure, err=%v deleted=%v", err, deleted)
	}
}

func TestRunningInstancesPortInspectionAndPlaintextRevocationBlocking(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	// Persist bound records for both running VMs so non-matching store checks
	// have positive provenance.
	st := rtutil.InstanceState{
		Instance:  "proj-a",
		RuntimeID: agentvm.PluginID,
		BoundRecords: []rtutil.BoundCredentialRecord{
			{Entry: "github", Store: "keychain", Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
		},
	}
	if err := rtutil.WriteInstanceState(rtutil.RuntimeInstanceStatePath(stateDir, agentvm.PluginID, "proj-a"), st); err != nil {
		t.Fatal(err)
	}
	stB := rtutil.InstanceState{
		Instance:  "proj-b",
		RuntimeID: agentvm.PluginID,
		BoundRecords: []rtutil.BoundCredentialRecord{
			{Entry: "openai-compatible", Store: "keychain", Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
		},
	}
	if err := rtutil.WriteInstanceState(rtutil.RuntimeInstanceStatePath(stateDir, agentvm.PluginID, "proj-b"), stB); err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{
		handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
			switch args[0] {
			case "list":
				return plugins.ExecResult{
					Stdout: "agent-vm-base|Stopped\nuser-lima-vm|Running\nopencode-proj-b|Running\nopencode-proj-a|Running\nopencode-stopped|Stopped\n",
				}, nil
			case "shell":
				// Simulate /proc/net/tcp listening on 22 (0x0016), 3000 (0x0BB8), and 4096 (0x1000).
				return plugins.ExecResult{
					Stdout: "00000000:0016\n00000000:1000\n0100007F:0BB8\n00000000:0BB8\n",
				}, nil
			default:
				return plugins.ExecResult{}, nil
			}
		},
	}

	p := agentvm.New(agentvm.WithRunner(runner), agentvm.WithOutput(io.Discard, io.Discard))
	ctx := context.Background()

	running, err := p.RunningInstances(ctx)
	if err != nil {
		t.Fatalf("RunningInstances(): %v", err)
	}
	wantRunning := []string{"opencode-proj-a", "opencode-proj-b"}
	if !reflect.DeepEqual(running, wantRunning) {
		t.Fatalf("RunningInstances() = %v, want %v", running, wantRunning)
	}

	ports, err := p.InstancePortMappings(ctx, "opencode-proj-a")
	if err != nil {
		t.Fatalf("InstancePortMappings(): %v", err)
	}
	wantPorts := []plugins.PortMapping{{Host: 3000, Guest: 3000}, {Host: 4096, Guest: 4096}}
	if !reflect.DeepEqual(ports, wantPorts) {
		t.Fatalf("InstancePortMappings() = %+v, want %+v", ports, wantPorts)
	}

	// Revoking "github" from keychain MUST fail closed with ErrRevocationBlocked.
	res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:    "github",
		Store:    "keychain",
		StateDir: stateDir,
	})
	var blocked *plugins.ErrRevocationBlocked
	if !errors.As(err, &blocked) {
		t.Fatalf("expected *plugin.ErrRevocationBlocked, got %v", err)
	}
	if !reflect.DeepEqual(blocked.Instances, wantRunning) || !reflect.DeepEqual(blocked.BoundInstances, []string{"opencode-proj-a"}) {
		t.Fatalf("unexpected blocked error: %+v", blocked)
	}
	if !reflect.DeepEqual(res.BlockedInstances, wantRunning) {
		t.Fatalf("BlockedInstances = %v, want %v", res.BlockedInstances, wantRunning)
	}

	// Revoking "github" from a DIFFERENT store ("file") with AffectsInference=false must not block.
	if res2, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:            "github",
		Store:            "file",
		StateDir:         stateDir,
		AffectsInference: false,
	}); err != nil || len(res2.BlockedInstances) != 0 {
		t.Fatalf("different store non-inference revoke should pass, got (%+v, %v)", res2, err)
	}

	// Blanket guard: AffectsInference=true blocks whenever any agent-vm VM runs.
	if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:            "mistral",
		StateDir:         stateDir,
		AffectsInference: true,
	}); !errors.As(err, &blocked) {
		t.Fatalf("expected blanket inference refusal while VMs run, got %v", err)
	}

	// Single-instance targeting ignores unrelated running VMs.
	if res3, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Instance:         "other-proj",
		Entry:            "mistral",
		StateDir:         stateDir,
		AffectsInference: true,
	}); err != nil || len(res3.BlockedInstances) != 0 {
		t.Fatalf("unrelated target instance should not block, got (%+v, %v)", res3, err)
	}
}

func TestValidateBaseTemplateImageWitnessAndBuildRollback(t *testing.T) {
	t.Parallel()

	// Bad image with healthy limactl info -> attributes failure to AGENT_VM_IMAGE.
	badImgRunner := &fakeRunner{
		handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
			if len(args) >= 2 && args[0] == "template" && args[1] == "validate" {
				if len(args) == 3 && args[2] == "--help" {
					return plugins.ExecResult{}, nil
				}
				return plugins.ExecResult{ExitCode: 1, Stderr: "template not found"}, nil
			}
			if args[0] == "info" {
				return plugins.ExecResult{ExitCode: 0}, nil
			}
			return plugins.ExecResult{}, nil
		},
	}
	err := agentvm.ValidateBaseTemplateImage(context.Background(), badImgRunner, "template://nope")
	if err == nil || !strings.Contains(err.Error(), "AGENT_VM_IMAGE") {
		t.Fatalf("expected AGENT_VM_IMAGE diagnostic, got %v", err)
	}

	// Broken limactl info witness -> reports both diagnostics without blaming image alone.
	brokenLimaRunner := &fakeRunner{
		handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
			if len(args) >= 2 && args[0] == "template" && args[1] == "validate" {
				if len(args) == 3 && args[2] == "--help" {
					return plugins.ExecResult{}, nil
				}
				return plugins.ExecResult{ExitCode: 1, Stderr: "must not run as root"}, nil
			}
			if args[0] == "info" {
				return plugins.ExecResult{ExitCode: 1, Stderr: "must not run as root"}, nil
			}
			return plugins.ExecResult{}, nil
		},
	}
	err = agentvm.ValidateBaseTemplateImage(context.Background(), brokenLimaRunner, agentvm.DefaultImage)
	if err == nil || !strings.Contains(err.Error(), "propre diagnostic") {
		t.Fatalf("expected witness diagnostic, got %v", err)
	}

	// Successful BuildBaseTemplate writes completion marker.
	var out bytes.Buffer
	okRunner := &fakeRunner{}
	marker := filepath.Join(t.TempDir(), "ready.marker")
	spec := agentvm.BaseTemplateSpec{Name: "agent-vm-base", Image: agentvm.DefaultImage, DiskGB: 20, MemoryGB: 4, CPUs: 2}
	if err := agentvm.BuildBaseTemplate(context.Background(), okRunner, spec, marker, "#!/bin/sh\necho ok\n", &out); err != nil {
		t.Fatalf("BuildBaseTemplate(): %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("expected marker written: %v", err)
	}
}

func TestStartRetainsPlaintextBindingProvenanceUntilVMStops(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	projectDir := t.TempDir()
	stateDir := t.TempDir()

	vmStatus := "Stopped"
	runner := &fakeRunner{
		handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
			switch args[0] {
			case "list":
				return plugins.ExecResult{Stdout: "opencode-proj-life|" + vmStatus + "\n"}, nil
			case "stop":
				vmStatus = "Stopped"
				return plugins.ExecResult{}, nil
			default:
				return plugins.ExecResult{}, nil
			}
		},
	}
	starter := &fakeStarter{}
	p := agentvm.New(
		agentvm.WithRunner(runner),
		agentvm.WithStarter(starter),
		agentvm.WithWorkspaceGate(func(context.Context, string) error { return nil }),
		agentvm.WithOutput(io.Discard, io.Discard),
		agentvm.WithTimings(0, 2, 0, 2),
	)

	specBoth := plugins.RuntimeOpenSpec{
		InstanceName:                 "proj-life",
		ProjectRoot:                  projectDir,
		StateDir:                     stateDir,
		Isolation:                    plugins.IsolationFull,
		AgentID:                      "opencode",
		GuestCredentialsAcknowledged: true,
		ResolvedBindings: []plugins.ResolvedSecretBinding{
			{
				Binding:   plugins.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
				Value:     "sk-1",
				Source:    "store",
				Store:     "keychain",
				Reference: "openai-compatible",
			},
			{
				Binding:   plugins.SecretBinding{Kind: "github", GuestEnv: "GITHUB_TOKEN", Optional: true},
				Value:     "ghp-1",
				Source:    "store",
				Store:     "keychain",
				Reference: "github",
			},
		},
	}

	// 1. Fresh boot delivers both OPENAI_COMPATIBLE_API_KEY and GITHUB_TOKEN.
	inst1, err := p.Open(specBoth)
	if err != nil {
		t.Fatalf("Open(1): %v", err)
	}
	if err := inst1.Start(ctx); err != nil {
		t.Fatalf("Start(1): %v", err)
	}
	vmStatus = "Running"

	// 2. While VM is still running, withdraw GITHUB_TOKEN and call Start again.
	// Persisted provenance MUST retain GITHUB_TOKEN because existing guest
	// sessions may still hold the raw token in memory until the VM stops.
	specOnlyProvider := specBoth
	specOnlyProvider.ResolvedBindings = specBoth.ResolvedBindings[:1]
	inst2, err := p.Open(specOnlyProvider)
	if err != nil {
		t.Fatalf("Open(2): %v", err)
	}
	if err := inst2.Start(ctx); err != nil {
		t.Fatalf("Start(2 while running): %v", err)
	}

	var blocked *plugins.ErrRevocationBlocked
	if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:            "github",
		Store:            "keychain",
		StateDir:         stateDir,
		AffectsInference: false,
	}); !errors.As(err, &blocked) {
		t.Fatalf("expected *plugin.ErrRevocationBlocked while VM still runs after withdrawing github, got %v", err)
	}

	// 3. Stop the VM, then reboot fresh without GITHUB_TOKEN -> provenance resets.
	if err := inst2.Stop(ctx); err != nil {
		t.Fatalf("Stop(): %v", err)
	}
	if err := inst2.Start(ctx); err != nil {
		t.Fatalf("Start(3 after stop): %v", err)
	}
	vmStatus = "Running"

	if res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:            "github",
		Store:            "keychain",
		StateDir:         stateDir,
		AffectsInference: false,
	}); err != nil || len(res.BlockedInstances) != 0 {
		t.Fatalf("expected github revocation allowed after clean reboot without github, got (%+v, %v)", res, err)
	}
}

func TestBasePrepAndLimaGuestPrepScriptAvoidApkOnDebian(t *testing.T) {
	t.Parallel()

	baseScript := agentvm.BasePrepScript()
	for _, want := range []string{
		"$SUDO mkdir -p /var/lib/codebox /opt/codebox",
		"$SUDO chown \"$(id -u):$(id -g)\" /var/lib/codebox /opt/codebox",
		"touch /var/lib/codebox/toolchain-ready",
	} {
		if !strings.Contains(baseScript, want) {
			t.Errorf("BasePrepScript() missing %q", want)
		}
	}

	projectDir := t.TempDir()
	stateDir := t.TempDir()
	var pipedPrep string
	runner := &fakeRunner{
		handler: func(_ string, args []string, stdin string) (plugins.ExecResult, error) {
			switch args[0] {
			case "list":
				return plugins.ExecResult{Stdout: "opencode-proj-prep|Running\n"}, nil
			case "shell":
				if len(args) >= 4 && args[2] == "sh" && args[3] == "-c" {
					// Simulate ReadinessProbe failing on a pre-existing template without toolchain-ready.
					return plugins.ExecResult{ExitCode: 1}, nil
				}
				if len(args) >= 4 && args[2] == "sh" && args[3] == "-s" {
					pipedPrep = stdin
				}
				return plugins.ExecResult{}, nil
			default:
				return plugins.ExecResult{}, nil
			}
		},
	}

	p := agentvm.New(
		agentvm.WithRunner(runner),
		agentvm.WithStarter(&fakeStarter{}),
		agentvm.WithWorkspaceGate(func(context.Context, string) error { return nil }),
		agentvm.WithOutput(io.Discard, io.Discard),
	)
	inst, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName: "proj-prep",
		ProjectRoot:  projectDir,
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		AgentSpec: plugins.AgentGuestSpec{
			PrepScript:     "#!/bin/sh\necho agent-prep\n",
			ReadinessProbe: "[ -f /var/lib/codebox/toolchain-ready ]",
		},
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := inst.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	for _, want := range []string{
		"sudo -n mkdir -p /var/lib/codebox /opt/codebox",
		"sudo -n chown -R",
		"/usr/local/bin/*",
		"! command -v apk",
		"touch /var/lib/codebox/toolchain-ready",
		"echo agent-prep",
	} {
		if !strings.Contains(pipedPrep, want) {
			t.Errorf("piped guest prep script missing %q:\n%s", want, pipedPrep)
		}
	}
}

func TestVMNameOverrideRequiresManagedPrefixAndLinksRevocationProvenance(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	projectDir := t.TempDir()
	stateDir := t.TempDir()

	// Unprefixed, empty-suffix, or path-traversing vmName overrides MUST be rejected
	// so agent-vm never delivers plaintext secrets to a VM invisible to RevokeCredential.
	pReject := agentvm.New(agentvm.WithRunner(&fakeRunner{}), agentvm.WithOutput(io.Discard, io.Discard))
	for _, badCfg := range []string{
		`{"vmName":"my-custom-vm"}`,
		`{"vmName":"opencode-"}`,
		`{"vmName":"opencode-../escape"}`,
		`{"vmName":"opencode-bad name"}`,
	} {
		if _, err := pReject.Open(plugins.RuntimeOpenSpec{
			InstanceName:  "proj-a",
			ProjectRoot:   projectDir,
			StateDir:      stateDir,
			RuntimeConfig: json.RawMessage(badCfg),
		}); err == nil {
			t.Errorf("expected Open to reject invalid vmName config %s", badCfg)
		}
	}

	// Valid managed-prefix vmName override ("opencode-custom") with a distinct
	// spec.InstanceName ("proj-orig") must persist state under "custom" so
	// RunningInstances and RevokeCredential stay linked.
	runner := &fakeRunner{
		handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
			switch args[0] {
			case "list":
				return plugins.ExecResult{Stdout: "opencode-custom|Running\n"}, nil
			default:
				return plugins.ExecResult{}, nil
			}
		},
	}
	p := agentvm.New(
		agentvm.WithRunner(runner),
		agentvm.WithStarter(&fakeStarter{}),
		agentvm.WithWorkspaceGate(func(context.Context, string) error { return nil }),
		agentvm.WithOutput(io.Discard, io.Discard),
		agentvm.WithTimings(0, 2, 0, 2),
	)
	inst, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName:                 "proj-orig",
		ProjectRoot:                  projectDir,
		StateDir:                     stateDir,
		Isolation:                    plugins.IsolationFull,
		RuntimeConfig:                json.RawMessage(`{"vmName":"opencode-custom"}`),
		GuestCredentialsAcknowledged: true,
		ResolvedBindings: []plugins.ResolvedSecretBinding{{
			Binding:   plugins.SecretBinding{Kind: "github", GuestEnv: "GITHUB_TOKEN", Optional: true},
			Value:     "ghp-override",
			Source:    "store",
			Store:     "keychain",
			Reference: "github",
		}},
	})
	if err != nil {
		t.Fatalf("Open(opencode-custom): %v", err)
	}
	if inst.InstanceName() != "opencode-custom" {
		t.Fatalf("InstanceName() = %q, want opencode-custom", inst.InstanceName())
	}
	if err := inst.Start(ctx); err != nil {
		t.Fatalf("Start(): %v", err)
	}

	running, err := p.RunningInstances(ctx)
	if err != nil || !reflect.DeepEqual(running, []string{"opencode-custom"}) {
		t.Fatalf("RunningInstances() = (%v, %v), want [opencode-custom]", running, err)
	}

	var blocked *plugins.ErrRevocationBlocked
	if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:            "github",
		Store:            "keychain",
		StateDir:         stateDir,
		AffectsInference: false,
	}); !errors.As(err, &blocked) {
		t.Fatalf("expected *plugin.ErrRevocationBlocked for overridden VM, got %v", err)
	}
	if !reflect.DeepEqual(blocked.BoundInstances, []string{"opencode-custom"}) {
		t.Fatalf("BoundInstances = %v, want [opencode-custom]", blocked.BoundInstances)
	}
}

func TestStartRefusesWithoutConfiguredWorkspaceGate(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{}
	p := agentvm.New(
		agentvm.WithRunner(runner),
		agentvm.WithStarter(&fakeStarter{}),
		agentvm.WithOutput(io.Discard, io.Discard),
	)
	inst, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName:                 "proj-nogate",
		ProjectRoot:                  t.TempDir(),
		StateDir:                     t.TempDir(),
		Isolation:                    plugins.IsolationFull,
		GuestCredentialsAcknowledged: true,
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := inst.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "barrière") {
		t.Fatalf("expected fail-closed refusal without WorkspaceGate, got %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("expected zero limactl calls when WorkspaceGate is missing, got %+v", runner.calls)
	}
}

func TestRevokeCredentialBlocksOnMissingCorruptUnsupportedOrPendingState(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(t *testing.T, stateDir string)
	}{
		{
			name:  "missing-state",
			setup: func(t *testing.T, _ string) {},
		},
		{
			name: "corrupt-json",
			setup: func(t *testing.T, stateDir string) {
				p := rtutil.RuntimeInstanceStatePath(stateDir, agentvm.PluginID, "proj-unknown")
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("{not-json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "unsupported-schema",
			setup: func(t *testing.T, stateDir string) {
				p := rtutil.RuntimeInstanceStatePath(stateDir, agentvm.PluginID, "proj-unknown")
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(`{"schemaVersion":99,"instance":"proj-unknown","runtimeID":"agent-vm"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "pending-marker",
			setup: func(t *testing.T, stateDir string) {
				st := rtutil.InstanceState{
					Instance:         "proj-unknown",
					RuntimeID:        agentvm.PluginID,
					BoundCredentials: []string{rtutil.PendingBoundEntry},
				}
				if err := rtutil.WriteInstanceState(rtutil.RuntimeInstanceStatePath(stateDir, agentvm.PluginID, "proj-unknown"), st); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			tc.setup(t, stateDir)
			runner := &fakeRunner{
				handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
					if args[0] == "list" {
						return plugins.ExecResult{Stdout: "opencode-proj-unknown|Running\n"}, nil
					}
					return plugins.ExecResult{}, nil
				},
			}
			p := agentvm.New(agentvm.WithRunner(runner), agentvm.WithOutput(io.Discard, io.Discard))
			res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
				Entry:            "github",
				Store:            "keychain",
				StateDir:         stateDir,
				AffectsInference: false,
			})
			var blocked *plugins.ErrRevocationBlocked
			if !errors.As(err, &blocked) {
				t.Fatalf("%s: expected *plugin.ErrRevocationBlocked, got (%+v, %v)", tc.name, res, err)
			}
			if !reflect.DeepEqual(res.Pending, []string{"opencode-proj-unknown"}) {
				t.Fatalf("%s: Pending = %v, want [opencode-proj-unknown]", tc.name, res.Pending)
			}
		})
	}
}

func TestStartPersistsProvenanceBeforeDeliveringPlaintextSecrets(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	providerBinding := plugins.ResolvedSecretBinding{
		Binding: plugins.SecretBinding{
			Kind:     plugins.CredentialKind("openai-compatible"),
			GuestEnv: "OPENAI_COMPATIBLE_API_KEY",
			Provider: true,
		},
		Value:  "sk-provider-secret",
		Source: "store",
		Store:  "keychain",
	}
	githubBinding := plugins.ResolvedSecretBinding{
		Binding: plugins.SecretBinding{
			Kind:     plugins.CredentialKind("github"),
			GuestEnv: "GITHUB_TOKEN",
		},
		Value:  "ghp-added-secret",
		Source: "store",
		Store:  "keychain",
	}

	t.Run("state-written-before-copy-and-failed-copy-blocks-revocation", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		projectDir := t.TempDir()

		vmStatus := "Stopped"
		failCopy := false
		sawGitHubBeforeCopy := false
		runner := &fakeRunner{
			handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
				switch args[0] {
				case "list":
					return plugins.ExecResult{Stdout: "agent-vm-base|Stopped\nopencode-proj-order|" + vmStatus + "\n"}, nil
				case "copy":
					st, err := rtutil.ReadRuntimeInstanceState(stateDir, agentvm.PluginID, "proj-order")
					if err == nil && st != nil {
						verdict, _, _ := rtutil.EvaluateBoundEntry(st, "github", "keychain", nil)
						if verdict == rtutil.VerdictThisStore {
							sawGitHubBeforeCopy = true
						}
					}
					if failCopy {
						return plugins.ExecResult{ExitCode: 1, Stderr: "copy interrupted"}, nil
					}
					return plugins.ExecResult{}, nil
				default:
					return plugins.ExecResult{}, nil
				}
			},
		}
		p := agentvm.New(
			agentvm.WithRunner(runner),
			agentvm.WithStarter(&fakeStarter{}),
			agentvm.WithWorkspaceGate(func(context.Context, string) error { return nil }),
			agentvm.WithTimings(0, 2, 0, 2),
			agentvm.WithOutput(io.Discard, io.Discard),
		)

		// 1. Initial boot with provider binding only.
		specProviderOnly := plugins.RuntimeOpenSpec{
			InstanceName:                 "proj-order",
			ProjectRoot:                  projectDir,
			StateDir:                     stateDir,
			Isolation:                    plugins.IsolationFull,
			GuestCredentialsAcknowledged: true,
			ResolvedBindings:             []plugins.ResolvedSecretBinding{providerBinding},
		}
		inst1, err := p.Open(specProviderOnly)
		if err != nil {
			t.Fatalf("Open(1): %v", err)
		}
		if err := inst1.Start(ctx); err != nil {
			t.Fatalf("Start(1): %v", err)
		}
		vmStatus = "Running"

		// 2. While running, add github binding and inject a copy failure.
		// Provenance MUST already be persisted before limactl copy runs, so
		// RevokeCredential still blocks even after Start returns an error.
		failCopy = true
		specWithGitHub := specProviderOnly
		specWithGitHub.ResolvedBindings = []plugins.ResolvedSecretBinding{providerBinding, githubBinding}
		inst2, err := p.Open(specWithGitHub)
		if err != nil {
			t.Fatalf("Open(2): %v", err)
		}
		if err := inst2.Start(ctx); err == nil {
			t.Fatal("expected Start(2) to fail when limactl copy fails")
		}
		if !sawGitHubBeforeCopy {
			t.Fatal("expected github provenance to be persisted BEFORE limactl copy executed")
		}
		var blocked *plugins.ErrRevocationBlocked
		if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:            "github",
			Store:            "keychain",
			StateDir:         stateDir,
			AffectsInference: false,
		}); !errors.As(err, &blocked) {
			t.Fatalf("expected *plugin.ErrRevocationBlocked after failed copy, got %v", err)
		}

		// 3. Cold boot removing github: if limactl copy fails before overwriting
		// the guest env file, github MUST remain tracked conservatively.
		vmStatus = "Stopped"
		if err := inst1.Start(ctx); err == nil {
			t.Fatal("expected cold-boot Start with failing copy to return error")
		}
		vmStatus = "Running"
		if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:            "github",
			Store:            "keychain",
			StateDir:         stateDir,
			AffectsInference: false,
		}); !errors.As(err, &blocked) {
			t.Fatalf("expected conservative block after failed cold-boot copy, got %v", err)
		}

		// 4. Subsequent successful cold boot narrows state and unblocks revocation.
		vmStatus = "Stopped"
		failCopy = false
		if err := inst1.Start(ctx); err != nil {
			t.Fatalf("Start(cold boot retry): %v", err)
		}
		vmStatus = "Running"
		if res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:            "github",
			Store:            "keychain",
			StateDir:         stateDir,
			AffectsInference: false,
		}); err != nil || len(res.BlockedInstances) != 0 {
			t.Fatalf("expected revocation allowed after clean cold boot, got (%+v, %v)", res, err)
		}
	})

	t.Run("already-running-missing-state-stays-pending-until-cold-boot", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		projectDir := t.TempDir()
		vmStatus := "Running"
		runner := &fakeRunner{
			handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
				if args[0] == "list" {
					return plugins.ExecResult{Stdout: "opencode-proj-nostate|" + vmStatus + "\n"}, nil
				}
				return plugins.ExecResult{}, nil
			},
		}
		p := agentvm.New(
			agentvm.WithRunner(runner),
			agentvm.WithStarter(&fakeStarter{}),
			agentvm.WithWorkspaceGate(func(context.Context, string) error { return nil }),
			agentvm.WithTimings(0, 2, 0, 2),
			agentvm.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:                 "proj-nostate",
			ProjectRoot:                  projectDir,
			StateDir:                     stateDir,
			Isolation:                    plugins.IsolationFull,
			GuestCredentialsAcknowledged: true,
			ResolvedBindings:             []plugins.ResolvedSecretBinding{providerBinding},
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		if err := inst.Start(ctx); err != nil {
			t.Fatalf("Start(running without state): %v", err)
		}
		var blocked *plugins.ErrRevocationBlocked
		if res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:            "github",
			Store:            "keychain",
			StateDir:         stateDir,
			AffectsInference: false,
		}); !errors.As(err, &blocked) || !reflect.DeepEqual(res.Pending, []string{"opencode-proj-nostate"}) {
			t.Fatalf("expected pending block for already-running VM with missing prior state, got (%+v, %v)", res, err)
		}
		// After stop + cold boot, pending marker clears and github revocation succeeds.
		vmStatus = "Stopped"
		if err := inst.Start(ctx); err != nil {
			t.Fatalf("Start(cold boot): %v", err)
		}
		vmStatus = "Running"
		if res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:            "github",
			Store:            "keychain",
			StateDir:         stateDir,
			AffectsInference: false,
		}); err != nil || len(res.BlockedInstances) != 0 {
			t.Fatalf("expected unblocked revocation after cold boot, got (%+v, %v)", res, err)
		}
	})

	t.Run("stopped-existing-missing-state-failed-copy-stays-pending", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		projectDir := t.TempDir()
		vmStatus := "Stopped"
		failCopy := true
		runner := &fakeRunner{
			handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
				switch args[0] {
				case "list":
					return plugins.ExecResult{Stdout: "opencode-proj-stopped-nostate|" + vmStatus + "\n"}, nil
				case "copy":
					if failCopy {
						return plugins.ExecResult{ExitCode: 1, Stderr: "copy failed"}, nil
					}
					return plugins.ExecResult{}, nil
				default:
					return plugins.ExecResult{}, nil
				}
			},
		}
		p := agentvm.New(
			agentvm.WithRunner(runner),
			agentvm.WithStarter(&fakeStarter{}),
			agentvm.WithWorkspaceGate(func(context.Context, string) error { return nil }),
			agentvm.WithTimings(0, 2, 0, 2),
			agentvm.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:                 "proj-stopped-nostate",
			ProjectRoot:                  projectDir,
			StateDir:                     stateDir,
			Isolation:                    plugins.IsolationFull,
			GuestCredentialsAcknowledged: true,
			ResolvedBindings:             []plugins.ResolvedSecretBinding{providerBinding},
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		// Stopped existing VM with no state file: limactl start boots it, then
		// pushGuestEnv fails before replacing any prior /tmp env file.
		if err := inst.Start(ctx); err == nil {
			t.Fatal("expected Start to fail when copy fails")
		}
		vmStatus = "Running"
		var blocked *plugins.ErrRevocationBlocked
		if res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:            "github",
			Store:            "keychain",
			StateDir:         stateDir,
			AffectsInference: false,
		}); !errors.As(err, &blocked) || !reflect.DeepEqual(res.Pending, []string{"opencode-proj-stopped-nostate"}) {
			t.Fatalf("expected pending block after failed cold-boot copy on untracked VM, got (%+v, %v)", res, err)
		}
		// Once cold boot succeeds cleanly, pending marker is cleared.
		vmStatus = "Stopped"
		failCopy = false
		if err := inst.Start(ctx); err != nil {
			t.Fatalf("Start(retry cold boot): %v", err)
		}
		vmStatus = "Running"
		if res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:            "github",
			Store:            "keychain",
			StateDir:         stateDir,
			AffectsInference: false,
		}); err != nil || len(res.BlockedInstances) != 0 {
			t.Fatalf("expected unblocked revocation after clean cold boot, got (%+v, %v)", res, err)
		}
	})

	t.Run("unwritable-state-dir-aborts-before-copy", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("POSIX directory permission enforcement requires non-root Unix")
		}
		t.Parallel()
		stateDir := t.TempDir()
		projectDir := t.TempDir()
		vmStatus := "Stopped"
		copyCalls := 0
		runner := &fakeRunner{
			handler: func(_ string, args []string, _ string) (plugins.ExecResult, error) {
				switch args[0] {
				case "list":
					return plugins.ExecResult{Stdout: "agent-vm-base|Stopped\nopencode-proj-ro|" + vmStatus + "\n"}, nil
				case "copy":
					copyCalls++
					return plugins.ExecResult{}, nil
				default:
					return plugins.ExecResult{}, nil
				}
			},
		}
		p := agentvm.New(
			agentvm.WithRunner(runner),
			agentvm.WithStarter(&fakeStarter{}),
			agentvm.WithWorkspaceGate(func(context.Context, string) error { return nil }),
			agentvm.WithTimings(0, 2, 0, 2),
			agentvm.WithOutput(io.Discard, io.Discard),
		)

		spec1 := plugins.RuntimeOpenSpec{
			InstanceName:                 "proj-ro",
			ProjectRoot:                  projectDir,
			StateDir:                     stateDir,
			Isolation:                    plugins.IsolationFull,
			GuestCredentialsAcknowledged: true,
			ResolvedBindings:             []plugins.ResolvedSecretBinding{providerBinding},
		}
		inst1, err := p.Open(spec1)
		if err != nil {
			t.Fatalf("Open(1): %v", err)
		}
		if err := inst1.Start(ctx); err != nil {
			t.Fatalf("Start(1): %v", err)
		}
		vmStatus = "Running"

		// Make the instance directory read-only while leaving its staging
		// subdirectory writable, reproducing a state-write failure after startup.
		instDir := rtutil.InstanceStateDir(stateDir, "proj-ro")
		if err := os.Chmod(instDir, 0o500); err != nil {
			t.Fatalf("chmod instDir: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(instDir, 0o755) })

		copiesBefore := copyCalls
		spec2 := spec1
		spec2.ResolvedBindings = []plugins.ResolvedSecretBinding{providerBinding, githubBinding}
		inst2, err := p.Open(spec2)
		if err != nil {
			t.Fatalf("Open(2): %v", err)
		}
		if err := inst2.Start(ctx); err == nil {
			t.Fatal("expected Start(2) to fail when instance state directory is read-only")
		}
		if copyCalls != copiesBefore {
			t.Fatalf("limactl copy MUST NOT run when state persistence fails (before=%d, after=%d)", copiesBefore, copyCalls)
		}
		staged, err := os.ReadFile(filepath.Join(instDir, "agent-vm", "guest.env"))
		if err != nil {
			t.Fatalf("read staged guest.env: %v", err)
		}
		if strings.Contains(string(staged), "ghp-added-secret") || strings.Contains(string(staged), "GITHUB_TOKEN") {
			t.Fatalf("failed Start leaked added secret into staged guest.env:\n%s", string(staged))
		}
	})
}

func TestAgentVMLogsFallsBackToLegacySingletonLogPath(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stateDir := t.TempDir()
	legacyLogDir := rtutil.InstanceStateDir(stateDir, "opencode-agent-vm")
	if err := os.MkdirAll(legacyLogDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyLogPath := filepath.Join(legacyLogDir, "agent-vm.log")
	if err := os.WriteFile(legacyLogPath, []byte("legacy log line\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var calls [][]string
	p := agentvm.New(
		agentvm.WithInteractive(func(_ context.Context, _ []string, name string, args ...string) error {
			calls = append(calls, append([]string{name}, args...))
			return nil
		}),
		agentvm.WithOutput(io.Discard, io.Discard),
	)
	inst, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName:  "codebox-sandbox",
		ProjectRoot:   t.TempDir(),
		StateDir:      stateDir,
		RuntimeConfig: json.RawMessage(`{"vmName":"opencode-agent-vm"}`),
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}

	if err := inst.Logs(ctx, false); err != nil {
		t.Fatalf("Logs(follow=false): %v", err)
	}
	if err := inst.Logs(ctx, true); err != nil {
		t.Fatalf("Logs(follow=true): %v", err)
	}
	want := [][]string{
		{"tail", legacyLogPath},
		{"tail", "-f", legacyLogPath},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("tail invocations = %v, want %v", calls, want)
	}

	// Once a primary plugin-scoped log exists and is at least as new, it takes precedence.
	primaryLogDir := rtutil.InstanceStateDir(stateDir, "agent-vm")
	if err := os.MkdirAll(primaryLogDir, 0o700); err != nil {
		t.Fatal(err)
	}
	primaryLogPath := filepath.Join(primaryLogDir, "agent-vm.log")
	if err := os.WriteFile(primaryLogPath, []byte("primary log line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	older := time.Now().Add(-2 * time.Minute)
	newer := time.Now().Add(-1 * time.Minute)
	if err := os.Chtimes(legacyLogPath, older, older); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(primaryLogPath, newer, newer); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if err := inst.Logs(ctx, false); err != nil {
		t.Fatalf("Logs(primary): %v", err)
	}
	if !reflect.DeepEqual(calls, [][]string{{"tail", primaryLogPath}}) {
		t.Fatalf("tail primary invocation = %v, want [[tail %s]]", calls, primaryLogPath)
	}

	// If a legacy singleton launch subsequently writes a newer log, Logs follows the newer legacy log.
	newest := time.Now()
	if err := os.Chtimes(legacyLogPath, newest, newest); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if err := inst.Logs(ctx, false); err != nil {
		t.Fatalf("Logs(newer legacy): %v", err)
	}
	if !reflect.DeepEqual(calls, [][]string{{"tail", legacyLogPath}}) {
		t.Fatalf("tail newer legacy invocation = %v, want [[tail %s]]", calls, legacyLogPath)
	}

	// Clean must also delete legacy singleton staged secrets directory.
	legacyStage := filepath.Join(legacyLogDir, "agent-vm")
	if err := os.MkdirAll(legacyStage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyStage, "guest.env"), []byte("KEY=val\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanPlugin := agentvm.New(
		agentvm.WithRunner(&fakeRunner{
			handler: func(name string, args []string, _ string) (plugins.ExecResult, error) {
				if name == "limactl" && len(args) > 0 && args[0] == "list" {
					return plugins.ExecResult{Stdout: ""}, nil
				}
				return plugins.ExecResult{}, nil
			},
		}),
		agentvm.WithOutput(io.Discard, io.Discard),
	)
	cleanInst, err := cleanPlugin.Open(plugins.RuntimeOpenSpec{
		InstanceName:  "codebox-sandbox",
		ProjectRoot:   t.TempDir(),
		StateDir:      stateDir,
		RuntimeConfig: json.RawMessage(`{"vmName":"opencode-agent-vm"}`),
	})
	if err != nil {
		t.Fatalf("Open(clean): %v", err)
	}
	if err := cleanInst.Clean(ctx); err != nil {
		t.Fatalf("Clean(): %v", err)
	}
	if _, err := os.Stat(legacyStage); !os.IsNotExist(err) {
		t.Fatalf("legacy stage dir %s should be removed by Clean, stat err=%v", legacyStage, err)
	}
}
