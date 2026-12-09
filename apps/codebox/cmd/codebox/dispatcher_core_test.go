package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/opencode"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/pi"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/openaicompat"
	localsource "github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/source/local"
	filestore "github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/store/file"
)

type syntheticRuntimePlugin struct {
	mu              sync.Mutex
	id              string
	transport       plugin.SecretTransportMode
	running         map[string]bool
	lastSpec        plugin.RuntimeOpenSpec
	stopped         []string
	cleaned         []string
	doctored        []string
	shelled         []string
	logged          []string
	loggedFollow    []bool
	revokeDryCalls  []plugin.RevokeRequest
	revokeLiveCalls []plugin.RevokeRequest
	revokeResult    plugin.RevokeResult
	revokeErr       error
	statusText      string
	endpointURL     string
	configFields    []plugin.FieldSpec
}

func newSyntheticRuntimePlugin(id string, transport plugin.SecretTransportMode) *syntheticRuntimePlugin {
	return &syntheticRuntimePlugin{
		id:          id,
		transport:   transport,
		running:     make(map[string]bool),
		statusText:  id + " : running",
		endpointURL: "http://127.0.0.1:4096",
	}
}

func (p *syntheticRuntimePlugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{ID: p.id, DisplayName: "Synthetic " + p.id}
}

func (p *syntheticRuntimePlugin) Capabilities() plugin.RuntimeCapabilities {
	return plugin.RuntimeCapabilities{
		WorkspaceMode:        plugin.WorkspaceSealed,
		SecretTransport:      p.transport,
		SupportsBackendMode:  true,
		SupportsPortForward:  false,
		SupportsNonTTYStream: true,
	}
}

func (p *syntheticRuntimePlugin) ConfigFields() []plugin.FieldSpec {
	return p.configFields
}

func (p *syntheticRuntimePlugin) CheckInstalled(context.Context) (bool, string) {
	return true, "ok"
}

func (p *syntheticRuntimePlugin) GuestLoopbackURL(port int) (string, error) {
	return "", errors.New("unsupported")
}

func (p *syntheticRuntimePlugin) Open(spec plugin.RuntimeOpenSpec) (plugin.RuntimeInstance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastSpec = spec
	return &syntheticRuntimeInstance{p: p, spec: spec}, nil
}

func (p *syntheticRuntimePlugin) RunningInstances(context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for name, on := range p.running {
		if on {
			out = append(out, name)
		}
	}
	return out, nil
}

func (p *syntheticRuntimePlugin) StopInstance(_ context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = append(p.stopped, name)
	p.running[name] = false
	return nil
}

func (p *syntheticRuntimePlugin) RevokeCredential(_ context.Context, req plugin.RevokeRequest) (plugin.RevokeResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if req.DryRun {
		p.revokeDryCalls = append(p.revokeDryCalls, req)
		if p.revokeErr != nil {
			return p.revokeResult, p.revokeErr
		}
		return p.revokeResult, nil
	}
	p.revokeLiveCalls = append(p.revokeLiveCalls, req)
	if p.revokeErr != nil {
		return p.revokeResult, p.revokeErr
	}
	return p.revokeResult, nil
}

type syntheticRuntimeInstance struct {
	p    *syntheticRuntimePlugin
	spec plugin.RuntimeOpenSpec
}

func (i *syntheticRuntimeInstance) PluginID() string                { return i.p.id }
func (i *syntheticRuntimeInstance) InstanceName() string            { return i.spec.InstanceName }
func (i *syntheticRuntimeInstance) Start(context.Context) error     { return nil }
func (i *syntheticRuntimeInstance) Restart(context.Context) error   { return nil }
func (i *syntheticRuntimeInstance) Recreate(context.Context) error  { return nil }
func (i *syntheticRuntimeInstance) WaitReady(context.Context) error { return nil }
func (i *syntheticRuntimeInstance) Session(context.Context) (plugin.GuestSession, error) {
	return nil, errors.New("not implemented")
}
func (i *syntheticRuntimeInstance) Stop(ctx context.Context) error {
	return i.p.StopInstance(ctx, i.spec.InstanceName)
}
func (i *syntheticRuntimeInstance) Clean(context.Context) error {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	i.p.cleaned = append(i.p.cleaned, i.spec.InstanceName)
	return nil
}
func (i *syntheticRuntimeInstance) Doctor(context.Context) error {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	i.p.doctored = append(i.p.doctored, i.spec.InstanceName)
	return nil
}
func (i *syntheticRuntimeInstance) Logs(_ context.Context, follow bool) error {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	i.p.logged = append(i.p.logged, i.spec.AgentSpec.GuestLogPath)
	i.p.loggedFollow = append(i.p.loggedFollow, follow)
	return nil
}
func (i *syntheticRuntimeInstance) Shell(context.Context) error {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	i.p.shelled = append(i.p.shelled, i.spec.InstanceName)
	return nil
}
func (i *syntheticRuntimeInstance) IsRunning(context.Context) (bool, error) {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	return i.p.running[i.spec.InstanceName], nil
}
func (i *syntheticRuntimeInstance) Endpoint(context.Context) (string, error) {
	return i.p.endpointURL, nil
}
func (i *syntheticRuntimeInstance) Status(context.Context) (string, error) {
	return i.p.statusText, nil
}

func buildSyntheticRegistry(t *testing.T, rts ...plugin.RuntimePlugin) *plugin.Registry {
	t.Helper()
	reg := plugin.NewRegistry()
	for _, rt := range rts {
		if err := reg.RegisterRuntime(rt); err != nil {
			t.Fatalf("RegisterRuntime(%s): %v", rt.Meta().ID, err)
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
	if err := reg.RegisterCredentialStore(filestore.New()); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterSecretSource(localsource.New()); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestRunLifecycleCommandsWorkWithSyntheticRuntimePluginViaCoreDispatcher(t *testing.T) {
	setupTestEnv(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	pc, err := codebox.DiscoverProject(".")
	if err != nil {
		t.Fatalf("DiscoverProject: %v", err)
	}
	instance := pc.InstanceName()

	rt := newSyntheticRuntimePlugin("synthetic-vm", plugin.SecretTransportProxy)
	rt.running[instance] = true
	rt.running["other-project-vm"] = true
	reg := buildSyntheticRegistry(t, rt)
	inv := InvocationContext{Registry: reg}

	// 1. check inspects the sole running custom runtime without hardcoded runtime types.
	if code, err := runWithInvocation(inv, []string{"check"}); code != 0 || err != nil {
		t.Fatalf("run(check) = (%d, %v), want (0, nil)", code, err)
	}

	// 2. logs passes OpenCode's and Pi's GuestLogPath via plugin.LogPathProvider.
	if code, err := runWithInvocation(inv, []string{"--runtime", "synthetic-vm", "logs", "--follow"}); code != 0 || err != nil {
		t.Fatalf("run(logs --follow) = (%d, %v), want (0, nil)", code, err)
	}
	if code, err := runWithInvocation(inv, []string{"--runtime", "synthetic-vm", "--agent", "pi", "logs"}); code != 0 || err != nil {
		t.Fatalf("run(--agent pi logs) = (%d, %v), want (0, nil)", code, err)
	}
	if len(rt.logged) != 2 || rt.logged[0] != "/var/log/opencode.log" || rt.logged[1] != "/var/log/pi.log" {
		t.Fatalf("logged guest paths = %v, want [/var/log/opencode.log /var/log/pi.log]", rt.logged)
	}
	if !rt.loggedFollow[0] || rt.loggedFollow[1] {
		t.Fatalf("logged follow flags = %v, want [true false]", rt.loggedFollow)
	}

	// 3. shell, doctor, and clean route directly to the synthetic RuntimePlugin.
	if code, err := runWithInvocation(inv, []string{"--runtime", "synthetic-vm", "shell"}); code != 0 || err != nil {
		t.Fatalf("run(shell) = (%d, %v), want (0, nil)", code, err)
	}
	if code, err := runWithInvocation(inv, []string{"--runtime", "synthetic-vm", "doctor"}); code != 0 || err != nil {
		t.Fatalf("run(doctor) = (%d, %v), want (0, nil)", code, err)
	}
	if code, err := runWithInvocation(inv, []string{"--runtime", "synthetic-vm", "clean"}); code != 0 || err != nil {
		t.Fatalf("run(clean) = (%d, %v), want (0, nil)", code, err)
	}
	if len(rt.shelled) != 1 || rt.shelled[0] != instance || len(rt.doctored) != 1 || rt.doctored[0] != instance || len(rt.cleaned) != 1 || rt.cleaned[0] != instance {
		t.Fatalf("unexpected lifecycle invocations: shell=%v doctor=%v clean=%v (want [%s])", rt.shelled, rt.doctored, rt.cleaned, instance)
	}

	// 4. Project-scoped stop stops only this project's instance, leaving other-project-vm running.
	if code, err := runWithInvocation(inv, []string{"stop"}); code != 0 || err != nil {
		t.Fatalf("run(stop) = (%d, %v), want (0, nil)", code, err)
	}
	if rt.running[instance] {
		t.Fatal("project-scoped stop did not stop current project's instance")
	}
	if !rt.running["other-project-vm"] {
		t.Fatal("project-scoped stop must not stop another project's instance")
	}

	// 5. stop --all sweeps remaining running instances across all projects.
	if code, err := runWithInvocation(inv, []string{"stop", "--all"}); code != 0 || err != nil {
		t.Fatalf("run(stop --all) = (%d, %v), want (0, nil)", code, err)
	}
	if rt.running["other-project-vm"] {
		t.Fatal("stop --all did not stop remaining running instance")
	}
}

func TestBuildCoreLaunchContextMapsRuntimeConfigsAndSingletonVMName(t *testing.T) {
	setupTestEnv(t)

	settingsPath, err := core.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := core.WriteUserSettings(settingsPath, core.UserSettings{
		SchemaVersion: core.UserSettingsSchemaVersion,
		Defaults: core.UserDefaults{
			Runtime: &core.PluginRef{
				ID:     "synthetic-vm",
				Config: json.RawMessage(`{"tier":"fast"}`),
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	rt := newSyntheticRuntimePlugin("synthetic-vm", plugin.SecretTransportProxy)
	rt.configFields = []plugin.FieldSpec{
		{Key: "tier", Label: "Tier", Kind: plugin.FieldString, Default: "standard"},
	}
	reg := buildSyntheticRegistry(t, rt)
	inv := InvocationContext{Registry: reg}

	cfg := codebox.Config{
		CPUs:            4,
		MemoryMB:        4096,
		AgentVMTemplate: "agent-vm-base",
		AgentVMVM:       "opencode-custom",
		AgentVMCPUs:     2,
		AgentVMMemoryGB: 4,
		AgentVMDiskGB:   20,
		Ports:           []codebox.PortMapping{{Host: 8080, Guest: 3000}},
		PortsConfigured: true,
		Isolation:       codebox.IsolationFull,
		NetworkMode:     codebox.NetworkModeStrict,
	}

	// Project-scoped run leaves agent-vm vmName empty so ManagedVMName(instance) applies.
	projCtx, err := buildCoreLaunchContext(inv, cfg, "synthetic-vm", "codebox-demo-1234", "demo", "/repo/demo", codebox.ManagedOverlay{Model: "openai-compatible/gpt-4.1"})
	if err != nil {
		t.Fatalf("buildCoreLaunchContext(project): %v", err)
	}
	if projCtx.InstanceName != "codebox-demo-1234" || projCtx.ProjectName != "demo" {
		t.Fatalf("unexpected identity: %+v", projCtx)
	}
	var avmProj map[string]any
	if err := json.Unmarshal(projCtx.RuntimeConfigs["agent-vm"], &avmProj); err != nil {
		t.Fatalf("unmarshal agent-vm config: %v", err)
	}
	if _, hasVM := avmProj["vmName"]; hasVM {
		t.Fatalf("project-scoped agent-vm config must not hardcode singleton vmName, got %v", avmProj)
	}
	var synthCfg map[string]any
	if err := json.Unmarshal(projCtx.RuntimeConfigs["synthetic-vm"], &synthCfg); err != nil {
		t.Fatalf("unmarshal synthetic-vm config: %v", err)
	}
	if synthCfg["tier"] != "fast" {
		t.Fatalf("synthetic-vm config = %v, want tier=fast", synthCfg)
	}

	// Singleton run (instance == "") sets InstanceName="codebox-sandbox" and passes agent-vm vmName explicitly.
	singleCtx, err := buildCoreLaunchContext(inv, cfg, "", "", "", ".", codebox.ManagedOverlay{})
	if err != nil {
		t.Fatalf("buildCoreLaunchContext(singleton): %v", err)
	}
	if singleCtx.InstanceName != "codebox-sandbox" {
		t.Fatalf("singleton InstanceName = %q, want codebox-sandbox", singleCtx.InstanceName)
	}
	var avmSingle map[string]any
	if err := json.Unmarshal(singleCtx.RuntimeConfigs["agent-vm"], &avmSingle); err != nil {
		t.Fatalf("unmarshal singleton agent-vm config: %v", err)
	}
	if avmSingle["vmName"] != "opencode-custom" {
		t.Fatalf("singleton agent-vm vmName = %v, want opencode-custom", avmSingle["vmName"])
	}
}

func TestCLIDoctorMicrosandboxRejectsUntrustedManagedRuntime(t *testing.T) {
	setupTestEnv(t)

	inv, err := (InvocationContext{}).EnsureRegistry()
	if err != nil {
		t.Fatalf("EnsureRegistry(): %v", err)
	}
	if _, err := inv.Registry.ResolveRuntime("microsandbox"); err != nil {
		t.Skipf("microsandbox runtime not compiled in: %v", err)
	}

	home := t.TempDir()
	for _, dir := range []string{"bin", "lib"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(t.TempDir(), "executed-untrusted-msb")
	msbName := "msb"
	if os.PathSeparator == '\\' {
		msbName = "msb.exe"
	}
	// Put an untrusted executable without any trust marker in MSB_HOME/bin.
	if err := os.WriteFile(filepath.Join(home, "bin", msbName), []byte("#!/bin/sh\necho ran > "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MSB_HOME", home)
	t.Setenv("MSB_PATH", "")
	t.Setenv("MSB_LIBKRUNFW_PATH", "")

	_, err = run([]string{"doctor", "--runtime", "microsandbox"})
	if err == nil {
		t.Fatal("run(doctor --runtime microsandbox) succeeded with untrusted managed binary, want error")
	}
	if os.PathSeparator != '\\' && !strings.Contains(err.Error(), "non prise en charge") && !strings.Contains(err.Error(), "contrôles d'intégrité") {
		t.Fatalf("run(doctor --runtime microsandbox) err = %v, want untrusted managed runtime rejection", err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("CLI doctor executed untrusted managed msb binary: marker stat err=%v", statErr)
	}

	// Incomplete external override (MSB_PATH without MSB_LIBKRUNFW_PATH) must
	// also be rejected before execution on all platforms.
	t.Setenv("MSB_PATH", filepath.Join(home, "bin", msbName))
	t.Setenv("MSB_LIBKRUNFW_PATH", "")
	_, extErr := run([]string{"doctor", "--runtime", "microsandbox"})
	if extErr == nil {
		t.Fatal("run(doctor --runtime microsandbox) with incomplete external pair succeeded, want error")
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("CLI doctor executed external msb binary despite missing MSB_LIBKRUNFW_PATH: marker stat err=%v", statErr)
	}
}

func TestAuthRemoveRoutesThroughCoreRevokerWithCustomRuntimePlugins(t *testing.T) {
	setupTestEnv(t)

	// Store a test credential in the consented file store first.
	fsStore, err := codebox.ConsentFileStoreAt("")
	if err != nil {
		t.Fatal(err)
	}
	if err := fsStore.Put(context.Background(), codebox.CredentialOpenAICompatible, "secret-value"); err != nil {
		t.Fatal(err)
	}

	// 1. Plaintext runtime running an instance blocks fail-closed BEFORE mutating
	// proxy runtime or deleting the credential from the host store.
	proxyRT := newSyntheticRuntimePlugin("proxy-rt", plugin.SecretTransportProxy)
	proxyRT.revokeResult = plugin.RevokeResult{
		LiveRevoked: []string{"proj-1"},
		RevokedEnvs: []string{"OPENAI_COMPATIBLE_API_KEY"},
	}
	plainRT := newSyntheticRuntimePlugin("plain-rt", plugin.SecretTransportPlaintext)
	plainRT.revokeResult = plugin.RevokeResult{BlockedInstances: []string{"opencode-proj-1"}}

	regBlocked := buildSyntheticRegistry(t, proxyRT, plainRT)
	invBlocked := InvocationContext{Registry: regBlocked, ExplicitStore: "file", Fallback: true}
	code, err := authRemoveCmdWithInvocation(invBlocked, []string{"openai-compatible"})
	if code != 1 || err == nil {
		t.Fatalf("authRemove with blocking plaintext runtime = (%d, %v), want (1, error)", code, err)
	}
	var blocked *plugin.ErrRevocationBlocked
	if !errors.As(err, &blocked) {
		t.Fatalf("expected *plugin.ErrRevocationBlocked, got %T: %v", err, err)
	}
	if len(proxyRT.revokeLiveCalls) != 0 {
		t.Fatalf("proxy runtime must NOT be mutated when plaintext runtime blocks, got %d live calls", len(proxyRT.revokeLiveCalls))
	}
	if _, gerr := fsStore.Get(context.Background(), codebox.CredentialOpenAICompatible); gerr != nil {
		t.Fatalf("credential must remain in host store when revocation is blocked: %v", gerr)
	}

	// 2. When plaintext runtime does not block, proxy runtime revokes live and the
	// credential is removed from the host store.
	plainRT.revokeResult = plugin.RevokeResult{}
	out := captureStdout(t, func() {
		code, err = authRemoveCmdWithInvocation(invBlocked, []string{"openai-compatible"})
	})
	if code != 0 || err != nil {
		t.Fatalf("authRemove when unblocked = (%d, %v), want (0, nil)", code, err)
	}
	if len(proxyRT.revokeLiveCalls) != 1 || proxyRT.revokeLiveCalls[0].Store != "file" {
		t.Fatalf("expected 1 live revoke call on proxy runtime with store=file, got %+v", proxyRT.revokeLiveCalls)
	}
	if !strings.Contains(out, "proj-1") || !strings.Contains(out, "OPENAI_COMPATIBLE_API_KEY") {
		t.Fatalf("authRemove output did not report core.RevokeReport fields: %q", out)
	}
	if _, gerr := fsStore.Get(context.Background(), codebox.CredentialOpenAICompatible); !codebox.IsCredentialNotFound(gerr) {
		t.Fatalf("credential should be deleted from host store after successful revocation, got err=%v", gerr)
	}
}
