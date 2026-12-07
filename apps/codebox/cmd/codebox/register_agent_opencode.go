//go:build !no_opencode

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/opencode"
)

func init() {
	registerPlugin(300, "agent/opencode", func(r *plugin.Registry) error {
		return r.RegisterAgent(opencode.New())
	})
}
