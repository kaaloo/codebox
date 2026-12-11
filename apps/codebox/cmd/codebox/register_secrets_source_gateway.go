//go:build !no_gateway_secrets

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/secret-source/gateway"
)

func init() {
	registerPlugin(210, "secrets/source/gateway", func(r *plugins.Registry) error {
		return r.RegisterSecretSource(gateway.New(codebox.CodeboxServerURLDefault))
	})
}
