//go:build !no_microsandbox

package codebox

import "github.com/etalab-ia/codebox/plugins/runtime/microsandbox"

const microsandboxCompiled = true

func init() {
	RegisterMSBRuntimeHooks(MSBRuntimeHooks{
		SDKVersion:            microsandbox.SDKVersion,
		RuntimeVersion:        microsandbox.RuntimeVersion,
		EnsureRuntime:         microsandbox.EnsureRuntime,
		ValidateInstalled:     microsandbox.ValidateInstalledRuntime,
		RuntimeHome:           microsandbox.RuntimeHome,
		ManagedRuntimeTrusted: microsandbox.ManagedRuntimeTrusted,
		RuntimeBinary:         microsandbox.RuntimeBinary,
	})
}
