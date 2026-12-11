module github.com/etalab-ia/codebox/plugins/runtime/microsandbox

go 1.26.7

toolchain go1.26.10

require (
	github.com/etalab-ia/codebox/packages/plugins v0.0.0
	github.com/superradcompany/microsandbox/sdk/go v0.8.4
	golang.org/x/term v0.48.0
)

require (
	github.com/superradcompany/microsandbox/sdk/go/core v0.8.4 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

replace github.com/etalab-ia/codebox/packages/plugins => ../../../packages/plugins
