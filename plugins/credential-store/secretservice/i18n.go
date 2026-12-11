package secretservice

import (
	"embed"

	"github.com/etalab-ia/codebox/packages/i18n"
)

//go:embed locales/*.toml
var localeFS embed.FS

var catalog = i18n.MustLoad(localeFS)
