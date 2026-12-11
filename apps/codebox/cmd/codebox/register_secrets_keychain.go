//go:build darwin && !no_keychain_store

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/store/keychain"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(100, "secrets/store/keychain", func(r *plugins.Registry) error {
		return r.RegisterCredentialStore(keychain.New())
	})
}
