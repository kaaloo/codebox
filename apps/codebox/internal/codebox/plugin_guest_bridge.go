package codebox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// GuestGitIdentity returns the resolved guest git commit name and email from
// host user settings, falling back to the documented Codebox defaults.
func GuestGitIdentity() (name, email string) {
	return guestGitIdentity(hostGitIdentity())
}

// SealedGuestHost binds Codebox's host-side sealed-workspace services
// (workspace provisioning/sync/export/apply, pinned project skills, managed
// guest dotenv secret files, GitHub workspace setup/status, guest DNS
// diagnostics, and secret binding resolution) to any plugin.RuntimeInstance
// through plugin.GuestSession — with zero calls to legacy SDK lifecycle paths.
type SealedGuestHost struct {
	mu               sync.Mutex
	rt               *MicrosandboxRuntime
	client           *pluginGuestClient
	resolvedLegacy   []resolvedBinding
	resolvedBindings bool
}

// NewSealedGuestHost builds a host-side guest service bridge targeting
// instance. When inst is non-nil, guest operations route immediately through
// inst's GuestSession; otherwise BindInstance must be called once the runtime
// instance is opened. sealedVerified records whether the owning RuntimePlugin
// advertises plugin.WorkspaceSealed.
func NewSealedGuestHost(cfg Config, instance string, overlay ManagedOverlay, inst plugin.RuntimeInstance, sealedVerified bool) *SealedGuestHost {
	client := &pluginGuestClient{
		inst:           inst,
		sealedVerified: sealedVerified,
	}
	rt := NewMicrosandboxRuntimeForInstance(cfg, instance)
	rt.Client = client
	rt.OpenCodeOverlay = overlay
	return &SealedGuestHost{
		rt:     rt,
		client: client,
	}
}

// BindInstance attaches a concrete plugin.RuntimeInstance to this bridge so
// guest commands, file transfers, and sealed-workspace probes execute through
// its plugin.GuestSession.
func (h *SealedGuestHost) BindInstance(inst plugin.RuntimeInstance) {
	if h == nil || inst == nil {
		return
	}
	h.client.setInstance(inst)
}

// SetLaunchUX attaches LaunchUX so guest services (workspace transfer, skills,
// warnings) report into the concise launch checklist.
func (h *SealedGuestHost) SetLaunchUX(u *LaunchUX) {
	if h == nil {
		return
	}
	h.rt.Launch = u
	if u != nil {
		u.TimingKey = LaunchTimingKeyFor(h.rt.cfg, msbImageForConfig(h.rt.cfg, h.rt.OpenCodeOverlay.MCPConnectors))
	}
}

// SetGatewayProjectSecrets injects the remote development-secrets value source
// and manifest block into the host secret-delivery services.
func (h *SealedGuestHost) SetGatewayProjectSecrets(source ProjectSecretValueSource, manifest *ProjectSecretsManifest) {
	if h == nil {
		return
	}
	h.rt.ProjectSecretValues = source
	h.rt.ProjectSecretsManifest = manifest
	h.rt.ProjectSecretsDeclared = manifest.UsesRemoteSource()
}

// SetProjectSecretSourceOverride records an explicit secret-source override
// (for example CODEBOX_SECRET_SOURCE=local).
func (h *SealedGuestHost) SetProjectSecretSourceOverride(sourceID string) {
	if h == nil {
		return
	}
	h.rt.ProjectSecretsSourceOverride = sourceID
	if sourceID == "local" {
		h.rt.ProjectSecretsManifest = nil
		h.rt.ProjectSecretValues = nil
		h.rt.ProjectSecretsDeclared = false
	}
}

// NoteWorkspaceHygiene emits host-checkout hygiene advice on non-terminal
// launches (never blocking; the sealed transfer filter is the enforceable
// boundary).
func (h *SealedGuestHost) NoteWorkspaceHygiene(ctx context.Context) {
	if h == nil {
		return
	}
	h.rt.noteWorkspaceHygiene(ctx)
}

// ResolveProxyBindings resolves provider bindings, approved optional bindings
// (GitHub, Context7), and approved proxy-protected project-secret bindings for
// a SecretTransportProxy runtime, stashing the project-secret value snapshot so
// subsequent guest dotenv delivery reuses the exact same snapshot.
//
// Transient host credential-store faults (locked keychain, unstored credential)
// are returned in transientErr (with a user-facing warning) so Reconcile may
// keep an already-running up-to-date instance usable while failing closed on
// any create, refresh, or start that needs credentials. Structural/approval
// errors are returned in fatalErr.
func (h *SealedGuestHost) ResolveProxyBindings(ctx context.Context) (bindings []plugin.ResolvedSecretBinding, credGen string, transientErr error, fatalErr error) {
	if h == nil {
		return nil, "", nil, errors.New("passerelle d'hôte de sandbox non initialisée")
	}
	raw, err := h.rt.resolveBindings(ctx)
	if err != nil {
		if isTransientCredentialFailure(err) {
			h.rt.warn(
				"identifiants indisponibles : références existantes conservées ; détail : codebox doctor",
				"Avertissement : impossible de résoudre les identifiants de %s (%v) ; les références de secrets enregistrées sont conservées. Enregistrez l'identifiant puis redémarrez pour l'associer.",
				h.rt.InstanceName(), err,
			)
			return nil, "", err, nil
		}
		return nil, "", nil, fmt.Errorf("impossible de démarrer %s : %w", h.rt.InstanceName(), err)
	}
	if err := h.rt.validateStoredGitHubOrigin(raw); err != nil {
		return nil, "", nil, err
	}
	h.mu.Lock()
	h.resolvedLegacy = raw
	h.resolvedBindings = true
	h.mu.Unlock()
	credGen = storeGenerationOf(DefaultFS, h.rt.stateDirOrDefault(), raw)
	return toPluginResolvedBindings(raw), credGen, nil, nil
}

// ResolvePlaintextProviderBindings resolves only provider API key bindings for
// a SecretTransportPlaintext runtime (such as agent-vm), never optional proxy
// bindings or project secrets.
func (h *SealedGuestHost) ResolvePlaintextProviderBindings(ctx context.Context) ([]plugin.ResolvedSecretBinding, string, error) {
	if h == nil {
		return nil, "", errors.New("passerelle d'hôte de sandbox non initialisée")
	}
	read := h.rt.credentialRead
	if read == nil {
		read = readStoredWith
	}
	registered := msbSecretBindingsFor(h.rt.cfg.Providers)
	if err := validateSecretBindings(registered); err != nil {
		return nil, "", err
	}
	var raw []resolvedBinding
	for _, b := range registered {
		if !b.Provider {
			continue
		}
		provider, ok := providerForBinding(b, h.rt.cfg.Providers)
		if !ok {
			return nil, "", fmt.Errorf("association de plateforme introuvable pour %s", b.GuestEnv)
		}
		if provider.NoKey {
			continue
		}
		v, src, store, entry, err := resolveProviderWith(read, ctx, h.rt.cfg, provider, h.rt.CredentialStore)
		if err != nil {
			return nil, "", err
		}
		raw = append(raw, resolvedBinding{msbSecretBinding: b, source: src, value: v, store: store, entry: entry})
	}
	credGen := storeGenerationOf(DefaultFS, h.rt.stateDirOrDefault(), raw)
	return toPluginResolvedBindings(raw), credGen, nil
}

// ResolveRecoveryBindings resolves the exact host transport variables required
// to boot a stopped sandbox for sealed-workspace recovery without mutating its
// configuration.
func (h *SealedGuestHost) ResolveRecoveryBindings(ctx context.Context, refs []plugin.PersistedSecretRef) ([]plugin.ResolvedSecretBinding, error) {
	if h == nil {
		return nil, errors.New("passerelle d'hôte de sandbox non initialisée")
	}
	if len(refs) == 0 {
		raw, err := h.rt.resolveBindings(ctx)
		if err != nil {
			return nil, err
		}
		return toPluginResolvedBindings(raw), nil
	}
	legacyRefs := make([]persistedSecretRef, len(refs))
	for i, r := range refs {
		legacyRefs[i] = persistedSecretRef{
			HostEnv:      r.HostEnv,
			AllowedHosts: append([]string(nil), r.AllowedHosts...),
			Placeholder:  r.Placeholder,
		}
	}
	raw, err := h.rt.resolvePersistedBindings(ctx, legacyRefs)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		raw, err = h.rt.resolveBindings(ctx)
		if err != nil {
			return nil, err
		}
	}
	return toPluginResolvedBindings(raw), nil
}

// BeforeBackendLaunch reconciles pinned project skills inside an existing
// sandbox right before launching the backend server process so removed skills
// are never served.
func (h *SealedGuestHost) BeforeBackendLaunch(ctx context.Context, inst plugin.RuntimeInstance) error {
	h.BindInstance(inst)
	return h.rt.installProjectSkills(ctx)
}

// BeforeRestart validates pinned project skills on a running sandbox before
// Restart stops it so an invalid skill selection never leaves a usable sandbox
// stopped.
func (h *SealedGuestHost) BeforeRestart(ctx context.Context, inst plugin.RuntimeInstance) error {
	h.BindInstance(inst)
	running, err := inst.IsRunning(ctx)
	if err != nil || !running {
		return err
	}
	_, _, err = h.rt.preflightProjectSkills(ctx)
	return err
}

// AfterStart runs the post-boot sealed-workspace lifecycle over inst's
// GuestSession: GitHub publication-policy check, idempotent sealed-workspace
// provisioning, pinned project skills, managed guest dotenv secret files, and
// GitHub workspace remote configuration.
func (h *SealedGuestHost) AfterStart(ctx context.Context, inst plugin.RuntimeInstance, skillsReconciled bool) error {
	h.BindInstance(inst)
	if err := h.rt.validateExistingGitHubPublicationPolicy(ctx); err != nil {
		return err
	}
	if err := h.rt.ProvisionGuestWorkspace(ctx, SyncOptions{}); err != nil {
		return err
	}
	if !skillsReconciled {
		if err := h.rt.installProjectSkills(ctx); err != nil {
			return err
		}
	}
	h.mu.Lock()
	raw := append([]resolvedBinding(nil), h.resolvedLegacy...)
	resolved := h.resolvedBindings
	h.mu.Unlock()
	if resolved {
		if err := h.rt.syncProjectSecretDelivery(ctx, raw); err != nil {
			return err
		}
		return h.rt.configureGitHubWorkspace(ctx, raw)
	}
	return nil
}

// OnRecreateNeeded reconciles revoked managed guest dotenv files on an
// already-running sandbox before surfacing *plugin.ErrRecreateNeeded so a
// revoked secret file never lingers while the user decides whether to recreate.
func (h *SealedGuestHost) OnRecreateNeeded(ctx context.Context, inst plugin.RuntimeInstance) error {
	h.BindInstance(inst)
	h.mu.Lock()
	raw := append([]resolvedBinding(nil), h.resolvedLegacy...)
	resolved := h.resolvedBindings
	h.mu.Unlock()
	if !resolved {
		return nil
	}
	running, err := inst.IsRunning(ctx)
	if err != nil || !running {
		return err
	}
	return h.rt.syncProjectSecretDelivery(ctx, raw)
}

// ClearApplyRecord removes the workspace apply history after a destructive
// recreate replaces the sandbox's sealed workspace.
func (h *SealedGuestHost) ClearApplyRecord() error {
	if h == nil {
		return nil
	}
	err := os.Remove(ApplyRecordPath(h.rt.stateDirOrDefault(), h.rt.InstanceName()))
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("nettoyage de l'historique de récupération de %s : %w", h.rt.InstanceName(), err)
	}
	return nil
}

// CheckGuestDNS verifies that the running guest can resolve the active remote
// inference host before attaching an agent TUI.
func (h *SealedGuestHost) CheckGuestDNS(ctx context.Context, inst plugin.RuntimeInstance) *GuestDNSDiagnostic {
	if h == nil {
		return nil
	}
	h.BindInstance(inst)
	return h.rt.CheckGuestDNS(ctx)
}

func (h *SealedGuestHost) SyncGuestWorkspace(ctx context.Context, opts SyncOptions) error {
	return h.rt.SyncGuestWorkspace(ctx, opts)
}

func (h *SealedGuestHost) ExportGuestChanges(ctx context.Context, outPath string) (string, error) {
	return h.rt.ExportGuestChanges(ctx, outPath)
}

func (h *SealedGuestHost) GuestRecoveryWarning(ctx context.Context) (string, error) {
	return h.rt.GuestRecoveryWarning(ctx)
}

func (h *SealedGuestHost) GuestBranchStatus(ctx context.Context) (GuestBranchStatus, error) {
	return h.rt.GuestBranchStatus(ctx)
}

func (h *SealedGuestHost) PrepareApplyReview(ctx context.Context, sourceDir string, optIn map[string]bool) (ApplyReview, error) {
	return PrepareApplyReview(ctx, h.rt, sourceDir, optIn)
}

func (h *SealedGuestHost) ApplySelectedChanges(ctx context.Context, sourceDir string, selected []GuestChange) (applied, conflicted []GuestChange, err error) {
	return ApplySelectedChanges(ctx, h.rt, sourceDir, selected)
}

func (h *SealedGuestHost) UnrecoveredGuestChanges(ctx context.Context) ([]GuestChange, error) {
	return UnrecoveredGuestChanges(ctx, h.rt)
}

func (h *SealedGuestHost) UnrecoveredGuestChangesForExit(ctx context.Context, status GuestBranchStatus) ([]GuestChange, error) {
	return UnrecoveredGuestChangesForExit(ctx, h.rt, status)
}

func (h *SealedGuestHost) BackupGuestChangesForRecreate(ctx context.Context, sourceDir string, changes []GuestChange, targetPath string) (string, error) {
	return BackupGuestChangesForRecreate(ctx, h.rt, sourceDir, changes, targetPath)
}

func toPluginResolvedBindings(raw []resolvedBinding) []plugin.ResolvedSecretBinding {
	if len(raw) == 0 {
		return nil
	}
	out := make([]plugin.ResolvedSecretBinding, 0, len(raw))
	for _, b := range raw {
		out = append(out, plugin.ResolvedSecretBinding{
			Binding: plugin.SecretBinding{
				Kind:                plugin.CredentialKind(b.Kind),
				GuestEnv:            b.GuestEnv,
				HostEnv:             b.HostEnv,
				Placeholder:         b.Placeholder,
				AllowHosts:          append([]string(nil), b.AllowHosts...),
				AllowPlaceholderFor: append([]string(nil), b.AllowPlaceholderFor...),
				Optional:            b.Optional,
				Provider:            b.Provider,
			},
			Value:     b.value,
			Source:    string(b.source),
			Store:     b.store,
			Reference: b.entry,
		})
	}
	return out
}

// pluginGuestClient implements the guest-session subset of msbClient purely on
// top of plugin.RuntimeInstance + plugin.GuestSession. Any legacy lifecycle
// SDK call fails closed so host services can never bypass core.Dispatcher.
type pluginGuestClient struct {
	mu             sync.RWMutex
	inst           plugin.RuntimeInstance
	sealedVerified bool
}

var errBridgeLifecycleForbidden = errors.New("opération de cycle de vie non autorisée via la passerelle de session invitée")

func (c *pluginGuestClient) setInstance(inst plugin.RuntimeInstance) {
	c.mu.Lock()
	c.inst = inst
	c.mu.Unlock()
}

func (c *pluginGuestClient) instance() (plugin.RuntimeInstance, error) {
	c.mu.RLock()
	inst := c.inst
	c.mu.RUnlock()
	if inst == nil {
		return nil, errors.New("aucune instance de runtime liée à la passerelle de session invitée")
	}
	return inst, nil
}

func (c *pluginGuestClient) session(ctx context.Context) (plugin.GuestSession, error) {
	inst, err := c.instance()
	if err != nil {
		return nil, err
	}
	return inst.Session(ctx)
}

func (c *pluginGuestClient) Lookup(ctx context.Context, name string) (msbSandboxInfo, bool, error) {
	inst, err := c.instance()
	if err != nil {
		return msbSandboxInfo{}, false, err
	}
	running, err := inst.IsRunning(ctx)
	if err != nil {
		return msbSandboxInfo{}, false, err
	}
	status := "stopped"
	if running {
		status = "running"
	}
	return msbSandboxInfo{Name: name, Status: status}, true, nil
}

func (c *pluginGuestClient) WorkspaceMount(ctx context.Context, _ string) (string, error) {
	inst, err := c.instance()
	if err != nil {
		return "", err
	}
	if checker, ok := inst.(plugin.SealedWorkspaceChecker); ok {
		if err := checker.VerifySealedWorkspace(ctx); err != nil {
			return "", err
		}
		return "", nil
	}
	if !c.sealedVerified {
		return "", errors.New("l'isolation du workspace de la sandbox ne peut pas être vérifiée")
	}
	return "", nil
}

func (c *pluginGuestClient) WorkspaceOwned(ctx context.Context, _ string) (bool, error) {
	inst, err := c.instance()
	if err != nil {
		return false, err
	}
	if checker, ok := inst.(plugin.SealedWorkspaceChecker); ok {
		if err := checker.VerifySealedWorkspace(ctx); err != nil {
			return false, err
		}
		return true, nil
	}
	if !c.sealedVerified {
		return false, errors.New("l'isolation du workspace de la sandbox ne peut pas être vérifiée")
	}
	return true, nil
}

func (c *pluginGuestClient) Exec(ctx context.Context, _, command string) (int, string, error) {
	sess, err := c.session(ctx)
	if err != nil {
		return 0, "", err
	}
	res, err := sess.ExecShell(ctx, command)
	if err != nil {
		return 0, "", err
	}
	return res.ExitCode, res.Stderr, nil
}

func (c *pluginGuestClient) ExecCapture(ctx context.Context, _, command string) (string, string, int, error) {
	sess, err := c.session(ctx)
	if err != nil {
		return "", "", 0, err
	}
	res, err := sess.ExecShell(ctx, command)
	if err != nil {
		return "", "", 0, err
	}
	return res.Stdout, res.Stderr, res.ExitCode, nil
}

func (c *pluginGuestClient) ExecCaptureStdin(ctx context.Context, _, command string, stdin []byte) (string, string, int, error) {
	sess, err := c.session(ctx)
	if err != nil {
		return "", "", 0, err
	}
	se, ok := sess.(plugin.StdinExecutor)
	if !ok {
		return "", "", 0, errors.New("le runtime ne prend pas en charge l'envoi sécurisé sur stdin ; refus d'exposer les données dans argv")
	}
	res, err := se.ExecShellStdin(ctx, command, stdin)
	if err != nil {
		return "", "", 0, err
	}
	return res.Stdout, res.Stderr, res.ExitCode, nil
}

func (c *pluginGuestClient) WriteFile(ctx context.Context, _, guestPath string, data []byte) error {
	sess, err := c.session(ctx)
	if err != nil {
		return err
	}
	// Pass mode 0 so existing WriteFile semantics (caller sets exact mode via
	// chmod/install atomically when needed) are preserved without extra execs.
	return sess.WriteBytes(ctx, data, guestPath, 0)
}

// All direct lifecycle methods fail closed on pluginGuestClient: lifecycle
// operations belong strictly to core.Dispatcher + plugin.RuntimeInstance.
func (c *pluginGuestClient) EnsureInstalled(context.Context) error {
	return errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) Doctor(context.Context) (string, error) {
	return "", errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) Create(context.Context, msbSandboxSpec) error {
	return errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) Start(context.Context, string) error  { return errBridgeLifecycleForbidden }
func (c *pluginGuestClient) Stop(context.Context, string) error   { return errBridgeLifecycleForbidden }
func (c *pluginGuestClient) Remove(context.Context, string) error { return errBridgeLifecycleForbidden }
func (c *pluginGuestClient) Shell(string) error                   { return errBridgeLifecycleForbidden }
func (c *pluginGuestClient) List(context.Context) ([]msbSandboxInfo, error) {
	return nil, errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) ServerPortForwarded(context.Context, string) (bool, error) {
	return false, errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) StartScript(context.Context, string) (string, error) {
	return "", errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) Env(context.Context, string) (map[string]string, error) {
	return nil, errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) PersistedSecretRefs(context.Context, string) ([]persistedSecretRef, error) {
	return nil, errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) AppliedPortMappings(context.Context, string) ([]PortMapping, error) {
	return nil, errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) ModifyNextStart(context.Context, string, map[string]string, []msbSecretBinding, []string) error {
	return errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) RotateSecretsLive(context.Context, string, []msbSecretBinding) error {
	return errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) RemoveSecrets(context.Context, string, []string, bool) error {
	return errBridgeLifecycleForbidden
}
func (c *pluginGuestClient) AttachInteractive(context.Context, string, string, []string, string) (int, error) {
	return 0, errBridgeLifecycleForbidden
}
