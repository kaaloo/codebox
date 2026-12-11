package gateway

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
	p := New("")

	t.Run("english", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		meta := p.Meta()
		if meta.DisplayName != "codebox-server gateway" {
			t.Errorf("EN DisplayName = %q", meta.DisplayName)
		}
		if meta.Description != "Resolves development secrets in memory from an HTTPS codebox-server gateway." {
			t.Errorf("EN Description = %q", meta.Description)
		}
		if meta.TrustNotice != "Secret values are retrieved in memory over HTTPS from the configured gateway using your host session." {
			t.Errorf("EN TrustNotice = %q", meta.TrustNotice)
		}

		fields := p.ConfigFields()
		if len(fields) != 3 {
			t.Fatalf("EN ConfigFields len = %d, want 3", len(fields))
		}
		if fields[0].Key != "projectId" || fields[0].Label != "Project ID (UUIDv4)" || fields[0].Description != "Canonical ID of the project registered on the gateway." {
			t.Errorf("EN projectId field = %+v", fields[0])
		}
		if fields[1].Key != "serverUrl" || fields[1].Label != "Gateway HTTPS URL" || fields[1].Description != "Absolute HTTPS URL of codebox-server (overrides CODEBOX_SERVER_URL)." {
			t.Errorf("EN serverUrl field = %+v", fields[1])
		}
		if fields[2].Key != "scope" || fields[2].Label != "Resolution scope" || fields[2].Description != "Optional scope passed to the gateway resolution API." {
			t.Errorf("EN scope field = %+v", fields[2])
		}
	})

	t.Run("french", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		meta := p.Meta()
		if meta.DisplayName != "Passerelle codebox-server" {
			t.Errorf("FR DisplayName = %q", meta.DisplayName)
		}
		if meta.Description != "Résout les secrets de développement en mémoire depuis une passerelle HTTPS codebox-server." {
			t.Errorf("FR Description = %q", meta.Description)
		}
		if meta.TrustNotice != "Les valeurs de secrets sont récupérées en mémoire via HTTPS auprès de la passerelle configurée à l'aide de votre session hôte." {
			t.Errorf("FR TrustNotice = %q", meta.TrustNotice)
		}

		fields := p.ConfigFields()
		if len(fields) != 3 {
			t.Fatalf("FR ConfigFields len = %d, want 3", len(fields))
		}
		if fields[0].Key != "projectId" || fields[0].Label != "Identifiant de projet (UUIDv4)" || fields[0].Description != "Identifiant canonique du projet déclaré auprès de la passerelle." {
			t.Errorf("FR projectId field = %+v", fields[0])
		}
		if fields[1].Key != "serverUrl" || fields[1].Label != "URL HTTPS de la passerelle" || fields[1].Description != "Adresse HTTPS absolue de codebox-server (remplace CODEBOX_SERVER_URL)." {
			t.Errorf("FR serverUrl field = %+v", fields[1])
		}
		if fields[2].Key != "scope" || fields[2].Label != "Portée de résolution" || fields[2].Description != "Portée optionnelle transmise à l'API de résolution de la passerelle." {
			t.Errorf("FR scope field = %+v", fields[2])
		}
	})
}
