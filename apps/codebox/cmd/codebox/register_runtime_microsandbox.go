//go:build !no_microsandbox

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/microsandbox"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func init() {
	registerPlugin(400, "runtime/microsandbox", func(r *plugins.Registry) error {
		return r.RegisterRuntime(microsandbox.New(
			microsandbox.WithRuntimeInstaller(codebox.EnsureMSBRuntime),
			microsandbox.WithRuntimeValidator(codebox.ValidateInstalledMSBRuntime),
		))
	})
}
