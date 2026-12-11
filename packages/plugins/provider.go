package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// WireProtocol identifies the HTTP inference API format spoken by a provider
// endpoint and understood by coding agent plugins.
type WireProtocol string

const (
	ProtocolOpenAICompletions WireProtocol = "openai-completions"
	ProtocolOpenAIResponses   WireProtocol = "openai-responses"
	ProtocolAnthropicMessages WireProtocol = "anthropic-messages"
)

// Valid reports whether p is a known wire protocol.
func (p WireProtocol) Valid() bool {
	switch p {
	case ProtocolOpenAICompletions, ProtocolOpenAIResponses, ProtocolAnthropicMessages:
		return true
	default:
		return false
	}
}

// ProviderCapabilities declares behavioral and security properties of an
// inference provider plugin so core policy and wizards handle it generically.
type ProviderCapabilities struct {
	// MultiInstance reports whether multiple configured instances of this
	// provider plugin may coexist (for example two openai-compatible endpoints).
	MultiInstance bool
	// FixedEndpoint forbids custom BaseURL overrides in settings or manifests.
	FixedEndpoint bool
	// RequiresAPIKey reports whether the provider needs a host credential.
	RequiresAPIKey bool
	// RequiresHostLoop reports whether the provider connects to a host-local
	// loopback service and therefore needs RuntimeCapabilities.SupportsHostLoopback.
	RequiresHostLoop bool
	// CuratedCatalog reports whether the provider ships curated model metadata
	// alongside live catalog discovery.
	CuratedCatalog bool
}

// ProviderInstanceConfig is the persisted, secret-free configuration of one
// configured inference provider instance.
type ProviderInstanceConfig struct {
	// ID is the unique instance key referenced by model selections
	// ("<id>/<model>"). For single-instance providers it matches Kind.
	ID string `json:"id"`
	// Kind is the registered ProviderPlugin ID (e.g. "openai-compatible",
	// "mistral", "local").
	Kind string `json:"kind"`
	// Name is the user-visible display name for this instance.
	Name string `json:"name,omitempty"`
	// BaseURL overrides the endpoint URL when the provider allows it.
	BaseURL string `json:"baseURL,omitempty"`
	// CredentialRef names an entry in the host CredentialStore, never a secret
	// value. Core enforces host-bound credential references where required.
	CredentialRef string `json:"credentialRef,omitempty"`
	// Config holds optional provider-plugin-specific JSON settings.
	Config json.RawMessage `json:"config,omitempty"`
}

// ModelCapabilities describes optional model features and compatibility quirks
// so agent plugins can filter or configure models without hardcoding provider
// or model names.
//
// Zero-value safety: StreamingToolCallsUnreliable defaults to false so live
// catalog models without curated quirk metadata remain selectable unless
// explicitly marked unreliable.
type ModelCapabilities struct {
	Vision                       bool
	Reasoning                    bool
	StreamingToolCallsUnreliable bool
	StreamingToolCallsNote       string
	RequestParams                map[string]any
}

// SupportsStreamingToolCalls reports whether the model is compatible with
// agents that rely on reliable streaming tool calls.
func (c ModelCapabilities) SupportsStreamingToolCalls() bool {
	return !c.StreamingToolCallsUnreliable
}

// ModelSpec describes one selectable model exposed by an InferenceEndpoint.
type ModelSpec struct {
	// Alias is the stable user/config identifier (empty means APIModelID).
	Alias string
	// APIModelID is the upstream identifier sent on the wire.
	APIModelID string
	// Name is the human-readable label for pickers.
	Name string
	// Description is an optional concise description.
	Description string
	// Context is the context window token limit (0 means unknown, never fabricated).
	Context int
	// Output is the max output token limit (0 means unknown, never fabricated).
	Output int
	// Default marks a preferred default model when the user has not picked one.
	Default bool
	// Capabilities carries optional feature flags and compatibility notes.
	Capabilities ModelCapabilities
}

// EffectiveID returns the canonical model identifier used in "<instance>/<id>"
// references.
func (m ModelSpec) EffectiveID() string {
	if id := strings.TrimSpace(m.Alias); id != "" {
		return id
	}
	return strings.TrimSpace(m.APIModelID)
}

// InferenceEndpoint is the provider-agnostic intermediate representation (IR)
// produced by ProviderPlugin.Resolve and consumed by core bindings and coding
// agent plugins. It never carries raw secret values.
type InferenceEndpoint struct {
	InstanceID     string
	Kind           string
	DisplayName    string
	Protocol       WireProtocol
	HostBaseURL    string
	GuestBaseURL   string
	LocalPort      int
	AllowHosts     []string
	GuestAPIKeyEnv string
	RequiresKey    bool
	CredentialRef  string
	Models         []ModelSpec
}

// FindModel looks up a model within this endpoint by alias or wire APIModelID.
func (e InferenceEndpoint) FindModel(id string) (ModelSpec, bool) {
	target := strings.TrimSpace(id)
	if target == "" {
		return ModelSpec{}, false
	}
	for _, m := range e.Models {
		if m.EffectiveID() == target || (m.APIModelID != "" && m.APIModelID == target) {
			return m, true
		}
	}
	return ModelSpec{}, false
}

// ResolveModelRef resolves a "<instanceID>/<modelID>" reference against a set
// of endpoints. Using strings.Cut preserves slashes inside upstream model IDs
// such as "openrouter/anthropic/claude-sonnet-4".
func ResolveModelRef(endpoints []InferenceEndpoint, ref string) (InferenceEndpoint, ModelSpec, bool) {
	instanceID, modelID, ok := strings.Cut(strings.TrimSpace(ref), "/")
	if !ok || instanceID == "" || modelID == "" {
		return InferenceEndpoint{}, ModelSpec{}, false
	}
	for _, ep := range endpoints {
		if ep.InstanceID != instanceID {
			continue
		}
		if m, found := ep.FindModel(modelID); found {
			return ep, m, true
		}
		return ep, ModelSpec{}, false
	}
	return InferenceEndpoint{}, ModelSpec{}, false
}

// CatalogCache stores last-known-good non-secret model catalog responses on the
// host so transient network failures do not wipe usable selections.
type CatalogCache interface {
	Read(ctx context.Context, key string) ([]byte, bool, error)
	Write(ctx context.Context, key string, data []byte) error
}

// ProviderPlugin integrates one inference provider kind (such as
// openai-compatible, mistral, or local) into codebox.
type ProviderPlugin interface {
	Meta() PluginMeta
	Capabilities() ProviderCapabilities
	ConfigFields() []FieldSpec

	// Resolve validates an instance configuration and emits a normalized
	// InferenceEndpoint carrying no raw secret values. Core separately enforces
	// disjoint AllowHosts and host-bound CredentialRef invariants across all
	// configured instances.
	Resolve(cfg ProviderInstanceConfig) (InferenceEndpoint, error)

	// VerifyCredential probes endpoint reachability and authentication using
	// apiKey (empty when !Capabilities().RequiresAPIKey). Implementations must
	// never include apiKey in returned errors.
	VerifyCredential(ctx context.Context, ep InferenceEndpoint, apiKey string, httpClient *http.Client) error

	// ListModels fetches or filters selectable models for ep. Implementations
	// must never persist or log apiKey.
	ListModels(ctx context.Context, ep InferenceEndpoint, apiKey string, cache CatalogCache, httpClient *http.Client) ([]ModelSpec, error)
}
