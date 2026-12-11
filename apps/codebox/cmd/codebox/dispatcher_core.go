package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/plugins"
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
	var ports []plugins.PortMapping
	if len(cfg.Ports) > 0 {
		ports = make([]plugins.PortMapping, len(cfg.Ports))
		for i, pm := range cfg.Ports {
			ports[i] = plugins.PortMapping{Host: pm.Host, Guest: pm.Guest}
		}
	}
	var mcpConnectors []plugins.MCPConnector
	var browserMCPs []plugins.BrowserMCP
	if len(effOverlay.MCPConnectors) > 0 {
		remoteByID := make(map[string]codebox.MCPConnector)
		for _, c := range codebox.MCPConnectors() {
			remoteByID[c.ID] = c
		}
		for _, id := range effOverlay.MCPConnectors {
			if c, ok := remoteByID[id]; ok {
				mcpConnectors = append(mcpConnectors, plugins.MCPConnector{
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
				browserMCPs = append(browserMCPs, plugins.BrowserMCP{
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

	var endpoints []plugins.InferenceEndpoint
	var providerCaps map[string]plugins.ProviderCapabilities
	if rtPlugin, rerr := inv.Registry.ResolveRuntime(strings.TrimSpace(runtimeID)); rerr == nil {
		if eps, caps, eerr := resolveProviderPluginEndpoints(inv.Registry, rtPlugin, cfg.Providers); eerr == nil {
			endpoints = attachOverlayModelsToEndpoints(eps, effOverlay)
			providerCaps = caps
		}
	}

	selectedModel := resolveCoreSelectedModel(effOverlay.Model, endpoints)
	gitName, gitEmail := codebox.GuestGitIdentity()

	return core.ProjectLaunchContext{
		RuntimeID:                    strings.TrimSpace(runtimeID),
		AgentID:                      string(cfg.EffectiveHarness()),
		InstanceName:                 effectiveInstance,
		ProjectName:                  effectiveProjectName,
		ProjectRoot:                  effectiveRoot,
		StateDir:                     codebox.DefaultStateDir(),
		Isolation:                    plugins.Isolation(cfg.Isolation),
		NetworkMode:                  plugins.NetworkMode(cfg.NetworkMode.Effective()),
		RuntimeConfigs:               runtimeConfigs,
		Endpoints:                    endpoints,
		ProviderCaps:                 providerCaps,
		SelectedModel:                selectedModel,
		MCPConnectors:                mcpConnectors,
		BrowserMCPs:                  browserMCPs,
		Ports:                        ports,
		PortsConfigured:              cfg.PortsConfigured,
		BackendPort:                  codebox.DefaultPort,
		BackendUsername:              cfg.Username,
		BackendPassword:              cfg.Password,
		GitName:                      gitName,
		GitEmail:                     gitEmail,
		GitHubOrigin:                 strings.TrimSpace(cfg.GitHubRemote.URL),
		StartTimeout:                 cfg.StartTimeout,
		GuestCredentialsAcknowledged: cfg.GuestCredentialsAcknowledged,
	}, nil
}

// attachOverlayModelsToEndpoints merges user-selected and live-discovered model
// lists from ManagedOverlay onto each resolved InferenceEndpoint while
// preserving curated ModelCapabilities (vision, request params, and streaming
// tool-call compatibility notes).
func attachOverlayModelsToEndpoints(endpoints []plugins.InferenceEndpoint, effOverlay codebox.ManagedOverlay) []plugins.InferenceEndpoint {
	if len(endpoints) == 0 {
		return nil
	}
	overlayByInstance := make(map[string]codebox.ProviderOverlay, len(effOverlay.Providers))
	for _, p := range effOverlay.Providers {
		overlayByInstance[strings.TrimSpace(p.Kind)] = p
	}
	selectedInst, selectedModelID, hasSelected := strings.Cut(strings.TrimSpace(effOverlay.Model), "/")

	defaultOAI := defaultOpenAICompatibleModelSpecs()
	curatedOAICaps := make(map[string]plugins.ModelCapabilities, len(defaultOAI)*2)
	for _, cm := range defaultOAI {
		if id := cm.EffectiveID(); id != "" {
			curatedOAICaps[id] = cm.Capabilities
		}
		if api := strings.TrimSpace(cm.APIModelID); api != "" {
			curatedOAICaps[api] = cm.Capabilities
		}
	}

	out := make([]plugins.InferenceEndpoint, 0, len(endpoints))
	for _, ep := range endpoints {
		// When other explicit providers are present and the default
		// openai-compatible platform is disconnected, exclude it unless it was
		// explicitly carried in effOverlay.Providers.
		if ep.InstanceID == string(codebox.ProviderOpenAICompatible) && len(effOverlay.Providers) > 0 && !effOverlay.OpenAICompatibleEnabled {
			if _, explicit := overlayByInstance[ep.InstanceID]; !explicit {
				continue
			}
		}

		isDefaultOAI := ep.InstanceID == string(codebox.ProviderOpenAICompatible)
		if po, ok := overlayByInstance[ep.InstanceID]; ok && len(po.Models) > 0 {
			models := make([]plugins.ModelSpec, 0, len(po.Models))
			for _, m := range po.Models {
				apiID := strings.TrimSpace(m.ModelID)
				if apiID == "" {
					apiID = strings.TrimSpace(m.ID)
				}
				spec := plugins.ModelSpec{
					Alias:      strings.TrimSpace(m.ID),
					APIModelID: apiID,
					Name:       strings.TrimSpace(m.Name),
					Context:    m.Context,
					Output:     m.Output,
				}
				if isDefaultOAI {
					applyCuratedCapabilities(&spec, curatedOAICaps)
				}
				applyStreamingToolCallQuirk(&spec)
				models = append(models, spec)
			}
			ep.Models = models
		} else if isDefaultOAI && len(effOverlay.Models) > 0 {
			models := make([]plugins.ModelSpec, 0, len(effOverlay.Models))
			for _, m := range effOverlay.Models {
				apiID := strings.TrimSpace(m.ModelID)
				if apiID == "" {
					apiID = strings.TrimSpace(m.ID)
				}
				spec := plugins.ModelSpec{
					Alias:      strings.TrimSpace(m.ID),
					APIModelID: apiID,
					Name:       strings.TrimSpace(m.Name),
					Context:    m.Context,
					Output:     m.Output,
					Capabilities: plugins.ModelCapabilities{
						Vision:        m.Vision,
						RequestParams: cloneRequestParams(m.RequestBody),
					},
				}
				applyCuratedCapabilities(&spec, curatedOAICaps)
				applyStreamingToolCallQuirk(&spec)
				models = append(models, spec)
			}
			ep.Models = models
		} else if len(ep.Models) == 0 && isDefaultOAI {
			ep.Models = append([]plugins.ModelSpec(nil), defaultOAI...)
		}

		if hasSelected && selectedInst == ep.InstanceID && selectedModelID != "" {
			if _, found := ep.FindModel(selectedModelID); !found {
				spec := plugins.ModelSpec{
					Alias:      selectedModelID,
					APIModelID: selectedModelID,
					Name:       selectedModelID,
				}
				if isDefaultOAI {
					applyCuratedCapabilities(&spec, curatedOAICaps)
				}
				applyStreamingToolCallQuirk(&spec)
				ep.Models = append(ep.Models, spec)
			}
		}

		out = append(out, ep)
	}
	return out
}

func defaultOpenAICompatibleModelSpecs() []plugins.ModelSpec {
	choices := codebox.DefaultOpenAICompatibleModels()
	out := make([]plugins.ModelSpec, 0, len(choices))
	for _, choice := range choices {
		cfg := choice.ModelConfig()
		spec := plugins.ModelSpec{
			Alias:       strings.TrimSpace(cfg.ID),
			APIModelID:  strings.TrimSpace(cfg.ModelID),
			Name:        strings.TrimSpace(cfg.Name),
			Description: strings.TrimSpace(choice.Description),
			Context:     cfg.Context,
			Output:      cfg.Output,
			Default:     choice.Default,
			Capabilities: plugins.ModelCapabilities{
				Vision:        cfg.Vision,
				RequestParams: cloneRequestParams(cfg.RequestBody),
			},
		}
		applyStreamingToolCallQuirk(&spec)
		out = append(out, spec)
	}
	return out
}

func applyCuratedCapabilities(spec *plugins.ModelSpec, curated map[string]plugins.ModelCapabilities) {
	caps, found := curated[spec.Alias]
	if !found {
		caps, found = curated[spec.APIModelID]
	}
	if !found {
		return
	}
	if !spec.Capabilities.Vision {
		spec.Capabilities.Vision = caps.Vision
	}
	if !spec.Capabilities.Reasoning {
		spec.Capabilities.Reasoning = caps.Reasoning
	}
	if len(spec.Capabilities.RequestParams) == 0 && len(caps.RequestParams) > 0 {
		spec.Capabilities.RequestParams = cloneRequestParams(caps.RequestParams)
	}
	if !spec.Capabilities.StreamingToolCallsUnreliable && caps.StreamingToolCallsUnreliable {
		spec.Capabilities.StreamingToolCallsUnreliable = true
		spec.Capabilities.StreamingToolCallsNote = caps.StreamingToolCallsNote
	}
}

func applyStreamingToolCallQuirk(spec *plugins.ModelSpec) {
	if spec.Capabilities.StreamingToolCallsUnreliable {
		return
	}
	for _, candidate := range []string{spec.Alias, spec.APIModelID} {
		if reason := codebox.PiUnsupportedModelReason(candidate); reason != "" {
			spec.Capabilities.StreamingToolCallsUnreliable = true
			spec.Capabilities.StreamingToolCallsNote = reason
			return
		}
	}
}

func cloneRequestParams(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func resolveCoreSelectedModel(raw string, endpoints []plugins.InferenceEndpoint) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if len(endpoints) == 0 {
		return trimmed
	}
	targets := core.ProviderTargetsFromEndpoints(endpoints)
	if ref, ok := core.ResolveModelRef(trimmed, targets); ok {
		return ref.String()
	}
	return trimmed
}

// buildCoreRuntimeConfigs builds the per-runtime JSON configuration map passed
// to core.Dispatcher. Built-in runtimes serialize the already host-filtered
// codebox.Config fields; third-party runtime plugins resolve their config
// through core.ConfigResolver (which enforces FieldSpec trust boundaries).
func buildCoreRuntimeConfigs(reg *plugins.Registry, cfg codebox.Config, instance, projectRoot string) map[string]json.RawMessage {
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
		ports := make([]plugins.PortMapping, len(cfg.Ports))
		for i, pm := range cfg.Ports {
			ports[i] = plugins.PortMapping{Host: pm.Host, Guest: pm.Guest}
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
					Flags:   core.FlagOverrides{Runtime: id, Lang: i18n.ActiveCode()},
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
// inspection and non-launch lifecycle commands (stop, check, logs, shell,
// clean, doctor, workspace).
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

// validateLaunchDeferredConfig surfaces deferred environment configuration
// errors recorded by LoadConfigEnvQuiet before any runtime launch or
// destructive recreate runs, preserving the contract that read-only/non-launch
// commands remain unblocked by typos in start-only variables while launch
// commands (start, restart, recreate, attach, acp) fail closed.
func validateLaunchDeferredConfig(cfg codebox.Config, rtPlugin plugins.RuntimePlugin) error {
	if cfg.IsolationErr != nil {
		return cfg.IsolationErr
	}
	if cfg.StartTimeoutErr != nil {
		return cfg.StartTimeoutErr
	}
	if rtPlugin == nil {
		return nil
	}
	id := rtPlugin.Meta().ID
	caps := rtPlugin.Capabilities()
	if id == string(codebox.RuntimeMicrosandbox) {
		if cfg.SandboxResourcesErr != nil {
			return cfg.SandboxResourcesErr
		}
		if cfg.DNSNameserversErr != nil {
			return cfg.DNSNameserversErr
		}
		if cfg.GuestImageErr != nil {
			return cfg.GuestImageErr
		}
	}
	if caps.SupportsEgressPolicy || id == string(codebox.RuntimeMicrosandbox) {
		if cfg.NetworkModeErr != nil {
			return cfg.NetworkModeErr
		}
	}
	if id == string(codebox.RuntimeAgentVM) {
		tpl := strings.TrimSpace(cfg.AgentVMTemplate)
		if tpl == "" || tpl == codebox.DefaultAgentVMTemplate {
			if cfg.AgentVMResourcesErr != nil {
				return cfg.AgentVMResourcesErr
			}
		}
	}
	return nil
}

// buildCoreLaunchDispatcher constructs the plugin-driven core.Dispatcher and
// optional SealedGuestHost bridge used by launch actions (start, restart,
// recreate, attach, acp), resolving secret bindings and wiring create-time
// approval gates, gateway project secrets, sealed-workspace provisioning,
// pinned skills, managed guest secret files, and GitHub workspace setup.
func buildCoreLaunchDispatcher(
	ctx context.Context,
	inv InvocationContext,
	cfg codebox.Config,
	runtimeID string,
	action string,
	instance string,
	projectName string,
	projectRoot string,
	hasProject bool,
	overlay codebox.ManagedOverlay,
	launch *codebox.LaunchUX,
	interactive bool,
) (*core.Dispatcher, *codebox.SealedGuestHost, error) {
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return nil, nil, err
	}
	rtPlugin, err := inv.Registry.ResolveRuntime(strings.TrimSpace(runtimeID))
	if err != nil {
		return nil, nil, err
	}
	if err := validateLaunchDeferredConfig(cfg, rtPlugin); err != nil {
		return nil, nil, err
	}
	caps := rtPlugin.Capabilities()

	launchCtx, err := buildCoreLaunchContext(inv, cfg, rtPlugin.Meta().ID, instance, projectName, projectRoot, overlay)
	if err != nil {
		return nil, nil, err
	}
	launchCtx.UseACP = action == "acp"

	sealed := caps.WorkspaceMode == plugins.WorkspaceSealed
	guestHost := codebox.NewSealedGuestHost(cfg, launchCtx.InstanceName, overlay, nil, sealed)
	if launch != nil && sealed {
		guestHost.SetLaunchUX(launch)
	}
	if hasProject && caps.SecretTransport == plugins.SecretTransportProxy {
		if err := configureGatewayProjectSecretsWithInvocation(inv, guestHost, projectRoot); err != nil {
			if isLaunchAction(action) {
				return nil, nil, err
			}
			fmt.Fprintln(os.Stderr, ui18n.Tf("dispatch.warn.shared_secrets_unconfigured", map[string]any{"Err": err}))
		}
	}

	// Resolve credentials by runtime secret transport capability. Destructive
	// or stop-then-start operations (restart, recreate) fail closed immediately
	// if credentials cannot be resolved so an existing sandbox is never taken
	// down or destroyed before knowing credentials are available.
	switch caps.SecretTransport {
	case plugins.SecretTransportProxy:
		bindings, credGen, transientErr, fatalErr := guestHost.ResolveProxyBindings(ctx)
		if fatalErr != nil {
			return nil, nil, fatalErr
		}
		if transientErr != nil {
			if action == "restart" || action == "recreate" {
				return nil, nil, transientErr
			}
			launchCtx.BindingsUnresolvedError = transientErr
		} else {
			launchCtx.ResolvedBindings = bindings
			launchCtx.CredentialGeneration = credGen
		}
	case plugins.SecretTransportPlaintext:
		bindings, credGen, bindErr := guestHost.ResolvePlaintextProviderBindings(ctx)
		if bindErr != nil {
			if action == "restart" || action == "recreate" {
				return nil, nil, bindErr
			}
			launchCtx.BindingsUnresolvedError = bindErr
		} else {
			launchCtx.ResolvedBindings = bindings
			launchCtx.CredentialGeneration = credGen
		}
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
	if launch != nil {
		opts = append(opts, core.WithOnFirstStart(func() {
			launch.AnnounceFirstStart()
		}))
	}

	var skillsReconciled bool
	var dispatcher *core.Dispatcher
	if sealed {
		root := projectRoot
		opts = append(opts, core.WithBeforeCreate(func(context.Context) error {
			skillsReconciled = false
			if hasProject {
				return ensureDeclaredBindingApprovals(root)
			}
			return nil
		}))
		opts = append(opts,
			core.WithBeforeBackendLaunch(func(ctx context.Context, _ plugins.GuestSession) error {
				if dispatcher == nil {
					return nil
				}
				inst, ierr := dispatcher.Instance(rtPlugin.Meta().ID)
				if ierr != nil {
					return ierr
				}
				if err := guestHost.BeforeBackendLaunch(ctx, inst); err != nil {
					return err
				}
				skillsReconciled = true
				return nil
			}),
			core.WithBeforeRestart(func(ctx context.Context, inst plugins.RuntimeInstance) error {
				skillsReconciled = false
				return guestHost.BeforeRestart(ctx, inst)
			}),
			core.WithAfterStart(func(ctx context.Context, inst plugins.RuntimeInstance) error {
				reconciled := skillsReconciled
				skillsReconciled = false
				return guestHost.AfterStart(ctx, inst, reconciled)
			}),
			core.WithOnRecreateNeeded(func(ctx context.Context, inst plugins.RuntimeInstance, _ *plugins.ErrRecreateNeeded) error {
				skillsReconciled = false
				return guestHost.OnRecreateNeeded(ctx, inst)
			}),
			core.WithResolveRecoveryBindings(guestHost.ResolveRecoveryBindings),
		)
	}

	dispatcher, err = core.NewDispatcher(inv.Registry, launchCtx, opts...)
	if err != nil {
		return nil, nil, err
	}
	if !sealed {
		return dispatcher, nil, nil
	}
	return dispatcher, guestHost, nil
}

// resolveSealedWorkspaceRuntimeID resolves the runtime plugin ID for
// `codebox workspace` commands, preferring an explicit flag or project manifest
// runtime and otherwise picking the registered runtime advertising
// plugin.WorkspaceSealed.
func resolveSealedWorkspaceRuntimeID(reg *plugins.Registry, requested string) (string, error) {
	if reg == nil {
		return "", errors.New("missing plugin registry")
	}
	if req := strings.TrimSpace(requested); req != "" {
		rt, err := reg.ResolveRuntime(req)
		if err != nil {
			return "", err
		}
		if rt.Capabilities().WorkspaceMode != plugins.WorkspaceSealed {
			return "", errors.New(ui18n.Tf("dispatch.err.workspace_requires_sealed", map[string]any{"Runtime": rt.Meta().DisplayName}))
		}
		return rt.Meta().ID, nil
	}
	if rt, err := reg.ResolveRuntime(""); err == nil && rt.Capabilities().WorkspaceMode == plugins.WorkspaceSealed {
		return rt.Meta().ID, nil
	}
	for _, rt := range reg.Runtimes() {
		if rt.Capabilities().WorkspaceMode == plugins.WorkspaceSealed {
			return rt.Meta().ID, nil
		}
	}
	return "", errors.New(ui18n.T("dispatch.err.no_sealed_runtime"))
}

// waitLaunchReadyCore waits for full or backend readiness after StartOrReconcile,
// Restart, or Recreate so LaunchUX timing and checklists reflect true readiness.
func waitLaunchReadyCore(ctx context.Context, cfg codebox.Config, launch *codebox.LaunchUX, inst plugins.RuntimeInstance) error {
	if launch == nil || inst == nil {
		return nil
	}
	if cfg.Isolation == codebox.IsolationFull {
		return inst.WaitReady(ctx)
	}
	if cfg.StartTimeoutErr != nil {
		return cfg.StartTimeoutErr
	}
	endpoint, err := inst.Endpoint(ctx)
	if err != nil {
		return err
	}
	health := codebox.DefaultHealthConfig()
	health.Deadline = cfg.StartTimeout
	health.Quiet = launch.Terminal
	if !health.Quiet {
		health.Progress = os.Stderr
	}
	if err := codebox.WaitHealthy(ctx, endpoint, cfg.Username, cfg.Password, health, nil); err != nil {
		return wrapLocalizedError(ui18n.Tf("dispatch.err.backend_unhealthy_hint", map[string]any{"Err": err}), err)
	}
	return nil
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
		return 2, fmt.Errorf("unsupported action %q", action)
	}
	return 0, err
}
