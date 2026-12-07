package microsandbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/internal/rtutil"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/microsandbox"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

type fakeMSBClient struct {
	mu sync.Mutex

	sandboxes       map[string]microsandbox.SandboxInfo
	workspaceMount  map[string]string
	workspaceOwned  map[string]bool
	serverPortFwd   map[string]bool
	persistedEnv    map[string]map[string]string
	appliedPorts    map[string][]plugin.PortMapping
	writtenFiles    map[string][]byte
	createdSpecs    []microsandbox.SandboxSpec
	rotatedBindings [][]microsandbox.SecretBindingSpec
	modifiedCalls   []modifyCall
	removedSecrets  []removeSecretCall
	removedNames    []string
	attachedCalls   []attachCall
	execHandler     func(name, cmd string) (plugin.ExecResult, error)
	rotateErr       error
	seenHostEnv     map[string]string
	streamFactory   func(name, cmd string, args []string, cwd string) (plugin.BidirectionalStream, error)
}

type modifyCall struct {
	name          string
	env           map[string]string
	envRemove     []string
	bindings      []microsandbox.SecretBindingSpec
	secretsRemove []string
}

type removeSecretCall struct {
	name      string
	guestEnvs []string
	live      bool
}

type attachCall struct {
	name string
	cmd  string
	args []string
	cwd  string
}

func newFakeMSBClient() *fakeMSBClient {
	return &fakeMSBClient{
		sandboxes:      map[string]microsandbox.SandboxInfo{},
		workspaceMount: map[string]string{},
		workspaceOwned: map[string]bool{},
		serverPortFwd:  map[string]bool{},
		persistedEnv:   map[string]map[string]string{},
		appliedPorts:   map[string][]plugin.PortMapping{},
		writtenFiles:   map[string][]byte{},
		seenHostEnv:    map[string]string{},
	}
}

func (f *fakeMSBClient) EnsureInstalled(context.Context) error               { return nil }
func (f *fakeMSBClient) Doctor(context.Context) (string, error)              { return "doctor ok\n", nil }
func (f *fakeMSBClient) Shell(context.Context, string) error                 { return nil }
func (f *fakeMSBClient) StartScript(context.Context, string) (string, error) { return "", nil }

func (f *fakeMSBClient) Lookup(_ context.Context, name string) (microsandbox.SandboxInfo, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sb, ok := f.sandboxes[name]
	return sb, ok, nil
}

func (f *fakeMSBClient) List(_ context.Context) ([]microsandbox.SandboxInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]microsandbox.SandboxInfo, 0, len(f.sandboxes))
	for _, sb := range f.sandboxes {
		out = append(out, sb)
	}
	return out, nil
}

func (f *fakeMSBClient) Create(_ context.Context, spec microsandbox.SandboxSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createdSpecs = append(f.createdSpecs, spec)
	f.sandboxes[spec.Name] = microsandbox.SandboxInfo{Name: spec.Name, Status: "running"}
	f.workspaceOwned[spec.Name] = spec.SealedWorkspace
	f.persistedEnv[spec.Name] = map[string]string{}
	for _, b := range spec.Bindings {
		ph := b.Placeholder
		if ph == "" {
			ph = microsandbox.PlaceholderFor(b.GuestEnv)
		}
		f.persistedEnv[spec.Name][b.GuestEnv] = ph
		f.seenHostEnv[b.HostEnv] = os.Getenv(b.HostEnv)
	}
	return nil
}

func (f *fakeMSBClient) Start(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	sb := f.sandboxes[name]
	sb.Name = name
	sb.Status = "running"
	f.sandboxes[name] = sb
	return nil
}

func (f *fakeMSBClient) ModifyNextStart(_ context.Context, name string, env map[string]string, envRemove []string, bindings []microsandbox.SecretBindingSpec, secretsRemove []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range bindings {
		f.seenHostEnv[b.HostEnv] = os.Getenv(b.HostEnv)
	}
	f.modifiedCalls = append(f.modifiedCalls, modifyCall{
		name:          name,
		env:           env,
		envRemove:     envRemove,
		bindings:      bindings,
		secretsRemove: secretsRemove,
	})
	return nil
}

func (f *fakeMSBClient) RotateSecretsLive(_ context.Context, _ string, bindings []microsandbox.SecretBindingSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range bindings {
		f.seenHostEnv[b.HostEnv] = os.Getenv(b.HostEnv)
	}
	f.rotatedBindings = append(f.rotatedBindings, bindings)
	return f.rotateErr
}

func (f *fakeMSBClient) RemoveSecrets(_ context.Context, name string, guestEnvs []string, live bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removedSecrets = append(f.removedSecrets, removeSecretCall{name: name, guestEnvs: append([]string(nil), guestEnvs...), live: live})
	return nil
}

func (f *fakeMSBClient) AppliedPortMappings(_ context.Context, name string) ([]plugin.PortMapping, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ports, ok := f.appliedPorts[name]
	if !ok {
		return nil, errors.New("instance inconnue")
	}
	return append([]plugin.PortMapping(nil), ports...), nil
}

func (f *fakeMSBClient) WorkspaceMount(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.workspaceMount[name], nil
}

func (f *fakeMSBClient) WorkspaceOwned(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.workspaceOwned[name], nil
}

func (f *fakeMSBClient) ServerPortForwarded(_ context.Context, name string, _ uint16) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.serverPortFwd[name], nil
}

func (f *fakeMSBClient) Env(_ context.Context, name string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	env, ok := f.persistedEnv[name]
	if !ok {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = v
	}
	return out, nil
}

func (f *fakeMSBClient) Exec(_ context.Context, name, command string) (plugin.ExecResult, error) {
	f.mu.Lock()
	h := f.execHandler
	f.mu.Unlock()
	if h != nil {
		return h(name, command)
	}
	return plugin.ExecResult{ExitCode: 0}, nil
}

func (f *fakeMSBClient) ExecStdin(ctx context.Context, name, command string, _ []byte) (plugin.ExecResult, error) {
	return f.Exec(ctx, name, command)
}

func (f *fakeMSBClient) WriteFile(_ context.Context, name, guestPath string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writtenFiles[name+":"+guestPath] = append([]byte(nil), data...)
	return nil
}

func (f *fakeMSBClient) AttachInteractive(_ context.Context, name, cmd string, args []string, cwd string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attachedCalls = append(f.attachedCalls, attachCall{name: name, cmd: cmd, args: append([]string(nil), args...), cwd: cwd})
	return 0, nil
}

func (f *fakeMSBClient) ExecStream(_ context.Context, name, cmd string, args []string, cwd string) (plugin.BidirectionalStream, error) {
	if f.streamFactory != nil {
		return f.streamFactory(name, cmd, args, cwd)
	}
	return nil, errors.New("stream non configuré")
}

func (f *fakeMSBClient) Stop(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	sb := f.sandboxes[name]
	sb.Name = name
	sb.Status = "stopped"
	f.sandboxes[name] = sb
	return nil
}

func (f *fakeMSBClient) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sandboxes, name)
	f.removedNames = append(f.removedNames, name)
	return nil
}

func TestPluginMetadataCapabilitiesLoopbackAndConfigValidation(t *testing.T) {
	t.Parallel()

	p := microsandbox.New(microsandbox.WithCheckInstalled(func(context.Context) (bool, string) { return true, "" }))
	meta := p.Meta()
	if meta.ID != "microsandbox" || !meta.SupportsPlatform("linux") || !meta.SupportsPlatform("darwin") || !meta.SupportsPlatform("windows") {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	caps := p.Capabilities()
	if caps.WorkspaceMode != plugin.WorkspaceSealed || caps.SecretTransport != plugin.SecretTransportProxy ||
		!caps.SupportsBackendMode || !caps.SupportsNonTTYStream || !caps.SupportsHostLoopback ||
		!caps.SupportsPortForward || !caps.SupportsEgressPolicy || !caps.SupportsBrowserImage || !caps.SupportsReconcile {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	url, err := p.GuestLoopbackURL(11434)
	if err != nil || url != "http://host.microsandbox.internal:11434/v1" {
		t.Fatalf("GuestLoopbackURL(11434) = (%q, %v)", url, err)
	}
	if _, err := p.GuestLoopbackURL(0); err == nil {
		t.Fatal("expected error for port 0")
	}
	if _, err := p.GuestLoopbackURL(70000); err == nil {
		t.Fatal("expected error for port 70000")
	}

	// Config validation failures.
	badConfigs := []string{
		`{"unknown":true}`,
		`{"cpus":0}`,
		`{"cpus":256}`,
		`{"memoryMB":0}`,
		`{"guestImage":"ghcr.io/etalab-ia/codebox-guest:latest"}`,
		`{"dnsNameservers":["not-an-ip"]}`,
		`{"ports":[{"host":4096,"guest":3000}]}`,
	}
	for _, raw := range badConfigs {
		if _, err := p.Open(plugin.RuntimeOpenSpec{InstanceName: "proj", RuntimeConfig: json.RawMessage(raw)}); err == nil {
			t.Errorf("expected config error for %s", raw)
		}
	}
}

func TestBuildNetworkConfigAndPersistedParsers(t *testing.T) {
	t.Parallel()

	strict := microsandbox.BuildNetworkConfig(plugin.NetworkModeStrict, []plugin.EgressDestination{
		{Host: "api.example.com", Port: "443"},
		{Host: "127.0.0.1", Port: "8080"}, // non-public IP rejected
		{Host: "*", Port: "443"},          // wildcard rejected
		{Host: "private", Port: "443"},    // reserved group rejected
	}, 11434, []string{"1.1.1.1"})
	if strict.DefaultEgress != msb.PolicyActionDeny {
		t.Fatalf("strict DefaultEgress = %v, want Deny", strict.DefaultEgress)
	}
	if strict.TLS == nil {
		t.Fatal("expected transparent TLS enabled for hostname allowlist")
	}
	if strict.DNS == nil || !reflect.DeepEqual(strict.DNS.Nameservers, []string{"1.1.1.1"}) {
		t.Fatalf("unexpected DNS config: %+v", strict.DNS)
	}
	// Rules: AllowDNS + api.example.com:443 + host:11434.
	if len(strict.Rules) != 3 {
		t.Fatalf("expected 3 rules (DNS + api.example.com + host:11434), got %d: %+v", len(strict.Rules), strict.Rules)
	}

	// Persisted ConfigJSON parsers fail closed on non-local (redacted) envelopes and host mounts.
	if _, err := microsandbox.UnwrapPersistedConfigSpec(`{"kind":"remote","spec":{}}`); err == nil {
		t.Fatal("expected fail-closed error for remote config inspection envelope")
	}
	localOwned := `{"kind":"local","spec":{"mounts":[{"type":"Owned","guest":"/workspace"}],"network":{"ports":[{"host_port":3000,"guest_port":3000}]},"env":[{"key":"OPENAI_COMPATIBLE_API_KEY","value":"$MSB_OPENAI_COMPATIBLE_API_KEY"}]}}`
	if owned, err := microsandbox.ParseOwnedWorkspace(localOwned, "/workspace"); err != nil || !owned {
		t.Fatalf("ParseOwnedWorkspace(owned) = (%v, %v)", owned, err)
	}
	localBind := `{"kind":"local","spec":{"mounts":[{"bind":"/Users/alice/repo","guest":"/workspace"}]}}`
	if owned, err := microsandbox.ParseOwnedWorkspace(localBind, "/workspace"); err != nil || owned {
		t.Fatalf("ParseOwnedWorkspace(bind) = (%v, %v), want false", owned, err)
	}
	if mnt, err := microsandbox.ParseWorkspaceMount(localBind, "/workspace"); err != nil || mnt != "/Users/alice/repo" {
		t.Fatalf("ParseWorkspaceMount(bind) = (%q, %v)", mnt, err)
	}
	ports, err := microsandbox.ParseAppliedPortMappings(localOwned)
	if err != nil || !reflect.DeepEqual(ports, []plugin.PortMapping{{Host: 3000, Guest: 3000}}) {
		t.Fatalf("ParseAppliedPortMappings = (%+v, %v)", ports, err)
	}
}

func TestStartRotatesSecretsFromBootstrapSentinelAndCleansUpOnRotationFailure(t *testing.T) {
	t.Parallel()

	secretVal := "sk-proxy-only-secret-xyz"
	client := newFakeMSBClient()
	stateDir := t.TempDir()

	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)

	spec := plugin.RuntimeOpenSpec{
		InstanceName: "proj-msb",
		StateDir:     stateDir,
		Isolation:    plugin.IsolationFull,
		NetworkMode:  plugin.NetworkModeStrict,
		AgentID:      "opencode",
		AgentSpec: plugin.AgentGuestSpec{
			BootEnv:        map[string]string{"OPENCODE_CONFIG_CONTENT": "{}"},
			PrepScript:     "#!/bin/sh\necho prep\n",
			ReadinessProbe: "true",
			GuestLogPath:   "/var/log/opencode.log",
			ConfigDigest:   "digest-1",
		},
		ResolvedBindings: []plugin.ResolvedSecretBinding{{
			Binding: plugin.SecretBinding{
				Kind:       "openai-compatible",
				GuestEnv:   "OPENAI_COMPATIBLE_API_KEY",
				AllowHosts: []string{"api.example.com"},
				Provider:   true,
			},
			Value:     secretVal,
			Source:    "store",
			Store:     "keychain",
			Reference: "openai-compatible:api.example.com",
		}},
	}

	inst, err := p.Open(spec)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := inst.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if len(client.createdSpecs) != 1 || !client.createdSpecs[0].SealedWorkspace {
		t.Fatalf("expected sealed Create spec, got %+v", client.createdSpecs)
	}
	// Secret must NEVER appear in guest Env, only transiently via CODEBOX_HOST_* during RotateSecretsLive.
	if _, leaked := client.createdSpecs[0].Env["OPENAI_COMPATIBLE_API_KEY"]; leaked {
		t.Fatal("API key leaked into guest Env")
	}
	if client.seenHostEnv["CODEBOX_HOST_OPENAI_COMPATIBLE_API_KEY"] != secretVal {
		t.Fatalf("expected host transport env during RotateSecretsLive, got %q", client.seenHostEnv["CODEBOX_HOST_OPENAI_COMPATIBLE_API_KEY"])
	}
	// After Start returns, transient host transport env must be cleaned up!
	if got := os.Getenv("CODEBOX_HOST_OPENAI_COMPATIBLE_API_KEY"); got != "" {
		t.Fatalf("transient host secret env leaked after Start: %q", got)
	}
	if len(client.rotatedBindings) != 1 {
		t.Fatalf("expected 1 RotateSecretsLive call, got %d", len(client.rotatedBindings))
	}

	// Verify rotation failure deletes the incomplete sandbox instead of leaving a sentinel-bound VM.
	failClient := newFakeMSBClient()
	failClient.rotateErr = errors.New("proxy rotation boom")
	failPlugin := microsandbox.New(
		microsandbox.WithClient(failClient),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)
	failInst, err := failPlugin.Open(spec)
	if err != nil {
		t.Fatalf("Open(fail): %v", err)
	}
	if err := failInst.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "supprimée") {
		t.Fatalf("expected cleanup refusal on RotateSecretsLive failure, got %v", err)
	}
	if !reflect.DeepEqual(failClient.removedNames, []string{"proj-msb"}) {
		t.Fatalf("expected incomplete sandbox removed, removedNames=%v", failClient.removedNames)
	}
}

func TestExistingSandboxGuardsFailClosedOnBindMountPlaintextKeyAndFullPortForward(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// 1. Unsealed bind-mounted workspace -> refused.
	c1 := newFakeMSBClient()
	c1.sandboxes["proj-1"] = microsandbox.SandboxInfo{Name: "proj-1", Status: "stopped"}
	c1.workspaceMount["proj-1"] = "/home/user/repo"
	c1.workspaceOwned["proj-1"] = false
	p1 := microsandbox.New(microsandbox.WithClient(c1), microsandbox.WithOutput(io.Discard, io.Discard))
	i1, _ := p1.Open(plugin.RuntimeOpenSpec{InstanceName: "proj-1", StateDir: t.TempDir()})
	if err := i1.Start(ctx); err == nil || !strings.Contains(err.Error(), "/home/user/repo") {
		t.Fatalf("expected bind mount refusal, got %v", err)
	}

	// 2. Legacy plaintext key in guest env (even one starting with "$MSB_") -> refused!
	c2 := newFakeMSBClient()
	c2.sandboxes["proj-2"] = microsandbox.SandboxInfo{Name: "proj-2", Status: "stopped"}
	c2.workspaceOwned["proj-2"] = true
	c2.persistedEnv["proj-2"] = map[string]string{"ALBERT_API_KEY": "$MSB_FAKE_REAL_SECRET"}
	p2 := microsandbox.New(microsandbox.WithClient(c2), microsandbox.WithOutput(io.Discard, io.Discard))
	i2, _ := p2.Open(plugin.RuntimeOpenSpec{InstanceName: "proj-2", StateDir: t.TempDir()})
	if err := i2.Start(ctx); err == nil || !strings.Contains(err.Error(), "ALBERT_API_KEY") {
		t.Fatalf("expected legacy raw key refusal, got %v", err)
	}

	// 3. Full mode with backend port still forwarded -> *plugin.ErrRecreateNeeded.
	c3 := newFakeMSBClient()
	c3.sandboxes["proj-3"] = microsandbox.SandboxInfo{Name: "proj-3", Status: "running"}
	c3.workspaceOwned["proj-3"] = true
	c3.serverPortFwd["proj-3"] = true
	p3 := microsandbox.New(microsandbox.WithClient(c3), microsandbox.WithOutput(io.Discard, io.Discard))
	i3, _ := p3.Open(plugin.RuntimeOpenSpec{InstanceName: "proj-3", StateDir: t.TempDir(), Isolation: plugin.IsolationFull})
	var recreateErr *plugin.ErrRecreateNeeded
	if err := i3.Start(ctx); !errors.As(err, &recreateErr) {
		t.Fatalf("expected *plugin.ErrRecreateNeeded, got %v", err)
	}
}

func TestReconcileCreateNoOpConfigRefreshAndCreationFixedRefusal(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client := newFakeMSBClient()
	stateDir := t.TempDir()
	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)

	baseSpec := plugin.RuntimeOpenSpec{
		InstanceName: "proj-rec",
		StateDir:     stateDir,
		Isolation:    plugin.IsolationFull,
		NetworkMode:  plugin.NetworkModeStrict,
		AgentID:      "opencode",
		AgentSpec: plugin.AgentGuestSpec{
			BootEnv:        map[string]string{"OPENCODE_CONFIG_CONTENT": `{"v":1}`},
			PrepScript:     "#!/bin/sh\necho ok\n",
			ReadinessProbe: "true",
			ConfigDigest:   "cfg-v1",
		},
	}

	// 1. Missing instance -> Reconcile creates it.
	inst1, err := p.Open(baseSpec)
	if err != nil {
		t.Fatalf("Open(1): %v", err)
	}
	rec1 := inst1.(plugin.Reconciler)
	if err := rec1.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(create): %v", err)
	}
	if len(client.createdSpecs) != 1 {
		t.Fatalf("expected 1 create, got %d", len(client.createdSpecs))
	}

	// 2. Identical desired state -> strict no-op (no ModifyNextStart, no Create).
	if err := rec1.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(noop): %v", err)
	}
	if len(client.modifiedCalls) != 0 || len(client.createdSpecs) != 1 {
		t.Fatalf("expected strict no-op, modified=%d created=%d", len(client.modifiedCalls), len(client.createdSpecs))
	}

	// 3. Config digest changed -> non-destructive ModifyNextStart + restart (no Create/Remove).
	specV2 := baseSpec
	specV2.AgentSpec.ConfigDigest = "cfg-v2"
	inst2, _ := p.Open(specV2)
	if err := inst2.(plugin.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(refresh): %v", err)
	}
	if len(client.modifiedCalls) != 1 || len(client.createdSpecs) != 1 || len(client.removedNames) != 0 {
		t.Fatalf("expected non-destructive refresh, modified=%d created=%d removed=%d", len(client.modifiedCalls), len(client.createdSpecs), len(client.removedNames))
	}

	// 4. Creation-fixed attribute changed (CPUs 2 -> 4) -> *plugin.ErrRecreateNeeded, zero destruction.
	specV3 := specV2
	specV3.RuntimeConfig = json.RawMessage(`{"cpus":4}`)
	inst3, _ := p.Open(specV3)
	var recreateErr *plugin.ErrRecreateNeeded
	if err := inst3.(plugin.Reconciler).Reconcile(ctx); !errors.As(err, &recreateErr) {
		t.Fatalf("expected *plugin.ErrRecreateNeeded for CPU change, got %v", err)
	}
	if len(client.removedNames) != 0 {
		t.Fatalf("Reconcile must never auto-delete, removed=%v", client.removedNames)
	}
}

func TestRevokeCredentialDryRunLiveStoppedAndStoreScoping(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stateDir := t.TempDir()
	client := newFakeMSBClient()
	client.sandboxes["sb-live"] = microsandbox.SandboxInfo{Name: "sb-live", Status: "running"}
	client.sandboxes["sb-stopped"] = microsandbox.SandboxInfo{Name: "sb-stopped", Status: "stopped"}
	client.sandboxes["sb-other-store"] = microsandbox.SandboxInfo{Name: "sb-other-store", Status: "running"}
	client.sandboxes["sb-untracked"] = microsandbox.SandboxInfo{Name: "sb-untracked", Status: "running"}

	writeState := func(name string, recs []rtutil.BoundCredentialRecord) {
		t.Helper()
		st := rtutil.InstanceState{Instance: name, RuntimeID: microsandbox.PluginID, BoundRecords: recs}
		if err := rtutil.WriteInstanceState(rtutil.InstanceStatePath(stateDir, name), st); err != nil {
			t.Fatal(err)
		}
	}
	writeState("sb-live", []rtutil.BoundCredentialRecord{
		{Entry: "github", Store: "keychain", Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
		{Entry: "github", Store: "keychain", Kind: "github", GuestEnv: "GITHUB_TOKEN"},
	})
	writeState("sb-stopped", []rtutil.BoundCredentialRecord{
		{Entry: "github", Store: "keychain", Kind: "github", GuestEnv: "GITHUB_TOKEN"},
	})
	writeState("sb-other-store", []rtutil.BoundCredentialRecord{
		{Entry: "github", Store: "file", Kind: "github", GuestEnv: "GITHUB_TOKEN"},
	})

	p := microsandbox.New(microsandbox.WithClient(client), microsandbox.WithOutput(io.Discard, io.Discard))

	// DryRun must report everything WITHOUT mutating any sandbox.
	dryRes, err := p.RevokeCredential(ctx, plugin.RevokeRequest{
		Entry:     "github",
		Store:     "keychain",
		StateDir:  stateDir,
		GuestEnvs: []string{"GITHUB_TOKEN"},
		DryRun:    true,
	})
	if err != nil {
		t.Fatalf("RevokeCredential(DryRun): %v", err)
	}
	if len(client.removedSecrets) != 0 {
		t.Fatalf("DryRun must not mutate sandboxes, got %+v", client.removedSecrets)
	}
	if !reflect.DeepEqual(dryRes.RevokedEnvs, []string{"GITHUB_TOKEN", "OPENAI_COMPATIBLE_API_KEY"}) {
		t.Fatalf("DryRun RevokedEnvs = %v", dryRes.RevokedEnvs)
	}
	if !reflect.DeepEqual(dryRes.SkippedEnv, []string{"sb-other-store"}) {
		t.Fatalf("DryRun SkippedEnv = %v", dryRes.SkippedEnv)
	}
	if !reflect.DeepEqual(dryRes.Pending, []string{"sb-untracked"}) {
		t.Fatalf("DryRun Pending = %v", dryRes.Pending)
	}

	// Real revoke applies live NoRestart to running instances and NextStart to stopped ones.
	liveRes, err := p.RevokeCredential(ctx, plugin.RevokeRequest{
		Entry:     "github",
		Store:     "keychain",
		StateDir:  stateDir,
		GuestEnvs: []string{"GITHUB_TOKEN"},
		DryRun:    false,
	})
	if err != nil {
		t.Fatalf("RevokeCredential(live): %v", err)
	}
	if !liveRes.PlaceholderDangles {
		t.Fatal("expected PlaceholderDangles=true after live revocation")
	}
	if !reflect.DeepEqual(liveRes.LiveRevoked, []string{"sb-live", "sb-untracked"}) {
		t.Fatalf("LiveRevoked = %v", liveRes.LiveRevoked)
	}
	if !reflect.DeepEqual(liveRes.StoppedCleared, []string{"sb-stopped"}) {
		t.Fatalf("StoppedCleared = %v", liveRes.StoppedCleared)
	}
	if len(client.removedSecrets) != 3 {
		t.Fatalf("expected 3 RemoveSecrets calls, got %+v", client.removedSecrets)
	}
}

func TestSessionImplementsStreamExecutorAndWritesFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client := newFakeMSBClient()
	client.sandboxes["proj-sess"] = microsandbox.SandboxInfo{Name: "proj-sess", Status: "running"}
	p := microsandbox.New(microsandbox.WithClient(client), microsandbox.WithOutput(io.Discard, io.Discard))
	inst, err := p.Open(plugin.RuntimeOpenSpec{InstanceName: "proj-sess", StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}

	sess, err := inst.Session(ctx)
	if err != nil {
		t.Fatalf("Session(): %v", err)
	}
	if sess.WorkspacePath() != "/workspace" {
		t.Fatalf("WorkspacePath() = %q, want /workspace", sess.WorkspacePath())
	}
	if _, ok := sess.(plugin.StreamExecutor); !ok {
		t.Fatal("microsandbox GuestSession must implement StreamExecutor")
	}
	if err := sess.WriteBytes(ctx, []byte("payload"), "/tmp/a.txt", 0o600); err != nil {
		t.Fatalf("WriteBytes(): %v", err)
	}
	if string(client.writtenFiles["proj-sess:/tmp/a.txt"]) != "payload" {
		t.Fatalf("unexpected written file: %q", client.writtenFiles["proj-sess:/tmp/a.txt"])
	}
	if err := sess.ExecInteractive(ctx, "/workspace", nil, "opencode", "--standalone"); err != nil {
		t.Fatalf("ExecInteractive(): %v", err)
	}
	if len(client.attachedCalls) != 1 || client.attachedCalls[0].cmd != "opencode" {
		t.Fatalf("unexpected attached calls: %+v", client.attachedCalls)
	}
}

func TestReconcileRevokesDroppedBindingsBeforeErrRecreateNeededAndResumesInterruptedJournal(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client := newFakeMSBClient()
	stateDir := t.TempDir()
	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)

	// Start with both provider + optional GitHub binding.
	initial := plugin.RuntimeOpenSpec{
		InstanceName: "proj-revoke-rec",
		StateDir:     stateDir,
		Isolation:    plugin.IsolationFull,
		NetworkMode:  plugin.NetworkModeStrict,
		AgentID:      "opencode",
		AgentSpec: plugin.AgentGuestSpec{
			PrepScript:     "#!/bin/sh\necho ok\n",
			ReadinessProbe: "true",
			ConfigDigest:   "d1",
		},
		ResolvedBindings: []plugin.ResolvedSecretBinding{
			{
				Binding:   plugin.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", AllowHosts: []string{"api.example.com"}, Provider: true},
				Value:     "sk-1",
				Source:    "store",
				Store:     "keychain",
				Reference: "openai-compatible:api.example.com",
			},
			{
				Binding:   plugin.SecretBinding{Kind: "github", GuestEnv: "GITHUB_TOKEN", AllowHosts: []string{"github.com"}, Optional: true},
				Value:     "ghp-1",
				Source:    "store",
				Store:     "keychain",
				Reference: "github",
			},
		},
	}
	inst1, err := p.Open(initial)
	if err != nil {
		t.Fatalf("Open(1): %v", err)
	}
	if err := inst1.(plugin.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(create): %v", err)
	}

	// Withdraw GITHUB_TOKEN AND change CPUs (creation-fixed) simultaneously.
	// Reconcile must live-revoke GITHUB_TOKEN BEFORE returning ErrRecreateNeeded!
	dropped := initial
	dropped.RuntimeConfig = json.RawMessage(`{"cpus":4}`)
	dropped.ResolvedBindings = initial.ResolvedBindings[:1]
	inst2, err := p.Open(dropped)
	if err != nil {
		t.Fatalf("Open(2): %v", err)
	}
	var recErr *plugin.ErrRecreateNeeded
	if err := inst2.(plugin.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) {
		t.Fatalf("expected *plugin.ErrRecreateNeeded, got %v", err)
	}
	if len(client.removedSecrets) != 1 || !client.removedSecrets[0].live || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, []string{"GITHUB_TOKEN"}) {
		t.Fatalf("expected GITHUB_TOKEN live-revoked before ErrRecreateNeeded, got %+v", client.removedSecrets)
	}

	// Interrupted journal resume: simulate a config update that succeeds at
	// OpRefreshCredentials and fails at OpRestartVM's start script launch.
	statePath := rtutil.InstanceStatePath(stateDir, "proj-revoke-rec")
	resumeSpec := initial
	resumeSpec.ResolvedBindings = initial.ResolvedBindings[:1]
	resumeSpec.AgentSpec.ConfigDigest = "d-journal"
	instResume, err := p.Open(resumeSpec)
	if err != nil {
		t.Fatalf("Open(resume): %v", err)
	}
	var relaunched bool
	client.execHandler = func(_, cmd string) (plugin.ExecResult, error) {
		if strings.Contains(cmd, "nohup sh /.msb/scripts/start") {
			return plugin.ExecResult{ExitCode: 1, Stderr: "transient fail"}, nil
		}
		return plugin.ExecResult{ExitCode: 0}, nil
	}
	if err := instResume.(plugin.Reconciler).Reconcile(ctx); err == nil {
		t.Fatal("expected first reconcile to fail at relaunch step")
	}
	afterFail, err := rtutil.ReadInstanceState(statePath)
	if err != nil || len(afterFail.Pending) == 0 {
		t.Fatalf("expected non-empty Pending journal after interruption, got %+v", afterFail)
	}

	// Retry: must resume from the failed step without re-running completed OpRefreshCredentials!
	modCountBefore := len(client.modifiedCalls)
	client.execHandler = func(_, cmd string) (plugin.ExecResult, error) {
		if strings.Contains(cmd, "nohup sh /.msb/scripts/start") {
			relaunched = true
		}
		return plugin.ExecResult{ExitCode: 0}, nil
	}
	if err := instResume.(plugin.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(resume): %v", err)
	}
	if !relaunched {
		t.Fatal("expected resumed reconcile to execute start script")
	}
	if len(client.modifiedCalls) != modCountBefore {
		t.Fatalf("resumed reconcile should not replay completed OpRefreshCredentials (before=%d after=%d)", modCountBefore, len(client.modifiedCalls))
	}
	afterResume, err := rtutil.ReadInstanceState(statePath)
	if err != nil || len(afterResume.Pending) != 0 {
		t.Fatalf("expected Pending cleared after resume, got %+v", afterResume)
	}
}

func TestWaitReadyRelaunchesIdleGuestUntilReady(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client := newFakeMSBClient()
	client.sandboxes["proj-wait"] = microsandbox.SandboxInfo{Name: "proj-wait", Status: "running"}

	probes := 0
	relaunches := 0
	client.execHandler = func(_, cmd string) (plugin.ExecResult, error) {
		if strings.Contains(cmd, "nohup sh /.msb/scripts/start") {
			relaunches++
			return plugin.ExecResult{ExitCode: 0}, nil
		}
		probes++
		switch probes {
		case 1:
			return plugin.ExecResult{ExitCode: 3}, nil // idle -> triggers relaunch
		case 2:
			return plugin.ExecResult{ExitCode: 2, Stderr: "100:1700000001"}, nil // making progress
		default:
			return plugin.ExecResult{ExitCode: 0}, nil // ready
		}
	}

	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, 2*time.Second, 2),
	)
	inst, err := p.Open(plugin.RuntimeOpenSpec{
		InstanceName: "proj-wait",
		StateDir:     t.TempDir(),
		Isolation:    plugin.IsolationFull,
		StartTimeout: time.Second,
		AgentSpec:    plugin.AgentGuestSpec{ReadinessProbe: "test -f /ready"},
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := inst.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady(): %v", err)
	}
	if relaunches != 1 || probes < 3 {
		t.Fatalf("expected 1 relaunch and >=3 probes, got relaunches=%d probes=%d", relaunches, probes)
	}
}
