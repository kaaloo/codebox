package main

import (
	"context"
	"fmt"
	"io"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

type acpRuntime interface {
	codebox.Backend
	RunACP(ctx context.Context, stdin io.ReadCloser, stdout, stderr io.Writer) error
}

// acpCmd starts the prepared guest and exposes only the policy-mediated ACP
// stream. Setup output is redirected to stderr by run before reaching here.
func acpCmd(d *codebox.Dispatcher, cfg codebox.Config, rt codebox.Runtime, input io.ReadCloser, output, diagnostics io.Writer) (int, error) {
	inv, err := newDefaultInvocation()
	if err != nil {
		return 1, err
	}
	return acpCmdWithInvocation(inv, d, cfg, rt, input, output, diagnostics)
}

func acpCmdWithInvocation(inv InvocationContext, d *codebox.Dispatcher, cfg codebox.Config, rt codebox.Runtime, input io.ReadCloser, output, diagnostics io.Writer) (int, error) {
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return 1, err
	}
	reg := inv.Registry
	rtPlugin, err := reg.ResolveRuntime(string(rt))
	if err != nil {
		return 2, err
	}
	agPlugin, err := reg.ResolveAgent(string(cfg.EffectiveHarness()))
	if err != nil {
		return 2, err
	}
	endpoints, providerCaps, err := resolveProviderPluginEndpoints(reg, rtPlugin, cfg.Providers)
	if err != nil {
		return 2, fmt.Errorf("impossible de résoudre les plateformes d'inférence : %w", err)
	}
	if err := plugin.ValidateCompatibility(plugin.CompatibilityRequest{
		Runtime:                      rtPlugin,
		Agent:                        agPlugin,
		ProviderCaps:                 providerCaps,
		Endpoints:                    endpoints,
		Isolation:                    plugin.Isolation(cfg.Isolation),
		NetworkMode:                  plugin.NetworkMode(cfg.NetworkMode.Effective()),
		UseACP:                       true,
		GuestCredentialsAcknowledged: cfg.GuestCredentialsAcknowledged,
	}); err != nil {
		return 2, err
	}
	backend, err := d.Backend(rt)
	if err != nil {
		return 1, err
	}
	runtime, ok := backend.(acpRuntime)
	if !ok {
		return 1, fmt.Errorf("le runtime %s ne fournit pas de transport ACP", rt)
	}
	ctx := context.Background()
	if err := d.Prepare(ctx, rt); err != nil {
		return 1, err
	}
	if err := startWithLaunchReport(ctx, d, backend); err != nil {
		return 1, err
	}
	err = runtime.RunACP(ctx, codebox.NewACPPolicyReader(input), output, diagnostics)
	return exitCodeOf(err), err
}
