//go:build !no_file_store

package main

import (
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/credential-store/file"
)

func init() {
	registerPlugin(110, "secrets/store/file", func(r *plugins.Registry) error {
		return r.RegisterCredentialStore(file.New())
	})
}
