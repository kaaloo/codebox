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
	NetworkMode                plugin.NetworkMode
	NetworkAllowedDestinations []string
	AgentConfigDigest          string
	CredentialRev              string
	CredentialGeneration       string
	BackendUsername            string
	BoundCredentials           []string
	BoundRecords               []rtutil.BoundCredentialRecord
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
	for _, part := range parts {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (d DesiredState) toState() rtutil.InstanceState {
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
		LocalModelPort:             d.LocalModelPort,
		NetworkMode:                string(d.NetworkMode),
		NetworkAllowedDestinations: append([]string(nil), d.NetworkAllowedDestinations...),
		ConfigRevision:             d.ConfigRevision(),
		CredentialRev:              d.CredentialRev,
		CredentialGen:              rtutil.CredentialGenJSON(d.CredentialGeneration),
		BoundCredentials:           append([]string(nil), d.BoundCredentials...),
		BoundRecords:               append([]rtutil.BoundCredentialRecord(nil), d.BoundRecords...),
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
		return nil
	}
	var reasons []string
	if applied.Isolation != "" && applied.Isolation != string(desired.Isolation) {
		reasons = append(reasons, fmt.Sprintf("niveau d'isolation modifié (%s -> %s)", applied.Isolation, desired.Isolation))
	}
	if applied.Image != "" && applied.Image != desired.Image {
		reasons = append(reasons, "image invitée modifiée")
	}
	if applied.AgentID != "" && desired.AgentID != "" && applied.AgentID != desired.AgentID {
		reasons = append(reasons, fmt.Sprintf("agent modifié (%s -> %s)", applied.AgentID, desired.AgentID))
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
	if applied.LocalModelPort != desired.LocalModelPort {
		reasons = append(reasons, fmt.Sprintf("port du serveur de modèles local modifié (%d -> %d)", applied.LocalModelPort, desired.LocalModelPort))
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

func (i *Instance) desiredState() DesiredState {
	image := i.effectiveImage()
	bindings := SecretBindingSpecs(i.spec.ResolvedBindings)
	netMode := i.effectiveNetworkMode()
	var netAllowed []string
	if netMode != plugin.NetworkModeOpen {
		netAllowed = AllowedDestinationKeys(StrictAllowedDestinations(image, i.spec.AllowedEgressDestinations, bindings))
	}
	records, legacy := rtutil.BoundRecordsFromResolved(i.spec.ResolvedBindings)
	if len(legacy) == 0 && len(i.spec.BoundCredentialEntries) > 0 {
		legacy = append([]string(nil), i.spec.BoundCredentialEntries...)
	}
	scriptHash := sha256.Sum256([]byte(i.composeStartScript()))
	return DesiredState{
		Instance:                   i.spec.InstanceName,
		AgentID:                    i.spec.AgentID,
		Isolation:                  i.spec.Isolation,
		Image:                      image,
		GuestProfile:               "script:" + hex.EncodeToString(scriptHash[:16]),
		CPUs:                       i.cfg.CPUs,
		MemoryMB:                   i.cfg.MemoryMB,
		PortsConfigured:            i.portsConfigured(),
		Ports:                      i.effectivePorts(),
		LocalModelPort:             i.spec.LocalModelPort,
		NetworkMode:                netMode,
		NetworkAllowedDestinations: netAllowed,
		AgentConfigDigest:          i.spec.AgentSpec.ConfigDigest,
		CredentialRev:              i.effectiveCredentialRevision(),
		CredentialGeneration:       i.spec.CredentialGeneration,
		BackendUsername:            i.spec.BackendUsername,
		BoundCredentials:           legacy,
		BoundRecords:               records,
	}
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
	statePath := rtutil.InstanceStatePath(i.spec.StateDir, i.spec.InstanceName)
	applied, err := rtutil.ReadInstanceState(statePath)
	if err != nil {
		return err
	}

	desired := i.desiredState()
	sb, exists, err := i.plugin.client.Lookup(ctx, i.spec.InstanceName)
	if err != nil {
		return err
	}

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
		if len(reasons) > 0 {
			facts.CreationFixedChanged = true
			facts.CreationFixedReasons = reasons
		} else {
			if err := i.rejectFullServerPortForwarding(ctx); err != nil {
				return err
			}
		}
		if applied != nil {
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
		if facts.Exists && applied != nil {
			if err := i.reconcileRevocationsBeforeRecreate(ctx, applied, desired, statePath, facts.Running); err != nil {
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
	if applied != nil && applied.ConfigRevision == desired.ConfigRevision() && len(applied.Pending) > 0 {
		pending = journalToOps(applied.Pending)
		_, _ = fmt.Fprintf(i.plugin.stdout, "Reprise de l'application interrompue de %s à l'étape : %s\n", i.spec.InstanceName, joinOps(pending))
	} else if plan.IsNoOp() {
		if i.spec.Isolation == plugin.IsolationFull {
			return i.WaitReady(ctx)
		}
		return nil
	}

	st := desired.toState()
	st.Pending = opsToJournal(pending)
	if !plan.CreatesInstance() && applied != nil {
		st.CPUs, st.MemoryMB = applied.CPUs, applied.MemoryMB
		st.NetworkMode = applied.NetworkMode
		st.NetworkAllowedDestinations = append([]string(nil), applied.NetworkAllowedDestinations...)
	}
	if err := rtutil.WriteInstanceState(statePath, st); err != nil {
		return fmt.Errorf("enregistrement du journal de mise à jour de %s : %w", i.spec.InstanceName, err)
	}

	prevEnvs := previousBoundGuestEnvs(applied)
	return WithHostSecrets(i.spec.ResolvedBindings, func() error {
		for idx, op := range pending {
			if err := i.applyReconcileOp(ctx, op, prevEnvs); err != nil {
				st.Pending = opsToJournal(pending[idx:])
				_ = rtutil.WriteInstanceState(statePath, st)
				return fmt.Errorf("mise à jour de %s : échec à l'étape %s (reprise à cette étape) : %w", i.spec.InstanceName, op, err)
			}
			if idx < len(pending)-1 {
				st.Pending = opsToJournal(pending[idx+1:])
				if err := rtutil.WriteInstanceState(statePath, st); err != nil {
					return fmt.Errorf("avancement du journal de mise à jour de %s : %w", i.spec.InstanceName, err)
				}
			}
		}
		st.Pending = nil
		return rtutil.WriteInstanceState(statePath, st)
	})
}

func (i *Instance) reconcileRevocationsBeforeRecreate(ctx context.Context, applied *rtutil.InstanceState, desired DesiredState, statePath string, live bool) error {
	desiredEnvs := make(map[string]bool, len(i.spec.ResolvedBindings))
	for _, b := range i.spec.ResolvedBindings {
		if b.Binding.GuestEnv != "" {
			desiredEnvs[b.Binding.GuestEnv] = true
		}
	}
	var dropped []string
	for _, prev := range previousBoundGuestEnvs(applied) {
		if !desiredEnvs[prev] {
			dropped = appendUnique(dropped, prev)
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	sort.Strings(dropped)
	if err := i.plugin.client.RemoveSecrets(ctx, i.spec.InstanceName, dropped, live); err != nil {
		return fmt.Errorf("révocation des secrets retirés sur %s avant recréation : %w", i.spec.InstanceName, err)
	}
	updated := *applied
	var keptRecords []rtutil.BoundCredentialRecord
	for _, rec := range applied.BoundRecords {
		if rec.GuestEnv == "" || desiredEnvs[rec.GuestEnv] {
			keptRecords = append(keptRecords, rec)
		}
	}
	updated.BoundRecords = keptRecords
	updated.BoundCredentials = desired.BoundCredentials
	return rtutil.WriteInstanceState(statePath, updated)
}

func (i *Instance) applyReconcileOp(ctx context.Context, op ReconcileOp, previouslyBoundEnvs []string) error {
	switch op {
	case OpNoOp:
		return nil
	case OpCreate:
		return i.createAndBoot(ctx)
	case OpRefreshCredentials:
		return i.modifyNextStart(ctx, previouslyBoundEnvs)
	case OpStartVM:
		if err := i.plugin.client.Start(ctx, i.spec.InstanceName); err != nil {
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
		if err := i.launchStartScript(ctx); err != nil {
			return err
		}
		if i.spec.Isolation == plugin.IsolationFull {
			return i.WaitReady(ctx)
		}
		return nil
	case OpRestartBackend:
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
	for _, rec := range applied.BoundRecords {
		if rec.GuestEnv != "" {
			out = appendUnique(out, rec.GuestEnv)
		}
	}
	for _, raw := range applied.BoundCredentials {
		if raw == rtutil.PendingBoundEntry {
			continue
		}
		_, rest, hasHash := strings.Cut(raw, "#")
		kind := rest
		if !hasHash {
			kind, _, _ = strings.Cut(raw, "@")
		}
		switch kind {
		case "openai-compatible":
			out = appendUnique(out, "OPENAI_COMPATIBLE_API_KEY")
		case "mistral":
			out = appendUnique(out, "MISTRAL_API_KEY")
		case "github":
			out = appendUnique(out, "GITHUB_TOKEN")
		case "context7":
			out = appendUnique(out, "CONTEXT7_API_KEY")
		}
	}
	sort.Strings(out)
	return out
}
