//go:build !no_openaicompat

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/openaicompat"
)

func init() {
	registerPlugin(10, "provider/openaicompat", func(r *plugin.Registry) error {
		return r.RegisterProvider(openaicompat.New())
	})
}
