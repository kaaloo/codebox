package openaicompat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOpenAICompatRegisterAndResolve(t *testing.T) {
	t.Parallel()

	p := New()
	reg := plugin.NewRegistry()
	if err := reg.RegisterProvider(p); err != nil {
		t.Fatalf("RegisterProvider(openaicompat): %v", err)
	}

	// Default instance uses OPENAI_COMPATIBLE_API_KEY and openai-completions.
	ep, err := p.Resolve(plugin.ProviderInstanceConfig{
		Kind:          ID,
		Name:          "Passerelle IA",
		BaseURL:       "https://api.example.org/v1/",
		CredentialRef: "openai-compatible:api.example.org",
	})
	if err != nil {
		t.Fatalf("Resolve default: %v", err)
	}
	if ep.InstanceID != ID || ep.GuestAPIKeyEnv != DefaultAPIKeyEnv || ep.Protocol != plugin.ProtocolOpenAICompletions {
		t.Fatalf("unexpected default endpoint: %+v", ep)
	}
	if ep.HostBaseURL != "https://api.example.org/v1" || len(ep.AllowHosts) != 1 || ep.AllowHosts[0] != "api.example.org" {
		t.Fatalf("unexpected host/baseURL: %+v", ep)
	}

	// Named multi-instance derives collision-free env var and supports openai-responses protocol.
	ep2, err := p.Resolve(plugin.ProviderInstanceConfig{
		ID:      "openrouter",
		Kind:    ID,
		Name:    "OpenRouter",
		BaseURL: "https://openrouter.ai/api/v1",
		Config:  json.RawMessage(`{"protocol":"openai-responses"}`),
	})
	if err != nil {
		t.Fatalf("Resolve named instance: %v", err)
	}
	if ep2.InstanceID != "openrouter" || ep2.GuestAPIKeyEnv != "CODEBOX_PROVIDER_OPENROUTER_API_KEY" || ep2.Protocol != plugin.ProtocolOpenAIResponses {
		t.Fatalf("unexpected named endpoint: %+v", ep2)
	}

	// Reject missing name, non-HTTPS, IP host, unknown config fields, and unsupported protocol.
	badConfigs := []plugin.ProviderInstanceConfig{
		{Kind: "mistral", Name: "Wrong", BaseURL: "https://api.example.org/v1"},
		{Kind: ID, Name: "", BaseURL: "https://api.example.org/v1"},
		{Kind: ID, Name: "HTTP", BaseURL: "http://api.example.org/v1"},
		{Kind: ID, Name: "IP", BaseURL: "https://10.0.0.1/v1"},
		{Kind: ID, Name: "UnknownField", BaseURL: "https://api.example.org/v1", Config: json.RawMessage(`{"extra":true}`)},
		{Kind: ID, Name: "BadProto", BaseURL: "https://api.example.org/v1", Config: json.RawMessage(`{"protocol":"anthropic-messages"}`)},
		{ID: "Bad/ID", Kind: ID, Name: "BadID", BaseURL: "https://api.example.org/v1"},
	}
	for _, cfg := range badConfigs {
		if _, err := p.Resolve(cfg); err == nil {
			t.Errorf("Resolve(%+v) expected error, got nil", cfg)
		}
	}
}

func TestOpenAICompatVerifyAndListModels(t *testing.T) {
	t.Parallel()

	p := New()
	ep, err := p.Resolve(plugin.ProviderInstanceConfig{
		ID:      "openrouter",
		Kind:    ID,
		Name:    "OpenRouter",
		BaseURL: "https://openrouter.ai/api/v1",
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	var gotURL, gotAuth string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotURL = r.URL.String()
			gotAuth = r.Header.Get("Authorization")
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"anthropic/claude-sonnet-4","context_length":200000}]}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	if err := p.VerifyCredential(context.Background(), ep, "synthetic-openrouter-key", client); err != nil {
		t.Fatalf("VerifyCredential: %v", err)
	}
	if gotURL != "https://openrouter.ai/api/v1/models" || gotAuth != "Bearer synthetic-openrouter-key" {
		t.Fatalf("unexpected request url=%q auth=%q", gotURL, gotAuth)
	}

	models, err := p.ListModels(context.Background(), ep, "synthetic-openrouter-key", nil, client)
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(models) != 1 || models[0].APIModelID != "anthropic/claude-sonnet-4" || models[0].Context != 200000 {
		t.Fatalf("unexpected models: %+v", models)
	}
}

type memCache struct {
	data map[string][]byte
}

func (m *memCache) Read(_ context.Context, key string) ([]byte, bool, error) {
	v, ok := m.data[key]
	return v, ok, nil
}

func (m *memCache) Write(_ context.Context, key string, data []byte) error {
	if m.data == nil {
		m.data = make(map[string][]byte)
	}
	m.data[key] = append([]byte(nil), data...)
	return nil
}

func TestOpenAICompatCatalogCacheScopedToEndpoint(t *testing.T) {
	t.Parallel()

	p := New()
	cache := &memCache{}

	epOld, err := p.Resolve(plugin.ProviderInstanceConfig{
		ID:      "gw",
		Kind:    ID,
		Name:    "Old GW",
		BaseURL: "https://old.example.org/v1",
	})
	if err != nil {
		t.Fatalf("Resolve old: %v", err)
	}
	epNew, err := p.Resolve(plugin.ProviderInstanceConfig{
		ID:      "gw",
		Kind:    ID,
		Name:    "New GW",
		BaseURL: "https://new.example.org/v1",
	})
	if err != nil {
		t.Fatalf("Resolve new: %v", err)
	}

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "old.example.org" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"old-model"}]}`)),
					Header:     make(http.Header),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader("down")),
				Header:     make(http.Header),
			}, nil
		}),
	}

	models, err := p.ListModels(context.Background(), epOld, "synthetic-key", cache, client)
	if err != nil || len(models) != 1 || models[0].APIModelID != "old-model" {
		t.Fatalf("ListModels old = (%+v, %v)", models, err)
	}

	// Same InstanceID ("gw") but different BaseURL must NOT return old.example.org's cached models.
	if got, err := p.ListModels(context.Background(), epNew, "synthetic-key", cache, client); err == nil {
		t.Fatalf("expected error for unavailable new endpoint, got stale cached models from old endpoint: %+v", got)
	}
}
