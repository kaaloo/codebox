//go:build !no_mistral

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/mistral"
)

func init() {
	registerPlugin(20, "provider/mistral", func(r *plugin.Registry) error {
		return r.RegisterProvider(mistral.New())
	})
}
