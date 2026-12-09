package microsandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/internal/rtutil"
)

// ReconcileOp is one classified step of a non-destructive reconciliation plan.
type ReconcileOp string

const (
	OpNoOp               ReconcileOp = "noop"
	OpCreate             ReconcileOp = "create"
	OpRefreshCredentials ReconcileOp = "refresh-credentials"
	OpStartVM            ReconcileOp = "start-vm"
	OpRestartBackend     ReconcileOp = "restart-backend"
	OpRestartVM          ReconcileOp = "restart-vm"
	OpRecreate           ReconcileOp = "recreate"
)

// ReconcilePlan is the pure output of PlanReconcile.
type ReconcilePlan struct {
	Ops    []ReconcileOp
	Reason string
}

// IsNoOp reports whether the plan makes zero mutations.
func (p ReconcilePlan) IsNoOp() bool {
	return len(p.Ops) == 0 || (len(p.Ops) == 1 && p.Ops[0] == OpNoOp)
}

// NeedsRecreate reports whether the plan refuses in-place application because
// a creation-fixed attribute changed.
func (p ReconcilePlan) NeedsRecreate() bool {
	for _, op := range p.Ops {
		if op == OpRecreate {
			return true
		}
	}
	return false
}

// CreatesInstance reports whether the plan creates a brand-new sandbox.
func (p ReconcilePlan) CreatesInstance() bool {
	for _, op := range p.Ops {
		if op == OpCreate {
			return true
		}
	}
	return false
}

// DesiredState captures the non-secret desired state for one Microsandbox
// instance. Secret values are strictly excluded.
type DesiredState struct {
	Instance                   string
	AgentID                    string
	Isolation                  plugin.Isolation
	Image                      string
	GuestProfile               string
	CPUs                       int
	MemoryMB                   int
	PortsConfigured            bool
	Ports                      []plugin.PortMapping
	LocalModelPort             int
	LocalModelPorts            []int
	DNSNameservers             []string
	NetworkMode                plugin.NetworkMode
	NetworkAllowedDestinations []string
	AgentConfigDigest          string
	GitHubOrigin               string
	CredentialRev              string
	CredentialGeneration       string
	BackendUsername            string
	BoundCredentials           []string
	BoundRecords               []rtutil.BoundCredentialRecord
	AppliedGuestEnvs           []string
}

// ConfigRevision hashes strictly non-secret configuration fields to detect
// in-place drift without ever persisting secret values.
func (d DesiredState) ConfigRevision() string {
	h := sha256.New()
	parts := []string{
		"cb-plugin-msb-v1",
		d.Instance,
		d.AgentID,
		string(d.Isolation),
		d.Image,
		d.BackendUsername,
		"agent:" + d.AgentConfigDigest,
		"rev:" + d.CredentialRev,
		"gen:" + d.CredentialGeneration,
	}
	if d.GitHubOrigin != "" {
		parts = append(parts, "github:"+d.GitHubOrigin)
	}
	for _, part := range parts {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (d DesiredState) toState() rtutil.InstanceState {
	localPorts := effectiveLocalModelPorts(d.LocalModelPort, d.LocalModelPorts)
	firstPort := 0
	if len(localPorts) > 0 {
		firstPort = localPorts[0]
	}
	return rtutil.InstanceState{
		SchemaVersion:              rtutil.InstanceStateSchemaVersion,
		Instance:                   d.Instance,
		RuntimeID:                  PluginID,
		AgentID:                    d.AgentID,
		Isolation:                  string(d.Isolation),
		Image:                      d.Image,
		GuestProfile:               d.GuestProfile,
		CPUs:                       d.CPUs,
		MemoryMB:                   d.MemoryMB,
		PortsConfigured:            d.PortsConfigured,
		Ports:                      append([]plugin.PortMapping(nil), d.Ports...),
		LocalModelPort:             firstPort,
		LocalModelPorts:            localPorts,
		DNSNameservers:             normalizeDNSNameservers(d.DNSNameservers),
		NetworkMode:                string(d.NetworkMode),
		NetworkAllowedDestinations: append([]string(nil), d.NetworkAllowedDestinations...),
		ConfigRevision:             d.ConfigRevision(),
		GitHubOrigin:               d.GitHubOrigin,
		CredentialRev:              d.CredentialRev,
		CredentialGen:              rtutil.CredentialGenJSON(d.CredentialGeneration),
		BoundCredentials:           append([]string(nil), d.BoundCredentials...),
		BoundRecords:               append([]rtutil.BoundCredentialRecord(nil), d.BoundRecords...),
		AppliedGuestEnvs:           append([]string(nil), d.AppliedGuestEnvs...),
	}
}

// ReconcileFacts captures runtime observations passed to pure PlanReconcile.
type ReconcileFacts struct {
	Exists               bool
	Running              bool
	Healthy              bool
	CreationFixedChanged bool
	CreationFixedReasons []string
	CredentialChanged    bool
}

// PlanReconcile classifies desired changes into typed operations purely from
// applied state, desired state, and runtime facts.
func PlanReconcile(applied *rtutil.InstanceState, desired DesiredState, facts ReconcileFacts) ReconcilePlan {
	if !facts.Exists {
		return ReconcilePlan{Ops: []ReconcileOp{OpCreate}, Reason: "l'instance n'existe pas"}
	}
	if facts.CreationFixedChanged {
		return ReconcilePlan{
			Ops:    []ReconcileOp{OpRecreate},
			Reason: formatCreationFixedReasons(facts.CreationFixedReasons),
		}
	}
	if applied == nil {
		if facts.Running {
			return ReconcilePlan{Ops: []ReconcileOp{OpRefreshCredentials, OpRestartVM}, Reason: "l'instance est antérieure au suivi d'état ; actualisation"}
		}
		return ReconcilePlan{Ops: []ReconcileOp{OpRefreshCredentials, OpStartVM}, Reason: "l'instance est antérieure au suivi d'état ; actualisation pour le prochain démarrage"}
	}
	revChanged := applied.ConfigRevision != desired.ConfigRevision()
	if revChanged || facts.CredentialChanged {
		if facts.Running {
			return ReconcilePlan{
				Ops:    []ReconcileOp{OpRefreshCredentials, OpRestartVM},
				Reason: "la configuration a changé ; redémarrage non destructif de la sandbox pour l'appliquer",
			}
		}
		return ReconcilePlan{
			Ops:    []ReconcileOp{OpRefreshCredentials, OpStartVM},
			Reason: "la configuration a changé ; actualisation pour le prochain démarrage",
		}
	}
	switch {
	case facts.Running && facts.Healthy:
		return ReconcilePlan{Ops: []ReconcileOp{OpNoOp}, Reason: "état souhaité déjà appliqué"}
	case facts.Running:
		return ReconcilePlan{Ops: []ReconcileOp{OpRestartBackend}, Reason: "la sandbox est démarrée mais le backend ne répond pas"}
	default:
		return ReconcilePlan{Ops: []ReconcileOp{OpStartVM}, Reason: "l'instance est arrêtée"}
	}
}

func formatCreationFixedReasons(reasons []string) string {
	if len(reasons) == 0 {
		return "un attribut fixé à la création a changé (isolation, image, agent, taille, ports ou politique réseau)"
	}
	if len(reasons) == 1 {
		return reasons[0] + " (élément fixé à la création)"
	}
	return strings.Join(reasons, " ; ") + " (éléments fixés à la création)"
}

func creationFixedReasons(applied *rtutil.InstanceState, desired DesiredState) []string {
	if applied == nil {
		if desired.PortsConfigured {
			return []string{"les ports publiés Microsandbox ont été configurés sur une instance antérieure au suivi d'état"}
		}
		return nil
	}
	var reasons []string
	if applied.Isolation != "" && applied.Isolation != string(desired.Isolation) {
		reasons = append(reasons, fmt.Sprintf("niveau d'isolation modifié (%s -> %s)", applied.Isolation, desired.Isolation))
	}
	if applied.Image != "" && applied.Image != desired.Image {
		reasons = append(reasons, "image invitée modifiée")
	}
	if prevAgent := applied.EffectiveAgentID(); prevAgent != "" && desired.AgentID != "" && prevAgent != desired.AgentID {
		reasons = append(reasons, fmt.Sprintf("agent modifié (%s -> %s)", prevAgent, desired.AgentID))
	}
	if applied.GuestProfile != "" && desired.GuestProfile != "" && applied.GuestProfile != desired.GuestProfile {
		reasons = append(reasons, "script de préparation invité modifié")
	}
	if applied.CPUs != 0 && applied.CPUs != desired.CPUs {
		reasons = append(reasons, fmt.Sprintf("CPU modifiés (%d -> %d)", applied.CPUs, desired.CPUs))
	}
	if applied.MemoryMB != 0 && applied.MemoryMB != desired.MemoryMB {
		reasons = append(reasons, fmt.Sprintf("mémoire modifiée (%d Mio -> %d Mio)", applied.MemoryMB, desired.MemoryMB))
	}
	if rtutil.PortMappingsChanged(applied.PortsConfigured, applied.Ports, desired.Ports, desired.PortsConfigured) {
		reasons = append(reasons, "ports publiés modifiés")
	}
	appliedLocalPorts := effectiveLocalModelPorts(applied.LocalModelPort, applied.LocalModelPorts)
	desiredLocalPorts := effectiveLocalModelPorts(desired.LocalModelPort, desired.LocalModelPorts)
	if !intSlicesEqual(appliedLocalPorts, desiredLocalPorts) {
		if len(appliedLocalPorts) <= 1 && len(desiredLocalPorts) <= 1 {
			var oldPort, newPort int
			if len(appliedLocalPorts) == 1 {
				oldPort = appliedLocalPorts[0]
			}
			if len(desiredLocalPorts) == 1 {
				newPort = desiredLocalPorts[0]
			}
			reasons = append(reasons, fmt.Sprintf("port du serveur de modèles local modifié (%d -> %d)", oldPort, newPort))
		} else {
			reasons = append(reasons, fmt.Sprintf("ports des serveurs de modèles locaux modifiés (%s -> %s)", formatPortList(appliedLocalPorts), formatPortList(desiredLocalPorts)))
		}
	}
	if !stringSlicesEqual(normalizeDNSNameservers(applied.DNSNameservers), normalizeDNSNameservers(desired.DNSNameservers)) {
		reasons = append(reasons, "serveurs DNS modifiés")
	}
	if applied.NetworkMode != "" && applied.NetworkMode != string(desired.NetworkMode) {
		reasons = append(reasons, fmt.Sprintf("mode réseau modifié (%s -> %s)", applied.NetworkMode, desired.NetworkMode))
	}
	if applied.NetworkMode != "" && desired.NetworkMode != plugin.NetworkModeOpen && HasAddedDestinations(applied.NetworkAllowedDestinations, desired.NetworkAllowedDestinations) {
		reasons = append(reasons, "nouvelles destinations réseau sortantes ajoutées")
	}
	return reasons
}

func opsToJournal(ops []ReconcileOp) []string {
	out := make([]string, len(ops))
	for i, op := range ops {
		out[i] = string(op)
	}
	return out
}

func journalToOps(entries []string) []ReconcileOp {
	out := make([]ReconcileOp, len(entries))
	for i, s := range entries {
		out[i] = ReconcileOp(s)
	}
	return out
}

func joinOps(ops []ReconcileOp) string {
	parts := opsToJournal(ops)
	return strings.Join(parts, ", ")
}

func hasOp(ops []ReconcileOp, target ReconcileOp) bool {
	for _, op := range ops {
		if op == target {
			return true
		}
	}
	return false
}

func hasResolvedGitHubBinding(bindings []plugin.ResolvedSecretBinding) bool {
	for _, b := range bindings {
		if b.Binding.Kind == plugin.CredentialKind("github") || b.Binding.GuestEnv == "GITHUB_TOKEN" {
			return true
		}
	}
	return false
}

func (i *Instance) desiredState(applied *rtutil.InstanceState) DesiredState {
	image := i.effectiveImage()
	bindings := SecretBindingSpecs(i.spec.ResolvedBindings)
	netMode := i.effectiveNetworkMode()
	var netAllowed []string
	if netMode != plugin.NetworkModeOpen {
		netAllowed = AllowedDestinationKeys(StrictAllowedDestinations(image, i.spec.AllowedEgressDestinations, bindings))
		if i.spec.BindingsUnresolvedError != nil && applied != nil && applied.NetworkMode == string(netMode) && len(applied.NetworkAllowedDestinations) > 0 {
			netAllowed = append([]string(nil), applied.NetworkAllowedDestinations...)
		}
	}
	records, legacy := rtutil.BoundRecordsFromResolved(i.spec.ResolvedBindings)
	if len(legacy) == 0 && len(i.spec.BoundCredentialEntries) > 0 {
		legacy = append([]string(nil), i.spec.BoundCredentialEntries...)
	}
	localPorts := i.effectiveLocalModelPorts()
	firstLocalPort := 0
	if len(localPorts) > 0 {
		firstLocalPort = localPorts[0]
	}
	scriptHash := sha256.Sum256([]byte(i.composeStartScript()))
	var githubOrigin string
	if i.spec.BindingsUnresolvedError == nil {
		if hasResolvedGitHubBinding(i.spec.ResolvedBindings) {
			githubOrigin = strings.TrimSpace(i.spec.GitHubOrigin)
		} else if applied != nil {
			// Revoking the GitHub binding removes its proxy credential, not the
			// recorded origin: reapproval for another repository must still
			// trip the origin-change guard before guest mutations.
			githubOrigin = applied.GitHubOrigin
		}
	} else if applied != nil {
		githubOrigin = applied.GitHubOrigin
	}
	d := DesiredState{
		Instance:                   i.spec.InstanceName,
		AgentID:                    i.spec.AgentID,
		Isolation:                  i.spec.Isolation,
		Image:                      image,
		GuestProfile:               "script:" + hex.EncodeToString(scriptHash[:16]),
		CPUs:                       i.cfg.CPUs,
		MemoryMB:                   i.cfg.MemoryMB,
		PortsConfigured:            i.portsConfigured(),
		Ports:                      i.effectivePorts(),
		LocalModelPort:             firstLocalPort,
		LocalModelPorts:            localPorts,
		DNSNameservers:             normalizeDNSNameservers(i.cfg.DNSNameservers),
		NetworkMode:                netMode,
		NetworkAllowedDestinations: netAllowed,
		AgentConfigDigest:          i.spec.AgentSpec.ConfigDigest,
		GitHubOrigin:               githubOrigin,
		CredentialRev:              i.effectiveCredentialRevision(),
		CredentialGeneration:       i.spec.CredentialGeneration,
		BackendUsername:            i.spec.BackendUsername,
		BoundCredentials:           legacy,
		BoundRecords:               records,
		AppliedGuestEnvs:           rtutil.AppliedGuestEnvsFromResolved(i.spec.ResolvedBindings),
	}
	if i.spec.BindingsUnresolvedError != nil {
		// Preserve persisted credential provenance when a transient store fault
		// occurred so Reconcile never treats unresolved credentials as an empty
		// desired set or wipes live secret registrations.
		if applied != nil {
			d.CredentialRev = applied.CredentialRev
			d.CredentialGeneration = string(applied.CredentialGen)
			d.BoundCredentials = append([]string(nil), applied.BoundCredentials...)
			d.BoundRecords = append([]rtutil.BoundCredentialRecord(nil), applied.BoundRecords...)
			d.AppliedGuestEnvs = append([]string(nil), applied.AppliedGuestEnvs...)
		} else {
			d.BoundCredentials = []string{rtutil.PendingBoundEntry}
		}
	}
	return d
}

func (i *Instance) effectiveCredentialRevision() string {
	if strings.TrimSpace(i.spec.CredentialRevision) != "" {
		return i.spec.CredentialRevision
	}
	h := sha256.New()
	_, _ = h.Write([]byte("cb-bindings-v1\x00"))
	sorted := append([]plugin.ResolvedSecretBinding(nil), i.spec.ResolvedBindings...)
	sort.Slice(sorted, func(a, b int) bool {
		if sorted[a].Binding.GuestEnv != sorted[b].Binding.GuestEnv {
			return sorted[a].Binding.GuestEnv < sorted[b].Binding.GuestEnv
		}
		return sorted[a].Binding.Kind < sorted[b].Binding.Kind
	})
	for _, b := range sorted {
		hosts := append([]string(nil), b.Binding.AllowHosts...)
		sort.Strings(hosts)
		ph := append([]string(nil), b.Binding.AllowPlaceholderFor...)
		sort.Strings(ph)
		parts := append([]string{
			string(b.Binding.Kind), b.Source, b.Store, b.Reference, b.Binding.GuestEnv, b.Binding.Placeholder,
		}, hosts...)
		parts = append(parts, ph...)
		for _, p := range parts {
			_, _ = h.Write([]byte(p))
			_, _ = h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Reconcile applies desired state non-destructively via a journaled plan,
// resuming interrupted operations and refusing creation-fixed drift with
// *plugin.ErrRecreateNeeded instead of silently destroying guest state.
func (i *Instance) Reconcile(ctx context.Context) error {
	if err := i.plugin.client.EnsureInstalled(ctx); err != nil {
		return err
	}
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return i.reconcileLocked(ctx)
}

func (i *Instance) reconcileLocked(ctx context.Context) error {
	return i.reconcileLockedWithOptions(ctx, false)
}

func (i *Instance) reconcileLockedWithOptions(ctx context.Context, skipBeforeCreate bool) error {
	statePath := rtutil.RuntimeInstanceStatePath(i.spec.StateDir, PluginID, i.spec.InstanceName)
	applied, err := rtutil.ReadRuntimeInstanceState(i.spec.StateDir, PluginID, i.spec.InstanceName)
	if err != nil {
		return err
	}

	sb, exists, err := i.plugin.client.Lookup(ctx, i.spec.InstanceName)
	if err != nil {
		return err
	}
	if !exists {
		applied = nil
		if i.spec.BindingsUnresolvedError != nil {
			return i.spec.BindingsUnresolvedError
		}
	}

	desired := i.desiredState(applied)

	facts := ReconcileFacts{
		Exists:  exists,
		Running: exists && sb.Status == "running",
	}
	if exists {
		if err := i.requireSealedWorkspace(ctx); err != nil {
			return err
		}
		if err := i.rejectLegacyRawKey(ctx); err != nil {
			return err
		}
		reasons := creationFixedReasons(applied, desired)
		if len(reasons) == 0 {
			reasons = append(reasons, i.persistedRuntimeMismatchReasons(ctx)...)
		}
		if len(reasons) > 0 {
			facts.CreationFixedChanged = true
			facts.CreationFixedReasons = reasons
		}
		if applied != nil && i.spec.BindingsUnresolvedError == nil {
			facts.CredentialChanged = applied.CredentialRev != desired.CredentialRev || string(applied.CredentialGen) != desired.CredentialGeneration
		}
		if facts.Running {
			if i.spec.Isolation == plugin.IsolationFull {
				facts.Healthy = true
			} else {
				endpoint, epErr := i.Endpoint(ctx)
				facts.Healthy = epErr == nil && i.plugin.healthProbe(ctx, endpoint, i.spec.BackendUsername, i.spec.BackendPassword)
			}
		}
	}

	plan := PlanReconcile(applied, desired, facts)
	if plan.NeedsRecreate() {
		if facts.Exists && i.spec.BindingsUnresolvedError == nil {
			if err := i.reconcileRevocationsBeforeRecreate(ctx, applied, statePath, facts.Running); err != nil {
				return err
			}
		}
		return &plugin.ErrRecreateNeeded{
			RuntimeID: PluginID,
			Instance:  i.spec.InstanceName,
			Reason:    plan.Reason,
			Reasons:   append([]string(nil), facts.CreationFixedReasons...),
		}
	}

	pending := plan.Ops
	if facts.Exists && applied != nil && applied.ConfigRevision == desired.ConfigRevision() && len(applied.Pending) > 0 {
		pending = journalToOps(applied.Pending)
		_, _ = fmt.Fprintf(i.plugin.stdout, "Reprise de l'application interrompue de %s à l'étape : %s\n", i.spec.InstanceName, joinOps(pending))
	} else if plan.IsNoOp() {
		if i.spec.Isolation == plugin.IsolationFull {
			return i.WaitReady(ctx)
		}
		return nil
	}

	if i.spec.BindingsUnresolvedError != nil {
		// Only a healthy running no-op (handled above) or an in-VM backend
		// relaunch that does not boot/modify proxy secrets may proceed while
		// host credentials are unavailable.
		for _, op := range pending {
			if op != OpRestartBackend {
				return i.spec.BindingsUnresolvedError
			}
		}
	}

	if !skipBeforeCreate && plan.CreatesInstance() && i.spec.BeforeCreate != nil {
		if err := i.spec.BeforeCreate(ctx); err != nil {
			return err
		}
	}

	prevEnvs := previousBoundGuestEnvs(applied)
	st := desired.toState()
	st.Pending = opsToJournal(pending)
	if !plan.CreatesInstance() {
		if applied != nil {
			st.CPUs, st.MemoryMB = applied.CPUs, applied.MemoryMB
			st.PortsConfigured = applied.PortsConfigured
			st.Ports = append([]plugin.PortMapping(nil), applied.Ports...)
			st.LocalModelPort = applied.LocalModelPort
			st.LocalModelPorts = append([]int(nil), applied.LocalModelPorts...)
			st.DNSNameservers = append([]string(nil), applied.DNSNameservers...)
			st.NetworkMode = applied.NetworkMode
			st.NetworkAllowedDestinations = append([]string(nil), applied.NetworkAllowedDestinations...)
			// Preserve previously applied bindings and withdrawn envs across
			// in-flight operations so an interrupted refresh or restart never
			// drops withdrawn bindings from retry removals or live revocation.
			if hasOp(pending, OpRefreshCredentials) {
				st.PendingSecretsRemove = subtractedStrings(prevEnvs, desired.AppliedGuestEnvs)
			}
			st.AppliedGuestEnvs = unionStrings(desired.AppliedGuestEnvs, prevEnvs)
			st.BoundRecords = unionBoundRecords(applied.BoundRecords, desired.BoundRecords)
			st.BoundCredentials = unionStrings(applied.BoundCredentials, desired.BoundCredentials)
		} else {
			// Adopting an existing sandbox with no prior host state: retain
			// unknown provenance while refresh and restart/start are in flight
			// so an interrupted adoption cannot cause RevokeCredential to skip
			// pre-existing live bindings.
			st.BoundCredentials = unionStrings(desired.BoundCredentials, []string{rtutil.PendingBoundEntry})
		}
	}
	if err := rtutil.WriteInstanceState(statePath, st); err != nil {
		return fmt.Errorf("enregistrement du journal de mise à jour de %s : %w", i.spec.InstanceName, err)
	}

	return WithHostSecrets(i.spec.ResolvedBindings, func() error {
		for idx, op := range pending {
			if err := i.applyReconcileOp(ctx, op, prevEnvs); err != nil {
				st.Pending = opsToJournal(pending[idx:])
				_ = rtutil.WriteInstanceState(statePath, st)
				return fmt.Errorf("mise à jour de %s : échec à l'étape %s (reprise à cette étape) : %w", i.spec.InstanceName, op, err)
			}
			if op == OpRefreshCredentials || op == OpCreate {
				st.PendingSecretsRemove = nil
			}
			if idx < len(pending)-1 {
				st.Pending = opsToJournal(pending[idx+1:])
				if err := rtutil.WriteInstanceState(statePath, st); err != nil {
					return fmt.Errorf("avancement du journal de mise à jour de %s : %w", i.spec.InstanceName, err)
				}
			}
		}
		st.Pending = nil
		st.PendingSecretsRemove = nil
		st.AppliedGuestEnvs = append([]string(nil), desired.AppliedGuestEnvs...)
		st.BoundRecords = append([]rtutil.BoundCredentialRecord(nil), desired.BoundRecords...)
		st.BoundCredentials = append([]string(nil), desired.BoundCredentials...)
		return rtutil.WriteInstanceState(statePath, st)
	})
}

func (i *Instance) reconcileRevocationsBeforeRecreate(ctx context.Context, applied *rtutil.InstanceState, statePath string, live bool) error {
	persistedEnvs, err := i.persistedSecretEnvs(ctx)
	if err != nil {
		return fmt.Errorf("inspection des secrets persistés de %s avant recréation : %w", i.spec.InstanceName, err)
	}
	desiredEnvs := make(map[string]bool, len(i.spec.ResolvedBindings))
	for _, b := range i.spec.ResolvedBindings {
		if b.Binding.GuestEnv != "" {
			desiredEnvs[b.Binding.GuestEnv] = true
		}
	}
	var dropped []string
	addIfDropped := func(env string) {
		env = strings.TrimSpace(env)
		if env != "" && !desiredEnvs[env] {
			dropped = appendUnique(dropped, env)
		}
	}
	for _, prev := range previousBoundGuestEnvs(applied) {
		addIfDropped(prev)
	}
	for _, persisted := range persistedEnvs {
		addIfDropped(persisted)
	}
	if len(dropped) == 0 {
		return nil
	}
	sort.Strings(dropped)
	if err := i.plugin.client.RemoveSecrets(ctx, i.spec.InstanceName, dropped, live); err != nil {
		return fmt.Errorf("révocation des secrets retirés sur %s avant recréation : %w", i.spec.InstanceName, err)
	}
	if applied == nil {
		return nil
	}
	droppedSet := make(map[string]bool, len(dropped))
	for _, env := range dropped {
		droppedSet[env] = true
	}
	updated := *applied
	if updated.AgentID == "" {
		updated.AgentID = applied.EffectiveAgentID()
	}
	var keptRecords []rtutil.BoundCredentialRecord
	for _, rec := range applied.BoundRecords {
		if rec.GuestEnv == "" || !droppedSet[rec.GuestEnv] {
			keptRecords = append(keptRecords, rec)
		}
	}
	var keptApplied []string
	for _, env := range applied.AppliedGuestEnvs {
		if !droppedSet[env] {
			keptApplied = append(keptApplied, env)
		}
	}
	updated.BoundRecords = keptRecords
	updated.AppliedGuestEnvs = keptApplied
	updated.PendingSecretsRemove = nil
	updated.BoundCredentials = filterLegacyBoundCredentials(applied.BoundCredentials, droppedSet)
	return rtutil.WriteInstanceState(statePath, updated)
}

func (i *Instance) applyReconcileOp(ctx context.Context, op ReconcileOp, previouslyBoundEnvs []string) error {
	switch op {
	case OpNoOp:
		return nil
	case OpCreate:
		sb, exists, err := i.plugin.client.Lookup(ctx, i.spec.InstanceName)
		if err != nil {
			return err
		}
		if !exists {
			return i.createAndBoot(ctx)
		}
		// Recover an already-created sandbox when an earlier OpCreate failed
		// after Create (during script launch or full-mode readiness).
		if sb.Status == "running" {
			if bindings := SecretBindingSpecs(i.spec.ResolvedBindings); len(bindings) > 0 {
				if err := i.plugin.client.RotateSecretsLive(ctx, i.spec.InstanceName, bindings); err != nil {
					return err
				}
			}
		} else {
			if err := i.modifyNextStart(ctx, previouslyBoundEnvs); err != nil {
				return err
			}
			if err := i.plugin.client.Start(ctx, i.spec.InstanceName); err != nil {
				return err
			}
		}
		if err := i.launchStartScript(ctx); err != nil {
			return err
		}
		if i.spec.Isolation == plugin.IsolationFull {
			return i.WaitReady(ctx)
		}
		return nil
	case OpRefreshCredentials:
		return i.modifyNextStart(ctx, previouslyBoundEnvs)
	case OpStartVM:
		if err := i.plugin.client.Start(ctx, i.spec.InstanceName); err != nil {
			return err
		}
		if err := i.runBeforeBackendLaunch(ctx); err != nil {
			return err
		}
		if err := i.launchStartScript(ctx); err != nil {
			return err
		}
		if i.spec.Isolation == plugin.IsolationFull {
			return i.WaitReady(ctx)
		}
		return nil
	case OpRestartVM:
		if err := i.plugin.client.Stop(ctx, i.spec.InstanceName); err != nil {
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
		if i.spec.Isolation == plugin.IsolationFull {
			return i.WaitReady(ctx)
		}
		return nil
	case OpRestartBackend:
		if err := i.runBeforeBackendLaunch(ctx); err != nil {
			return err
		}
		return i.launchStartScript(ctx)
	default:
		return fmt.Errorf("opération de réconciliation inconnue : %s", op)
	}
}

func previousBoundGuestEnvs(applied *rtutil.InstanceState) []string {
	if applied == nil {
		return nil
	}
	var out []string
	for _, env := range applied.AppliedGuestEnvs {
		if trimmed := strings.TrimSpace(env); trimmed != "" {
			out = appendUnique(out, trimmed)
		}
	}
	for _, env := range applied.PendingSecretsRemove {
		if trimmed := strings.TrimSpace(env); trimmed != "" {
			out = appendUnique(out, trimmed)
		}
	}
	for _, rec := range applied.BoundRecords {
		if rec.GuestEnv != "" {
			out = appendUnique(out, rec.GuestEnv)
		}
	}
	for _, raw := range applied.BoundCredentials {
		if env := legacyBoundMarkerGuestEnv(raw); env != "" {
			out = appendUnique(out, env)
		}
	}
	sort.Strings(out)
	return out
}

func legacyBoundMarkerGuestEnv(raw string) string {
	if raw == rtutil.PendingBoundEntry {
		return ""
	}
	_, rest, hasHash := strings.Cut(raw, "#")
	kind := rest
	if !hasHash {
		kind, _, _ = strings.Cut(raw, "@")
	}
	switch kind {
	case "openai-compatible":
		return "OPENAI_COMPATIBLE_API_KEY"
	case "mistral":
		return "MISTRAL_API_KEY"
	case "github":
		return "GITHUB_TOKEN"
	case "context7":
		return "CONTEXT7_API_KEY"
	default:
		return ""
	}
}

func filterLegacyBoundCredentials(existing []string, dropped map[string]bool) []string {
	if len(existing) == 0 {
		return nil
	}
	var kept []string
	for _, raw := range existing {
		if env := legacyBoundMarkerGuestEnv(raw); env != "" && dropped[env] {
			continue
		}
		kept = append(kept, raw)
	}
	return kept
}

func normalizeDNSNameservers(in []string) []string {
	var out []string
	for _, ns := range in {
		if trimmed := strings.TrimSpace(ns); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func intSlicesEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func formatPortList(ports []int) string {
	if len(ports) == 0 {
		return "aucun"
	}
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = fmt.Sprintf("%d", p)
	}
	return strings.Join(parts, ", ")
}

func subtractedStrings(all, exclude []string) []string {
	ex := make(map[string]bool, len(exclude))
	for _, s := range exclude {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			ex[trimmed] = true
		}
	}
	var out []string
	for _, s := range all {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" && !ex[trimmed] {
			out = appendUnique(out, trimmed)
		}
	}
	sort.Strings(out)
	return out
}

func unionStrings(a, b []string) []string {
	var out []string
	for _, s := range a {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = appendUnique(out, trimmed)
		}
	}
	for _, s := range b {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = appendUnique(out, trimmed)
		}
	}
	sort.Strings(out)
	return out
}

func unionBoundRecords(a, b []rtutil.BoundCredentialRecord) []rtutil.BoundCredentialRecord {
	type key struct {
		entry    string
		store    string
		kind     string
		guestEnv string
	}
	seen := make(map[key]bool, len(a)+len(b))
	var out []rtutil.BoundCredentialRecord
	add := func(recs []rtutil.BoundCredentialRecord) {
		for _, rec := range recs {
			k := key{entry: rec.Entry, store: rec.Store, kind: rec.Kind, guestEnv: rec.GuestEnv}
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, rec)
		}
	}
	add(a)
	add(b)
	return out
}
