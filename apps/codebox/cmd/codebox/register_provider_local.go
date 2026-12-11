//go:build !no_local

package main

import (
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/provider/local"
)

func init() {
	registerPlugin(30, "provider/local", func(r *plugins.Registry) error {
		return r.RegisterProvider(local.New())
	})
}
