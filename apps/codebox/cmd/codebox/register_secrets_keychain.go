//go:build darwin && !no_keychain_store

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/store/keychain"
)

func init() {
	registerPlugin(100, "secrets/store/keychain", func(r *plugin.Registry) error {
		return r.RegisterCredentialStore(keychain.New())
	})
}
