module github.com/etalab-ia/codebox/plugins/secret-source/gateway

go 1.26.0

toolchain go1.26.10

require (
	github.com/etalab-ia/codebox/packages/plugins v0.0.0
	github.com/etalab-ia/codebox/packages/secrets v0.0.0
)

require golang.org/x/sys v0.50.0 // indirect

replace (
	github.com/etalab-ia/codebox/packages/plugins => ../../../packages/plugins
	github.com/etalab-ia/codebox/packages/secrets => ../../../packages/secrets
)
