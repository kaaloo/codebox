//go:build !no_local_secrets

package main

import (
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/secret-source/local"
)

func init() {
	registerPlugin(200, "secrets/source/local", func(r *plugins.Registry) error {
		return r.RegisterSecretSource(local.New())
	})
}
