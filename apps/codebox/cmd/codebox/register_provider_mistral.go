//go:build !no_mistral

package main

import (
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/provider/mistral"
)

func init() {
	registerPlugin(20, "provider/mistral", func(r *plugins.Registry) error {
		return r.RegisterProvider(mistral.New())
	})
}
