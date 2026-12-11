package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins"
)

// CredentialReadOptions controls how Core resolves a host credential across
// registered CredentialStore plugins.
type CredentialReadOptions struct {
	// PinnedStoreID restricts reads exclusively to the named store plugin (for
	// example when a prior consented write recorded a fallback store for this
	// credential kind). Other stores are never opened or consulted.
	PinnedStoreID string
	// StoreConfigs supplies optional per-store JSON configuration keyed by
	// store plugin ID.
	StoreConfigs map[string]json.RawMessage
}

// OpenCredentialStore resolves storeID (or the highest-priority default when
// empty) in reg and opens its CredentialStore instance.
func OpenCredentialStore(reg *plugins.Registry, storeID string, rawCfg json.RawMessage) (plugins.CredentialStore, plugins.CredentialStorePlugin, error) {
	if reg == nil {
		return nil, nil, errors.New("registre de plugins manquant")
	}
	p, err := reg.ResolveCredentialStore(storeID)
	if err != nil {
		return nil, nil, err
	}
	store, err := p.Open(rawCfg)
	if err != nil {
		return nil, nil, err
	}
	return store, p, nil
}

// OrderedCredentialStores returns all OS-compatible CredentialStore plugins in
// deterministic read-chain order: an explicit valid build default first (if
// set), followed by remaining stores ordered by descending Priority() (ties
// broken by registration order).
func OrderedCredentialStores(reg *plugins.Registry) []plugins.CredentialStorePlugin {
	if reg == nil {
		return nil
	}
	avail := reg.CredentialStores()
	if len(avail) == 0 {
		return nil
	}
	preferred := strings.TrimSpace(reg.Defaults().CredentialStore)
	ordered := make([]plugins.CredentialStorePlugin, len(avail))
	copy(ordered, avail)
	sort.SliceStable(ordered, func(i, j int) bool {
		if preferred != "" {
			iPref := ordered[i].Meta().ID == preferred
			jPref := ordered[j].Meta().ID == preferred
			if iPref != jPref {
				return iPref
			}
		}
		return ordered[i].Priority() > ordered[j].Priority()
	})
	return ordered
}

// ReadCredentialFromRegistry reads kind from either the pinned store or the
// priority-ordered OS-compatible store chain.
//
// Security invariant: a non-not-found failure from a higher-priority store
// (locked, denied, unavailable, corrupt) stops resolution immediately and is
// returned to the caller — Core never silently downgrades to a lower-priority
// or consent-required fallback store.
func ReadCredentialFromRegistry(ctx context.Context, reg *plugins.Registry, kind plugins.CredentialKind, opts CredentialReadOptions) (value string, storeID string, err error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if reg == nil {
		return "", "", errors.New("registre de plugins manquant")
	}
	if err := plugins.ValidateCredentialKind(kind); err != nil {
		return "", "", err
	}

	if pinned := strings.TrimSpace(opts.PinnedStoreID); pinned != "" {
		p, err := reg.CredentialStore(pinned)
		if err != nil {
			return "", pinned, err
		}
		store, err := p.Open(opts.StoreConfigs[pinned])
		if err != nil {
			return "", pinned, err
		}
		val, err := store.Get(ctx, kind)
		if err != nil {
			if p.Capabilities().RequiresConsent && (errors.Is(err, plugins.ErrFileStoreAbsent) || errors.Is(err, plugins.ErrFileStoreNotConsented)) {
				return "", pinned, plugins.ErrCredentialNotFound
			}
			return "", pinned, err
		}
		return val, pinned, nil
	}

	stores := OrderedCredentialStores(reg)
	if len(stores) == 0 {
		return "", "", fmt.Errorf("aucun plugin de trousseau d'identifiants n'est disponible pour la plateforme %s", reg.GOOS())
	}

	for _, p := range stores {
		id := p.Meta().ID
		store, err := p.Open(opts.StoreConfigs[id])
		if err != nil {
			return "", id, err
		}
		val, err := store.Get(ctx, kind)
		if err == nil {
			return val, id, nil
		}
		if errors.Is(err, plugins.ErrCredentialNotFound) {
			continue
		}
		if p.Capabilities().RequiresConsent && (errors.Is(err, plugins.ErrFileStoreAbsent) || errors.Is(err, plugins.ErrFileStoreNotConsented)) {
			continue
		}
		// Never silently downgrade past a locked, denied, unavailable, or
		// corrupt store into a lower-priority consent store.
		return "", id, err
	}
	return "", "", plugins.ErrCredentialNotFound
}

// ProjectSecretSourceOptions configures how Core selects and opens a
// ProjectSecretSourcePlugin from the registry.
type ProjectSecretSourceOptions struct {
	// DeclaredSourceID is the explicit secret source declared by the project
	// manifest. When non-empty, Core fails closed wrapping
	// plugin.ErrSecretSourceUnconfigured if that plugin is missing or
	// unsupported on this platform, never falling back to a local source.
	DeclaredSourceID string
	// RawConfig is the JSON configuration passed to the source plugin's Open.
	RawConfig json.RawMessage
	// HostStore is the host CredentialStore backing local project secrets or
	// remote source session tokens.
	HostStore plugins.CredentialStore
	// HTTPClient is optionally injected for remote secret sources.
	HTTPClient *http.Client
}

// OpenProjectSecretSource selects and opens the declared project secret source
// (failing closed with plugin.ErrSecretSourceUnconfigured if absent) or the
// registry's default source when no explicit source is declared.
func OpenProjectSecretSource(ctx context.Context, reg *plugins.Registry, opts ProjectSecretSourceOptions) (plugins.ProjectSecretValueSource, plugins.ProjectSecretSourcePlugin, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if reg == nil {
		return nil, nil, errors.New("registre de plugins manquant")
	}

	if declared := strings.TrimSpace(opts.DeclaredSourceID); declared != "" {
		p, err := reg.SecretSource(declared)
		if err != nil {
			return nil, nil, fmt.Errorf("%w : %w", plugins.ErrSecretSourceUnconfigured, err)
		}
		src, err := p.Open(ctx, opts.RawConfig, opts.HostStore, opts.HTTPClient)
		if err != nil {
			return nil, p, err
		}
		return src, p, nil
	}

	p, err := reg.DefaultSecretSource()
	if err != nil {
		return nil, nil, err
	}
	src, err := p.Open(ctx, opts.RawConfig, opts.HostStore, opts.HTTPClient)
	if err != nil {
		return nil, p, err
	}
	return src, p, nil
}

// ResolveProjectSecretValues deduplicates approved requests into one batch call
// on source, fails closed if a declared source is nil or omits any requested
// identity, and strips any unrequested extra identities returned by the source.
func ResolveProjectSecretValues(
	ctx context.Context,
	source plugins.ProjectSecretValueSource,
	declaredSourceID string,
	requests []plugins.ProjectSecretValueRequest,
) (map[plugins.ProjectSecretIdentity]plugins.ProjectSecretValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deduped := make([]plugins.ProjectSecretValueRequest, 0, len(requests))
	seenRef := make(map[plugins.ProjectSecretIdentity]string, len(requests))
	seen := make(map[plugins.ProjectSecretIdentity]bool, len(requests))
	for _, req := range requests {
		if strings.TrimSpace(req.Identity.Profile) == "" || strings.TrimSpace(req.Identity.Component) == "" || strings.TrimSpace(req.Identity.Name) == "" {
			return nil, fmt.Errorf("identité de secret de projet invalide : %s", req.Identity.String())
		}
		if seen[req.Identity] {
			prevRef := seenRef[req.Identity]
			if prevRef != "" && req.Reference != "" && prevRef != req.Reference {
				return nil, fmt.Errorf("références contradictoires pour le secret de projet %s", req.Identity.String())
			}
			continue
		}
		seen[req.Identity] = true
		seenRef[req.Identity] = req.Reference
		deduped = append(deduped, req)
	}
	if len(deduped) == 0 {
		return map[plugins.ProjectSecretIdentity]plugins.ProjectSecretValue{}, nil
	}

	if source == nil {
		if declared := strings.TrimSpace(declaredSourceID); declared != "" {
			return nil, fmt.Errorf("%w (%s)", plugins.ErrSecretSourceUnconfigured, declared)
		}
		return nil, errors.New("aucune source de secrets de projet n'est configurée")
	}

	resolved, err := source.ResolveProjectSecretValues(ctx, deduped)
	if err != nil {
		return nil, err
	}

	out := make(map[plugins.ProjectSecretIdentity]plugins.ProjectSecretValue, len(deduped))
	for _, req := range deduped {
		val, ok := resolved[req.Identity]
		if !ok {
			return nil, fmt.Errorf("la source de secrets n'a pas résolu %s", req.Identity.String())
		}
		if val.Reference == "" {
			val.Reference = req.Reference
		}
		out[req.Identity] = val
	}
	return out, nil
}
