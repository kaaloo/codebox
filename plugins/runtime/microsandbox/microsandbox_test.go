package microsandbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/rtutil"
	"github.com/etalab-ia/codebox/plugins/runtime/microsandbox"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

type fakeMSBClient struct {
	mu sync.Mutex

	sandboxes           map[string]microsandbox.SandboxInfo
	unlabelled          map[string]microsandbox.SandboxInfo
	workspaceMount      map[string]string
	workspaceOwned      map[string]bool
	serverPortFwd       map[string]bool
	startScripts        map[string]string
	startScriptErr      map[string]error
	persistedEnv        map[string]map[string]string
	persistedSecrets    map[string][]string
	persistedSecretRefs map[string][]plugins.PersistedSecretRef
	persistedSecretsErr map[string]error
	appliedPorts        map[string][]plugins.PortMapping
	writtenFiles        map[string][]byte
	createdSpecs        []microsandbox.SandboxSpec
	rotatedBindings     [][]microsandbox.SecretBindingSpec
	modifiedCalls       []modifyCall
	removedSecrets      []removeSecretCall
	removedNames        []string
	attachedCalls       []attachCall
	lookupCalls         int
	startCalls          int
	stopCalls           int
	execHandler         func(name, cmd string) (plugins.ExecResult, error)
	execStdinHandler    func(name, cmd string, stdin []byte) (plugins.ExecResult, error)
	onModify            func(name string)
	rotateErr           error
	modifyErr           error
	stopErr             error
	lookupErr           error
	listErr             error
	seenHostEnv         map[string]string
	streamFactory       func(name, cmd string, args []string, cwd string) (plugins.BidirectionalStream, error)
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
		sandboxes:           map[string]microsandbox.SandboxInfo{},
		unlabelled:          map[string]microsandbox.SandboxInfo{},
		workspaceMount:      map[string]string{},
		workspaceOwned:      map[string]bool{},
		serverPortFwd:       map[string]bool{},
		startScripts:        map[string]string{},
		startScriptErr:      map[string]error{},
		persistedEnv:        map[string]map[string]string{},
		persistedSecrets:    map[string][]string{},
		persistedSecretRefs: map[string][]plugins.PersistedSecretRef{},
		persistedSecretsErr: map[string]error{},
		appliedPorts:        map[string][]plugins.PortMapping{},
		writtenFiles:        map[string][]byte{},
		seenHostEnv:         map[string]string{},
	}
}

func (f *fakeMSBClient) EnsureInstalled(context.Context) error  { return nil }
func (f *fakeMSBClient) Doctor(context.Context) (string, error) { return "doctor ok\n", nil }
func (f *fakeMSBClient) Shell(context.Context, string) error    { return nil }
func (f *fakeMSBClient) StartScript(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.startScriptErr[name]; err != nil {
		return "", err
	}
	return f.startScripts[name], nil
}

func (f *fakeMSBClient) Lookup(_ context.Context, name string) (microsandbox.SandboxInfo, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookupCalls++
	if f.lookupErr != nil {
		return microsandbox.SandboxInfo{}, false, f.lookupErr
	}
	if sb, ok := f.sandboxes[name]; ok {
		return sb, true, nil
	}
	sb, ok := f.unlabelled[name]
	return sb, ok, nil
}

func (f *fakeMSBClient) List(_ context.Context) ([]microsandbox.SandboxInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]microsandbox.SandboxInfo, 0, len(f.sandboxes))
	for _, sb := range f.sandboxes {
		out = append(out, sb)
	}
	return out, nil
}

func (f *fakeMSBClient) Create(_ context.Context, spec microsandbox.SandboxSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.sandboxes[spec.Name]; exists {
		return errors.New("sandbox already exists")
	}
	f.createdSpecs = append(f.createdSpecs, spec)
	f.sandboxes[spec.Name] = microsandbox.SandboxInfo{Name: spec.Name, Status: "running"}
	f.workspaceOwned[spec.Name] = spec.SealedWorkspace
	f.startScripts[spec.Name] = spec.StartScript
	ports := []plugins.PortMapping{}
	if spec.Isolation == plugins.IsolationBackend {
		bp := rtutil.EffectiveBackendPort(int(spec.BackendPort))
		ports = append(ports, plugins.PortMapping{Host: bp, Guest: bp})
	}
	if spec.PortsConfigured {
		ports = append(ports, spec.Ports...)
	}
	f.appliedPorts[spec.Name] = ports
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
	f.startCalls++
	for _, ref := range f.persistedSecretRefs[name] {
		if ref.HostEnv != "" {
			if val, ok := os.LookupEnv(ref.HostEnv); ok {
				f.seenHostEnv[ref.HostEnv] = val
			}
		}
	}
	sb := f.sandboxes[name]
	sb.Name = name
	sb.Status = "running"
	f.sandboxes[name] = sb
	return nil
}

func (f *fakeMSBClient) ModifyNextStart(_ context.Context, name string, env map[string]string, envRemove []string, bindings []microsandbox.SecretBindingSpec, secretsRemove []string) error {
	f.mu.Lock()
	onModify := f.onModify
	if f.modifyErr != nil {
		err := f.modifyErr
		f.mu.Unlock()
		return err
	}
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
	f.mu.Unlock()
	if onModify != nil {
		onModify(name)
	}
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

func (f *fakeMSBClient) AppliedPortMappings(_ context.Context, name string) ([]plugins.PortMapping, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ports, ok := f.appliedPorts[name]
	if !ok {
		return nil, errors.New("instance inconnue")
	}
	return append([]plugins.PortMapping(nil), ports...), nil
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

func (f *fakeMSBClient) ServerPortForwarded(_ context.Context, name string, backendPort uint16) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fwd, explicit := f.serverPortFwd[name]; explicit {
		return fwd, nil
	}
	bp := rtutil.EffectiveBackendPort(int(backendPort))
	for _, pm := range f.appliedPorts[name] {
		if pm.Host == bp || pm.Guest == bp {
			return true, nil
		}
	}
	return false, nil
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

func (f *fakeMSBClient) PersistedSecretEnvs(_ context.Context, name string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.persistedSecretsErr[name]; err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, k := range f.persistedSecrets[name] {
		add(k)
	}
	for k, v := range f.persistedEnv[name] {
		if strings.HasPrefix(v, "$MSB_") {
			add(k)
		}
	}
	return out, nil
}

func (f *fakeMSBClient) PersistedSecretRefs(_ context.Context, name string) ([]plugins.PersistedSecretRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.persistedSecretsErr[name]; err != nil {
		return nil, err
	}
	return append([]plugins.PersistedSecretRef(nil), f.persistedSecretRefs[name]...), nil
}

func (f *fakeMSBClient) Exec(_ context.Context, name, command string) (plugins.ExecResult, error) {
	f.mu.Lock()
	h := f.execHandler
	f.mu.Unlock()
	if h != nil {
		return h(name, command)
	}
	return plugins.ExecResult{ExitCode: 0}, nil
}

func (f *fakeMSBClient) ExecStdin(ctx context.Context, name, command string, stdin []byte) (plugins.ExecResult, error) {
	f.mu.Lock()
	h := f.execStdinHandler
	f.mu.Unlock()
	if h != nil {
		return h(name, command, stdin)
	}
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

func (f *fakeMSBClient) ExecStream(_ context.Context, name, cmd string, args []string, cwd string) (plugins.BidirectionalStream, error) {
	if f.streamFactory != nil {
		return f.streamFactory(name, cmd, args, cwd)
	}
	return nil, errors.New("stream not configured")
}

func (f *fakeMSBClient) Stop(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls++
	if f.stopErr != nil {
		return f.stopErr
	}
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
	if caps.WorkspaceMode != plugins.WorkspaceSealed || caps.SecretTransport != plugins.SecretTransportProxy ||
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
		if _, err := p.Open(plugins.RuntimeOpenSpec{InstanceName: "proj", RuntimeConfig: json.RawMessage(raw)}); err == nil {
			t.Errorf("expected config error for %s", raw)
		}
	}
}

func TestBuildNetworkConfigAndPersistedParsers(t *testing.T) {
	t.Parallel()

	strict := microsandbox.BuildNetworkConfig(plugins.NetworkModeStrict, []plugins.EgressDestination{
		{Host: "api.example.com", Port: "443"},
		{Host: "127.0.0.1", Port: "8080"}, // non-public IP rejected
		{Host: "*", Port: "443"},          // wildcard rejected
		{Host: "private", Port: "443"},    // reserved group rejected
	}, []int{11434, 1234, 11434}, []string{"1.1.1.1"})
	if strict.DefaultEgress != msb.PolicyActionDeny {
		t.Fatalf("strict DefaultEgress = %v, want Deny", strict.DefaultEgress)
	}
	if strict.TLS == nil {
		t.Fatal("expected transparent TLS enabled for hostname allowlist")
	}
	if strict.DNS == nil || !reflect.DeepEqual(strict.DNS.Nameservers, []string{"1.1.1.1"}) {
		t.Fatalf("unexpected DNS config: %+v", strict.DNS)
	}
	// Rules: AllowDNS + api.example.com:443 + host:1234 + host:11434.
	if len(strict.Rules) != 4 {
		t.Fatalf("expected 4 rules (DNS + api.example.com + host:1234 + host:11434), got %d: %+v", len(strict.Rules), strict.Rules)
	}
	var hostPorts []string
	for _, r := range strict.Rules {
		if r.Destination == string(msb.NetworkProfileHost) {
			hostPorts = append(hostPorts, r.Port)
		}
	}
	if !reflect.DeepEqual(hostPorts, []string{"53", "1234", "11434"}) {
		t.Fatalf("host loopback egress ports = %v, want [53 1234 11434]", hostPorts)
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
	if err != nil || !reflect.DeepEqual(ports, []plugins.PortMapping{{Host: 3000, Guest: 3000}}) {
		t.Fatalf("ParseAppliedPortMappings = (%+v, %v)", ports, err)
	}
}

func TestStartRotatesSecretsFromBootstrapSentinelAndCleansUpOnRotationFailure(t *testing.T) {
	// Serialized: WithHostSecrets mutates process-global CODEBOX_HOST_* env vars.

	secretVal := "sk-proxy-only-secret-xyz"
	client := newFakeMSBClient()
	stateDir := t.TempDir()

	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)

	spec := plugins.RuntimeOpenSpec{
		InstanceName: "proj-msb",
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		NetworkMode:  plugins.NetworkModeStrict,
		AgentID:      "opencode",
		AgentSpec: plugins.AgentGuestSpec{
			BootEnv:        map[string]string{"OPENCODE_CONFIG_CONTENT": "{}"},
			PrepScript:     "#!/bin/sh\necho prep\n",
			ReadinessProbe: "true",
			GuestLogPath:   "/var/log/opencode.log",
			ConfigDigest:   "digest-1",
		},
		ResolvedBindings: []plugins.ResolvedSecretBinding{{
			Binding: plugins.SecretBinding{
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
	if err := failInst.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "removed") {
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
	i1, _ := p1.Open(plugins.RuntimeOpenSpec{InstanceName: "proj-1", StateDir: t.TempDir()})
	if err := i1.Start(ctx); err == nil || !strings.Contains(err.Error(), "/home/user/repo") {
		t.Fatalf("expected bind mount refusal, got %v", err)
	}

	// 2. Legacy plaintext key in guest env (even one starting with "$MSB_") -> refused!
	c2 := newFakeMSBClient()
	c2.sandboxes["proj-2"] = microsandbox.SandboxInfo{Name: "proj-2", Status: "stopped"}
	c2.workspaceOwned["proj-2"] = true
	c2.persistedEnv["proj-2"] = map[string]string{"ALBERT_API_KEY": "$MSB_FAKE_REAL_SECRET"}
	p2 := microsandbox.New(microsandbox.WithClient(c2), microsandbox.WithOutput(io.Discard, io.Discard))
	i2, _ := p2.Open(plugins.RuntimeOpenSpec{InstanceName: "proj-2", StateDir: t.TempDir()})
	if err := i2.Start(ctx); err == nil || !strings.Contains(err.Error(), "ALBERT_API_KEY") {
		t.Fatalf("expected legacy raw key refusal, got %v", err)
	}

	// 3. Full mode with backend port still forwarded -> *plugin.ErrRecreateNeeded.
	c3 := newFakeMSBClient()
	c3.sandboxes["proj-3"] = microsandbox.SandboxInfo{Name: "proj-3", Status: "running"}
	c3.workspaceOwned["proj-3"] = true
	c3.serverPortFwd["proj-3"] = true
	p3 := microsandbox.New(microsandbox.WithClient(c3), microsandbox.WithOutput(io.Discard, io.Discard))
	i3, _ := p3.Open(plugins.RuntimeOpenSpec{InstanceName: "proj-3", StateDir: t.TempDir(), Isolation: plugins.IsolationFull})
	var recreateErr *plugins.ErrRecreateNeeded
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

	baseSpec := plugins.RuntimeOpenSpec{
		InstanceName: "proj-rec",
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		NetworkMode:  plugins.NetworkModeStrict,
		AgentID:      "opencode",
		AgentSpec: plugins.AgentGuestSpec{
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
	rec1 := inst1.(plugins.Reconciler)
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
	if err := inst2.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(refresh): %v", err)
	}
	if len(client.modifiedCalls) != 1 || len(client.createdSpecs) != 1 || len(client.removedNames) != 0 {
		t.Fatalf("expected non-destructive refresh, modified=%d created=%d removed=%d", len(client.modifiedCalls), len(client.createdSpecs), len(client.removedNames))
	}

	// 4. Creation-fixed attribute changed (CPUs 2 -> 4) -> *plugin.ErrRecreateNeeded, zero destruction.
	specV3 := specV2
	specV3.RuntimeConfig = json.RawMessage(`{"cpus":4}`)
	inst3, _ := p.Open(specV3)
	var recreateErr *plugins.ErrRecreateNeeded
	if err := inst3.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recreateErr) {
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
		if err := rtutil.WriteInstanceState(rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, name), st); err != nil {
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
	dryRes, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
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
	liveRes, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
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
	inst, err := p.Open(plugins.RuntimeOpenSpec{InstanceName: "proj-sess", StateDir: t.TempDir()})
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
	if _, ok := sess.(plugins.StreamExecutor); !ok {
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
	// Serialized: WithHostSecrets mutates process-global CODEBOX_HOST_* env vars.

	ctx := context.Background()
	client := newFakeMSBClient()
	stateDir := t.TempDir()
	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)

	// Start with both provider + optional GitHub binding.
	initial := plugins.RuntimeOpenSpec{
		InstanceName: "proj-revoke-rec",
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		NetworkMode:  plugins.NetworkModeStrict,
		AgentID:      "opencode",
		AgentSpec: plugins.AgentGuestSpec{
			PrepScript:     "#!/bin/sh\necho ok\n",
			ReadinessProbe: "true",
			ConfigDigest:   "d1",
		},
		ResolvedBindings: []plugins.ResolvedSecretBinding{
			{
				Binding:   plugins.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", AllowHosts: []string{"api.example.com"}, Provider: true},
				Value:     "sk-1",
				Source:    "store",
				Store:     "keychain",
				Reference: "openai-compatible:api.example.com",
			},
			{
				Binding:   plugins.SecretBinding{Kind: "github", GuestEnv: "GITHUB_TOKEN", AllowHosts: []string{"github.com"}, Optional: true},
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
	if err := inst1.(plugins.Reconciler).Reconcile(ctx); err != nil {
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
	var recErr *plugins.ErrRecreateNeeded
	if err := inst2.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) {
		t.Fatalf("expected *plugin.ErrRecreateNeeded, got %v", err)
	}
	if len(client.removedSecrets) != 1 || !client.removedSecrets[0].live || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, []string{"GITHUB_TOKEN"}) {
		t.Fatalf("expected GITHUB_TOKEN live-revoked before ErrRecreateNeeded, got %+v", client.removedSecrets)
	}

	// Interrupted journal resume: simulate a config update that succeeds at
	// OpRefreshCredentials and fails at OpRestartVM's start script launch.
	statePath := rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, "proj-revoke-rec")
	resumeSpec := initial
	resumeSpec.ResolvedBindings = initial.ResolvedBindings[:1]
	resumeSpec.AgentSpec.ConfigDigest = "d-journal"
	instResume, err := p.Open(resumeSpec)
	if err != nil {
		t.Fatalf("Open(resume): %v", err)
	}
	var relaunched bool
	client.execHandler = func(_, cmd string) (plugins.ExecResult, error) {
		if strings.Contains(cmd, "nohup sh /.msb/scripts/start") {
			return plugins.ExecResult{ExitCode: 1, Stderr: "transient fail"}, nil
		}
		return plugins.ExecResult{ExitCode: 0}, nil
	}
	if err := instResume.(plugins.Reconciler).Reconcile(ctx); err == nil {
		t.Fatal("expected first reconcile to fail at relaunch step")
	}
	afterFail, err := rtutil.ReadInstanceState(statePath)
	if err != nil || afterFail == nil || len(afterFail.Pending) == 0 {
		t.Fatalf("expected non-empty Pending journal after interruption, got %+v", afterFail)
	}

	// Retry: must resume from the failed step without re-running completed OpRefreshCredentials!
	modCountBefore := len(client.modifiedCalls)
	client.execHandler = func(_, cmd string) (plugins.ExecResult, error) {
		if strings.Contains(cmd, "nohup sh /.msb/scripts/start") {
			relaunched = true
		}
		return plugins.ExecResult{ExitCode: 0}, nil
	}
	if err := instResume.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(resume): %v", err)
	}
	if !relaunched {
		t.Fatal("expected resumed reconcile to execute start script")
	}
	if len(client.modifiedCalls) != modCountBefore {
		t.Fatalf("resumed reconcile should not replay completed OpRefreshCredentials (before=%d after=%d)", modCountBefore, len(client.modifiedCalls))
	}
	afterResume, err := rtutil.ReadInstanceState(statePath)
	if err != nil || afterResume == nil || len(afterResume.Pending) != 0 {
		t.Fatalf("expected Pending cleared after resume, got %+v", afterResume)
	}
}

func TestReconcilePreservesWithdrawnBindingsAcrossFailedRefreshRetry(t *testing.T) {
	// Serialized: WithHostSecrets mutates process-global CODEBOX_HOST_* env vars.

	ctx := context.Background()
	client := newFakeMSBClient()
	stateDir := t.TempDir()
	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)

	base := plugins.RuntimeOpenSpec{
		InstanceName: "proj-retry-drop",
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		NetworkMode:  plugins.NetworkModeStrict,
		AgentID:      "opencode",
		AgentSpec: plugins.AgentGuestSpec{
			PrepScript:     "#!/bin/sh\necho ok\n",
			ReadinessProbe: "true",
			ConfigDigest:   "d1",
		},
		ResolvedBindings: []plugins.ResolvedSecretBinding{
			{
				Binding:   plugins.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", AllowHosts: []string{"api.example.com"}, Provider: true},
				Value:     "sk-1",
				Source:    "store",
				Store:     "keychain",
				Reference: "openai-compatible:api.example.com",
			},
			{
				Binding:   plugins.SecretBinding{Kind: "github", GuestEnv: "GITHUB_TOKEN", AllowHosts: []string{"github.com"}, Optional: true},
				Value:     "ghp-1",
				Source:    "store",
				Store:     "keychain",
				Reference: "github",
			},
		},
	}

	inst1, err := p.Open(base)
	if err != nil {
		t.Fatalf("Open(1): %v", err)
	}
	if err := inst1.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(create): %v", err)
	}

	// Withdraw GITHUB_TOKEN and fail OpRefreshCredentials on the first attempt.
	dropped := base
	dropped.ResolvedBindings = base.ResolvedBindings[:1]
	client.modifyErr = errors.New("transient modify failure")
	inst2, err := p.Open(dropped)
	if err != nil {
		t.Fatalf("Open(2): %v", err)
	}
	if err := inst2.(plugins.Reconciler).Reconcile(ctx); err == nil {
		t.Fatal("expected first reconcile to fail at OpRefreshCredentials")
	}

	statePath := rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, "proj-retry-drop")
	failedSt, err := rtutil.ReadInstanceState(statePath)
	if err != nil || failedSt == nil {
		t.Fatalf("ReadInstanceState after failure: (%+v, %v)", failedSt, err)
	}
	if !reflect.DeepEqual(failedSt.PendingSecretsRemove, []string{"GITHUB_TOKEN"}) {
		t.Fatalf("PendingSecretsRemove after failed refresh = %v, want [GITHUB_TOKEN]", failedSt.PendingSecretsRemove)
	}
	if !reflect.DeepEqual(failedSt.AppliedGuestEnvs, []string{"GITHUB_TOKEN", "OPENAI_COMPATIBLE_API_KEY"}) {
		t.Fatalf("AppliedGuestEnvs after failed refresh = %v, want both envs preserved", failedSt.AppliedGuestEnvs)
	}

	// Retry after clearing transient error: ModifyNextStart MUST still receive GITHUB_TOKEN in secretsRemove.
	client.modifyErr = nil
	if err := inst2.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(retry): %v", err)
	}
	if len(client.modifiedCalls) != 1 {
		t.Fatalf("expected 1 ModifyNextStart call on retry, got %d", len(client.modifiedCalls))
	}
	foundGitHub := false
	for _, env := range client.modifiedCalls[0].secretsRemove {
		if env == "GITHUB_TOKEN" {
			foundGitHub = true
		}
	}
	if !foundGitHub {
		t.Fatalf("retry ModifyNextStart lost withdrawn GITHUB_TOKEN; secretsRemove=%v", client.modifiedCalls[0].secretsRemove)
	}

	finalSt, err := rtutil.ReadInstanceState(statePath)
	if err != nil || finalSt == nil {
		t.Fatalf("ReadInstanceState after success: (%+v, %v)", finalSt, err)
	}
	if len(finalSt.Pending) != 0 || len(finalSt.PendingSecretsRemove) != 0 {
		t.Fatalf("expected Pending and PendingSecretsRemove cleared, got %+v", finalSt)
	}
	if !reflect.DeepEqual(finalSt.AppliedGuestEnvs, []string{"OPENAI_COMPATIBLE_API_KEY"}) {
		t.Fatalf("final AppliedGuestEnvs = %v, want [OPENAI_COMPATIBLE_API_KEY]", finalSt.AppliedGuestEnvs)
	}
}

func TestReconcileWithdrawsEnvSourcedBindingsWithoutStoreRevoke(t *testing.T) {
	// Serialized: WithHostSecrets mutates process-global CODEBOX_HOST_* env vars.

	ctx := context.Background()
	client := newFakeMSBClient()
	stateDir := t.TempDir()
	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)

	spec := plugins.RuntimeOpenSpec{
		InstanceName: "proj-env-drop",
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		NetworkMode:  plugins.NetworkModeStrict,
		AgentID:      "opencode",
		AgentSpec: plugins.AgentGuestSpec{
			PrepScript:     "#!/bin/sh\necho ok\n",
			ReadinessProbe: "true",
			ConfigDigest:   "d1",
		},
		ResolvedBindings: []plugins.ResolvedSecretBinding{
			{
				Binding:   plugins.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", AllowHosts: []string{"api.example.com"}, Provider: true},
				Value:     "sk-1",
				Source:    "store",
				Store:     "keychain",
				Reference: "openai-compatible:api.example.com",
			},
			{
				Binding: plugins.SecretBinding{Kind: "github", GuestEnv: "GITHUB_TOKEN", AllowHosts: []string{"github.com"}, Optional: true},
				Value:   "ghp-from-host-env",
				Source:  "env",
			},
		},
	}

	inst1, err := p.Open(spec)
	if err != nil {
		t.Fatalf("Open(1): %v", err)
	}
	if err := inst1.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(create): %v", err)
	}

	// Host-store RevokeCredential must STILL skip env-sourced GITHUB_TOKEN.
	dryRes, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:     "github",
		Store:     "keychain",
		StateDir:  stateDir,
		GuestEnvs: []string{"GITHUB_TOKEN"},
		DryRun:    true,
	})
	if err != nil {
		t.Fatalf("RevokeCredential(dry): %v", err)
	}
	if !reflect.DeepEqual(dryRes.SkippedEnv, []string{"proj-env-drop"}) {
		t.Fatalf("expected env-sourced binding skipped by store revoke, got %+v", dryRes)
	}

	// Withdrawing env-sourced GITHUB_TOKEN via Reconcile must still pass it in secretsRemove.
	withoutGH := spec
	withoutGH.ResolvedBindings = spec.ResolvedBindings[:1]
	inst2, err := p.Open(withoutGH)
	if err != nil {
		t.Fatalf("Open(2): %v", err)
	}
	if err := inst2.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(withdraw env): %v", err)
	}
	if len(client.modifiedCalls) != 1 {
		t.Fatalf("expected 1 ModifyNextStart call, got %d", len(client.modifiedCalls))
	}
	found := false
	for _, env := range client.modifiedCalls[0].secretsRemove {
		if env == "GITHUB_TOKEN" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected GITHUB_TOKEN in secretsRemove for withdrawn env-sourced binding, got %v", client.modifiedCalls[0].secretsRemove)
	}

	// Also verify live revocation before ErrRecreateNeeded when withdrawing an env-sourced binding + CPU change.
	spec2 := spec
	spec2.InstanceName = "proj-env-recreate"
	inst3, _ := p.Open(spec2)
	if err := inst3.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(create 2): %v", err)
	}
	dropAndResize := spec2
	dropAndResize.ResolvedBindings = spec2.ResolvedBindings[:1]
	dropAndResize.RuntimeConfig = json.RawMessage(`{"cpus":4}`)
	inst4, _ := p.Open(dropAndResize)
	var recErr *plugins.ErrRecreateNeeded
	if err := inst4.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) {
		t.Fatalf("expected *plugin.ErrRecreateNeeded, got %v", err)
	}
	if len(client.removedSecrets) != 1 || client.removedSecrets[0].name != "proj-env-recreate" || !client.removedSecrets[0].live || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, []string{"GITHUB_TOKEN"}) {
		t.Fatalf("expected live revocation of env-sourced GITHUB_TOKEN before ErrRecreateNeeded, got %+v", client.removedSecrets)
	}
}

func TestReconcileDetectsDNSNameserverAndMultiLocalModelPortChanges(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client := newFakeMSBClient()
	stateDir := t.TempDir()
	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)

	base := plugins.RuntimeOpenSpec{
		InstanceName:    "proj-net-drift",
		StateDir:        stateDir,
		Isolation:       plugins.IsolationFull,
		NetworkMode:     plugins.NetworkModeStrict,
		RuntimeConfig:   json.RawMessage(`{"dnsNameservers":["1.1.1.1","9.9.9.9"]}`),
		LocalModelPorts: []int{11434, 1234},
		AgentID:         "opencode",
		AgentSpec: plugins.AgentGuestSpec{
			PrepScript:     "#!/bin/sh\necho ok\n",
			ReadinessProbe: "true",
			ConfigDigest:   "d1",
		},
	}

	inst1, err := p.Open(base)
	if err != nil {
		t.Fatalf("Open(1): %v", err)
	}
	if err := inst1.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(create): %v", err)
	}
	if !reflect.DeepEqual(client.createdSpecs[0].LocalModelPorts, []int{1234, 11434}) {
		t.Fatalf("created LocalModelPorts = %v, want [1234 11434]", client.createdSpecs[0].LocalModelPorts)
	}
	if !reflect.DeepEqual(client.createdSpecs[0].DNSNameservers, []string{"1.1.1.1", "9.9.9.9"}) {
		t.Fatalf("created DNSNameservers = %v, want [1.1.1.1 9.9.9.9]", client.createdSpecs[0].DNSNameservers)
	}

	// Identical config -> no-op.
	if err := inst1.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(noop): %v", err)
	}

	// Reordered DNS nameservers -> ErrRecreateNeeded.
	dnsReordered := base
	dnsReordered.RuntimeConfig = json.RawMessage(`{"dnsNameservers":["9.9.9.9","1.1.1.1"]}`)
	instDNS, err := p.Open(dnsReordered)
	if err != nil {
		t.Fatalf("Open(dns): %v", err)
	}
	var recErr *plugins.ErrRecreateNeeded
	if err := instDNS.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "DNS") {
		t.Fatalf("expected DNS ErrRecreateNeeded, got %v", err)
	}

	// Removed DNS nameservers -> ErrRecreateNeeded.
	dnsCleared := base
	dnsCleared.RuntimeConfig = nil
	instDNSCleared, err := p.Open(dnsCleared)
	if err != nil {
		t.Fatalf("Open(dns cleared): %v", err)
	}
	recErr = nil
	if err := instDNSCleared.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "DNS") {
		t.Fatalf("expected DNS cleared ErrRecreateNeeded, got %v", err)
	}

	// Added local model port -> ErrRecreateNeeded.
	morePorts := base
	morePorts.LocalModelPorts = []int{11434, 1234, 8000}
	instPorts, err := p.Open(morePorts)
	if err != nil {
		t.Fatalf("Open(ports): %v", err)
	}
	recErr = nil
	if err := instPorts.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "local model server ports") {
		t.Fatalf("expected local ports ErrRecreateNeeded, got %v", err)
	}
}

func TestReconcileIsolatesStateFromOtherRuntime(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client := newFakeMSBClient()
	stateDir := t.TempDir()

	// Seed another runtime's state AND a legacy reconcile.json tagged for other-rt under the same project instance.
	otherPath := rtutil.RuntimeInstanceStatePath(stateDir, "other-rt", "shared-proj")
	if err := rtutil.WriteInstanceState(otherPath, rtutil.InstanceState{
		Instance:  "shared-proj",
		RuntimeID: "other-rt",
		CPUs:      8,
		Image:     "template://debian-12",
	}); err != nil {
		t.Fatal(err)
	}
	if err := rtutil.WriteInstanceState(rtutil.InstanceStatePath(stateDir, "shared-proj"), rtutil.InstanceState{
		Instance:  "shared-proj",
		RuntimeID: "other-rt",
		CPUs:      8,
		Image:     "template://debian-12",
	}); err != nil {
		t.Fatal(err)
	}

	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)
	inst, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName: "shared-proj",
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		AgentID:      "opencode",
		AgentSpec:    plugins.AgentGuestSpec{PrepScript: "#!/bin/sh\necho ok\n", ReadinessProbe: "true", ConfigDigest: "d1"},
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(): %v", err)
	}

	// Subsequent Reconcile must be a clean no-op without seeing other-rt's CPUs/Image.
	if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(2): %v", err)
	}

	// other-rt.json must remain intact with its original values, even after microsandbox Clean().
	if err := inst.Clean(ctx); err != nil {
		t.Fatalf("Clean(): %v", err)
	}
	otherAfter, err := rtutil.ReadInstanceState(otherPath)
	if err != nil || otherAfter == nil || otherAfter.CPUs != 8 || otherAfter.Image != "template://debian-12" {
		t.Fatalf("other-rt.json was modified or deleted by microsandbox: (%+v, %v)", otherAfter, err)
	}
	if msbAfter, err := rtutil.ReadInstanceState(rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, "shared-proj")); err != nil || msbAfter != nil {
		t.Fatalf("microsandbox.json should be removed by Clean(), got (%+v, %v)", msbAfter, err)
	}
}

func TestWaitReadyRelaunchesIdleGuestUntilReady(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client := newFakeMSBClient()
	client.sandboxes["proj-wait"] = microsandbox.SandboxInfo{Name: "proj-wait", Status: "running"}

	probes := 0
	relaunches := 0
	client.execHandler = func(_, cmd string) (plugins.ExecResult, error) {
		if strings.Contains(cmd, "nohup sh /.msb/scripts/start") {
			relaunches++
			return plugins.ExecResult{ExitCode: 0}, nil
		}
		probes++
		switch probes {
		case 1:
			return plugins.ExecResult{ExitCode: 3}, nil // idle -> triggers relaunch
		case 2:
			return plugins.ExecResult{ExitCode: 2, Stderr: "100:1700000001"}, nil // making progress
		default:
			return plugins.ExecResult{ExitCode: 0}, nil // ready
		}
	}

	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, 2*time.Second, 2),
	)
	inst, err := p.Open(plugins.RuntimeOpenSpec{
		InstanceName: "proj-wait",
		StateDir:     t.TempDir(),
		Isolation:    plugins.IsolationFull,
		StartTimeout: time.Second,
		AgentSpec:    plugins.AgentGuestSpec{ReadinessProbe: "test -f /ready"},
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

func TestLegacyUnlabelledSandboxIncludedInRevocationAndRunningInstances(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stateDir := t.TempDir()
	client := newFakeMSBClient()
	// Managed labelled sandbox (returned by List) + legacy unlabelled singleton
	// (only reachable via Lookup(LegacySandboxName)).
	client.sandboxes["proj-managed"] = microsandbox.SandboxInfo{Name: "proj-managed", Status: "running"}
	client.unlabelled[microsandbox.LegacySandboxName] = microsandbox.SandboxInfo{
		Name:   microsandbox.LegacySandboxName,
		Status: "running",
	}

	// Legacy sandbox has legacy reconcile.json binding github from keychain.
	if err := rtutil.WriteInstanceState(rtutil.InstanceStatePath(stateDir, microsandbox.LegacySandboxName), rtutil.InstanceState{
		Instance: microsandbox.LegacySandboxName,
		BoundRecords: []rtutil.BoundCredentialRecord{
			{Entry: "github", Store: "keychain", Kind: "github", GuestEnv: "GITHUB_TOKEN"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rtutil.WriteInstanceState(rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, "proj-managed"), rtutil.InstanceState{
		Instance:  "proj-managed",
		RuntimeID: microsandbox.PluginID,
		BoundRecords: []rtutil.BoundCredentialRecord{
			{Entry: "github", Store: "keychain", Kind: "github", GuestEnv: "GITHUB_TOKEN"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	p := microsandbox.New(microsandbox.WithClient(client), microsandbox.WithOutput(io.Discard, io.Discard))

	running, err := p.RunningInstances(ctx)
	if err != nil {
		t.Fatalf("RunningInstances(): %v", err)
	}
	wantRunning := []string{microsandbox.LegacySandboxName, "proj-managed"}
	if !reflect.DeepEqual(running, wantRunning) {
		t.Fatalf("RunningInstances() = %v, want %v", running, wantRunning)
	}

	res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:     "github",
		Store:     "keychain",
		StateDir:  stateDir,
		GuestEnvs: []string{"GITHUB_TOKEN"},
	})
	if err != nil {
		t.Fatalf("RevokeCredential(): %v", err)
	}
	if !reflect.DeepEqual(res.LiveRevoked, wantRunning) {
		t.Fatalf("LiveRevoked = %v, want %v", res.LiveRevoked, wantRunning)
	}
	if len(client.removedSecrets) != 2 {
		t.Fatalf("expected 2 RemoveSecrets calls (legacy + managed), got %+v", client.removedSecrets)
	}

	// Deduplication check: if legacy sandbox is ALSO labelled and returned by List(),
	// RevokeCredential must only touch it once.
	client.removedSecrets = nil
	client.sandboxes[microsandbox.LegacySandboxName] = client.unlabelled[microsandbox.LegacySandboxName]
	res2, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:     "github",
		Store:     "keychain",
		StateDir:  stateDir,
		GuestEnvs: []string{"GITHUB_TOKEN"},
	})
	if err != nil {
		t.Fatalf("RevokeCredential(dedup): %v", err)
	}
	if !reflect.DeepEqual(res2.LiveRevoked, wantRunning) || len(client.removedSecrets) != 2 {
		t.Fatalf("expected deduplicated revocation, res=%+v calls=%+v", res2, client.removedSecrets)
	}
}

func TestReconcileReplaysCreateWithoutRecreatingExistingSandbox(t *testing.T) {
	// Serialized: WithHostSecrets mutates process-global CODEBOX_HOST_* env vars.

	ctx := context.Background()
	stateDir := t.TempDir()
	client := newFakeMSBClient()
	p := microsandbox.New(
		microsandbox.WithClient(client),
		microsandbox.WithOutput(io.Discard, io.Discard),
		microsandbox.WithTimings(0, time.Millisecond, time.Second, 2),
	)

	spec := plugins.RuntimeOpenSpec{
		InstanceName: "proj-create-replay",
		StateDir:     stateDir,
		Isolation:    plugins.IsolationFull,
		NetworkMode:  plugins.NetworkModeStrict,
		AgentID:      "opencode",
		AgentSpec: plugins.AgentGuestSpec{
			PrepScript:     "#!/bin/sh\necho ok\n",
			ReadinessProbe: "true",
			ConfigDigest:   "d1",
		},
		ResolvedBindings: []plugins.ResolvedSecretBinding{{
			Binding:   plugins.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", AllowHosts: []string{"api.example.com"}, Provider: true},
			Value:     "sk-1",
			Source:    "store",
			Store:     "keychain",
			Reference: "openai-compatible",
		}},
	}

	// Attempt 1: Create + RotateSecretsLive succeed, then launchStartScript fails transiently.
	client.execHandler = func(_, cmd string) (plugins.ExecResult, error) {
		if strings.Contains(cmd, "nohup sh /.msb/scripts/start") {
			return plugins.ExecResult{ExitCode: 1, Stderr: "guest boot not ready"}, nil
		}
		return plugins.ExecResult{ExitCode: 0}, nil
	}
	inst, err := p.Open(spec)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	if err := inst.(plugins.Reconciler).Reconcile(ctx); err == nil {
		t.Fatal("expected first reconcile to fail at script launch")
	}
	if len(client.createdSpecs) != 1 {
		t.Fatalf("expected 1 Create call, got %d", len(client.createdSpecs))
	}

	statePath := rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, "proj-create-replay")
	afterFail, err := rtutil.ReadInstanceState(statePath)
	if err != nil || afterFail == nil || !reflect.DeepEqual(afterFail.Pending, []string{"create"}) {
		t.Fatalf("expected Pending=[create] after failed launch, got (%+v, %v)", afterFail, err)
	}

	// Attempt 2 (sandbox still running): retry must recover the existing sandbox
	// without calling Create again (which would fail with "sandbox already exists").
	client.execHandler = func(_, _ string) (plugins.ExecResult, error) {
		return plugins.ExecResult{ExitCode: 0}, nil
	}
	if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(replay running): %v", err)
	}
	if len(client.createdSpecs) != 1 {
		t.Fatalf("Create must not be called again on replay, got %d calls", len(client.createdSpecs))
	}
	afterReplay, err := rtutil.ReadInstanceState(statePath)
	if err != nil || afterReplay == nil || len(afterReplay.Pending) != 0 {
		t.Fatalf("expected Pending cleared after replay, got (%+v, %v)", afterReplay, err)
	}

	// Also verify replay when the already-created sandbox was stopped before retry.
	specStopped := spec
	specStopped.InstanceName = "proj-create-replay-stopped"
	client.execHandler = func(_, cmd string) (plugins.ExecResult, error) {
		if strings.Contains(cmd, "nohup sh /.msb/scripts/start") {
			return plugins.ExecResult{ExitCode: 1, Stderr: "transient fail"}, nil
		}
		return plugins.ExecResult{ExitCode: 0}, nil
	}
	instStopped, err := p.Open(specStopped)
	if err != nil {
		t.Fatalf("Open(stopped): %v", err)
	}
	if err := instStopped.(plugins.Reconciler).Reconcile(ctx); err == nil {
		t.Fatal("expected first reconcile (stopped case) to fail")
	}
	if err := client.Stop(ctx, specStopped.InstanceName); err != nil {
		t.Fatal(err)
	}
	modBefore := len(client.modifiedCalls)
	client.execHandler = func(_, _ string) (plugins.ExecResult, error) {
		return plugins.ExecResult{ExitCode: 0}, nil
	}
	if err := instStopped.(plugins.Reconciler).Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile(replay stopped): %v", err)
	}
	if len(client.createdSpecs) != 2 {
		t.Fatalf("expected total Create count 2 (1 per instance), got %d", len(client.createdSpecs))
	}
	if len(client.modifiedCalls) != modBefore+1 {
		t.Fatalf("expected ModifyNextStart on stopped create replay, calls before=%d after=%d", modBefore, len(client.modifiedCalls))
	}
}

func TestRevokeCredentialResolvesBuiltInFallbackAndFailsClosedOnUnknownUntracked(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stateDir := t.TempDir()
	client := newFakeMSBClient()
	client.sandboxes["sb-untracked"] = microsandbox.SandboxInfo{Name: "sb-untracked", Status: "running"}

	p := microsandbox.New(microsandbox.WithClient(client), microsandbox.WithOutput(io.Discard, io.Discard))

	// 1. Built-in entry ("github") with NO req.GuestEnvs on an untracked sandbox
	// MUST resolve fallback guest envs and revoke them instead of silently no-oping.
	res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:    "github",
		Store:    "keychain",
		StateDir: stateDir,
	})
	if err != nil {
		t.Fatalf("RevokeCredential(github untracked): %v", err)
	}
	if !reflect.DeepEqual(res.LiveRevoked, []string{"sb-untracked"}) || !reflect.DeepEqual(res.Pending, []string{"sb-untracked"}) {
		t.Fatalf("unexpected revoke result: %+v", res)
	}
	if len(client.removedSecrets) != 1 || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, []string{"GITHUB_TOKEN", "OPENAI_COMPATIBLE_API_KEY"}) {
		t.Fatalf("expected fallback removal of GITHUB_TOKEN + OPENAI_COMPATIBLE_API_KEY, got %+v", client.removedSecrets)
	}

	// 2. Unrecognized custom entry with NO req.GuestEnvs on an untracked sandbox
	// MUST fail closed instead of returning success with zero proxy removals.
	client.removedSecrets = nil
	if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:    "unknown-custom-secret",
		Store:    "keychain",
		StateDir: stateDir,
	}); err == nil || !strings.Contains(err.Error(), "sb-untracked") {
		t.Fatalf("expected fail-closed refusal for unknown entry on untracked sandbox, got %v", err)
	}
	if len(client.removedSecrets) != 0 {
		t.Fatalf("expected zero removals on fail-closed refusal, got %+v", client.removedSecrets)
	}
}

func TestWithRuntimeInstallerInvokedOnStartAndReconcile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sentinel := errors.New("installer-called-sentinel")
	calls := 0
	installer := func(context.Context) error {
		calls++
		return sentinel
	}

	// Verify both default SDKClient and explicit WithClient(SDKClient{}) pick up
	// WithRuntimeInstaller regardless of option order.
	for _, opts := range [][]microsandbox.Option{
		{microsandbox.WithRuntimeInstaller(installer), microsandbox.WithOutput(io.Discard, io.Discard)},
		{microsandbox.WithRuntimeInstaller(installer), microsandbox.WithClient(microsandbox.SDKClient{}), microsandbox.WithOutput(io.Discard, io.Discard)},
		{microsandbox.WithClient(microsandbox.SDKClient{}), microsandbox.WithRuntimeInstaller(installer), microsandbox.WithOutput(io.Discard, io.Discard)},
	} {
		p := microsandbox.New(opts...)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-installer",
			StateDir:     t.TempDir(),
			Isolation:    plugins.IsolationFull,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		before := calls
		if err := inst.Start(ctx); !errors.Is(err, sentinel) {
			t.Fatalf("Start() = %v, want %v", err, sentinel)
		}
		if err := inst.(plugins.Reconciler).Reconcile(ctx); !errors.Is(err, sentinel) {
			t.Fatalf("Reconcile() = %v, want %v", err, sentinel)
		}
		if calls != before+2 {
			t.Fatalf("installer calls = %d, want %d", calls-before, 2)
		}
	}
}

func TestWithRuntimeValidatorGatesDoctorFailClosed(t *testing.T) {
	ctx := context.Background()

	// 1. Bare SDKClient without ValidateInstalledFn MUST fail closed and never
	// execute any msb binary pointed at by MSB_PATH.
	marker := filepath.Join(t.TempDir(), "should-not-exist")
	script := filepath.Join(t.TempDir(), "fake-msb")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho ran > "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MSB_PATH", script)
	t.Setenv("MSB_LIBKRUNFW_PATH", "")

	for _, tc := range []struct {
		name string
		opts []microsandbox.Option
	}{
		{
			name: "nil-validator",
			opts: []microsandbox.Option{microsandbox.WithRuntimeValidator(nil), microsandbox.WithOutput(io.Discard, io.Discard)},
		},
		{
			name: "default-managed-validator",
			opts: []microsandbox.Option{microsandbox.WithOutput(io.Discard, io.Discard)},
		},
	} {
		bare := microsandbox.New(tc.opts...)
		bareInst, err := bare.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-unvalidated",
			StateDir:     t.TempDir(),
			Isolation:    plugins.IsolationFull,
		})
		if err != nil {
			t.Fatalf("Open(%s): %v", tc.name, err)
		}
		if err := bareInst.Doctor(ctx); err == nil {
			t.Fatalf("Doctor(%s) must fail closed", tc.name)
		}
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatalf("Doctor(%s) executed msb binary without validation: marker stat err=%v", tc.name, statErr)
		}
	}

	// 2. WithRuntimeValidator is wired regardless of option order with WithClient(SDKClient{}),
	// and a validation failure prevents msb execution.
	sentinel := errors.New("untrusted-runtime-sentinel")
	calls := 0
	validator := func(context.Context) error {
		calls++
		return sentinel
	}
	for _, opts := range [][]microsandbox.Option{
		{microsandbox.WithRuntimeValidator(validator), microsandbox.WithOutput(io.Discard, io.Discard)},
		{microsandbox.WithRuntimeValidator(validator), microsandbox.WithClient(microsandbox.SDKClient{}), microsandbox.WithOutput(io.Discard, io.Discard)},
		{microsandbox.WithClient(microsandbox.SDKClient{}), microsandbox.WithRuntimeValidator(validator), microsandbox.WithOutput(io.Discard, io.Discard)},
	} {
		p := microsandbox.New(opts...)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-validator",
			StateDir:     t.TempDir(),
			Isolation:    plugins.IsolationFull,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		before := calls
		if err := inst.Doctor(ctx); !errors.Is(err, sentinel) {
			t.Fatalf("Doctor() = %v, want %v", err, sentinel)
		}
		if calls != before+1 {
			t.Fatalf("validator calls = %d, want 1", calls-before)
		}
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatalf("Doctor() executed msb binary despite validator rejection: marker stat err=%v", statErr)
		}
	}
}

func TestReconcileStartAndRestartRejectPersistedStartScriptIsolationMismatchWithoutStateFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("full-sandbox-requested-in-backend-mode-without-state", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-mode"] = microsandbox.SandboxInfo{Name: "proj-mode", Status: "running"}
		client.workspaceOwned["proj-mode"] = true
		client.startScripts["proj-mode"] = "#!/bin/sh\nset -eu\nexec sleep infinity\n"

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithHealthProbe(func(context.Context, string, string, string) bool { return false }),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-mode",
			StateDir:     stateDir,
			Isolation:    plugins.IsolationBackend,
			AgentSpec: plugins.AgentGuestSpec{
				ServerEntrypoint: []string{"opencode", "serve", "--hostname", "0.0.0.0", "--port", "4096"},
			},
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}

		var recErr *plugins.ErrRecreateNeeded
		if err := inst.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "full -> backend") {
			t.Fatalf("Reconcile() = %v, want *plugin.ErrRecreateNeeded mentioning full -> backend", err)
		}
		if len(client.modifiedCalls) != 0 || client.stopCalls != 0 || client.startCalls != 0 {
			t.Fatalf("Reconcile must not mutate sandbox on isolation mismatch: modified=%d stop=%d start=%d",
				len(client.modifiedCalls), client.stopCalls, client.startCalls)
		}
		statePath := rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, "proj-mode")
		if _, err := os.Stat(statePath); !os.IsNotExist(err) {
			t.Fatalf("Reconcile must not persist backend state over full sandbox: stat err=%v", err)
		}

		if err := inst.Start(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "full -> backend") {
			t.Fatalf("Start() = %v, want *plugin.ErrRecreateNeeded mentioning full -> backend", err)
		}
		if _, err := os.Stat(statePath); !os.IsNotExist(err) {
			t.Fatalf("Start must not persist backend state over full sandbox: stat err=%v", err)
		}

		if err := inst.Restart(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "full -> backend") {
			t.Fatalf("Restart() = %v, want *plugin.ErrRecreateNeeded mentioning full -> backend", err)
		}
		if client.stopCalls != 0 {
			t.Fatalf("Restart must not stop sandbox on isolation mismatch, stopCalls=%d", client.stopCalls)
		}
	})

	t.Run("backend-sandbox-requested-in-full-mode-without-state", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-mode-rev"] = microsandbox.SandboxInfo{Name: "proj-mode-rev", Status: "running"}
		client.workspaceOwned["proj-mode-rev"] = true
		client.serverPortFwd["proj-mode-rev"] = false
		client.startScripts["proj-mode-rev"] = "#!/bin/sh\nset -eu\nexec opencode serve --hostname 0.0.0.0 --port 4096\n"

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-mode-rev",
			StateDir:     stateDir,
			Isolation:    plugins.IsolationFull,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}

		var recErr *plugins.ErrRecreateNeeded
		if err := inst.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "backend -> full") {
			t.Fatalf("Reconcile() = %v, want *plugin.ErrRecreateNeeded mentioning backend -> full", err)
		}
		if err := inst.Start(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "backend -> full") {
			t.Fatalf("Start() = %v, want *plugin.ErrRecreateNeeded mentioning backend -> full", err)
		}
		if err := inst.Restart(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "backend -> full") {
			t.Fatalf("Restart() = %v, want *plugin.ErrRecreateNeeded mentioning backend -> full", err)
		}
	})

	t.Run("matching-full-sandbox-without-state-reconciles-cleanly", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-mode-ok"] = microsandbox.SandboxInfo{Name: "proj-mode-ok", Status: "running"}
		client.workspaceOwned["proj-mode-ok"] = true
		client.startScripts["proj-mode-ok"] = "#!/bin/sh\nset -eu\nexec sleep infinity\n"

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-mode-ok",
			StateDir:     stateDir,
			Isolation:    plugins.IsolationFull,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(matching full mode): %v", err)
		}
		st, err := rtutil.ReadRuntimeInstanceState(stateDir, microsandbox.PluginID, "proj-mode-ok")
		if err != nil || st == nil || st.Isolation != string(plugins.IsolationFull) {
			t.Fatalf("expected persisted full state after matching reconcile, got (%+v, %v)", st, err)
		}
	})
}

func TestModifyNextStartAndRecreateRemoveWithdrawnBindingsWithoutHostState(t *testing.T) {
	// Not parallel: Reconcile uses WithHostSecrets to set process-global
	// CODEBOX_HOST_* transport env vars.
	ctx := context.Background()
	providerOnly := []plugins.ResolvedSecretBinding{
		{
			Binding: plugins.SecretBinding{
				Kind:       "openai-compatible",
				GuestEnv:   "OPENAI_COMPATIBLE_API_KEY",
				AllowHosts: []string{"api.example.com"},
				Provider:   true,
			},
			Value:  "sk-provider",
			Source: "store",
			Store:  "keychain",
		},
	}

	t.Run("missing-host-state-removes-withdrawn-builtins-and-persisted-custom", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-nostate-withdraw"] = microsandbox.SandboxInfo{Name: "proj-nostate-withdraw", Status: "running"}
		client.workspaceOwned["proj-nostate-withdraw"] = true
		client.persistedEnv["proj-nostate-withdraw"] = map[string]string{
			"OPENAI_COMPATIBLE_API_KEY": "$MSB_OPENAI_COMPATIBLE_API_KEY",
			"GITHUB_TOKEN":              "$MSB_GITHUB_TOKEN",
			"ACME_CUSTOM_TOKEN":         "$MSB_ACME_CUSTOM_TOKEN",
		}

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-nostate-withdraw",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationFull,
			ResolvedBindings: providerOnly,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(): %v", err)
		}
		if len(client.modifiedCalls) != 1 {
			t.Fatalf("expected 1 ModifyNextStart call, got %d", len(client.modifiedCalls))
		}
		gotRemove := make(map[string]bool)
		for _, env := range client.modifiedCalls[0].secretsRemove {
			gotRemove[env] = true
		}
		for _, want := range []string{"ALBERT_API_KEY", "CONTEXT7_API_KEY", "GITHUB_TOKEN", "MISTRAL_API_KEY", "ACME_CUSTOM_TOKEN"} {
			if !gotRemove[want] {
				t.Fatalf("secretsRemove = %v, missing withdrawn/managed binding %q", client.modifiedCalls[0].secretsRemove, want)
			}
		}
		if gotRemove["OPENAI_COMPATIBLE_API_KEY"] {
			t.Fatalf("secretsRemove must not drop desired binding OPENAI_COMPATIBLE_API_KEY: %v", client.modifiedCalls[0].secretsRemove)
		}
	})

	t.Run("legacy-state-omitting-env-sourced-github-still-removes-github", func(t *testing.T) {
		stateDir := t.TempDir()
		legacyPath := rtutil.InstanceStatePath(stateDir, "proj-legacy-env-omit")
		if err := os.MkdirAll(filepath.Dir(legacyPath), 0o755); err != nil {
			t.Fatal(err)
		}
		legacyJSON := `{"schemaVersion":2,"instance":"proj-legacy-env-omit","isolation":"full","image":"` + microsandbox.DefaultGuestImage + `","configRevision":"stale-rev","boundCredentials":["openai-compatible@keychain"]}`
		if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
			t.Fatal(err)
		}

		client := newFakeMSBClient()
		client.sandboxes["proj-legacy-env-omit"] = microsandbox.SandboxInfo{Name: "proj-legacy-env-omit", Status: "running"}
		client.workspaceOwned["proj-legacy-env-omit"] = true

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-legacy-env-omit",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationFull,
			ResolvedBindings: providerOnly,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(): %v", err)
		}
		if len(client.modifiedCalls) != 1 {
			t.Fatalf("expected 1 ModifyNextStart call, got %d", len(client.modifiedCalls))
		}
		foundGitHub := false
		for _, env := range client.modifiedCalls[0].secretsRemove {
			if env == "GITHUB_TOKEN" {
				foundGitHub = true
			}
		}
		if !foundGitHub {
			t.Fatalf("expected GITHUB_TOKEN in secretsRemove despite legacy state omitting it, got %v", client.modifiedCalls[0].secretsRemove)
		}
	})

	t.Run("missing-host-state-live-revokes-persisted-withdrawn-before-recreate", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-nostate-recreate"] = microsandbox.SandboxInfo{Name: "proj-nostate-recreate", Status: "running"}
		client.workspaceOwned["proj-nostate-recreate"] = true
		client.startScripts["proj-nostate-recreate"] = "#!/bin/sh\nset -eu\nexec sleep infinity\n"
		client.persistedEnv["proj-nostate-recreate"] = map[string]string{
			"OPENAI_COMPATIBLE_API_KEY": "$MSB_OPENAI_COMPATIBLE_API_KEY",
			"GITHUB_TOKEN":              "$MSB_GITHUB_TOKEN",
		}

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-nostate-recreate",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationBackend,
			ResolvedBindings: providerOnly,
			AgentSpec: plugins.AgentGuestSpec{
				ServerEntrypoint: []string{"opencode", "serve"},
			},
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		var recErr *plugins.ErrRecreateNeeded
		if err := inst.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) {
			t.Fatalf("expected *plugin.ErrRecreateNeeded, got %v", err)
		}
		if len(client.removedSecrets) != 1 || !client.removedSecrets[0].live || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, []string{"GITHUB_TOKEN"}) {
			t.Fatalf("expected GITHUB_TOKEN live-revoked before ErrRecreateNeeded without host state, got %+v", client.removedSecrets)
		}
	})
}

func TestReconcileDetectsLegacyHarnessChangeFromOpenCodeToPi(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cases := []struct {
		name           string
		legacyJSON     string
		desiredAgentID string
		wantRecreate   string
	}{
		{
			name:           "legacy-harness-opencode-to-pi",
			legacyJSON:     `{"schemaVersion":2,"instance":"proj-h1","isolation":"full","image":"` + microsandbox.DefaultGuestImage + `","harness":"opencode","configRevision":"old"}`,
			desiredAgentID: "pi",
			wantRecreate:   "opencode -> pi",
		},
		{
			name:           "legacy-pre-harness-default-opencode-to-pi",
			legacyJSON:     `{"schemaVersion":2,"instance":"proj-h2","isolation":"full","image":"` + microsandbox.DefaultGuestImage + `","configRevision":"old"}`,
			desiredAgentID: "pi",
			wantRecreate:   "opencode -> pi",
		},
		{
			name:           "legacy-harness-pi-to-opencode",
			legacyJSON:     `{"schemaVersion":2,"instance":"proj-h3","isolation":"full","image":"` + microsandbox.DefaultGuestImage + `","harness":"pi","configRevision":"old"}`,
			desiredAgentID: "opencode",
			wantRecreate:   "pi -> opencode",
		},
		{
			name:           "legacy-pre-harness-default-matches-opencode",
			legacyJSON:     `{"schemaVersion":2,"instance":"proj-h4","isolation":"full","image":"` + microsandbox.DefaultGuestImage + `","configRevision":"old"}`,
			desiredAgentID: "opencode",
			wantRecreate:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			var decoded struct {
				Instance string `json:"instance"`
			}
			if err := json.Unmarshal([]byte(tc.legacyJSON), &decoded); err != nil {
				t.Fatal(err)
			}
			legacyPath := rtutil.InstanceStatePath(stateDir, decoded.Instance)
			if err := os.MkdirAll(filepath.Dir(legacyPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(legacyPath, []byte(tc.legacyJSON), 0o600); err != nil {
				t.Fatal(err)
			}

			client := newFakeMSBClient()
			client.sandboxes[decoded.Instance] = microsandbox.SandboxInfo{Name: decoded.Instance, Status: "running"}
			client.workspaceOwned[decoded.Instance] = true
			client.startScripts[decoded.Instance] = "#!/bin/sh\nset -eu\nexec sleep infinity\n"

			p := microsandbox.New(
				microsandbox.WithClient(client),
				microsandbox.WithTimings(0, 0, time.Second, 1),
				microsandbox.WithOutput(io.Discard, io.Discard),
			)
			inst, err := p.Open(plugins.RuntimeOpenSpec{
				InstanceName: decoded.Instance,
				AgentID:      tc.desiredAgentID,
				StateDir:     stateDir,
				Isolation:    plugins.IsolationFull,
			})
			if err != nil {
				t.Fatalf("Open(): %v", err)
			}
			err = inst.(plugins.Reconciler).Reconcile(ctx)
			if tc.wantRecreate != "" {
				var recErr *plugins.ErrRecreateNeeded
				if !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, tc.wantRecreate) {
					t.Fatalf("Reconcile() = %v, want *plugin.ErrRecreateNeeded containing %q", err, tc.wantRecreate)
				}
				if len(client.modifiedCalls) != 0 || client.stopCalls != 0 {
					t.Fatalf("legacy harness mismatch must not mutate sandbox: modified=%d stop=%d", len(client.modifiedCalls), client.stopCalls)
				}
				return
			}
			if err != nil {
				t.Fatalf("Reconcile(matching legacy opencode): %v", err)
			}
			st, err := rtutil.ReadRuntimeInstanceState(stateDir, microsandbox.PluginID, decoded.Instance)
			if err != nil || st == nil || st.AgentID != "opencode" {
				t.Fatalf("expected migrated state with agentID=opencode, got (%+v, %v)", st, err)
			}
		})
	}
}

func TestReconcileSerializesConcurrentProcessesWithInstanceLock(t *testing.T) {
	t.Parallel()

	t.Run("serializes-overlapping-reconciles-without-stale-overwrite", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-lock"] = microsandbox.SandboxInfo{Name: "proj-lock", Status: "running"}
		client.workspaceOwned["proj-lock"] = true

		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})
		var inCritical int32
		var maxConcurrent int32
		var callNum int32

		client.onModify = func(_ string) {
			cur := atomic.AddInt32(&inCritical, 1)
			defer atomic.AddInt32(&inCritical, -1)
			for {
				prev := atomic.LoadInt32(&maxConcurrent)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxConcurrent, prev, cur) {
					break
				}
			}
			if atomic.AddInt32(&callNum, 1) == 1 {
				close(firstEntered)
				<-releaseFirst
			}
		}

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		instA, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-lock",
			AgentID:      "opencode",
			StateDir:     stateDir,
			Isolation:    plugins.IsolationFull,
			AgentSpec:    plugins.AgentGuestSpec{ConfigDigest: "config-A"},
		})
		if err != nil {
			t.Fatalf("Open(A): %v", err)
		}
		instB, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-lock",
			AgentID:      "opencode",
			StateDir:     stateDir,
			Isolation:    plugins.IsolationFull,
			AgentSpec:    plugins.AgentGuestSpec{ConfigDigest: "config-B"},
		})
		if err != nil {
			t.Fatalf("Open(B): %v", err)
		}

		errA := make(chan error, 1)
		go func() { errA <- instA.(plugins.Reconciler).Reconcile(ctx) }()
		<-firstEntered

		errB := make(chan error, 1)
		go func() { errB <- instB.(plugins.Reconciler).Reconcile(ctx) }()

		// Give B ample time to attempt acquiring the instance lock while A is paused.
		time.Sleep(80 * time.Millisecond)
		if got := atomic.LoadInt32(&callNum); got != 1 {
			t.Fatalf("second reconcile entered ModifyNextStart while first held lock (calls=%d)", got)
		}

		close(releaseFirst)
		if err := <-errA; err != nil {
			t.Fatalf("Reconcile(A): %v", err)
		}
		if err := <-errB; err != nil {
			t.Fatalf("Reconcile(B): %v", err)
		}
		if maxConcurrent != 1 {
			t.Fatalf("max concurrent reconciles in critical section = %d, want 1", maxConcurrent)
		}

		// Reconcile(B) ran strictly after Reconcile(A) finished and wrote state,
		// so a subsequent reconcile for B must be a healthy no-op (zero extra modifies).
		modsAfterB := len(client.modifiedCalls)
		if err := instB.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(B no-op check): %v", err)
		}
		if len(client.modifiedCalls) != modsAfterB {
			t.Fatalf("final state did not reflect second serialized reconcile B (mods before=%d after=%d)", modsAfterB, len(client.modifiedCalls))
		}
	})

	t.Run("external-lock-blocks-reconcile-until-released", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		lock := &rtutil.InstanceLock{Path: rtutil.InstanceLockPath(stateDir, "proj-ext-lock")}
		release, err := lock.Acquire(context.Background())
		if err != nil {
			t.Fatalf("external lock Acquire: %v", err)
		}

		client := newFakeMSBClient()
		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-ext-lock",
			StateDir:     stateDir,
			Isolation:    plugins.IsolationFull,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}

		shortCtx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		if err := inst.(plugins.Reconciler).Reconcile(shortCtx); err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected lock wait to fail with DeadlineExceeded while external lock is held, got %v", err)
		}
		if client.lookupCalls != 0 {
			t.Fatalf("Reconcile must not touch sandbox before acquiring lock (lookupCalls=%d)", client.lookupCalls)
		}

		release()
		if err := inst.(plugins.Reconciler).Reconcile(context.Background()); err != nil {
			t.Fatalf("Reconcile after lock release: %v", err)
		}
	})
}

func TestParsePersistedSecretEnvs(t *testing.T) {
	t.Parallel()

	localV08 := `{
		"kind": "local",
		"spec": {
			"env": [
				{"key": "PLAIN_VAR", "value": "hello"},
				{"key": "GITHUB_TOKEN", "value": "$MSB_GITHUB_TOKEN"}
			],
			"network": {
				"secrets": {
					"secrets": [
						{"env_var": "CODEBOX_PROVIDER_OPENROUTER_API_KEY", "placeholder": "$MSB_CODEBOX_PROVIDER_OPENROUTER_API_KEY"},
						{"env_var": "GITHUB_TOKEN", "placeholder": "$MSB_GITHUB_TOKEN"}
					]
				}
			}
		}
	}`
	got, err := microsandbox.ParsePersistedSecretEnvs(localV08)
	if err != nil {
		t.Fatalf("ParsePersistedSecretEnvs(v0.8): %v", err)
	}
	want := []string{"CODEBOX_PROVIDER_OPENROUTER_API_KEY", "GITHUB_TOKEN"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParsePersistedSecretEnvs = %v, want %v", got, want)
	}

	remoteRedacted := `{"kind":"remote","spec":{"network":{"secrets":[]},"env":[]}}`
	if _, err := microsandbox.ParsePersistedSecretEnvs(remoteRedacted); err == nil {
		t.Fatal("expected fail-closed error on remote/redacted ConfigJSON")
	}
}

func TestRestartRevokesWithdrawnBindingsBeforeErrRecreateNeeded(t *testing.T) {
	// Not parallel: initial Reconcile uses WithHostSecrets.
	ctx := context.Background()

	for _, tc := range []struct {
		name     string
		status   string
		wantLive bool
	}{
		{name: "running-sandbox", status: "running", wantLive: true},
		{name: "stopped-sandbox", status: "stopped", wantLive: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			client := newFakeMSBClient()
			p := microsandbox.New(
				microsandbox.WithClient(client),
				microsandbox.WithTimings(0, 0, time.Second, 1),
				microsandbox.WithOutput(io.Discard, io.Discard),
			)
			instName := "proj-restart-revoke-" + tc.status
			baseSpec := plugins.RuntimeOpenSpec{
				InstanceName: instName,
				StateDir:     stateDir,
				Isolation:    plugins.IsolationFull,
				ResolvedBindings: []plugins.ResolvedSecretBinding{
					{
						Binding: plugins.SecretBinding{
							Kind:       "openai-compatible",
							GuestEnv:   "OPENAI_COMPATIBLE_API_KEY",
							AllowHosts: []string{"api.example.com"},
							Provider:   true,
						},
						Value:  "sk-1",
						Source: "store",
						Store:  "keychain",
					},
					{
						Binding: plugins.SecretBinding{
							Kind:       "github",
							GuestEnv:   "GITHUB_TOKEN",
							AllowHosts: []string{"github.com"},
							Optional:   true,
						},
						Value:  "ghp-1",
						Source: "store",
						Store:  "keychain",
					},
				},
			}
			inst1, err := p.Open(baseSpec)
			if err != nil {
				t.Fatalf("Open(1): %v", err)
			}
			if err := inst1.(plugins.Reconciler).Reconcile(ctx); err != nil {
				t.Fatalf("Reconcile(initial): %v", err)
			}
			if tc.status == "stopped" {
				if err := client.Stop(ctx, instName); err != nil {
					t.Fatal(err)
				}
			}

			// Withdraw GITHUB_TOKEN AND change CPUs (creation-fixed) at the same time,
			// then call Restart. Restart MUST revoke GITHUB_TOKEN before returning ErrRecreateNeeded.
			nextSpec := baseSpec
			nextSpec.ResolvedBindings = baseSpec.ResolvedBindings[:1]
			nextSpec.RuntimeConfig = json.RawMessage(`{"cpus":4}`)
			inst2, err := p.Open(nextSpec)
			if err != nil {
				t.Fatalf("Open(2): %v", err)
			}
			var recErr *plugins.ErrRecreateNeeded
			if err := inst2.Restart(ctx); !errors.As(err, &recErr) {
				t.Fatalf("Restart() = %v, want *plugin.ErrRecreateNeeded", err)
			}
			if len(client.removedSecrets) != 1 || client.removedSecrets[0].live != tc.wantLive || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, []string{"GITHUB_TOKEN"}) {
				t.Fatalf("expected GITHUB_TOKEN revoked (live=%v) before Restart ErrRecreateNeeded, got %+v", tc.wantLive, client.removedSecrets)
			}
		})
	}
}

func TestRevokeCredentialDiscoversInstanceSpecificProviderVarsAndFailsClosedWhenUnreadable(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stateDir := t.TempDir()
	client := newFakeMSBClient()
	client.sandboxes["sb-openrouter"] = microsandbox.SandboxInfo{Name: "sb-openrouter", Status: "running"}
	client.persistedSecrets["sb-openrouter"] = []string{
		"CODEBOX_PROVIDER_OPENROUTER_API_KEY",
		"GITHUB_TOKEN",
	}

	p := microsandbox.New(microsandbox.WithClient(client), microsandbox.WithOutput(io.Discard, io.Discard))

	// 1. Missing host state + canonical provider ref "openai-compatible:openrouter.ai"
	// with only default fallback OPENAI_COMPATIBLE_API_KEY in req.GuestEnvs MUST
	// discover and revoke persisted CODEBOX_PROVIDER_OPENROUTER_API_KEY as well.
	res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:            "openai-compatible:openrouter.ai",
		Store:            "keychain",
		StateDir:         stateDir,
		GuestEnvs:        []string{"OPENAI_COMPATIBLE_API_KEY"},
		AffectsInference: true,
	})
	if err != nil {
		t.Fatalf("RevokeCredential(openrouter): %v", err)
	}
	wantRemoved := []string{"CODEBOX_PROVIDER_OPENROUTER_API_KEY", "OPENAI_COMPATIBLE_API_KEY"}
	if len(client.removedSecrets) != 1 || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, wantRemoved) {
		t.Fatalf("removedSecrets = %+v, want %v", client.removedSecrets, wantRemoved)
	}
	if !reflect.DeepEqual(res.RevokedEnvs, wantRemoved) {
		t.Fatalf("RevokedEnvs = %v, want %v", res.RevokedEnvs, wantRemoved)
	}

	// 2. When host state is absent AND persisted sandbox config cannot be inspected,
	// revocation MUST fail closed rather than removing only the default env and claiming success.
	client.removedSecrets = nil
	client.persistedSecretsErr["sb-openrouter"] = errors.New("configuration redacted")
	if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
		Entry:            "openai-compatible:openrouter.ai",
		Store:            "keychain",
		StateDir:         stateDir,
		GuestEnvs:        []string{"OPENAI_COMPATIBLE_API_KEY"},
		AffectsInference: true,
	}); err == nil || !strings.Contains(err.Error(), "sb-openrouter") {
		t.Fatalf("expected fail-closed refusal when PersistedSecretEnvs fails, got %v", err)
	}
	if len(client.removedSecrets) != 0 {
		t.Fatalf("expected zero removals on fail-closed refusal, got %+v", client.removedSecrets)
	}
}

func TestBackendAdoptionChecksPersistedPortAndCommand(t *testing.T) {
	// Not parallel: subtests with ResolvedBindings use WithHostSecrets.
	ctx := context.Background()
	providerOnly := []plugins.ResolvedSecretBinding{
		{
			Binding: plugins.SecretBinding{
				Kind:       "openai-compatible",
				GuestEnv:   "OPENAI_COMPATIBLE_API_KEY",
				AllowHosts: []string{"api.example.com"},
				Provider:   true,
			},
			Value:  "sk-provider",
			Source: "store",
			Store:  "keychain",
		},
	}

	t.Run("untracked-backend-different-port-rejected-across-reconcile-start-restart", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-be-port"] = microsandbox.SandboxInfo{Name: "proj-be-port", Status: "running"}
		client.workspaceOwned["proj-be-port"] = true
		client.startScripts["proj-be-port"] = "#!/bin/sh\nset -eu\nexec opencode serve --hostname 0.0.0.0 --port 4096\n"
		client.appliedPorts["proj-be-port"] = []plugins.PortMapping{{Host: 4096, Guest: 4096}}
		client.persistedEnv["proj-be-port"] = map[string]string{
			"OPENAI_COMPATIBLE_API_KEY": "$MSB_OPENAI_COMPATIBLE_API_KEY",
			"GITHUB_TOKEN":              "$MSB_GITHUB_TOKEN",
		}

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithHealthProbe(func(context.Context, string, string, string) bool { return false }),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-be-port",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationBackend,
			BackendPort:      5000,
			ResolvedBindings: providerOnly,
			AgentSpec: plugins.AgentGuestSpec{
				ServerEntrypoint: []string{"opencode", "serve", "--hostname", "0.0.0.0", "--port", "5000"},
			},
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}

		var recErr *plugins.ErrRecreateNeeded
		if err := inst.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "4096 -> 5000") || !strings.Contains(recErr.Reason, "5000") {
			t.Fatalf("Reconcile() = %v, want *plugin.ErrRecreateNeeded mentioning 4096 -> 5000", err)
		}
		if len(client.modifiedCalls) != 0 || client.stopCalls != 0 || client.startCalls != 0 {
			t.Fatalf("Reconcile must not mutate backend sandbox on port mismatch: modified=%d stop=%d start=%d",
				len(client.modifiedCalls), client.stopCalls, client.startCalls)
		}
		if len(client.removedSecrets) != 1 || !client.removedSecrets[0].live || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, []string{"GITHUB_TOKEN"}) {
			t.Fatalf("expected withdrawn GITHUB_TOKEN live-revoked before ErrRecreateNeeded, got %+v", client.removedSecrets)
		}
		statePath := rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, "proj-be-port")
		if _, err := os.Stat(statePath); !os.IsNotExist(err) {
			t.Fatalf("Reconcile must not persist port-5000 state over port-4096 sandbox: stat err=%v", err)
		}

		if err := inst.Start(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "4096 -> 5000") {
			t.Fatalf("Start() = %v, want *plugin.ErrRecreateNeeded mentioning 4096 -> 5000", err)
		}
		if _, err := os.Stat(statePath); !os.IsNotExist(err) {
			t.Fatalf("Start must not persist port-5000 state over port-4096 sandbox: stat err=%v", err)
		}

		if err := inst.Restart(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "4096 -> 5000") {
			t.Fatalf("Restart() = %v, want *plugin.ErrRecreateNeeded mentioning 4096 -> 5000", err)
		}
		if client.stopCalls != 0 {
			t.Fatalf("Restart must not stop sandbox on backend port mismatch, stopCalls=%d", client.stopCalls)
		}
	})

	t.Run("untracked-backend-port-mapping-mismatch-with-matching-entrypoint", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-be-map"] = microsandbox.SandboxInfo{Name: "proj-be-map", Status: "running"}
		client.workspaceOwned["proj-be-map"] = true
		client.startScripts["proj-be-map"] = "#!/bin/sh\nset -eu\nexec 'custom-agent' 'serve'\n"
		client.appliedPorts["proj-be-map"] = []plugins.PortMapping{{Host: 4096, Guest: 4096}}

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithHealthProbe(func(context.Context, string, string, string) bool { return true }),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-be-map",
			StateDir:     stateDir,
			Isolation:    plugins.IsolationBackend,
			BackendPort:  5000,
			AgentSpec: plugins.AgentGuestSpec{
				ServerEntrypoint: []string{"custom-agent", "serve"},
			},
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		var recErr *plugins.ErrRecreateNeeded
		if err := inst.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "5000") {
			t.Fatalf("Reconcile() = %v, want *plugin.ErrRecreateNeeded mentioning missing backend port 5000", err)
		}
	})

	t.Run("untracked-backend-script-port-mismatch-despite-port-mapping", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-be-script"] = microsandbox.SandboxInfo{Name: "proj-be-script", Status: "running"}
		client.workspaceOwned["proj-be-script"] = true
		client.startScripts["proj-be-script"] = "#!/bin/sh\nset -eu\nexec opencode serve --hostname 0.0.0.0 --port 4096\n"
		// Port 5000 happened to be published earlier (e.g. as a preview port),
		// but the persisted server command still serves on 4096.
		client.appliedPorts["proj-be-script"] = []plugins.PortMapping{{Host: 4096, Guest: 4096}, {Host: 5000, Guest: 5000}}

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithHealthProbe(func(context.Context, string, string, string) bool { return true }),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-be-script",
			StateDir:     stateDir,
			Isolation:    plugins.IsolationBackend,
			BackendPort:  5000,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		var recErr *plugins.ErrRecreateNeeded
		if err := inst.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) || !strings.Contains(recErr.Reason, "4096 -> 5000") {
			t.Fatalf("Reconcile() = %v, want *plugin.ErrRecreateNeeded mentioning script port 4096 -> 5000", err)
		}
	})

	t.Run("untracked-backend-unreadable-ports-fails-closed", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-be-unreadable"] = microsandbox.SandboxInfo{Name: "proj-be-unreadable", Status: "running"}
		client.workspaceOwned["proj-be-unreadable"] = true
		client.startScripts["proj-be-unreadable"] = "#!/bin/sh\nset -eu\nexec opencode serve --hostname 0.0.0.0 --port 4096\n"
		// appliedPorts entry intentionally absent so AppliedPortMappings returns an error.

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithHealthProbe(func(context.Context, string, string, string) bool { return true }),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-be-unreadable",
			StateDir:     stateDir,
			Isolation:    plugins.IsolationBackend,
			BackendPort:  4096,
			AgentSpec: plugins.AgentGuestSpec{
				ServerEntrypoint: []string{"opencode", "serve", "--hostname", "0.0.0.0", "--port", "4096"},
			},
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		var recErr *plugins.ErrRecreateNeeded
		if err := inst.(plugins.Reconciler).Reconcile(ctx); !errors.As(err, &recErr) {
			t.Fatalf("Reconcile() = %v, want fail-closed *plugin.ErrRecreateNeeded on unreadable ports", err)
		}
	})

	t.Run("untracked-legacy-backend-matching-port-adopts-cleanly", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-be-ok"] = microsandbox.SandboxInfo{Name: "proj-be-ok", Status: "running"}
		client.workspaceOwned["proj-be-ok"] = true
		// Unquoted legacy backend start script format matching plugin ServerEntrypoint argv.
		client.startScripts["proj-be-ok"] = "#!/bin/sh\nset -eu\nexec opencode serve --hostname 0.0.0.0 --port 4096\n"
		client.appliedPorts["proj-be-ok"] = []plugins.PortMapping{{Host: 4096, Guest: 4096}}

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithHealthProbe(func(context.Context, string, string, string) bool { return true }),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-be-ok",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationBackend,
			BackendPort:      4096,
			ResolvedBindings: providerOnly,
			AgentSpec: plugins.AgentGuestSpec{
				ServerEntrypoint: []string{"opencode", "serve", "--hostname", "0.0.0.0", "--port", "4096"},
			},
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}
		if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(matching backend port): %v", err)
		}
		st, err := rtutil.ReadRuntimeInstanceState(stateDir, microsandbox.PluginID, "proj-be-ok")
		if err != nil || st == nil || st.Isolation != string(plugins.IsolationBackend) {
			t.Fatalf("expected persisted backend state after matching adoption, got (%+v, %v)", st, err)
		}
	})
}

func TestStartReusingRunningUntrackedSandboxPreservesUnknownProvenance(t *testing.T) {
	// Not parallel: Start and Reconcile use WithHostSecrets to set process-global
	// CODEBOX_HOST_* transport env vars.
	ctx := context.Background()
	providerOnly := []plugins.ResolvedSecretBinding{
		{
			Binding: plugins.SecretBinding{
				Kind:       "openai-compatible",
				GuestEnv:   "OPENAI_COMPATIBLE_API_KEY",
				AllowHosts: []string{"api.example.com"},
				Provider:   true,
			},
			Value:  "sk-provider",
			Source: "store",
			Store:  "keychain",
		},
	}

	t.Run("running-untracked-sandbox-retains-pending-provenance-for-revoke-and-reconcile", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-start-untracked"] = microsandbox.SandboxInfo{Name: "proj-start-untracked", Status: "running"}
		client.workspaceOwned["proj-start-untracked"] = true
		client.startScripts["proj-start-untracked"] = "#!/bin/sh\nset -eu\nexec sleep infinity\n"
		client.persistedEnv["proj-start-untracked"] = map[string]string{
			"OPENAI_COMPATIBLE_API_KEY": "$MSB_OPENAI_COMPATIBLE_API_KEY",
			"GITHUB_TOKEN":              "$MSB_GITHUB_TOKEN",
		}

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-start-untracked",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationFull,
			ResolvedBindings: providerOnly,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}

		// Start reuses the already-running untracked sandbox without reconciling
		// its proxy bindings, so it MUST NOT fabricate desired state on disk.
		if err := inst.Start(ctx); err != nil {
			t.Fatalf("Start(): %v", err)
		}
		statePath := rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, "proj-start-untracked")
		if _, err := os.Stat(statePath); !os.IsNotExist(err) {
			t.Fatalf("Start on running untracked sandbox must not write host state, stat err=%v", err)
		}
		if len(client.modifiedCalls) != 0 {
			t.Fatalf("expected 0 ModifyNextStart calls on running Start, got %d", len(client.modifiedCalls))
		}

		// RevokeCredential("github") MUST still see unknown/pending provenance
		// and live-revoke GITHUB_TOKEN instead of skipping as VerdictOther.
		revRes, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:     "github",
			Store:     "keychain",
			StateDir:  stateDir,
			GuestEnvs: []string{"GITHUB_TOKEN"},
		})
		if err != nil {
			t.Fatalf("RevokeCredential(github): %v", err)
		}
		if len(client.removedSecrets) != 1 || !client.removedSecrets[0].live || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, []string{"GITHUB_TOKEN"}) {
			t.Fatalf("expected GITHUB_TOKEN live-revoked after Start on untracked sandbox, got %+v", client.removedSecrets)
		}
		if !reflect.DeepEqual(revRes.LiveRevoked, []string{"proj-start-untracked"}) {
			t.Fatalf("LiveRevoked = %v, want [proj-start-untracked]", revRes.LiveRevoked)
		}

		// Subsequent Reconcile MUST NOT take the healthy no-op path; it must
		// refresh credentials (removing GITHUB_TOKEN) and restart before writing state.
		if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(): %v", err)
		}
		if len(client.modifiedCalls) != 1 || client.stopCalls != 1 || client.startCalls != 1 {
			t.Fatalf("expected Reconcile to refresh and restart untracked sandbox, modified=%d stop=%d start=%d",
				len(client.modifiedCalls), client.stopCalls, client.startCalls)
		}
		foundGitHub := false
		for _, env := range client.modifiedCalls[0].secretsRemove {
			if env == "GITHUB_TOKEN" {
				foundGitHub = true
			}
		}
		if !foundGitHub {
			t.Fatalf("expected GITHUB_TOKEN in Reconcile secretsRemove, got %v", client.modifiedCalls[0].secretsRemove)
		}

		// Only AFTER Reconcile finishes cleanly should RevokeCredential("github")
		// classify the sandbox as VerdictOther (zero further removals).
		client.removedSecrets = nil
		if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:     "github",
			Store:     "keychain",
			StateDir:  stateDir,
			GuestEnvs: []string{"GITHUB_TOKEN"},
		}); err != nil {
			t.Fatalf("RevokeCredential(after reconcile): %v", err)
		}
		if len(client.removedSecrets) != 0 {
			t.Fatalf("expected zero removals once reconciled state excludes github, got %+v", client.removedSecrets)
		}
	})

	t.Run("start-fails-closed-on-corrupt-or-unsupported-host-state", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			content string
		}{
			{name: "corrupt-json", content: "{not-json"},
			{name: "future-schema", content: `{"schemaVersion":99,"instance":"proj-bad-state"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stateDir := t.TempDir()
				statePath := rtutil.RuntimeInstanceStatePath(stateDir, microsandbox.PluginID, "proj-bad-state")
				if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(statePath, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}

				client := newFakeMSBClient()
				client.sandboxes["proj-bad-state"] = microsandbox.SandboxInfo{Name: "proj-bad-state", Status: "running"}
				client.workspaceOwned["proj-bad-state"] = true

				p := microsandbox.New(
					microsandbox.WithClient(client),
					microsandbox.WithTimings(0, 0, time.Second, 1),
					microsandbox.WithOutput(io.Discard, io.Discard),
				)
				inst, err := p.Open(plugins.RuntimeOpenSpec{
					InstanceName:     "proj-bad-state",
					StateDir:         stateDir,
					Isolation:        plugins.IsolationFull,
					ResolvedBindings: providerOnly,
				})
				if err != nil {
					t.Fatalf("Open(): %v", err)
				}
				if err := inst.Start(ctx); err == nil {
					t.Fatalf("Start() succeeded with %s state file, want fail-closed error", tc.name)
				}
				got, err := os.ReadFile(statePath)
				if err != nil || string(got) != tc.content {
					t.Fatalf("Start must not overwrite %s state file; got (%q, %v)", tc.name, string(got), err)
				}
			})
		}
	})

	t.Run("interrupted-untracked-reconcile-retains-pending-provenance-until-restart-completes", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		client.sandboxes["proj-adopt-fail"] = microsandbox.SandboxInfo{Name: "proj-adopt-fail", Status: "running"}
		client.workspaceOwned["proj-adopt-fail"] = true
		client.startScripts["proj-adopt-fail"] = "#!/bin/sh\nset -eu\nexec sleep infinity\n"
		client.persistedEnv["proj-adopt-fail"] = map[string]string{
			"OPENAI_COMPATIBLE_API_KEY": "$MSB_OPENAI_COMPATIBLE_API_KEY",
			"GITHUB_TOKEN":              "$MSB_GITHUB_TOKEN",
		}
		client.stopErr = errors.New("stop failed transiently")

		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithTimings(0, 0, time.Second, 1),
			microsandbox.WithOutput(io.Discard, io.Discard),
		)
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-adopt-fail",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationFull,
			ResolvedBindings: providerOnly,
		})
		if err != nil {
			t.Fatalf("Open(): %v", err)
		}

		// Adoption refreshes next-start config then fails on Stop before restart.
		if err := inst.(plugins.Reconciler).Reconcile(ctx); err == nil {
			t.Fatal("expected Reconcile to fail when Stop fails")
		}
		// While restart is pending, live GITHUB_TOKEN is STILL active inside the
		// running sandbox, so RevokeCredential("github") MUST still live-revoke it!
		if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:     "github",
			Store:     "keychain",
			StateDir:  stateDir,
			GuestEnvs: []string{"GITHUB_TOKEN"},
		}); err != nil {
			t.Fatalf("RevokeCredential(during interrupted adoption): %v", err)
		}
		if len(client.removedSecrets) != 1 || !client.removedSecrets[0].live || !reflect.DeepEqual(client.removedSecrets[0].guestEnvs, []string{"GITHUB_TOKEN"}) {
			t.Fatalf("expected GITHUB_TOKEN live-revoked during interrupted adoption, got %+v", client.removedSecrets)
		}

		// Once Stop succeeds, resuming Reconcile finishes the restart and clears PendingBoundEntry.
		client.stopErr = nil
		client.removedSecrets = nil
		if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(resume): %v", err)
		}
		if _, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Entry:     "github",
			Store:     "keychain",
			StateDir:  stateDir,
			GuestEnvs: []string{"GITHUB_TOKEN"},
		}); err != nil {
			t.Fatalf("RevokeCredential(after resume): %v", err)
		}
		if len(client.removedSecrets) != 0 {
			t.Fatalf("expected zero removals after adoption completes cleanly, got %+v", client.removedSecrets)
		}
	})
}

func TestMicrosandboxVerifySealedWorkspaceAndRecover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("VerifySealedWorkspace-enforces-guest-owned-workspace", func(t *testing.T) {
		client := newFakeMSBClient()
		client.sandboxes["proj-seal"] = microsandbox.SandboxInfo{Name: "proj-seal", Status: "running"}
		client.workspaceOwned["proj-seal"] = true
		p := microsandbox.New(microsandbox.WithClient(client), microsandbox.WithOutput(io.Discard, io.Discard))
		inst, err := p.Open(plugins.RuntimeOpenSpec{InstanceName: "proj-seal", StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		checker := inst.(plugins.SealedWorkspaceChecker)
		if err := checker.VerifySealedWorkspace(ctx); err != nil {
			t.Fatalf("VerifySealedWorkspace(owned) = %v, want nil", err)
		}
		client.workspaceMount["proj-seal"] = "/host/project"
		if err := checker.VerifySealedWorkspace(ctx); err == nil || !strings.Contains(err.Error(), "/host/project") {
			t.Fatalf("VerifySealedWorkspace(host-mounted) = %v, want bind-mount refusal", err)
		}
		delete(client.workspaceMount, "proj-seal")
		client.workspaceOwned["proj-seal"] = false
		if err := checker.VerifySealedWorkspace(ctx); err == nil {
			t.Fatal("VerifySealedWorkspace(unowned) = nil, want error")
		}
	})

	t.Run("Recover-boots-stopped-sandbox-with-persisted-refs-and-never-mutates-config", func(t *testing.T) {
		client := newFakeMSBClient()
		client.sandboxes["proj-rec"] = microsandbox.SandboxInfo{Name: "proj-rec", Status: "stopped"}
		client.workspaceOwned["proj-rec"] = true
		client.persistedEnv["proj-rec"] = map[string]string{
			"OPENAI_COMPATIBLE_API_KEY": "$MSB_OPENAI_COMPATIBLE_API_KEY",
		}
		placeholder := "$MSB_DB_URL"
		revokedPH := "$MSB_REVOKED"
		client.persistedSecretRefs["proj-rec"] = []plugins.PersistedSecretRef{
			{
				HostEnv:      "CODEBOX_PROJECT_SECRET_DB_URL",
				AllowedHosts: []string{"db.example.com"},
				Placeholder:  &placeholder,
			},
			{
				HostEnv:      "CODEBOX_PROJECT_SECRET_REVOKED",
				AllowedHosts: []string{"revoked.example.com"},
				Placeholder:  &revokedPH,
			},
		}
		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithOutput(io.Discard, io.Discard),
			microsandbox.WithTimings(0, 0, time.Second, 1),
		)
		var receivedRefs []plugins.PersistedSecretRef
		client.execHandler = func(_, _ string) (plugins.ExecResult, error) {
			return plugins.ExecResult{ExitCode: 0}, nil
		}
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName: "proj-rec",
			StateDir:     t.TempDir(),
			ResolveRecoveryBindings: func(_ context.Context, refs []plugins.PersistedSecretRef) ([]plugins.ResolvedSecretBinding, error) {
				receivedRefs = append([]plugins.PersistedSecretRef(nil), refs...)
				return []plugins.ResolvedSecretBinding{
					{
						Binding: plugins.SecretBinding{
							GuestEnv:    "DB_URL",
							HostEnv:     "CODEBOX_PROJECT_SECRET_DB_URL",
							Placeholder: "$MSB_DB_URL",
							AllowHosts:  []string{"db.example.com"},
						},
						Value: "recovered-secret-value",
					},
					// Host-only inert binding (GuestEnv deliberately empty) for a
					// revoked persisted project secret: WithHostSecrets must still
					// publish HostEnv so the SDK can boot the sandbox for recovery.
					{
						Binding: plugins.SecretBinding{
							HostEnv: "CODEBOX_PROJECT_SECRET_REVOKED",
						},
						Value: "codebox-revoked-inert-placeholder",
					},
					// Empty binding must be ignored cleanly without publishing "CODEBOX_HOST_".
					{},
				}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		// Check HostEnvForBinding honors custom HostEnv override and returns "" when both are empty.
		if got := microsandbox.HostEnvForBinding(plugins.SecretBinding{
			GuestEnv: "DB_URL",
			HostEnv:  "CODEBOX_PROJECT_SECRET_DB_URL",
		}); got != "CODEBOX_PROJECT_SECRET_DB_URL" {
			t.Fatalf("HostEnvForBinding(override) = %q, want CODEBOX_PROJECT_SECRET_DB_URL", got)
		}
		if got := microsandbox.HostEnvForBinding(plugins.SecretBinding{HostEnv: "CODEBOX_PROJECT_SECRET_REVOKED"}); got != "CODEBOX_PROJECT_SECRET_REVOKED" {
			t.Fatalf("HostEnvForBinding(host-only) = %q, want CODEBOX_PROJECT_SECRET_REVOKED", got)
		}
		if got := microsandbox.HostEnvForBinding(plugins.SecretBinding{}); got != "" {
			t.Fatalf("HostEnvForBinding(empty) = %q, want empty", got)
		}

		if err := inst.(plugins.RecoverableInstance).Recover(ctx); err != nil {
			t.Fatalf("Recover(): %v", err)
		}
		if len(receivedRefs) != 2 || receivedRefs[0].HostEnv != "CODEBOX_PROJECT_SECRET_DB_URL" || receivedRefs[1].HostEnv != "CODEBOX_PROJECT_SECRET_REVOKED" {
			t.Fatalf("ResolveRecoveryBindings received %+v", receivedRefs)
		}
		if got := client.seenHostEnv["CODEBOX_PROJECT_SECRET_DB_URL"]; got != "recovered-secret-value" {
			t.Fatalf("Start saw CODEBOX_PROJECT_SECRET_DB_URL = %q, want recovered-secret-value", got)
		}
		if got := client.seenHostEnv["CODEBOX_PROJECT_SECRET_REVOKED"]; got != "codebox-revoked-inert-placeholder" {
			t.Fatalf("Start saw host-only inert CODEBOX_PROJECT_SECRET_REVOKED = %q, want codebox-revoked-inert-placeholder", got)
		}
		if _, stillSet := os.LookupEnv("CODEBOX_PROJECT_SECRET_REVOKED"); stillSet {
			t.Fatal("CODEBOX_PROJECT_SECRET_REVOKED leaked into process env after Recover returned")
		}
		if len(client.modifiedCalls) != 0 {
			t.Fatalf("Recover must never call ModifyNextStart, got %+v", client.modifiedCalls)
		}
		if client.sandboxes["proj-rec"].Status != "running" {
			t.Fatalf("Recover left sandbox status %q, want running", client.sandboxes["proj-rec"].Status)
		}
	})

	t.Run("Recover-fails-closed-on-missing-unsealed-or-legacy-raw-key", func(t *testing.T) {
		client := newFakeMSBClient()
		p := microsandbox.New(microsandbox.WithClient(client), microsandbox.WithOutput(io.Discard, io.Discard))
		inst, err := p.Open(plugins.RuntimeOpenSpec{InstanceName: "proj-missing", StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if err := inst.(plugins.RecoverableInstance).Recover(ctx); err == nil {
			t.Fatal("Recover(missing) = nil, want error")
		}

		// Legacy raw MISTRAL_API_KEY in persisted env must be refused even when ResolvedBindings is empty.
		client.sandboxes["proj-raw"] = microsandbox.SandboxInfo{Name: "proj-raw", Status: "stopped"}
		client.workspaceOwned["proj-raw"] = true
		client.persistedEnv["proj-raw"] = map[string]string{
			"MISTRAL_API_KEY": "sk-plaintext-leak",
		}
		instRaw, err := p.Open(plugins.RuntimeOpenSpec{InstanceName: "proj-raw", StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if err := instRaw.(plugins.RecoverableInstance).Recover(ctx); err == nil || !strings.Contains(err.Error(), "plaintext") {
			t.Fatalf("Recover(raw MISTRAL_API_KEY) = %v, want plaintext refusal", err)
		}
	})
}

func TestMicrosandboxBeforeCreateBindingsUnresolvedAndGitHubOriginRetention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	providerBinding := []plugins.ResolvedSecretBinding{{
		Binding: plugins.SecretBinding{
			Kind:        "openai-compatible",
			GuestEnv:    "OPENAI_COMPATIBLE_API_KEY",
			Placeholder: "$MSB_OPENAI_COMPATIBLE_API_KEY",
			AllowHosts:  []string{"api.openai.com"},
			Provider:    true,
		},
		Value:  "sk-test",
		Source: "store",
		Store:  "file",
	}}
	withGitHub := append(append([]plugins.ResolvedSecretBinding(nil), providerBinding...), plugins.ResolvedSecretBinding{
		Binding: plugins.SecretBinding{
			Kind:        "github",
			GuestEnv:    "GITHUB_TOKEN",
			Placeholder: "$MSB_GITHUB_TOKEN",
			AllowHosts:  []string{"api.github.com", "github.com"},
		},
		Value:  "ghp-test",
		Source: "store",
		Store:  "file",
	})

	t.Run("BeforeCreate-blocks-create-and-protects-existing-sandbox-on-Recreate", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithOutput(io.Discard, io.Discard),
			microsandbox.WithTimings(0, 0, time.Second, 1),
		)

		gateErr := errors.New("approbation requise")
		beforeCreateCalls := 0
		inst, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-gate",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationFull,
			ResolvedBindings: providerBinding,
			BeforeCreate: func(context.Context) error {
				beforeCreateCalls++
				return gateErr
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := inst.(plugins.Reconciler).Reconcile(ctx); !errors.Is(err, gateErr) {
			t.Fatalf("Reconcile(OpCreate with failing BeforeCreate) = %v, want %v", err, gateErr)
		}
		if len(client.createdSpecs) != 0 {
			t.Fatal("Create must not run when BeforeCreate fails")
		}
		if st, err := rtutil.ReadRuntimeInstanceState(stateDir, microsandbox.PluginID, "proj-gate"); err != nil || st != nil {
			t.Fatalf("journal state must not be written before BeforeCreate succeeds: st=%+v err=%v", st, err)
		}

		// Create the instance cleanly first, then verify Recreate runs BeforeCreate
		// BEFORE removing the existing sandbox (never destroying on approval failure).
		instOK, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-gate",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationFull,
			ResolvedBindings: providerBinding,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := instOK.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(create): %v", err)
		}
		beforeCreateCalls = 0
		if err := inst.Recreate(ctx); !errors.Is(err, gateErr) {
			t.Fatalf("Recreate(failing BeforeCreate) = %v, want %v", err, gateErr)
		}
		if beforeCreateCalls != 1 || len(client.removedNames) != 0 {
			t.Fatalf("BeforeCreate must run once before cleanLocked: calls=%d removed=%v", beforeCreateCalls, client.removedNames)
		}

		// Existing instance Reconcile must bypass BeforeCreate.
		beforeCreateCalls = 0
		if err := inst.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(existing no-op) = %v, want nil", err)
		}
		if beforeCreateCalls != 0 {
			t.Fatalf("BeforeCreate must not run for existing instance, got %d calls", beforeCreateCalls)
		}
	})

	t.Run("BindingsUnresolvedError-tolerates-strict-running-noop-and-fails-closed-otherwise", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithOutput(io.Discard, io.Discard),
			microsandbox.WithTimings(0, 0, time.Second, 1),
		)

		// Create a strict-network sandbox with GitHub + OpenAI bindings.
		instCreate, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-transient",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationFull,
			NetworkMode:      plugins.NetworkModeStrict,
			GitHubOrigin:     "https://github.com/owner/repo.git",
			ResolvedBindings: withGitHub,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := instCreate.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(create): %v", err)
		}

		// Simulate transient keychain lock on an already-running strict sandbox:
		// Reconcile must succeed as a no-op without triggering ErrRecreateNeeded
		// or calling ModifyNextStart / RemoveSecrets.
		transientErr := errors.New("keychain locked")
		instTransient, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:            "proj-transient",
			StateDir:                stateDir,
			Isolation:               plugins.IsolationFull,
			NetworkMode:             plugins.NetworkModeStrict,
			GitHubOrigin:            "https://github.com/owner/repo.git",
			BindingsUnresolvedError: transientErr,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := instTransient.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(running no-op under transient store fault) = %v, want nil", err)
		}
		if len(client.modifiedCalls) != 0 || len(client.removedSecrets) != 0 {
			t.Fatalf("transient fault no-op must not mutate secrets: modified=%v removed=%v", client.modifiedCalls, client.removedSecrets)
		}

		// Start, Restart, and Recreate must fail closed immediately with transientErr.
		if err := instTransient.Start(ctx); !errors.Is(err, transientErr) {
			t.Fatalf("Start(unresolved) = %v, want %v", err, transientErr)
		}
		if err := instTransient.Restart(ctx); !errors.Is(err, transientErr) {
			t.Fatalf("Restart(unresolved) = %v, want %v", err, transientErr)
		}
		if err := instTransient.Recreate(ctx); !errors.Is(err, transientErr) {
			t.Fatalf("Recreate(unresolved) = %v, want %v", err, transientErr)
		}

		// Stopped instance Reconcile must also fail closed (OpStartVM needs credentials).
		client.sandboxes["proj-transient"] = microsandbox.SandboxInfo{Name: "proj-transient", Status: "stopped"}
		if err := instTransient.(plugins.Reconciler).Reconcile(ctx); !errors.Is(err, transientErr) {
			t.Fatalf("Reconcile(stopped under transient fault) = %v, want %v", err, transientErr)
		}
	})

	t.Run("GitHubOrigin-recorded-only-when-bound-and-retained-across-revocation", func(t *testing.T) {
		stateDir := t.TempDir()
		client := newFakeMSBClient()
		p := microsandbox.New(
			microsandbox.WithClient(client),
			microsandbox.WithOutput(io.Discard, io.Discard),
			microsandbox.WithTimings(0, 0, time.Second, 1),
		)

		// 1. Without GitHub binding, GitHubOrigin is NOT recorded even if GitHubOrigin is present in spec.
		instNoGH, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-gh-origin",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationFull,
			NetworkMode:      plugins.NetworkModeOpen,
			GitHubOrigin:     "https://github.com/owner/one.git",
			ResolvedBindings: providerBinding,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := instNoGH.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(no github): %v", err)
		}
		st, err := rtutil.ReadRuntimeInstanceState(stateDir, microsandbox.PluginID, "proj-gh-origin")
		if err != nil || st == nil {
			t.Fatalf("ReadRuntimeInstanceState: st=%+v err=%v", st, err)
		}
		if st.GitHubOrigin != "" {
			t.Fatalf("GitHubOrigin without GitHub binding = %q, want empty", st.GitHubOrigin)
		}

		// 2. Approving GitHub records GitHubOrigin.
		instGH, err := p.Open(plugins.RuntimeOpenSpec{
			InstanceName:     "proj-gh-origin",
			StateDir:         stateDir,
			Isolation:        plugins.IsolationFull,
			NetworkMode:      plugins.NetworkModeOpen,
			GitHubOrigin:     "https://github.com/owner/one.git",
			ResolvedBindings: withGitHub,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := instGH.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(with github): %v", err)
		}
		st, err = rtutil.ReadRuntimeInstanceState(stateDir, microsandbox.PluginID, "proj-gh-origin")
		if err != nil || st == nil || st.GitHubOrigin != "https://github.com/owner/one.git" {
			t.Fatalf("GitHubOrigin after approval = %+v (err=%v)", st, err)
		}

		// 3. Revoking GitHub removes GITHUB_TOKEN binding while RETAINING recorded GitHubOrigin.
		if err := instNoGH.(plugins.Reconciler).Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile(after github revoke): %v", err)
		}
		st, err = rtutil.ReadRuntimeInstanceState(stateDir, microsandbox.PluginID, "proj-gh-origin")
		if err != nil || st == nil || st.GitHubOrigin != "https://github.com/owner/one.git" {
			t.Fatalf("GitHubOrigin must be retained across GitHub revocation, got %+v (err=%v)", st, err)
		}
	})
}

func TestMicrosandboxExecShellStdinAndParsePersistedSecretRefs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	client := newFakeMSBClient()
	client.sandboxes["proj-stdin"] = microsandbox.SandboxInfo{Name: "proj-stdin", Status: "running"}
	var capturedScript string
	var capturedStdin string
	client.execStdinHandler = func(_, script string, stdin []byte) (plugins.ExecResult, error) {
		capturedScript = script
		capturedStdin = string(stdin)
		return plugins.ExecResult{Stdout: "verified", ExitCode: 0}, nil
	}
	p := microsandbox.New(microsandbox.WithClient(client), microsandbox.WithOutput(io.Discard, io.Discard))
	inst, err := p.Open(plugins.RuntimeOpenSpec{InstanceName: "proj-stdin", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := inst.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	se, ok := sess.(plugins.StdinExecutor)
	if !ok {
		t.Fatal("msbSession must implement plugin.StdinExecutor")
	}
	res, err := se.ExecShellStdin(ctx, "sha256sum -c", []byte("deadbeef  /workspace/.env\n"))
	if err != nil || res.Stdout != "verified" || capturedScript != "sha256sum -c" || capturedStdin != "deadbeef  /workspace/.env\n" {
		t.Fatalf("ExecShellStdin = (%+v, %v) script=%q stdin=%q", res, err, capturedScript, capturedStdin)
	}

	// ParsePersistedSecretRefs covers exact, wildcard, "any" -> "*", skips non-env sources,
	// and fails closed on unrecognized host pattern variants or redacted/remote configs.
	refs, err := microsandbox.ParsePersistedSecretRefs(`{
		"network": {
			"secrets": {
				"secrets": [
					{
						"env_var": "OPENAI_COMPATIBLE_API_KEY",
						"source": {"kind": "env", "var": "CODEBOX_HOST_OPENAI_COMPATIBLE_API_KEY"},
						"placeholder": "$MSB_OPENAI_COMPATIBLE_API_KEY",
						"allowed_hosts": [
							{"exact": "api.openai.com"},
							{"wildcard": "*.openai.com"},
							"any"
						]
					},
					{
						"env_var": "IGNORED_INLINE",
						"source": {"kind": "inline", "var": "IGNORED"},
						"placeholder": "$MSB_IGNORED",
						"allowed_hosts": [{"exact": "example.com"}]
					}
				]
			}
		}
	}`)
	if err != nil {
		t.Fatalf("ParsePersistedSecretRefs(valid): %v", err)
	}
	if len(refs) != 1 || refs[0].HostEnv != "CODEBOX_HOST_OPENAI_COMPATIBLE_API_KEY" || refs[0].Placeholder == nil || *refs[0].Placeholder != "$MSB_OPENAI_COMPATIBLE_API_KEY" || !reflect.DeepEqual(refs[0].AllowedHosts, []string{"api.openai.com", "*.openai.com", "*"}) {
		t.Fatalf("ParsePersistedSecretRefs = %+v", refs)
	}
	if _, err := microsandbox.ParsePersistedSecretRefs(`{"network":{"secrets":{"secrets":[{"env_var":"FOO","source":{"kind":"env","var":"H"},"placeholder":"$MSB_FOO","allowed_hosts":["bogus-variant"]}]}}}`); err == nil {
		t.Fatal("ParsePersistedSecretRefs(unknown host pattern variant) = nil, want error")
	}
	if _, err := microsandbox.ParsePersistedSecretRefs(`{"kind":"redacted","spec":{}}`); err == nil {
		t.Fatal("ParsePersistedSecretRefs(redacted) = nil, want error")
	}
}
