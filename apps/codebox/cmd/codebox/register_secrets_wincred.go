//go:build windows && !no_wincred_store

package main

import (
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/credential-store/wincred"
)

func init() {
	registerPlugin(100, "secrets/store/wincred", func(r *plugins.Registry) error {
		return r.RegisterCredentialStore(wincred.New())
	})
}
