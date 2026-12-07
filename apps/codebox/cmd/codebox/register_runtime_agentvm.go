//go:build !windows && !no_agentvm

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/agentvm"
)

func init() {
	registerPlugin(410, "runtime/agentvm", func(r *plugin.Registry) error {
		return r.RegisterRuntime(agentvm.New(
			agentvm.WithWorkspaceGate(codebox.CheckWorkspaceGate),
		))
	})
}
