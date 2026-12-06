//go:build !no_local_secrets

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/source/local"
)

func init() {
	registerPlugin(200, "secrets/source/local", func(r *plugin.Registry) error {
		return r.RegisterSecretSource(local.New())
	})
}
