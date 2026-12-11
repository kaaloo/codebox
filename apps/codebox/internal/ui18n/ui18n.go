// Package ui18n owns the embedded EN/FR TOML message catalogs for codebox's
// CLI, interactive wizards, diagnostics, status output, and UI helpers.
package ui18n

import (
	"embed"

	"github.com/etalab-ia/codebox/packages/i18n"
	"golang.org/x/text/language"
)

//go:embed locales/*.toml
var localeFS embed.FS

var catalog = i18n.MustLoad(localeFS)

// Catalog returns the shared CLI/UI i18n catalog.
func Catalog() *i18n.Catalog { return catalog }

// For returns the immutable Localizer for an explicit locale tag.
func For(tag language.Tag) *i18n.Localizer { return catalog.For(tag) }

// T renders message id using the active UI locale.
func T(id string) string { return catalog.T(id) }

// Tf renders message id with template data using the active UI locale.
func Tf(id string, data map[string]any) string { return catalog.Tf(id, data) }

// Tp renders a CLDR-pluralized message id using the active UI locale.
func Tp(id string, count any, data map[string]any) string { return catalog.Tp(id, count, data) }
