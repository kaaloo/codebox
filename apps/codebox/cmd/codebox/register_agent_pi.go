//go:build !no_pi

package main

import (
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/agent/pi"
)

func init() {
	registerPlugin(310, "agent/pi", func(r *plugins.Registry) error {
		return r.RegisterAgent(pi.New())
	})
}
