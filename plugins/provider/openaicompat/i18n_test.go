package openaicompat

import (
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

func TestI18nMetaAndConfigFields(t *testing.T) {
	p := New()

	t.Run("en", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		meta := p.Meta()
		if meta.DisplayName != "OpenAI-compatible platform" {
			t.Errorf("Meta().DisplayName = %q, want %q", meta.DisplayName, "OpenAI-compatible platform")
		}
		if meta.Description != "OpenAI-compatible HTTPS endpoint (OpenRouter, vLLM, LiteLLM, internal gateway…)" {
			t.Errorf("Meta().Description = %q", meta.Description)
		}
		if meta.TrustNotice != "Inference requests are sent only to the HTTPS host configured for this instance." {
			t.Errorf("Meta().TrustNotice = %q", meta.TrustNotice)
		}

		fields := p.ConfigFields()
		if len(fields) != 4 {
			t.Fatalf("len(ConfigFields()) = %d, want 4", len(fields))
		}
		if fields[0].Key != "name" || fields[0].Label != "Platform name" {
			t.Errorf("unexpected name field (en): %+v", fields[0])
		}
		if fields[1].Key != "baseURL" || fields[1].Label != "HTTPS base URL" || fields[1].Description != "API root (for example https://api.example.com/v1)" {
			t.Errorf("unexpected baseURL field (en): %+v", fields[1])
		}
		if fields[2].Key != "protocol" || fields[2].Label != "API protocol" || len(fields[2].Options) != 2 {
			t.Errorf("unexpected protocol field (en): %+v", fields[2])
		}
		if fields[2].Options[0].Value != string(plugins.ProtocolOpenAICompletions) || fields[2].Options[0].Label != "OpenAI Chat Completions" {
			t.Errorf("unexpected protocol option 0 (en): %+v", fields[2].Options[0])
		}
		if fields[2].Options[1].Value != string(plugins.ProtocolOpenAIResponses) || fields[2].Options[1].Label != "OpenAI Responses" {
			t.Errorf("unexpected protocol option 1 (en): %+v", fields[2].Options[1])
		}
		if fields[3].Key != "apiKey" || fields[3].Label != "API key" {
			t.Errorf("unexpected apiKey field (en): %+v", fields[3])
		}
	})

	t.Run("fr", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		meta := p.Meta()
		if meta.DisplayName != "Plateforme compatible OpenAI" {
			t.Errorf("Meta().DisplayName = %q, want %q", meta.DisplayName, "Plateforme compatible OpenAI")
		}
		if meta.Description != "Endpoint HTTPS compatible OpenAI (OpenRouter, vLLM, LiteLLM, passerelle interne…)" {
			t.Errorf("Meta().Description = %q", meta.Description)
		}
		if meta.TrustNotice != "Les requêtes d'inférence sont envoyées uniquement vers l'hôte HTTPS configuré pour cette instance." {
			t.Errorf("Meta().TrustNotice = %q", meta.TrustNotice)
		}

		fields := p.ConfigFields()
		if len(fields) != 4 {
			t.Fatalf("len(ConfigFields()) = %d, want 4", len(fields))
		}
		if fields[0].Key != "name" || fields[0].Label != "Nom de la plateforme" {
			t.Errorf("unexpected name field (fr): %+v", fields[0])
		}
		if fields[1].Key != "baseURL" || fields[1].Label != "URL de base HTTPS" || fields[1].Description != "Racine de l'API (par exemple https://api.example.com/v1)" {
			t.Errorf("unexpected baseURL field (fr): %+v", fields[1])
		}
		if fields[2].Key != "protocol" || fields[2].Label != "Protocole API" || len(fields[2].Options) != 2 {
			t.Errorf("unexpected protocol field (fr): %+v", fields[2])
		}
		if fields[2].Options[0].Value != string(plugins.ProtocolOpenAICompletions) || fields[2].Options[0].Label != "OpenAI Chat Completions" {
			t.Errorf("unexpected protocol option 0 (fr): %+v", fields[2].Options[0])
		}
		if fields[2].Options[1].Value != string(plugins.ProtocolOpenAIResponses) || fields[2].Options[1].Label != "OpenAI Responses" {
			t.Errorf("unexpected protocol option 1 (fr): %+v", fields[2].Options[1])
		}
		if fields[3].Key != "apiKey" || fields[3].Label != "Clé API" {
			t.Errorf("unexpected apiKey field (fr): %+v", fields[3])
		}
	})
}
