package codebox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
)

// This file implements the P09 binding model: named credentials bound into a
// Microsandbox guest through the secret proxy. The central invariant is that
// no raw credential value is ever persisted — not in the runtime's host
// database, not in the guest environment, not in codebox's state files.
// Values are resolved immediately before the runtime operation that needs
// them and handed to the SDK through a host environment reference
// ({"kind":"env","var":...}), which the runtime re-reads from the codebox
// process environment at apply/boot time.

// msbSecretBinding describes one credential bound into a guest through the
// secret proxy. It deliberately carries no value: metadata only.
type msbSecretBinding struct {
	// Kind is the credential store kind the value resolves from.
	Kind CredentialKind
	// GuestEnv is the variable name the guest sees. Microsandbox exposes the
	// secret *placeholder* under this name; the real value is swapped in at
	// the network boundary for AllowHosts only.
	GuestEnv string
	// Placeholder is the value exposed to guest processes and matched by the
	// proxy. Empty uses the runtime default ($MSB_<GuestEnv>); project-scoped
	// application secrets can set a stable, collision-resistant placeholder.
	Placeholder string
	// HostEnv is the host-side transport variable the env reference resolves
	// from. It is namespaced under CODEBOX_ and exists only for the
	// duration of an SDK call (see withHostSecrets), so a dedicated name —
	// never the user's own variable — avoids clobbering anything.
	HostEnv string
	// AllowHosts are the only hosts that ever receive the real value. Hosts
	// are disjoint across bindings (validateSecretBindings), so one binding's
	// credential can never be substituted toward another binding's
	// destination.
	AllowHosts []string
	// AllowPlaceholderFor lists hosts that may receive the unchanged, inert
	// placeholder (never the real secret) when substitution does not apply.
	// Used so GITHUB_TOKEN's placeholder in agent tool outputs or prompts does
	// not trigger a proxy 403 when sent to configured inference providers (#509).
	AllowPlaceholderFor []string
	// Optional bindings are inert until the project approves them explicitly
	// (host-local bindings.json); global storage alone never binds.
	Optional bool
	// Provider marks a binding that carries an inference-platform key. Its
	// value resolves from the platform's own credential entry, and it is
	// required whenever its platform is configured.
	Provider bool
	// ProviderID is the unique provider instance ID (e.g. "openai-compatible",
	// "openrouter") for provider bindings so multiple instances of the same
	// kind resolve independently.
	ProviderID string
	// Project is set for a Phase 2 project-secret binding: it names the
	// imported entry the value comes from. Nil for the built-in bindings.
	Project *ProjectBindingRef
}

// ProjectBindingRef identifies a project-scoped binding beyond the shared
// binding metadata: which imported entry feeds it and by which opaque store
// reference. It carries no value and no destination list of its own; those
// live in the binding record the user approved.
type ProjectBindingRef struct {
	Profile   string
	Component string
	Name      string
	Reference string
}

// msbSecretBootstrapValue is the non-secret sentinel the create path
// registers for each binding. The SDK's create surface only accepts inline
// values (the env-reference form exists on the modify surface only), so the
// sandbox is created with this inert value and every binding is rotated to
// its host env reference immediately after creation, before the start script
// runs. A failed rotation removes the sandbox rather than leaving the
// sentinel behind; the value itself is recognizable and grants nothing.
const msbSecretBootstrapValue = "$MSB_BOOTSTRAP_UNSET"

// msbSecretBindings is the registry of credentials codebox can bind into a
// Microsandbox guest. Provider bindings are required; GitHub and Context7 are
// optional and gated on explicit per-project approval.
func msbSecretBindings() []msbSecretBinding {
	return msbSecretBindingsFor(nil)
}

// msbSecretBindingsFor is msbSecretBindings for an explicit platform set.
// Each configured platform contributes one required binding whose only
// allowed destination is that platform's host; GitHub and Context7 stay
// optional and project-approved.
func msbSecretBindingsFor(providers []InferenceProvider) []msbSecretBinding {
	resolved := providers
	if len(resolved) == 0 {
		resolved, _ = ResolveProviders(nil)
	}
	out := make([]msbSecretBinding, 0, len(resolved)+2)
	githubHosts := []string{"github.com", "api.github.com", "raw.githubusercontent.com"}
	githubHostSet := map[string]bool{
		"github.com":                true,
		"api.github.com":            true,
		"raw.githubusercontent.com": true,
	}
	placeholderSeen := map[string]bool{}
	var githubPlaceholderHosts []string
	for _, p := range resolved {
		if p.NoKey {
			continue
		}
		out = append(out, msbSecretBinding{
			Kind:       p.CredentialKind,
			GuestEnv:   p.APIKeyEnv,
			HostEnv:    "CODEBOX_HOST_" + p.APIKeyEnv,
			AllowHosts: []string{p.Host},
			Provider:   true,
			ProviderID: p.InstanceID(),
		})
		if p.Host != "" && !githubHostSet[p.Host] && !placeholderSeen[p.Host] {
			placeholderSeen[p.Host] = true
			githubPlaceholderHosts = append(githubPlaceholderHosts, p.Host)
		}
	}
	sort.Strings(githubPlaceholderHosts)
	return append(out,
		msbSecretBinding{
			Kind:                CredentialGithub,
			GuestEnv:            "GITHUB_TOKEN",
			HostEnv:             "CODEBOX_HOST_GITHUB_TOKEN",
			AllowHosts:          githubHosts,
			AllowPlaceholderFor: githubPlaceholderHosts,
			Optional:            true,
		},
		msbSecretBinding{
			Kind:       CredentialContext7,
			GuestEnv:   "CONTEXT7_API_KEY",
			HostEnv:    "CODEBOX_HOST_CONTEXT7_API_KEY",
			AllowHosts: []string{"context7.com"},
			Optional:   true,
		},
	)
}

// bindingForKind returns the registered binding for a kind, or false.
func bindingForKind(kind CredentialKind) (msbSecretBinding, bool) {
	for _, b := range msbSecretBindings() {
		if b.Kind == kind {
			return b, true
		}
	}
	// Platforms are only registered in the binding set when they are
	// configured, but revocation and guest-variable lookup must still resolve
	// their names on a host whose settings no longer list them.
	switch kind {
	case CredentialMistral:
		return msbSecretBinding{Kind: kind, GuestEnv: MistralAPIKeyEnv, HostEnv: "CODEBOX_HOST_" + MistralAPIKeyEnv, Provider: true, ProviderID: string(ProviderMistral)}, true
	case CredentialOpenAICompatible:
		return msbSecretBinding{Kind: kind, GuestEnv: OpenAICompatibleAPIKeyEnv, HostEnv: "CODEBOX_HOST_" + OpenAICompatibleAPIKeyEnv, Provider: true, ProviderID: string(ProviderOpenAICompatible)}, true
	}
	return msbSecretBinding{}, false
}

// bindingForHostEnv returns the registered binding whose host transport
// variable matches hostEnv, covering every known kind and multi-instance
// provider transport variable. It is the recovery path's inverse of
// CODEBOX_HOST_ naming: a persisted sandbox records the host variables it was
// created with, and recovery must resolve whichever platform created them
// whether or not that platform is configured any longer.
func bindingForHostEnv(hostEnv string) (msbSecretBinding, bool) {
	for _, b := range msbSecretBindings() {
		if b.HostEnv == hostEnv {
			return b, true
		}
	}
	if b, ok := bindingForKind(CredentialMistral); ok && b.HostEnv == hostEnv {
		return b, true
	}
	if b, ok := bindingForKind(CredentialOpenAICompatible); ok && b.HostEnv == hostEnv {
		return b, true
	}
	if strings.HasPrefix(hostEnv, "CODEBOX_HOST_") {
		guestEnv := strings.TrimPrefix(hostEnv, "CODEBOX_HOST_")
		if IsProviderAPIKeyEnv(guestEnv) {
			var providerID string
			if strings.HasPrefix(guestEnv, "CODEBOX_PROVIDER_") && strings.HasSuffix(guestEnv, "_API_KEY") {
				providerID = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(guestEnv, "CODEBOX_PROVIDER_"), "_API_KEY"))
			}
			return msbSecretBinding{
				Kind:       CredentialOpenAICompatible,
				GuestEnv:   guestEnv,
				HostEnv:    hostEnv,
				Provider:   true,
				ProviderID: providerID,
			}, true
		}
	}
	return msbSecretBinding{}, false
}

// BindingInfo is the display form of a registered binding, for the CLI. It
// carries no value, only the binding's metadata.
type BindingInfo struct {
	Kind       CredentialKind
	GuestEnv   string
	AllowHosts []string
	Optional   bool
}

// RegisteredBindings lists every credential binding codebox can proxy into
// a guest, in registry order.
func RegisteredBindings() []BindingInfo {
	registered := msbSecretBindings()
	out := make([]BindingInfo, len(registered))
	for i, b := range registered {
		out[i] = BindingInfo{
			Kind:       b.Kind,
			GuestEnv:   b.GuestEnv,
			AllowHosts: append([]string(nil), b.AllowHosts...),
			Optional:   b.Optional,
		}
	}
	return out
}

// validateSecretBindings checks the structural invariants the proxy relies
// on: distinct guest variables, disjoint allowed hosts (a host reachable by
// two bindings could receive either credential), and real DNS names.
func validateSecretBindings(bindings []msbSecretBinding) error {
	guestEnvs := map[string]CredentialKind{}
	hostFor := map[string]CredentialKind{}
	for _, b := range bindings {
		if b.GuestEnv == "" || b.HostEnv == "" {
			return fmt.Errorf("liaison %s : les noms de variables de la sandbox et du poste sont requis", b.Kind)
		}
		if prev, dup := guestEnvs[b.GuestEnv]; dup {
			return fmt.Errorf("les liaisons %s et %s partagent la variable de sandbox %s", prev, b.Kind, b.GuestEnv)
		}
		guestEnvs[b.GuestEnv] = b.Kind
		if len(b.AllowHosts) == 0 {
			return fmt.Errorf("liaison %s : au moins un hôte autorisé est requis", b.Kind)
		}
		allowSet := make(map[string]bool, len(b.AllowHosts))
		for _, host := range b.AllowHosts {
			if !isDNSName(host) {
				return fmt.Errorf("liaison %s : %q n'est pas un nom DNS", b.Kind, host)
			}
			if prev, dup := hostFor[host]; dup {
				return fmt.Errorf("les liaisons %s et %s autorisent toutes deux l'hôte %s : un identifiant ne doit avoir qu'une seule destination", prev, b.Kind, host)
			}
			hostFor[host] = b.Kind
			allowSet[host] = true
		}
		for _, host := range b.AllowPlaceholderFor {
			if !isDNSName(host) {
				return fmt.Errorf("liaison %s : l'hôte de passage du marqueur %q n'est pas un nom DNS", b.Kind, host)
			}
			if allowSet[host] {
				return fmt.Errorf("liaison %s : l'hôte %s figure à la fois dans les destinations substituées et dans les hôtes de passage du marqueur", b.Kind, host)
			}
		}
	}
	return nil
}

// isDNSName reports whether host is a plausible DNS name: dot-separated
// labels of letters, digits and hyphens, no leading or trailing hyphen, at
// least one dot. Wildcards and schemes are rejected.
func isDNSName(host string) bool {
	if !strings.Contains(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

// bindingSource records how a binding's value was obtained — never the value
// itself. The source participates in the binding-set revision and in the
// persisted BoundCredentials list, where it decides what revocation can
// reach.
type bindingSource string

const (
	// bindingSourceStore: the value came from the P08 credential store (via
	// credentialRef, approval, or the default provider entry).
	bindingSourceStore bindingSource = "store"
	// bindingSourceEnv: the value came from a provider API key environment
	// variable. Env-sourced credentials cannot be revoked through the
	// store; the variable itself is the credential.
	bindingSourceEnv bindingSource = "env"
	// bindingSourceInert: no credential is available, so the inert sentinel is
	// published for the boot. Recovery uses it for a persisted optional binding
	// that must be satisfied to start the sandbox but whose credential is gone;
	// nothing is granted. Start does not need it, because ModifyNextStart drops
	// a registration absent from the desired set.
	bindingSourceInert bindingSource = "inert"
)

// credentialReader reads a stored credential and reports which store
// answered. It is the seam through which both resolution and revocation
// touch the stores, so tests can drive every source without a real keychain.
type credentialReader func(ctx context.Context, kind CredentialKind, from string) (value, store string, err error)

// NormalizeCredentialStoreScope maps a CLI or config credential-store plugin ID
// onto the internal store scope ("native" for OS keyrings, "file" for the
// consented file fallback, or "" for the default recorded / native-then-file
// lookup chain). Unknown non-empty identifiers are returned verbatim so callers
// fail closed.
func NormalizeCredentialStoreScope(storeID string) string {
	switch strings.TrimSpace(storeID) {
	case "":
		return ""
	case "file":
		return "file"
	case "native", "keychain", "secret-service", "credential-manager", "wincred":
		return "native"
	default:
		return strings.TrimSpace(storeID)
	}
}

// readStoredWith reads kind from the requested store only: "native" (or a
// native plugin ID such as "keychain", "secret-service", "wincred") is the
// OS-native store, "file" the consented fallback, "" the normal order (recorded
// file pin or native, then fallback). It returns the store that answered. An
// explicit native selection bypasses any recorded file-store pin and never
// falls back silently to the file store.
func readStoredWith(ctx context.Context, kind CredentialKind, from string) (string, string, error) {
	readers := credentialStoreReadersFn()
	switch NormalizeCredentialStoreScope(from) {
	case "native":
		v, err := readers.native(ctx, kind)
		if err != nil {
			return "", "", err
		}
		return v, "native", nil
	case "file":
		v, err := readers.file(ctx, kind)
		if errors.Is(err, ErrFileStoreAbsent) || errors.Is(err, ErrFileStoreNotConsented) {
			return "", "", ErrCredentialNotFound
		}
		if err != nil {
			return "", "", err
		}
		return v, "file", nil
	case "":
		return readStoredCredential(ctx, kind)
	default:
		return "", "", fmt.Errorf("trousseau d'identifiants inconnu %q", from)
	}
}

// readStoredWithNative is readStoredCredential with both stores injected, so
// the no-silent-fallback contract can be pinned without a real keychain.
func readStoredWithNative(ctx context.Context, kind CredentialKind, native, fileStore func(context.Context, CredentialKind) (string, error)) (string, string, error) {
	if v, err := native(ctx, kind); err == nil {
		return v, "native", nil
	} else if !isNotFound(err) {
		// Locked, denied, corrupt, unavailable: hard errors. The fallback
		// file may hold a different credential exactly when the expected one
		// cannot be verified, so binding it silently is forbidden.
		return "", "", err
	}
	if v, err := fileStore(ctx, kind); err == nil {
		return v, "file", nil
	} else if !isNotFound(err) && !errors.Is(err, ErrFileStoreAbsent) && !errors.Is(err, ErrFileStoreNotConsented) {
		return "", "", err
	}
	return "", "", ErrCredentialNotFound
}

// resolvedBinding is a binding plus its value at operation time. The value
// field must never be persisted, logged, or passed to the SDK spec: it only
// ever transits through withHostSecrets.
type resolvedBinding struct {
	msbSecretBinding
	source bindingSource
	value  string
	// store names which credential store the value came from ("native" or
	// "file"; empty for env-sourced). It is metadata, not a secret, and it is
	// what makes `auth remove --fallback` revoke only the instances bound to
	// that store.
	store string
	// entry is the credential-store entry name the value was read from, when
	// it is not the binding's own kind. A provider binding fed by
	// `credentialRef: "github"` is guest binding OPENAI_COMPATIBLE_API_KEY
	// resolved from store entry "github": revocation addresses entries, so it
	// must know which entry to match and which guest binding that entry fed.
	entry string
}

// storeEntry is the credential-store entry a resolved binding addresses:
// the explicit entry name when set (a credentialRef), otherwise the kind.
func (r resolvedBinding) storeEntry() string {
	if r.Project != nil {
		// A project binding always resolves from its opaque index reference,
		// never from a credentialRef or a kind.
		return r.Project.Reference
	}
	if r.entry != "" {
		return r.entry
	}
	return string(r.Kind)
}

// projectIdentity is the non-secret descriptor of a project-secret binding,
// empty for a built-in binding. It participates in the binding-set revision so
// approving, moving or dropping a project binding refreshes the runtime.
func (r resolvedBinding) projectIdentity() string {
	if r.Project == nil {
		return ""
	}
	return r.Project.Profile + "\x00" + r.Project.Component + "\x00" + r.Project.Name + "\x00" + r.Project.Reference
}

// storeGenerationOf builds the composite rotation marker for the binding
// set: every store-sourced binding's entry, store and generation, sorted and
// joined. Inspecting only the first store-sourced binding would hide a
// rotation of any later one (an approved GitHub token rotated while a provider
// is first in the registry), leaving a healthy instance on the no-op path with
// the old token. The marker is non-secret by construction — counters and
// names, never anything derived from a value.
func storeGenerationOf(fs FS, stateDir string, bindings []resolvedBinding) string {
	var parts []string
	for _, b := range bindings {
		if b.source != bindingSourceStore {
			continue
		}
		entry := b.storeEntry()
		gen := ""
		// The generation source follows the store the binding resolved from.
		// Reading the file store's counter for a native-sourced binding would
		// let a stale fallback generation (entries survive Remove) mask a
		// native rotation: the composite would not move and a healthy
		// instance would keep serving the old credential.
		if b.store == "file" {
			if fstore, err := NewFileCredentialStore(); err == nil {
				if g, gerr := fstore.Generation(context.Background(), CredentialKind(entry)); gerr == nil {
					gen = g
				}
			}
		}
		if gen == "" {
			if n, nerr := credentialGenerationIn(fs, stateDir, CredentialKind(entry)); nerr == nil {
				gen = strconv.Itoa(n)
			}
		}
		parts = append(parts, entry+"@"+b.store+":"+gen)
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

// metadata drops the value and source, for the SDK-facing spec.
func (r resolvedBinding) metadata() msbSecretBinding { return r.msbSecretBinding }

// bindingsMetadata strips values from a resolved set, for the SDK spec. The
// spec crossing into msbCreateOptions/ModifyOptions is the structural
// guarantee that no secret value can appear in a persisted config or an SDK
// error dump.
func bindingsMetadata(bindings []resolvedBinding) []msbSecretBinding {
	out := make([]msbSecretBinding, len(bindings))
	for i, b := range bindings {
		out[i] = b.metadata()
	}
	return out
}

// bindingsRevision hashes the non-secret descriptor of a binding set: kind,
// source, guest variable, placeholder, allowed hosts, and — for store-sourced
// bindings — the store entry and the store it was read from. Values are
// excluded by construction, so the revision is safe to persist; a value
// rotation within an unchanged set does not move it (rotation applies at the
// next boot, which re-resolves the reference).
//
// Including the store matters: when both stores hold the same entry, losing
// the native one changes nothing but which store answers, so a revision that
// hashed only the generic "store" source would match and a healthy running
// instance would take the no-op path, never rebinding from the fallback.
func bindingsRevision(bindings []resolvedBinding) string {
	h := sha256.New()
	_, _ = h.Write([]byte("cb-bindings-v1"))
	_, _ = h.Write([]byte{0})
	sorted := make([]resolvedBinding, len(bindings))
	copy(sorted, bindings)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Kind < sorted[j].Kind })
	for _, b := range sorted {
		hosts := append([]string(nil), b.AllowHosts...)
		sort.Strings(hosts)
		placeholderHosts := append([]string(nil), b.AllowPlaceholderFor...)
		sort.Strings(placeholderHosts)
		parts := append([]string{string(b.Kind), string(b.source), b.GuestEnv, b.Placeholder, b.store, b.storeEntry(), b.projectIdentity()}, hosts...)
		for _, host := range placeholderHosts {
			parts = append(parts, "placeholder-for:"+host)
		}
		for _, part := range parts {
			_, _ = h.Write([]byte(part))
			_, _ = h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// boundStoreEntry is one persisted record of a store-sourced binding:
// "entry@store#binding". The entry is the credential-store entry the value
// came from (usually the kind, but a credentialRef can name another), the
// store is where it was read, and the binding is the guest secret it fed.
// Revocation addresses entries, so it needs all three: which entry to match,
// which store to edit, and which guest binding to drop.
type boundStoreEntry struct {
	Entry   string
	Store   string
	Binding CredentialKind
}

func formatBoundStoreEntry(e boundStoreEntry) string {
	return e.Entry + "@" + e.Store + "#" + string(e.Binding)
}

// projectBindingGuestEnvs lists the guest variables of the project-secret
// bindings in a resolved set, sorted. InstanceState persists it so a later
// run can unregister a binding whose approval was lifted.
func projectBindingGuestEnvs(bindings []resolvedBinding) []string {
	var out []string
	for _, b := range bindings {
		if b.Project != nil {
			out = append(out, b.GuestEnv)
		}
	}
	sort.Strings(out)
	return out
}

// boundRecordForm distinguishes the persisted record generations, because
// each carries a different amount of knowledge about a binding's origin.
type boundRecordForm int

const (
	// boundRecordPending is the "?" marker: a store-sourced value may exist
	// but nothing about it is known.
	boundRecordPending boundRecordForm = iota
	// boundRecordLegacy is the original bare "entry": the store is unknown,
	// so the record's entry name is all there is to go on.
	boundRecordLegacy
	// boundRecordInterim is "entry@store": no binding recorded, so the entry
	// fed the guest binding of the same name.
	boundRecordInterim
	// boundRecordFull is "entry@store#binding": complete.
	boundRecordFull
)

// parseBoundStoreEntry reads a persisted record into its parts. Every record
// names the credential-store entry the value came from; the store and the
// guest binding it fed are known only in the newer forms.
func parseBoundStoreEntry(record string) (boundStoreEntry, boundRecordForm) {
	if record == pendingBoundEntry {
		return boundStoreEntry{}, boundRecordPending
	}
	entry, rest, hasStore := strings.Cut(record, "@")
	if entry == "" {
		return boundStoreEntry{}, boundRecordPending
	}
	if !hasStore || rest == "" || entry == "?" || rest == "?" {
		return boundStoreEntry{Entry: entry, Binding: CredentialKind(entry)}, boundRecordLegacy
	}
	store, binding, hasBinding := strings.Cut(rest, "#")
	if store == "" {
		return boundStoreEntry{}, boundRecordPending
	}
	if !hasBinding || binding == "" {
		return boundStoreEntry{Entry: entry, Store: store, Binding: CredentialKind(entry)}, boundRecordInterim
	}
	return boundStoreEntry{Entry: entry, Store: store, Binding: CredentialKind(binding)}, boundRecordFull
}

// bindingID returns the persisted binding identifier written after '#' in
// InstanceState.BoundCredentials. Standard bindings use their CredentialKind
// (e.g. "openai-compatible", "mistral", "github"), while custom multi-instance
// providers whose guest variable is CODEBOX_PROVIDER_<ID>_API_KEY persist that
// exact guest variable so revocation and recovery target the right proxy
// registration without colliding with the default openai-compatible binding.
func (b msbSecretBinding) bindingID() CredentialKind {
	if b.Provider && b.GuestEnv != "" {
		if def, ok := bindingForKind(b.Kind); !ok || def.GuestEnv != b.GuestEnv {
			return CredentialKind(b.GuestEnv)
		}
	}
	return b.Kind
}

// storeBoundEntries lists a resolved set's store-sourced bindings, sorted.
// It is what InstanceState.BoundCredentials persists. Revocation can only
// reach store-bound credentials (an env-sourced value is not codebox's to
// revoke), and it must target both the store and the entry the value was
// read from — a native and a fallback entry can both exist, and a
// credentialRef can make a provider binding come from a differently-named
// entry.
func storeBoundEntries(bindings []resolvedBinding) []string {
	var out []string
	for _, b := range bindings {
		if b.source == bindingSourceStore {
			out = append(out, formatBoundStoreEntry(boundStoreEntry{
				Entry:   b.storeEntry(),
				Store:   b.store,
				Binding: b.bindingID(),
			}))
		}
	}
	sort.Strings(out)
	return out
}

// pendingBoundEntry is the placeholder written to BoundCredentials for an
// instance whose binding set could not be resolved at apply time (e.g. the
// credential was absent). It means "a store-sourced value may be persisted
// by an earlier apply; do not skip its revocation". Every real entry has a
// store suffix, so the marker cannot collide with one.
const pendingBoundEntry = "?@?"

// entryVerdicts reports what a persisted BoundCredentials list says about a
// credential-store entry being edited, across every record for that entry.
// One entry can feed several guest bindings at once — `credentialRef:
// "github"` with the GitHub binding approved records both
// `github@native#openai-compatible` and `github@native#github` — so the
// verdict collects every binding rather than stopping at the first record.
//
// A record naming the entry in this store contributes its guest binding;
// naming it in the other store is a known "elsewhere"; a legacy bare record
// (no store) means the store being edited cannot be ruled out. Records for
// other entries are ignored. known is false when no record mentions the entry.
//
// An empty store means the normal lookup order (native, then fallback): a
// removal on that path addresses whichever store answered, so any store in
// the records matches.
func entryVerdicts(bound []string, entry, store string) (verdict bindingVerdict, bindings []CredentialKind, known bool) {
	verdict = bindingOther
	for _, record := range bound {
		parsed, form := parseBoundStoreEntry(record)
		if form == boundRecordPending || parsed.Entry != entry {
			continue
		}
		known = true
		switch form {
		case boundRecordLegacy:
			// No store recorded: the store being edited cannot be ruled out.
			verdict = bindingThisStore
			bindings = appendUniqueKind(bindings, parsed.Binding)
		case boundRecordInterim, boundRecordFull:
			if store == "" || parsed.Store == store {
				verdict = bindingThisStore
				bindings = appendUniqueKind(bindings, parsed.Binding)
			}
			// A record naming the other store contributes no binding here
			// and does not flip the verdict to ThisStore.
		}
	}
	if !known {
		return bindingThisStore, nil, false
	}
	return verdict, bindings, known
}

func appendUniqueKind(list []CredentialKind, kind CredentialKind) []CredentialKind {
	for _, k := range list {
		if k == kind {
			return list
		}
	}
	return append(list, kind)
}

// placeholderFor returns the exact value the runtime exposes in the guest for
// a secret registered under envVar: default_placeholder(env_var) = "$MSB_" +
// env_var. Only this exact value marks a protected secret; a prefix match
// would let a real credential starting with "$MSB_" pass as a placeholder.
func placeholderFor(envVar string) string { return "$MSB_" + envVar }

// readStoredCredential reads kind from the credential store: the native
// store first, then the consented file fallback when the native store
// reports not-found. A failing native store (unavailable, locked, denied,
// corrupt) is a hard error, never a silent fallback: the fallback file may
// hold a stale or different credential precisely when the expected one
// cannot be verified, and the runtime must not start a sandbox on it without
// the reason being surfaced.
//
// A completed write can record the store it used (see credentials_recorded.go).
// When that record names the file store, the read answers from it directly
// rather than probing a native adapter that may be unreachable — the consent
// decision was already made, and a D-Bus-less host would otherwise fail to read
// a value the user deliberately stored there. Nothing else changes: a native
// not-found still continues to the fallback, and a native failure is still a
// hard error when no record pins the file store.
//
// The returned store name records which store answered, so the caller can
// persist it: revocation must target the store it was read from.
//
// The state directory and the store adapters are seams (the same pattern as
// stdinIsTTYFn) because both are host state: a test that used the real keychain
// would pass or fail on what the developer's machine happens to hold.
var credentialStateDirFn = DefaultStateDir
var credentialStoreReadersFn = defaultCredentialStoreReaders

func readStoredCredential(ctx context.Context, kind CredentialKind) (string, string, error) {
	return readStoredCredentialIn(ctx, kind, credentialStateDirFn(), credentialStoreReadersFn())
}

// ResolveOpenAICompatible is the exported form of resolveOpenAICompatible, for
// the CLI's catalogue validation. It never exposes the value beyond the return.
func ResolveOpenAICompatible(ctx context.Context, cfg Config, from string) (string, bindingSource, string, string, error) {
	return resolveOpenAICompatible(ctx, cfg, from)
}

// ReadStoredCredential is the exported form of readStoredCredential, for the
// CLI's status reporting. It never exposes the value beyond the return.
func ReadStoredCredential(ctx context.Context, kind CredentialKind) (string, error) {
	v, _, err := readStoredCredential(ctx, kind)
	return v, err
}

// ReadStoredCredentialFrom reads kind from a specific store scope ("native",
// "file", or empty for the default lookup order).
func ReadStoredCredentialFrom(ctx context.Context, kind CredentialKind, from string) (string, error) {
	v, _, err := readStoredWith(ctx, kind, from)
	return v, err
}

// resolveOpenAICompatible applies the default OpenAI-compatible credential
// precedence chain: an explicit credentialRef (CODEBOX_CREDENTIAL_REF > project
// manifest > user settings), then OPENAI_COMPATIBLE_API_KEY environment, then
// the stored openai-compatible credential. A credentialRef that names a
// missing credential is a hard error: the user asked for that exact
// credential.
func resolveOpenAICompatible(ctx context.Context, cfg Config, from string) (string, bindingSource, string, string, error) {
	return resolveOpenAICompatibleWith(readStoredWith, ctx, cfg, from)
}

// persistedEntryForBinding returns the unique store entry recorded for a
// guest binding. Ambiguous or legacy incomplete records deliberately return
// empty, allowing the caller to retain its legacy fixed-entry behavior.
func persistedEntryForBinding(records []string, binding CredentialKind) string {
	found := ""
	for _, record := range records {
		parsed, form := parseBoundStoreEntry(record)
		if form != boundRecordFull || parsed.Binding != binding {
			continue
		}
		if found != "" && found != parsed.Entry {
			return ""
		}
		found = parsed.Entry
	}
	return found
}

// resolveOpenAICompatibleWith is resolveOpenAICompatible over an injected
// reader, so tests can exercise the precedence chain and store scoping without
// a real credential store.
func resolveOpenAICompatibleWith(read credentialReader, ctx context.Context, cfg Config, from string) (value string, source bindingSource, store, entry string, err error) {
	if ref := strings.TrimSpace(cfg.CredentialRef); ref != "" {
		v, s, rerr := read(ctx, CredentialKind(ref), from)
		if rerr != nil {
			return "", "", "", "", fmt.Errorf("credentialRef %q : %w (enregistrez-la avec 'codebox auth add %s', ou corrigez la référence)", ref, rerr, ref)
		}
		return v, bindingSourceStore, s, ref, nil
	}
	if v := strings.TrimSpace(cfg.APIKey); v != "" {
		return v, bindingSourceEnv, "", "", nil
	}
	v, s, rerr := read(ctx, CredentialOpenAICompatible, from)
	if rerr == nil {
		return v, bindingSourceStore, s, string(CredentialOpenAICompatible), nil
	}
	if !isNotFound(rerr) {
		return "", "", "", "", rerr
	}
	return "", "", "", "", fmt.Errorf("%w: aucun identifiant compatible OpenAI trouvé : exportez %s dans l'environnement, ou enregistrez-en un avec 'codebox auth add openai-compatible'", ErrCredentialNotFound, OpenAICompatibleAPIKeyEnv)
}

// resolveProviderWith resolves one inference platform's key. An explicit
// provider reference wins over environment and legacy fixed entries; a missing
// or destination-mismatched reference is a hard error. CODEBOX_CREDENTIAL_REF
// retains highest precedence for the OpenAI-compatible platform when set in
// the host environment, subject to the same host-binding validation.
func resolveProviderWith(read credentialReader, ctx context.Context, cfg Config, provider InferenceProvider, from string) (value string, source bindingSource, store, entry string, err error) {
	if provider.NoKey {
		return "", "", "", "", nil
	}
	if provider.Kind == ProviderOpenAICompatible {
		if provider.InstanceID() != string(ProviderOpenAICompatible) || (provider.APIKeyEnv != "" && provider.APIKeyEnv != OpenAICompatibleAPIKeyEnv) {
			if ref := strings.TrimSpace(provider.CredentialRef); ref != "" {
				if err := ValidateProviderCredentialRef(provider, ref); err != nil {
					return "", "", "", "", err
				}
				v, s, rerr := read(ctx, CredentialKind(ref), from)
				if rerr != nil {
					return "", "", "", "", fmt.Errorf("credentialRef %q pour %s : %w ; reconfigurez cette plateforme avec 'codebox init'", ref, provider.InstanceID(), rerr)
				}
				return v, bindingSourceStore, s, ref, nil
			}
			if provider.APIKeyEnv != "" {
				if v := strings.TrimSpace(os.Getenv(provider.APIKeyEnv)); v != "" {
					return v, bindingSourceEnv, "", "", nil
				}
			}
			hostRef := ProviderCredentialRef(provider)
			if ValidateProviderCredentialRef(provider, hostRef) == nil {
				v, s, rerr := read(ctx, CredentialKind(hostRef), from)
				if rerr == nil {
					return v, bindingSourceStore, s, hostRef, nil
				}
				if !isNotFound(rerr) {
					return "", "", "", "", rerr
				}
			}
			return "", "", "", "", fmt.Errorf("%w: aucun identifiant trouvé pour %s : exportez %s dans l'environnement, ou enregistrez-en un avec 'codebox auth add %s'", ErrCredentialNotFound, provider.InstanceID(), provider.APIKeyEnv, hostRef)
		}
		if strings.TrimSpace(os.Getenv("CODEBOX_CREDENTIAL_REF")) != "" && strings.TrimSpace(cfg.CredentialRef) != "" {
			if err := ValidateProviderCredentialRef(provider, cfg.CredentialRef); err != nil {
				return "", "", "", "", err
			}
			return resolveOpenAICompatibleWith(read, ctx, cfg, from)
		}
		if ref := strings.TrimSpace(provider.CredentialRef); ref != "" {
			if err := ValidateProviderCredentialRef(provider, ref); err != nil {
				return "", "", "", "", err
			}
			v, s, rerr := read(ctx, CredentialKind(ref), from)
			if rerr != nil {
				return "", "", "", "", fmt.Errorf("credentialRef %q pour %s : %w ; reconfigurez cette plateforme avec 'codebox init'", ref, provider.Kind, rerr)
			}
			return v, bindingSourceStore, s, ref, nil
		}
		if ref := strings.TrimSpace(cfg.CredentialRef); ref != "" {
			if err := ValidateProviderCredentialRef(provider, ref); err != nil {
				return "", "", "", "", err
			}
			return resolveOpenAICompatibleWith(read, ctx, cfg, from)
		}
		if strings.TrimSpace(cfg.APIKey) != "" {
			return resolveOpenAICompatibleWith(read, ctx, cfg, from)
		}
		if v := strings.TrimSpace(os.Getenv(provider.APIKeyEnv)); v != "" {
			return v, bindingSourceEnv, "", "", nil
		}
		v, s, rerr := read(ctx, provider.CredentialKind, from)
		if rerr == nil {
			return v, bindingSourceStore, s, string(provider.CredentialKind), nil
		}
		if !isNotFound(rerr) {
			return "", "", "", "", rerr
		}
		return "", "", "", "", fmt.Errorf("%w: aucun identifiant %s trouvé : exportez %s dans l'environnement, ou enregistrez-en un avec 'codebox auth add %s'", ErrCredentialNotFound, provider.CredentialKind, provider.APIKeyEnv, provider.CredentialKind)
	}
	if ref := strings.TrimSpace(provider.CredentialRef); ref != "" {
		if err := ValidateProviderCredentialRef(provider, ref); err != nil {
			return "", "", "", "", err
		}
		v, s, rerr := read(ctx, CredentialKind(ref), from)
		if rerr != nil {
			return "", "", "", "", fmt.Errorf("credentialRef %q pour %s : %w ; reconfigurez cette plateforme avec 'codebox init'", ref, provider.Kind, rerr)
		}
		return v, bindingSourceStore, s, ref, nil
	}
	if provider.APIKeyEnv != "" {
		if v := strings.TrimSpace(os.Getenv(provider.APIKeyEnv)); v != "" {
			return v, bindingSourceEnv, "", "", nil
		}
	}
	v, s, rerr := read(ctx, provider.CredentialKind, from)
	if rerr == nil {
		return v, bindingSourceStore, s, string(provider.CredentialKind), nil
	}
	if !isNotFound(rerr) {
		return "", "", "", "", rerr
	}
	return "", "", "", "", fmt.Errorf("%w: aucun identifiant %s trouvé : importez %s pour cette plateforme, ou enregistrez-en un avec 'codebox auth add %s'", ErrCredentialNotFound, provider.CredentialKind, provider.APIKeyEnv, provider.CredentialKind)
}

// ResolveProviderKeysWith resolves the key of every configured platform, in
// the guest-variable form the runtimes consume. It is used by runtimes
// without a secret proxy (agent-vm), where every provider key must be
// present in the guest environment; Microsandbox resolves per binding instead.
func ResolveProviderKeysWith(read credentialReader, ctx context.Context, cfg Config, from string) (map[string]string, error) {
	providers := cfg.Providers
	if len(providers) == 0 {
		resolved, err := ResolveProviders(nil)
		if err != nil {
			return nil, err
		}
		providers = resolved
	}
	out := make(map[string]string, len(providers))
	for _, p := range providers {
		if p.Kind == ProviderLocal {
			return nil, fmt.Errorf("un serveur de modèles local n'est pris en charge qu'avec Microsandbox")
		}
		v, _, _, _, err := resolveProviderWith(read, ctx, cfg, p, from)
		if err != nil {
			return nil, err
		}
		out[p.APIKeyEnv] = v
	}
	return out, nil
}

// ResolveProviderKey resolves one platform's key through the configured store
// (or the production store chain when cfg.CredentialStore is empty). It never
// returns the value in an error.
func ResolveProviderKey(ctx context.Context, cfg Config, provider InferenceProvider) (string, error) {
	v, _, _, _, err := resolveProviderWith(readStoredWith, ctx, cfg, provider, cfg.CredentialStore)
	return v, err
}

const launchProviderKeyCheckTimeout = 5 * time.Second

// CheckLaunchProviderKey validates the resolved provider API key before
// launching an agent whose active model uses a keyed remote provider (#520).
// An explicit HTTP 401/403 rejection fails fast with an actionable French
// error pointing to 'codebox auth add <kind>'. Network outages, timeouts, 5xx,
// missing keys (handled by runtime validation), and keyless local models
// return nil so offline or local workflows are never blocked.
func CheckLaunchProviderKey(ctx context.Context, cfg Config, activeModel string) error {
	return checkLaunchProviderKeyWith(ctx, cfg, activeModel, readStoredWith, func(pCtx context.Context, provider InferenceProvider, key string) CredentialProbe {
		return ValidateProviderKey(pCtx, nil, provider, key)
	})
}

func checkLaunchProviderKeyWith(
	ctx context.Context,
	cfg Config,
	activeModel string,
	read credentialReader,
	probe func(context.Context, InferenceProvider, string) CredentialProbe,
) error {
	providers := cfg.Providers
	if len(providers) == 0 {
		resolved, err := ResolveProviders(nil)
		if err != nil {
			return nil
		}
		providers = resolved
	}
	var target InferenceProvider
	found := false
	if trimmed := strings.TrimSpace(activeModel); trimmed != "" {
		if ref, ok := core.ResolveModelRef(trimmed, ProviderTargets(providers)); ok {
			for _, p := range providers {
				if p.InstanceID() == ref.InstanceID {
					target = p
					found = true
					break
				}
			}
		} else if builtin, ok := core.ParseBuiltinModelRef(trimmed); ok {
			if ProviderKind(builtin.ProviderKind) == ProviderLocal {
				return nil
			}
			for _, p := range providers {
				if p.Kind == ProviderKind(builtin.ProviderKind) {
					target = p
					found = true
					break
				}
			}
		} else {
			for _, p := range providers {
				if p.Kind == ProviderOpenAICompatible {
					target = p
					found = true
					break
				}
			}
		}
	} else {
		for _, p := range providers {
			if p.Kind == ProviderOpenAICompatible {
				target = p
				found = true
				break
			}
		}
	}
	if !found || target.NoKey {
		return nil
	}
	key, source, _, _, err := resolveProviderWith(read, ctx, cfg, target, cfg.CredentialStore)
	if err != nil || strings.TrimSpace(key) == "" {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, launchProviderKeyCheckTimeout)
	defer cancel()
	result := probe(probeCtx, target, key)
	if !result.Rejected {
		return nil
	}
	detail := strings.ReplaceAll(strings.TrimSpace(result.Detail), key, "[redacted]")
	authTarget := string(target.CredentialKind)
	if strings.TrimSpace(target.CredentialRef) != "" {
		authTarget = strings.TrimSpace(target.CredentialRef)
	}
	if source == bindingSourceEnv {
		return fmt.Errorf("la clé API de %s fournie par %s a été refusée ou révoquée (%s) ; mettez à jour %s ou enregistrez une nouvelle clé avec 'codebox auth add %s'", target.Name, target.APIKeyEnv, detail, target.APIKeyEnv, authTarget)
	}
	return fmt.Errorf("la clé API de %s enregistrée a été refusée ou révoquée (%s) ; enregistrez une nouvelle clé avec 'codebox auth add %s'", target.Name, detail, authTarget)
}

// withHostSecrets publishes each resolved value under its binding's host
// transport variable for the duration of fn, then restores the prior
// environment exactly (a pre-existing variable is put back, not lost). The
// SDK's env-reference secret path reads the value from this process's
// environment at apply/boot time, so the raw value never enters a persisted
// spec, the guest environment, or an error dump.
func withHostSecrets(bindings []resolvedBinding, fn func() error) (err error) {
	type prior struct {
		value string
		set   bool
	}
	saved := make([]prior, 0, len(bindings))
	for _, b := range bindings {
		prev, ok := os.LookupEnv(b.HostEnv)
		saved = append(saved, prior{prev, ok})
		if err := os.Setenv(b.HostEnv, b.value); err != nil {
			return fmt.Errorf("publication de la variable de transport %s : %w", b.Kind, err)
		}
	}
	defer func() {
		for i, b := range bindings {
			if saved[i].set {
				_ = os.Setenv(b.HostEnv, saved[i].value)
			} else {
				_ = os.Unsetenv(b.HostEnv)
			}
		}
	}()
	return fn()
}
