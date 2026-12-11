package pi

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

func TestMetaAndConfigFieldsLocalization(t *testing.T) {
	p := New()

	t.Run("english", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		meta := p.Meta()
		if meta.DisplayName != "Pi" {
			t.Errorf("EN DisplayName = %q, want %q", meta.DisplayName, "Pi")
		}
		wantDesc := "Pi coding agent in standalone TUI mode (full isolation only, remote MCP)."
		if meta.Description != wantDesc {
			t.Errorf("EN Description = %q, want %q", meta.Description, wantDesc)
		}
		if fields := p.ConfigFields(); len(fields) != 0 {
			t.Errorf("EN ConfigFields len = %d, want 0", len(fields))
		}
	})

	t.Run("french", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		meta := p.Meta()
		if meta.DisplayName != "Pi" {
			t.Errorf("FR DisplayName = %q, want %q", meta.DisplayName, "Pi")
		}
		wantDesc := "Agent de code Pi en mode TUI autonome (isolation full uniquement, MCP distants)."
		if meta.Description != wantDesc {
			t.Errorf("FR Description = %q, want %q", meta.Description, wantDesc)
		}
		if fields := p.ConfigFields(); len(fields) != 0 {
			t.Errorf("FR ConfigFields len = %d, want 0", len(fields))
		}
	})
}
