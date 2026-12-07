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
	SchemaVersion              int                     `json:"schemaVersion"`
	Instance                   string                  `json:"instance"`
	RuntimeID                  string                  `json:"runtimeID,omitempty"`
	AgentID                    string                  `json:"agentID,omitempty"`
	Isolation                  string                  `json:"isolation"`
	Image                      string                  `json:"image"`
	GuestProfile               string                  `json:"guestProfile,omitempty"`
	CPUs                       int                     `json:"cpus,omitempty"`
	MemoryMB                   int                     `json:"memoryMB,omitempty"`
	PortsConfigured            bool                    `json:"portsConfigured,omitempty"`
	Ports                      []plugin.PortMapping    `json:"ports,omitempty"`
	LocalModelPort             int                     `json:"localModelPort,omitempty"`
	NetworkMode                string                  `json:"networkMode,omitempty"`
	NetworkAllowedDestinations []string                `json:"networkAllowedDestinations,omitempty"`
	ConfigRevision             string                  `json:"configRevision"`
	CredentialRev              string                  `json:"credentialRev,omitempty"`
	CredentialGen              CredentialGenJSON       `json:"credentialGen,omitempty"`
	BoundCredentials           []string                `json:"boundCredentials,omitempty"`
	BoundRecords               []BoundCredentialRecord `json:"boundRecords,omitempty"`
	Pending                    []string                `json:"pending,omitempty"`
}

// InstanceStateDir returns the host state directory scoped to one instance.
func InstanceStateDir(stateDir, instance string) string {
	if strings.TrimSpace(stateDir) == "" {
		stateDir = DefaultStateDir()
	}
	return filepath.Join(stateDir, "instances", instance)
}

// InstanceStatePath returns the path to an instance's reconcile.json file.
func InstanceStatePath(stateDir, instance string) string {
	return filepath.Join(InstanceStateDir(stateDir, instance), "reconcile.json")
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
	if len(st.BoundRecords) > 0 {
		matchedAny := false
		matchedThisStore := false
		var envs []string
		for _, rec := range st.BoundRecords {
			if rec.Entry != entry {
				continue
			}
			matchedAny = true
			if store == "" || rec.Store == "" || rec.Store == store {
				matchedThisStore = true
				if rec.GuestEnv != "" {
					envs = append(envs, rec.GuestEnv)
				}
				if rec.Provider {
					affectsInference = true
				}
			}
		}
		if matchedAny {
			if !matchedThisStore {
				return VerdictOther, nil, false
			}
			if len(envs) == 0 {
				envs = fallbackEnvs
			}
			return VerdictThisStore, dedupeStrings(envs), affectsInference
		}
		// Persisted structured records exist and do not reference entry at all:
		// this instance either used another entry or resolved from env.
		if !containsString(st.BoundCredentials, PendingBoundEntry) {
			return VerdictOther, nil, false
		}
		return VerdictPending, dedupeStrings(fallbackEnvs), false
	}

	// Legacy string markers ("entry", "entry@store", "entry@store#binding", "?@?").
	if len(st.BoundCredentials) == 0 {
		return VerdictOther, nil, false
	}
	hasPending := false
	matchedAny := false
	matchedThisStore := false
	var matchedBindings []string
	for _, raw := range st.BoundCredentials {
		if raw == PendingBoundEntry {
			hasPending = true
			continue
		}
		recEntry, recStore, recBinding, legacyBare := parseLegacyBoundMarker(raw)
		if recEntry != entry {
			continue
		}
		matchedAny = true
		if legacyBare || store == "" || recStore == "" || recStore == store {
			matchedThisStore = true
			if recBinding != "" {
				matchedBindings = append(matchedBindings, recBinding)
			}
		}
	}
	if matchedAny {
		if !matchedThisStore {
			return VerdictOther, nil, false
		}
		envs := append([]string(nil), fallbackEnvs...)
		for _, b := range matchedBindings {
			if env := legacyGuestEnvForKind(b); env != "" {
				envs = append(envs, env)
				if b == "openai-compatible" || b == "mistral" {
					affectsInference = true
				}
			}
		}
		return VerdictThisStore, dedupeStrings(envs), affectsInference
	}
	if hasPending {
		return VerdictPending, dedupeStrings(fallbackEnvs), false
	}
	return VerdictOther, nil, false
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
