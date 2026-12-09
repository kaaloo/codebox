package rtutil

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

const (
	// InstanceStateSchemaVersion is the current non-secret instance state schema.
	InstanceStateSchemaVersion = 2
	// MaxSupportedInstanceStateSchema is the newest schema version this build
	// will accept; newer files fail closed rather than triggering deletion.
	MaxSupportedInstanceStateSchema = 2

	// PendingBoundEntry marks an instance whose bindings could not be resolved
	// at apply time so revocation never skips it optimistically.
	PendingBoundEntry = "?@?"
)

// CredentialGenJSON reads the rotation marker from either its historical
// numeric form (0) or its current composite string form.
type CredentialGenJSON string

func (g *CredentialGenJSON) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "null" {
		*g = ""
		return nil
	}
	if _, err := strconv.Atoi(strings.Trim(s, `"`)); err == nil {
		*g = ""
		return nil
	}
	return json.Unmarshal(data, (*string)(g))
}

func (g CredentialGenJSON) MarshalJSON() ([]byte, error) {
	if g == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(g))
}

// BoundCredentialRecord persists strictly non-secret provenance for one
// store-sourced credential bound into an instance.
type BoundCredentialRecord struct {
	Entry    string `json:"entry"`
	Store    string `json:"store,omitempty"`
	Kind     string `json:"kind,omitempty"`
	GuestEnv string `json:"guestEnv,omitempty"`
	Provider bool   `json:"provider,omitempty"`
}

// InstanceState is the non-secret host-side applied/desired state record for
// one managed runtime instance. It never stores raw secret values.
type InstanceState struct {
	SchemaVersion int    `json:"schemaVersion"`
	Instance      string `json:"instance"`
	RuntimeID     string `json:"runtimeID,omitempty"`
	AgentID       string `json:"agentID,omitempty"`
	// Harness is the legacy pre-plugin agent identifier persisted in historical
	// reconcile.json files. New state writes populate AgentID; EffectiveAgentID
	// translates legacy Harness (including the historical OpenCode default).
	Harness                    string                  `json:"harness,omitempty"`
	Isolation                  string                  `json:"isolation"`
	Image                      string                  `json:"image"`
	GuestProfile               string                  `json:"guestProfile,omitempty"`
	CPUs                       int                     `json:"cpus,omitempty"`
	MemoryMB                   int                     `json:"memoryMB,omitempty"`
	PortsConfigured            bool                    `json:"portsConfigured,omitempty"`
	Ports                      []plugin.PortMapping    `json:"ports,omitempty"`
	LocalModelPort             int                     `json:"localModelPort,omitempty"`
	LocalModelPorts            []int                   `json:"localModelPorts,omitempty"`
	DNSNameservers             []string                `json:"dnsNameservers,omitempty"`
	NetworkMode                string                  `json:"networkMode,omitempty"`
	NetworkAllowedDestinations []string                `json:"networkAllowedDestinations,omitempty"`
	ConfigRevision             string                  `json:"configRevision"`
	GitHubOrigin               string                  `json:"githubOrigin,omitempty"`
	CredentialRev              string                  `json:"credentialRev,omitempty"`
	CredentialGen              CredentialGenJSON       `json:"credentialGen,omitempty"`
	BoundCredentials           []string                `json:"boundCredentials,omitempty"`
	BoundRecords               []BoundCredentialRecord `json:"boundRecords,omitempty"`
	// AppliedGuestEnvs lists every guest environment variable registered with
	// the runtime proxy regardless of source (store or host env), so lifting
	// an approval or removing an env-sourced binding unregisters it reliably.
	AppliedGuestEnvs []string `json:"appliedGuestEnvs,omitempty"`
	// PendingSecretsRemove records withdrawn guest environment variables whose
	// proxy unregistration has not yet completed, surviving interrupted apply
	// retries until credential refresh succeeds.
	PendingSecretsRemove []string `json:"pendingSecretsRemove,omitempty"`
	Pending              []string `json:"pending,omitempty"`
}

// EffectiveAgentID resolves the agent plugin ID represented by s, translating
// legacy reconcile.json files that stored the agent under Harness or predated
// harness tracking altogether (where OpenCode was the sole historical default).
func (s *InstanceState) EffectiveAgentID() string {
	if s == nil {
		return ""
	}
	if id := strings.TrimSpace(s.AgentID); id != "" {
		return id
	}
	if h := strings.TrimSpace(s.Harness); h != "" {
		return h
	}
	if strings.TrimSpace(s.RuntimeID) == "" {
		return "opencode"
	}
	return ""
}

// InstanceStateDir returns the host state directory scoped to one instance.
func InstanceStateDir(stateDir, instance string) string {
	if strings.TrimSpace(stateDir) == "" {
		stateDir = DefaultStateDir()
	}
	return filepath.Join(stateDir, "instances", instance)
}

// InstanceStatePath returns the legacy shared path to an instance's
// reconcile.json file. New callers should prefer RuntimeInstanceStatePath so
// concurrent or alternating runtimes on the same project keep isolated state.
func InstanceStatePath(stateDir, instance string) string {
	return filepath.Join(InstanceStateDir(stateDir, instance), "reconcile.json")
}

// RuntimeInstanceStatePath returns the runtime-namespaced host state path for
// (runtimeID, instance), preventing one runtime from overwriting another's
// reconciliation or revocation state on the same project.
func RuntimeInstanceStatePath(stateDir, runtimeID, instance string) string {
	rt := strings.TrimSpace(runtimeID)
	if rt == "" {
		return InstanceStatePath(stateDir, instance)
	}
	return filepath.Join(InstanceStateDir(stateDir, instance), rt+".json")
}

// ReadRuntimeInstanceState loads the runtime-namespaced state file for
// (runtimeID, instance). When that file does not yet exist, it falls back to
// legacy reconcile.json only when the legacy file carries no conflicting
// RuntimeID (empty or matching runtimeID).
func ReadRuntimeInstanceState(stateDir, runtimeID, instance string) (*InstanceState, error) {
	path := RuntimeInstanceStatePath(stateDir, runtimeID, instance)
	st, err := ReadInstanceState(path)
	if err != nil || st != nil {
		return st, err
	}
	if strings.TrimSpace(runtimeID) == "" {
		return nil, nil
	}
	legacy, err := ReadInstanceState(InstanceStatePath(stateDir, instance))
	if err != nil || legacy == nil {
		return legacy, err
	}
	if legacy.RuntimeID != "" && legacy.RuntimeID != runtimeID {
		return nil, nil
	}
	return legacy, nil
}

// RemoveRuntimeInstanceState deletes the runtime-namespaced state file for
// (runtimeID, instance), and removes legacy reconcile.json only when it
// explicitly declares ownership by runtimeID so another runtime's state is
// never disturbed.
func RemoveRuntimeInstanceState(stateDir, runtimeID, instance string) {
	_ = os.Remove(RuntimeInstanceStatePath(stateDir, runtimeID, instance))
	if strings.TrimSpace(runtimeID) == "" {
		return
	}
	legacyPath := InstanceStatePath(stateDir, instance)
	if legacy, err := ReadInstanceState(legacyPath); err == nil && legacy != nil && legacy.RuntimeID == runtimeID {
		_ = os.Remove(legacyPath)
	}
}

// ReadInstanceState reads a persisted InstanceState file. A missing file
// returns (nil, nil); a newer schemaVersion fails closed with an error.
func ReadInstanceState(path string) (*InstanceState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var st InstanceState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("état d'instance %s : %w", path, err)
	}
	if st.SchemaVersion > MaxSupportedInstanceStateSchema {
		return nil, fmt.Errorf("état d'instance %s : schemaVersion %d est plus récent que ce que cette version prend en charge (%d) ; "+
			"refus de toucher à l'instance plutôt que de deviner un état inconnu", path, st.SchemaVersion, MaxSupportedInstanceStateSchema)
	}
	return &st, nil
}

// WriteInstanceState atomically writes st with deterministic ordering and 0600 permissions.
func WriteInstanceState(path string, st InstanceState) error {
	st.SchemaVersion = InstanceStateSchemaVersion
	if len(st.Pending) > 0 {
		pending := append([]string(nil), st.Pending...)
		sort.Strings(pending)
		st.Pending = pending
	}
	if len(st.BoundCredentials) > 0 {
		bound := append([]string(nil), st.BoundCredentials...)
		sort.Strings(bound)
		st.BoundCredentials = bound
	}
	if len(st.AppliedGuestEnvs) > 0 {
		st.AppliedGuestEnvs = dedupeStrings(st.AppliedGuestEnvs)
	}
	if len(st.PendingSecretsRemove) > 0 {
		st.PendingSecretsRemove = dedupeStrings(st.PendingSecretsRemove)
	}
	if len(st.LocalModelPorts) > 0 {
		ports := append([]int(nil), st.LocalModelPorts...)
		sort.Ints(ports)
		st.LocalModelPorts = ports
	}
	if len(st.BoundRecords) > 0 {
		recs := append([]BoundCredentialRecord(nil), st.BoundRecords...)
		sort.Slice(recs, func(i, j int) bool {
			if recs[i].Entry != recs[j].Entry {
				return recs[i].Entry < recs[j].Entry
			}
			if recs[i].Store != recs[j].Store {
				return recs[i].Store < recs[j].Store
			}
			return recs[i].GuestEnv < recs[j].GuestEnv
		})
		st.BoundRecords = recs
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWriteFile(path, append(data, '\n'), 0o600)
}

// AppliedGuestEnvsFromResolved returns the sorted unique guest environment
// variable names delivered by bindings regardless of credential source (store
// or host env), excluding inert bootstrap placeholders.
func AppliedGuestEnvsFromResolved(bindings []plugin.ResolvedSecretBinding) []string {
	var out []string
	for _, b := range bindings {
		if strings.EqualFold(strings.TrimSpace(b.Source), "inert") {
			continue
		}
		if env := strings.TrimSpace(b.Binding.GuestEnv); env != "" {
			out = append(out, env)
		}
	}
	return dedupeStrings(out)
}

// BoundRecordsFromResolved builds strictly non-secret BoundCredentialRecord
// entries and legacy string markers from transiently resolved bindings.
// Env-sourced bindings are excluded because host-store removal cannot revoke them.
func BoundRecordsFromResolved(bindings []plugin.ResolvedSecretBinding) ([]BoundCredentialRecord, []string) {
	var records []BoundCredentialRecord
	var legacy []string
	for _, b := range bindings {
		if strings.EqualFold(strings.TrimSpace(b.Source), "env") || strings.EqualFold(strings.TrimSpace(b.Source), "inert") {
			continue
		}
		entry := strings.TrimSpace(b.Reference)
		if entry == "" {
			entry = string(b.Binding.Kind)
		}
		if entry == "" {
			continue
		}
		store := strings.TrimSpace(b.Store)
		if store == "" && b.Source != "" && b.Source != "store" {
			store = b.Source
		}
		records = append(records, BoundCredentialRecord{
			Entry:    entry,
			Store:    store,
			Kind:     string(b.Binding.Kind),
			GuestEnv: b.Binding.GuestEnv,
			Provider: b.Binding.Provider,
		})
		if store != "" {
			marker := entry + "@" + store
			if b.Binding.Kind != "" {
				marker += "#" + string(b.Binding.Kind)
			}
			legacy = append(legacy, marker)
		} else {
			legacy = append(legacy, entry)
		}
	}
	sort.Strings(legacy)
	return records, legacy
}

// EntryVerdict classifies how a persisted instance relates to a credential-store removal.
type EntryVerdict int

const (
	// VerdictThisStore means the entry was bound from the store being edited
	// (or that cannot be ruled out).
	VerdictThisStore EntryVerdict = iota
	// VerdictOther means the instance demonstrably did not read this entry from
	// the store being edited (e.g. env-sourced or bound from a different store).
	VerdictOther
	// VerdictPending means persisted state is missing or marked unknown; callers
	// must act conservatively and report pending status.
	VerdictPending
)

// EvaluateBoundEntry classifies whether an instance's persisted state binds
// entry from store, returning the affected guest environment variable names and
// whether any matched binding carries an inference provider key.
func EvaluateBoundEntry(st *InstanceState, entry, store string, fallbackEnvs []string) (verdict EntryVerdict, guestEnvs []string, affectsInference bool) {
	entry = strings.TrimSpace(entry)
	store = strings.TrimSpace(store)
	if st == nil || entry == "" {
		return VerdictPending, dedupeStrings(fallbackEnvs), false
	}

	// Structured records (preferred: carry exact GuestEnv and Provider flag).
	var envs []string
	matchedThisStore := false
	coveredStructuredKinds := make(map[string]bool)
	for _, rec := range st.BoundRecords {
		if rec.Entry != entry {
			continue
		}
		if storesMatch(rec.Store, store) {
			matchedThisStore = true
			if rec.GuestEnv != "" {
				envs = append(envs, rec.GuestEnv)
				if rec.Kind != "" {
					coveredStructuredKinds[rec.Kind] = true
				}
			}
			if rec.Provider {
				affectsInference = true
			}
		}
	}

	// Always inspect legacy string markers ("entry", "entry@store",
	// "entry@store#binding", "?@?") as well: during an interrupted upgrade or
	// store switch, the same entry can match both a newly structured record
	// (e.g. credentialRef="github" for openai-compatible) and a retained legacy
	// marker (e.g. github@keychain#github) until refresh completes.
	hasPending := false
	hasUnqualifiedLegacyMatch := false
	inFlight := len(st.Pending) > 0
	for _, raw := range st.BoundCredentials {
		if raw == PendingBoundEntry {
			hasPending = true
			continue
		}
		recEntry, recStore, recBinding, legacyBare := parseLegacyBoundMarker(raw)
		if recEntry != entry {
			continue
		}
		if legacyBare || storesMatch(recStore, store) {
			matchedThisStore = true
			if recBinding == "" {
				hasUnqualifiedLegacyMatch = true
				continue
			}
			// Skip legacy kind->env synthesis when a settled structured record
			// for the exact same (entry, store, kind) already supplies the
			// precise GuestEnv (e.g. CODEBOX_PROVIDER_OPENROUTER_API_KEY).
			if !inFlight && coveredStructuredKinds[recBinding] {
				continue
			}
			if env := legacyGuestEnvForKind(recBinding); env != "" {
				envs = append(envs, env)
				if recBinding == "openai-compatible" || recBinding == "mistral" || isCustomProviderGuestEnv(recBinding) {
					affectsInference = true
				}
			}
		}
	}

	if matchedThisStore {
		if len(envs) == 0 || hasUnqualifiedLegacyMatch || hasPending {
			envs = append(envs, fallbackEnvs...)
		}
		return VerdictThisStore, dedupeStrings(envs), affectsInference
	}
	if hasPending {
		return VerdictPending, dedupeStrings(fallbackEnvs), false
	}
	return VerdictOther, nil, false
}

// normalizeStoreScope maps every built-in native OS credential store identifier
// ("native", "keychain", "secret-service", "wincred", "credential-manager") to
// "native" so revoking from a native store matches instances recorded under
// either the legacy "native" scope or a concrete native plugin ID.
func normalizeStoreScope(store string) string {
	switch strings.TrimSpace(store) {
	case "native", "keychain", "secret-service", "wincred", "credential-manager":
		return "native"
	default:
		return strings.TrimSpace(store)
	}
}

func storesMatch(recorded, requested string) bool {
	rec := normalizeStoreScope(recorded)
	req := normalizeStoreScope(requested)
	return req == "" || rec == "" || rec == req
}

// FallbackGuestEnvsForEntry returns conservative built-in guest environment
// variable names that a host-store entry could feed when persisted instance
// provenance is absent or unreadable. Unknown custom entries return nil so
// callers can fail closed rather than guessing.
func FallbackGuestEnvsForEntry(entry string) []string {
	trimmed := strings.TrimSpace(entry)
	if trimmed == "" {
		return nil
	}
	kind := trimmed
	if prefix, _, hasColon := strings.Cut(trimmed, ":"); hasColon {
		kind = prefix
	}
	switch kind {
	case "openai-compatible":
		return []string{"OPENAI_COMPATIBLE_API_KEY"}
	case "mistral":
		return []string{"MISTRAL_API_KEY"}
	case "github":
		if kind != trimmed {
			return nil
		}
		return []string{"GITHUB_TOKEN", "OPENAI_COMPATIBLE_API_KEY"}
	case "context7":
		if kind != trimmed {
			return nil
		}
		return []string{"CONTEXT7_API_KEY", "OPENAI_COMPATIBLE_API_KEY"}
	default:
		return nil
	}
}

func parseLegacyBoundMarker(record string) (entry, store, binding string, legacyBare bool) {
	entry, rest, hasAt := strings.Cut(record, "@")
	if entry == "" || entry == "?" {
		return "", "", "", false
	}
	if !hasAt || rest == "" || rest == "?" {
		return entry, "", entry, true
	}
	store, binding, hasHash := strings.Cut(rest, "#")
	if !hasHash || binding == "" {
		binding = entry
	}
	return entry, store, binding, false
}

func isCustomProviderGuestEnv(name string) bool {
	return strings.HasPrefix(name, "CODEBOX_PROVIDER_") && strings.HasSuffix(name, "_API_KEY") && len(name) > len("CODEBOX_PROVIDER__API_KEY")
}

func legacyGuestEnvForKind(kind string) string {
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
		if isCustomProviderGuestEnv(kind) {
			return kind
		}
		return ""
	}
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
