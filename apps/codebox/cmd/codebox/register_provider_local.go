//go:build !no_local

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/local"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(30, "provider/local", func(r *plugins.Registry) error {
		return r.RegisterProvider(local.New())
	})
}
