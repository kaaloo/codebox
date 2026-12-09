//go:build !no_local

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/local"
)

func init() {
	registerPlugin(30, "provider/local", func(r *plugin.Registry) error {
		return r.RegisterProvider(local.New())
	})
}
