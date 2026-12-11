//go:build !no_pi

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/pi"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(310, "agent/pi", func(r *plugins.Registry) error {
		return r.RegisterAgent(pi.New())
	})
}
