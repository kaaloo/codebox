package main

import (
	"context"
	"fmt"
	"io"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// acpCmd starts the prepared guest through core.Dispatcher and exposes only the
// policy-mediated ACP stream. Setup output is redirected to stderr by run
// before reaching here.
func acpCmd(d *core.Dispatcher, cfg codebox.Config, runtimeID string, input io.ReadCloser, output, diagnostics io.Writer) (int, error) {
	inv, err := newDefaultInvocation()
	if err != nil {
		return 1, err
	}
	return acpCmdWithInvocation(inv, d, cfg, runtimeID, nil, codebox.ManagedOverlay{}, input, output, diagnostics)
}

func acpCmdWithInvocation(
	inv InvocationContext,
	d *core.Dispatcher,
	cfg codebox.Config,
	runtimeID string,
	launch *codebox.LaunchUX,
	overlay codebox.ManagedOverlay,
	input io.ReadCloser,
	output, diagnostics io.Writer,
) (int, error) {
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return 1, err
	}
	reg := inv.Registry
	rtPlugin, err := reg.ResolveRuntime(runtimeID)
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
	effOverlay := overlay.EffectiveOverlay()
	endpoints = attachOverlayModelsToEndpoints(endpoints, effOverlay)
	if err := plugin.ValidateCompatibility(plugin.CompatibilityRequest{
		Runtime:                      rtPlugin,
		Agent:                        agPlugin,
		ProviderCaps:                 providerCaps,
		Endpoints:                    endpoints,
		SelectedModel:                resolveCoreSelectedModel(effOverlay.Model, endpoints),
		Isolation:                    plugin.Isolation(cfg.Isolation),
		NetworkMode:                  plugin.NetworkMode(cfg.NetworkMode.Effective()),
		UseACP:                       true,
		GuestCredentialsAcknowledged: cfg.GuestCredentialsAcknowledged,
	}); err != nil {
		return 2, err
	}
	if d == nil {
		return 1, fmt.Errorf("répartiteur de runtime manquant pour ACP")
	}
	ctx := context.Background()
	if err := d.Prepare(ctx, rtPlugin.Meta().ID); err != nil {
		return 1, err
	}
	if _, err := startWithLaunchReport(ctx, d, rtPlugin.Meta().ID, cfg, launch, overlay); err != nil {
		return 1, err
	}
	err = d.RunACP(ctx, rtPlugin.Meta().ID, input, output, diagnostics)
	return exitCodeOf(err), err
}
