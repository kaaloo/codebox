//go:build !no_local_secrets

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/source/local"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(200, "secrets/source/local", func(r *plugins.Registry) error {
		return r.RegisterSecretSource(local.New())
	})
}
