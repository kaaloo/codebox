package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// InvocationContext carries the explicit, per-invocation plugin registry and
// host credential-store / secret-source selections across CLI subcommands.
// Threading this value instead of re-building registries or reading ambient
// globals prevents credential-store and plugin selection from drifting across
// subcommand hops (launch -> offerProjectInit -> combinedFirstRun -> initRun,
// auth, setup, models, secrets, plugins, acp).
type InvocationContext struct {
	Registry        *plugin.Registry
	ExplicitStore   string // explicit --credential-store flag (or "file" from --fallback)
	CredentialStore string // effective resolved plugin ID (flag > env > user settings)
	StoreScope      string // normalized internal scope ("native", "file", or "")
	SecretSource    string // explicit CODEBOX_SECRET_SOURCE override
	Fallback        bool   // explicit --fallback (or explicit file store)
}

type invocationCtxKey struct{}

// withInvocation attaches inv (and its StoreScope when set) onto ctx so helper
// functions receiving context.Context use the invocation's registry and store
// scope without consulting package globals.
func withInvocation(ctx context.Context, inv InvocationContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithValue(ctx, invocationCtxKey{}, inv)
	if inv.StoreScope != "" {
		ctx = withCredentialStoreScope(ctx, inv.StoreScope)
	}
	return ctx
}

func invocationFromContext(ctx context.Context) (InvocationContext, bool) {
	if ctx == nil {
		return InvocationContext{}, false
	}
	inv, ok := ctx.Value(invocationCtxKey{}).(InvocationContext)
	return inv, ok
}

// newInvocation builds an InvocationContext with a single plugin registry and
// captures any global CLI credential-store / secret-source overrides. Ambient
// env/settings store validation is deferred to ResolveCredentialStore so
// read-only commands that do not touch credentials (such as `plugins`, `stop`,
// or `config explain`) stay usable even if user settings reference an
// unavailable store.
func newInvocation(reg *plugin.Registry, credentialStoreFlag string, fallback bool) (InvocationContext, error) {
	if reg == nil {
		var err error
		reg, err = newPluginRegistry()
		if err != nil {
			return InvocationContext{}, err
		}
	}
	inv := InvocationContext{
		Registry:     reg,
		SecretSource: strings.TrimSpace(os.Getenv(core.EnvSecretSource)),
	}
	return inv.WithCredentialStore(credentialStoreFlag, fallback)
}

func newDefaultInvocation() (InvocationContext, error) {
	return newInvocation(nil, "", false)
}

// EnsureRegistry guarantees inv carries a populated *plugin.Registry.
func (inv InvocationContext) EnsureRegistry() (InvocationContext, error) {
	if inv.Registry != nil {
		return inv, nil
	}
	reg, err := newPluginRegistry()
	if err != nil {
		return inv, err
	}
	inv.Registry = reg
	return inv, nil
}

// WithCredentialStore merges a subcommand-level --credential-store or
// --fallback flag with any global selection already on inv, rejecting
// conflicting selections cleanly.
func (inv InvocationContext) WithCredentialStore(storeFlag string, fallback bool) (InvocationContext, error) {
	store := strings.TrimSpace(storeFlag)
	combinedFallback := inv.Fallback || fallback
	explicit := strings.TrimSpace(inv.ExplicitStore)
	if store != "" {
		if explicit != "" && explicit != store {
			return inv, fmt.Errorf("Sélectionnez exactement un trousseau d'identifiants.")
		}
		explicit = store
	}
	if combinedFallback && explicit != "" && explicit != "file" {
		return inv, fmt.Errorf("les options --fallback et --credential-store %s sont incompatibles", explicit)
	}
	if combinedFallback && explicit == "" {
		explicit = "file"
	}
	inv.ExplicitStore = explicit
	inv.Fallback = combinedFallback
	return inv, nil
}

// ResolveCredentialStore resolves and validates the effective host credential
// store using canonical precedence:
//
//	explicit flag/--fallback > CODEBOX_CREDENTIAL_STORE > v3 user settings > ""
//
// The resolved plugin ID and normalized internal scope ("native", "file", or
// "") are stored on the returned InvocationContext.
func (inv InvocationContext) ResolveCredentialStore() (InvocationContext, error) {
	var err error
	inv, err = inv.EnsureRegistry()
	if err != nil {
		return inv, err
	}
	selected := strings.TrimSpace(inv.ExplicitStore)
	if selected == "" {
		if envStore := strings.TrimSpace(os.Getenv(core.EnvCredentialStore)); envStore != "" {
			selected = envStore
		} else if us, ok := currentUserSettings(); ok && strings.TrimSpace(us.CredentialStore) != "" {
			selected = strings.TrimSpace(us.CredentialStore)
		}
	}
	if selected == "" {
		inv.CredentialStore = ""
		inv.StoreScope = ""
		return inv, nil
	}
	p, err := inv.Registry.CredentialStore(selected)
	if err != nil {
		return inv, err
	}
	if storeCfg := configuredCredentialStoreConfig(selected); len(storeCfg) > 0 {
		if _, oerr := p.Open(storeCfg); oerr != nil {
			return inv, oerr
		}
	}
	inv.CredentialStore = selected
	if p.Capabilities().Native {
		inv.StoreScope = "native"
	} else {
		inv.StoreScope = codebox.NormalizeCredentialStoreScope(selected)
	}
	return inv, nil
}

// OpenAuthStore opens the host CredentialStore selected by inv for `auth add`
// and `auth remove`, honoring custom file-store paths and non-native plugin
// stores registered in inv.Registry.
func (inv InvocationContext) OpenAuthStore() (codebox.CredentialStore, string, error) {
	resolved, err := inv.ResolveCredentialStore()
	if err != nil {
		return nil, "", err
	}
	if explicit := resolved.CredentialStore; explicit != "" {
		p, err := resolved.Registry.CredentialStore(explicit)
		if err != nil {
			return nil, "", err
		}
		storeCfg := configuredCredentialStoreConfig(explicit)
		if explicit == "file" {
			if _, oerr := p.Open(storeCfg); oerr != nil {
				return nil, "", oerr
			}
			customPath, perr := codebox.ParseFileCredentialStorePath(storeCfg)
			if perr != nil {
				return nil, "", perr
			}
			fsStore, ferr := codebox.ConsentFileStoreAt(customPath)
			return fsStore, "file", ferr
		}
		if p.Capabilities().Native {
			s := codebox.DefaultCredentialStore()
			if s == nil {
				return nil, "", fmt.Errorf("aucun trousseau natif sur cette plateforme ; indiquez --credential-store file ou --fallback pour utiliser le magasin de fichiers réservé au propriétaire après consentement")
			}
			return s, "native", nil
		}
		opened, oerr := p.Open(storeCfg)
		if oerr != nil {
			return nil, "", oerr
		}
		return pluginCredentialStoreAdapter{id: explicit, inner: opened}, explicit, nil
	}
	s := codebox.DefaultCredentialStore()
	if s == nil {
		return nil, "", fmt.Errorf("aucun trousseau natif sur cette plateforme ; indiquez --credential-store file ou --fallback pour utiliser le magasin de fichiers réservé au propriétaire après consentement")
	}
	return s, "native", nil
}

// Context embeds inv on base (or context.Background() when base is nil).
func (inv InvocationContext) Context(base context.Context) context.Context {
	return withInvocation(base, inv)
}

// providerTargets converts resolved InferenceProviders into core.ProviderTarget
// descriptors for typed core.ModelRef resolution.
func providerTargets(providers []codebox.InferenceProvider) []core.ProviderTarget {
	return codebox.ProviderTargets(providers)
}

// modelRefIsLocal reports whether raw resolves to a local provider instance
// (either built-in "local/..." or a custom local instance such as "ollama/...").
func modelRefIsLocal(raw string, providerSettings []codebox.ProviderSettings) bool {
	if len(providerSettings) > 0 {
		if resolved, err := codebox.ResolveProviders(providerSettings); err == nil {
			if ref, ok := core.ResolveModelRef(raw, providerTargets(resolved)); ok {
				return codebox.ProviderKind(ref.ProviderKind) == codebox.ProviderLocal
			}
		}
	}
	if builtin, ok := core.ParseBuiltinModelRef(raw); ok {
		return codebox.ProviderKind(builtin.ProviderKind) == codebox.ProviderLocal
	}
	return false
}

// canonicalModelOptionRef formats a model entry for interactive init selection
// using typed core.ModelRef resolution without corrupting custom instance
// prefixes (e.g. "openrouter/gpt-4.1" stays "openrouter/gpt-4.1").
func canonicalModelOptionRef(raw string, providers []codebox.InferenceProvider) string {
	ref := canonicalOpenAICompatibleModelRef(strings.TrimSpace(raw))
	if ref == "" {
		return ""
	}
	if len(providers) > 0 {
		if parsed, ok := core.ResolveModelRef(ref, providerTargets(providers)); ok {
			return plugin.FormatModelRef(parsed.InstanceID, parsed.ModelID)
		}
	}
	if builtin, ok := core.ParseBuiltinModelRef(ref); ok {
		return builtin.String()
	}
	if strings.Contains(ref, "/") {
		return ref
	}
	return plugin.FormatModelRef(string(codebox.ProviderOpenAICompatible), ref)
}
