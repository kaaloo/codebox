package ui18n

import (
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
)

func TestUI18nCatalogParityAndReferences(t *testing.T) {
	t.Parallel()

	i18ntest.AssertCatalogParity(t, localeFS)
	i18ntest.AssertKeysReferencedExist(t, "../..", localeFS, i18ntest.KeyCheckOptions{
		Receivers:   []string{"ui18n"},
		CheckUnused: true,
	})
}
