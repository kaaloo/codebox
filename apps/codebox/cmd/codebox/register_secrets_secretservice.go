//go:build linux && !no_secretservice_store

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/store/secretservice"
)

func init() {
	registerPlugin(100, "secrets/store/secretservice", func(r *plugin.Registry) error {
		return r.RegisterCredentialStore(secretservice.New())
	})
}
