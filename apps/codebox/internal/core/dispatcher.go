package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/packages/plugins"
)

const (
	defaultDispatcherBackendPort = 4096
	defaultPortProbeBudget       = 10 * time.Second
)

// ProjectLaunchContext carries all runtime- and agent-agnostic inputs needed
// by Core's Dispatcher to validate cross-axis compatibility, resolve conflicts,
// boot/reconcile sandboxes, install managed status bars, and launch agents.
type ProjectLaunchContext struct {
	RuntimeID                    string
	AgentID                      string
	InstanceName                 string
	ProjectName                  string
	ProjectRoot                  string
	StateDir                     string
	Isolation                    plugins.Isolation
	NetworkMode                  plugins.NetworkMode
	RuntimeConfigs               map[string]json.RawMessage
	AgentConfig                  json.RawMessage
	Endpoints                    []plugins.InferenceEndpoint
	ProviderCaps                 map[string]plugins.ProviderCapabilities
	SelectedModel                string
	MCPConnectors                []plugins.MCPConnector
	BrowserMCPs                  []plugins.BrowserMCP
	ResolvedBindings             []plugins.ResolvedSecretBinding
	BindingsUnresolvedError      error
	Ports                        []plugins.PortMapping
	PortsConfigured              bool
	BackendPort                  int
	BackendUsername              string
	BackendPassword              string
	GitName                      string
	GitEmail                     string
	GitHubOrigin                 string
	CredentialRevision           string
	CredentialGeneration         string
	BoundCredentialEntries       []string
	StartTimeout                 time.Duration
	UseACP                       bool
	GuestCredentialsAcknowledged bool
}

// DispatcherOption customizes a core.Dispatcher (for CLI prompts, security
// gates, output capture, and deterministic tests).
type DispatcherOption func(*Dispatcher)

// WithConfirmStopConflict configures the confirmation prompt invoked by Prepare
// when conflicting running instances are detected.
func WithConfirmStopConflict(fn func(title, description string) (bool, error)) DispatcherOption {
	return func(d *Dispatcher) {
		d.confirmStopConflict = fn
	}
}

// WithWorkspaceGate injects the host startup secret-scan gate executed before
// launching any runtime advertising plugin.WorkspaceMounted.
func WithWorkspaceGate(fn func(ctx context.Context, projectRoot string) error) DispatcherOption {
	return func(d *Dispatcher) {
		d.workspaceGate = fn
	}
}

// WithBeforeCreate injects an optional create-time gate executed right before
// creating a brand-new sandbox instance (existing instances bypass it so
// revocation reconciliation runs first).
func WithBeforeCreate(fn func(ctx context.Context) error) DispatcherOption {
	return func(d *Dispatcher) {
		d.beforeCreate = fn
	}
}

// WithBeforeBackendLaunch injects an optional hook run inside an existing
// sandbox right before launching the backend server process.
func WithBeforeBackendLaunch(fn func(ctx context.Context, sess plugins.GuestSession) error) DispatcherOption {
	return func(d *Dispatcher) {
		d.beforeBackendLaunch = fn
	}
}

// WithResolveRecoveryBindings injects an optional persisted-secret resolver
// used by Recover when booting a stopped sandbox for workspace recovery.
func WithResolveRecoveryBindings(fn func(ctx context.Context, refs []plugins.PersistedSecretRef) ([]plugins.ResolvedSecretBinding, error)) DispatcherOption {
	return func(d *Dispatcher) {
		d.resolveRecoveryBindings = fn
	}
}

// WithOnFirstStart registers an optional callback invoked when a runtime
// creates a brand-new sandbox instance (cold start).
func WithOnFirstStart(fn func()) DispatcherOption {
	return func(d *Dispatcher) {
		d.onFirstStart = fn
	}
}

// WithBeforeRestart injects an optional preflight hook executed in Restart
// before stopping the running sandbox.
func WithBeforeRestart(fn func(ctx context.Context, inst plugins.RuntimeInstance) error) DispatcherOption {
	return func(d *Dispatcher) {
		d.beforeRestart = fn
	}
}

// WithAfterStart injects an optional host post-boot hook executed after
// StartOrReconcile, Restart, or Recreate brings a sandbox up (for example
// sealed-workspace provisioning, pinned skills, managed secret files, and
// GitHub workspace setup).
func WithAfterStart(fn func(ctx context.Context, inst plugins.RuntimeInstance) error) DispatcherOption {
	return func(d *Dispatcher) {
		d.afterStart = fn
	}
}

// WithOnRecreateNeeded injects an optional cleanup hook invoked when
// StartOrReconcile or Restart refuses with *plugin.ErrRecreateNeeded on an
// existing sandbox (for example removing revoked guest secret files).
func WithOnRecreateNeeded(fn func(ctx context.Context, inst plugins.RuntimeInstance, recreateErr *plugins.ErrRecreateNeeded) error) DispatcherOption {
	return func(d *Dispatcher) {
		d.onRecreateNeeded = fn
	}
}

// WithOutput redirects informational and diagnostic messages written by Dispatcher.
func WithOutput(stdout, stderr io.Writer) DispatcherOption {
	return func(d *Dispatcher) {
		if stdout != nil {
			d.stdout = stdout
		}
		if stderr != nil {
			d.stderr = stderr
		}
	}
}

// WithHealthChecker overrides the backend-mode HTTP health verification used by Check.
func WithHealthChecker(fn func(ctx context.Context, endpoint, username, password string) error) DispatcherOption {
	return func(d *Dispatcher) {
		d.healthChecker = fn
	}
}

// WithPortProbeClient customizes the HTTP client and budget used by Check to
// probe forwarded host preview ports.
func WithPortProbeClient(client *http.Client, budget time.Duration) DispatcherOption {
	return func(d *Dispatcher) {
		if client != nil {
			d.portProbeClient = client
		}
		if budget > 0 {
			d.portProbeBudget = budget
		}
	}
}

// Dispatcher orchestrates Sandbox Runtime and Coding Agent plugins strictly
// through narrow plugin contracts — with zero concrete runtime/agent imports
// and zero hardcoded plugin IDs.
type Dispatcher struct {
	reg                     *plugins.Registry
	launch                  ProjectLaunchContext
	instances               map[string]plugins.RuntimeInstance
	confirmStopConflict     func(title, description string) (bool, error)
	workspaceGate           func(ctx context.Context, projectRoot string) error
	beforeCreate            func(ctx context.Context) error
	beforeBackendLaunch     func(ctx context.Context, sess plugins.GuestSession) error
	resolveRecoveryBindings func(ctx context.Context, refs []plugins.PersistedSecretRef) ([]plugins.ResolvedSecretBinding, error)
	onFirstStart            func()
	beforeRestart           func(ctx context.Context, inst plugins.RuntimeInstance) error
	afterStart              func(ctx context.Context, inst plugins.RuntimeInstance) error
	onRecreateNeeded        func(ctx context.Context, inst plugins.RuntimeInstance, recreateErr *plugins.ErrRecreateNeeded) error
	healthChecker           func(ctx context.Context, endpoint, username, password string) error
	portProbeClient         *http.Client
	portProbeBudget         time.Duration
	stdout                  io.Writer
	stderr                  io.Writer
}

// NewDispatcher constructs a runtime-agnostic Dispatcher over reg and launch.
func NewDispatcher(reg *plugins.Registry, launch ProjectLaunchContext, opts ...DispatcherOption) (*Dispatcher, error) {
	if reg == nil {
		return nil, errors.New("registre de plugins manquant")
	}
	d := &Dispatcher{
		reg:             reg,
		launch:          launch,
		instances:       make(map[string]plugins.RuntimeInstance),
		portProbeBudget: defaultPortProbeBudget,
		stdout:          os.Stdout,
		stderr:          os.Stderr,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	return d, nil
}

func (d *Dispatcher) effectiveIsolation() plugins.Isolation {
	if d.launch.Isolation == "" {
		return plugins.IsolationFull
	}
	return d.launch.Isolation
}

func (d *Dispatcher) effectiveNetworkMode() plugins.NetworkMode {
	return d.launch.NetworkMode.Effective()
}

func (d *Dispatcher) effectiveBackendPort() uint16 {
	if d.launch.BackendPort > 0 && d.launch.BackendPort <= 65535 {
		return uint16(d.launch.BackendPort)
	}
	return defaultDispatcherBackendPort
}

func (d *Dispatcher) resolveRuntime(runtimeID string) (plugins.RuntimePlugin, error) {
	if strings.TrimSpace(runtimeID) == "" {
		runtimeID = d.launch.RuntimeID
	}
	return d.reg.ResolveRuntime(runtimeID)
}

func (d *Dispatcher) resolveAgent() (plugins.AgentPlugin, error) {
	return d.reg.ResolveAgent(d.launch.AgentID)
}

func (d *Dispatcher) providerCapsMap() map[string]plugins.ProviderCapabilities {
	if len(d.launch.ProviderCaps) > 0 {
		return d.launch.ProviderCaps
	}
	providers := d.reg.Providers()
	if len(providers) == 0 {
		return nil
	}
	caps := make(map[string]plugins.ProviderCapabilities, len(providers))
	for _, p := range providers {
		caps[p.Meta().ID] = p.Capabilities()
	}
	return caps
}

func (d *Dispatcher) buildRenderInput() plugins.AgentRenderInput {
	return plugins.AgentRenderInput{
		Isolation:     d.effectiveIsolation(),
		BackendPort:   int(d.effectiveBackendPort()),
		Endpoints:     append([]plugins.InferenceEndpoint(nil), d.launch.Endpoints...),
		SelectedModel: d.launch.SelectedModel,
		MCPConnectors: append([]plugins.MCPConnector(nil), d.launch.MCPConnectors...),
		BrowserMCPs:   append([]plugins.BrowserMCP(nil), d.launch.BrowserMCPs...),
		AllowWebTools: d.effectiveNetworkMode().AllowsWebTools(),
		AgentConfig:   d.launch.AgentConfig,
	}
}

// ValidateCompatibility runs the cross-axis capability negotiation matrix
// (Runtime × Agent × Providers × Isolation × Network × ACP × MCP × Plaintext)
// plus the selected agent's own ValidateSelection check.
func (d *Dispatcher) ValidateCompatibility(runtimeID string) error {
	return d.validateCompatibility(runtimeID, d.launch.UseACP)
}

func (d *Dispatcher) validateCompatibility(runtimeID string, useACP bool) error {
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return err
	}
	agent, err := d.resolveAgent()
	if err != nil {
		return err
	}
	req := plugins.CompatibilityRequest{
		Runtime:                      rt,
		Agent:                        agent,
		ProviderCaps:                 d.providerCapsMap(),
		Endpoints:                    d.launch.Endpoints,
		SelectedModel:                d.launch.SelectedModel,
		Isolation:                    d.effectiveIsolation(),
		NetworkMode:                  d.effectiveNetworkMode(),
		UseACP:                       useACP,
		UseRemoteMCP:                 len(d.launch.MCPConnectors) > 0,
		UseBrowserMCP:                len(d.launch.BrowserMCPs) > 0,
		HasPorts:                     d.launch.PortsConfigured && len(d.launch.Ports) > 0,
		GuestCredentialsAcknowledged: d.launch.GuestCredentialsAcknowledged,
	}
	if err := plugins.ValidateCompatibility(req); err != nil {
		return err
	}
	return agent.ValidateSelection(d.buildRenderInput())
}

// BuildOpenSpec composes the agent's runtime-agnostic AgentGuestSpec and packs
// the RuntimeOpenSpec handed to rt.Open.
func (d *Dispatcher) BuildOpenSpec(rt plugins.RuntimePlugin, agent plugins.AgentPlugin) (plugins.RuntimeOpenSpec, plugins.AgentGuestSpec, plugins.AgentRenderInput, error) {
	if rt == nil {
		return plugins.RuntimeOpenSpec{}, plugins.AgentGuestSpec{}, plugins.AgentRenderInput{}, errors.New("aucun runtime sélectionné")
	}
	renderInput := d.buildRenderInput()
	var agentSpec plugins.AgentGuestSpec
	var agentID string
	if agent != nil {
		agentID = agent.Meta().ID
		var err error
		agentSpec, err = agent.BuildGuestSpec(renderInput)
		if err != nil {
			return plugins.RuntimeOpenSpec{}, plugins.AgentGuestSpec{}, plugins.AgentRenderInput{}, err
		}
	}

	var rawCfg json.RawMessage
	if d.launch.RuntimeConfigs != nil {
		rawCfg = d.launch.RuntimeConfigs[rt.Meta().ID]
	}

	localPorts := localModelPortsFromEndpoints(d.launch.Endpoints)
	firstLocalPort := 0
	if len(localPorts) > 0 {
		firstLocalPort = localPorts[0]
	}

	spec := plugins.RuntimeOpenSpec{
		InstanceName:                 d.launch.InstanceName,
		ProjectName:                  d.launch.ProjectName,
		ProjectRoot:                  d.launch.ProjectRoot,
		StateDir:                     d.launch.StateDir,
		Isolation:                    d.effectiveIsolation(),
		NetworkMode:                  d.effectiveNetworkMode(),
		AgentID:                      agentID,
		AgentSpec:                    agentSpec,
		RuntimeConfig:                rawCfg,
		ResolvedBindings:             append([]plugins.ResolvedSecretBinding(nil), d.launch.ResolvedBindings...),
		BindingsUnresolvedError:      d.launch.BindingsUnresolvedError,
		Ports:                        append([]plugins.PortMapping(nil), d.launch.Ports...),
		PortsConfigured:              d.launch.PortsConfigured,
		BackendPort:                  int(d.effectiveBackendPort()),
		BackendUsername:              d.launch.BackendUsername,
		BackendPassword:              d.launch.BackendPassword,
		LocalModelPort:               firstLocalPort,
		LocalModelPorts:              localPorts,
		AllowedEgressDestinations:    deriveEgressDestinations(d.launch.Endpoints, d.launch.MCPConnectors),
		GitName:                      d.launch.GitName,
		GitEmail:                     d.launch.GitEmail,
		GitHubOrigin:                 d.launch.GitHubOrigin,
		CredentialRevision:           d.launch.CredentialRevision,
		CredentialGeneration:         d.launch.CredentialGeneration,
		BoundCredentialEntries:       append([]string(nil), d.launch.BoundCredentialEntries...),
		StartTimeout:                 d.launch.StartTimeout,
		GuestCredentialsAcknowledged: d.launch.GuestCredentialsAcknowledged,
		BeforeCreate:                 d.beforeCreate,
		BeforeBackendLaunch:          d.beforeBackendLaunch,
		ResolveRecoveryBindings:      d.resolveRecoveryBindings,
		OnFirstStart:                 d.onFirstStart,
	}
	return spec, agentSpec, renderInput, nil
}

// Instance opens (and caches per Dispatcher) the project-scoped RuntimeInstance
// for runtimeID (or the resolved default runtime when empty).
func (d *Dispatcher) Instance(runtimeID string) (plugins.RuntimeInstance, error) {
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return nil, err
	}
	id := rt.Meta().ID
	if inst, ok := d.instances[id]; ok {
		return inst, nil
	}
	var agent plugins.AgentPlugin
	if a, aerr := d.resolveAgent(); aerr == nil {
		agent = a
	}
	spec, _, _, err := d.BuildOpenSpec(rt, agent)
	if err != nil {
		return nil, err
	}
	inst, err := rt.Open(spec)
	if err != nil {
		return nil, err
	}
	d.instances[id] = inst
	return inst, nil
}

// InspectionInstance opens a lightweight RuntimeInstance handle for runtimeID
// without requiring valid start-only sizing or agent model configuration (used
// by workspace transfer/recovery and exit-screen inspection).
func (d *Dispatcher) InspectionInstance(runtimeID string) (plugins.RuntimeInstance, error) {
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return nil, err
	}
	return d.openLifecycleInspectionInstance(rt)
}

func (d *Dispatcher) prepareStartInstance(ctx context.Context, runtimeID string) (plugins.RuntimeInstance, error) {
	if err := d.ValidateCompatibility(runtimeID); err != nil {
		return nil, err
	}
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return nil, err
	}
	if rt.Capabilities().WorkspaceMode == plugins.WorkspaceMounted {
		if d.workspaceGate == nil {
			return nil, fmt.Errorf("démarrage refusé pour le runtime %s : aucune barrière d'analyse de secrets du workspace n'est configurée pour un montage direct du dossier projet", rt.Meta().ID)
		}
		if err := d.workspaceGate(ctx, d.launch.ProjectRoot); err != nil {
			return nil, err
		}
	}
	return d.Instance(rt.Meta().ID)
}

func (d *Dispatcher) handlePossibleRecreateErr(ctx context.Context, inst plugins.RuntimeInstance, err error) error {
	if err == nil {
		return nil
	}
	var recreateErr *plugins.ErrRecreateNeeded
	if errors.As(err, &recreateErr) && d.onRecreateNeeded != nil {
		if hookErr := d.onRecreateNeeded(ctx, inst, recreateErr); hookErr != nil {
			return hookErr
		}
	}
	return err
}

// StartOrReconcile validates cross-axis compatibility, executes the mounted
// workspace scan gate when required by the runtime's WorkspaceMode, boots the
// runtime through plugin.Reconciler when supported or Start otherwise, and runs
// any configured post-start host hook.
func (d *Dispatcher) StartOrReconcile(ctx context.Context, runtimeID string) (plugins.RuntimeInstance, error) {
	inst, err := d.prepareStartInstance(ctx, runtimeID)
	if err != nil {
		return nil, err
	}
	if rec, ok := inst.(plugins.Reconciler); ok {
		if err := rec.Reconcile(ctx); err != nil {
			return nil, d.handlePossibleRecreateErr(ctx, inst, err)
		}
	} else {
		if err := inst.Start(ctx); err != nil {
			return nil, d.handlePossibleRecreateErr(ctx, inst, err)
		}
	}
	if d.afterStart != nil {
		if err := d.afterStart(ctx, inst); err != nil {
			return nil, err
		}
	}
	return inst, nil
}

// Restart validates compatibility, runs optional pre-restart preflight hooks
// before stopping the running sandbox, invokes inst.Restart, and runs any
// configured post-start host hook.
func (d *Dispatcher) Restart(ctx context.Context, runtimeID string) (plugins.RuntimeInstance, error) {
	inst, err := d.prepareStartInstance(ctx, runtimeID)
	if err != nil {
		return nil, err
	}
	if d.beforeRestart != nil {
		if err := d.beforeRestart(ctx, inst); err != nil {
			return nil, err
		}
	}
	if err := inst.Restart(ctx); err != nil {
		return nil, d.handlePossibleRecreateErr(ctx, inst, err)
	}
	if d.afterStart != nil {
		if err := d.afterStart(ctx, inst); err != nil {
			return nil, err
		}
	}
	return inst, nil
}

// Recreate validates compatibility, destroys and recreates the project's
// sandbox on runtimeID, and runs any configured post-start host hook.
func (d *Dispatcher) Recreate(ctx context.Context, runtimeID string) (plugins.RuntimeInstance, error) {
	inst, err := d.prepareStartInstance(ctx, runtimeID)
	if err != nil {
		return nil, err
	}
	if err := inst.Recreate(ctx); err != nil {
		return nil, err
	}
	if d.afterStart != nil {
		if err := d.afterStart(ctx, inst); err != nil {
			return nil, err
		}
	}
	return inst, nil
}

// Recover boots a stopped, sealed sandbox with its persisted configuration and
// persisted secret references solely so the user can inspect and recover guest
// workspace changes without requiring valid current start or model settings.
func (d *Dispatcher) Recover(ctx context.Context, runtimeID string) (plugins.RuntimeInstance, error) {
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return nil, err
	}
	spec := plugins.RuntimeOpenSpec{
		InstanceName:            d.launch.InstanceName,
		ProjectName:             d.launch.ProjectName,
		ProjectRoot:             d.launch.ProjectRoot,
		StateDir:                d.launch.StateDir,
		Isolation:               d.effectiveIsolation(),
		BackendPort:             int(d.effectiveBackendPort()),
		ResolvedBindings:        append([]plugins.ResolvedSecretBinding(nil), d.launch.ResolvedBindings...),
		ResolveRecoveryBindings: d.resolveRecoveryBindings,
	}
	if d.launch.RuntimeConfigs != nil {
		spec.RuntimeConfig = inspectionRuntimeConfig(d.launch.RuntimeConfigs[rt.Meta().ID])
	}
	inst, err := rt.Open(spec)
	if err != nil {
		return nil, err
	}
	rec, ok := inst.(plugins.RecoverableInstance)
	if !ok {
		return nil, fmt.Errorf("le runtime %s ne prend pas en charge la récupération de workspace isolé", rt.Meta().ID)
	}
	if err := rec.Recover(ctx); err != nil {
		return nil, err
	}
	return inst, nil
}

// WaitReady waits until the sandbox instance for runtimeID is ready.
func (d *Dispatcher) WaitReady(ctx context.Context, runtimeID string) error {
	inst, err := d.Instance(runtimeID)
	if err != nil {
		return err
	}
	return inst.WaitReady(ctx)
}

// Endpoint returns the backend HTTP endpoint for runtimeID.
func (d *Dispatcher) Endpoint(ctx context.Context, runtimeID string) (string, error) {
	inst, err := d.Instance(runtimeID)
	if err != nil {
		return "", err
	}
	return inst.Endpoint(ctx)
}

// IsRunning reports whether this project's instance on runtimeID is running.
func (d *Dispatcher) IsRunning(ctx context.Context, runtimeID string) (bool, error) {
	inst, err := d.InspectionInstance(runtimeID)
	if err != nil {
		return false, err
	}
	return inst.IsRunning(ctx)
}

// StopRuntime stops this project's instance on runtimeID.
func (d *Dispatcher) StopRuntime(ctx context.Context, runtimeID string) error {
	inst, err := d.InspectionInstance(runtimeID)
	if err != nil {
		return err
	}
	return inst.Stop(ctx)
}

// Running returns the IDs of all OS-compatible runtimes currently running an
// instance for this project, in deterministic registration order.
func (d *Dispatcher) Running(ctx context.Context) ([]string, error) {
	var out []string
	for _, rt := range d.reg.Runtimes() {
		inst, err := d.openLifecycleInspectionInstance(rt)
		if err != nil {
			return nil, fmt.Errorf("inspection du runtime %s : %w", rt.Meta().ID, err)
		}
		running, err := inst.IsRunning(ctx)
		if err != nil {
			return nil, err
		}
		if running {
			out = append(out, rt.Meta().ID)
		}
	}
	return out, nil
}

// SingleRunning returns the sole running runtime ID and handle for this
// project, or an actionable French error when zero or multiple runtimes run.
func (d *Dispatcher) SingleRunning(ctx context.Context) (string, plugins.RuntimeInstance, error) {
	running, err := d.Running(ctx)
	if err != nil {
		return "", nil, err
	}
	switch len(running) {
	case 0:
		return "", nil, errors.New("aucune sandbox codebox n'est en cours d'exécution")
	case 1:
		rt, err := d.reg.Runtime(running[0])
		if err != nil {
			return "", nil, err
		}
		inst, err := d.openLifecycleInspectionInstance(rt)
		if err != nil {
			return "", nil, err
		}
		return running[0], inst, nil
	default:
		return "", nil, errors.New("plusieurs runtimes codebox sont en cours d'exécution ; lancez d'abord `codebox stop`")
	}
}

// Clean removes the project's instance and local state on runtimeID without
// requiring valid start-only or agent model configuration.
func (d *Dispatcher) Clean(ctx context.Context, runtimeID string) error {
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return err
	}
	inst, err := d.openLifecycleInspectionInstance(rt)
	if err != nil {
		return err
	}
	return inst.Clean(ctx)
}

// Doctor runs runtime-specific host diagnostics for runtimeID, preserving
// diagnostic configuration fields (such as template, image, and vmName) while
// stripping unrelated start-only sizing fields and skipping agent rendering.
func (d *Dispatcher) Doctor(ctx context.Context, runtimeID string) error {
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return err
	}
	inst, err := d.openDoctorInspectionInstance(rt)
	if err != nil {
		return err
	}
	return inst.Doctor(ctx)
}

// Shell opens an interactive shell in the project's instance on runtimeID
// without requiring valid start-only or agent model configuration.
func (d *Dispatcher) Shell(ctx context.Context, runtimeID string) error {
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return err
	}
	inst, err := d.openLifecycleInspectionInstance(rt)
	if err != nil {
		return err
	}
	return inst.Shell(ctx)
}

// Logs reads or follows the guest agent log on runtimeID using the selected
// agent's GuestLogPath without requiring valid start-only or model config.
func (d *Dispatcher) Logs(ctx context.Context, runtimeID string, follow bool) error {
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return err
	}
	inst, err := d.openLifecycleInspectionInstanceWithLogPath(rt, d.resolvedGuestLogPath())
	if err != nil {
		return err
	}
	return inst.Logs(ctx, follow)
}

// Stop stops the current project's instance on every OS-compatible registered
// runtime without touching any other project's instances.
func (d *Dispatcher) Stop(ctx context.Context) ([]string, error) {
	var stopped []string
	var firstErr error
	for _, rt := range d.reg.Runtimes() {
		inst, err := d.openLifecycleInspectionInstance(rt)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("inspection du runtime %s : %w", rt.Meta().ID, err)
			}
			continue
		}
		running, err := inst.IsRunning(ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !running {
			continue
		}
		if err := inst.Stop(ctx); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		stopped = append(stopped, rt.Meta().ID)
	}
	if len(stopped) == 0 && firstErr == nil {
		_, _ = fmt.Fprintln(d.stdout, "Aucune sandbox codebox n'est en cours d'exécution pour ce projet.")
	}
	return stopped, firstErr
}

// StopAll stops every running managed instance across all OS-compatible
// registered runtimes and all projects.
func (d *Dispatcher) StopAll(ctx context.Context) ([]string, error) {
	var stopped []string
	var firstErr error
	for _, rt := range d.reg.Runtimes() {
		instances, err := rt.RunningInstances(ctx)
		if err != nil {
			return stopped, err
		}
		for _, name := range instances {
			if err := rt.StopInstance(ctx, name); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			stopped = append(stopped, name)
		}
	}
	if len(stopped) == 0 && firstErr == nil {
		_, _ = fmt.Fprintln(d.stdout, "Aucune sandbox codebox n'est en cours d'exécution.")
	}
	return stopped, firstErr
}

// Prepare resolves real runtime conflicts before starting or restarting:
//   - this project running on another runtime;
//   - another project's running instance whose bound host TCP ports collide
//     with this launch's effective host ports (or whose ports cannot be read
//     when this launch binds host ports).
func (d *Dispatcher) Prepare(ctx context.Context, runtimeID string) error {
	return d.prepare(ctx, runtimeID, false)
}

// PrepareForRecreate resolves conflicts before an explicit recreate using the
// manifest's desired host ports rather than persisted ports.
func (d *Dispatcher) PrepareForRecreate(ctx context.Context, runtimeID string) error {
	return d.prepare(ctx, runtimeID, true)
}

type runtimeConflict struct {
	instanceName string
	runtime      plugins.RuntimePlugin
	ports        []uint16
}

func (d *Dispatcher) prepare(ctx context.Context, runtimeID string, recreating bool) error {
	reqRT, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return err
	}
	conflicts, err := d.detectConflicts(ctx, reqRT, recreating)
	if err != nil {
		return err
	}
	if len(conflicts) == 0 {
		return nil
	}

	sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].instanceName < conflicts[j].instanceName })
	namesList := make([]string, len(conflicts))
	portSet := make(map[uint16]bool)
	for i, c := range conflicts {
		namesList[i] = c.instanceName
		for _, p := range c.ports {
			portSet[p] = true
		}
	}
	names := strings.Join(namesList, ", ")
	target := d.startTargetName(reqRT)
	portSuffix := ""
	if len(portSet) > 0 {
		ports := make([]uint16, 0, len(portSet))
		for p := range portSet {
			ports = append(ports, p)
		}
		portSuffix = fmt.Sprintf(" (ports du poste en conflit : %s)", formatPortList(ports))
	}

	verbRunning := "est déjà en cours d'exécution"
	verbRemain := "reste en cours d'exécution"
	if len(conflicts) > 1 {
		verbRunning = "sont déjà en cours d'exécution"
		verbRemain = "restent en cours d'exécution"
	}
	description := fmt.Sprintf("%s %s%s.", names, verbRunning, portSuffix)
	title := fmt.Sprintf("Arrêter %s pour démarrer %s ?", names, target)

	if d.confirmStopConflict == nil {
		if len(portSet) > 0 {
			return fmt.Errorf("%s Configurez des ports distincts avec 'codebox ports' ou lancez `codebox stop` avant de démarrer %s.", description, target)
		}
		return fmt.Errorf("%s Lancez `codebox stop` avant de démarrer %s.", description, target)
	}
	confirmed, err := d.confirmStopConflict(title, description)
	if err != nil {
		return err
	}
	if !confirmed {
		return fmt.Errorf("%s %s", names, verbRemain)
	}
	for _, c := range conflicts {
		if err := c.runtime.StopInstance(ctx, c.instanceName); err != nil {
			return err
		}
	}
	return nil
}

func (d *Dispatcher) detectConflicts(ctx context.Context, requested plugins.RuntimePlugin, recreating bool) ([]runtimeConflict, error) {
	reqID := requested.Meta().ID
	ownReqName := d.ownInstanceName(requested)
	wantPorts := d.launchHostPorts(ctx, requested, ownReqName, recreating)

	var conflicts []runtimeConflict
	for _, rt := range d.reg.Runtimes() {
		rtID := rt.Meta().ID
		instances, err := rt.RunningInstances(ctx)
		if err != nil {
			return nil, err
		}
		ownOnRT := d.ownInstanceName(rt)
		for _, name := range instances {
			if rtID == reqID && ownReqName != "" && name == ownReqName {
				// Current project's own instance on the requested runtime: reused.
				continue
			}
			if rtID != reqID && ownOnRT != "" && name == ownOnRT {
				// Same project running on a different runtime.
				conflicts = append(conflicts, runtimeConflict{instanceName: name, runtime: rt})
				continue
			}
			if len(wantPorts) == 0 {
				continue
			}
			overlap, conflict := d.hostPortConflict(ctx, rt, name, wantPorts)
			if conflict {
				conflicts = append(conflicts, runtimeConflict{instanceName: name, runtime: rt, ports: overlap})
			}
		}
	}
	return conflicts, nil
}

func (d *Dispatcher) launchHostPorts(ctx context.Context, requested plugins.RuntimePlugin, ownName string, recreating bool) map[uint16]bool {
	if !recreating && ownName != "" {
		if ipi, ok := requested.(plugins.InstancePortInspector); ok {
			if applied, err := ipi.InstancePortMappings(ctx, ownName); err == nil {
				ports := make(map[uint16]bool, len(applied))
				for _, pm := range applied {
					if pm.Host > 0 {
						ports[pm.Host] = true
					}
				}
				return ports
			}
		}
	}
	return d.desiredHostPorts(requested)
}

func (d *Dispatcher) desiredHostPorts(rt plugins.RuntimePlugin) map[uint16]bool {
	ports := make(map[uint16]bool)
	if inst, err := d.openInspectionInstance(rt); err == nil {
		if reporter, ok := inst.(plugins.DesiredPortReporter); ok {
			for _, pm := range reporter.DesiredPorts() {
				if pm.Host > 0 {
					ports[pm.Host] = true
				}
			}
			return ports
		}
	}
	caps := rt.Capabilities()
	if d.effectiveIsolation() == plugins.IsolationBackend && caps.SupportsBackendMode {
		ports[d.effectiveBackendPort()] = true
	}
	if caps.SupportsPortForward && d.launch.PortsConfigured {
		for _, pm := range d.launch.Ports {
			if pm.Host > 0 {
				ports[pm.Host] = true
			}
		}
	}
	return ports
}

func (d *Dispatcher) hostPortConflict(ctx context.Context, rt plugins.RuntimePlugin, instanceName string, wantPorts map[uint16]bool) ([]uint16, bool) {
	caps := rt.Capabilities()
	if !caps.SupportsPortForward && !caps.SupportsBackendMode {
		return nil, false
	}
	ipi, ok := rt.(plugins.InstancePortInspector)
	if !ok {
		// Cannot inspect ports on this runtime; fail closed while wantPorts is non-empty.
		return nil, true
	}
	applied, err := ipi.InstancePortMappings(ctx, instanceName)
	if err != nil {
		// Fail closed when a running instance's forwarded ports cannot be verified.
		return nil, true
	}
	var overlap []uint16
	for _, pm := range applied {
		if wantPorts[pm.Host] {
			overlap = append(overlap, pm.Host)
		}
	}
	if len(overlap) > 0 {
		return overlap, true
	}
	return nil, false
}

func (d *Dispatcher) openInspectionInstance(rt plugins.RuntimePlugin) (plugins.RuntimeInstance, error) {
	id := rt.Meta().ID
	if inst, ok := d.instances[id]; ok {
		return inst, nil
	}
	spec := plugins.RuntimeOpenSpec{
		InstanceName:                 d.launch.InstanceName,
		ProjectName:                  d.launch.ProjectName,
		ProjectRoot:                  d.launch.ProjectRoot,
		StateDir:                     d.launch.StateDir,
		Isolation:                    d.effectiveIsolation(),
		NetworkMode:                  d.effectiveNetworkMode(),
		Ports:                        append([]plugins.PortMapping(nil), d.launch.Ports...),
		PortsConfigured:              d.launch.PortsConfigured,
		BackendPort:                  int(d.effectiveBackendPort()),
		GuestCredentialsAcknowledged: d.launch.GuestCredentialsAcknowledged,
	}
	if d.launch.RuntimeConfigs != nil {
		spec.RuntimeConfig = d.launch.RuntimeConfigs[id]
	}
	return rt.Open(spec)
}

func (d *Dispatcher) resolvedGuestLogPath() string {
	agent, err := d.resolveAgent()
	if err != nil || agent == nil {
		return ""
	}
	if lpp, ok := agent.(plugins.LogPathProvider); ok {
		if path := strings.TrimSpace(lpp.GuestLogPath()); path != "" {
			return path
		}
	}
	if spec, err := agent.BuildGuestSpec(d.buildRenderInput()); err == nil {
		return strings.TrimSpace(spec.GuestLogPath)
	}
	return ""
}

// openLifecycleInspectionInstance opens a runtime handle solely for lifecycle
// inspection, logs, shell, doctor, clean, or stop, excluding start-only runtime
// config fields (such as cpus, memory, image, or ports) so broken start
// settings cannot prevent inspecting, stopping, or cleaning a sandbox while
// preserving instance-identity overrides (vmName), backend port, guest log
// path, and malformed config errors.
func (d *Dispatcher) openLifecycleInspectionInstance(rt plugins.RuntimePlugin) (plugins.RuntimeInstance, error) {
	return d.openLifecycleInspectionInstanceWithLogPath(rt, "")
}

func (d *Dispatcher) openLifecycleInspectionInstanceWithLogPath(rt plugins.RuntimePlugin, guestLogPath string) (plugins.RuntimeInstance, error) {
	id := rt.Meta().ID
	if inst, ok := d.instances[id]; ok {
		return inst, nil
	}
	spec := plugins.RuntimeOpenSpec{
		InstanceName: d.launch.InstanceName,
		ProjectName:  d.launch.ProjectName,
		ProjectRoot:  d.launch.ProjectRoot,
		StateDir:     d.launch.StateDir,
		Isolation:    d.effectiveIsolation(),
		BackendPort:  int(d.effectiveBackendPort()),
	}
	if guestLogPath != "" {
		spec.AgentSpec.GuestLogPath = guestLogPath
	}
	if d.launch.RuntimeConfigs != nil {
		spec.RuntimeConfig = inspectionRuntimeConfig(d.launch.RuntimeConfigs[id])
	}
	return rt.Open(spec)
}

func inspectionRuntimeConfig(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		// Preserve malformed JSON so rt.Open surfaces the error instead of
		// silently dropping a potentially intended identity override.
		return raw
	}
	if vmName, ok := obj["vmName"]; ok {
		out, err := json.Marshal(map[string]json.RawMessage{"vmName": vmName})
		if err == nil {
			return out
		}
	}
	return nil
}

// openDoctorInspectionInstance opens a runtime handle for `doctor`, preserving
// diagnostic configuration fields (such as template, image, vmName, and custom
// plugin settings) while stripping unrelated start-only sizing/network fields
// so Doctor diagnoses the actual configured runtime without failing on launch
// resource typos or broken agent model configs.
func (d *Dispatcher) openDoctorInspectionInstance(rt plugins.RuntimePlugin) (plugins.RuntimeInstance, error) {
	id := rt.Meta().ID
	if inst, ok := d.instances[id]; ok {
		return inst, nil
	}
	spec := plugins.RuntimeOpenSpec{
		InstanceName: d.launch.InstanceName,
		ProjectName:  d.launch.ProjectName,
		ProjectRoot:  d.launch.ProjectRoot,
		StateDir:     d.launch.StateDir,
		Isolation:    d.effectiveIsolation(),
		BackendPort:  int(d.effectiveBackendPort()),
	}
	if d.launch.RuntimeConfigs != nil {
		spec.RuntimeConfig = doctorRuntimeConfig(d.launch.RuntimeConfigs[id])
	}
	return rt.Open(spec)
}

func doctorRuntimeConfig(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		// Preserve malformed JSON so rt.Open surfaces the error.
		return raw
	}
	for _, startOnlyKey := range []string{
		"cpus",
		"memoryMB",
		"memoryGB",
		"diskGB",
		"ports",
		"networkMode",
		"dnsNameservers",
		"guestImage",
		"browserImage",
	} {
		delete(obj, startOnlyKey)
	}
	if len(obj) == 0 {
		return nil
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	return out
}

func (d *Dispatcher) ownInstanceName(rt plugins.RuntimePlugin) string {
	if inst, err := d.openLifecycleInspectionInstance(rt); err == nil {
		if name := strings.TrimSpace(inst.InstanceName()); name != "" {
			return name
		}
	}
	return strings.TrimSpace(d.launch.InstanceName)
}

func (d *Dispatcher) startTargetName(rt plugins.RuntimePlugin) string {
	if name := strings.TrimSpace(d.launch.ProjectName); name != "" {
		return name
	}
	if own := d.ownInstanceName(rt); own != "" {
		return own
	}
	return rt.Meta().ID
}

// LaunchInteractive waits for the sandbox to become ready, installs the
// managed status bar over GuestSession when supported by the agent, and hands
// interactive execution to agent.LaunchInteractive.
func (d *Dispatcher) LaunchInteractive(ctx context.Context, runtimeID string) error {
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return err
	}
	agent, err := d.resolveAgent()
	if err != nil {
		return err
	}
	_, agentSpec, renderInput, err := d.BuildOpenSpec(rt, agent)
	if err != nil {
		return err
	}
	inst, err := d.Instance(rt.Meta().ID)
	if err != nil {
		return err
	}
	if err := inst.WaitReady(ctx); err != nil {
		return err
	}
	sess, err := inst.Session(ctx)
	if err != nil {
		return err
	}
	if agent.Capabilities().SupportsStatusBar && len(agentSpec.StatusBarFiles) > 0 && strings.TrimSpace(agentSpec.StatusBarTarget) != "" {
		bundle, err := BuildStatusBarBundle(agent, agentSpec, d.launch.ProjectName, d.launch.Endpoints)
		if err != nil {
			return err
		}
		if err := InstallStatusBar(ctx, sess, agentSpec, bundle); err != nil {
			return err
		}
	}
	return agent.LaunchInteractive(ctx, sess, renderInput)
}

// RunACP verifies ACP compatibility, opens a GuestSession on the running
// sandbox, and runs core.RunACP with host callback mediation enabled.
func (d *Dispatcher) RunACP(ctx context.Context, runtimeID string, stdin io.ReadCloser, stdout, stderr io.Writer) error {
	if err := d.validateCompatibility(runtimeID, true); err != nil {
		return err
	}
	rt, err := d.resolveRuntime(runtimeID)
	if err != nil {
		return err
	}
	agent, err := d.resolveAgent()
	if err != nil {
		return err
	}
	inst, err := d.Instance(rt.Meta().ID)
	if err != nil {
		return err
	}
	if err := inst.WaitReady(ctx); err != nil {
		return err
	}
	sess, err := inst.Session(ctx)
	if err != nil {
		return err
	}
	return RunACP(ctx, rt, agent, sess, d.buildRenderInput(), stdin, stdout, stderr)
}

// Check inspects the sole running runtime instance for this project, verifying
// backend health in backend isolation and reporting applied port mappings when
// the runtime supports port forwarding.
func (d *Dispatcher) Check(ctx context.Context) error {
	rtID, inst, err := d.SingleRunning(ctx)
	if err != nil {
		return err
	}
	rt, err := d.reg.Runtime(rtID)
	if err != nil {
		return err
	}
	if d.effectiveIsolation() == plugins.IsolationFull {
		state, err := inst.Status(ctx)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(d.stdout, state)
		agentName := "l'agent"
		if a, aerr := d.resolveAgent(); aerr == nil {
			agentName = a.Meta().DisplayName
		}
		_, _ = fmt.Fprintf(d.stdout, "isolation complète : la session %s s'exécute de façon interactive dans la sandbox (aucun endpoint de santé).\n", agentName)
		if rt.Capabilities().SupportsPortForward {
			d.probePublishedPorts(ctx, rtID, inst)
		}
		return nil
	}

	endpoint, err := inst.Endpoint(ctx)
	if err != nil {
		return err
	}
	var checkErr error
	if d.healthChecker != nil {
		checkErr = d.healthChecker(ctx, endpoint, d.launch.BackendUsername, d.launch.BackendPassword)
	} else {
		checkErr = defaultHealthCheck(ctx, endpoint, d.launch.BackendUsername, d.launch.BackendPassword)
	}
	if rt.Capabilities().SupportsPortForward {
		d.probePublishedPorts(ctx, rtID, inst)
	}
	return checkErr
}

func (d *Dispatcher) probePublishedPorts(ctx context.Context, rtID string, inst plugins.RuntimeInstance) {
	if !d.launch.PortsConfigured {
		return
	}
	pi, ok := inst.(plugins.PortInspector)
	if !ok {
		d.probePortMappings(ctx, d.launch.Ports)
		return
	}
	applied, err := pi.PortMappings(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(d.stdout, "accessibilité des ports : impossible de lire les mappages appliqués de la sandbox en cours d'exécution (%v) ; les ports configurés ne sont pas testés.\n", err)
		return
	}
	appliedSet := make(map[plugins.PortMapping]bool, len(applied))
	for _, pm := range applied {
		appliedSet[pm] = true
	}
	desiredSet := make(map[plugins.PortMapping]bool, len(d.launch.Ports))
	for _, pm := range d.launch.Ports {
		desiredSet[pm] = true
	}
	bp := d.effectiveBackendPort()
	var live []plugins.PortMapping
	for _, pm := range d.launch.Ports {
		if appliedSet[pm] {
			live = append(live, pm)
			continue
		}
		_, _ = fmt.Fprintf(d.stdout, "port %d (sandbox %d) : configuré mais non transmis par la sandbox en cours d'exécution ; lancez 'codebox recreate --runtime %s' pour l'appliquer.\n", pm.Host, pm.Guest, rtID)
	}
	for _, pm := range applied {
		if pm.Host == bp && pm.Guest == bp {
			continue
		}
		if !desiredSet[pm] {
			_, _ = fmt.Fprintf(d.stdout, "port %d (sandbox %d) : encore transmis jusqu'à la recréation de la sandbox (retiré des mappages de ports du projet).\n", pm.Host, pm.Guest)
		}
	}
	d.probePortMappings(ctx, live)
}

func (d *Dispatcher) probePortMappings(ctx context.Context, mappings []plugins.PortMapping) {
	if len(mappings) == 0 {
		return
	}
	client := d.portProbeClient
	if client == nil {
		client = &http.Client{
			Timeout: 2 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	deadline := time.Now().Add(d.portProbeBudget)
	for _, pm := range mappings {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			_, _ = fmt.Fprintf(d.stdout, "port %d (sandbox %d) : non testé ; le budget de test des ports (%s) a été consommé par les mappages précédents.\n", pm.Host, pm.Guest, d.portProbeBudget)
			continue
		}
		timeout := 2 * time.Second
		if remaining < timeout {
			timeout = remaining
		}
		pctx, cancel := context.WithTimeout(ctx, timeout)
		req, err := http.NewRequestWithContext(pctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", pm.Host), nil)
		if err != nil {
			cancel()
			_, _ = fmt.Fprintf(d.stdout, "port %d (sandbox %d) : impossible de construire la sonde : %v\n", pm.Host, pm.Guest, err)
			continue
		}
		resp, err := client.Do(req)
		cancel()
		if err != nil {
			_, _ = fmt.Fprintf(d.stdout, "port %d (sandbox %d) : aucune réponse de la redirection du poste.\n", pm.Host, pm.Guest)
			continue
		}
		_ = resp.Body.Close()
		_, _ = fmt.Fprintf(d.stdout, "port %d (sandbox %d) : joignable (%s)\n", pm.Host, pm.Guest, resp.Status)
	}
}

func defaultHealthCheck(ctx context.Context, endpoint, username, password string) error {
	base := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if base == "" {
		return errors.New("endpoint backend vide")
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	for _, path := range []string{"/api/health", "/global/health"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			continue
		}
		if username != "" || password != "" {
			req.SetBasicAuth(username, password)
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
	}
	return fmt.Errorf("le backend %s n'est pas joignable", endpoint)
}

func localModelPortsFromEndpoints(endpoints []plugins.InferenceEndpoint) []int {
	seen := make(map[int]bool)
	var out []int
	for _, ep := range endpoints {
		if ep.LocalPort > 0 && ep.LocalPort <= 65535 && !seen[ep.LocalPort] {
			seen[ep.LocalPort] = true
			out = append(out, ep.LocalPort)
		}
	}
	sort.Ints(out)
	return out
}

func deriveEgressDestinations(endpoints []plugins.InferenceEndpoint, mcps []plugins.MCPConnector) []plugins.EgressDestination {
	seen := make(map[plugins.EgressDestination]struct{})
	addURL := func(raw string) {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Hostname() == "" {
			return
		}
		port := u.Port()
		if port == "" {
			if strings.EqualFold(u.Scheme, "http") {
				port = "80"
			} else {
				port = "443"
			}
		}
		seen[plugins.EgressDestination{Host: strings.ToLower(u.Hostname()), Port: port}] = struct{}{}
	}
	for _, ep := range endpoints {
		if ep.LocalPort > 0 {
			continue
		}
		if ep.HostBaseURL != "" {
			addURL(ep.HostBaseURL)
		} else if ep.GuestBaseURL != "" {
			addURL(ep.GuestBaseURL)
		}
		for _, host := range ep.AllowHosts {
			h := strings.ToLower(strings.TrimSpace(host))
			if h != "" {
				seen[plugins.EgressDestination{Host: h, Port: "443"}] = struct{}{}
			}
		}
	}
	for _, c := range mcps {
		if c.Endpoint != "" {
			addURL(c.Endpoint)
		}
	}
	out := make([]plugins.EgressDestination, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Port < out[j].Port
	})
	return out
}

func formatPortList(ports []uint16) string {
	if len(ports) == 0 {
		return ""
	}
	sorted := append([]uint16(nil), ports...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	uniq := sorted[:0]
	for _, p := range sorted {
		if len(uniq) == 0 || uniq[len(uniq)-1] != p {
			uniq = append(uniq, p)
		}
	}
	var parts []string
	for i := 0; i < len(uniq); {
		j := i
		for j+1 < len(uniq) && uniq[j+1] == uniq[j]+1 {
			j++
		}
		switch {
		case j-i >= 2:
			parts = append(parts, fmt.Sprintf("%d-%d", uniq[i], uniq[j]))
		case j-i == 1:
			parts = append(parts, fmt.Sprintf("%d", uniq[i]), fmt.Sprintf("%d", uniq[j]))
		default:
			parts = append(parts, fmt.Sprintf("%d", uniq[i]))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}
