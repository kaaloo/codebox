//go:build !windows && !no_agentvm

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/agentvm"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(410, "runtime/agentvm", func(r *plugins.Registry) error {
		return r.RegisterRuntime(agentvm.New(
			agentvm.WithWorkspaceGate(codebox.CheckWorkspaceGate),
		))
	})
}
