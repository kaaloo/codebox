//go:build !no_opencode

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/opencode"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(300, "agent/opencode", func(r *plugins.Registry) error {
		return r.RegisterAgent(opencode.New())
	})
}
