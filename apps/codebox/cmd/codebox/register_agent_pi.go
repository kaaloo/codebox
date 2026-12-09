//go:build !no_pi

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/pi"
)

func init() {
	registerPlugin(310, "agent/pi", func(r *plugin.Registry) error {
		return r.RegisterAgent(pi.New())
	})
}
