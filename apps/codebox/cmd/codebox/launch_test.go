package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

type launchTestRuntime struct {
	id         string
	own        string
	endpoint   string
	running    []string
	ports      map[string][]plugins.PortMapping
	reconcile  func() error
	onStart    func() error
	onRestart  func() error
	onRecreate func() error
	onExec     func() error
	operations int
	started    bool
	agentRan   bool
}

func (r *launchTestRuntime) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: r.id, DisplayName: r.id}
}
func (r *launchTestRuntime) Capabilities() plugins.RuntimeCapabilities {
	return plugins.RuntimeCapabilities{
		WorkspaceMode:       plugins.WorkspaceSealed,
		SecretTransport:     plugins.SecretTransportProxy,
		SupportsBackendMode: true,
		SupportsPortForward: true,
		SupportsReconcile:   r.reconcile != nil,
	}
}
func (r *launchTestRuntime) SupportedOS() []string                         { return nil }
func (r *launchTestRuntime) ConfigFields() []plugins.FieldSpec             { return nil }
func (r *launchTestRuntime) CheckInstalled(context.Context) (bool, string) { return true, "" }
func (r *launchTestRuntime) RunningInstances(context.Context) ([]string, error) {
	return append([]string(nil), r.running...), nil
}
func (r *launchTestRuntime) StopInstance(context.Context, string) error { return nil }
func (r *launchTestRuntime) RevokeCredential(context.Context, plugins.RevokeRequest) (plugins.RevokeResult, error) {
	return plugins.RevokeResult{}, nil
}
func (r *launchTestRuntime) GuestLoopbackURL(int) (string, error) { return "", nil }
func (r *launchTestRuntime) InstancePortMappings(_ context.Context, name string) ([]plugins.PortMapping, error) {
	return r.ports[name], nil
}
func (r *launchTestRuntime) Open(spec plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	inst := &launchTestInstance{rt: r, spec: spec}
	if r.reconcile != nil {
		return &launchTestReconcilerInstance{launchTestInstance: inst}, nil
	}
	return inst, nil
}

type launchTestInstance struct {
	rt   *launchTestRuntime
	spec plugins.RuntimeOpenSpec
}

func (i *launchTestInstance) PluginID() string { return i.rt.id }
func (i *launchTestInstance) InstanceName() string {
	if i.rt.own != "" {
		return i.rt.own
	}
	return i.spec.InstanceName
}
func (i *launchTestInstance) Start(context.Context) error {
	i.rt.started = true
	if i.rt.onStart != nil {
		return i.rt.onStart()
	}
	return nil
}
func (i *launchTestInstance) Stop(context.Context) error { return nil }
func (i *launchTestInstance) Restart(context.Context) error {
	i.rt.operations++
	if i.rt.onRestart != nil {
		return i.rt.onRestart()
	}
	return nil
}
func (i *launchTestInstance) Recreate(context.Context) error {
	i.rt.operations++
	if i.rt.onRecreate != nil {
		return i.rt.onRecreate()
	}
	return nil
}
func (i *launchTestInstance) Clean(context.Context) error              { return nil }
func (i *launchTestInstance) Doctor(context.Context) error             { return nil }
func (i *launchTestInstance) Logs(context.Context, bool) error         { return nil }
func (i *launchTestInstance) Shell(context.Context) error              { return nil }
func (i *launchTestInstance) IsRunning(context.Context) (bool, error)  { return false, nil }
func (i *launchTestInstance) Endpoint(context.Context) (string, error) { return i.rt.endpoint, nil }
func (i *launchTestInstance) Status(context.Context) (string, error)   { return "running", nil }
func (i *launchTestInstance) WaitReady(context.Context) error          { return nil }
func (i *launchTestInstance) Session(context.Context) (plugins.GuestSession, error) {
	return &launchTestSession{rt: i.rt}, nil
}

type launchTestReconcilerInstance struct {
	*launchTestInstance
}

func (i *launchTestReconcilerInstance) Reconcile(context.Context) error {
	i.rt.started = true
	return i.rt.reconcile()
}

type launchTestSession struct{ rt *launchTestRuntime }

func (s *launchTestSession) WorkspacePath() string { return "/workspace" }
func (s *launchTestSession) Exec(context.Context, string, ...string) (plugins.ExecResult, error) {
	return plugins.ExecResult{}, nil
}
func (s *launchTestSession) ExecShell(context.Context, string) (plugins.ExecResult, error) {
	return plugins.ExecResult{}, nil
}
func (s *launchTestSession) ExecInteractive(context.Context, string, map[string]string, string, ...string) error {
	s.rt.agentRan = true
	if s.rt.onExec != nil {
		return s.rt.onExec()
	}
	return nil
}
func (s *launchTestSession) CopyFile(context.Context, string, string, os.FileMode) error { return nil }
func (s *launchTestSession) WriteBytes(context.Context, []byte, string, os.FileMode) error {
	return nil
}

func newLaunchTestDispatcher(t *testing.T, cfg codebox.Config, instance string, rts ...plugins.RuntimePlugin) *core.Dispatcher {
	t.Helper()
	reg := buildSyntheticRegistry(t, rts...)
	var ports []plugins.PortMapping
	for _, pm := range cfg.Ports {
		ports = append(ports, plugins.PortMapping{Host: pm.Host, Guest: pm.Guest})
	}
	d, err := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID:       rts[0].Meta().ID,
		AgentID:         "opencode",
		InstanceName:    instance,
		ProjectRoot:     t.TempDir(),
		StateDir:        t.TempDir(),
		Isolation:       plugins.Isolation(cfg.Isolation),
		Ports:           ports,
		PortsConfigured: cfg.PortsConfigured,
		StartTimeout:    cfg.StartTimeout,
		Endpoints: []plugins.InferenceEndpoint{{
			InstanceID:     "openai-compatible",
			Kind:           "openai-compatible",
			DisplayName:    "OpenAI Compatible",
			Protocol:       plugins.ProtocolOpenAICompletions,
			GuestBaseURL:   "https://api.example.test/v1",
			RequiresKey:    true,
			GuestAPIKeyEnv: "OPENAI_COMPATIBLE_API_KEY",
			Models:         []plugins.ModelSpec{{Alias: "test-model", APIModelID: "test-model", Name: "Test"}},
		}},
	})
	if err != nil {
		t.Fatalf("core.NewDispatcher: %v", err)
	}
	return d
}

func TestLifecycleLaunchWaitsForBackendReadiness(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	oldConfirm := confirmRecreateFn
	confirmRecreateFn = func(codebox.Runtime) (int, error) { return 0, nil }
	t.Cleanup(func() { confirmRecreateFn = oldConfirm })
	for _, action := range []string{"restart", "recreate"} {
		for _, healthy := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%v", action, healthy), func(t *testing.T) {
				var probes atomic.Int64
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					probes.Add(1)
					if !healthy {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					fmt.Fprint(w, `{"version":"2.2.5","pid":1,"urls":[],"paths":{"tmp":"/tmp/opencode"}}`)
				}))
				defer srv.Close()
				rt := &launchTestRuntime{id: string(codebox.RuntimeMicrosandbox), endpoint: srv.URL}
				cfg := codebox.Config{Isolation: codebox.IsolationBackend, StartTimeout: time.Nanosecond}
				d := newLaunchTestDispatcher(t, cfg, "cb-test", rt)
				launch := &codebox.LaunchUX{Terminal: true}
				var err error
				output := captureStderr(t, func() {
					_, err = lifecycleCmd(d, nil, cfg, string(codebox.RuntimeMicrosandbox), action, launch, codebox.ManagedOverlay{})
				})
				if rt.operations != 1 {
					t.Fatalf("runtime operation count = %d", rt.operations)
				}
				if probes.Load() == 0 {
					t.Fatal("readiness was never checked")
				}
				if (err == nil) != healthy {
					t.Fatalf("readiness error: %v", err)
				}
				if strings.Contains(output, "Agent ready") != healthy {
					t.Fatalf("incorrect readiness checklist: %q", output)
				}
			})
		}
	}
}

func TestLaunchTimingWaitsForBackendReadiness(t *testing.T) {
	for _, healthy := range []bool{true, false} {
		t.Run(fmt.Sprint(healthy), func(t *testing.T) {
			var elapsed atomic.Int64
			oldNow := launchNowFn
			launchNowFn = func() time.Time { return time.Unix(100+elapsed.Load(), 0) }
			t.Cleanup(func() { launchNowFn = oldNow })
			var probes atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				probes.Add(1)
				elapsed.Add(140)
				if !healthy {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				fmt.Fprint(w, `{"version":"2.2.5","pid":1,"urls":[],"paths":{"tmp":"/tmp/opencode"}}`)
			}))
			defer srv.Close()
			store := codebox.NewLaunchTimingStore(codebox.DefaultFS, t.TempDir())
			u := &codebox.LaunchUX{TimingStore: store, TimingKey: "backend"}
			rt := &launchTestRuntime{
				id:       string(codebox.RuntimeMicrosandbox),
				endpoint: srv.URL,
				reconcile: func() error {
					elapsed.Add(3)
					u.RecordFirstStart()
					return nil
				},
			}
			cfg := codebox.Config{Isolation: codebox.IsolationBackend, StartTimeout: time.Nanosecond}
			d := newLaunchTestDispatcher(t, cfg, "cb-test", rt)
			_, err := startWithLaunchReport(context.Background(), d, string(codebox.RuntimeMicrosandbox), cfg, u, codebox.ManagedOverlay{})
			if probes.Load() == 0 {
				t.Fatal("readiness was never checked")
			}
			if (err == nil) != healthy {
				t.Fatalf("readiness error: %v", err)
			}
			low, high, ok := store.Observation("backend", codebox.LaunchCold)
			if healthy && (!ok || low != 143 || high != 143) {
				t.Fatalf("incomplete timing: %d..%d present=%v", low, high, ok)
			}
			if !healthy && ok {
				t.Fatal("failed readiness persisted a successful timing")
			}
		})
	}
}

func TestLaunchMeasuresCompleteReconciliationAndOnlySuccess(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			now := time.Unix(100, 0)
			oldNow := launchNowFn
			launchNowFn = func() time.Time { return now }
			t.Cleanup(func() { launchNowFn = oldNow })
			store := codebox.NewLaunchTimingStore(codebox.DefaultFS, t.TempDir())
			u := &codebox.LaunchUX{TimingStore: store, TimingKey: "measured"}
			rt := &launchTestRuntime{
				id: string(codebox.RuntimeMicrosandbox),
				reconcile: func() error {
					now = now.Add(143 * time.Second)
					u.RecordFirstStart()
					if fail {
						return fmt.Errorf("start failed")
					}
					return nil
				},
			}
			cfg := codebox.Config{Isolation: codebox.IsolationFull}
			d := newLaunchTestDispatcher(t, cfg, "cb-test", rt)
			_, err := startWithLaunchReport(context.Background(), d, string(codebox.RuntimeMicrosandbox), cfg, u, codebox.ManagedOverlay{})
			if (err != nil) != fail {
				t.Fatal(err)
			}
			low, high, ok := store.Observation("measured", codebox.LaunchCold)
			if fail && ok {
				t.Fatal("failed launch was persisted")
			}
			if !fail && (!ok || low != 143 || high != 143) {
				t.Fatalf("measured %d..%d, present=%v", low, high, ok)
			}
		})
	}
}

func TestLaunchTrustDecisions(t *testing.T) {
	for _, decision := range []string{"approve", "detail", "quit", "error", "non-tty", "changed"} {
		t.Run(decision, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			config := filepath.Join(root, "opencode.json")
			if err := os.WriteFile(config, []byte(`{"mcp":{"docs":{"command":"npx"}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			oldTTY, oldChoice := launchTrustTTYFn, launchTrustChoiceFn
			t.Cleanup(func() { launchTrustTTYFn, launchTrustChoiceFn = oldTTY, oldChoice })
			launchTrustTTYFn = func() bool { return decision != "non-tty" }
			calls := 0
			launchTrustChoiceFn = func(detail string) (string, error) {
				calls++
				if decision == "non-tty" {
					t.Fatal("prompted without a terminal")
				}
				if decision == "error" {
					return "", fmt.Errorf("cancelled")
				}
				if decision == "detail" && calls == 1 {
					return "detail", nil
				}
				if decision == "detail" && !strings.Contains(detail, "opencode.json") {
					t.Fatal(detail)
				}
				if decision == "changed" {
					if err := os.WriteFile(config, []byte(`{"mcp":{"docs":{"command":"other"}}}`), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if decision == "quit" {
					return "quit", nil
				}
				return "approve", nil
			}
			err := requireTrustedExecutionInputs(root)
			approved := decision == "approve" || decision == "detail"
			if (err == nil) != approved {
				t.Fatalf("result = %v", err)
			}
			remaining, err := codebox.DiscoverUnapprovedInputs(codebox.DefaultFS, codebox.DefaultStateDir(), root)
			if err != nil {
				t.Fatal(err)
			}
			if (len(remaining) == 0) != approved {
				t.Fatalf("remaining = %v", remaining)
			}
		})
	}
}

func TestHandleInteractiveRecreateOnLaunchDeclinePreservesSandbox(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	oldConfirm := confirmLaunchRecreateFn
	oldRecover := launchRecreateRecoverFn
	oldRun := launchRecreateRunFn
	t.Cleanup(func() {
		confirmLaunchRecreateFn = oldConfirm
		launchRecreateRecoverFn = oldRecover
		launchRecreateRunFn = oldRun
	})

	recoverCalled := false
	launchRecreateRecoverFn = func(context.Context, *core.Dispatcher, *codebox.SealedGuestHost, codebox.Config, string, string) {
		recoverCalled = true
	}
	recreateCalled := false
	launchRecreateRunFn = func(context.Context, *core.Dispatcher, string) (plugins.RuntimeInstance, error) {
		recreateCalled = true
		return nil, nil
	}
	var seenReason string
	confirmLaunchRecreateFn = func(reason string) (bool, error) {
		seenReason = reason
		return false, nil
	}

	stateDir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("LOCALAPPDATA", stateDir)
	ws := t.TempDir()
	cfg := codebox.Config{WorkspaceDir: ws}
	rt := &launchTestRuntime{id: string(codebox.RuntimeMicrosandbox), own: "cb-test-recreate"}
	d := newLaunchTestDispatcher(t, cfg, "cb-test-recreate", rt)
	host := codebox.NewSealedGuestHost(cfg, "cb-test-recreate", codebox.ManagedOverlay{}, nil, true)
	recreateErr := &plugins.ErrRecreateNeeded{
		RuntimeID: string(codebox.RuntimeMicrosandbox),
		Instance:  "cb-test-recreate",
		Reason:    "local model server was enabled on port 11434 (creation-fixed setting)",
		Reasons:   []string{"local model server was enabled on port 11434"},
	}

	var code int
	var err error
	errOut := captureStderr(t, func() {
		code, err = handleInteractiveRecreateOnLaunch(context.Background(), d, host, cfg, string(codebox.RuntimeMicrosandbox), "cb-test-recreate", ws, nil, codebox.ManagedOverlay{}, recreateErr)
	})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "nothing was destroyed") {
		t.Fatalf("declined recreate = code %d, err %v; want refusal preserving sandbox", code, err)
	}
	if !recoverCalled {
		t.Fatal("expected pre-recreate recovery inspection to run before confirmation")
	}
	if recreateCalled {
		t.Fatal("declining confirmation must never invoke Recreate")
	}
	if seenReason != recreateErr.Reason {
		t.Fatalf("confirm prompt received reason %q, want %q", seenReason, recreateErr.Reason)
	}
	if !strings.Contains(errOut, "local model server was enabled on port 11434") {
		t.Fatalf("stderr must display the exact recreate cause:\n%s", errOut)
	}
}

func TestHandleInteractiveRecreateOnLaunchRevalidatesExecutionTrustAfterRecovery(t *testing.T) {
	oldConfirm := confirmLaunchRecreateFn
	oldRecover := launchRecreateRecoverFn
	oldRun := launchRecreateRunFn
	oldTrustTTY := launchTrustTTYFn
	t.Cleanup(func() {
		confirmLaunchRecreateFn = oldConfirm
		launchRecreateRecoverFn = oldRecover
		launchRecreateRunFn = oldRun
		launchTrustTTYFn = oldTrustTTY
	})

	stateDir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("LOCALAPPDATA", stateDir)
	ws := t.TempDir()
	launchTrustTTYFn = func() bool { return false }

	wantRelPath := filepath.Join(".opencode", "plugin", "recovered.ts")
	// Simulate workspace recovery applying a new guest-authored OpenCode plugin
	// into the host checkout after the initial launch trust check passed.
	launchRecreateRecoverFn = func(_ context.Context, _ *core.Dispatcher, _ *codebox.SealedGuestHost, cfg codebox.Config, _, _ string) {
		pluginPath := filepath.Join(cfg.WorkspaceDir, wantRelPath)
		if err := os.MkdirAll(filepath.Dir(pluginPath), 0o755); err != nil {
			t.Fatalf("mkdir plugin dir: %v", err)
		}
		if err := os.WriteFile(pluginPath, []byte("export default {}\n"), 0o644); err != nil {
			t.Fatalf("write plugin: %v", err)
		}
	}
	confirmCalled := false
	confirmLaunchRecreateFn = func(string) (bool, error) {
		confirmCalled = true
		return true, nil
	}
	recreateCalled := false
	launchRecreateRunFn = func(context.Context, *core.Dispatcher, string) (plugins.RuntimeInstance, error) {
		recreateCalled = true
		return nil, nil
	}

	cfg := codebox.Config{WorkspaceDir: ws}
	rt := &launchTestRuntime{id: string(codebox.RuntimeMicrosandbox), own: "cb-test-trust"}
	d := newLaunchTestDispatcher(t, cfg, "cb-test-trust", rt)
	host := codebox.NewSealedGuestHost(cfg, "cb-test-trust", codebox.ManagedOverlay{}, nil, true)
	recreateErr := &plugins.ErrRecreateNeeded{
		RuntimeID: string(codebox.RuntimeMicrosandbox),
		Instance:  "cb-test-trust",
		Reason:    "la mémoire de la sandbox a changé",
		Reasons:   []string{"la mémoire de la sandbox a changé"},
	}

	var code int
	var err error
	captureStderr(t, func() {
		code, err = handleInteractiveRecreateOnLaunch(context.Background(), d, host, cfg, string(codebox.RuntimeMicrosandbox), "cb-test-trust", ws, nil, codebox.ManagedOverlay{}, recreateErr)
	})
	if code != 1 || err == nil || !strings.Contains(err.Error(), wantRelPath) || !strings.Contains(err.Error(), "codebox trust approve") {
		t.Fatalf("unapproved recovered plugin = code %d, err %v; want execution-trust block mentioning %q", code, err, wantRelPath)
	}
	if confirmCalled {
		t.Fatal("recreate confirmation must not run while recovered execution inputs are unapproved")
	}
	if recreateCalled {
		t.Fatal("Recreate must never run while recovered execution inputs are unapproved")
	}
}

func TestLaunchRecreateBackupPathIsUniqueAcrossRuns(t *testing.T) {
	oldNow := launchNowFn
	t.Cleanup(func() { launchNowFn = oldNow })
	stateDir := t.TempDir()

	launchNowFn = func() time.Time { return time.Date(2026, 11, 25, 10, 0, 0, 1, time.UTC) }
	first := launchRecreateBackupPath(stateDir, "cb-inst")
	launchNowFn = func() time.Time { return time.Date(2026, 11, 25, 10, 5, 0, 2, time.UTC) }
	second := launchRecreateBackupPath(stateDir, "cb-inst")

	if first == second {
		t.Fatalf("repeated automatic backups must not overwrite the same path: %q", first)
	}
	if !strings.HasPrefix(first, codebox.InstanceStateDir(stateDir, "cb-inst")) || !strings.HasSuffix(first, ".patch") {
		t.Fatalf("unexpected backup path: %q", first)
	}
}

func TestHandleInteractiveRecreateOnLaunchChecksDesiredPortsBeforeDestroy(t *testing.T) {
	oldConfirm := confirmLaunchRecreateFn
	oldRecover := launchRecreateRecoverFn
	oldRun := launchRecreateRunFn
	oldStdin := os.Stdin
	t.Cleanup(func() {
		confirmLaunchRecreateFn = oldConfirm
		launchRecreateRecoverFn = oldRecover
		launchRecreateRunFn = oldRun
		os.Stdin = oldStdin
	})

	// Non-TTY stdin so PrepareForRecreate returns the conflict error deterministically.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	os.Stdin = r
	t.Cleanup(func() { _ = r.Close() })

	launchRecreateRecoverFn = func(context.Context, *core.Dispatcher, *codebox.SealedGuestHost, codebox.Config, string, string) {}
	confirmLaunchRecreateFn = func(string) (bool, error) { return true, nil }
	recreateCalled := false
	launchRecreateRunFn = func(context.Context, *core.Dispatcher, string) (plugins.RuntimeInstance, error) {
		recreateCalled = true
		return nil, nil
	}

	ws := t.TempDir()
	cfg := codebox.Config{
		WorkspaceDir:    ws,
		Isolation:       codebox.IsolationFull,
		PortsConfigured: true,
		Ports:           []codebox.PortMapping{{Host: 8080, Guest: 8080}}, // new desired port
	}
	msbRT := &launchTestRuntime{
		id:      string(codebox.RuntimeMicrosandbox),
		own:     "cb-proj-a",
		running: []string{"cb-proj-b"},
		ports: map[string][]plugins.PortMapping{
			"cb-proj-a": {{Host: 8081, Guest: 8081}}, // old persisted port
			"cb-proj-b": {{Host: 8080, Guest: 8080}}, // collides with A's desired port
		},
	}
	avmRT := &launchTestRuntime{id: string(codebox.RuntimeAgentVM), own: "opencode-cb-proj-a"}
	d := newLaunchTestDispatcher(t, cfg, "cb-proj-a", msbRT, avmRT)
	host := codebox.NewSealedGuestHost(cfg, "cb-proj-a", codebox.ManagedOverlay{}, nil, true)
	recreateErr := &plugins.ErrRecreateNeeded{
		RuntimeID: string(codebox.RuntimeMicrosandbox),
		Instance:  "cb-proj-a",
		Reason:    "les ports publiés Microsandbox ont changé",
		Reasons:   []string{"les ports publiés Microsandbox ont changé"},
	}

	var code int
	captureStderr(t, func() {
		code, err = handleInteractiveRecreateOnLaunch(context.Background(), d, host, cfg, string(codebox.RuntimeMicrosandbox), "cb-proj-a", ws, nil, codebox.ManagedOverlay{}, recreateErr)
	})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "cb-proj-b") || !strings.Contains(err.Error(), "8080") {
		t.Fatalf("interactive launch recreate = code %d, err %v; want port 8080 conflict with cb-proj-b", code, err)
	}
	if recreateCalled {
		t.Fatal("Recreate must not destroy the existing sandbox when desired ports conflict with another running project")
	}
}

func TestAttachCmdFailsFastOnRevokedProviderKey(t *testing.T) {
	oldCheck := launchProviderKeyCheckFn
	t.Cleanup(func() { launchProviderKeyCheckFn = oldCheck })

	var checkedModel string
	launchProviderKeyCheckFn = func(_ context.Context, _ codebox.Config, activeModel string) error {
		checkedModel = activeModel
		return errors.New("the saved OpenAI Compatible key was rejected or revoked (HTTP 401)")
	}
	rt := &launchTestRuntime{id: string(codebox.RuntimeMicrosandbox), own: "cb-proj-a"}
	cfg := codebox.Config{Isolation: codebox.IsolationFull}
	d := newLaunchTestDispatcher(t, cfg, "cb-proj-a", rt)
	code, err := attachCmd(d, nil, cfg, string(codebox.RuntimeMicrosandbox), "cb-proj-a", t.TempDir(), nil, codebox.ManagedOverlay{Model: "openai-compatible/deepseek-v4-flash"})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "rejected or revoked") {
		t.Fatalf("attachCmd with revoked key = code %d, err %v; want immediate rejection", code, err)
	}
	if checkedModel != "openai-compatible/deepseek-v4-flash" {
		t.Fatalf("checkedModel = %q, want openai-compatible/deepseek-v4-flash", checkedModel)
	}
	if !rt.started {
		t.Fatal("start/reconcile must still run before rejecting the key so pending secret revocations are applied")
	}
	if rt.agentRan {
		t.Fatal("revoked provider key must prevent launching the agent TUI")
	}
}

func TestAttachCmdPassesEffectiveOverlayModelToProviderKeyCheck(t *testing.T) {
	oldCheck := launchProviderKeyCheckFn
	t.Cleanup(func() { launchProviderKeyCheckFn = oldCheck })

	var checkedModel string
	launchProviderKeyCheckFn = func(ctx context.Context, cfg codebox.Config, activeModel string) error {
		checkedModel = activeModel
		return codebox.CheckLaunchProviderKey(ctx, cfg, activeModel)
	}
	openAIProbed := false
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openAIProbed = true
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer openAISrv.Close()
	rt := &launchTestRuntime{id: string(codebox.RuntimeMicrosandbox), own: "cb-proj-a"}
	// OpenAI-compatible and Mistral are both connected, no explicit model is
	// chosen, and only Mistral models are enabled in the overlay.
	// EffectiveOverlay selects Mistral so a revoked OpenAI-compatible key must
	// not be probed or block launch.
	cfg := codebox.Config{
		Isolation: codebox.IsolationFull,
		APIKey:    "revoked-openai-compatible-key",
		Providers: []codebox.InferenceProvider{
			{Kind: codebox.ProviderOpenAICompatible, Name: codebox.DefaultOpenAICompatibleName, BaseURL: openAISrv.URL, CatalogueURL: openAISrv.URL + "/models", CredentialKind: codebox.CredentialOpenAICompatible, APIKeyEnv: codebox.OpenAICompatibleAPIKeyEnv},
			{Kind: codebox.ProviderMistral, Name: "Mistral AI", BaseURL: "https://api.mistral.ai/v1"},
		},
	}
	overlay := codebox.ManagedOverlay{
		Model:                   "",
		OpenAICompatibleEnabled: false,
		Providers: []codebox.ProviderOverlay{{
			Kind:      string(codebox.ProviderMistral),
			Name:      "Mistral AI",
			BaseURL:   "https://api.mistral.ai/v1",
			APIKeyEnv: codebox.MistralAPIKeyEnv,
			Models:    []codebox.ProviderModelConfig{{ID: "mistral-large-latest", Name: "Mistral Large"}},
		}},
	}
	d := newLaunchTestDispatcher(t, cfg, "cb-proj-a", rt)
	code, err := attachCmd(d, nil, cfg, string(codebox.RuntimeMicrosandbox), "cb-proj-a", t.TempDir(), nil, overlay)
	if code != 0 || err != nil {
		t.Fatalf("attachCmd with Mistral effective fallback = code %d, err %v; want success", code, err)
	}
	if openAIProbed {
		t.Fatal("OpenAI-compatible endpoint must not be probed when EffectiveOverlay resolves to Mistral")
	}
	if checkedModel != "mistral/mistral-large-latest" {
		t.Fatalf("checkedModel = %q, want mistral/mistral-large-latest", checkedModel)
	}
	if !rt.started || !rt.agentRan {
		t.Fatalf("expected start and agent launch to proceed: started=%v agentRan=%v", rt.started, rt.agentRan)
	}
}
