// Package microsandbox implements the Microsandbox Sandbox Runtime plugin
// (plugins.RuntimePlugin, plugins.InstancePortInspector, plugins.RuntimeInstance,
// plugins.Reconciler, plugins.PortInspector, plugins.DesiredPortReporter,
// plugins.GuestSession, and plugins.StreamExecutor).
//
// It depends exclusively on packages/plugins, packages/plugins/rtutil, the
// Microsandbox Go SDK, golang.org/x/term, and the Go standard library — never
// on apps/* or any other plugin.
package microsandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/rtutil"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

const (
	defaultGuestLogPath   = "/var/log/codebox-agent.log"
	defaultStartTimeout   = 300 * time.Second
	defaultHardCap        = 30 * time.Minute
	defaultLaunchAttempts = 10
	defaultLaunchDelay    = 2 * time.Second
	defaultPollDelay      = 2 * time.Second
	defaultRelaunchLimit  = 3
	doctorTimeout         = 5 * time.Minute

	prepareExitReady    = 0
	prepareExitProgress = 2
	prepareExitIdle     = 3
)

var (
	_ plugins.RuntimePlugin          = (*Plugin)(nil)
	_ plugins.InstancePortInspector  = (*Plugin)(nil)
	_ plugins.RuntimeInstance        = (*Instance)(nil)
	_ plugins.Reconciler             = (*Instance)(nil)
	_ plugins.SealedWorkspaceChecker = (*Instance)(nil)
	_ plugins.RecoverableInstance    = (*Instance)(nil)
	_ plugins.PortInspector          = (*Instance)(nil)
	_ plugins.DesiredPortReporter    = (*Instance)(nil)
	_ plugins.GuestSession           = (*msbSession)(nil)
	_ plugins.StdinExecutor          = (*msbSession)(nil)
	_ plugins.StreamExecutor         = (*msbSession)(nil)

	errLegacyRawKeySandbox = errors.New("sandbox historique contenant une clé API en clair")
)

// Config holds the runtime-specific JSON configuration for Microsandbox.
type Config struct {
	CPUs           int                   `json:"cpus,omitempty"`
	MemoryMB       int                   `json:"memoryMB,omitempty"`
	GuestImage     string                `json:"guestImage,omitempty"`
	BrowserImage   string                `json:"browserImage,omitempty"`
	DNSNameservers []string              `json:"dnsNameservers,omitempty"`
	Ports          []plugins.PortMapping `json:"ports,omitempty"`
	NetworkMode    plugins.NetworkMode   `json:"networkMode,omitempty"`
}

func decodeConfig(raw json.RawMessage, reservedBackendPort uint16) (Config, error) {
	cfg := Config{
		CPUs:         DefaultCPUs,
		MemoryMB:     DefaultMemoryMB,
		GuestImage:   DefaultGuestImage,
		BrowserImage: DefaultBrowserImage,
	}
	if err := rtutil.DecodeStrictJSON(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("configuration microsandbox invalide : %w", err)
	}
	if cfg.CPUs < 1 || cfg.CPUs > MaxCPUs {
		return Config{}, fmt.Errorf("configuration microsandbox invalide : cpus doit être compris entre 1 et %d (reçu %d)", MaxCPUs, cfg.CPUs)
	}
	if cfg.MemoryMB < 1 || cfg.MemoryMB > MaxMemoryMB {
		return Config{}, fmt.Errorf("configuration microsandbox invalide : memoryMB doit être compris entre 1 et %d (reçu %d)", MaxMemoryMB, cfg.MemoryMB)
	}
	if err := ValidatePinnedImageRef(cfg.GuestImage); err != nil {
		return Config{}, fmt.Errorf("configuration microsandbox invalide (guestImage) : %w", err)
	}
	if err := ValidatePinnedImageRef(cfg.BrowserImage); err != nil {
		return Config{}, fmt.Errorf("configuration microsandbox invalide (browserImage) : %w", err)
	}
	for idx, ns := range cfg.DNSNameservers {
		trimmed := strings.TrimSpace(ns)
		if _, err := netip.ParseAddr(trimmed); err != nil {
			return Config{}, fmt.Errorf("configuration microsandbox invalide : adresse DNS %q invalide", ns)
		}
		cfg.DNSNameservers[idx] = trimmed
	}
	if cfg.NetworkMode != "" && !cfg.NetworkMode.Valid() {
		return Config{}, fmt.Errorf("configuration microsandbox invalide : mode réseau %q non pris en charge", cfg.NetworkMode)
	}
	if len(cfg.Ports) > 0 {
		if err := rtutil.ValidatePortMappings(cfg.Ports, reservedBackendPort); err != nil {
			return Config{}, fmt.Errorf("configuration microsandbox invalide (ports) : %w", err)
		}
	}
	return cfg, nil
}

// Option customizes a Plugin instance (primarily for testing).
type Option func(*Plugin)

// WithClient overrides the Microsandbox SDK client.
func WithClient(c Client) Option {
	return func(p *Plugin) {
		if c != nil {
			if sdk, ok := c.(SDKClient); ok {
				if sdk.EnsureInstalledFn == nil && p.runtimeInstaller != nil {
					sdk.EnsureInstalledFn = p.runtimeInstaller
				}
				if sdk.ValidateInstalledFn == nil && p.runtimeValidator != nil {
					sdk.ValidateInstalledFn = p.runtimeValidator
				}
				c = sdk
			}
			p.client = c
		}
	}
}

// WithRuntimeInstaller configures the verified Microsandbox runtime installer
// invoked by the default SDKClient.EnsureInstalled when the managed runtime is
// absent.
func WithRuntimeInstaller(fn func(ctx context.Context) error) Option {
	return func(p *Plugin) {
		p.runtimeInstaller = fn
		if sdk, ok := p.client.(SDKClient); ok {
			sdk.EnsureInstalledFn = fn
			p.client = sdk
		}
	}
}

// WithRuntimeValidator configures the read-only Microsandbox runtime integrity
// and provenance validator invoked by SDKClient.Doctor before executing msb.
func WithRuntimeValidator(fn func(ctx context.Context) error) Option {
	return func(p *Plugin) {
		p.runtimeValidator = fn
		if sdk, ok := p.client.(SDKClient); ok {
			sdk.ValidateInstalledFn = fn
			p.client = sdk
		}
	}
}

// WithCheckInstalled overrides the read-only host runtime probe.
func WithCheckInstalled(fn func(ctx context.Context) (bool, string)) Option {
	return func(p *Plugin) {
		if fn != nil {
			p.checkInstalled = fn
		}
	}
}

// WithHealthProbe overrides backend HTTP health probing.
func WithHealthProbe(fn func(ctx context.Context, endpoint, username, password string) bool) Option {
	return func(p *Plugin) {
		if fn != nil {
			p.healthProbe = fn
		}
	}
}

// WithOutput redirects informational and diagnostic writers.
func WithOutput(stdout, stderr io.Writer) Option {
	return func(p *Plugin) {
		if stdout != nil {
			p.stdout = stdout
		}
		if stderr != nil {
			p.stderr = stderr
		}
	}
}

// WithTimings customizes retry/polling intervals and hard caps for deterministic tests.
func WithTimings(launchDelay, pollDelay, hardCap time.Duration, launchAttempts int) Option {
	return func(p *Plugin) {
		if launchDelay >= 0 {
			p.launchDelay = launchDelay
		}
		if pollDelay >= 0 {
			p.pollDelay = pollDelay
		}
		if hardCap > 0 {
			p.hardCap = hardCap
		}
		if launchAttempts > 0 {
			p.launchAttempts = launchAttempts
		}
	}
}

// Plugin registers the Microsandbox microVM sandbox runtime.
type Plugin struct {
	client           Client
	runtimeInstaller func(ctx context.Context) error
	runtimeValidator func(ctx context.Context) error
	checkInstalled   func(ctx context.Context) (bool, string)
	healthProbe      func(ctx context.Context, endpoint, username, password string) bool
	stdout           io.Writer
	stderr           io.Writer
	launchDelay      time.Duration
	pollDelay        time.Duration
	hardCap          time.Duration
	launchAttempts   int
}

// New constructs a Microsandbox RuntimePlugin configured with opts.
func New(opts ...Option) *Plugin {
	p := &Plugin{
		client: SDKClient{
			EnsureInstalledFn:   EnsureRuntime,
			ValidateInstalledFn: ValidateInstalledRuntime,
		},
		runtimeInstaller: EnsureRuntime,
		runtimeValidator: ValidateInstalledRuntime,
		checkInstalled: func(_ context.Context) (bool, string) {
			_, err := msb.ResolveRuntime(msb.RuntimeConfig{})
			return err == nil, ""
		},
		healthProbe: func(ctx context.Context, endpoint, user, pass string) bool {
			return rtutil.ProbeHTTPHealth(ctx, nil, endpoint, user, pass)
		},
		stdout:         os.Stdout,
		stderr:         os.Stderr,
		launchDelay:    defaultLaunchDelay,
		pollDelay:      defaultPollDelay,
		hardCap:        defaultHardCap,
		launchAttempts: defaultLaunchAttempts,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

func (p *Plugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{
		ID:          PluginID,
		DisplayName: "Microsandbox",
		Description: "MicroVM isolée avec workspace scellé, proxy de secrets réseau et contrôle des flux sortants.",
	}
}

func (p *Plugin) Capabilities() plugins.RuntimeCapabilities {
	return plugins.RuntimeCapabilities{
		WorkspaceMode:        plugins.WorkspaceSealed,
		SecretTransport:      plugins.SecretTransportProxy,
		SupportsBackendMode:  true,
		SupportsNonTTYStream: true,
		SupportsHostLoopback: true,
		SupportsPortForward:  true,
		SupportsEgressPolicy: true,
		SupportsBrowserImage: true,
		SupportsReconcile:    true,
	}
}

func (p *Plugin) ConfigFields() []plugins.FieldSpec {
	return []plugins.FieldSpec{
		{
			Key:         "cpus",
			Label:       "CPU alloués",
			Description: "Nombre de vCPU alloués à la microVM Microsandbox.",
			Kind:        plugins.FieldInt,
			Advanced:    true,
			Default:     DefaultCPUs,
			EnvVar:      "CODEBOX_CPUS",
		},
		{
			Key:         "memoryMB",
			Label:       "Mémoire (Mio)",
			Description: "Mémoire vive en Mio allouée à la microVM Microsandbox.",
			Kind:        plugins.FieldInt,
			Advanced:    true,
			Default:     DefaultMemoryMB,
			EnvVar:      "CODEBOX_MEMORY_MB",
		},
		{
			Key:         "guestImage",
			Label:       "Image invitée standard",
			Description: "Référence OCI épinglée par empreinte @sha256 utilisée pour la microVM.",
			Kind:        plugins.FieldString,
			Advanced:    true,
			Default:     DefaultGuestImage,
			EnvVar:      "CODEBOX_GUEST_IMAGE",
			Validate: func(v any) error {
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return nil
				}
				return ValidatePinnedImageRef(s)
			},
		},
		{
			Key:         "browserImage",
			Label:       "Image invitée navigateur",
			Description: "Référence OCI épinglée par empreinte @sha256 utilisée avec le profil navigateur MCP.",
			Kind:        plugins.FieldString,
			Advanced:    true,
			Default:     DefaultBrowserImage,
			EnvVar:      "CODEBOX_BROWSER_IMAGE",
			Validate: func(v any) error {
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return nil
				}
				return ValidatePinnedImageRef(s)
			},
		},
	}
}

func (p *Plugin) CheckInstalled(ctx context.Context) (bool, string) {
	return p.checkInstalled(ctx)
}

// GuestLoopbackURL maps a host loopback TCP port to the guest-reachable
// Microsandbox loopback gateway URL.
func (p *Plugin) GuestLoopbackURL(port int) (string, error) {
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("port loopback hôte invalide %d (attendu entre 1 et 65535)", port)
	}
	return fmt.Sprintf("http://%s:%d/v1", LocalModelHost, port), nil
}

// enumerateSandboxes lists every Microsandbox instance codebox owns: labelled
// managed sandboxes plus the unlabelled legacy singleton ("codebox-sandbox")
// deduplicated and sorted by name.
func (p *Plugin) enumerateSandboxes(ctx context.Context) ([]SandboxInfo, error) {
	sandboxes, err := p.client.List(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(sandboxes)+1)
	out := make([]SandboxInfo, 0, len(sandboxes)+1)
	for _, sb := range sandboxes {
		if seen[sb.Name] {
			continue
		}
		seen[sb.Name] = true
		out = append(out, sb)
	}
	if legacy, exists, err := p.client.Lookup(ctx, LegacySandboxName); err != nil {
		return nil, err
	} else if exists && !seen[legacy.Name] {
		out = append(out, legacy)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (p *Plugin) RunningInstances(ctx context.Context) ([]string, error) {
	sandboxes, err := p.enumerateSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, sb := range sandboxes {
		if sb.Status == "running" {
			names = append(names, sb.Name)
		}
	}
	sort.Strings(names)
	return names, nil
}

func (p *Plugin) StopInstance(ctx context.Context, name string) error {
	sb, exists, err := p.client.Lookup(ctx, name)
	if err != nil {
		return err
	}
	if !exists {
		_, _ = fmt.Fprintf(p.stdout, "%s n'existe pas.\n", name)
		return nil
	}
	if sb.Status != "running" {
		_, _ = fmt.Fprintf(p.stdout, "%s n'est pas en cours d'exécution.\n", name)
		return nil
	}
	_, _ = fmt.Fprintf(p.stdout, "Arrêt de %s...\n", name)
	return p.client.Stop(ctx, name)
}

func (p *Plugin) InstancePortMappings(ctx context.Context, name string) ([]plugins.PortMapping, error) {
	return p.client.AppliedPortMappings(ctx, name)
}

// RevokeCredential drops proxy registrations for the removed host credential
// across all managed Microsandbox instances (or a single named instance when
// req.Instance is set) — live (NoRestart) for running instances and next-start
// for stopped instances. When req.DryRun is true, it reports affected instances
// and guest env names without mutating any sandbox.
func (p *Plugin) RevokeCredential(ctx context.Context, req plugins.RevokeRequest) (plugins.RevokeResult, error) {
	if inst := strings.TrimSpace(req.Instance); inst != "" {
		sb, exists, err := p.client.Lookup(ctx, inst)
		if err != nil {
			return plugins.RevokeResult{}, fmt.Errorf("%w: %v", plugins.ErrRuntimeLookupFailed, err)
		}
		if !exists {
			return plugins.RevokeResult{}, nil
		}
		guestEnvs := append([]string(nil), req.GuestEnvs...)
		if len(guestEnvs) == 0 {
			guestEnvs = rtutil.FallbackGuestEnvsForEntry(req.EffectiveEntry())
		}
		if len(guestEnvs) == 0 {
			return plugins.RevokeResult{}, fmt.Errorf("type d'identifiant inconnu %q", req.EffectiveEntry())
		}
		live := sb.Status == "running"
		if !req.DryRun {
			if err := p.client.RemoveSecrets(ctx, inst, guestEnvs, live); err != nil {
				return plugins.RevokeResult{}, fmt.Errorf("révocation de %s sur %s : %w", req.EffectiveEntry(), inst, err)
			}
		}
		res := plugins.RevokeResult{
			RevokedEnvs: guestEnvs,
		}
		if live {
			res.LiveRevoked = []string{inst}
			res.PlaceholderDangles = true
		} else {
			res.StoppedCleared = []string{inst}
		}
		return res, nil
	}

	sandboxes, err := p.enumerateSandboxes(ctx)
	if err != nil {
		return plugins.RevokeResult{}, err
	}

	entry := req.EffectiveEntry()
	stateDir := req.StateDir
	if strings.TrimSpace(stateDir) == "" {
		stateDir = rtutil.DefaultStateDir()
	}

	var res plugins.RevokeResult
	type planned struct {
		instance  string
		guestEnvs []string
		live      bool
	}
	var removals []planned

	for _, sb := range sandboxes {
		st, readErr := rtutil.ReadRuntimeInstanceState(stateDir, PluginID, sb.Name)
		if readErr != nil {
			// Unreadable state fails conservatively as pending.
			st = nil
		}
		fallbackEnvs := req.GuestEnvs
		if len(fallbackEnvs) == 0 {
			fallbackEnvs = rtutil.FallbackGuestEnvsForEntry(entry)
		}
		verdict, guestEnvs, _ := rtutil.EvaluateBoundEntry(st, entry, req.Store, fallbackEnvs)
		switch verdict {
		case rtutil.VerdictOther:
			res.SkippedEnv = append(res.SkippedEnv, sb.Name)
			continue
		case rtutil.VerdictPending:
			res.Pending = append(res.Pending, sb.Name)
			persisted, perr := p.client.PersistedSecretEnvs(ctx, sb.Name)
			if perr != nil {
				return res, fmt.Errorf("révocation de %s refusée : l'état de la sandbox %s est absent ou illisible et ses secrets persistés ne peuvent pas être inspectés : %w", entry, sb.Name, perr)
			}
			if req.AffectsInference || entryMayFeedProvider(entry) {
				for _, env := range persisted {
					if isInstanceProviderGuestEnv(env) {
						guestEnvs = appendUnique(guestEnvs, env)
					}
				}
				sort.Strings(guestEnvs)
			}
			if len(guestEnvs) == 0 {
				return res, fmt.Errorf("révocation de %s refusée : l'état de la sandbox %s est absent ou illisible et les variables d'environnement invitées affectées ne peuvent pas être déterminées", entry, sb.Name)
			}
		}
		if len(guestEnvs) == 0 {
			continue
		}
		removals = append(removals, planned{
			instance:  sb.Name,
			guestEnvs: guestEnvs,
			live:      sb.Status == "running",
		})
	}

	for _, rm := range removals {
		if !req.DryRun {
			if err := p.client.RemoveSecrets(ctx, rm.instance, rm.guestEnvs, rm.live); err != nil {
				return res, fmt.Errorf("révocation de %s sur %s : %w", entry, rm.instance, err)
			}
		}
		for _, env := range rm.guestEnvs {
			res.RevokedEnvs = appendUnique(res.RevokedEnvs, env)
		}
		if rm.live {
			res.LiveRevoked = append(res.LiveRevoked, rm.instance)
			res.PlaceholderDangles = true
		} else {
			res.StoppedCleared = append(res.StoppedCleared, rm.instance)
		}
	}
	sort.Strings(res.RevokedEnvs)
	return res, nil
}

func isInstanceProviderGuestEnv(env string) bool {
	return strings.HasPrefix(env, "CODEBOX_PROVIDER_") && strings.HasSuffix(env, "_API_KEY")
}

func entryMayFeedProvider(entry string) bool {
	trimmed := strings.TrimSpace(entry)
	if trimmed == "" {
		return false
	}
	kind, _, hasColon := strings.Cut(trimmed, ":")
	switch kind {
	case "openai-compatible", "mistral":
		return true
	case "github", "context7":
		return !hasColon
	default:
		return false
	}
}

// Open validates spec and returns a project-scoped Microsandbox RuntimeInstance.
func (p *Plugin) Open(spec plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	if strings.TrimSpace(spec.InstanceName) == "" {
		return nil, errors.New("microsandbox : le nom d'instance du projet est requis")
	}
	iso := spec.Isolation
	if iso == "" {
		iso = plugins.IsolationFull
	}
	if !iso.Valid() {
		return nil, fmt.Errorf("microsandbox : niveau d'isolation invalide %q", iso)
	}
	spec.Isolation = iso

	bp := rtutil.EffectiveBackendPort(spec.BackendPort)
	cfg, err := decodeConfig(spec.RuntimeConfig, bp)
	if err != nil {
		return nil, err
	}
	if spec.NetworkMode != "" && !spec.NetworkMode.Valid() {
		return nil, fmt.Errorf("microsandbox : mode réseau invalide %q", spec.NetworkMode)
	}
	if spec.PortsConfigured && len(spec.Ports) > 0 {
		portsCopy := append([]plugins.PortMapping(nil), spec.Ports...)
		if err := rtutil.ValidatePortMappings(portsCopy, bp); err != nil {
			return nil, fmt.Errorf("microsandbox : %w", err)
		}
		spec.Ports = portsCopy
	}
	if strings.TrimSpace(spec.StateDir) == "" {
		spec.StateDir = rtutil.DefaultStateDir()
	}
	return &Instance{
		plugin: p,
		spec:   spec,
		cfg:    cfg,
	}, nil
}

// Instance is a project-scoped Microsandbox microVM lifecycle handle.
type Instance struct {
	plugin *Plugin
	spec   plugins.RuntimeOpenSpec
	cfg    Config
}

func (i *Instance) PluginID() string     { return PluginID }
func (i *Instance) InstanceName() string { return i.spec.InstanceName }

func (i *Instance) backendPort() uint16 {
	return rtutil.EffectiveBackendPort(i.spec.BackendPort)
}

func (i *Instance) portsConfigured() bool {
	return i.spec.PortsConfigured || len(i.cfg.Ports) > 0
}

func (i *Instance) effectivePorts() []plugins.PortMapping {
	if i.spec.PortsConfigured {
		return append([]plugins.PortMapping(nil), i.spec.Ports...)
	}
	if len(i.cfg.Ports) > 0 {
		return append([]plugins.PortMapping(nil), i.cfg.Ports...)
	}
	return nil
}

func (i *Instance) effectiveNetworkMode() plugins.NetworkMode {
	if i.spec.NetworkMode != "" {
		return i.spec.NetworkMode.Effective()
	}
	return i.cfg.NetworkMode.Effective()
}

func (i *Instance) effectiveImage() string {
	if i.spec.AgentSpec.NeedsBrowser {
		return i.cfg.BrowserImage
	}
	return i.cfg.GuestImage
}

func (i *Instance) guestLogPath() string {
	if p := strings.TrimSpace(i.spec.AgentSpec.GuestLogPath); p != "" {
		return p
	}
	return defaultGuestLogPath
}

// DesiredPorts reports all host TCP ports this instance will bind on creation
// or recreation (backend server port in backend mode + user-configured ports).
func (i *Instance) DesiredPorts() []plugins.PortMapping {
	var out []plugins.PortMapping
	if i.spec.Isolation == plugins.IsolationBackend {
		bp := i.backendPort()
		out = append(out, plugins.PortMapping{Host: bp, Guest: bp})
	}
	if i.portsConfigured() {
		out = append(out, i.effectivePorts()...)
	}
	return out
}

func (i *Instance) PortMappings(ctx context.Context) ([]plugins.PortMapping, error) {
	return i.plugin.client.AppliedPortMappings(ctx, i.spec.InstanceName)
}

func (i *Instance) composeGuestEnv() map[string]string {
	env := make(map[string]string, len(i.spec.AgentSpec.BootEnv)+5)
	for k, v := range i.spec.AgentSpec.BootEnv {
		env[k] = v
	}
	if i.spec.GitName != "" {
		env["CODEBOX_GIT_NAME"] = i.spec.GitName
	}
	if i.spec.GitEmail != "" {
		env["CODEBOX_GIT_EMAIL"] = i.spec.GitEmail
	}
	if i.spec.Isolation == plugins.IsolationBackend {
		if i.spec.BackendUsername != "" {
			if _, ok := env["OPENCODE_SERVER_USERNAME"]; !ok {
				env["OPENCODE_SERVER_USERNAME"] = i.spec.BackendUsername
			}
		}
		if i.spec.BackendPassword != "" {
			if _, ok := env["OPENCODE_SERVER_PASSWORD"]; !ok {
				env["OPENCODE_SERVER_PASSWORD"] = i.spec.BackendPassword
			}
			if _, ok := env["OPENCODE_PASSWORD"]; !ok {
				env["OPENCODE_PASSWORD"] = i.spec.BackendPassword
			}
		}
	}
	return env
}

func (i *Instance) composeStartScript() string {
	tail := "exec sleep infinity"
	if i.spec.Isolation == plugins.IsolationBackend && len(i.spec.AgentSpec.ServerEntrypoint) > 0 {
		tail = "exec " + rtutil.ShellJoin(i.spec.AgentSpec.ServerEntrypoint)
	}
	prep := i.spec.AgentSpec.PrepScript
	if prep != "" && !strings.HasSuffix(prep, "\n") {
		prep += "\n"
	}
	if prep == "" {
		return "#!/bin/sh\nset -eu\n" + tail + "\n"
	}
	return prep + tail + "\n"
}

func (i *Instance) effectiveLocalModelPorts() []int {
	return effectiveLocalModelPorts(i.spec.LocalModelPort, i.spec.LocalModelPorts)
}

func (i *Instance) sandboxSpec() SandboxSpec {
	image := i.effectiveImage()
	bindings := SecretBindingSpecs(i.spec.ResolvedBindings)
	localPorts := i.effectiveLocalModelPorts()
	firstLocalPort := 0
	if len(localPorts) > 0 {
		firstLocalPort = localPorts[0]
	}
	return SandboxSpec{
		Name:                i.spec.InstanceName,
		Image:               image,
		Isolation:           i.spec.Isolation,
		Env:                 i.composeGuestEnv(),
		CPUs:                i.cfg.CPUs,
		MemoryMB:            i.cfg.MemoryMB,
		BackendPort:         i.backendPort(),
		Ports:               i.effectivePorts(),
		PortsConfigured:     i.portsConfigured(),
		LocalModelPort:      firstLocalPort,
		LocalModelPorts:     localPorts,
		DNSNameservers:      normalizeDNSNameservers(i.cfg.DNSNameservers),
		NetworkMode:         i.effectiveNetworkMode(),
		AllowedDestinations: StrictAllowedDestinations(image, i.spec.AllowedEgressDestinations, bindings),
		SealedWorkspace:     true,
		Bindings:            bindings,
		StartScript:         i.composeStartScript(),
	}
}

func (i *Instance) requireSealedWorkspace(ctx context.Context) error {
	mounted, err := i.plugin.client.WorkspaceMount(ctx, i.spec.InstanceName)
	if err != nil {
		return fmt.Errorf("impossible de lire la provenance de /workspace de %s ; refus d'utiliser une instance dont l'isolation du workspace ne peut pas être vérifiée : %w", i.spec.InstanceName, err)
	}
	if mounted != "" {
		return fmt.Errorf("%s a été créée avec %s monté depuis le poste sur /workspace, ce qui expose la copie du poste à la sandbox ; recréez-la avec 'codebox clean --runtime microsandbox' puis 'codebox start --runtime microsandbox'", i.spec.InstanceName, mounted)
	}
	owned, err := i.plugin.client.WorkspaceOwned(ctx, i.spec.InstanceName)
	if err != nil {
		return fmt.Errorf("impossible de confirmer que /workspace de %s est un stockage propre à la sandbox : %w", i.spec.InstanceName, err)
	}
	if !owned {
		return fmt.Errorf("/workspace de %s n'est pas un stockage propre à la sandbox ; recréez-la avec 'codebox clean --runtime microsandbox' puis 'codebox start --runtime microsandbox'", i.spec.InstanceName)
	}
	return nil
}

// rejectLegacyRawKey fails closed if the persisted guest environment cannot be
// read or holds any plaintext secret value instead of the exact expected
// Microsandbox placeholder ("$MSB_<VAR>" or custom Placeholder).
func (i *Instance) rejectLegacyRawKey(ctx context.Context) error {
	env, err := i.plugin.client.Env(ctx, i.spec.InstanceName)
	if err != nil {
		return fmt.Errorf("impossible de lire l'environnement de la sandbox %s pour vérifier l'absence de secrets en clair : %w", i.spec.InstanceName, err)
	}
	checked := make(map[string]string, len(builtinManagedSecretEnvs)+len(i.spec.ResolvedBindings))
	for _, envName := range builtinManagedSecretEnvs {
		checked[envName] = PlaceholderFor(envName)
	}
	for _, b := range i.spec.ResolvedBindings {
		if b.Binding.GuestEnv == "" {
			continue
		}
		expected := b.Binding.Placeholder
		if expected == "" {
			expected = PlaceholderFor(b.Binding.GuestEnv)
		}
		checked[b.Binding.GuestEnv] = expected
	}
	names := make([]string, 0, len(checked))
	for name := range checked {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		val, ok := env[name]
		if !ok {
			continue
		}
		if val == checked[name] {
			continue
		}
		return fmt.Errorf("%s stocke %s en clair dans l'environnement persisté de la sandbox ; lancez 'codebox recreate --runtime microsandbox' pour la recréer derrière le proxy de secrets : %w",
			i.spec.InstanceName, name, errLegacyRawKeySandbox)
	}
	return nil
}

// persistedRuntimeMismatchReasons inspects the persisted sandbox startup script
// and network port mappings to detect creation-fixed incompatibilities (full vs
// backend mode, full-mode leaked backend port, or backend-mode startup command
// / published backend port drift) even when host state tracking is absent or
// predates GuestProfile tracking.
func (i *Instance) persistedRuntimeMismatchReasons(ctx context.Context) []string {
	script, err := i.plugin.client.StartScript(ctx, i.spec.InstanceName)
	if err != nil {
		return []string{fmt.Sprintf("impossible de lire le script de démarrage persisté de la sandbox : %v", err)}
	}
	trimmedScript := strings.TrimSpace(script)
	if trimmedScript != "" {
		createdFull := strings.Contains(trimmedScript, "sleep infinity")
		desiredFull := i.spec.Isolation == plugins.IsolationFull
		if createdFull != desiredFull {
			createdMode := plugins.IsolationBackend
			if createdFull {
				createdMode = plugins.IsolationFull
			}
			requestedMode := i.spec.Isolation
			if requestedMode == "" {
				requestedMode = plugins.IsolationFull
			}
			return []string{fmt.Sprintf("mode d'isolation du script de démarrage persisté incompatible (%s -> %s)", createdMode, requestedMode)}
		}
	}

	bp := i.backendPort()
	if i.spec.Isolation == plugins.IsolationFull {
		forwarded, err := i.plugin.client.ServerPortForwarded(ctx, i.spec.InstanceName, bp)
		if err != nil {
			return []string{fmt.Sprintf("impossible de vérifier si la configuration réseau enregistrée transmet toujours le port du serveur backend : %v", err)}
		}
		if forwarded {
			return []string{fmt.Sprintf("la sandbox en mode complet transmet encore le port %d réservé au mode backend ; les mappages de ports enregistrés ne peuvent pas être modifiés sur place", bp)}
		}
		return nil
	}

	if i.spec.Isolation != plugins.IsolationBackend {
		return nil
	}

	var reasons []string
	if trimmedScript == "" {
		reasons = append(reasons, "script de démarrage persisté absent pour le mode backend")
	} else {
		execArgs, hasExec := extractExecArgs(trimmedScript)
		if len(i.spec.AgentSpec.ServerEntrypoint) > 0 {
			if !hasExec || !stringSlicesEqual(execArgs, i.spec.AgentSpec.ServerEntrypoint) {
				if persistedPort, ok := extractPortArg(execArgs); ok && persistedPort != strconv.Itoa(int(bp)) {
					reasons = append(reasons, fmt.Sprintf("commande de démarrage backend persistée incompatible (port %s -> %d)", persistedPort, bp))
				} else {
					reasons = append(reasons, "commande de démarrage backend persistée incompatible")
				}
			}
		} else if hasExec {
			if persistedPort, ok := extractPortArg(execArgs); ok && persistedPort != strconv.Itoa(int(bp)) {
				reasons = append(reasons, fmt.Sprintf("port du script de démarrage backend persisté incompatible (%s -> %d)", persistedPort, bp))
			}
		}
	}

	ports, err := i.plugin.client.AppliedPortMappings(ctx, i.spec.InstanceName)
	if err != nil {
		reasons = append(reasons, fmt.Sprintf("impossible de vérifier si la configuration réseau enregistrée publie le port backend %d : %v", bp, err))
	} else if !hasExactPortMapping(ports, plugins.PortMapping{Host: bp, Guest: bp}) {
		reasons = append(reasons, fmt.Sprintf("le port backend %d n'est pas publié dans les mappages de ports persistés de la sandbox", bp))
	}
	return reasons
}

func (i *Instance) rejectPersistedRuntimeMismatch(ctx context.Context) error {
	reasons := i.persistedRuntimeMismatchReasons(ctx)
	if len(reasons) == 0 {
		return nil
	}
	return &plugins.ErrRecreateNeeded{
		RuntimeID: PluginID,
		Instance:  i.spec.InstanceName,
		Reason:    formatCreationFixedReasons(reasons),
		Reasons:   reasons,
	}
}

func hasExactPortMapping(ports []plugins.PortMapping, want plugins.PortMapping) bool {
	for _, pm := range ports {
		if pm.Host == want.Host && pm.Guest == want.Guest {
			return true
		}
	}
	return false
}

func extractExecArgs(script string) ([]string, bool) {
	lines := strings.Split(script, "\n")
	for idx := len(lines) - 1; idx >= 0; idx-- {
		trimmed := strings.TrimSpace(lines[idx])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		var rest string
		switch {
		case strings.HasPrefix(trimmed, "exec "):
			rest = strings.TrimSpace(trimmed[len("exec "):])
		case strings.HasPrefix(trimmed, "exec\t"):
			rest = strings.TrimSpace(trimmed[len("exec\t"):])
		default:
			return nil, false
		}
		if rest == "" {
			return nil, false
		}
		return splitShellWords(rest)
	}
	return nil, false
}

func splitShellWords(line string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasToken := false

	for idx := 0; idx < len(line); idx++ {
		ch := line[idx]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			hasToken = true
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if inDouble {
			switch ch {
			case '"':
				inDouble = false
			case '\\':
				escaped = true
			default:
				cur.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case ' ', '\t':
			if hasToken {
				words = append(words, cur.String())
				cur.Reset()
				hasToken = false
			}
		case '\'':
			inSingle = true
			hasToken = true
		case '"':
			inDouble = true
			hasToken = true
		case '\\':
			escaped = true
			hasToken = true
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}
	if inSingle || inDouble || escaped {
		return nil, false
	}
	if hasToken {
		words = append(words, cur.String())
	}
	return words, len(words) > 0
}

func extractPortArg(args []string) (string, bool) {
	for idx := 0; idx < len(args); idx++ {
		if (args[idx] == "--port" || args[idx] == "-p") && idx+1 < len(args) {
			return args[idx+1], true
		}
		if v, ok := strings.CutPrefix(args[idx], "--port="); ok && v != "" {
			return v, true
		}
		if v, ok := strings.CutPrefix(args[idx], "-p="); ok && v != "" {
			return v, true
		}
	}
	return "", false
}

func (i *Instance) relaunchCommand() string {
	return "nohup sh " + GuestEntrypoint + " >" + rtutil.ShellQuote(i.guestLogPath()) + " 2>&1 & pid=$!; sleep 1; kill -0 \"$pid\" 2>/dev/null"
}

func (i *Instance) launchStartScript(ctx context.Context) error {
	attempts := i.plugin.launchAttempts
	if attempts <= 0 {
		attempts = defaultLaunchAttempts
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		res, err := i.plugin.client.Exec(ctx, i.spec.InstanceName, i.relaunchCommand())
		if err == nil && res.ExitCode == 0 {
			return nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("l'exécution dans la sandbox s'est terminée avec le code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		if attempt == attempts {
			break
		}
		if i.plugin.launchDelay > 0 {
			select {
			case <-time.After(i.plugin.launchDelay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return fmt.Errorf("échec du lancement du script de démarrage dans %s : %w", i.spec.InstanceName, lastErr)
}

// builtinManagedSecretEnvs lists every built-in managed secret guest env var
// (plus legacy pre-rename aliases) that must be unregistered from the
// Microsandbox proxy whenever absent from the desired binding set, even when
// host-side provenance is missing or predates AppliedGuestEnvs.
var builtinManagedSecretEnvs = []string{
	"OPENAI_COMPATIBLE_API_KEY",
	"MISTRAL_API_KEY",
	legacyPreProxyAPIKeyEnv,
	"GITHUB_TOKEN",
	"CONTEXT7_API_KEY",
}

func (i *Instance) persistedSecretEnvs(ctx context.Context) ([]string, error) {
	return i.plugin.client.PersistedSecretEnvs(ctx, i.spec.InstanceName)
}

func (i *Instance) acquireInstanceLock(ctx context.Context) (func(), error) {
	lock := &rtutil.InstanceLock{
		Path: rtutil.InstanceLockPath(i.spec.StateDir, i.spec.InstanceName),
	}
	release, err := lock.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("une autre opération codebox est en cours pour %s : %w", i.spec.InstanceName, err)
	}
	return release, nil
}

func (i *Instance) modifyNextStart(ctx context.Context, previouslyBoundEnvs []string) error {
	persistedEnvs, err := i.persistedSecretEnvs(ctx)
	if err != nil {
		return fmt.Errorf("inspection des secrets persistés de %s avant mise à jour : %w", i.spec.InstanceName, err)
	}
	bindings := SecretBindingSpecs(i.spec.ResolvedBindings)
	desiredSet := make(map[string]bool, len(bindings))
	envRemoveSet := make(map[string]bool, len(bindings)+len(builtinManagedSecretEnvs)+len(previouslyBoundEnvs)+len(persistedEnvs))
	for _, b := range bindings {
		desiredSet[b.GuestEnv] = true
		envRemoveSet[b.GuestEnv] = true
	}
	var secretsRemove []string
	addCandidate := func(env string) {
		env = strings.TrimSpace(env)
		if env == "" {
			return
		}
		envRemoveSet[env] = true
		if !desiredSet[env] {
			secretsRemove = appendUnique(secretsRemove, env)
		}
	}
	for _, env := range builtinManagedSecretEnvs {
		addCandidate(env)
	}
	for _, env := range previouslyBoundEnvs {
		addCandidate(env)
	}
	for _, env := range persistedEnvs {
		addCandidate(env)
	}
	envRemove := make([]string, 0, len(envRemoveSet))
	for k := range envRemoveSet {
		envRemove = append(envRemove, k)
	}
	sort.Strings(envRemove)
	sort.Strings(secretsRemove)
	return i.plugin.client.ModifyNextStart(ctx, i.spec.InstanceName, i.composeGuestEnv(), envRemove, bindings, secretsRemove)
}

// VerifySealedWorkspace verifies fail-closed that /workspace is guest-owned
// (never a host bind mount) before any host-to-guest workspace transfer.
func (i *Instance) VerifySealedWorkspace(ctx context.Context) error {
	return i.requireSealedWorkspace(ctx)
}

func (i *Instance) runBeforeBackendLaunch(ctx context.Context) error {
	if i.spec.Isolation != plugins.IsolationBackend || i.spec.BeforeBackendLaunch == nil {
		return nil
	}
	return i.spec.BeforeBackendLaunch(ctx, &msbSession{inst: i})
}

func (i *Instance) createAndBoot(ctx context.Context) error {
	if i.spec.OnFirstStart != nil {
		i.spec.OnFirstStart()
	}
	spec := i.sandboxSpec()
	_, _ = fmt.Fprintf(i.plugin.stdout, "Création de la microVM %s...\n", i.spec.InstanceName)
	if err := i.plugin.client.Create(ctx, spec); err != nil {
		return err
	}
	if len(spec.Bindings) > 0 {
		if err := i.plugin.client.RotateSecretsLive(ctx, i.spec.InstanceName, spec.Bindings); err != nil {
			_ = i.plugin.client.Remove(ctx, i.spec.InstanceName)
			return fmt.Errorf("la rotation des identifiants de %s vers le proxy de secrets a échoué (%w) ; la sandbox incomplète a été supprimée, relancez le démarrage", i.spec.InstanceName, err)
		}
	}
	if err := i.launchStartScript(ctx); err != nil {
		return err
	}
	if i.spec.Isolation == plugins.IsolationFull {
		return i.WaitReady(ctx)
	}
	return nil
}

// Start creates or boots the Microsandbox instance with sealed workspace and
// secret-proxy invariants enforced fail-closed.
func (i *Instance) Start(ctx context.Context) error {
	if i.spec.BindingsUnresolvedError != nil {
		return i.spec.BindingsUnresolvedError
	}
	if err := i.plugin.client.EnsureInstalled(ctx); err != nil {
		return err
	}
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return i.startLocked(ctx)
}

func (i *Instance) startLocked(ctx context.Context) error {
	if i.spec.BindingsUnresolvedError != nil {
		return i.spec.BindingsUnresolvedError
	}
	statePath := rtutil.RuntimeInstanceStatePath(i.spec.StateDir, PluginID, i.spec.InstanceName)
	applied, err := rtutil.ReadRuntimeInstanceState(i.spec.StateDir, PluginID, i.spec.InstanceName)
	if err != nil {
		return err
	}

	return WithHostSecrets(i.spec.ResolvedBindings, func() error {
		sb, exists, err := i.plugin.client.Lookup(ctx, i.spec.InstanceName)
		if err != nil {
			return err
		}
		if !exists && i.spec.BeforeCreate != nil {
			if err := i.spec.BeforeCreate(ctx); err != nil {
				return err
			}
		}
		if exists {
			if err := i.requireSealedWorkspace(ctx); err != nil {
				return err
			}
			if err := i.rejectLegacyRawKey(ctx); err != nil {
				return err
			}
			if err := i.rejectPersistedRuntimeMismatch(ctx); err != nil {
				if revErr := i.reconcileRevocationsBeforeRecreate(ctx, applied, statePath, sb.Status == "running"); revErr != nil {
					return revErr
				}
				return err
			}
		}

		switch {
		case exists && sb.Status == "running":
			if i.spec.Isolation == plugins.IsolationFull {
				if err := i.WaitReady(ctx); err != nil {
					return err
				}
			} else {
				endpoint, epErr := i.Endpoint(ctx)
				if epErr != nil || !i.plugin.healthProbe(ctx, endpoint, i.spec.BackendUsername, i.spec.BackendPassword) {
					if err := i.runBeforeBackendLaunch(ctx); err != nil {
						return err
					}
					if err := i.launchStartScript(ctx); err != nil {
						return err
					}
				}
			}
			// Do not write desired state here: reusing an already-running
			// sandbox does not reconcile or unregister its live secret proxy
			// bindings, so untracked sandboxes must retain unknown provenance
			// until Reconcile (or a cold Start/Restart) reconciles them.
			return nil
		case exists:
			desired := i.desiredState(applied)
			prevEnvs := previousBoundGuestEnvs(applied)
			if applied != nil {
				inFlight := desired.toState()
				inFlight.CPUs, inFlight.MemoryMB = applied.CPUs, applied.MemoryMB
				inFlight.PortsConfigured = applied.PortsConfigured
				inFlight.Ports = append([]plugins.PortMapping(nil), applied.Ports...)
				inFlight.LocalModelPort = applied.LocalModelPort
				inFlight.LocalModelPorts = append([]int(nil), applied.LocalModelPorts...)
				inFlight.DNSNameservers = append([]string(nil), applied.DNSNameservers...)
				inFlight.NetworkMode = applied.NetworkMode
				inFlight.NetworkAllowedDestinations = append([]string(nil), applied.NetworkAllowedDestinations...)
				inFlight.Pending = opsToJournal([]ReconcileOp{OpRefreshCredentials, OpStartVM})
				inFlight.PendingSecretsRemove = subtractedStrings(prevEnvs, desired.AppliedGuestEnvs)
				inFlight.AppliedGuestEnvs = unionStrings(desired.AppliedGuestEnvs, prevEnvs)
				inFlight.BoundRecords = unionBoundRecords(applied.BoundRecords, desired.BoundRecords)
				inFlight.BoundCredentials = unionStrings(applied.BoundCredentials, desired.BoundCredentials)
				if err := rtutil.WriteInstanceState(statePath, inFlight); err != nil {
					return fmt.Errorf("enregistrement du journal de démarrage de %s : %w", i.spec.InstanceName, err)
				}
			}
			if err := i.modifyNextStart(ctx, prevEnvs); err != nil {
				return err
			}
			if err := i.plugin.client.Start(ctx, i.spec.InstanceName); err != nil {
				return err
			}
			if err := i.runBeforeBackendLaunch(ctx); err != nil {
				return err
			}
			if err := i.launchStartScript(ctx); err != nil {
				return err
			}
			if i.spec.Isolation == plugins.IsolationFull {
				if err := i.WaitReady(ctx); err != nil {
					return err
				}
			}
		default:
			if err := i.createAndBoot(ctx); err != nil {
				return err
			}
		}

		var stateForDesired *rtutil.InstanceState
		if exists {
			stateForDesired = applied
		}
		st := i.desiredState(stateForDesired).toState()
		if exists && applied != nil {
			st.CPUs, st.MemoryMB = applied.CPUs, applied.MemoryMB
			st.PortsConfigured = applied.PortsConfigured
			st.Ports = append([]plugins.PortMapping(nil), applied.Ports...)
			st.LocalModelPort = applied.LocalModelPort
			st.LocalModelPorts = append([]int(nil), applied.LocalModelPorts...)
			st.DNSNameservers = append([]string(nil), applied.DNSNameservers...)
			st.NetworkMode = applied.NetworkMode
			st.NetworkAllowedDestinations = append([]string(nil), applied.NetworkAllowedDestinations...)
		}
		return rtutil.WriteInstanceState(statePath, st)
	})
}

func (i *Instance) Stop(ctx context.Context) error {
	return i.plugin.StopInstance(ctx, i.spec.InstanceName)
}

func (i *Instance) Restart(ctx context.Context) error {
	if i.spec.BindingsUnresolvedError != nil {
		return i.spec.BindingsUnresolvedError
	}
	if err := i.plugin.client.EnsureInstalled(ctx); err != nil {
		return err
	}
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()

	sb, exists, err := i.plugin.client.Lookup(ctx, i.spec.InstanceName)
	if err != nil {
		return err
	}
	if !exists {
		return i.reconcileLocked(ctx)
	}
	if err := i.requireSealedWorkspace(ctx); err != nil {
		return err
	}
	if err := i.rejectLegacyRawKey(ctx); err != nil {
		return err
	}
	statePath := rtutil.RuntimeInstanceStatePath(i.spec.StateDir, PluginID, i.spec.InstanceName)
	applied, err := rtutil.ReadRuntimeInstanceState(i.spec.StateDir, PluginID, i.spec.InstanceName)
	if err != nil {
		return err
	}
	reasons := creationFixedReasons(applied, i.desiredState(applied))
	if len(reasons) == 0 {
		reasons = append(reasons, i.persistedRuntimeMismatchReasons(ctx)...)
	}
	if len(reasons) > 0 {
		if err := i.reconcileRevocationsBeforeRecreate(ctx, applied, statePath, sb.Status == "running"); err != nil {
			return err
		}
		return &plugins.ErrRecreateNeeded{
			RuntimeID: PluginID,
			Instance:  i.spec.InstanceName,
			Reason:    formatCreationFixedReasons(reasons),
			Reasons:   reasons,
		}
	}
	if sb.Status == "running" {
		if err := i.Stop(ctx); err != nil {
			return err
		}
	}
	return i.startLocked(ctx)
}

func (i *Instance) Recreate(ctx context.Context) error {
	if i.spec.BindingsUnresolvedError != nil {
		return i.spec.BindingsUnresolvedError
	}
	if err := i.plugin.client.EnsureInstalled(ctx); err != nil {
		return err
	}
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()

	if i.spec.BeforeCreate != nil {
		if err := i.spec.BeforeCreate(ctx); err != nil {
			return err
		}
	}

	_, _ = fmt.Fprintf(i.plugin.stdout, "Recréation de %s. Cela DÉTRUIT : les sessions de la sandbox, les outils installés dans la sandbox et les fichiers propres à la sandbox.\n", i.spec.InstanceName)
	if err := i.cleanLocked(ctx); err != nil {
		return err
	}
	if err := i.reconcileLockedWithOptions(ctx, true); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(i.plugin.stdout, "%s recréée.\n", i.spec.InstanceName)
	return nil
}

// Recover boots a stopped, sealed sandbox with its persisted start script and
// persisted secret references (without applying current config) so the user can
// recover guest changes before a destructive recreate.
func (i *Instance) Recover(ctx context.Context) error {
	if err := i.plugin.client.EnsureInstalled(ctx); err != nil {
		return err
	}
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()

	sb, exists, err := i.plugin.client.Lookup(ctx, i.spec.InstanceName)
	if err != nil {
		return fmt.Errorf("impossible de rechercher %s pour la récupérer : %w", i.spec.InstanceName, err)
	}
	if !exists {
		return fmt.Errorf("%s n'existe pas ; il n'y a rien à récupérer. Lancez 'codebox start --runtime microsandbox' pour la créer", i.spec.InstanceName)
	}
	if err := i.requireSealedWorkspace(ctx); err != nil {
		return err
	}
	if err := i.rejectLegacyRawKey(ctx); err != nil {
		return err
	}
	if sb.Status != "running" {
		_, _ = fmt.Fprintf(i.plugin.stdout, "Démarrage de %s avec son script de démarrage enregistré...\n", i.spec.InstanceName)
		refs, err := i.plugin.client.PersistedSecretRefs(ctx, i.spec.InstanceName)
		if err != nil {
			return fmt.Errorf("impossible d'inspecter les identifiants enregistrés de %s pour la récupérer : %w", i.spec.InstanceName, err)
		}
		var bindings []plugins.ResolvedSecretBinding
		switch {
		case i.spec.ResolveRecoveryBindings != nil:
			bindings, err = i.spec.ResolveRecoveryBindings(ctx, refs)
			if err != nil {
				return fmt.Errorf("impossible de résoudre les identifiants pour démarrer %s en récupération : %w", i.spec.InstanceName, err)
			}
		case len(refs) == 0:
			bindings = i.spec.ResolvedBindings
		case len(i.spec.ResolvedBindings) > 0:
			bindings = i.spec.ResolvedBindings
		default:
			return fmt.Errorf("impossible de résoudre les identifiants persistés de %s pour la récupération : aucun résolveur configuré", i.spec.InstanceName)
		}
		if err := WithHostSecrets(bindings, func() error {
			if err := i.plugin.client.Start(ctx, i.spec.InstanceName); err != nil {
				return fmt.Errorf("le démarrage de %s en récupération a échoué : %w", i.spec.InstanceName, err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(i.plugin.stdout, "En attente d'un shell utilisable dans la sandbox %s...\n", i.spec.InstanceName)
	if err := i.waitForGuestShell(ctx); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(i.plugin.stderr, "État de la sandbox récupéré. Lancez 'codebox workspace apply' ou 'codebox workspace export' pour transmettre les modifications de la sandbox à la copie du poste avant 'codebox recreate --runtime microsandbox' (qui supprime l'état propre à la sandbox).")
	return nil
}

func (i *Instance) waitForGuestShell(ctx context.Context) error {
	attempts := i.plugin.launchAttempts
	if attempts <= 0 {
		attempts = defaultLaunchAttempts
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		res, err := i.plugin.client.Exec(ctx, i.spec.InstanceName, "true")
		if err == nil && res.ExitCode == 0 {
			return nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("le shell de la sandbox s'est terminé avec le code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		if attempt == attempts {
			break
		}
		if i.plugin.launchDelay > 0 {
			select {
			case <-time.After(i.plugin.launchDelay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return fmt.Errorf("aucun shell utilisable dans %s : %w", i.spec.InstanceName, lastErr)
}

func (i *Instance) Clean(ctx context.Context) error {
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return i.cleanLocked(ctx)
}

func (i *Instance) cleanLocked(ctx context.Context) error {
	_, exists, err := i.plugin.client.Lookup(ctx, i.spec.InstanceName)
	if err != nil {
		return err
	}
	if !exists {
		_, _ = fmt.Fprintf(i.plugin.stdout, "%s n'existe pas.\n", i.spec.InstanceName)
		rtutil.RemoveRuntimeInstanceState(i.spec.StateDir, PluginID, i.spec.InstanceName)
		return nil
	}
	_, _ = fmt.Fprintf(i.plugin.stdout, "Suppression de %s (sandbox et état local)...\n", i.spec.InstanceName)
	if err := i.plugin.client.Remove(ctx, i.spec.InstanceName); err != nil {
		return err
	}
	rtutil.RemoveRuntimeInstanceState(i.spec.StateDir, PluginID, i.spec.InstanceName)
	_, _ = fmt.Fprintf(i.plugin.stdout, "%s supprimée.\n", i.spec.InstanceName)
	return nil
}

func (i *Instance) Doctor(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, doctorTimeout)
	defer cancel()
	output, err := i.plugin.client.Doctor(dctx)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprint(i.plugin.stdout, output)
	if !strings.HasSuffix(output, "\n") {
		_, _ = fmt.Fprintln(i.plugin.stdout)
	}
	_, _ = fmt.Fprintln(i.plugin.stdout, "Le runtime Microsandbox est prêt.")
	return nil
}

func (i *Instance) Logs(ctx context.Context, follow bool) error {
	logPath := i.guestLogPath()
	if follow {
		code, err := i.plugin.client.AttachInteractive(ctx, i.spec.InstanceName, "tail", []string{"-f", logPath}, "/")
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
		if code != 0 && code != -1 && code != 130 {
			return fmt.Errorf("le suivi de %s dans la sandbox s'est terminé avec le code %d", logPath, code)
		}
		return nil
	}
	res, err := i.plugin.client.Exec(ctx, i.spec.InstanceName, "cat "+rtutil.ShellQuote(logPath))
	if res.Stdout != "" {
		_, _ = fmt.Fprint(i.plugin.stdout, res.Stdout)
	}
	if res.Stderr != "" {
		_, _ = fmt.Fprint(i.plugin.stderr, res.Stderr)
	}
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("la lecture de %s dans la sandbox s'est terminée avec le code %d", logPath, res.ExitCode)
	}
	return nil
}

func (i *Instance) Shell(ctx context.Context) error {
	return i.plugin.client.Shell(ctx, i.spec.InstanceName)
}

func (i *Instance) IsRunning(ctx context.Context) (bool, error) {
	sb, exists, err := i.plugin.client.Lookup(ctx, i.spec.InstanceName)
	if err != nil {
		return false, err
	}
	return exists && sb.Status == "running", nil
}

func (i *Instance) Endpoint(_ context.Context) (string, error) {
	return "http://localhost:" + strconv.Itoa(int(i.backendPort())), nil
}

func (i *Instance) Status(ctx context.Context) (string, error) {
	sb, exists, err := i.plugin.client.Lookup(ctx, i.spec.InstanceName)
	if err != nil {
		return "", err
	}
	if !exists {
		return fmt.Sprintf("%s n'existe pas", i.spec.InstanceName), nil
	}
	return fmt.Sprintf("%s : %s", i.spec.InstanceName, sb.Status), nil
}

func (i *Instance) readinessProbeScript() string {
	probe := strings.TrimSpace(i.spec.AgentSpec.ReadinessProbe)
	if probe == "" {
		probe = "true"
	}
	logPath := rtutil.ShellQuote(i.guestLogPath())
	return fmt.Sprintf(
		"if ( %s ); then exit %d; fi; "+
			"activity=$(stat -c '%%s:%%Y' %s 2>/dev/null || printf 'missing'); "+
			"self=$$; "+
			"for p in /proc/[0-9]*/cmdline; do "+
			"[ \"$p\" = \"/proc/$self/cmdline\" ] && continue; "+
			"tr '\\0' ' ' < \"$p\" 2>/dev/null | grep -q '%s' && { printf '%%s\\n' \"$activity\" >&2; exit %d; }; "+
			"done; exit %d",
		probe, prepareExitReady, logPath, GuestEntrypoint, prepareExitProgress, prepareExitIdle,
	)
}

func (i *Instance) WaitReady(ctx context.Context) error {
	inactivity := i.spec.StartTimeout
	if inactivity <= 0 {
		inactivity = defaultStartTimeout
	}
	if i.spec.Isolation == plugins.IsolationBackend {
		endpoint, err := i.Endpoint(ctx)
		if err != nil {
			return err
		}
		wctx, cancel := context.WithTimeout(ctx, inactivity)
		defer cancel()
		for {
			if i.plugin.healthProbe(wctx, endpoint, i.spec.BackendUsername, i.spec.BackendPassword) {
				return nil
			}
			delay := i.plugin.pollDelay
			if delay <= 0 {
				delay = 10 * time.Millisecond
			}
			select {
			case <-time.After(delay):
			case <-wctx.Done():
				return fmt.Errorf("le backend dans %s n'est pas devenu sain dans le délai imparti (%s) : %w", i.spec.InstanceName, inactivity, wctx.Err())
			}
		}
	}

	hardCap := i.plugin.hardCap
	if hardCap <= 0 {
		hardCap = defaultHardCap
	}
	waitCtx, cancel := context.WithTimeout(ctx, hardCap)
	defer cancel()

	lastProgress := time.Now()
	lastActivity := ""
	relaunches := 0
	probeScript := i.readinessProbeScript()

	for {
		if time.Since(lastProgress) >= inactivity {
			return fmt.Errorf("la préparation de la sandbox %s est sans nouvelle activité depuis %s ; consultez 'codebox logs --runtime microsandbox' (%s) : %w",
				i.spec.InstanceName, inactivity, i.guestLogPath(), context.DeadlineExceeded)
		}
		res, err := i.plugin.client.Exec(waitCtx, i.spec.InstanceName, probeScript)
		if err == nil {
			switch res.ExitCode {
			case prepareExitReady:
				return nil
			case prepareExitProgress:
				activity := strings.TrimSpace(res.Stderr)
				if activity != "" && activity != lastActivity {
					lastActivity = activity
					lastProgress = time.Now()
				}
			case prepareExitIdle:
				if relaunches < defaultRelaunchLimit {
					relaunches++
					lastActivity = ""
					lastProgress = time.Now()
					if lerr := i.launchStartScript(waitCtx); lerr != nil {
						return lerr
					}
				}
			}
		}
		delay := i.plugin.pollDelay
		if delay <= 0 {
			delay = 5 * time.Millisecond
		}
		select {
		case <-time.After(delay):
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("la préparation de la sandbox %s n'a pas abouti dans le délai maximal de %s : %w", i.spec.InstanceName, hardCap, waitCtx.Err())
		}
	}
}

// Session returns a GuestSession (also implementing StreamExecutor for ACP)
// connected to this running Microsandbox microVM.
func (i *Instance) Session(ctx context.Context) (plugins.GuestSession, error) {
	running, err := i.IsRunning(ctx)
	if err != nil {
		return nil, err
	}
	if !running {
		return nil, fmt.Errorf("la sandbox %s n'est pas en cours d'exécution", i.spec.InstanceName)
	}
	return &msbSession{inst: i}, nil
}

type msbSession struct {
	inst *Instance
}

func (s *msbSession) WorkspacePath() string { return GuestWorkspacePath }

func (s *msbSession) Exec(ctx context.Context, cmd string, args ...string) (plugins.ExecResult, error) {
	return s.inst.plugin.client.Exec(ctx, s.inst.spec.InstanceName, rtutil.ShellJoin(append([]string{cmd}, args...)))
}

func (s *msbSession) ExecShell(ctx context.Context, script string) (plugins.ExecResult, error) {
	return s.inst.plugin.client.Exec(ctx, s.inst.spec.InstanceName, script)
}

func (s *msbSession) ExecShellStdin(ctx context.Context, script string, stdin []byte) (plugins.ExecResult, error) {
	return s.inst.plugin.client.ExecStdin(ctx, s.inst.spec.InstanceName, script, stdin)
}

func (s *msbSession) ExecInteractive(ctx context.Context, cwd string, env map[string]string, cmd string, args ...string) error {
	if strings.TrimSpace(cwd) == "" {
		cwd = GuestWorkspacePath
	}
	execCmd, execArgs := cmd, args
	if len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&b, "export %s=%s; ", k, rtutil.ShellQuote(env[k]))
		}
		fmt.Fprintf(&b, "exec %s", rtutil.ShellJoin(append([]string{cmd}, args...)))
		execCmd = "/bin/sh"
		execArgs = []string{"-c", b.String()}
	}
	code, err := s.inst.plugin.client.AttachInteractive(ctx, s.inst.spec.InstanceName, execCmd, execArgs, cwd)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("la commande %s s'est terminée avec le code %d dans %s", cmd, code, s.inst.spec.InstanceName)
	}
	return nil
}

func (s *msbSession) CopyFile(ctx context.Context, hostPath, guestPath string, mode os.FileMode) error {
	data, err := os.ReadFile(hostPath)
	if err != nil {
		return err
	}
	return s.WriteBytes(ctx, data, guestPath, mode)
}

func (s *msbSession) WriteBytes(ctx context.Context, data []byte, guestPath string, mode os.FileMode) error {
	if err := s.inst.plugin.client.WriteFile(ctx, s.inst.spec.InstanceName, guestPath, data); err != nil {
		return err
	}
	if mode != 0 {
		perm := fmt.Sprintf("%04o", mode.Perm())
		res, err := s.inst.plugin.client.Exec(ctx, s.inst.spec.InstanceName, "chmod "+perm+" "+rtutil.ShellQuote(guestPath))
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("échec de chmod sur %s dans %s (code %d) : %s", guestPath, s.inst.spec.InstanceName, res.ExitCode, rtutil.CommandDiagnostic(res))
		}
	}
	return nil
}

func (s *msbSession) ExecStream(ctx context.Context, cwd, cmd string, args ...string) (plugins.BidirectionalStream, error) {
	if strings.TrimSpace(cwd) == "" {
		cwd = GuestWorkspacePath
	}
	return s.inst.plugin.client.ExecStream(ctx, s.inst.spec.InstanceName, cmd, args, cwd)
}

func appendUnique(list []string, item string) []string {
	for _, s := range list {
		if s == item {
			return list
		}
	}
	return append(list, item)
}
