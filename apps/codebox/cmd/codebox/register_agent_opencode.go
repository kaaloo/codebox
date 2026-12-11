//go:build !no_opencode

package main

import (
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/plugins/agent/opencode"
)

func init() {
	registerPlugin(300, "agent/opencode", func(r *plugins.Registry) error {
		return r.RegisterAgent(opencode.New())
	})
}
