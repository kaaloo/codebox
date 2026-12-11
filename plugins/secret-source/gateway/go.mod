module github.com/etalab-ia/codebox/plugins/secret-source/gateway

go 1.26.0

toolchain go1.26.10

require (
	github.com/etalab-ia/codebox/packages/i18n v0.0.0
	github.com/etalab-ia/codebox/packages/plugins v0.0.0
	github.com/etalab-ia/codebox/packages/secrets v0.0.0
)

require (
	github.com/BurntSushi/toml v1.6.0 // indirect
	github.com/nicksnyder/go-i18n/v2 v2.7.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)

replace (
	github.com/etalab-ia/codebox/packages/i18n => ../../../packages/i18n
	github.com/etalab-ia/codebox/packages/plugins => ../../../packages/plugins
	github.com/etalab-ia/codebox/packages/secrets => ../../../packages/secrets
)
