package local

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func TestI18nCatalogParityAndReferences(t *testing.T) {
	t.Parallel()

	i18ntest.AssertCatalogParity(t, localeFS)
	i18ntest.AssertKeysReferencedExist(t, ".", localeFS, i18ntest.KeyCheckOptions{CheckUnused: true})
}

func TestI18nMetaConfigFieldsAndDiscoverOptions(t *testing.T) {
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "localhost:11434":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"qwen2.5-coder:7b"}]}`)),
					Header:     make(http.Header),
				}, nil
			case "localhost:1234":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"m1"},{"id":"m2"}]}`)),
					Header:     make(http.Header),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"data":[]}`)),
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
			{Port: 8080, Name: "llama.cpp"},
		},
	}

	t.Run("en", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		meta := p.Meta()
		if meta.DisplayName != "Local server" {
			t.Errorf("Meta().DisplayName = %q, want %q", meta.DisplayName, "Local server")
		}
		if meta.Description != "Host-local OpenAI-compatible server (Ollama, LM Studio, llama.cpp), no API key required" {
			t.Errorf("Meta().Description = %q", meta.Description)
		}

		fields := p.ConfigFields()
		if len(fields) != 2 {
			t.Fatalf("len(ConfigFields()) = %d, want 2", len(fields))
		}
		if fields[0].Key != "name" || fields[0].Label != "Local server name" || fields[0].Default != "Local server" {
			t.Errorf("unexpected name field (en): %+v", fields[0])
		}
		if fields[1].Key != "baseURL" || fields[1].Label != "Local server URL" || fields[1].Description != "For example http://localhost:11434/v1" {
			t.Errorf("unexpected baseURL field (en): %+v", fields[1])
		}

		opts, err := fields[1].Discover(context.Background())
		if err != nil {
			t.Fatalf("Discover(en): %v", err)
		}
		if len(opts) != 3 {
			t.Fatalf("len(opts) = %d, want 3", len(opts))
		}
		if opts[0].Label != "Ollama (port 11434)" || opts[0].Description != "http://localhost:11434/v1 (1 model)" {
			t.Errorf("opts[0] (en) = %+v", opts[0])
		}
		if opts[1].Label != "LM Studio (port 1234)" || opts[1].Description != "http://localhost:1234/v1 (2 models)" {
			t.Errorf("opts[1] (en) = %+v", opts[1])
		}
		if opts[2].Label != "llama.cpp (port 8080)" || opts[2].Description != "http://localhost:8080/v1 (0 models)" {
			t.Errorf("opts[2] (en) = %+v", opts[2])
		}

		ep, err := p.Resolve(plugins.ProviderInstanceConfig{Kind: ID, BaseURL: "http://localhost:11434/v1"})
		if err != nil {
			t.Fatalf("Resolve(en): %v", err)
		}
		if ep.DisplayName != "Local server" {
			t.Errorf("Resolve(en).DisplayName = %q, want %q", ep.DisplayName, "Local server")
		}
	})

	t.Run("fr", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		meta := p.Meta()
		if meta.DisplayName != "Serveur local" {
			t.Errorf("Meta().DisplayName = %q, want %q", meta.DisplayName, "Serveur local")
		}
		if meta.Description != "Serveur OpenAI-compatible sur le poste (Ollama, LM Studio, llama.cpp), sans clé API" {
			t.Errorf("Meta().Description = %q", meta.Description)
		}

		fields := p.ConfigFields()
		if len(fields) != 2 {
			t.Fatalf("len(ConfigFields()) = %d, want 2", len(fields))
		}
		if fields[0].Key != "name" || fields[0].Label != "Nom du serveur local" || fields[0].Default != "Serveur local" {
			t.Errorf("unexpected name field (fr): %+v", fields[0])
		}
		if fields[1].Key != "baseURL" || fields[1].Label != "URL du serveur local" || fields[1].Description != "Par exemple http://localhost:11434/v1" {
			t.Errorf("unexpected baseURL field (fr): %+v", fields[1])
		}

		opts, err := fields[1].Discover(context.Background())
		if err != nil {
			t.Fatalf("Discover(fr): %v", err)
		}
		if len(opts) != 3 {
			t.Fatalf("len(opts) = %d, want 3", len(opts))
		}
		if opts[0].Label != "Ollama (port 11434)" || opts[0].Description != "http://localhost:11434/v1 (1 modèle)" {
			t.Errorf("opts[0] (fr) = %+v", opts[0])
		}
		if opts[1].Label != "LM Studio (port 1234)" || opts[1].Description != "http://localhost:1234/v1 (2 modèles)" {
			t.Errorf("opts[1] (fr) = %+v", opts[1])
		}
		if opts[2].Label != "llama.cpp (port 8080)" || opts[2].Description != "http://localhost:8080/v1 (0 modèle)" {
			t.Errorf("opts[2] (fr) = %+v", opts[2])
		}

		ep, err := p.Resolve(plugins.ProviderInstanceConfig{Kind: ID, BaseURL: "http://localhost:11434/v1"})
		if err != nil {
			t.Fatalf("Resolve(fr): %v", err)
		}
		if ep.DisplayName != "Serveur local" {
			t.Errorf("Resolve(fr).DisplayName = %q, want %q", ep.DisplayName, "Serveur local")
		}
	})
}
