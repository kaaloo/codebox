package local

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

func TestLocalRegisterAndResolve(t *testing.T) {
	t.Parallel()

	p := New()
	reg := plugin.NewRegistry()
	if err := reg.RegisterProvider(p); err != nil {
		t.Fatalf("RegisterProvider(local): %v", err)
	}

	ep, err := p.Resolve(plugin.ProviderInstanceConfig{
		ID:      "ollama",
		Kind:    ID,
		BaseURL: "http://127.0.0.1:11434/v1/",
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if ep.InstanceID != "ollama" || ep.DisplayName != DefaultDisplayName || ep.HostBaseURL != "http://localhost:11434/v1" || ep.LocalPort != 11434 || ep.RequiresKey {
		t.Fatalf("unexpected local endpoint: %+v", ep)
	}
	// GuestBaseURL stays unset for core + RuntimePlugin.GuestLoopbackURL to populate.
	if ep.GuestBaseURL != "" {
		t.Fatalf("local plugin should not hardcode GuestBaseURL, got %q", ep.GuestBaseURL)
	}

	for _, bad := range []plugin.ProviderInstanceConfig{
		{Kind: ID, BaseURL: "http://localhost:11434/v1", CredentialRef: "local:localhost"},
		{Kind: ID, BaseURL: "https://localhost:11434/v1"},
		{Kind: ID, BaseURL: "http://example.com:11434/v1"},
		{Kind: ID, BaseURL: "http://localhost:11434/v1", Config: json.RawMessage(`{"x":1}`)},
	} {
		if _, err := p.Resolve(bad); err == nil {
			t.Errorf("Resolve(%+v) expected error, got nil", bad)
		}
	}
}

func TestLocalDetectServersAndDiscoverOptions(t *testing.T) {
	t.Parallel()

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("local probe must not send Authorization header")
			}
			switch r.URL.Host {
			case "localhost:11434":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"qwen2.5-coder:7b"}]}`)),
					Header:     make(http.Header),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Body:       io.NopCloser(strings.NewReader("offline")),
					Header:     make(http.Header),
				}, nil
			}
		}),
	}

	p := Plugin{
		HTTPClient: client,
		Ports: []ServerPort{
			{Port: 11434, Name: "Ollama"},
			{Port: 1234, Name: "LM Studio"},
		},
	}

	found := p.DetectServers(context.Background(), nil)
	if len(found) != 1 || found[0].Name != "Ollama" || found[0].Port != 11434 || len(found[0].Models) != 1 {
		t.Fatalf("DetectServers = %+v", found)
	}

	// Verify declarative FieldSpec.Discover returns the discovered server option.
	var discover plugin.DiscoverFunc
	for _, f := range p.ConfigFields() {
		if f.Key == "baseURL" {
			discover = f.Discover
		}
	}
	if discover == nil {
		t.Fatal("baseURL FieldSpec missing Discover hook")
	}
	opts, err := discover(context.Background())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(opts) != 1 || opts[0].Value != "http://localhost:11434/v1" {
		t.Fatalf("discover options = %+v", opts)
	}
}
