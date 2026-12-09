package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// defaultCoreInstanceName matches the legacy Microsandbox singleton sandbox
// name (codebox.msbSandbox / microsandbox.LegacySandboxName) used when no
// project is discovered.
const defaultCoreInstanceName = "codebox-sandbox"

// buildCoreLaunchContext translates the CLI's resolved Config, ManagedOverlay,
// project identity, and plugin configs into core.ProjectLaunchContext so
// core.Dispatcher can drive any registered RuntimePlugin and AgentPlugin
// without hardcoded runtime types.
func buildCoreLaunchContext(
	inv InvocationContext,
	cfg codebox.Config,
	runtimeID string,
	instance string,
	projectName string,
	projectRoot string,
	overlay codebox.ManagedOverlay,
) (core.ProjectLaunchContext, error) {
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return core.ProjectLaunchContext{}, err
	}

	effectiveInstance := strings.TrimSpace(instance)
	if effectiveInstance == "" {
		effectiveInstance = defaultCoreInstanceName
	}
	effectiveRoot := strings.TrimSpace(cfg.WorkspaceDir)
	if effectiveRoot == "" {
		effectiveRoot = strings.TrimSpace(projectRoot)
	}
	if effectiveRoot == "" {
		effectiveRoot = "."
	}
	effectiveProjectName := strings.TrimSpace(projectName)
	if effectiveProjectName == "" && effectiveRoot != "." {
		effectiveProjectName = filepath.Base(effectiveRoot)
	}

	effOverlay := overlay.EffectiveOverlay()
	var ports []plugin.PortMapping
	if len(cfg.Ports) > 0 {
		ports = make([]plugin.PortMapping, len(cfg.Ports))
		for i, pm := range cfg.Ports {
			ports[i] = plugin.PortMapping{Host: pm.Host, Guest: pm.Guest}
		}
	}
	var mcpConnectors []plugin.MCPConnector
	var browserMCPs []plugin.BrowserMCP
	if len(effOverlay.MCPConnectors) > 0 {
		remoteByID := make(map[string]codebox.MCPConnector)
		for _, c := range codebox.MCPConnectors() {
			remoteByID[c.ID] = c
		}
		for _, id := range effOverlay.MCPConnectors {
			if c, ok := remoteByID[id]; ok {
				mcpConnectors = append(mcpConnectors, plugin.MCPConnector{
					ID:           c.ID,
					Name:         c.Name,
					Description:  c.Description,
					Endpoint:     c.Endpoint,
					Destination:  c.Destination,
					Transport:    c.Transport,
					HealthAction: c.HealthAction,
					Credential:   c.Credential,
				})
				continue
			}
			if b, ok := codebox.BrowserMCPByID(id); ok {
				browserMCPs = append(browserMCPs, plugin.BrowserMCP{
					ID:          b.ID,
					Name:        b.Name,
					Description: b.Description,
					Package:     b.Package,
					Version:     b.Version,
					Command:     b.Command,
					Args:        append([]string(nil), b.Args...),
				})
			}
		}
	}

	runtimeConfigs := buildCoreRuntimeConfigs(inv.Registry, cfg, instance, projectRoot)

	var endpoints []plugin.InferenceEndpoint
	var providerCaps map[string]plugin.ProviderCapabilities
	if strings.TrimSpace(runtimeID) != "" {
		if rtPlugin, rerr := inv.Registry.ResolveRuntime(runtimeID); rerr == nil {
			if eps, caps, eerr := resolveProviderPluginEndpoints(inv.Registry, rtPlugin, cfg.Providers); eerr == nil {
				endpoints = eps
				providerCaps = caps
			}
		}
	}

	return core.ProjectLaunchContext{
		RuntimeID:                    strings.TrimSpace(runtimeID),
		AgentID:                      string(cfg.EffectiveHarness()),
		InstanceName:                 effectiveInstance,
		ProjectName:                  effectiveProjectName,
		ProjectRoot:                  effectiveRoot,
		StateDir:                     codebox.DefaultStateDir(),
		Isolation:                    plugin.Isolation(cfg.Isolation),
		NetworkMode:                  plugin.NetworkMode(cfg.NetworkMode.Effective()),
		RuntimeConfigs:               runtimeConfigs,
		Endpoints:                    endpoints,
		ProviderCaps:                 providerCaps,
		SelectedModel:                strings.TrimSpace(effOverlay.Model),
		MCPConnectors:                mcpConnectors,
		BrowserMCPs:                  browserMCPs,
		Ports:                        ports,
		PortsConfigured:              cfg.PortsConfigured,
		BackendPort:                  codebox.DefaultPort,
		BackendUsername:              cfg.Username,
		BackendPassword:              cfg.Password,
		StartTimeout:                 cfg.StartTimeout,
		GuestCredentialsAcknowledged: cfg.GuestCredentialsAcknowledged,
	}, nil
}

// buildCoreRuntimeConfigs builds the per-runtime JSON configuration map passed
// to core.Dispatcher. Built-in runtimes serialize the already host-filtered
// codebox.Config fields; third-party runtime plugins resolve their config
// through core.ConfigResolver (which enforces FieldSpec trust boundaries).
func buildCoreRuntimeConfigs(reg *plugin.Registry, cfg codebox.Config, instance, projectRoot string) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage)

	// Built-in Microsandbox config from host-validated cfg.
	msbCfg := map[string]any{}
	if cfg.CPUs > 0 {
		msbCfg["cpus"] = cfg.CPUs
	}
	if cfg.MemoryMB > 0 {
		msbCfg["memoryMB"] = cfg.MemoryMB
	}
	if img := strings.TrimSpace(cfg.GuestImage); img != "" {
		msbCfg["guestImage"] = img
	}
	if img := strings.TrimSpace(cfg.BrowserImage); img != "" {
		msbCfg["browserImage"] = img
	}
	if len(cfg.DNSNameservers) > 0 {
		msbCfg["dnsNameservers"] = append([]string(nil), cfg.DNSNameservers...)
	}
	if cfg.PortsConfigured && len(cfg.Ports) > 0 {
		ports := make([]plugin.PortMapping, len(cfg.Ports))
		for i, pm := range cfg.Ports {
			ports[i] = plugin.PortMapping{Host: pm.Host, Guest: pm.Guest}
		}
		msbCfg["ports"] = ports
	}
	if mode := cfg.NetworkMode.Effective(); mode != "" {
		msbCfg["networkMode"] = string(mode)
	}
	if len(msbCfg) > 0 {
		if raw, err := json.Marshal(msbCfg); err == nil {
			out[string(codebox.RuntimeMicrosandbox)] = raw
		}
	}

	// Built-in agent-vm config from host-validated cfg.
	// Project-scoped instances derive their VM name from instance (ManagedVMName);
	// only singleton runs outside a project pass vmName explicitly.
	avmCfg := map[string]any{}
	if t := strings.TrimSpace(cfg.AgentVMTemplate); t != "" {
		avmCfg["template"] = t
	}
	if img := strings.TrimSpace(cfg.AgentVMImage); img != "" {
		avmCfg["image"] = img
	}
	if cfg.AgentVMDiskGB > 0 {
		avmCfg["diskGB"] = cfg.AgentVMDiskGB
	}
	if cfg.AgentVMMemoryGB > 0 {
		avmCfg["memoryGB"] = cfg.AgentVMMemoryGB
	}
	if cfg.AgentVMCPUs > 0 {
		avmCfg["cpus"] = cfg.AgentVMCPUs
	}
	if strings.TrimSpace(instance) == "" {
		vmName := strings.TrimSpace(cfg.AgentVMVM)
		if vmName == "" {
			vmName = codebox.DefaultAgentVMVM
		}
		avmCfg["vmName"] = vmName
	}
	if len(avmCfg) > 0 {
		if raw, err := json.Marshal(avmCfg); err == nil {
			out[string(codebox.RuntimeAgentVM)] = raw
		}
	}

	// Resolve host-filtered config for any additional compiled/registered runtime plugins.
	if reg != nil {
		if resolver, err := core.NewConfigResolver(reg); err == nil {
			var usPtr *core.UserSettings
			if settingsPath, perr := core.UserSettingsPath(); perr == nil {
				if loaded, rerr := core.ReadUserSettings(settingsPath); rerr == nil {
					usPtr = &loaded
				}
			}
			var pmPtr *core.ProjectManifest
			if strings.TrimSpace(projectRoot) != "" {
				if pm, perr := core.ReadProjectManifest(core.ProjectManifestPath(projectRoot)); perr == nil {
					pmPtr = &pm
				}
			}
			for _, rt := range reg.Runtimes() {
				id := rt.Meta().ID
				if id == string(codebox.RuntimeMicrosandbox) || id == string(codebox.RuntimeAgentVM) {
					continue
				}
				resolved, rerr := resolver.Resolve(core.ResolveInput{
					Flags:   core.FlagOverrides{Runtime: id},
					Env:     os.LookupEnv,
					User:    usPtr,
					Project: pmPtr,
				})
				if rerr == nil && len(resolved.Runtime.Ref.Config) > 0 {
					out[id] = resolved.Runtime.Ref.Config
				}
			}
		}
	}

	return out
}

// buildCoreDispatcher constructs the plugin-driven core.Dispatcher used by CLI
// lifecycle and inspection commands.
func buildCoreDispatcher(
	inv InvocationContext,
	cfg codebox.Config,
	runtimeID string,
	instance string,
	projectName string,
	projectRoot string,
	overlay codebox.ManagedOverlay,
	interactive bool,
) (*core.Dispatcher, error) {
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return nil, err
	}
	launchCtx, err := buildCoreLaunchContext(inv, cfg, runtimeID, instance, projectName, projectRoot, overlay)
	if err != nil {
		return nil, err
	}
	opts := []core.DispatcherOption{
		core.WithWorkspaceGate(codebox.CheckWorkspaceGate),
		core.WithHealthChecker(func(ctx context.Context, endpoint, username, password string) error {
			return codebox.CheckBackend(ctx, nil, endpoint, username, password)
		}),
	}
	if interactive {
		opts = append(opts, core.WithConfirmStopConflict(confirmStopConflictFn))
	}
	return core.NewDispatcher(inv.Registry, launchCtx, opts...)
}

// coreLifecycleCmd dispatches non-launch runtime lifecycle commands (logs,
// shell, clean, doctor) strictly through core.Dispatcher so any registered
// RuntimePlugin works without legacy runtime switches.
func coreLifecycleCmd(d *core.Dispatcher, runtimeID, action string, follow bool) (int, error) {
	ctx := context.Background()
	var err error
	switch action {
	case "clean":
		err = d.Clean(ctx, runtimeID)
	case "doctor":
		err = d.Doctor(ctx, runtimeID)
	case "logs":
		err = d.Logs(ctx, runtimeID, follow)
	case "shell":
		err = d.Shell(ctx, runtimeID)
	default:
		return 2, fmt.Errorf("action non prise en charge %q", action)
	}
	return 0, err
}
