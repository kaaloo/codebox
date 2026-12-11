package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/plugins"
)

type fakeACPStream struct {
	pr        *io.PipeReader
	pw        *io.PipeWriter
	outR      *io.PipeReader
	outW      *io.PipeWriter
	errR      *io.PipeReader
	errW      *io.PipeWriter
	done      chan struct{}
	mu        sync.Mutex
	captured  string
	closeOnce sync.Once
}

func newFakeACPStream() *fakeACPStream {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	s := &fakeACPStream{
		pr:   inR,
		pw:   inW,
		outR: outR,
		outW: outW,
		errR: errR,
		errW: errW,
		done: make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		defer outW.Close()
		defer errW.Close()
		data, _ := io.ReadAll(inR)
		s.mu.Lock()
		s.captured = string(data)
		s.mu.Unlock()
		_, _ = outW.Write(data)
	}()
	return s
}

func (s *fakeACPStream) Stdin() io.WriteCloser { return s.pw }
func (s *fakeACPStream) Stdout() io.Reader     { return s.outR }
func (s *fakeACPStream) Stderr() io.Reader     { return s.errR }
func (s *fakeACPStream) Wait(context.Context) (int, error) {
	<-s.done
	return 0, nil
}
func (s *fakeACPStream) Kill(context.Context) error { return s.Close() }
func (s *fakeACPStream) Close() error {
	s.closeOnce.Do(func() {
		_ = s.pw.Close()
		_ = s.pr.Close()
	})
	return nil
}

type fakeACPRuntime struct {
	id         string
	startCalls int
	runCalls   int
	lastStream *fakeACPStream
	startErr   error
}

func (r *fakeACPRuntime) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: r.id, DisplayName: r.id}
}

func (r *fakeACPRuntime) Capabilities() plugins.RuntimeCapabilities {
	return plugins.RuntimeCapabilities{
		WorkspaceMode:        plugins.WorkspaceSealed,
		SecretTransport:      plugins.SecretTransportProxy,
		SupportsNonTTYStream: true,
	}
}

func (r *fakeACPRuntime) SupportedOS() []string                              { return nil }
func (r *fakeACPRuntime) ConfigFields() []plugins.FieldSpec                  { return nil }
func (r *fakeACPRuntime) CheckInstalled(context.Context) (bool, string)      { return true, "" }
func (r *fakeACPRuntime) RunningInstances(context.Context) ([]string, error) { return nil, nil }
func (r *fakeACPRuntime) StopInstance(context.Context, string) error         { return nil }
func (r *fakeACPRuntime) RevokeCredential(context.Context, plugins.RevokeRequest) (plugins.RevokeResult, error) {
	return plugins.RevokeResult{}, nil
}
func (r *fakeACPRuntime) GuestLoopbackURL(int) (string, error) { return "", nil }
func (r *fakeACPRuntime) Open(spec plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	return &fakeACPInstance{rt: r, name: spec.InstanceName}, nil
}

type fakeACPInstance struct {
	rt   *fakeACPRuntime
	name string
}

func (i *fakeACPInstance) PluginID() string     { return i.rt.id }
func (i *fakeACPInstance) InstanceName() string { return i.name }
func (i *fakeACPInstance) Start(context.Context) error {
	i.rt.startCalls++
	return i.rt.startErr
}
func (i *fakeACPInstance) Stop(context.Context) error               { return nil }
func (i *fakeACPInstance) Restart(context.Context) error            { return nil }
func (i *fakeACPInstance) Recreate(context.Context) error           { return nil }
func (i *fakeACPInstance) Clean(context.Context) error              { return nil }
func (i *fakeACPInstance) Doctor(context.Context) error             { return nil }
func (i *fakeACPInstance) Logs(context.Context, bool) error         { return nil }
func (i *fakeACPInstance) Shell(context.Context) error              { return nil }
func (i *fakeACPInstance) IsRunning(context.Context) (bool, error)  { return false, nil }
func (i *fakeACPInstance) Endpoint(context.Context) (string, error) { return "", nil }
func (i *fakeACPInstance) Status(context.Context) (string, error)   { return "running", nil }
func (i *fakeACPInstance) WaitReady(context.Context) error          { return nil }
func (i *fakeACPInstance) Session(context.Context) (plugins.GuestSession, error) {
	return &fakeACPSession{rt: i.rt}, nil
}

type fakeACPSession struct{ rt *fakeACPRuntime }

func (s *fakeACPSession) WorkspacePath() string { return "/workspace" }
func (s *fakeACPSession) Exec(context.Context, string, ...string) (plugins.ExecResult, error) {
	return plugins.ExecResult{}, nil
}
func (s *fakeACPSession) ExecShell(context.Context, string) (plugins.ExecResult, error) {
	return plugins.ExecResult{}, nil
}
func (s *fakeACPSession) ExecInteractive(context.Context, string, map[string]string, string, ...string) error {
	return nil
}
func (s *fakeACPSession) CopyFile(context.Context, string, string, os.FileMode) error { return nil }
func (s *fakeACPSession) WriteBytes(context.Context, []byte, string, os.FileMode) error {
	return nil
}
func (s *fakeACPSession) ExecStream(context.Context, string, string, ...string) (plugins.BidirectionalStream, error) {
	s.rt.runCalls++
	st := newFakeACPStream()
	s.rt.lastStream = st
	return st, nil
}

func TestACPCmdStartsPreparedRuntimeAndMediatesInput(t *testing.T) {
	rt := &fakeACPRuntime{id: "acp-vm"}
	reg := buildSyntheticRegistry(t, rt)
	inv := InvocationContext{Registry: reg}
	d, err := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID:    "acp-vm",
		AgentID:      "opencode",
		InstanceName: "cb-acp-test",
		ProjectRoot:  t.TempDir(),
		StateDir:     t.TempDir(),
		Isolation:    plugins.IsolationFull,
		UseACP:       true,
		Endpoints: []plugins.InferenceEndpoint{{
			InstanceID:     "openai-compatible",
			Kind:           "openai-compatible",
			DisplayName:    "OpenAI Compatible",
			Protocol:       plugins.ProtocolOpenAICompletions,
			HostBaseURL:    "https://api.openai.com/v1",
			GuestBaseURL:   "https://api.openai.com/v1",
			AllowHosts:     []string{"api.openai.com"},
			GuestAPIKeyEnv: "OPENAI_COMPATIBLE_API_KEY",
			RequiresKey:    true,
			Models: []plugins.ModelSpec{{
				Alias:      "gpt-4.1",
				APIModelID: "gpt-4.1",
				Name:       "GPT-4.1",
				Default:    true,
			}},
		}},
		SelectedModel: "openai-compatible/gpt-4.1",
	})
	if err != nil {
		t.Fatalf("core.NewDispatcher: %v", err)
	}
	input := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{\"clientCapabilities\":{\"fs\":{\"readTextFile\":true,\"writeTextFile\":true},\"terminal\":true}}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"session/new\",\"params\":{\"cwd\":\"/host/project\",\"mcpServers\":[]}}\n"
	var output, diagnostics bytes.Buffer
	code, err := acpCmdWithInvocation(inv, d, codebox.Config{Harness: codebox.HarnessOpenCode, Isolation: codebox.IsolationFull}, "acp-vm", nil, codebox.ManagedOverlay{},
		io.NopCloser(strings.NewReader(input)), &output, &diagnostics)
	if err != nil || code != 0 {
		t.Fatalf("acpCmdWithInvocation = code %d, err %v", code, err)
	}
	if rt.startCalls != 1 || rt.runCalls != 1 {
		t.Fatalf("Start/RunACP calls = %d/%d, want 1/1", rt.startCalls, rt.runCalls)
	}
	rt.lastStream.mu.Lock()
	captured := rt.lastStream.captured
	rt.lastStream.mu.Unlock()
	if output.String() != captured {
		t.Fatal("protocol output includes bytes other than the mediated ACP stream")
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("ACP output lines = %d, want 2: %q", len(lines), output.String())
	}
	var initialize, session map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &initialize); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &session); err != nil {
		t.Fatal(err)
	}
	capabilities := initialize["params"].(map[string]any)["clientCapabilities"].(map[string]any)
	if capabilities["terminal"] != false {
		t.Fatalf("terminal capability = %#v, want false", capabilities["terminal"])
	}
	fs := capabilities["fs"].(map[string]any)
	if fs["readTextFile"] != false || fs["writeTextFile"] != false {
		t.Fatalf("filesystem capabilities = %#v, want disabled", fs)
	}
	if session["params"].(map[string]any)["cwd"] != "/workspace" {
		t.Fatalf("session cwd = %#v, want /workspace", session["params"].(map[string]any)["cwd"])
	}
}

func TestACPCmdRejectsUnsupportedConfigurationBeforeBackend(t *testing.T) {
	for _, test := range []struct {
		name    string
		runtime string
		config  codebox.Config
	}{
		{name: "runtime", runtime: string(codebox.RuntimeAgentVM), config: codebox.Config{Harness: codebox.HarnessOpenCode, Isolation: codebox.IsolationFull}},
		{name: "isolation", runtime: string(codebox.RuntimeMicrosandbox), config: codebox.Config{Harness: codebox.HarnessOpenCode, Isolation: codebox.IsolationBackend}},
		{name: "harness", runtime: string(codebox.RuntimeMicrosandbox), config: codebox.Config{Harness: codebox.HarnessPi, Isolation: codebox.IsolationFull}},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, err := acpCmd(nil, test.config, test.runtime, io.NopCloser(strings.NewReader("")), io.Discard, io.Discard)
			if err == nil || code != 2 {
				t.Fatalf("acpCmd = code %d, err %v, want configuration refusal", code, err)
			}
		})
	}
}

func TestACPParseAndLaunchClassification(t *testing.T) {
	parsed, err := parseArgs([]string{"acp"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if parsed.action != "acp" || !isLaunchAction(parsed.action) {
		t.Fatalf("ACP action/classification = %q / %v", parsed.action, isLaunchAction(parsed.action))
	}
}

func TestACPCmdRejectsMissingDispatcher(t *testing.T) {
	rt := &fakeACPRuntime{id: "acp-vm"}
	reg := buildSyntheticRegistry(t, rt)
	inv := InvocationContext{Registry: reg}
	code, err := acpCmdWithInvocation(inv, nil, codebox.Config{Harness: codebox.HarnessOpenCode, Isolation: codebox.IsolationFull}, "acp-vm", nil, codebox.ManagedOverlay{},
		io.NopCloser(strings.NewReader("")), io.Discard, io.Discard)
	if code != 1 || err == nil || !strings.Contains(err.Error(), "missing runtime dispatcher for ACP") {
		t.Fatalf("acpCmdWithInvocation(nil dispatcher) = (%d, %v), want missing dispatcher error", code, err)
	}
}
