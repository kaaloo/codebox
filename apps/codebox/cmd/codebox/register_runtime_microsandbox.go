//go:build !no_microsandbox

package main

import (
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/microsandbox"
)

func init() {
	registerPlugin(400, "runtime/microsandbox", func(r *plugin.Registry) error {
		return r.RegisterRuntime(microsandbox.New(
			microsandbox.WithRuntimeInstaller(codebox.EnsureMSBRuntime),
			microsandbox.WithRuntimeValidator(codebox.ValidateInstalledMSBRuntime),
		))
	})
}
