package local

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
		if meta.DisplayName != "Local project secrets" {
			t.Errorf("EN DisplayName = %q", meta.DisplayName)
		}
		if meta.Description != "Resolves project secrets imported locally into the host credential store for the project root." {
			t.Errorf("EN Description = %q", meta.Description)
		}

		fields := p.ConfigFields()
		if len(fields) != 2 {
			t.Fatalf("EN ConfigFields len = %d, want 2", len(fields))
		}
		if fields[0].Key != "projectRoot" || fields[0].Label != "Project root" || fields[0].Description != "Canonical root directory of the project used to derive its isolation scope." {
			t.Errorf("EN projectRoot field = %+v", fields[0])
		}
		if fields[1].Key != "stateDir" || fields[1].Label != "Host state directory" || fields[1].Description != "Directory holding the project secret index on the host." {
			t.Errorf("EN stateDir field = %+v", fields[1])
		}
	})

	t.Run("french", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		meta := p.Meta()
		if meta.DisplayName != "Secrets de projet locaux" {
			t.Errorf("FR DisplayName = %q", meta.DisplayName)
		}
		if meta.Description != "Résout les secrets de projet importés localement dans le trousseau du poste pour la racine du projet." {
			t.Errorf("FR Description = %q", meta.Description)
		}

		fields := p.ConfigFields()
		if len(fields) != 2 {
			t.Fatalf("FR ConfigFields len = %d, want 2", len(fields))
		}
		if fields[0].Key != "projectRoot" || fields[0].Label != "Racine du projet" || fields[0].Description != "Dossier racine canonique du projet pour dériver son périmètre d'isolation." {
			t.Errorf("FR projectRoot field = %+v", fields[0])
		}
		if fields[1].Key != "stateDir" || fields[1].Label != "Dossier d'état hôte" || fields[1].Description != "Dossier contenant l'index des secrets de projet sur le poste hôte." {
			t.Errorf("FR stateDir field = %+v", fields[1])
		}
	})
}
