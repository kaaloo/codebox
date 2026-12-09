package mistral

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/internal/openaihttp"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMistralRegisterAndFixedEndpointResolve(t *testing.T) {
	t.Parallel()

	p := New()
	reg := plugin.NewRegistry()
	if err := reg.RegisterProvider(p); err != nil {
		t.Fatalf("RegisterProvider(mistral): %v", err)
	}

	ep, err := p.Resolve(plugin.ProviderInstanceConfig{Kind: ID})
	if err != nil {
		t.Fatalf("Resolve default: %v", err)
	}
	if ep.InstanceID != ID || ep.HostBaseURL != BaseURL || ep.GuestAPIKeyEnv != APIKeyEnv || len(ep.AllowHosts) != 1 || ep.AllowHosts[0] != Host {
		t.Fatalf("unexpected mistral endpoint: %+v", ep)
	}

	// Exact canonical BaseURL is accepted.
	if _, err := p.Resolve(plugin.ProviderInstanceConfig{Kind: ID, BaseURL: BaseURL + "/"}); err != nil {
		t.Fatalf("Resolve canonical BaseURL: %v", err)
	}

	// Custom BaseURL, custom instance ID, or custom config must fail closed.
	for _, bad := range []plugin.ProviderInstanceConfig{
		{Kind: ID, BaseURL: "https://evil.example.com/v1"},
		{ID: "mistral-2", Kind: ID},
		{Kind: ID, Config: json.RawMessage(`{"protocol":"openai-responses"}`)},
		{Kind: "openai-compatible"},
	} {
		if _, err := p.Resolve(bad); err == nil {
			t.Errorf("Resolve(%+v) expected error, got nil", bad)
		}
	}
}

func TestMistralVerifyAlwaysTargetsFixedEndpoint(t *testing.T) {
	t.Parallel()

	p := New()
	var gotURL string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotURL = r.URL.String()
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Body:       io.NopCloser(strings.NewReader("not found")),
				Header:     make(http.Header),
			}, nil
		}),
	}

	// Even if a forged endpoint carries another HostBaseURL, Mistral must probe only BaseURL.
	forged := plugin.InferenceEndpoint{InstanceID: ID, Kind: ID, HostBaseURL: "https://attacker.example/v1"}
	err := p.VerifyCredential(context.Background(), forged, "synthetic-mistral-key", client)
	if gotURL != BaseURL+"/models" {
		t.Fatalf("Mistral probed %q, want fixed %q", gotURL, BaseURL+"/models")
	}
	var pe *openaihttp.ProbeError
	if !errors.As(err, &pe) || pe.Kind != openaihttp.ProbeUnreachable {
		t.Fatalf("fixed-endpoint 404 should classify as ProbeUnreachable, got %v", err)
	}
}
