package main

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/agent/opencode"
	"github.com/etalab-ia/codebox/plugins/agent/pi"
	filestore "github.com/etalab-ia/codebox/plugins/credential-store/file"
	"github.com/etalab-ia/codebox/plugins/provider/openaicompat"
	localsource "github.com/etalab-ia/codebox/plugins/secret-source/local"
)

type syntheticRuntimePlugin struct {
	mu              sync.Mutex
	id              string
	transport       plugins.SecretTransportMode
	workspaceMode   plugins.WorkspaceMode
	running         map[string]bool
	lastSpec        plugins.RuntimeOpenSpec
	started         []string
	restarted       []string
	recreated       []string
	recovered       []string
	interactiveCmds []string
	stopped         []string
	cleaned         []string
	doctored        []string
	shelled         []string
	logged          []string
	loggedFollow    []bool
	revokeDryCalls  []plugins.RevokeRequest
	revokeLiveCalls []plugins.RevokeRequest
	revokeResult    plugins.RevokeResult
	revokeErr       error
	statusText      string
	endpointURL     string
	configFields    []plugins.FieldSpec
}

func newSyntheticRuntimePlugin(id string, transport plugins.SecretTransportMode) *syntheticRuntimePlugin {
	return &syntheticRuntimePlugin{
		id:            id,
		transport:     transport,
		workspaceMode: plugins.WorkspaceSealed,
		running:       make(map[string]bool),
		statusText:    id + " : running",
		endpointURL:   "http://127.0.0.1:4096",
	}
}

func (p *syntheticRuntimePlugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: p.id, DisplayName: "Synthetic " + p.id}
}

func (p *syntheticRuntimePlugin) Capabilities() plugins.RuntimeCapabilities {
	wsMode := p.workspaceMode
	if wsMode == "" {
		wsMode = plugins.WorkspaceSealed
	}
	return plugins.RuntimeCapabilities{
		WorkspaceMode:        wsMode,
		SecretTransport:      p.transport,
		SupportsBackendMode:  true,
		SupportsPortForward:  false,
		SupportsNonTTYStream: true,
	}
}

func (p *syntheticRuntimePlugin) ConfigFields() []plugins.FieldSpec {
	return p.configFields
}

func (p *syntheticRuntimePlugin) CheckInstalled(context.Context) (bool, string) {
	return true, "ok"
}

func (p *syntheticRuntimePlugin) GuestLoopbackURL(port int) (string, error) {
	return "", errors.New("unsupported")
}

func (p *syntheticRuntimePlugin) Open(spec plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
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

func (p *syntheticRuntimePlugin) RevokeCredential(_ context.Context, req plugins.RevokeRequest) (plugins.RevokeResult, error) {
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
	spec plugins.RuntimeOpenSpec
}

func (i *syntheticRuntimeInstance) PluginID() string     { return i.p.id }
func (i *syntheticRuntimeInstance) InstanceName() string { return i.spec.InstanceName }
func (i *syntheticRuntimeInstance) Start(context.Context) error {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	i.p.started = append(i.p.started, i.spec.InstanceName)
	i.p.running[i.spec.InstanceName] = true
	return nil
}
func (i *syntheticRuntimeInstance) Restart(context.Context) error {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	i.p.restarted = append(i.p.restarted, i.spec.InstanceName)
	i.p.running[i.spec.InstanceName] = true
	return nil
}
func (i *syntheticRuntimeInstance) Recreate(context.Context) error {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	i.p.recreated = append(i.p.recreated, i.spec.InstanceName)
	i.p.running[i.spec.InstanceName] = true
	return nil
}
func (i *syntheticRuntimeInstance) Recover(context.Context) error {
	i.p.mu.Lock()
	defer i.p.mu.Unlock()
	i.p.recovered = append(i.p.recovered, i.spec.InstanceName)
	i.p.running[i.spec.InstanceName] = true
	return nil
}
func (i *syntheticRuntimeInstance) VerifySealedWorkspace(context.Context) error { return nil }
func (i *syntheticRuntimeInstance) WaitReady(context.Context) error             { return nil }
func (i *syntheticRuntimeInstance) Session(context.Context) (plugins.GuestSession, error) {
	return &syntheticGuestSession{p: i.p}, nil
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

type syntheticGuestSession struct {
	p *syntheticRuntimePlugin
}

func (s *syntheticGuestSession) WorkspacePath() string { return "/workspace" }
func (s *syntheticGuestSession) Exec(context.Context, string, ...string) (plugins.ExecResult, error) {
	return plugins.ExecResult{ExitCode: 0}, nil
}
func (s *syntheticGuestSession) ExecShell(_ context.Context, script string) (plugins.ExecResult, error) {
	if strings.Contains(script, "project-skills.json") {
		return plugins.ExecResult{ExitCode: 0, Stdout: `{"schemaVersion":1,"skills":[]}` + "\n"}, nil
	}
	if strings.Contains(script, "rev-parse") {
		return plugins.ExecResult{ExitCode: 0, Stdout: "0123456789abcdef0123456789abcdef01234567\n"}, nil
	}
	return plugins.ExecResult{ExitCode: 0}, nil
}
func (s *syntheticGuestSession) ExecShellStdin(context.Context, string, []byte) (plugins.ExecResult, error) {
	return plugins.ExecResult{ExitCode: 0}, nil
}
func (s *syntheticGuestSession) ExecInteractive(_ context.Context, _ string, _ map[string]string, cmd string, _ ...string) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	s.p.interactiveCmds = append(s.p.interactiveCmds, cmd)
	return nil
}
func (s *syntheticGuestSession) CopyFile(context.Context, string, string, os.FileMode) error {
	return nil
}
func (s *syntheticGuestSession) WriteBytes(context.Context, []byte, string, os.FileMode) error {
	return nil
}
func (s *syntheticGuestSession) ExecStream(context.Context, string, string, ...string) (plugins.BidirectionalStream, error) {
	return newFakeACPStream(), nil
}

func buildSyntheticRegistry(t *testing.T, rts ...plugins.RuntimePlugin) *plugins.Registry {
	t.Helper()
	reg := plugins.NewRegistry()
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

	rt := newSyntheticRuntimePlugin("synthetic-vm", plugins.SecretTransportProxy)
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

	rt := newSyntheticRuntimePlugin("synthetic-vm", plugins.SecretTransportProxy)
	rt.configFields = []plugins.FieldSpec{
		{Key: "tier", Label: "Tier", Kind: plugins.FieldString, Default: "standard"},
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
	if os.PathSeparator != '\\' && !strings.Contains(err.Error(), "unsupported") && !strings.Contains(err.Error(), "integrity checks") {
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
	proxyRT := newSyntheticRuntimePlugin("proxy-rt", plugins.SecretTransportProxy)
	proxyRT.revokeResult = plugins.RevokeResult{
		LiveRevoked: []string{"proj-1"},
		RevokedEnvs: []string{"OPENAI_COMPATIBLE_API_KEY"},
	}
	plainRT := newSyntheticRuntimePlugin("plain-rt", plugins.SecretTransportPlaintext)
	plainRT.revokeResult = plugins.RevokeResult{BlockedInstances: []string{"opencode-proj-1"}}

	regBlocked := buildSyntheticRegistry(t, proxyRT, plainRT)
	invBlocked := InvocationContext{Registry: regBlocked, ExplicitStore: "file", Fallback: true}
	code, err := authRemoveCmdWithInvocation(invBlocked, []string{"openai-compatible"})
	if code != 1 || err == nil {
		t.Fatalf("authRemove with blocking plaintext runtime = (%d, %v), want (1, error)", code, err)
	}
	var blocked *plugins.ErrRevocationBlocked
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
	plainRT.revokeResult = plugins.RevokeResult{}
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

// TestCmdCodeboxUsesZeroLegacyDispatcherConstructors enforces via Go AST
// inspection that no non-test file in cmd/codebox references legacy
// internal/codebox dispatcher or runtime constructors/types.
func TestCmdCodeboxUsesZeroLegacyDispatcherConstructors(t *testing.T) {
	forbidden := map[string]bool{
		"NewDispatcher":                     true,
		"NewDispatcherForInstance":          true,
		"NewDispatcherWith":                 true,
		"NewMicrosandboxRuntime":            true,
		"NewMicrosandboxRuntimeForInstance": true,
		"NewAgentVM":                        true,
		"NewAgentVMForInstance":             true,
		"Dispatcher":                        true,
		"MicrosandboxRuntime":               true,
		"AgentVM":                           true,
		"Backend":                           true,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir(.): %v", err)
	}
	fset := token.NewFileSet()
	parsedFiles := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		parsedFiles++
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok || ident.Name != "codebox" {
				return true
			}
			if forbidden[sel.Sel.Name] {
				pos := fset.Position(sel.Pos())
				t.Errorf("%s:%d references forbidden legacy symbol codebox.%s", pos.Filename, pos.Line, sel.Sel.Name)
			}
			return true
		})
	}
	if parsedFiles == 0 {
		t.Fatal("expected at least one non-test .go file in cmd/codebox")
	}
}

func TestRunLaunchCommandsWorkWithSyntheticRuntimePluginViaCoreDispatcher(t *testing.T) {
	setupTestEnv(t)

	// Stub host/network/TTY seams so launch tests stay strictly hermetic.
	origKeyCheck := launchProviderKeyCheckFn
	origConfirmRecreate := confirmRecreateFn
	origExitTTY := exitIsTTYFn
	origAttachTTY := attachIsTTYFn
	t.Cleanup(func() {
		launchProviderKeyCheckFn = origKeyCheck
		confirmRecreateFn = origConfirmRecreate
		exitIsTTYFn = origExitTTY
		attachIsTTYFn = origAttachTTY
	})
	launchProviderKeyCheckFn = func(context.Context, codebox.Config, string) error { return nil }
	confirmRecreateFn = func(codebox.Runtime) (int, error) { return 0, nil }
	exitIsTTYFn = func() bool { return false }
	attachIsTTYFn = func() bool { return false }

	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectDir), codebox.ProjectManifest{
		SchemaVersion: 9,
	}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(projectDir)
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "synthetic-test-key")

	// Register a synthetic third-party runtime plugin with a custom ID unknown
	// to any legacy enum, exercising start, restart, recreate, attach, acp,
	// and workspace recover end-to-end through core.Dispatcher.
	synthRT := newSyntheticRuntimePlugin("custom-launch-vm", plugins.SecretTransportProxy)
	reg := buildSyntheticRegistry(t, synthRT)
	inv := InvocationContext{Registry: reg}

	if code, err := runWithInvocation(inv, []string{"start", "--runtime", "custom-launch-vm"}); err != nil || code != 0 {
		t.Fatalf("run(start --runtime custom-launch-vm) = (%d, %v), want (0, nil)", code, err)
	}
	if len(synthRT.started) != 1 {
		t.Fatalf("expected 1 Start call on synthetic runtime, got %v", synthRT.started)
	}

	if code, err := runWithInvocation(inv, []string{"restart", "--runtime", "custom-launch-vm"}); err != nil || code != 0 {
		t.Fatalf("run(restart --runtime custom-launch-vm) = (%d, %v), want (0, nil)", code, err)
	}
	if len(synthRT.restarted) != 1 {
		t.Fatalf("expected 1 Restart call on synthetic runtime, got %v", synthRT.restarted)
	}

	if code, err := runWithInvocation(inv, []string{"recreate", "--runtime", "custom-launch-vm"}); err != nil || code != 0 {
		t.Fatalf("run(recreate --runtime custom-launch-vm) = (%d, %v), want (0, nil)", code, err)
	}
	if len(synthRT.recreated) != 1 {
		t.Fatalf("expected 1 Recreate call on synthetic runtime, got %v", synthRT.recreated)
	}

	if code, err := runWithInvocation(inv, []string{"--runtime", "custom-launch-vm"}); err != nil || code != 0 {
		t.Fatalf("run(--runtime custom-launch-vm) = (%d, %v), want (0, nil)", code, err)
	}
	if len(synthRT.interactiveCmds) != 1 {
		t.Fatalf("expected 1 interactive launch call on synthetic runtime, got %v", synthRT.interactiveCmds)
	}

	if code, err := runWithInvocation(inv, []string{"--runtime", "custom-launch-vm", "workspace", "recover"}); err != nil || code != 0 {
		t.Fatalf("run(--runtime custom-launch-vm workspace recover) = (%d, %v), want (0, nil)", code, err)
	}
	if len(synthRT.recovered) != 1 {
		t.Fatalf("expected 1 Recover call on synthetic runtime, got %v", synthRT.recovered)
	}

	// Verify ACP through buildCoreLaunchDispatcher + acpCmdWithInvocation using the synthetic runtime.
	cfg := codebox.Config{
		Harness:      codebox.HarnessOpenCode,
		Isolation:    codebox.IsolationFull,
		WorkspaceDir: projectDir,
	}
	dACP, _, err := buildCoreLaunchDispatcher(context.Background(), inv, cfg, "custom-launch-vm", "acp", "cb-synth-acp", "synth", projectDir, false, codebox.ManagedOverlay{}, nil, false)
	if err != nil {
		t.Fatalf("buildCoreLaunchDispatcher(acp): %v", err)
	}
	var acpOut, acpDiag strings.Builder
	acpIn := io.NopCloser(strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{}}\n"))
	if code, err := acpCmdWithInvocation(inv, dACP, cfg, "custom-launch-vm", nil, codebox.ManagedOverlay{}, acpIn, &acpOut, &acpDiag); err != nil || code != 0 {
		t.Fatalf("acpCmdWithInvocation(custom-launch-vm) = (%d, %v), want (0, nil)", code, err)
	}
	if !strings.Contains(acpOut.String(), `"method":"initialize"`) {
		t.Fatalf("ACP stream output = %q, want mediated initialize request", acpOut.String())
	}
}

func TestAttachOverlayModelsToEndpoints(t *testing.T) {
	endpoints := []plugins.InferenceEndpoint{
		{
			InstanceID:  "openai-compatible",
			Kind:        "openai-compatible",
			DisplayName: "OpenAI Compatible",
			Protocol:    plugins.ProtocolOpenAICompletions,
		},
		{
			InstanceID:  "mistral",
			Kind:        "mistral",
			DisplayName: "Mistral AI",
			Protocol:    plugins.ProtocolOpenAICompletions,
		},
	}

	t.Run("drops-disconnected-default-oai-when-other-provider-active", func(t *testing.T) {
		overlay := codebox.ManagedOverlay{
			Model:                   "mistral/devstral-latest",
			OpenAICompatibleEnabled: false,
			Providers: []codebox.ProviderOverlay{{
				Kind: "mistral",
				Name: "Mistral AI",
				Models: []codebox.ProviderModelConfig{{
					ID:   "devstral-latest",
					Name: "Devstral",
				}},
			}},
		}
		got := attachOverlayModelsToEndpoints(endpoints, overlay)
		if len(got) != 1 || got[0].InstanceID != "mistral" {
			t.Fatalf("endpoints = %+v, want only mistral", got)
		}
		if len(got[0].Models) != 1 || got[0].Models[0].EffectiveID() != "devstral-latest" {
			t.Fatalf("mistral models = %+v, want devstral-latest", got[0].Models)
		}
	})

	t.Run("preserves-curated-capabilities-and-flags-streaming-quirk-for-pi", func(t *testing.T) {
		overlay := codebox.ManagedOverlay{
			Model:                   "openai-compatible/qwen3-coder",
			OpenAICompatibleEnabled: true,
			Models: []codebox.OpenAICompatibleModelConfig{
				{ID: "gpt-4.1", ModelID: "gpt-4.1", Name: "GPT-4.1"},
				{ID: "qwen3-coder", ModelID: "Qwen/Qwen3-Coder-30B-A3B-Instruct", Name: "Qwen3 Coder"},
			},
		}
		got := attachOverlayModelsToEndpoints(endpoints[:1], overlay)
		if len(got) != 1 || len(got[0].Models) != 2 {
			t.Fatalf("endpoints = %+v, want 1 endpoint with 2 models", got)
		}
		if !got[0].Models[0].Capabilities.Vision {
			t.Fatalf("expected curated Vision=true on gpt-4.1, got %+v", got[0].Models[0].Capabilities)
		}
		qwenCaps := got[0].Models[1].Capabilities
		if !qwenCaps.StreamingToolCallsUnreliable || qwenCaps.StreamingToolCallsNote == "" {
			t.Fatalf("expected StreamingToolCallsUnreliable=true with note on qwen3-coder, got %+v", qwenCaps)
		}
	})

	t.Run("injects-selected-model-when-absent-from-list", func(t *testing.T) {
		overlay := codebox.ManagedOverlay{
			Model:                   "mistral/custom-model",
			OpenAICompatibleEnabled: false,
			Providers: []codebox.ProviderOverlay{{
				Kind:   "mistral",
				Name:   "Mistral AI",
				Models: []codebox.ProviderModelConfig{{ID: "devstral-latest", Name: "Devstral"}},
			}},
		}
		got := attachOverlayModelsToEndpoints(endpoints, overlay)
		if len(got) != 1 {
			t.Fatalf("endpoints len = %d, want 1", len(got))
		}
		if _, found := got[0].FindModel("custom-model"); !found {
			t.Fatalf("expected selected custom-model injected into endpoint models: %+v", got[0].Models)
		}
	})
}

func TestLaunchRejectsDeferredConfigErrorsBeforeRuntimeStartOrRecreate(t *testing.T) {
	setupTestEnv(t)

	origConfirmRecreate := confirmRecreateFn
	t.Cleanup(func() { confirmRecreateFn = origConfirmRecreate })
	confirmRecreateFn = func(codebox.Runtime) (int, error) { return 0, nil }

	projectDir := t.TempDir()
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectDir), codebox.ProjectManifest{
		SchemaVersion: 9,
	}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(projectDir)
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "test-key")

	msbRT := newSyntheticRuntimePlugin(string(codebox.RuntimeMicrosandbox), plugins.SecretTransportProxy)
	avmRT := newSyntheticRuntimePlugin(string(codebox.RuntimeAgentVM), plugins.SecretTransportPlaintext)
	avmRT.workspaceMode = plugins.WorkspaceMounted
	reg := buildSyntheticRegistry(t, msbRT, avmRT)
	inv := InvocationContext{Registry: reg}

	cases := []struct {
		name      string
		runtimeID string
		args      []string
		env       map[string]string
		wantSub   string
	}{
		{
			name:      "full-mode-invalid-start-timeout-blocks-start",
			runtimeID: string(codebox.RuntimeMicrosandbox),
			args:      []string{"start", "--runtime", "microsandbox"},
			env:       map[string]string{"CODEBOX_START_TIMEOUT": "oops", "CODEBOX_ISOLATION": "full"},
			wantSub:   "CODEBOX_START_TIMEOUT",
		},
		{
			name:      "invalid-dns-nameservers-blocks-recreate-before-destruction",
			runtimeID: string(codebox.RuntimeMicrosandbox),
			args:      []string{"recreate", "--runtime", "microsandbox"},
			env:       map[string]string{"CODEBOX_DNS_NAMESERVERS": "not-an-ip"},
			wantSub:   "CODEBOX_DNS_NAMESERVERS",
		},
		{
			name:      "invalid-cpus-blocks-start",
			runtimeID: string(codebox.RuntimeMicrosandbox),
			args:      []string{"start", "--runtime", "microsandbox"},
			env:       map[string]string{"CODEBOX_CPUS": "0"},
			wantSub:   "CODEBOX_CPUS",
		},
		{
			name:      "invalid-guest-image-blocks-start",
			runtimeID: string(codebox.RuntimeMicrosandbox),
			args:      []string{"start", "--runtime", "microsandbox"},
			env:       map[string]string{"CODEBOX_GUEST_IMAGE": "alpine:latest"},
			wantSub:   "CODEBOX_GUEST_IMAGE",
		},
		{
			name:      "invalid-network-mode-blocks-start",
			runtimeID: string(codebox.RuntimeMicrosandbox),
			args:      []string{"start", "--runtime", "microsandbox"},
			env:       map[string]string{"CODEBOX_NETWORK": "invalid-mode"},
			wantSub:   "CODEBOX_NETWORK",
		},
		{
			name:      "invalid-agentvm-memory-blocks-agentvm-start",
			runtimeID: string(codebox.RuntimeAgentVM),
			args:      []string{"start", "--runtime", "agent-vm", "--acknowledge-guest-credentials"},
			env:       map[string]string{"AGENT_VM_MEMORY_GB": "oops"},
			wantSub:   "AGENT_VM_MEMORY_GB",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			msbRT.started = nil
			msbRT.recreated = nil
			avmRT.started = nil
			avmRT.recreated = nil
			code, err := runWithInvocation(inv, tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("runWithInvocation(%v) = (%d, %v), want error mentioning %q", tc.args, code, err, tc.wantSub)
			}
			if len(msbRT.started) != 0 || len(msbRT.recreated) != 0 || len(avmRT.started) != 0 || len(avmRT.recreated) != 0 {
				t.Fatalf("runtime must not start or recreate on deferred config error: msb=(%v,%v) avm=(%v,%v)",
					msbRT.started, msbRT.recreated, avmRT.started, avmRT.recreated)
			}
		})
	}

	// Non-launch read-only commands must remain unblocked by typos in start-only env vars.
	t.Setenv("CODEBOX_START_TIMEOUT", "oops")
	t.Setenv("CODEBOX_DNS_NAMESERVERS", "not-an-ip")
	if code, err := runWithInvocation(inv, []string{"doctor", "--runtime", "microsandbox"}); err != nil || code != 0 {
		t.Fatalf("doctor with invalid start-only env = (%d, %v), want (0, nil)", code, err)
	}
}

func TestResolveSealedWorkspaceRuntimeIDLocalizedErrors(t *testing.T) {
	mounted := newSyntheticRuntimePlugin("mounted-vm", plugins.SecretTransportPlaintext)
	mounted.workspaceMode = plugins.WorkspaceMounted
	reg := buildSyntheticRegistry(t, mounted)

	t.Run("english", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)
		if _, err := resolveSealedWorkspaceRuntimeID(reg, "mounted-vm"); err == nil || !strings.Contains(err.Error(), "does not use a sealed workspace") {
			t.Fatalf("EN mounted error = %v", err)
		}
		if _, err := resolveSealedWorkspaceRuntimeID(reg, ""); err == nil || !strings.Contains(err.Error(), "no sealed-workspace runtime is available") {
			t.Fatalf("EN none-available error = %v", err)
		}
	})

	t.Run("french", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)
		if _, err := resolveSealedWorkspaceRuntimeID(reg, "mounted-vm"); err == nil || !strings.Contains(err.Error(), "n'utilise pas de workspace isolé") {
			t.Fatalf("FR mounted error = %v", err)
		}
		if _, err := resolveSealedWorkspaceRuntimeID(reg, ""); err == nil || !strings.Contains(err.Error(), "aucun runtime à workspace isolé") {
			t.Fatalf("FR none-available error = %v", err)
		}
	})
}
