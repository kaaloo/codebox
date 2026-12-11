//go:build !no_mistral

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/mistral"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(20, "provider/mistral", func(r *plugins.Registry) error {
		return r.RegisterProvider(mistral.New())
	})
}
