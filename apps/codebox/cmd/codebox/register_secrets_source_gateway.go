//go:build !no_gateway_secrets

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/source/gateway"
)

func init() {
	registerPlugin(210, "secrets/source/gateway", func(r *plugin.Registry) error {
		return r.RegisterSecretSource(gateway.New(codebox.CodeboxServerURLDefault))
	})
}
