package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

type fakeRuntimePlugin struct {
	meta   PluginMeta
	caps   RuntimeCapabilities
	fields []FieldSpec
}

func (f fakeRuntimePlugin) Meta() PluginMeta                                   { return f.meta }
func (f fakeRuntimePlugin) Capabilities() RuntimeCapabilities                  { return f.caps }
func (f fakeRuntimePlugin) ConfigFields() []FieldSpec                          { return f.fields }
func (f fakeRuntimePlugin) CheckInstalled(context.Context) (bool, string)      { return true, "" }
func (f fakeRuntimePlugin) GuestLoopbackURL(int) (string, error)               { return "", nil }
func (f fakeRuntimePlugin) Open(RuntimeOpenSpec) (RuntimeInstance, error)      { return nil, nil }
func (f fakeRuntimePlugin) RunningInstances(context.Context) ([]string, error) { return nil, nil }
func (f fakeRuntimePlugin) StopInstance(context.Context, string) error         { return nil }
func (f fakeRuntimePlugin) RevokeCredential(context.Context, RevokeRequest) (RevokeResult, error) {
	return RevokeResult{}, nil
}

type fakeAgentPlugin struct {
	meta   PluginMeta
	caps   AgentCapabilities
	fields []FieldSpec
}

func (f fakeAgentPlugin) Meta() PluginMeta                         { return f.meta }
func (f fakeAgentPlugin) Capabilities() AgentCapabilities          { return f.caps }
func (f fakeAgentPlugin) ConfigFields() []FieldSpec                { return f.fields }
func (f fakeAgentPlugin) ValidateSelection(AgentRenderInput) error { return nil }
func (f fakeAgentPlugin) DefaultModel([]InferenceEndpoint) string  { return "" }
func (f fakeAgentPlugin) BuildGuestSpec(AgentRenderInput) (AgentGuestSpec, error) {
	return AgentGuestSpec{}, nil
}
func (f fakeAgentPlugin) DiscoverTrustInputs(string) ([]TrustInput, error) { return nil, nil }
func (f fakeAgentPlugin) LaunchInteractive(context.Context, GuestSession, AgentRenderInput) error {
	return nil
}
func (f fakeAgentPlugin) ACPCommand(AgentRenderInput) (string, []string, error) {
	return "", nil, nil
}

type fakeProviderPlugin struct {
	meta   PluginMeta
	caps   ProviderCapabilities
	fields []FieldSpec
}

func (f fakeProviderPlugin) Meta() PluginMeta                   { return f.meta }
func (f fakeProviderPlugin) Capabilities() ProviderCapabilities { return f.caps }
func (f fakeProviderPlugin) ConfigFields() []FieldSpec          { return f.fields }
func (f fakeProviderPlugin) Resolve(ProviderInstanceConfig) (InferenceEndpoint, error) {
	return InferenceEndpoint{}, nil
}
func (f fakeProviderPlugin) VerifyCredential(context.Context, InferenceEndpoint, string, *http.Client) error {
	return nil
}
func (f fakeProviderPlugin) ListModels(context.Context, InferenceEndpoint, string, CatalogCache, *http.Client) ([]ModelSpec, error) {
	return nil, nil
}

type fakeStorePlugin struct {
	meta     PluginMeta
	caps     CredentialStoreCapabilities
	priority int
	fields   []FieldSpec
}

func (f fakeStorePlugin) Meta() PluginMeta                              { return f.meta }
func (f fakeStorePlugin) Capabilities() CredentialStoreCapabilities     { return f.caps }
func (f fakeStorePlugin) Priority() int                                 { return f.priority }
func (f fakeStorePlugin) ConfigFields() []FieldSpec                     { return f.fields }
func (f fakeStorePlugin) Open(json.RawMessage) (CredentialStore, error) { return nil, nil }

type fakeSourcePlugin struct {
	meta   PluginMeta
	caps   ProjectSecretSourceCapabilities
	fields []FieldSpec
}

func (f fakeSourcePlugin) Meta() PluginMeta                              { return f.meta }
func (f fakeSourcePlugin) Capabilities() ProjectSecretSourceCapabilities { return f.caps }
func (f fakeSourcePlugin) ConfigFields() []FieldSpec                     { return f.fields }
func (f fakeSourcePlugin) Open(context.Context, json.RawMessage, CredentialStore, *http.Client) (ProjectSecretValueSource, error) {
	return nil, nil
}

func validRuntime(id string, platforms ...string) fakeRuntimePlugin {
	return fakeRuntimePlugin{
		meta: PluginMeta{ID: id, DisplayName: id, Platforms: platforms},
		caps: RuntimeCapabilities{
			WorkspaceMode:   WorkspaceSealed,
			SecretTransport: SecretTransportProxy,
		},
	}
}

func validAgent(id string, platforms ...string) fakeAgentPlugin {
	return fakeAgentPlugin{
		meta: PluginMeta{ID: id, DisplayName: id, Platforms: platforms},
		caps: AgentCapabilities{SupportedProtocols: []WireProtocol{ProtocolOpenAICompletions}},
	}
}

func TestRegistryRegistrationValidation(t *testing.T) {
	t.Parallel()

	reg := NewRegistry(WithGOOS("linux"))

	if err := reg.RegisterRuntime(nil); err == nil {
		t.Fatal("expected error for nil runtime")
	}
	if err := reg.RegisterAgent(nil); err == nil {
		t.Fatal("expected error for nil agent")
	}
	if err := reg.RegisterProvider(nil); err == nil {
		t.Fatal("expected error for nil provider")
	}
	if err := reg.RegisterCredentialStore(nil); err == nil {
		t.Fatal("expected error for nil credential store")
	}
	if err := reg.RegisterSecretSource(nil); err == nil {
		t.Fatal("expected error for nil secret source")
	}

	// Missing workspace mode / secret transport must fail closed.
	if err := reg.RegisterRuntime(fakeRuntimePlugin{
		meta: PluginMeta{ID: "bad-rt", DisplayName: "Bad"},
	}); err == nil {
		t.Fatal("expected error for runtime without workspace mode")
	}
	if err := reg.RegisterRuntime(fakeRuntimePlugin{
		meta: PluginMeta{ID: "bad-rt2", DisplayName: "Bad"},
		caps: RuntimeCapabilities{WorkspaceMode: WorkspaceSealed},
	}); err == nil {
		t.Fatal("expected error for runtime without secret transport")
	}
	// No secret value may ever enter a guest: every transport other than the
	// host-side proxy (including the retired plaintext mode) is rejected and
	// never becomes resolvable.
	for i, mode := range []SecretTransportMode{"plaintext", "file", "env", "PROXY", "proxy "} {
		id := fmt.Sprintf("non-proxy-rt-%d", i)
		err := reg.RegisterRuntime(fakeRuntimePlugin{
			meta: PluginMeta{ID: id, DisplayName: "NonProxy"},
			caps: RuntimeCapabilities{WorkspaceMode: WorkspaceSealed, SecretTransport: mode},
		})
		if err == nil || !strings.Contains(err.Error(), "unsupported secret transport") {
			t.Fatalf("RegisterRuntime(transport %q) err = %v, want unsupported secret transport", mode, err)
		}
		if _, lookupErr := reg.Runtime(id); lookupErr == nil {
			t.Fatalf("runtime with transport %q must not be registered", mode)
		}
	}
	for _, mode := range []WorkspaceMode{WorkspaceSealed, WorkspaceMounted} {
		if err := reg.RegisterRuntime(fakeRuntimePlugin{
			meta: PluginMeta{ID: "proxy-rt-" + string(mode), DisplayName: "Proxy"},
			caps: RuntimeCapabilities{WorkspaceMode: mode, SecretTransport: SecretTransportProxy},
		}); err != nil {
			t.Fatalf("RegisterRuntime(proxy, %s): %v", mode, err)
		}
	}

	// Agent without protocols or with unknown protocol must fail closed.
	if err := reg.RegisterAgent(fakeAgentPlugin{
		meta: PluginMeta{ID: "no-proto", DisplayName: "NoProto"},
	}); err == nil {
		t.Fatal("expected error for agent with no protocols")
	}
	if err := reg.RegisterAgent(fakeAgentPlugin{
		meta: PluginMeta{ID: "bad-proto", DisplayName: "BadProto"},
		caps: AgentCapabilities{SupportedProtocols: []WireProtocol{"unknown"}},
	}); err == nil {
		t.Fatal("expected error for agent with unknown protocol")
	}

	// Invalid field spec rejected on registration.
	if err := reg.RegisterProvider(fakeProviderPlugin{
		meta:   PluginMeta{ID: "bad-fields", DisplayName: "BadFields"},
		fields: []FieldSpec{{Key: "secret", Label: "Key", Kind: FieldSecret, Default: "leaked"}},
	}); err == nil {
		t.Fatal("expected error for provider with default secret value")
	}

	// Duplicate IDs rejected per axis.
	if err := reg.RegisterRuntime(validRuntime("microsandbox")); err != nil {
		t.Fatalf("first RegisterRuntime: %v", err)
	}
	if err := reg.RegisterRuntime(validRuntime("microsandbox")); err == nil {
		t.Fatal("expected duplicate runtime ID error")
	}
	if err := reg.RegisterAgent(validAgent("opencode")); err != nil {
		t.Fatalf("first RegisterAgent: %v", err)
	}
	if err := reg.RegisterAgent(validAgent("opencode")); err == nil {
		t.Fatal("expected duplicate agent ID error")
	}
	if err := reg.RegisterProvider(fakeProviderPlugin{meta: PluginMeta{ID: "openai-compatible", DisplayName: "OpenAI Compatible"}}); err != nil {
		t.Fatalf("first RegisterProvider: %v", err)
	}
	if err := reg.RegisterProvider(fakeProviderPlugin{meta: PluginMeta{ID: "openai-compatible", DisplayName: "Duplicate"}}); err == nil {
		t.Fatal("expected duplicate provider ID error")
	}
	if err := reg.RegisterCredentialStore(fakeStorePlugin{meta: PluginMeta{ID: "file", DisplayName: "File"}}); err != nil {
		t.Fatalf("first RegisterCredentialStore: %v", err)
	}
	if err := reg.RegisterCredentialStore(fakeStorePlugin{meta: PluginMeta{ID: "file", DisplayName: "Dup"}}); err == nil {
		t.Fatal("expected duplicate store ID error")
	}
	if err := reg.RegisterSecretSource(fakeSourcePlugin{meta: PluginMeta{ID: "local", DisplayName: "Local"}}); err != nil {
		t.Fatalf("first RegisterSecretSource: %v", err)
	}
	if err := reg.RegisterSecretSource(fakeSourcePlugin{meta: PluginMeta{ID: "local", DisplayName: "Dup"}}); err == nil {
		t.Fatal("expected duplicate secret source ID error")
	}
}

func TestRegistryPlatformFilteringAndDefaultFallbacks(t *testing.T) {
	t.Parallel()

	// On Windows, posix-rt is filtered out while microsandbox stays available.
	winReg := NewRegistry(
		WithGOOS("windows"),
		WithDefaults(BuildDefaults{
			Runtime:      "posix-rt",          // registered but unsupported on windows -> must fall back
			Agent:        "missing-agent",     // absent from build -> must fall back
			Provider:     "openai-compatible", // registered -> must win
			SecretSource: "gateway",           // absent from build -> must fall back to local
		}),
	)
	if err := winReg.Validate(); err != nil {
		t.Fatalf("winReg.Validate(): %v", err)
	}

	mustNoErr(t, winReg.RegisterRuntime(validRuntime("posix-rt", "darwin", "linux")))
	mustNoErr(t, winReg.RegisterRuntime(validRuntime("microsandbox")))
	mustNoErr(t, winReg.RegisterAgent(validAgent("pi")))
	mustNoErr(t, winReg.RegisterAgent(validAgent("opencode")))
	mustNoErr(t, winReg.RegisterProvider(fakeProviderPlugin{meta: PluginMeta{ID: "mistral", DisplayName: "Mistral"}}))
	mustNoErr(t, winReg.RegisterProvider(fakeProviderPlugin{meta: PluginMeta{ID: "openai-compatible", DisplayName: "OpenAI Compatible"}}))
	mustNoErr(t, winReg.RegisterSecretSource(fakeSourcePlugin{meta: PluginMeta{ID: "local", DisplayName: "Local"}}))

	// Runtimes returns only OS-compatible plugins; AllRuntimes returns everything.
	if got := len(winReg.Runtimes()); got != 1 {
		t.Fatalf("len(Runtimes) on windows = %d, want 1", got)
	}
	if got := len(winReg.AllRuntimes()); got != 2 {
		t.Fatalf("len(AllRuntimes) = %d, want 2", got)
	}

	// Explicit lookup of OS-unsupported plugin distinguishes platform mismatch from unknown ID.
	_, err := winReg.Runtime("posix-rt")
	if err == nil || !strings.Contains(err.Error(), "windows") || !strings.Contains(err.Error(), "microsandbox") {
		t.Fatalf("Runtime(posix-rt) on windows err = %v, want windows + microsandbox hint", err)
	}

	// Unknown lookup lists available plugins.
	_, err = winReg.Runtime("docker")
	if err == nil || !strings.Contains(err.Error(), "unknown") || !strings.Contains(err.Error(), "microsandbox") {
		t.Fatalf("Runtime(docker) err = %v, want unknown + microsandbox", err)
	}

	// DefaultRuntime falls back from OS-unsupported default ("posix-rt") to first OS-compatible ("microsandbox").
	rt, err := winReg.ResolveRuntime("")
	if err != nil || rt.Meta().ID != "microsandbox" {
		t.Fatalf("ResolveRuntime('') = (%v, %v), want microsandbox", rt, err)
	}

	// DefaultAgent falls back from uncompiled default ("missing-agent") to first registered ("pi").
	ag, err := winReg.ResolveAgent("")
	if err != nil || ag.Meta().ID != "pi" {
		t.Fatalf("ResolveAgent('') = (%v, %v), want pi", ag, err)
	}

	// DefaultProvider honors explicit compiled-in default ("openai-compatible") over registration order ("mistral").
	pr, err := winReg.DefaultProvider()
	if err != nil || pr.Meta().ID != "openai-compatible" {
		t.Fatalf("DefaultProvider() = (%v, %v), want openai-compatible", pr, err)
	}

	// DefaultSecretSource falls back to "local" when "gateway" is not compiled in.
	src, err := winReg.ResolveSecretSource("")
	if err != nil || src.Meta().ID != "local" {
		t.Fatalf("ResolveSecretSource('') = (%v, %v), want local", src, err)
	}

	// Mutating returned slice must not mutate registry internals.
	all := winReg.AllRuntimes()
	all[0] = nil
	if winReg.AllRuntimes()[0] == nil {
		t.Fatal("mutating AllRuntimes() slice corrupted internal registry state")
	}
}

func TestRegistryCredentialStorePrioritySelection(t *testing.T) {
	t.Parallel()

	reg := NewRegistry(WithGOOS("darwin"))
	mustNoErr(t, reg.RegisterCredentialStore(fakeStorePlugin{
		meta:     PluginMeta{ID: "file", DisplayName: "File"},
		priority: 10,
	}))
	mustNoErr(t, reg.RegisterCredentialStore(fakeStorePlugin{
		meta:     PluginMeta{ID: "wincred", DisplayName: "WinCred", Platforms: []string{"windows"}},
		priority: 100,
	}))
	mustNoErr(t, reg.RegisterCredentialStore(fakeStorePlugin{
		meta:     PluginMeta{ID: "keychain", DisplayName: "Keychain", Platforms: []string{"darwin"}},
		priority: 100,
	}))

	// Highest-priority OS-compatible store wins even when registered after "file".
	got, err := reg.DefaultCredentialStore()
	if err != nil || got.Meta().ID != "keychain" {
		t.Fatalf("DefaultCredentialStore() on darwin = (%v, %v), want keychain", got, err)
	}

	// Explicit BuildDefaults.CredentialStore overrides priority when available.
	regExplicit := NewRegistry(
		WithGOOS("darwin"),
		WithDefaults(BuildDefaults{CredentialStore: "file"}),
	)
	mustNoErr(t, regExplicit.RegisterCredentialStore(fakeStorePlugin{meta: PluginMeta{ID: "file", DisplayName: "File"}, priority: 10}))
	mustNoErr(t, regExplicit.RegisterCredentialStore(fakeStorePlugin{meta: PluginMeta{ID: "keychain", DisplayName: "Keychain", Platforms: []string{"darwin"}}, priority: 100}))

	got, err = regExplicit.ResolveCredentialStore("")
	if err != nil || got.Meta().ID != "file" {
		t.Fatalf("explicit default CredentialStore = (%v, %v), want file", got, err)
	}
}

func TestRegistryEmptyAndInvalidDefaults(t *testing.T) {
	t.Parallel()

	empty := NewRegistry(WithGOOS("linux"))
	if _, err := empty.DefaultRuntime(); err == nil {
		t.Fatal("expected error when no runtime is registered")
	}
	if _, err := empty.DefaultAgent(); err == nil {
		t.Fatal("expected error when no agent is registered")
	}
	if _, err := empty.DefaultProvider(); err == nil {
		t.Fatal("expected error when no provider is registered")
	}
	if _, err := empty.DefaultCredentialStore(); err == nil {
		t.Fatal("expected error when no credential store is registered")
	}
	if _, err := empty.DefaultSecretSource(); err == nil {
		t.Fatal("expected error when no secret source is registered")
	}

	badDefault := NewRegistry(WithDefaults(BuildDefaults{Runtime: "INVALID ID"}))
	if err := badDefault.Validate(); err == nil {
		t.Fatal("expected Validate() error for malformed BuildDefaults.Runtime")
	}
}

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
