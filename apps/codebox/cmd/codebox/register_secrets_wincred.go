//go:build windows && !no_wincred_store

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/store/wincred"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(100, "secrets/store/wincred", func(r *plugins.Registry) error {
		return r.RegisterCredentialStore(wincred.New())
	})
}
