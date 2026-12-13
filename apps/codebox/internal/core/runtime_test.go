package core_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/agent/opencode"
	"github.com/etalab-ia/codebox/plugins/agent/pi"
	"github.com/etalab-ia/codebox/plugins/provider/local"
	"github.com/etalab-ia/codebox/plugins/provider/mistral"
	"github.com/etalab-ia/codebox/plugins/provider/openaicompat"
)

// --- Fake Proxy Reconciling Runtime (pure Go, tests core.Dispatcher & core.Revoker) ---

type fakeProxyRuntime struct {
	mu               sync.Mutex
	id               string
	running          map[string]bool
	instancePorts    map[string][]plugins.PortMapping
	portInspectErr   map[string]error
	stoppedCalls     []string
	revokeDryCalls   []plugins.RevokeRequest
	revokeLiveCalls  []plugins.RevokeRequest
	dryRevokedEnvs   []string
	liveRevokeResult plugins.RevokeResult
	instances        map[string]*fakeProxyInstance
	openValidate     func(plugins.RuntimeOpenSpec) error
	// caps, when non-nil, overrides the default full-featured capabilities.
	caps *plugins.RuntimeCapabilities
	// callLog, when non-nil, records "<id>:dry"/"<id>:live" revoke calls in
	// order, shared across runtimes to assert cross-runtime phase ordering.
	callLog *[]string
}

func newFakeProxyRuntime(id string) *fakeProxyRuntime {
	return &fakeProxyRuntime{
		id:             id,
		running:        map[string]bool{},
		instancePorts:  map[string][]plugins.PortMapping{},
		portInspectErr: map[string]error{},
		instances:      map[string]*fakeProxyInstance{},
	}
}

func (r *fakeProxyRuntime) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: r.id, DisplayName: "FakeProxy(" + r.id + ")", Description: "Test proxy runtime."}
}

func (r *fakeProxyRuntime) Capabilities() plugins.RuntimeCapabilities {
	if r.caps != nil {
		return *r.caps
	}
	return plugins.RuntimeCapabilities{
		WorkspaceMode:        plugins.WorkspaceSealed,
		SecretTransport:      plugins.SecretTransportProxy,
		SupportsBackendMode:  true,
		SupportsNonTTYStream: true,
		SupportsHostLoopback: true,
		SupportsPortForward:  true,
		SupportsEgressPolicy: true,
		SupportsBrowserImage: true,
		SupportsReconcile:    true,
	}
}

func (r *fakeProxyRuntime) ConfigFields() []plugins.FieldSpec             { return nil }
func (r *fakeProxyRuntime) CheckInstalled(context.Context) (bool, string) { return true, "" }
func (r *fakeProxyRuntime) GuestLoopbackURL(port int) (string, error) {
	return "http://host.test.internal:" + strings.TrimSpace(json.Number(string(rune('0'))).String()), nil
}

func (r *fakeProxyRuntime) Open(spec plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.openValidate != nil {
		if err := r.openValidate(spec); err != nil {
			return nil, err
		}
	}
	if existing, ok := r.instances[spec.InstanceName]; ok {
		existing.spec = spec
		return existing, nil
	}
	inst := &fakeProxyInstance{
		rt:   r,
		spec: spec,
		sess: &fakeGuestSession{workspace: "/workspace"},
	}
	r.instances[spec.InstanceName] = inst
	return inst, nil
}

func (r *fakeProxyRuntime) RunningInstances(context.Context) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for name, on := range r.running {
		if on {
			out = append(out, name)
		}
	}
	return out, nil
}

func (r *fakeProxyRuntime) StopInstance(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stoppedCalls = append(r.stoppedCalls, name)
	r.running[name] = false
	return nil
}

func (r *fakeProxyRuntime) InstancePortMappings(_ context.Context, name string) ([]plugins.PortMapping, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err, hasErr := r.portInspectErr[name]; hasErr {
		return nil, err
	}
	ports, ok := r.instancePorts[name]
	if !ok {
		return nil, errors.New("instance not found")
	}
	return append([]plugins.PortMapping(nil), ports...), nil
}

func (r *fakeProxyRuntime) RevokeCredential(_ context.Context, req plugins.RevokeRequest) (plugins.RevokeResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.DryRun {
		r.revokeDryCalls = append(r.revokeDryCalls, req)
		if r.callLog != nil {
			*r.callLog = append(*r.callLog, r.id+":dry")
		}
		return plugins.RevokeResult{RevokedEnvs: append([]string(nil), r.dryRevokedEnvs...)}, nil
	}
	r.revokeLiveCalls = append(r.revokeLiveCalls, req)
	if r.callLog != nil {
		*r.callLog = append(*r.callLog, r.id+":live")
	}
	return r.liveRevokeResult, nil
}

type fakeProxyInstance struct {
	rt              *fakeProxyRuntime
	spec            plugins.RuntimeOpenSpec
	reconcileCalled int
	startCalled     int
	sess            *fakeGuestSession
}

func (i *fakeProxyInstance) PluginID() string     { return i.rt.id }
func (i *fakeProxyInstance) InstanceName() string { return i.spec.InstanceName }
func (i *fakeProxyInstance) Start(context.Context) error {
	i.startCalled++
	i.rt.mu.Lock()
	i.rt.running[i.spec.InstanceName] = true
	i.rt.mu.Unlock()
	return nil
}
func (i *fakeProxyInstance) Reconcile(context.Context) error {
	i.reconcileCalled++
	i.rt.mu.Lock()
	i.rt.running[i.spec.InstanceName] = true
	i.rt.mu.Unlock()
	return nil
}
func (i *fakeProxyInstance) Stop(ctx context.Context) error {
	return i.rt.StopInstance(ctx, i.spec.InstanceName)
}
func (i *fakeProxyInstance) Restart(ctx context.Context) error  { return i.Start(ctx) }
func (i *fakeProxyInstance) Recreate(ctx context.Context) error { return i.Start(ctx) }
func (i *fakeProxyInstance) Clean(context.Context) error        { return nil }
func (i *fakeProxyInstance) Doctor(context.Context) error       { return nil }
func (i *fakeProxyInstance) Logs(context.Context, bool) error   { return nil }
func (i *fakeProxyInstance) Shell(context.Context) error        { return nil }
func (i *fakeProxyInstance) IsRunning(context.Context) (bool, error) {
	i.rt.mu.Lock()
	defer i.rt.mu.Unlock()
	return i.rt.running[i.spec.InstanceName], nil
}
func (i *fakeProxyInstance) Endpoint(context.Context) (string, error) {
	return "http://127.0.0.1:4096", nil
}
func (i *fakeProxyInstance) Status(context.Context) (string, error) {
	return i.spec.InstanceName + " : running", nil
}
func (i *fakeProxyInstance) WaitReady(context.Context) error { return nil }
func (i *fakeProxyInstance) Session(context.Context) (plugins.GuestSession, error) {
	return i.sess, nil
}
func (i *fakeProxyInstance) PortMappings(ctx context.Context) ([]plugins.PortMapping, error) {
	return i.rt.InstancePortMappings(ctx, i.spec.InstanceName)
}
func (i *fakeProxyInstance) DesiredPorts() []plugins.PortMapping {
	var out []plugins.PortMapping
	if i.spec.Isolation == plugins.IsolationBackend {
		out = append(out, plugins.PortMapping{Host: 4096, Guest: 4096})
	}
	if i.spec.PortsConfigured {
		out = append(out, i.spec.Ports...)
	}
	return out
}

type fakeGuestSession struct {
	mu               sync.Mutex
	workspace        string
	written          map[string][]byte
	shellScripts     []string
	interactiveCmd   string
	interactiveArgs  []string
	interactiveCwd   string
	execShellHandler func(script string) (plugins.ExecResult, error)
}

func (s *fakeGuestSession) WorkspacePath() string { return s.workspace }
func (s *fakeGuestSession) Exec(_ context.Context, cmd string, args ...string) (plugins.ExecResult, error) {
	if cmd == "opencode" && len(args) == 1 && args[0] == "--help" {
		return plugins.ExecResult{Stdout: "opencode [--continue]"}, nil
	}
	return plugins.ExecResult{}, nil
}
func (s *fakeGuestSession) ExecShell(_ context.Context, script string) (plugins.ExecResult, error) {
	s.mu.Lock()
	s.shellScripts = append(s.shellScripts, script)
	h := s.execShellHandler
	s.mu.Unlock()
	if h != nil {
		return h(script)
	}
	return plugins.ExecResult{}, nil
}
func (s *fakeGuestSession) ExecInteractive(_ context.Context, cwd string, _ map[string]string, cmd string, args ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interactiveCwd = cwd
	s.interactiveCmd = cmd
	s.interactiveArgs = append([]string(nil), args...)
	return nil
}
func (s *fakeGuestSession) CopyFile(_ context.Context, hostPath, guestPath string, mode os.FileMode) error {
	data, err := os.ReadFile(hostPath)
	if err != nil {
		return err
	}
	return s.WriteBytes(context.Background(), data, guestPath, mode)
}
func (s *fakeGuestSession) WriteBytes(_ context.Context, data []byte, guestPath string, _ os.FileMode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.written == nil {
		s.written = map[string][]byte{}
	}
	s.written[guestPath] = append([]byte(nil), data...)
	return nil
}

// buildTestRegistry registers proxyRT as the default runtime plus any extra
// synthetic proxy-transport runtimes used to exercise cross-runtime behavior.
func buildTestRegistry(t *testing.T, proxyRT *fakeProxyRuntime, extra ...*fakeProxyRuntime) *plugins.Registry {
	t.Helper()
	reg := plugins.NewRegistry(
		plugins.WithGOOS("linux"),
		plugins.WithDefaults(plugins.BuildDefaults{
			Runtime:  proxyRT.Meta().ID,
			Agent:    "opencode",
			Provider: "openai-compatible",
		}),
	)
	if err := reg.RegisterRuntime(proxyRT); err != nil {
		t.Fatal(err)
	}
	for _, rt := range extra {
		if err := reg.RegisterRuntime(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.RegisterAgent(opencode.New()); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAgent(pi.New()); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterProvider(openaicompat.New()); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterProvider(mistral.New()); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterProvider(local.New()); err != nil {
		t.Fatal(err)
	}
	return reg
}

func sampleEndpoint() plugins.InferenceEndpoint {
	return plugins.InferenceEndpoint{
		InstanceID:     "openai-compatible",
		Kind:           "openai-compatible",
		DisplayName:    "OpenAI Compatible",
		Protocol:       plugins.ProtocolOpenAICompletions,
		HostBaseURL:    "https://api.example.com/v1",
		GuestBaseURL:   "https://api.example.com/v1",
		AllowHosts:     []string{"api.example.com"},
		GuestAPIKeyEnv: "OPENAI_COMPATIBLE_API_KEY",
		RequiresKey:    true,
		CredentialRef:  "openai-compatible:api.example.com",
		Models: []plugins.ModelSpec{{
			Alias:      "deepseek-v4",
			APIModelID: "deepseek-v4",
			Name:       "DeepSeek v4",
			Context:    64000,
			Output:     8192,
			Default:    true,
		}},
	}
}

func TestDispatcherStartOrReconcileAndLaunchInteractiveCrossMatrix(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for _, agentID := range []string{"opencode", "pi"} {
		agentID := agentID
		t.Run("proxy-runtime/"+agentID, func(t *testing.T) {
			t.Parallel()
			proxyRT := newFakeProxyRuntime("proxy-vm")
			reg := buildTestRegistry(t, proxyRT)

			d, err := core.NewDispatcher(reg, core.ProjectLaunchContext{
				RuntimeID:     "proxy-vm",
				AgentID:       agentID,
				InstanceName:  "proj-matrix",
				ProjectName:   "mon-projet",
				ProjectRoot:   t.TempDir(),
				StateDir:      t.TempDir(),
				Isolation:     plugins.IsolationFull,
				NetworkMode:   plugins.NetworkModeStrict,
				Endpoints:     []plugins.InferenceEndpoint{sampleEndpoint()},
				SelectedModel: "openai-compatible/deepseek-v4",
			}, core.WithOutput(io.Discard, io.Discard))
			if err != nil {
				t.Fatalf("NewDispatcher(): %v", err)
			}

			inst, err := d.StartOrReconcile(ctx, "proxy-vm")
			if err != nil {
				t.Fatalf("StartOrReconcile(%s): %v", agentID, err)
			}
			// Proxy runtime implements plugin.Reconciler -> Reconcile must be called, not Start.
			fi := inst.(*fakeProxyInstance)
			if fi.reconcileCalled != 1 || fi.startCalled != 0 {
				t.Fatalf("expected Reconcile=1 Start=0, got Reconcile=%d Start=%d", fi.reconcileCalled, fi.startCalled)
			}
			if len(fi.spec.AgentSpec.BootEnv) == 0 || fi.spec.AgentSpec.PrepScript == "" {
				t.Fatalf("AgentGuestSpec not propagated to RuntimeOpenSpec: %+v", fi.spec.AgentSpec)
			}

			if err := d.LaunchInteractive(ctx, "proxy-vm"); err != nil {
				t.Fatalf("LaunchInteractive(%s): %v", agentID, err)
			}
			// Status bar archive must have been uploaded before launching TUI.
			foundArchive := false
			for path := range fi.sess.written {
				if strings.HasPrefix(path, "/tmp/codebox-status-") && strings.HasSuffix(path, ".tar.gz") {
					foundArchive = true
				}
			}
			if !foundArchive {
				t.Fatalf("expected managed status bar archive written to guest, wrote: %v", fi.sess.written)
			}
			if fi.sess.interactiveCmd != agentID {
				t.Fatalf("interactiveCmd = %q, want %q", fi.sess.interactiveCmd, agentID)
			}
		})
	}
}

func TestDispatcherCapabilityNegotiationAndMountedWorkspaceGate(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	proxyRT := newFakeProxyRuntime("proxy-vm")
	otherRT := newFakeProxyRuntime("other-rt")
	otherRT.caps = &plugins.RuntimeCapabilities{
		WorkspaceMode:        plugins.WorkspaceMounted,
		SecretTransport:      plugins.SecretTransportProxy,
		SupportsBackendMode:  false,
		SupportsNonTTYStream: false,
		SupportsHostLoopback: false,
	}
	reg := buildTestRegistry(t, proxyRT, otherRT)

	// 1. Pi + backend isolation -> refused upfront.
	dPiBackend, _ := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID: "proxy-vm",
		AgentID:   "pi",
		Isolation: plugins.IsolationBackend,
		Endpoints: []plugins.InferenceEndpoint{sampleEndpoint()},
	})
	if err := dPiBackend.ValidateCompatibility("proxy-vm"); err == nil {
		t.Fatal("expected refusal for Pi in backend isolation")
	}

	// 2. other-rt (no non-TTY stream) + ACP -> refused upfront.
	dOtherACP, _ := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID: "other-rt",
		AgentID:   "opencode",
		Isolation: plugins.IsolationFull,
		Endpoints: []plugins.InferenceEndpoint{sampleEndpoint()},
	})
	if err := dOtherACP.RunACP(ctx, "other-rt", io.NopCloser(strings.NewReader("")), io.Discard, io.Discard); err == nil {
		t.Fatal("expected refusal for ACP on runtime without non-TTY stream")
	}

	// 3. other-rt (no host loopback) + local loopback provider -> refused upfront.
	dOtherLocal, _ := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID: "other-rt",
		AgentID:   "opencode",
		Endpoints: []plugins.InferenceEndpoint{{
			InstanceID:  "local",
			Kind:        "local",
			Protocol:    plugins.ProtocolOpenAICompletions,
			LocalPort:   11434,
			RequiresKey: false,
		}},
	})
	if err := dOtherLocal.ValidateCompatibility("other-rt"); err == nil {
		t.Fatal("expected refusal for local loopback provider on runtime without host loopback")
	}

	// 4. Mounted workspace runtime WITHOUT a configured WorkspaceGate MUST fail closed!
	dNoGate, _ := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID:    "other-rt",
		AgentID:      "opencode",
		InstanceName: "proj-nogate",
		ProjectRoot:  t.TempDir(),
		StateDir:     t.TempDir(),
		Isolation:    plugins.IsolationFull,
		Endpoints:    []plugins.InferenceEndpoint{sampleEndpoint()},
	})
	if _, err := dNoGate.StartOrReconcile(ctx, "other-rt"); err == nil || !strings.Contains(err.Error(), "secret-scan gate") {
		t.Fatalf("expected fail-closed refusal when mounted runtime has no workspaceGate, got %v", err)
	}

	// 5. Mounted workspace runtime triggers core WorkspaceGate BEFORE Start!
	gateTriggered := false
	dGate, _ := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID:    "other-rt",
		AgentID:      "opencode",
		InstanceName: "proj-gate",
		ProjectRoot:  t.TempDir(),
		StateDir:     t.TempDir(),
		Isolation:    plugins.IsolationFull,
		Endpoints:    []plugins.InferenceEndpoint{sampleEndpoint()},
	}, core.WithWorkspaceGate(func(_ context.Context, _ string) error {
		gateTriggered = true
		return errors.New("workspace gate blocked")
	}))
	if _, err := dGate.StartOrReconcile(ctx, "other-rt"); err == nil || !gateTriggered {
		t.Fatalf("expected WorkspaceGate refusal before Start, gateTriggered=%v err=%v", gateTriggered, err)
	}
}

func TestDispatcherPrepareDetectsSameProjectAndPortConflictsFailClosed(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	proxyRT := newFakeProxyRuntime("proxy-vm")
	proxyRT.running["other-proj-disjoint"] = true
	proxyRT.instancePorts["other-proj-disjoint"] = []plugins.PortMapping{{Host: 5173, Guest: 5173}}
	proxyRT.running["other-proj-overlap"] = true
	proxyRT.instancePorts["other-proj-overlap"] = []plugins.PortMapping{{Host: 3000, Guest: 3000}}

	// Same project running on a second proxy-transport runtime ("other-rt").
	otherRT := newFakeProxyRuntime("other-rt")
	otherRT.running["proj-a"] = true
	reg := buildTestRegistry(t, proxyRT, otherRT)

	var seenTitle, seenDesc string
	d, err := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID:       "proxy-vm",
		AgentID:         "opencode",
		InstanceName:    "proj-a",
		ProjectName:     "mon-app",
		ProjectRoot:     t.TempDir(),
		StateDir:        t.TempDir(),
		Isolation:       plugins.IsolationFull,
		PortsConfigured: true,
		Ports:           []plugins.PortMapping{{Host: 3000, Guest: 3000}},
	}, core.WithConfirmStopConflict(func(title, description string) (bool, error) {
		seenTitle, seenDesc = title, description
		return true, nil
	}))
	if err != nil {
		t.Fatal(err)
	}

	if err := d.Prepare(ctx, "proxy-vm"); err != nil {
		t.Fatalf("Prepare(): %v", err)
	}
	// Must stop proj-a on other-rt (same project other runtime) AND other-proj-overlap (port 3000),
	// while leaving other-proj-disjoint (port 5173) running!
	if !strings.Contains(seenTitle, "mon-app") || !strings.Contains(seenDesc, "3000") {
		t.Fatalf("unexpected conflict prompt: title=%q desc=%q", seenTitle, seenDesc)
	}
	if !proxyRT.running["other-proj-disjoint"] {
		t.Fatal("disjoint project instance must NOT be stopped")
	}
	if proxyRT.running["other-proj-overlap"] {
		t.Fatal("overlapping port instance should have been stopped")
	}
	if otherRT.running["proj-a"] {
		t.Fatal("same-project other-rt instance should have been stopped")
	}

	// Unreadable ports on another project's running instance must fail closed when wantPorts is non-empty!
	proxyRT.running["other-proj-unreadable"] = true
	proxyRT.portInspectErr["other-proj-unreadable"] = errors.New("inspection failed")
	dNoPrompt, _ := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID:       "proxy-vm",
		AgentID:         "opencode",
		InstanceName:    "proj-a",
		ProjectRoot:     t.TempDir(),
		PortsConfigured: true,
		Ports:           []plugins.PortMapping{{Host: 3000, Guest: 3000}},
	})
	if err := dNoPrompt.Prepare(ctx, "proxy-vm"); err == nil || !strings.Contains(err.Error(), "other-proj-unreadable") {
		t.Fatalf("expected fail-closed refusal when other instance ports are unreadable, got %v", err)
	}
}

func TestDispatcherStopProjectScopedVsStopAll(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	proxyRT := newFakeProxyRuntime("proxy-vm")
	proxyRT.running["proj-a"] = true
	proxyRT.running["proj-b"] = true
	otherRT := newFakeProxyRuntime("other-rt")
	otherRT.running["proj-a"] = true
	otherRT.running["proj-b"] = true
	reg := buildTestRegistry(t, proxyRT, otherRT)

	var out bytes.Buffer
	d, _ := core.NewDispatcher(reg, core.ProjectLaunchContext{
		InstanceName: "proj-a",
		ProjectRoot:  t.TempDir(),
		StateDir:     t.TempDir(),
	}, core.WithOutput(&out, &out))

	// Project-scoped Stop touches only proj-a across both runtimes.
	stopped, err := d.Stop(ctx)
	if err != nil {
		t.Fatalf("Stop(): %v", err)
	}
	if !reflect.DeepEqual(stopped, []string{"proxy-vm", "other-rt"}) {
		t.Fatalf("Stop() = %v, want [proxy-vm other-rt]", stopped)
	}
	if !proxyRT.running["proj-b"] || !otherRT.running["proj-b"] {
		t.Fatal("project-scoped Stop touched proj-b")
	}

	// Global StopAll stops remaining proj-b instances across all runtimes.
	allStopped, err := d.StopAll(ctx)
	if err != nil {
		t.Fatalf("StopAll(): %v", err)
	}
	if len(allStopped) != 2 || proxyRT.running["proj-b"] || otherRT.running["proj-b"] {
		t.Fatalf("StopAll() did not stop all remaining instances: stopped=%v", allStopped)
	}
}

func TestRevokerTwoPhaseDryRunEscalatesAffectsInferenceAcrossRuntimes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stateDir := t.TempDir()
	var callLog []string

	proxyRT := newFakeProxyRuntime("proxy-vm")
	proxyRT.callLog = &callLog
	// Simulate persisted credentialRef where "github" fed OPENAI_COMPATIBLE_API_KEY in proxy-vm.
	proxyRT.dryRevokedEnvs = []string{"GITHUB_TOKEN", "OPENAI_COMPATIBLE_API_KEY"}
	proxyRT.liveRevokeResult = plugins.RevokeResult{
		LiveRevoked:        []string{"proj-proxy"},
		RevokedEnvs:        []string{"GITHUB_TOKEN", "OPENAI_COMPATIBLE_API_KEY"},
		PlaceholderDangles: true,
	}

	otherRT := newFakeProxyRuntime("other-rt")
	otherRT.callLog = &callLog
	otherRT.running["proj-other"] = true
	otherRT.liveRevokeResult = plugins.RevokeResult{
		LiveRevoked: []string{"proj-other"},
		RevokedEnvs: []string{"GITHUB_TOKEN"},
	}
	reg := buildTestRegistry(t, proxyRT, otherRT)

	revoker := core.Revoker{Registry: reg, StateDir: stateDir}
	rep, err := revoker.Revoke(ctx, plugins.RevokeRequest{
		Entry: "github",
		Store: "keychain",
	})
	if err != nil {
		t.Fatalf("Revoke(): %v", err)
	}
	wantLog := []string{"proxy-vm:dry", "other-rt:dry", "proxy-vm:live", "other-rt:live"}
	if !reflect.DeepEqual(callLog, wantLog) {
		t.Fatalf("two-phase call order = %v, want %v", callLog, wantLog)
	}
	if len(otherRT.revokeLiveCalls) != 1 || !otherRT.revokeLiveCalls[0].AffectsInference {
		t.Fatalf("expected dry-run discovery on proxy-vm to escalate AffectsInference on other-rt live call: %+v", otherRT.revokeLiveCalls)
	}
	if !rep.PlaceholderDangles || !reflect.DeepEqual(rep.LiveRevoked, []string{"proj-other", "proj-proxy"}) {
		t.Fatalf("unexpected revoke report: %+v", rep)
	}
	summary := core.FormatRevokeSummary("github", rep)
	if !strings.Contains(summary, "proj-proxy") || !strings.Contains(summary, "proj-other") {
		t.Fatalf("unexpected revoke summary: %q", summary)
	}
}

func TestDispatcherPropagatesBackendPortAndMultipleLocalModelPorts(t *testing.T) {
	t.Parallel()

	proxyRT := newFakeProxyRuntime("proxy-vm")
	reg := buildTestRegistry(t, proxyRT)

	launch := core.ProjectLaunchContext{
		InstanceName: "proj-ports",
		ProjectName:  "proj-ports",
		ProjectRoot:  t.TempDir(),
		StateDir:     t.TempDir(),
		RuntimeID:    "proxy-vm",
		AgentID:      "opencode",
		Isolation:    plugins.IsolationBackend,
		BackendPort:  5000,
		NetworkMode:  plugins.NetworkModeStrict,
		Endpoints: []plugins.InferenceEndpoint{
			{
				InstanceID:   "ollama",
				Kind:         "local",
				DisplayName:  "Ollama",
				Protocol:     plugins.ProtocolOpenAICompletions,
				HostBaseURL:  "http://127.0.0.1:11434/v1",
				GuestBaseURL: "http://host.microsandbox.internal:11434/v1",
				LocalPort:    11434,
				Models:       []plugins.ModelSpec{{APIModelID: "qwen2.5-coder:7b", Name: "Qwen"}},
			},
			{
				InstanceID:   "lmstudio",
				Kind:         "local",
				DisplayName:  "LM Studio",
				Protocol:     plugins.ProtocolOpenAICompletions,
				HostBaseURL:  "http://127.0.0.1:1234/v1",
				GuestBaseURL: "http://host.microsandbox.internal:1234/v1",
				LocalPort:    1234,
				Models:       []plugins.ModelSpec{{APIModelID: "llama-3.1", Name: "Llama"}},
			},
		},
		SelectedModel: "ollama/qwen2.5-coder:7b",
	}

	d, err := core.NewDispatcher(reg, launch)
	if err != nil {
		t.Fatalf("NewDispatcher(): %v", err)
	}
	agent, err := reg.ResolveAgent("opencode")
	if err != nil {
		t.Fatalf("ResolveAgent(opencode): %v", err)
	}
	spec, _, renderInput, err := d.BuildOpenSpec(proxyRT, agent)
	if err != nil {
		t.Fatalf("BuildOpenSpec(): %v", err)
	}

	if renderInput.BackendPort != 5000 || spec.BackendPort != 5000 {
		t.Fatalf("BackendPort renderInput=%d spec=%d, want 5000", renderInput.BackendPort, spec.BackendPort)
	}
	wantEntrypoint := []string{"opencode", "serve", "--hostname", "0.0.0.0", "--port", "5000"}
	if !reflect.DeepEqual(spec.AgentSpec.ServerEntrypoint, wantEntrypoint) {
		t.Fatalf("ServerEntrypoint = %v, want %v", spec.AgentSpec.ServerEntrypoint, wantEntrypoint)
	}
	if !reflect.DeepEqual(spec.LocalModelPorts, []int{1234, 11434}) {
		t.Fatalf("spec.LocalModelPorts = %v, want [1234 11434]", spec.LocalModelPorts)
	}
	if spec.LocalModelPort != 1234 {
		t.Fatalf("spec.LocalModelPort = %d, want 1234", spec.LocalModelPort)
	}
}

func TestRevokerPopulatesFallbackGuestEnvsForUntrackedProxyRuntime(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stateDir := t.TempDir()
	proxyRT := newFakeProxyRuntime("proxy-vm")
	reg := buildTestRegistry(t, proxyRT)

	revoker := core.Revoker{Registry: reg, StateDir: stateDir}

	// Removing "github" with empty GuestEnvs must populate GITHUB_TOKEN plus
	// registered keyed provider envs so untracked proxy sandboxes revoke safely.
	if _, err := revoker.Revoke(ctx, plugins.RevokeRequest{
		Entry: "github",
		Store: "keychain",
	}); err != nil {
		t.Fatalf("Revoke(github): %v", err)
	}
	if len(proxyRT.revokeLiveCalls) != 1 {
		t.Fatalf("expected 1 live revoke call, got %d", len(proxyRT.revokeLiveCalls))
	}
	wantGH := []string{"GITHUB_TOKEN", "MISTRAL_API_KEY", "OPENAI_COMPATIBLE_API_KEY"}
	if !reflect.DeepEqual(proxyRT.revokeLiveCalls[0].GuestEnvs, wantGH) {
		t.Fatalf("github fallback GuestEnvs = %v, want %v", proxyRT.revokeLiveCalls[0].GuestEnvs, wantGH)
	}

	// Removing a canonical provider ref ("mistral:api.mistral.ai") populates MISTRAL_API_KEY.
	proxyRT.revokeLiveCalls = nil
	if _, err := revoker.Revoke(ctx, plugins.RevokeRequest{
		Entry: "mistral:api.mistral.ai",
		Store: "keychain",
	}); err != nil {
		t.Fatalf("Revoke(mistral:api.mistral.ai): %v", err)
	}
	if len(proxyRT.revokeLiveCalls) != 1 || !reflect.DeepEqual(proxyRT.revokeLiveCalls[0].GuestEnvs, []string{"MISTRAL_API_KEY"}) {
		t.Fatalf("mistral ref fallback GuestEnvs = %+v, want [MISTRAL_API_KEY]", proxyRT.revokeLiveCalls)
	}

	// Configured instance-specific provider vars (e.g. CODEBOX_PROVIDER_OPENROUTER_API_KEY)
	// must be included when revoking a canonical provider ref such as openai-compatible:openrouter.ai.
	proxyRT.revokeLiveCalls = nil
	revokerWithInst := core.Revoker{
		Registry:          reg,
		StateDir:          stateDir,
		ProviderGuestEnvs: []string{"CODEBOX_PROVIDER_OPENROUTER_API_KEY"},
	}
	if _, err := revokerWithInst.Revoke(ctx, plugins.RevokeRequest{
		Entry: "openai-compatible:openrouter.ai",
		Store: "keychain",
	}); err != nil {
		t.Fatalf("Revoke(openai-compatible:openrouter.ai): %v", err)
	}
	wantOR := []string{"CODEBOX_PROVIDER_OPENROUTER_API_KEY", "OPENAI_COMPATIBLE_API_KEY"}
	if len(proxyRT.revokeLiveCalls) != 1 || !reflect.DeepEqual(proxyRT.revokeLiveCalls[0].GuestEnvs, wantOR) {
		t.Fatalf("openrouter fallback GuestEnvs = %+v, want %v", proxyRT.revokeLiveCalls, wantOR)
	}
}

func TestDispatcherStopAndRunningHandleInvalidStartConfigAndPropagateOpenErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("invalid-start-only-config-still-inspects-and-stops-running-sandbox", func(t *testing.T) {
		t.Parallel()
		proxyRT := newFakeProxyRuntime("proxy-vm")
		proxyRT.running["proj-bad-cpus"] = true
		proxyRT.openValidate = func(spec plugins.RuntimeOpenSpec) error {
			if len(spec.RuntimeConfig) == 0 {
				return nil
			}
			var cfg struct {
				CPUs *int `json:"cpus"`
			}
			if err := json.Unmarshal(spec.RuntimeConfig, &cfg); err != nil {
				return err
			}
			if cfg.CPUs != nil && *cfg.CPUs < 1 {
				return errors.New("cpus must be at least 1")
			}
			return nil
		}
		otherRT := newFakeProxyRuntime("other-rt")
		otherRT.openValidate = proxyRT.openValidate
		reg := buildTestRegistry(t, proxyRT, otherRT)

		var out bytes.Buffer
		d, err := core.NewDispatcher(reg, core.ProjectLaunchContext{
			InstanceName: "proj-bad-cpus",
			ProjectRoot:  t.TempDir(),
			StateDir:     t.TempDir(),
			RuntimeConfigs: map[string]json.RawMessage{
				"proxy-vm": json.RawMessage(`{"cpus":0}`),
				"other-rt": json.RawMessage(`{"cpus":0}`),
			},
		}, core.WithOutput(&out, &out))
		if err != nil {
			t.Fatalf("NewDispatcher(): %v", err)
		}

		running, err := d.Running(ctx)
		if err != nil || !reflect.DeepEqual(running, []string{"proxy-vm"}) {
			t.Fatalf("Running() = (%v, %v), want ([proxy-vm], nil)", running, err)
		}
		stopped, err := d.Stop(ctx)
		if err != nil || !reflect.DeepEqual(stopped, []string{"proxy-vm"}) {
			t.Fatalf("Stop() = (%v, %v), want ([proxy-vm], nil)", stopped, err)
		}
		if proxyRT.running["proj-bad-cpus"] {
			t.Fatal("expected Stop to stop running proxy-vm instance despite invalid start-only cpus=0")
		}
	})

	t.Run("unopenable-lifecycle-config-propagates-error-instead-of-reporting-success", func(t *testing.T) {
		t.Parallel()
		proxyRT := newFakeProxyRuntime("proxy-vm")
		proxyRT.running["proj-open-err"] = true
		proxyRT.openValidate = func(spec plugins.RuntimeOpenSpec) error {
			if len(spec.RuntimeConfig) > 0 {
				var obj map[string]any
				if err := json.Unmarshal(spec.RuntimeConfig, &obj); err != nil {
					return err
				}
			}
			return nil
		}
		reg := buildTestRegistry(t, proxyRT)

		var out bytes.Buffer
		d, err := core.NewDispatcher(reg, core.ProjectLaunchContext{
			InstanceName: "proj-open-err",
			ProjectRoot:  t.TempDir(),
			StateDir:     t.TempDir(),
			RuntimeConfigs: map[string]json.RawMessage{
				"proxy-vm": json.RawMessage(`{invalid-json`),
			},
		}, core.WithOutput(&out, &out))
		if err != nil {
			t.Fatalf("NewDispatcher(): %v", err)
		}

		if _, err := d.Running(ctx); err == nil || !strings.Contains(err.Error(), "proxy-vm") {
			t.Fatalf("Running() expected propagated open error naming proxy-vm, got %v", err)
		}
		if _, err := d.Stop(ctx); err == nil || !strings.Contains(err.Error(), "proxy-vm") {
			t.Fatalf("Stop() expected propagated open error naming proxy-vm, got %v", err)
		}
		if strings.Contains(out.String(), "No codebox sandbox is currently running") {
			t.Fatalf("Stop() must not falsely claim no sandbox is running on inspection error; stdout=%q", out.String())
		}
	})
}

func TestDispatcherCleanDoctorShellLogsCheckSurviveBrokenStartAndModelConfig(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	proxyRT := newFakeProxyRuntime("proxy-vm")
	proxyRT.running["proj-broken"] = true
	var observedSpec plugins.RuntimeOpenSpec
	proxyRT.openValidate = func(spec plugins.RuntimeOpenSpec) error {
		observedSpec = spec
		if len(spec.RuntimeConfig) == 0 {
			return nil
		}
		var cfg struct {
			CPUs *int `json:"cpus"`
		}
		if err := json.Unmarshal(spec.RuntimeConfig, &cfg); err != nil {
			return err
		}
		if cfg.CPUs != nil && *cfg.CPUs < 1 {
			return errors.New("cpus must be at least 1")
		}
		return nil
	}
	reg := buildTestRegistry(t, proxyRT)

	var out bytes.Buffer
	d, err := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID:     "proxy-vm",
		AgentID:       "pi",
		InstanceName:  "proj-broken",
		ProjectRoot:   t.TempDir(),
		StateDir:      t.TempDir(),
		Isolation:     plugins.IsolationFull,
		SelectedModel: "invalid-unprefixed-broken-model",
		RuntimeConfigs: map[string]json.RawMessage{
			"proxy-vm": json.RawMessage(`{"cpus":0}`),
		},
	}, core.WithOutput(&out, &out))
	if err != nil {
		t.Fatalf("NewDispatcher(): %v", err)
	}

	if err := d.Logs(ctx, "proxy-vm", false); err != nil {
		t.Fatalf("Logs() with broken start+model config failed: %v", err)
	}
	if observedSpec.AgentSpec.GuestLogPath != "/var/log/pi.log" {
		t.Fatalf("Logs() GuestLogPath = %q, want /var/log/pi.log", observedSpec.AgentSpec.GuestLogPath)
	}
	if err := d.Check(ctx); err != nil {
		t.Fatalf("Check() with broken start+model config failed: %v", err)
	}
	if !strings.Contains(out.String(), "full isolation") {
		t.Fatalf("Check() output missing full-isolation summary: %q", out.String())
	}
	if err := d.Doctor(ctx, "proxy-vm"); err != nil {
		t.Fatalf("Doctor() with broken start+model config failed: %v", err)
	}
	if err := d.Shell(ctx, "proxy-vm"); err != nil {
		t.Fatalf("Shell() with broken start+model config failed: %v", err)
	}
	if err := d.Clean(ctx, "proxy-vm"); err != nil {
		t.Fatalf("Clean() with broken start+model config failed: %v", err)
	}
}

type hookableTestRuntime struct {
	*fakeProxyRuntime
	reconcileErr   error
	restartCalled  int
	recreateCalled int
	recoverCalled  int
	recoveryRefs   []plugins.PersistedSecretRef
}

func (r *hookableTestRuntime) Open(spec plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	base, err := r.fakeProxyRuntime.Open(spec)
	if err != nil {
		return nil, err
	}
	return &hookableTestInstance{
		fakeProxyInstance: base.(*fakeProxyInstance),
		rt:                r,
	}, nil
}

type hookableTestInstance struct {
	*fakeProxyInstance
	rt *hookableTestRuntime
}

func (i *hookableTestInstance) Reconcile(ctx context.Context) error {
	if i.rt.reconcileErr != nil {
		return i.rt.reconcileErr
	}
	return i.fakeProxyInstance.Reconcile(ctx)
}

func (i *hookableTestInstance) Restart(ctx context.Context) error {
	i.rt.restartCalled++
	return i.fakeProxyInstance.Restart(ctx)
}

func (i *hookableTestInstance) Recreate(ctx context.Context) error {
	i.rt.recreateCalled++
	return i.fakeProxyInstance.Recreate(ctx)
}

func (i *hookableTestInstance) Recover(ctx context.Context) error {
	i.rt.recoverCalled++
	if i.spec.ResolveRecoveryBindings != nil {
		if _, err := i.spec.ResolveRecoveryBindings(ctx, i.rt.recoveryRefs); err != nil {
			return err
		}
	}
	return nil
}

func TestDispatcherRestartRecreateRecoverAndHooks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	newRegistryWith := func(rt plugins.RuntimePlugin) *plugins.Registry {
		reg := plugins.NewRegistry(plugins.WithDefaults(plugins.BuildDefaults{
			Runtime: rt.Meta().ID,
			Agent:   "opencode",
		}))
		if err := reg.RegisterRuntime(rt); err != nil {
			t.Fatal(err)
		}
		if err := reg.RegisterAgent(opencode.New()); err != nil {
			t.Fatal(err)
		}
		return reg
	}

	launchBase := core.ProjectLaunchContext{
		RuntimeID:    "hook-vm",
		AgentID:      "opencode",
		InstanceName: "cb-hook-proj",
		ProjectRoot:  t.TempDir(),
		StateDir:     t.TempDir(),
		Isolation:    plugins.IsolationFull,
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
			Models:         []plugins.ModelSpec{{Alias: "gpt-4.1", APIModelID: "gpt-4.1", Name: "GPT-4.1", Default: true}},
		}},
		SelectedModel: "openai-compatible/gpt-4.1",
	}

	t.Run("BeforeRestart-aborts-before-stopping-or-restarting", func(t *testing.T) {
		rt := &hookableTestRuntime{fakeProxyRuntime: newFakeProxyRuntime("hook-vm")}
		wantErr := errors.New("invalid pinned skill")
		afterCalls := 0
		d, err := core.NewDispatcher(newRegistryWith(rt), launchBase,
			core.WithBeforeRestart(func(context.Context, plugins.RuntimeInstance) error { return wantErr }),
			core.WithAfterStart(func(context.Context, plugins.RuntimeInstance) error { afterCalls++; return nil }),
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Restart(ctx, "hook-vm"); !errors.Is(err, wantErr) {
			t.Fatalf("Restart() error = %v, want %v", err, wantErr)
		}
		if rt.restartCalled != 0 || afterCalls != 0 {
			t.Fatalf("Restart/AfterStart must not run when BeforeRestart fails: restart=%d after=%d", rt.restartCalled, afterCalls)
		}
	})

	t.Run("Restart-and-Recreate-invoke-AfterStart", func(t *testing.T) {
		rt := &hookableTestRuntime{fakeProxyRuntime: newFakeProxyRuntime("hook-vm")}
		afterCalls := 0
		d, err := core.NewDispatcher(newRegistryWith(rt), launchBase,
			core.WithAfterStart(func(context.Context, plugins.RuntimeInstance) error { afterCalls++; return nil }),
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Restart(ctx, "hook-vm"); err != nil {
			t.Fatalf("Restart(): %v", err)
		}
		if _, err := d.Recreate(ctx, "hook-vm"); err != nil {
			t.Fatalf("Recreate(): %v", err)
		}
		if rt.restartCalled != 1 || rt.recreateCalled != 1 || afterCalls != 2 {
			t.Fatalf("restart=%d recreate=%d after=%d, want 1/1/2", rt.restartCalled, rt.recreateCalled, afterCalls)
		}
	})

	t.Run("OnRecreateNeeded-runs-before-returning-ErrRecreateNeeded", func(t *testing.T) {
		recreateErr := &plugins.ErrRecreateNeeded{RuntimeID: "hook-vm", Instance: "cb-hook-proj", Reason: "cpus changed"}
		rt := &hookableTestRuntime{fakeProxyRuntime: newFakeProxyRuntime("hook-vm"), reconcileErr: recreateErr}
		hookCalled := false
		d, err := core.NewDispatcher(newRegistryWith(rt), launchBase,
			core.WithOnRecreateNeeded(func(_ context.Context, _ plugins.RuntimeInstance, got *plugins.ErrRecreateNeeded) error {
				hookCalled = true
				if got != recreateErr {
					t.Errorf("OnRecreateNeeded received %v, want %v", got, recreateErr)
				}
				return nil
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.StartOrReconcile(ctx, "hook-vm")
		if !errors.Is(err, recreateErr) {
			t.Fatalf("StartOrReconcile() error = %v, want %v", err, recreateErr)
		}
		if !hookCalled {
			t.Fatal("expected OnRecreateNeeded hook to fire before surfacing ErrRecreateNeeded")
		}
	})

	t.Run("Recover-wires-ResolveRecoveryBindings-and-rejects-non-recoverable-runtime", func(t *testing.T) {
		placeholder := "$MSB_OPENAI_COMPATIBLE_API_KEY"
		rt := &hookableTestRuntime{
			fakeProxyRuntime: newFakeProxyRuntime("hook-vm"),
			recoveryRefs:     []plugins.PersistedSecretRef{{HostEnv: "CODEBOX_HOST_OPENAI_COMPATIBLE_API_KEY", Placeholder: &placeholder}},
		}
		var observedRefs []plugins.PersistedSecretRef
		d, err := core.NewDispatcher(newRegistryWith(rt), launchBase,
			core.WithResolveRecoveryBindings(func(_ context.Context, refs []plugins.PersistedSecretRef) ([]plugins.ResolvedSecretBinding, error) {
				observedRefs = append([]plugins.PersistedSecretRef(nil), refs...)
				return nil, nil
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Recover(ctx, "hook-vm"); err != nil {
			t.Fatalf("Recover(): %v", err)
		}
		if rt.recoverCalled != 1 || len(observedRefs) != 1 || observedRefs[0].HostEnv != "CODEBOX_HOST_OPENAI_COMPATIBLE_API_KEY" {
			t.Fatalf("recoverCalled=%d observedRefs=%+v", rt.recoverCalled, observedRefs)
		}

		// Plain fakeProxyRuntime does not implement RecoverableInstance and must fail closed.
		nonRecRT := newFakeProxyRuntime("plain-vm")
		nonRecLaunch := launchBase
		nonRecLaunch.RuntimeID = "plain-vm"
		dNonRec, err := core.NewDispatcher(newRegistryWith(nonRecRT), nonRecLaunch)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dNonRec.Recover(ctx, "plain-vm"); err == nil || !strings.Contains(err.Error(), "recovery") {
			t.Fatalf("Recover(non-recoverable) = %v, want unsupported recovery error", err)
		}
	})
}
