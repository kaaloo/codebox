module github.com/etalab-ia/codebox/plugins/runtime/microsandbox

go 1.26.0

toolchain go1.26.10

require (
	github.com/etalab-ia/codebox/packages/i18n v0.0.0
	github.com/etalab-ia/codebox/packages/plugins v0.0.0
	github.com/superradcompany/microsandbox/sdk/go v0.8.4
	golang.org/x/term v0.48.0
)

require (
	github.com/BurntSushi/toml v1.6.0 // indirect
	github.com/nicksnyder/go-i18n/v2 v2.7.0 // indirect
	github.com/superradcompany/microsandbox/sdk/go/core v0.8.4 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)

replace (
	github.com/etalab-ia/codebox/packages/i18n => ../../../packages/i18n
	github.com/etalab-ia/codebox/packages/plugins => ../../../packages/plugins
)
