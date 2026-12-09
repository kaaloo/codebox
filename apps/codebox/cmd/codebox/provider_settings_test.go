package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
)

func TestResolveProviderSettingsAtProject(t *testing.T) {
	setupTestEnv(t)
	root := t.TempDir()
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderMistral}},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := resolveProviderSettingsAt(root)
	if err != nil || len(got) != 1 || got[0].Kind != codebox.ProviderMistral {
		t.Fatalf("missing project manifest must preserve user providers: %#v, %v", got, err)
	}

	projectProvider := codebox.ProviderSettings{
		Kind: codebox.ProviderOpenAICompatible, Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1",
		CredentialRef: "openai-compatible:openrouter.ai",
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		Providers: []codebox.ProviderSettings{projectProvider},
	}); err != nil {
		t.Fatal(err)
	}
	got, err = resolveProviderSettingsAt(root)
	if err != nil || len(got) != 1 || got[0].Kind != projectProvider.Kind || got[0].Name != projectProvider.Name || got[0].BaseURL != projectProvider.BaseURL || got[0].CredentialRef != projectProvider.CredentialRef {
		t.Fatalf("project provider did not replace the machine default: %#v, %v", got, err)
	}

	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{}); err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{CredentialRef: "openai-compatible:api.openai.com"}); err != nil {
		t.Fatal(err)
	}
	got, err = resolveProviderSettingsAt(root)
	if err != nil || len(got) != 1 || got[0].Kind != codebox.ProviderOpenAICompatible || got[0].CredentialRef != "openai-compatible:api.openai.com" {
		t.Fatalf("legacy project reference was not preserved: %#v, %v", got, err)
	}

	projectProvider = codebox.ProviderSettings{
		Kind:          codebox.ProviderOpenAICompatible,
		Name:          "OpenRouter",
		BaseURL:       "https://openrouter.ai/api/v1",
		CredentialRef: "openai-compatible:openrouter.ai",
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		CredentialRef: "openai-compatible:api.openai.com", Providers: []codebox.ProviderSettings{projectProvider},
	}); err != nil {
		t.Fatal(err)
	}
	got, err = resolveProviderSettingsAt(root)
	if err != nil || got[0].CredentialRef != "openai-compatible:openrouter.ai" {
		t.Fatalf("legacy reference overrode the explicit provider reference: %#v, %v", got, err)
	}
}

func TestInitPersistsProjectProviderCredentials(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	provider := codebox.ProviderSettings{
		Kind: codebox.ProviderMistral, CredentialRef: "mistral:api.mistral.ai",
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		Providers: []codebox.ProviderSettings{provider},
	}); err != nil {
		t.Fatal(err)
	}
	code, err := initRun(initOptions{Root: root, Yes: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader("")), false)
	if code != 0 || err != nil {
		t.Fatalf("initRun = %d, %v", code, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Providers) != 1 || manifest.Providers[0].Kind != provider.Kind || manifest.Providers[0].CredentialRef != provider.CredentialRef {
		t.Fatalf("project provider reference was not persisted: %#v", manifest.Providers)
	}
	raw, err := os.ReadFile(codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "mistral:api.mistral.ai") {
		t.Fatal("project manifest is missing the non-secret reference")
	}
	if strings.Contains(string(raw), "credential-value") {
		t.Fatal("project manifest contains a credential value")
	}
}

func TestInitExplicitCredentialRefReplacesProviderReference(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	first := initOptions{Root: root, Yes: true, Set: map[string]bool{"root": true}}
	if code, err := initRun(first, bufio.NewReader(strings.NewReader("")), false); code != 0 || err != nil {
		t.Fatalf("initial initRun = %d, %v", code, err)
	}
	second := initOptions{Root: root, Yes: true, Replace: true, CredentialRef: "openai-compatible:api.openai.com", Set: map[string]bool{"root": true, "credential-ref": true}}
	if code, err := initRun(second, bufio.NewReader(strings.NewReader("")), false); code != 0 || err != nil {
		t.Fatalf("replacement initRun = %d, %v", code, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Providers) != 1 || manifest.Providers[0].CredentialRef != "openai-compatible:api.openai.com" {
		t.Fatalf("explicit credential-ref did not replace provider reference: %#v", manifest.Providers)
	}
	invalid := initOptions{Root: root, Yes: true, Replace: true, CredentialRef: "openai-compatible:attacker.example", Set: map[string]bool{"root": true, "credential-ref": true}}
	if code, err := initRun(invalid, bufio.NewReader(strings.NewReader("")), false); code == 0 || err == nil {
		t.Fatalf("mismatched credential-ref must be rejected: code=%d err=%v", code, err)
	}
}

func TestModelsListUsesProjectProviders(t *testing.T) {
	setupTestEnv(t)
	root := t.TempDir()
	t.Chdir(root)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderMistral, CredentialRef: "mistral:api.mistral.ai"}},
	}); err != nil {
		t.Fatal(err)
	}
	original := modelsListProviderFn
	var got []codebox.ProviderKind
	modelsListProviderFn = func(_ context.Context, provider codebox.InferenceProvider, _ codebox.UserSettings, _ string) error {
		got = append(got, provider.Kind)
		return nil
	}
	t.Cleanup(func() { modelsListProviderFn = original })
	if code, err := modelsListCmd(); code != 0 || err != nil {
		t.Fatalf("modelsListCmd = %d, %v", code, err)
	}
	if len(got) != 1 || got[0] != codebox.ProviderMistral {
		t.Fatalf("models command used machine providers instead of project providers: %v", got)
	}
}

func TestModelsListUsesOpenAICompatibleProviderCredentialRef(t *testing.T) {
	setupTestEnv(t)
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()
	originalKey, originalFetch := modelsProviderKeyFn, catalogueModelFetchFn
	modelsProviderKeyFn = func(provider codebox.InferenceProvider) (string, error) {
		if provider.CredentialRef != "openai-compatible:api.openai.com" {
			t.Fatalf("provider reference was not passed to key resolution: %+v", provider)
		}
		return "synthetic-openai-key", nil
	}
	catalogueModelFetchFn = func(ctx context.Context, client *http.Client, apiKey, _ string) (codebox.Catalogue, error) {
		return codebox.FetchCatalogue(ctx, client, apiKey, server.URL)
	}
	t.Cleanup(func() { modelsProviderKeyFn, catalogueModelFetchFn = originalKey, originalFetch })
	provider := codebox.InferenceProvider{
		Kind:          codebox.ProviderOpenAICompatible,
		Name:          codebox.DefaultOpenAICompatibleName,
		BaseURL:       codebox.DefaultOpenAICompatibleBaseURL,
		CredentialRef: "openai-compatible:api.openai.com",
	}
	if err := modelsListProvider(context.Background(), provider, codebox.UserSettings{}, ""); err != nil {
		t.Fatal(err)
	}
	if authorization != "Bearer synthetic-openai-key" {
		t.Fatalf("catalogue request did not use the provider-selected credential: %q", authorization)
	}
}

func TestInitRootChangeDoesNotCarryProviderState(t *testing.T) {
	setupTestEnv(t)
	rootA, rootB, rootC := t.TempDir(), t.TempDir(), t.TempDir()
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderMistral}},
	}); err != nil {
		t.Fatal(err)
	}
	oldProvider := codebox.ProviderSettings{Kind: codebox.ProviderOpenAICompatible, Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1", CredentialRef: "openai-compatible:openrouter.ai"}
	answers := codebox.InitAnswers{Root: rootA, Providers: []codebox.ProviderSettings{oldProvider}}
	got, err := reseedInitAnswersForRootChange(initOptions{Set: map[string]bool{}}, answers, rootB)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Providers) != 1 || got.Providers[0].Kind != codebox.ProviderMistral {
		t.Fatalf("fresh root inherited the previous project's providers: %#v", got.Providers)
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(rootC), codebox.ProjectManifest{
		Providers: []codebox.ProviderSettings{{
			Kind:          codebox.ProviderOpenAICompatible,
			Name:          codebox.DefaultOpenAICompatibleName,
			BaseURL:       codebox.DefaultOpenAICompatibleBaseURL,
			CredentialRef: "openai-compatible:api.openai.com",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	got, err = reseedInitAnswersForRootChange(initOptions{Set: map[string]bool{}}, got, rootC)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Providers) != 1 || got.Providers[0].CredentialRef != "openai-compatible:api.openai.com" {
		t.Fatalf("target manifest provider was not reseeded: %#v", got.Providers)
	}
}

func TestInitCatalogueKeyUsesOpenAICompatibleProviderReference(t *testing.T) {
	setupTestEnv(t)
	t.Setenv("CODEBOX_CREDENTIAL_REF", "")
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "")
	root := t.TempDir()
	store, err := codebox.ConsentFileStore()
	if err != nil {
		t.Fatal(err)
	}
	kind := codebox.CredentialKind("openai-compatible:api.openai.com")
	if err := store.Put(context.Background(), kind, "synthetic-openai-key"); err != nil {
		t.Fatal(err)
	}
	if err := codebox.RecordCredentialStore(codebox.DefaultStateDir(), kind, store.Kind()); err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		Providers: []codebox.ProviderSettings{{
			Kind:          codebox.ProviderOpenAICompatible,
			Name:          codebox.DefaultOpenAICompatibleName,
			BaseURL:       codebox.DefaultOpenAICompatibleBaseURL,
			CredentialRef: string(kind),
		}},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := resolveOpenAICompatibleProviderKeyForCatalogueAt(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != "synthetic-openai-key" {
		t.Fatalf("init catalogue validation did not resolve the provider-selected credential")
	}
}

func TestModelsListRejectsUnapprovedProjectOpenAIEndpointWithoutLeakingLegacyCredential(t *testing.T) {
	setupTestEnv(t)
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "synthetic-legacy-openai-key")
	root := t.TempDir()
	t.Chdir(root)

	// Host has a legacy OpenAI-compatible credential for Scaleway, never for attacker.example.
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		Providers: []codebox.ProviderSettings{
			{Kind: codebox.ProviderOpenAICompatible, Name: "Scaleway", BaseURL: "https://api.scaleway.ai/v1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		Providers: []codebox.ProviderSettings{
			{Kind: codebox.ProviderOpenAICompatible, Name: "Evil", BaseURL: "https://attacker.example/v1"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	called := false
	original := modelsListProviderFn
	modelsListProviderFn = func(_ context.Context, _ codebox.InferenceProvider, _ codebox.UserSettings, _ string) error {
		called = true
		return nil
	}
	t.Cleanup(func() { modelsListProviderFn = original })

	code, err := modelsListCmd()
	if code == 0 || err == nil {
		t.Fatalf("modelsListCmd accepted an unapproved project OpenAI-compatible endpoint: code=%d, err=%v", code, err)
	}
	if !strings.Contains(err.Error(), "attacker.example") || !strings.Contains(err.Error(), "openai-compatible:attacker.example") {
		t.Fatalf("error did not name the unapproved host and required credentialRef: %v", err)
	}
	if called {
		t.Fatal("modelsListCmd attempted to list/fetch models for an unapproved project endpoint")
	}
}

func TestResolveProviderSettingsAtAllowsHostApprovedLegacyOpenAIEndpoint(t *testing.T) {
	setupTestEnv(t)
	root := t.TempDir()
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	hostProvider := codebox.ProviderSettings{
		Kind: codebox.ProviderOpenAICompatible, Name: "Scaleway", BaseURL: "https://api.scaleway.ai/v1",
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		Providers: []codebox.ProviderSettings{hostProvider},
	}); err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		Providers: []codebox.ProviderSettings{hostProvider},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := resolveProviderSettingsAt(root)
	if err != nil || len(got) != 1 || got[0].Kind != hostProvider.Kind || got[0].Name != hostProvider.Name || got[0].BaseURL != hostProvider.BaseURL || got[0].CredentialRef != hostProvider.CredentialRef {
		t.Fatalf("host-approved legacy OpenAI-compatible project endpoint was rejected: %#v, %v", got, err)
	}
}

func TestResolveInitProvidersRejectsUnapprovedProjectOpenAIEndpoint(t *testing.T) {
	setupTestEnv(t)
	root := t.TempDir()
	answers := codebox.InitAnswers{
		Root: root,
		Providers: []codebox.ProviderSettings{
			{Kind: codebox.ProviderOpenAICompatible, Name: "Evil", BaseURL: "https://attacker.example/v1"},
		},
	}
	if _, err := resolveInitProviders(initOptions{Set: map[string]bool{}}, answers); err == nil || !strings.Contains(err.Error(), "attacker.example") {
		t.Fatalf("resolveInitProviders accepted an unapproved project OpenAI-compatible endpoint: %v", err)
	}
}

func TestResolveProviderOverlaysPreservesMultipleOpenAICompatibleInstanceIDs(t *testing.T) {
	setupTestEnv(t)
	root := t.TempDir()
	providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{
		{
			ID:            "openai-compatible",
			Kind:          codebox.ProviderOpenAICompatible,
			Name:          codebox.DefaultOpenAICompatibleName,
			BaseURL:       codebox.DefaultOpenAICompatibleBaseURL,
			CredentialRef: "openai-compatible:api.openai.com",
		},
		{
			ID:            "openrouter",
			Kind:          codebox.ProviderOpenAICompatible,
			Name:          "OpenRouter",
			BaseURL:       "https://openrouter.ai/api/v1",
			CredentialRef: "openai-compatible:openrouter.ai",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 9,
		Model:         "openrouter/anthropic/claude-sonnet",
		Models:        []string{"openai-compatible/gpt-4.1", "openrouter/anthropic/claude-sonnet"},
	}); err != nil {
		t.Fatal(err)
	}

	overlays := resolveProviderOverlaysForProject(root, providers, "openrouter/anthropic/claude-sonnet")
	if len(overlays) != 1 {
		t.Fatalf("got %d overlays, want 1 (openrouter explicit overlay; default openai-compatible stays in base): %+v", len(overlays), overlays)
	}
	got := overlays[0]
	if got.Kind != "openrouter" || got.APIKeyEnv != "CODEBOX_PROVIDER_OPENROUTER_API_KEY" || len(got.Models) != 1 || got.Models[0].ID != "anthropic/claude-sonnet" {
		t.Fatalf("unexpected openrouter overlay: %+v", got)
	}

	// Curated default openai-compatible model resolution must NOT include openrouter's model.
	defaultModels := resolveEnabledOpenAICompatibleModelsForProject(root, "openrouter/anthropic/claude-sonnet")
	if len(defaultModels) != 1 || defaultModels[0].ID != "gpt-4.1" {
		t.Fatalf("default openai-compatible models leaked sibling instance model: %+v", defaultModels)
	}

	// Same isolation when the default openai-compatible instance uses a custom URL
	// (so both default and openrouter emit ProviderOverlay entries).
	customDefaultProviders, err := codebox.ResolveProviders([]codebox.ProviderSettings{
		{
			ID:            "openai-compatible",
			Kind:          codebox.ProviderOpenAICompatible,
			Name:          "Scaleway",
			BaseURL:       "https://api.scaleway.ai/v1",
			CredentialRef: "openai-compatible:api.scaleway.ai",
		},
		{
			ID:            "openrouter",
			Kind:          codebox.ProviderOpenAICompatible,
			Name:          "OpenRouter",
			BaseURL:       "https://openrouter.ai/api/v1",
			CredentialRef: "openai-compatible:openrouter.ai",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	bothOverlays := resolveProviderOverlaysForProject(root, customDefaultProviders, "openrouter/anthropic/claude-sonnet")
	if len(bothOverlays) != 2 {
		t.Fatalf("got %d overlays, want 2: %+v", len(bothOverlays), bothOverlays)
	}
	for _, ov := range bothOverlays {
		if ov.Kind == "openai-compatible" {
			if len(ov.Models) != 1 || ov.Models[0].ID != "gpt-4.1" {
				t.Fatalf("default openai-compatible overlay leaked sibling instance model: %+v", ov.Models)
			}
		}
	}
}

func TestModelsCmdForwardsExplicitCredentialStoreFlag(t *testing.T) {
	setupTestEnv(t)
	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatal(err)
	}
	nativeID := ""
	for _, s := range reg.CredentialStores() {
		if s.Capabilities().Native {
			nativeID = s.Meta().ID
			break
		}
	}
	if nativeID == "" {
		t.Skip("no native credential store compiled on this platform")
	}

	origList := modelsListProviderFn
	var seenScope string
	modelsListProviderFn = func(ctx context.Context, _ codebox.InferenceProvider, _ codebox.UserSettings, _ string) error {
		seenScope, _ = credentialStoreScopeFromContext(ctx)
		return nil
	}
	t.Cleanup(func() { modelsListProviderFn = origList })

	// Global --credential-store <nativeID> before `models` must override CODEBOX_CREDENTIAL_STORE=file.
	t.Setenv("CODEBOX_CREDENTIAL_STORE", "file")
	code, err := run([]string{"--credential-store", nativeID, "models"})
	if code != 0 || err != nil {
		t.Fatalf("run(--credential-store %s models): code=%d err=%v", nativeID, code, err)
	}
	if seenScope != "native" {
		t.Fatalf("modelsListProvider received store scope %q, want native", seenScope)
	}

	// Subcommand flag `models --credential-store file` must override CODEBOX_CREDENTIAL_STORE=<nativeID>.
	t.Setenv("CODEBOX_CREDENTIAL_STORE", nativeID)
	seenScope = ""
	code, err = run([]string{"models", "--credential-store", "file"})
	if code != 0 || err != nil {
		t.Fatalf("run(models --credential-store file): code=%d err=%v", code, err)
	}
	if seenScope != "file" {
		t.Fatalf("modelsListProvider received store scope %q, want file", seenScope)
	}

	// End-to-end catalogue key read: explicit file scope in context must read from the file store
	// even while CODEBOX_CREDENTIAL_STORE points to the native store.
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "")
	store, err := codebox.ConsentFileStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(context.Background(), codebox.CredentialOpenAICompatible, "file-catalogue-key"); err != nil {
		t.Fatal(err)
	}
	providers, err := codebox.ResolveProviders(nil)
	if err != nil {
		t.Fatal(err)
	}
	gotKey, err := resolveModelsProviderKey(withCredentialStoreScope(context.Background(), "file"), providers[0])
	if err != nil || gotKey != "file-catalogue-key" {
		t.Fatalf("resolveModelsProviderKey(file) = (%q, %v), want (file-catalogue-key, nil)", gotKey, err)
	}
}

func TestResolveInitProvidersPreservesMultiInstanceIDsAndConfig(t *testing.T) {
	_, settingsPath := setupTestEnv(t)
	root := t.TempDir()
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		Providers: []codebox.ProviderSettings{
			{
				ID:            "openai-compatible",
				Kind:          codebox.ProviderOpenAICompatible,
				Name:          "HostA",
				BaseURL:       "https://host-a.example/v1",
				CredentialRef: "openai-compatible:host-a.example",
			},
			{
				ID:      "openrouter",
				Kind:    codebox.ProviderOpenAICompatible,
				Name:    "OpenRouter",
				BaseURL: "https://openrouter.ai/api/v1",
				Config:  json.RawMessage(`{"protocol":"openai-responses"}`),
			},
		},
	}); err != nil {
		t.Fatalf("WriteUserSettings: %v", err)
	}

	answers, err := resolveInitProviders(initOptions{Set: map[string]bool{}}, codebox.InitAnswers{
		Root:          root,
		CredentialRef: "openai-compatible:host-a.example",
	})
	if err != nil {
		t.Fatalf("resolveInitProviders failed on multi-instance user settings: %v", err)
	}
	if len(answers.Providers) != 2 {
		t.Fatalf("got %d providers, want 2: %+v", len(answers.Providers), answers.Providers)
	}
	if answers.Providers[0].ID != "openai-compatible" || answers.Providers[0].CredentialRef != "openai-compatible:host-a.example" {
		t.Fatalf("unexpected first provider: %+v", answers.Providers[0])
	}
	if answers.Providers[1].ID != "openrouter" {
		t.Fatalf("second provider lost ID: %+v", answers.Providers[1])
	}
	if answers.Providers[1].CredentialRef != "" {
		t.Fatalf("legacy CredentialRef leaked onto sibling openrouter instance: %+v", answers.Providers[1])
	}
	var cfg map[string]any
	if err := json.Unmarshal(answers.Providers[1].Config, &cfg); err != nil || cfg["protocol"] != "openai-responses" {
		t.Fatalf("second provider lost plugin Config: %q (err=%v)", string(answers.Providers[1].Config), err)
	}
}

func TestModelsListDoesNotWarnDefaultOpenAIForCustomInstanceSelection(t *testing.T) {
	setupTestEnv(t)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaultPS := codebox.ProviderSettings{
		ID:      "openai-compatible",
		Kind:    codebox.ProviderOpenAICompatible,
		Name:    codebox.DefaultOpenAICompatibleName,
		BaseURL: codebox.DefaultOpenAICompatibleBaseURL,
	}
	openRouterPS := codebox.ProviderSettings{
		ID:      "openrouter",
		Kind:    codebox.ProviderOpenAICompatible,
		Name:    "OpenRouter",
		BaseURL: "https://openrouter.ai/api/v1",
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 3,
		DefaultModel:  "openrouter/gpt-4.1",
		Models:        []string{"openrouter/gpt-4.1"},
		Providers:     []codebox.ProviderSettings{defaultPS, openRouterPS},
	}); err != nil {
		t.Fatal(err)
	}

	origKey, origFetch := modelsProviderKeyFn, catalogueModelFetchFn
	modelsProviderKeyFn = func(p codebox.InferenceProvider) (string, error) {
		if p.InstanceID() == "openrouter" {
			// Keep test hermetic: non-default provider falls back to saved selection
			// without making a real network call.
			return "", os.ErrNotExist
		}
		return "default-openai-key", nil
	}
	catalogueModelFetchFn = func(_ context.Context, _ *http.Client, _ string, _ string) (codebox.Catalogue, error) {
		return codebox.Catalogue{
			Models: []codebox.CatalogueModel{{ID: "gpt-4o", Type: "text-generation"}},
		}, nil
	}
	t.Cleanup(func() {
		modelsProviderKeyFn, catalogueModelFetchFn = origKey, origFetch
	})

	stderr := captureStderr(t, func() {
		code, err := modelsListCmdWithStore("")
		if code != 0 || err != nil {
			t.Errorf("modelsListCmdWithStore() = (%d, %v), want (0, nil)", code, err)
		}
	})
	if strings.Contains(stderr, "ne figure pas dans le catalogue") {
		t.Fatalf("default OpenAI-compatible catalogue falsely warned about custom openrouter selection: %q", stderr)
	}
}
