//go:build !no_file_store

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/store/file"
)

func init() {
	registerPlugin(110, "secrets/store/file", func(r *plugin.Registry) error {
		return r.RegisterCredentialStore(file.New())
	})
}
