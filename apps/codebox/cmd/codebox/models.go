package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

type credentialStoreScopeCtxKey struct{}

type modelsProvidersCtxKey struct{}

func withCredentialStoreScope(ctx context.Context, storeScope string) context.Context {
	return context.WithValue(ctx, credentialStoreScopeCtxKey{}, storeScope)
}

func credentialStoreScopeFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	v, ok := ctx.Value(credentialStoreScopeCtxKey{}).(string)
	return v, ok
}

func withModelsProviders(ctx context.Context, providers []codebox.InferenceProvider) context.Context {
	return context.WithValue(ctx, modelsProvidersCtxKey{}, providers)
}

func modelsProvidersFromContext(ctx context.Context) []codebox.InferenceProvider {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(modelsProvidersCtxKey{}).([]codebox.InferenceProvider)
	return v
}

// modelsCmd implements `codebox models` (P10): the validated model catalogue.
// A network failure falls back to the last-known-good cache (a stale list beats
// no list); the model selection is validated against whichever list won, and
// stale selections are called out rather than silently kept.
func modelsCmd(args []string) (int, error) {
	return modelsCmdWithStore(args, "")
}

func modelsCmdWithStore(args []string, storeFlag string) (int, error) {
	inv, err := newInvocation(nil, storeFlag, false)
	if err != nil {
		return 2, err
	}
	return modelsCmdWithInvocation(inv, args)
}

func modelsCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--credential-store" || strings.HasPrefix(a, "--credential-store=") {
			val, err := consumeFlagValue(args, &i, "--credential-store", ui18n.T("models.credential_store_requires_id"))
			if err != nil {
				return 2, err
			}
			inv, err = inv.WithCredentialStore(val, false)
			if err != nil {
				return 2, err
			}
			continue
		}
		positional = append(positional, a)
	}
	inv, err := inv.ResolveCredentialStore()
	if err != nil {
		return 2, err
	}
	if len(positional) == 0 {
		// Default view: list the usable models and validate the current
		// selection against the catalogue.
		return modelsListCmdWithInvocation(inv)
	}
	switch positional[0] {
	case "list":
		if len(positional) > 1 {
			return 2, errors.New(ui18n.Tf("models.unknown_command", map[string]any{"Command": positional[1]}))
		}
		return modelsListCmdWithInvocation(inv)
	default:
		return 2, errors.New(ui18n.Tf("models.unknown_command", map[string]any{"Command": positional[0]}))
	}
}

func modelsListCmd() (int, error) {
	inv, err := newDefaultInvocation()
	if err != nil {
		return 1, err
	}
	inv, err = inv.ResolveCredentialStore()
	if err != nil {
		return 2, err
	}
	return modelsListCmdWithInvocation(inv)
}

func modelsListCmdWithStore(storeScope string) (int, error) {
	inv := InvocationContext{StoreScope: storeScope}
	return modelsListCmdWithInvocation(inv)
}

func modelsListCmdWithInvocation(inv InvocationContext) (int, error) {
	ctx := inv.Context(context.Background())
	settings, ok := currentUserSettings()
	if !ok {
		settings = codebox.UserSettings{SchemaVersion: core.UserSettingsSchemaVersion}
	}
	providerSettings, err := resolveProviderSettingsAt(resolveProjectRootForAux())
	if err != nil {
		return 1, err
	}
	providers, err := codebox.ResolveProviders(providerSettings)
	if err != nil {
		return 1, err
	}
	ctx = withModelsProviders(ctx, providers)
	selection := resolveModelSelection(".")
	for _, provider := range providers {
		if err := modelsListProviderFn(ctx, provider, settings, selection); err != nil {
			return 1, err
		}
	}
	return 0, nil
}

// modelsListProviderFn is the display seam used by project-provider tests;
// production uses the real catalogue path.
var modelsListProviderFn = modelsListProvider

// modelsProviderKeyFn overrides provider key resolution for catalogue reads in
// tests. Nil in production so the explicit credential-store scope carried in
// context is always honored.
var modelsProviderKeyFn func(codebox.InferenceProvider) (string, error)

func resolveModelsProviderKey(ctx context.Context, provider codebox.InferenceProvider) (string, error) {
	if modelsProviderKeyFn != nil {
		return modelsProviderKeyFn(provider)
	}
	if storeScope, ok := credentialStoreScopeFromContext(ctx); ok {
		return resolveProviderKeyForCatalogueAtWithStore(resolveProjectRootForAux(), provider, storeScope)
	}
	return resolveProviderKeyForCatalogue(provider)
}

// modelsListProvider lists one platform's usable models and marks the checked
// ones. The default OpenAI-compatible platform keeps a last-known-good cache;
// other platforms fall back to the saved selection on outage.
func modelsListProvider(ctx context.Context, provider codebox.InferenceProvider, settings codebox.UserSettings, selection string) error {
	var models []codebox.CatalogueModel
	source := "live"
	if isDefaultOpenAICompatibleProvider(provider) {
		apiKey, err := resolveModelsProviderKey(ctx, provider)
		if err != nil {
			return err
		}
		cache := codebox.CatalogueCache{
			FS:  codebox.DefaultFS,
			Dir: codebox.DefaultStateDir(),
			Fetch: func(ctx context.Context) (codebox.Catalogue, error) {
				return catalogueModelFetchFn(ctx, nil, apiKey, provider.CatalogueURL)
			},
		}
		catalogue, fresh, loadErr := cache.Load(ctx)
		if loadErr != nil {
			return fmt.Errorf("%s %w", ui18n.Tf("models.catalogue_load_failed", map[string]any{"Provider": provider.Name}), loadErr)
		}
		models = catalogue.TextGenerationModels()
		if len(models) == 0 && len(catalogue.Models) > 0 {
			models = catalogue.Models
		}
		if !fresh {
			source = "last-known-good"
			fmt.Fprintln(os.Stderr, ui18n.Tf("models.warning_catalogue_cached", map[string]any{"Provider": provider.Name}))
		}
		if selection != "" {
			allProviders := modelsProvidersFromContext(ctx)
			if len(allProviders) == 0 {
				allProviders = []codebox.InferenceProvider{provider}
			}
			if _, belongs := providerInstanceModelID(selection, provider, allProviders); belongs {
				if _, ok := catalogue.Find(selection); !ok && len(models) > 0 {
					fmt.Fprintln(os.Stderr, ui18n.Tf("models.warning_selected_missing", map[string]any{
						"Model":    selection,
						"Provider": provider.Name,
					}))
				}
			}
		}
	} else if provider.NoKey {
		ids, probeErr := probeLocalModelServerFn(ctx, provider.BaseURL)
		if probeErr != nil {
			fmt.Fprintln(os.Stderr, ui18n.Tf("models.warning_catalogue_selection", map[string]any{"Provider": provider.Name}))
			models = providerFallbackModels(settings.Models, provider)
			source = "selection"
		} else {
			for _, id := range ids {
				models = append(models, codebox.CatalogueModel{ID: id, Type: "text-generation"})
			}
		}
	} else {
		apiKey, keyErr := resolveModelsProviderKey(ctx, provider)
		if keyErr != nil {
			fmt.Fprintln(os.Stderr, ui18n.Tf("models.warning_provider_error", map[string]any{
				"Provider": provider.Name,
				"Error":    keyErr,
			}))
			models = providerFallbackModels(settings.Models, provider)
			source = "selection"
		} else {
			fetched, fetchErr := codebox.FetchProviderModels(ctx, nil, provider, apiKey)
			if fetchErr != nil {
				fmt.Fprintln(os.Stderr, ui18n.Tf("models.warning_catalogue_selection", map[string]any{"Provider": provider.Name}))
				models = providerFallbackModels(settings.Models, provider)
				source = "selection"
			} else {
				models = fetched
			}
		}
	}
	fmt.Println(ui18n.Tf("models.list_header", map[string]any{
		"Provider": provider.Name,
		"Source":   source,
	}))
	if len(models) == 0 {
		fmt.Printf("  %s\n", ui18n.T("models.none"))
		return nil
	}
	for _, model := range models {
		marker := "  "
		checked := false
		if isDefaultOpenAICompatibleProvider(provider) {
			checked = selection == string(codebox.ProviderOpenAICompatible)+"/"+model.ID || matchesAlias(selection, model.Alias)
			for _, id := range codebox.ProviderInstanceModelIDs(settings.Models, provider.InstanceID(), provider.Kind) {
				if id == model.ID {
					checked = true
				}
			}
		} else {
			checked = containsString(codebox.ProviderInstanceModelIDs(settings.Models, provider.InstanceID(), provider.Kind), model.ID)
		}
		if checked {
			marker = "->"
		}
		fmt.Printf("%s %-36s %s\n", marker, model.ID, ui18n.Tf("models.context_length", map[string]any{"Length": model.MaxContextLength}))
	}
	fmt.Println()
	return nil
}

func providerFallbackModels(refs []string, provider codebox.InferenceProvider) []codebox.CatalogueModel {
	var out []codebox.CatalogueModel
	for _, id := range codebox.ProviderInstanceModelIDs(refs, provider.InstanceID(), provider.Kind) {
		out = append(out, codebox.CatalogueModel{ID: id})
	}
	return out
}

// resolveProviderKeyForCatalogue obtains a key for a platform's catalogue
// request without exposing it.
func resolveProviderKeyForCatalogue(provider codebox.InferenceProvider) (string, error) {
	return resolveProviderKeyForCatalogueAt(resolveProjectRootForAux(), provider)
}

func resolveProviderKeyForCatalogueAt(projectRoot string, provider codebox.InferenceProvider) (string, error) {
	storeScope, err := resolveLaunchCredentialStore(nil, "")
	if err != nil {
		return "", err
	}
	return resolveProviderKeyForCatalogueAtWithStore(projectRoot, provider, storeScope)
}

func resolveProviderKeyForCatalogueAtWithStore(projectRoot string, provider codebox.InferenceProvider, storeScope string) (string, error) {
	cfg := codebox.Config{
		CredentialRef:   resolveCredentialRef(projectRoot),
		CredentialStore: storeScope,
		APIKey:          os.Getenv(codebox.OpenAICompatibleAPIKeyEnv),
	}
	return codebox.ResolveProviderKey(context.Background(), cfg, provider)
}

// resolveOpenAICompatibleProviderKeyForCatalogueAt selects the OpenAI-compatible
// provider from the project's effective providers before resolving its
// credential.
func resolveOpenAICompatibleProviderKeyForCatalogueAt(projectRoot string) (string, error) {
	settings, err := resolveProviderSettingsAt(projectRoot)
	if err != nil {
		return "", err
	}
	providers, err := codebox.ResolveProviders(settings)
	if err != nil {
		return "", err
	}
	for _, provider := range providers {
		if provider.Kind == codebox.ProviderOpenAICompatible {
			return resolveProviderKeyForCatalogueAt(projectRoot, provider)
		}
	}
	return "", errors.New(ui18n.T("models.no_openai_compatible_provider"))
}

func matchesAlias(selection, alias string) bool {
	if alias == "" {
		return false
	}
	id := strings.TrimPrefix(selection, string(codebox.ProviderOpenAICompatible)+"/")
	for _, a := range strings.Split(alias, ",") {
		if a == id {
			return true
		}
	}
	return false
}

func sourceLabel(fresh bool) string {
	if fresh {
		return "live"
	}
	return "last-known-good"
}

func defaultOpenAICompatibleProvider() codebox.InferenceProvider {
	providers, err := codebox.ResolveProviders(codebox.DefaultProviderSettings())
	if err == nil && len(providers) > 0 {
		return providers[0]
	}
	return codebox.InferenceProvider{
		Kind:           codebox.ProviderOpenAICompatible,
		Name:           codebox.DefaultOpenAICompatibleName,
		BaseURL:        codebox.DefaultOpenAICompatibleBaseURL,
		CatalogueURL:   codebox.DefaultOpenAICompatibleCatalogueURL(),
		CredentialKind: codebox.CredentialOpenAICompatible,
		Host:           codebox.DefaultOpenAICompatibleHost,
		APIKeyEnv:      codebox.OpenAICompatibleAPIKeyEnv,
	}
}

// resolveOpenAICompatibleKeyForCatalogue obtains a key for the effective
// OpenAI-compatible provider's catalogue request via destination-validated
// resolution, without exposing it.
func resolveOpenAICompatibleKeyForCatalogue() (string, error) {
	return resolveOpenAICompatibleKeyForCatalogueAt(resolveProjectRootForAux())
}

// resolveOpenAICompatibleKeyForCatalogueAt resolves the key for a specific
// project root, validating the credential reference against the project's
// effective OpenAI-compatible provider host before reading the store.
func resolveOpenAICompatibleKeyForCatalogueAt(projectRoot string) (string, error) {
	return resolveOpenAICompatibleProviderKeyForCatalogueAt(projectRoot)
}

func resolveOpenAICompatibleKeyForDefaultCatalogue() (string, error) {
	return resolveOpenAICompatibleKeyForCredentialRef("")
}

func resolveOpenAICompatibleKeyForCredentialRef(credentialRef string) (string, error) {
	provider := defaultOpenAICompatibleProvider()
	trimmed := strings.TrimSpace(credentialRef)
	if trimmed != "" {
		if err := codebox.ValidateProviderCredentialRef(provider, trimmed); err != nil {
			return "", err
		}
		provider.CredentialRef = trimmed
	}
	storeScope, err := resolveLaunchCredentialStore(nil, "")
	if err != nil {
		return "", err
	}
	cfg := codebox.Config{CredentialRef: trimmed, CredentialStore: storeScope, APIKey: os.Getenv(codebox.OpenAICompatibleAPIKeyEnv)}
	v, err := codebox.ResolveProviderKey(ctxForCatalogue(), cfg, provider)
	if err != nil {
		return "", fmt.Errorf("%s %w", ui18n.T("models.openai_compatible_credential_required"), err)
	}
	return v, nil
}

func ctxForCatalogue() context.Context { return context.Background() }

// resolveProjectRootForAux discovers the project root for commands that run
// before the main flow's discovery. Best-effort: "." when discovery fails.
func resolveProjectRootForAux() string {
	if pc, err := codebox.DiscoverProject("."); err == nil {
		return pc.Root
	}
	return "."
}
