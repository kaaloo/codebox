//go:build windows && !no_wincred_store

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/store/wincred"
)

func init() {
	registerPlugin(100, "secrets/store/wincred", func(r *plugin.Registry) error {
		return r.RegisterCredentialStore(wincred.New())
	})
}
