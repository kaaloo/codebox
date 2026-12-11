package mistral

import (
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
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
		if meta.DisplayName != "Mistral AI" {
			t.Errorf("Meta().DisplayName = %q, want %q", meta.DisplayName, "Mistral AI")
		}
		if meta.Description != "Hosted Mistral AI API (api.mistral.ai)" {
			t.Errorf("Meta().Description = %q", meta.Description)
		}
		if meta.TrustNotice != "Mistral AI is an external platform; verify that your project permits sending code to api.mistral.ai." {
			t.Errorf("Meta().TrustNotice = %q", meta.TrustNotice)
		}

		fields := p.ConfigFields()
		if len(fields) != 1 {
			t.Fatalf("len(ConfigFields()) = %d, want 1", len(fields))
		}
		if fields[0].Key != "apiKey" || fields[0].Label != "Mistral AI API key" {
			t.Errorf("unexpected apiKey field (en): %+v", fields[0])
		}
	})

	t.Run("fr", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		meta := p.Meta()
		if meta.DisplayName != "Mistral AI" {
			t.Errorf("Meta().DisplayName = %q, want %q", meta.DisplayName, "Mistral AI")
		}
		if meta.Description != "API hébergée Mistral AI (api.mistral.ai)" {
			t.Errorf("Meta().Description = %q", meta.Description)
		}
		if meta.TrustNotice != "Mistral AI est une plateforme externe ; vérifiez que votre projet autorise l'envoi de code vers api.mistral.ai." {
			t.Errorf("Meta().TrustNotice = %q", meta.TrustNotice)
		}

		fields := p.ConfigFields()
		if len(fields) != 1 {
			t.Fatalf("len(ConfigFields()) = %d, want 1", len(fields))
		}
		if fields[0].Key != "apiKey" || fields[0].Label != "Clé API Mistral AI" {
			t.Errorf("unexpected apiKey field (fr): %+v", fields[0])
		}
	})
}
