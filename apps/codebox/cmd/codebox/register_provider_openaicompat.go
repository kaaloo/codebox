//go:build !no_openaicompat

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/openaicompat"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(10, "provider/openaicompat", func(r *plugins.Registry) error {
		return r.RegisterProvider(openaicompat.New())
	})
}
