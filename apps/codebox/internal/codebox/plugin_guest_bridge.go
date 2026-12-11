package codebox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/etalab-ia/codebox/packages/plugins"
)

// GuestGitIdentity returns the resolved guest git commit name and email from
// host user settings, falling back to the documented Codebox defaults.
func GuestGitIdentity() (name, email string) {
	return guestGitIdentity(hostGitIdentity())
}

// persistedSecretRef aliases the plugin-level persisted env-reference secret
// descriptor used when resolving recovery bindings.
type persistedSecretRef = plugins.PersistedSecretRef

// storedInstanceMetadata holds the minimal non-secret fields host services read
// back from persisted runtime state files (microsandbox.json or legacy
// reconcile.json) for GitHub origin-drift protection and credential recovery.
type storedInstanceMetadata struct {
	SchemaVersion    int      `json:"schemaVersion"`
	GitHubOrigin     string   `json:"githubOrigin,omitempty"`
	BoundCredentials []string `json:"boundCredentials,omitempty"`
}

const maxSupportedStoredInstanceSchema = 2

func readStoredInstanceMetadata(fs FS, stateDir, instance string) (*storedInstanceMetadata, error) {
	paths := []string{
		filepath.Join(InstanceStateDir(stateDir, instance), string(RuntimeMicrosandbox)+".json"),
		filepath.Join(InstanceStateDir(stateDir, instance), "reconcile.json"),
	}
	for _, path := range paths {
		data, err := fs.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		var meta storedInstanceMetadata
		if err := json.Unmarshal(data, &meta); err != nil {
			return nil, fmt.Errorf("instance state %s: %w", path, err)
		}
		if meta.SchemaVersion > maxSupportedStoredInstanceSchema {
			return nil, fmt.Errorf("instance state %s: schemaVersion %d is newer than this version supports (%d); "+
				"refusing to touch the instance rather than guessing an unknown state", path, meta.SchemaVersion, maxSupportedStoredInstanceSchema)
		}
		return &meta, nil
	}
	return nil, nil
}

// isTransientCredentialFailure reports whether a binding-resolution failure
// may repair itself on a retry (credential not stored yet or a typed host
// *StoreError such as a locked/unavailable keyring). Everything else is
// structural and fails closed (#204).
func isTransientCredentialFailure(err error) bool {
	var storeErr *StoreError
	return errors.Is(err, ErrCredentialNotFound) || errors.As(err, &storeErr)
}

// SealedGuestHost binds Codebox's host-side sealed-workspace services
// (workspace provisioning/sync/export/apply, pinned project skills, managed
// guest dotenv secret files, GitHub workspace setup/status, guest DNS
// diagnostics, and secret binding resolution) directly to any
// plugin.RuntimeInstance through plugin.GuestSession.
type SealedGuestHost struct {
	mu                           sync.RWMutex
	cfg                          Config
	instance                     string
	inst                         plugins.RuntimeInstance
	sealedVerified               bool
	StateDir                     string
	CredentialStore              string
	OpenCodeOverlay              ManagedOverlay
	Launch                       *LaunchUX
	credentialRead               credentialReader
	ProjectSecrets               *ProjectSecretStore
	ProjectSecretValues          ProjectSecretValueSource
	ProjectSecretsManifest       *ProjectSecretsManifest
	ProjectSecretsDeclared       bool
	ProjectSecretsSourceOverride string
	currentProjectSecretValues   *resolvedSecretSet
	launchRetryDelay             time.Duration
	hostDNSLookup                func(ctx context.Context, host string) bool
	hostDNSInspect               func(ctx context.Context) HostDNSInfo
	goos                         string

	resolvedLegacy   []resolvedBinding
	resolvedBindings bool
}

// NewSealedGuestHost builds a host-side guest service coordinator targeting
// instance. When inst is non-nil, guest operations route immediately through
// inst's GuestSession; otherwise BindInstance must be called once the runtime
// instance is opened. sealedVerified records whether the owning RuntimePlugin
// advertises plugin.WorkspaceSealed.
func NewSealedGuestHost(cfg Config, instance string, overlay ManagedOverlay, inst plugins.RuntimeInstance, sealedVerified bool) *SealedGuestHost {
	return &SealedGuestHost{
		cfg:              cfg,
		instance:         strings.TrimSpace(instance),
		inst:             inst,
		sealedVerified:   sealedVerified,
		CredentialStore:  cfg.CredentialStore,
		OpenCodeOverlay:  overlay,
		launchRetryDelay: msbLaunchRetryDelay,
	}
}

// BindInstance attaches a concrete plugin.RuntimeInstance to this host service
// so guest commands, file transfers, and sealed-workspace probes execute
// through its plugin.GuestSession.
func (h *SealedGuestHost) BindInstance(inst plugins.RuntimeInstance) {
	if h == nil || inst == nil {
		return
	}
	h.mu.Lock()
	h.inst = inst
	h.mu.Unlock()
}

// InstanceName returns the sandbox name this host operates on, falling back to
// the legacy singleton name when no project instance was provided.
func (h *SealedGuestHost) InstanceName() string {
	if h == nil || h.instance == "" {
		return msbSandbox
	}
	return h.instance
}

func (h *SealedGuestHost) stateDirOrDefault() string {
	if h != nil && h.StateDir != "" {
		return h.StateDir
	}
	return DefaultStateDir()
}

func (h *SealedGuestHost) verbose() bool {
	return h.Launch == nil || !h.Launch.Terminal
}

func (h *SealedGuestHost) say(format string, args ...any) {
	if h.verbose() {
		fmt.Printf(format+"\n", args...)
	}
}

func (h *SealedGuestHost) warn(summary, format string, args ...any) {
	if h.Launch != nil && h.Launch.Terminal {
		h.Launch.AddWarning("%s", summary)
		return
	}
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

func (h *SealedGuestHost) guestInstance() (plugins.RuntimeInstance, error) {
	if h == nil {
		return nil, errors.New("sandbox host bridge is not initialized")
	}
	h.mu.RLock()
	inst := h.inst
	h.mu.RUnlock()
	if inst == nil {
		return nil, errors.New("no runtime instance bound to guest session bridge")
	}
	return inst, nil
}

func (h *SealedGuestHost) guestSession(ctx context.Context) (plugins.GuestSession, error) {
	inst, err := h.guestInstance()
	if err != nil {
		return nil, err
	}
	return inst.Session(ctx)
}

func (h *SealedGuestHost) guestRunning(ctx context.Context) (bool, error) {
	inst, err := h.guestInstance()
	if err != nil {
		return false, err
	}
	return inst.IsRunning(ctx)
}

func (h *SealedGuestHost) requireSealedWorkspace(ctx context.Context) error {
	inst, err := h.guestInstance()
	if err != nil {
		return err
	}
	if checker, ok := inst.(plugins.SealedWorkspaceChecker); ok {
		return checker.VerifySealedWorkspace(ctx)
	}
	if !h.sealedVerified {
		return errors.New("sandbox workspace isolation cannot be verified")
	}
	return nil
}

func (h *SealedGuestHost) guestExec(ctx context.Context, command string) (int, string, error) {
	sess, err := h.guestSession(ctx)
	if err != nil {
		return 0, "", err
	}
	res, err := sess.ExecShell(ctx, command)
	if err != nil {
		return 0, "", err
	}
	return res.ExitCode, res.Stderr, nil
}

func (h *SealedGuestHost) guestExecCapture(ctx context.Context, command string) (string, string, int, error) {
	sess, err := h.guestSession(ctx)
	if err != nil {
		return "", "", 0, err
	}
	res, err := sess.ExecShell(ctx, command)
	if err != nil {
		return "", "", 0, err
	}
	return res.Stdout, res.Stderr, res.ExitCode, nil
}

func (h *SealedGuestHost) guestExecCaptureStdin(ctx context.Context, command string, stdin []byte) (string, string, int, error) {
	sess, err := h.guestSession(ctx)
	if err != nil {
		return "", "", 0, err
	}
	se, ok := sess.(plugins.StdinExecutor)
	if !ok {
		return "", "", 0, errors.New("runtime does not support secure stdin delivery; refusing to expose data in argv")
	}
	res, err := se.ExecShellStdin(ctx, command, stdin)
	if err != nil {
		return "", "", 0, err
	}
	return res.Stdout, res.Stderr, res.ExitCode, nil
}

func (h *SealedGuestHost) guestWriteFile(ctx context.Context, guestPath string, data []byte) error {
	sess, err := h.guestSession(ctx)
	if err != nil {
		return err
	}
	// Pass mode 0 so existing WriteFile semantics (caller sets exact mode via
	// chmod/install atomically when needed) are preserved without extra execs.
	return sess.WriteBytes(ctx, data, guestPath, 0)
}

// SetLaunchUX attaches LaunchUX so guest services (workspace transfer, skills,
// warnings) report into the concise launch checklist.
func (h *SealedGuestHost) SetLaunchUX(u *LaunchUX) {
	if h == nil {
		return
	}
	h.Launch = u
	if u != nil {
		u.TimingKey = LaunchTimingKeyFor(h.cfg, msbImageForConfig(h.cfg, h.OpenCodeOverlay.MCPConnectors))
	}
}

// SetGatewayProjectSecrets injects the remote development-secrets value source
// and manifest block into the host secret-delivery services.
func (h *SealedGuestHost) SetGatewayProjectSecrets(source ProjectSecretValueSource, manifest *ProjectSecretsManifest) {
	if h == nil {
		return
	}
	h.ProjectSecretValues = source
	h.ProjectSecretsManifest = manifest
	h.ProjectSecretsDeclared = manifest.UsesRemoteSource()
}

// SetProjectSecretSourceOverride records an explicit secret-source override
// (for example CODEBOX_SECRET_SOURCE=local).
func (h *SealedGuestHost) SetProjectSecretSourceOverride(sourceID string) {
	if h == nil {
		return
	}
	h.ProjectSecretsSourceOverride = sourceID
	if sourceID == "local" {
		h.ProjectSecretsManifest = nil
		h.ProjectSecretValues = nil
		h.ProjectSecretsDeclared = false
	}
}

// NoteWorkspaceHygiene emits host-checkout hygiene advice on non-terminal
// launches (never blocking; the sealed transfer filter is the enforceable
// boundary).
func (h *SealedGuestHost) NoteWorkspaceHygiene(ctx context.Context) {
	if h == nil || (h.Launch != nil && h.Launch.Terminal) {
		return
	}
	warnWorkspaceHygiene(ctx, h.cfg.WorkspaceDir)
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
func (h *SealedGuestHost) ResolveProxyBindings(ctx context.Context) (bindings []plugins.ResolvedSecretBinding, credGen string, transientErr error, fatalErr error) {
	if h == nil {
		return nil, "", nil, errors.New("sandbox host bridge is not initialized")
	}
	raw, err := h.resolveBindings(ctx)
	if err != nil {
		if isTransientCredentialFailure(err) {
			h.warn(
				"credentials unavailable: keeping existing references; details: codebox doctor",
				"Warning: could not resolve credentials for %s (%v); recorded secret references are preserved. Store the credential and restart to bind it.",
				h.InstanceName(), err,
			)
			return nil, "", err, nil
		}
		return nil, "", nil, fmt.Errorf("could not start %s: %w", h.InstanceName(), err)
	}
	if err := h.validateStoredGitHubOrigin(raw); err != nil {
		return nil, "", nil, err
	}
	h.mu.Lock()
	h.resolvedLegacy = raw
	h.resolvedBindings = true
	h.mu.Unlock()
	credGen = storeGenerationOf(DefaultFS, h.stateDirOrDefault(), raw)
	return toPluginResolvedBindings(raw), credGen, nil, nil
}

// ResolvePlaintextProviderBindings resolves only provider API key bindings for
// a SecretTransportPlaintext runtime (such as agent-vm), never optional proxy
// bindings or project secrets.
func (h *SealedGuestHost) ResolvePlaintextProviderBindings(ctx context.Context) ([]plugins.ResolvedSecretBinding, string, error) {
	if h == nil {
		return nil, "", errors.New("sandbox host bridge is not initialized")
	}
	read := h.credentialRead
	if read == nil {
		read = readStoredWith
	}
	registered := msbSecretBindingsFor(h.cfg.Providers)
	if err := validateSecretBindings(registered); err != nil {
		return nil, "", err
	}
	var raw []resolvedBinding
	for _, b := range registered {
		if !b.Provider {
			continue
		}
		provider, ok := providerForBinding(b, h.cfg.Providers)
		if !ok {
			return nil, "", fmt.Errorf("provider binding not found for %s", b.GuestEnv)
		}
		if provider.NoKey {
			continue
		}
		v, src, store, entry, err := resolveProviderWith(read, ctx, h.cfg, provider, h.CredentialStore)
		if err != nil {
			return nil, "", err
		}
		raw = append(raw, resolvedBinding{msbSecretBinding: b, source: src, value: v, store: store, entry: entry})
	}
	credGen := storeGenerationOf(DefaultFS, h.stateDirOrDefault(), raw)
	return toPluginResolvedBindings(raw), credGen, nil
}

// ResolveRecoveryBindings resolves the exact host transport variables required
// to boot a stopped sandbox for sealed-workspace recovery without mutating its
// configuration.
func (h *SealedGuestHost) ResolveRecoveryBindings(ctx context.Context, refs []plugins.PersistedSecretRef) ([]plugins.ResolvedSecretBinding, error) {
	if h == nil {
		return nil, errors.New("sandbox host bridge is not initialized")
	}
	if len(refs) == 0 {
		raw, err := h.resolveBindings(ctx)
		if err != nil {
			return nil, err
		}
		return toPluginResolvedBindings(raw), nil
	}
	raw, err := h.resolvePersistedBindings(ctx, refs)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		raw, err = h.resolveBindings(ctx)
		if err != nil {
			return nil, err
		}
	}
	return toPluginResolvedBindings(raw), nil
}

// BeforeBackendLaunch reconciles pinned project skills inside an existing
// sandbox right before launching the backend server process so removed skills
// are never served.
func (h *SealedGuestHost) BeforeBackendLaunch(ctx context.Context, inst plugins.RuntimeInstance) error {
	h.BindInstance(inst)
	return h.installProjectSkills(ctx)
}

// BeforeRestart validates pinned project skills on a running sandbox before
// Restart stops it so an invalid skill selection never leaves a usable sandbox
// stopped.
func (h *SealedGuestHost) BeforeRestart(ctx context.Context, inst plugins.RuntimeInstance) error {
	h.BindInstance(inst)
	running, err := inst.IsRunning(ctx)
	if err != nil || !running {
		return err
	}
	_, _, err = h.preflightProjectSkills(ctx)
	return err
}

// AfterStart runs the post-boot sealed-workspace lifecycle over inst's
// GuestSession: GitHub publication-policy check, idempotent sealed-workspace
// provisioning, pinned project skills, managed guest dotenv secret files, and
// GitHub workspace remote configuration.
func (h *SealedGuestHost) AfterStart(ctx context.Context, inst plugins.RuntimeInstance, skillsReconciled bool) error {
	h.BindInstance(inst)
	if err := h.validateExistingGitHubPublicationPolicy(ctx); err != nil {
		return err
	}
	if err := h.ProvisionGuestWorkspace(ctx, SyncOptions{}); err != nil {
		return err
	}
	if !skillsReconciled {
		if err := h.installProjectSkills(ctx); err != nil {
			return err
		}
	}
	h.mu.RLock()
	raw := append([]resolvedBinding(nil), h.resolvedLegacy...)
	resolved := h.resolvedBindings
	h.mu.RUnlock()
	if resolved {
		if err := h.syncProjectSecretDelivery(ctx, raw); err != nil {
			return err
		}
		return h.configureGitHubWorkspace(ctx, raw)
	}
	return nil
}

// OnRecreateNeeded reconciles revoked managed guest dotenv files on an
// already-running sandbox before surfacing *plugin.ErrRecreateNeeded so a
// revoked secret file never lingers while the user decides whether to recreate.
func (h *SealedGuestHost) OnRecreateNeeded(ctx context.Context, inst plugins.RuntimeInstance) error {
	h.BindInstance(inst)
	h.mu.RLock()
	raw := append([]resolvedBinding(nil), h.resolvedLegacy...)
	resolved := h.resolvedBindings
	h.mu.RUnlock()
	if !resolved {
		return nil
	}
	running, err := inst.IsRunning(ctx)
	if err != nil || !running {
		return err
	}
	return h.syncProjectSecretDelivery(ctx, raw)
}

// ClearApplyRecord removes the workspace apply history after a destructive
// recreate replaces the sandbox's sealed workspace.
func (h *SealedGuestHost) ClearApplyRecord() error {
	if h == nil {
		return nil
	}
	err := os.Remove(ApplyRecordPath(h.stateDirOrDefault(), h.InstanceName()))
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("clear recovery history for %s: %w", h.InstanceName(), err)
	}
	return nil
}

// CheckGuestDNS verifies that the running guest can resolve the active remote
// inference host before attaching an agent TUI.
func (h *SealedGuestHost) CheckGuestDNS(ctx context.Context, inst plugins.RuntimeInstance) *GuestDNSDiagnostic {
	if h == nil {
		return nil
	}
	h.BindInstance(inst)
	return h.checkGuestDNS(ctx)
}

func (h *SealedGuestHost) PrepareApplyReview(ctx context.Context, sourceDir string, optIn map[string]bool) (ApplyReview, error) {
	return PrepareApplyReview(ctx, h, sourceDir, optIn)
}

func (h *SealedGuestHost) ApplySelectedChanges(ctx context.Context, sourceDir string, selected []GuestChange) (applied, conflicted []GuestChange, err error) {
	return ApplySelectedChanges(ctx, h, sourceDir, selected)
}

func (h *SealedGuestHost) UnrecoveredGuestChanges(ctx context.Context) ([]GuestChange, error) {
	return UnrecoveredGuestChanges(ctx, h)
}

func (h *SealedGuestHost) UnrecoveredGuestChangesForExit(ctx context.Context, status GuestBranchStatus) ([]GuestChange, error) {
	return UnrecoveredGuestChangesForExit(ctx, h, status)
}

func (h *SealedGuestHost) BackupGuestChangesForRecreate(ctx context.Context, sourceDir string, changes []GuestChange, targetPath string) (string, error) {
	return BackupGuestChangesForRecreate(ctx, h, sourceDir, changes, targetPath)
}

func (h *SealedGuestHost) resolveBindings(ctx context.Context) ([]resolvedBinding, error) {
	read := h.credentialRead
	if read == nil {
		read = readStoredWith
	}
	registered := msbSecretBindingsFor(h.cfg.Providers)
	if err := validateSecretBindings(registered); err != nil {
		return nil, err
	}
	var out []resolvedBinding
	for _, b := range registered {
		if b.Provider {
			provider, ok := providerForBinding(b, h.cfg.Providers)
			if !ok {
				return nil, fmt.Errorf("provider binding not found for %s", b.GuestEnv)
			}
			v, src, store, entry, err := resolveProviderWith(read, ctx, h.cfg, provider, h.CredentialStore)
			if err != nil {
				return nil, err
			}
			out = append(out, resolvedBinding{msbSecretBinding: b, source: src, value: v, store: store, entry: entry})
			continue
		}
		approvals, err := ReadBindingApprovals(DefaultFS, bindingApprovalsPath(h.stateDirOrDefault(), h.InstanceName()))
		if err != nil {
			h.warn("unreadable approvals: optional bindings skipped; details: codebox bindings list", "Warning: could not read binding approvals for %s (%v); skipping optional bindings", h.InstanceName(), err)
			continue
		}
		if !approvals.Approves(b.Kind) {
			continue
		}
		v, store, err := read(ctx, b.Kind, h.CredentialStore)
		if err != nil {
			if isNotFound(err) {
				h.warn("optional credential missing; details: codebox bindings list", "Warning: binding %s is approved for %s but no %q credential is stored; skipping it (codebox auth add %s)",
					b.Kind, h.InstanceName(), b.Kind, b.Kind)
				continue
			}
			return nil, fmt.Errorf("could not read approved credential %s for %s: %w", b.Kind, h.InstanceName(), err)
		}
		out = append(out, resolvedBinding{msbSecretBinding: b, source: bindingSourceStore, value: v, store: store, entry: string(b.Kind)})
	}
	project, err := h.resolveProjectSecretBindings(ctx)
	if err != nil {
		return nil, err
	}
	out = append(out, project...)
	return out, nil
}

func (h *SealedGuestHost) resolveProjectSecretBindings(ctx context.Context) ([]resolvedBinding, error) {
	record, err := h.projectSecretDeliveries(ctx)
	if err != nil {
		return nil, err
	}
	if len(record.deliveries) == 0 {
		for _, undelivered := range record.undelivered {
			h.warn("imported secrets not delivered without approval; details: codebox secrets bindings list", "Note: imported project secret %s is not approved for sandbox delivery; run 'codebox secrets bindings approve' to expose it.", undelivered)
		}
		return nil, nil
	}
	store, err := h.projectSecretStore()
	if err != nil {
		return nil, err
	}
	values, err := h.resolveProjectSecretValueSet(ctx, store, record.deliveries)
	if err != nil {
		return nil, err
	}
	h.currentProjectSecretValues = &values
	var out []resolvedBinding
	seen := map[string]bool{}
	for _, d := range record.deliveries {
		if d.GuestReadable() {
			continue
		}
		if seen[d.GuestEnv] {
			return nil, fmt.Errorf("two project secret bindings share sandbox variable %s", d.GuestEnv)
		}
		seen[d.GuestEnv] = true
		resolved, err := values.get(ProjectSecretIdentity{Profile: d.Profile, Component: d.Component, Name: d.Name})
		if err != nil {
			return nil, fmt.Errorf("could not read approved project secret %s (%s): %w", d.Name, d.Component, err)
		}
		ref := d.Reference
		if resolved.Reference != "" {
			ref = resolved.Reference
		}
		source := resolved.Source
		if source == "" {
			source = store.Kind()
		}
		out = append(out, resolvedBinding{
			msbSecretBinding: msbSecretBinding{
				Kind:        CredentialKind(d.GuestEnv),
				GuestEnv:    d.GuestEnv,
				Placeholder: d.Marker,
				HostEnv:     msbProjectSecretHostEnvPrefix + d.GuestEnv,
				AllowHosts:  append([]string(nil), d.Destinations...),
				Optional:    false,
				Project: &ProjectBindingRef{
					Profile: d.Profile, Component: d.Component, Name: d.Name, Reference: ref,
				},
			},
			source: bindingSourceStore,
			value:  resolved.Value,
			store:  source,
			entry:  ref,
		})
	}
	return out, nil
}

func (h *SealedGuestHost) syncProjectSecretDelivery(ctx context.Context, bindings []resolvedBinding) error {
	store, err := h.projectSecretInventoryStore()
	if err != nil {
		if h.cfg.WorkspaceDir == "" && len(h.projectSecretDeliveriesOf(bindings)) == 0 {
			return nil
		}
		return err
	}
	applied, err := ReadProjectSecretApplied(DefaultFS, h.stateDirOrDefault(), store.Namespace())
	if err != nil {
		return err
	}
	record, err := h.projectSecretDeliveries(ctx)
	if err != nil {
		return err
	}
	var reusedValues *resolvedSecretSet
	if h.currentProjectSecretValues != nil {
		reusedValues = h.currentProjectSecretValues
		h.currentProjectSecretValues = nil
	}
	deliveries, err := h.projectSecretFileDeliveriesWithValues(ctx, store, record.deliveries, reusedValues)
	if err != nil {
		return err
	}
	desiredEnvs := projectBindingGuestEnvs(bindings)
	if len(deliveries) == 0 && len(applied.Envs) == 0 && len(applied.Files) == 0 {
		return nil
	}
	managed, err := h.syncGuestSecretFiles(ctx, deliveries, applied.Files)
	if err != nil {
		return err
	}
	if err := WriteProjectSecretApplied(DefaultFS, h.stateDirOrDefault(), store.Namespace(), ProjectSecretApplied{Envs: desiredEnvs, Files: managed}); err != nil {
		_, _ = h.syncGuestSecretFiles(ctx, nil, managed)
		return fmt.Errorf("record applied project secrets inventory: %w", err)
	}
	if len(managed) > 0 {
		h.say("Published %s into the sandbox workspace.", pluralEnglish(len(managed), "managed project secret file", "managed project secret files"))
	}
	return nil
}

func (h *SealedGuestHost) projectSecretFileDeliveries(ctx context.Context, store *ProjectSecretStore, approved []ProjectSecretDelivery) ([]ProjectSecretDelivery, error) {
	return h.projectSecretFileDeliveriesWithValues(ctx, store, approved, nil)
}

func (h *SealedGuestHost) projectSecretFileDeliveriesWithValues(ctx context.Context, store *ProjectSecretStore, approved []ProjectSecretDelivery, reused *resolvedSecretSet) ([]ProjectSecretDelivery, error) {
	needValues := false
	for _, d := range approved {
		if d.GuestReadable() {
			needValues = true
			break
		}
	}
	values := resolvedSecretSet{values: map[ProjectSecretIdentity]ProjectSecretValue{}}
	switch {
	case reused != nil:
		values = *reused
	case needValues:
		resolved, err := h.resolveProjectSecretValueSet(ctx, store, approved)
		if err != nil {
			return nil, err
		}
		values = resolved
	}
	out := make([]ProjectSecretDelivery, 0, len(approved))
	guestReadable := 0
	for _, d := range approved {
		if d.GuestReadable() {
			resolved, err := values.get(ProjectSecretIdentity{Profile: d.Profile, Component: d.Component, Name: d.Name})
			if err != nil {
				return nil, fmt.Errorf("could not read sandbox-readable project secret %s (%s): %w", d.Name, d.Component, err)
			}
			value := resolved.Value
			d.Value = &value
			guestReadable++
		}
		out = append(out, d)
	}
	if guestReadable > 0 {
		h.warn(fmt.Sprintf("%d agent-readable secret(s) preserved in snapshots; details: codebox secrets bindings list", guestReadable), "Warning: %d project secret(s) are delivered in plaintext inside %s. "+
			"Anything running in this sandbox, including the agent, can read them; they remain readable as long as the sandbox keeps them, "+
			"and a snapshot taken now captures them. Run 'codebox secrets bindings list' to review them.",
			guestReadable, h.InstanceName())
	}
	return out, nil
}

func (h *SealedGuestHost) projectSecretDeliveriesOf(bindings []resolvedBinding) []ProjectSecretDelivery {
	var deliveries []ProjectSecretDelivery
	for _, b := range bindings {
		if b.Project == nil {
			continue
		}
		deliveries = append(deliveries, ProjectSecretDelivery{
			ProjectSecretBinding: ProjectSecretBinding{
				Profile: b.Project.Profile, Component: b.Project.Component, Name: b.Project.Name,
				GuestEnv: b.GuestEnv, Destinations: append([]string(nil), b.AllowHosts...),
			},
			Reference: b.Project.Reference,
			Marker:    b.Placeholder,
		})
	}
	return deliveries
}

func (h *SealedGuestHost) resolvePersistedBindings(ctx context.Context, refs []persistedSecretRef) ([]resolvedBinding, error) {
	read := h.credentialRead
	if read == nil {
		read = readStoredWith
	}
	hasProjectRef := false
	for _, ref := range refs {
		if strings.HasPrefix(ref.HostEnv, msbProjectSecretHostEnvPrefix) {
			hasProjectRef = true
			break
		}
	}
	compatibleDeliveries := make([]ProjectSecretDelivery, 0, len(refs))
	if hasProjectRef {
		record, err := h.projectSecretDeliveries(ctx)
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if !strings.HasPrefix(ref.HostEnv, msbProjectSecretHostEnvPrefix) {
				continue
			}
			for i := range record.deliveries {
				d := &record.deliveries[i]
				if d.GuestReadable() || msbProjectSecretHostEnvPrefix+d.GuestEnv != ref.HostEnv {
					continue
				}
				if validatePersistedProjectSecretCompatibility(ref, d) == nil {
					compatibleDeliveries = append(compatibleDeliveries, *d)
				}
				break
			}
		}
	}
	projectValues := resolvedSecretSet{values: map[ProjectSecretIdentity]ProjectSecretValue{}}
	projectValuesResolved := false
	resolveProjectValues := func() (resolvedSecretSet, error) {
		if projectValuesResolved {
			return projectValues, nil
		}
		store, err := h.projectSecretStore()
		if err != nil {
			return resolvedSecretSet{}, err
		}
		projectValues, err = h.resolveProjectSecretValueSet(ctx, store, compatibleDeliveries)
		if err != nil {
			return resolvedSecretSet{}, err
		}
		projectValuesResolved = true
		return projectValues, nil
	}
	out := make([]resolvedBinding, 0, len(refs))
	for _, ref := range refs {
		hostEnv := ref.HostEnv
		if strings.HasPrefix(hostEnv, msbProjectSecretHostEnvPrefix) {
			b, ok, err := h.resolvePersistedProjectBinding(ctx, ref, resolveProjectValues)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, b)
			}
			continue
		}
		b, ok := bindingForHostEnv(hostEnv)
		if !ok {
			h.warn("unknown persisted secret reference; inert value used for startup", "Warning: %s recorded an unrecognized host secret reference %q; starting with an inert value to allow recovery", h.InstanceName(), hostEnv)
			out = append(out, resolvedBinding{
				msbSecretBinding: msbSecretBinding{HostEnv: hostEnv, Optional: true},
				source:           bindingSourceInert,
				value:            msbSecretBootstrapValue,
			})
			continue
		}
		if b.Provider {
			if err := validatePersistedProviderCompatibility(ref, b, h.cfg.Providers); err != nil {
				return nil, fmt.Errorf("could not recover %s: %w: persisted %s registration %q no longer matches the configured provider; recreate the sandbox to apply the new provider endpoint", h.InstanceName(), err, b.Kind, hostEnv)
			}
			provider, ok := providerForBinding(b, h.cfg.Providers)
			if !ok {
				provider = InferenceProvider{ID: b.ProviderID, Kind: ProviderKind(b.Kind), CredentialKind: b.Kind, APIKeyEnv: b.GuestEnv}
				if len(ref.AllowedHosts) == 1 {
					provider.Host = ref.AllowedHosts[0]
				}
				if applied, readErr := readStoredInstanceMetadata(DefaultFS, h.stateDirOrDefault(), h.InstanceName()); readErr == nil && applied != nil {
					entry := persistedEntryForBinding(applied.BoundCredentials, b.bindingID())
					if entry == "" && b.bindingID() == b.Kind {
						entry = persistedEntryForBinding(applied.BoundCredentials, b.Kind)
					}
					if entry != "" && entry != string(b.Kind) {
						provider.CredentialRef = entry
					}
				}
			}
			v, src, store, entry, err := resolveProviderWith(read, ctx, h.cfg, provider, h.CredentialStore)
			if err != nil {
				return nil, fmt.Errorf("could not resolve persisted %s credential for %s: %w (store one with 'codebox auth add %s', or recreate the sandbox)", b.Kind, h.InstanceName(), err, b.Kind)
			}
			out = append(out, resolvedBinding{msbSecretBinding: b, source: src, value: v, store: store, entry: entry})
			continue
		}
		v, store, err := read(ctx, b.Kind, h.CredentialStore)
		if err != nil {
			if isNotFound(err) {
				h.warn("optional credential missing; inert value used for startup; details: codebox bindings list", "Warning: persisted %s binding on %s has no %q credential stored; starting with an inert value to allow recovery (run 'codebox auth add %s' to restore it)", b.Kind, h.InstanceName(), b.Kind, b.Kind)
			} else {
				h.warn("optional credential unreadable; inert value used for startup", "Warning: could not read persisted %s binding on %s (%v); starting with an inert value to allow recovery", b.Kind, h.InstanceName(), err)
			}
			out = append(out, resolvedBinding{
				msbSecretBinding: b,
				source:           bindingSourceInert,
				value:            msbSecretBootstrapValue,
				entry:            string(b.Kind),
			})
			continue
		}
		out = append(out, resolvedBinding{msbSecretBinding: b, source: bindingSourceStore, value: v, store: store, entry: string(b.Kind)})
	}
	return out, nil
}

func (h *SealedGuestHost) resolvePersistedProjectBinding(ctx context.Context, ref persistedSecretRef, resolveValues func() (resolvedSecretSet, error)) (resolvedBinding, bool, error) {
	hostEnv := ref.HostEnv
	record, err := h.projectSecretDeliveries(ctx)
	if err != nil {
		return resolvedBinding{}, false, err
	}
	var delivery *ProjectSecretDelivery
	for i := range record.deliveries {
		d := &record.deliveries[i]
		if d.GuestReadable() {
			continue
		}
		if msbProjectSecretHostEnvPrefix+d.GuestEnv == hostEnv {
			delivery = d
			break
		}
	}
	if delivery == nil {
		h.warn("persisted project secret reference without approval; inert value used for startup", "Warning: %s recorded a project secret reference %q whose approval no longer exists; starting with an inert value to allow recovery", h.InstanceName(), hostEnv)
		return resolvedBinding{
			msbSecretBinding: msbSecretBinding{HostEnv: hostEnv, Optional: true},
			source:           bindingSourceInert,
			value:            msbSecretBootstrapValue,
		}, true, nil
	}
	if err := validatePersistedProjectSecretCompatibility(ref, delivery); err != nil {
		return resolvedBinding{}, false, fmt.Errorf("could not recover %s: %w: persisted project secret registration %q is incompatible with the current approval for %s/%s/%s; recreate the sandbox to apply the updated secret metadata", h.InstanceName(), err, hostEnv, delivery.Profile, delivery.Component, delivery.Name)
	}
	values, err := resolveValues()
	if err != nil {
		return resolvedBinding{}, false, err
	}
	resolved, err := values.get(ProjectSecretIdentity{Profile: delivery.Profile, Component: delivery.Component, Name: delivery.Name})
	if err != nil {
		return resolvedBinding{}, false, fmt.Errorf("could not read approved project secret %s (%s): %w", delivery.Name, delivery.Component, err)
	}
	refValue := delivery.Reference
	if resolved.Reference != "" {
		refValue = resolved.Reference
	}
	source := resolved.Source
	if source == "" {
		source = "store"
	}
	return resolvedBinding{
		msbSecretBinding: msbSecretBinding{
			Kind:        CredentialKind(delivery.GuestEnv),
			GuestEnv:    delivery.GuestEnv,
			Placeholder: delivery.Marker,
			HostEnv:     hostEnv,
			AllowHosts:  append([]string(nil), delivery.Destinations...),
			Optional:    false,
			Project: &ProjectBindingRef{
				Profile: delivery.Profile, Component: delivery.Component, Name: delivery.Name, Reference: refValue,
			},
		},
		source: bindingSourceStore,
		value:  resolved.Value,
		store:  source,
		entry:  refValue,
	}, true, nil
}

func validatePersistedProjectSecretCompatibility(ref persistedSecretRef, delivery *ProjectSecretDelivery) error {
	if len(ref.AllowedHosts) == 0 {
		return errors.New("persisted registration has no allowed destination hosts; compatibility cannot be proven")
	}
	if ref.Placeholder == nil {
		return errors.New("persisted registration has no placeholder; compatibility cannot be proven")
	}
	if !stringSetIsSubset(ref.AllowedHosts, delivery.Destinations) {
		return errors.New("not all persisted destinations are still approved: recovery will not re-authorize destinations removed from approval")
	}
	if *ref.Placeholder != delivery.Marker {
		return errors.New("persisted placeholder no longer matches the current approval marker")
	}
	return nil
}

func stringSetIsSubset(subset, set []string) bool {
	have := make(map[string]struct{}, len(set))
	for _, s := range set {
		have[s] = struct{}{}
	}
	for _, s := range subset {
		if _, ok := have[s]; !ok {
			return false
		}
	}
	return true
}

func validatePersistedProviderCompatibility(ref persistedSecretRef, b msbSecretBinding, configured []InferenceProvider) error {
	if len(ref.AllowedHosts) == 0 {
		return nil
	}
	provider, ok := providerForBinding(b, configured)
	if !ok {
		return nil
	}
	if !stringSetIsSubset([]string{provider.Host}, ref.AllowedHosts) {
		return fmt.Errorf("persisted destinations %v no longer include configured provider host %s", ref.AllowedHosts, provider.Host)
	}
	return nil
}

func providerForBinding(b msbSecretBinding, configured []InferenceProvider) (InferenceProvider, bool) {
	providers := configured
	if len(providers) == 0 {
		resolved, err := ResolveProviders(nil)
		if err != nil {
			return InferenceProvider{}, false
		}
		providers = resolved
	}
	if b.ProviderID != "" {
		for _, p := range providers {
			if p.InstanceID() == b.ProviderID {
				return p, true
			}
		}
	}
	if b.GuestEnv != "" {
		for _, p := range providers {
			if p.APIKeyEnv == b.GuestEnv {
				return p, true
			}
		}
	}
	if b.ProviderID == "" && (b.GuestEnv == "" || b.GuestEnv == OpenAICompatibleAPIKeyEnv || b.GuestEnv == MistralAPIKeyEnv) {
		return providerForKind(b.Kind, providers)
	}
	return InferenceProvider{}, false
}

func providerForKind(kind CredentialKind, configured []InferenceProvider) (InferenceProvider, bool) {
	providers := configured
	if len(providers) == 0 {
		resolved, err := ResolveProviders(nil)
		if err != nil {
			return InferenceProvider{}, false
		}
		providers = resolved
	}
	for _, p := range providers {
		if p.CredentialKind == kind {
			return p, true
		}
	}
	return InferenceProvider{}, false
}

func toPluginResolvedBindings(raw []resolvedBinding) []plugins.ResolvedSecretBinding {
	if len(raw) == 0 {
		return nil
	}
	out := make([]plugins.ResolvedSecretBinding, 0, len(raw))
	for _, b := range raw {
		out = append(out, plugins.ResolvedSecretBinding{
			Binding: plugins.SecretBinding{
				Kind:                plugins.CredentialKind(b.Kind),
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
