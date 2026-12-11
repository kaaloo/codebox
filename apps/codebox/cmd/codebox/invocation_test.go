package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func TestInvocationContextPrecedenceAndConflicts(t *testing.T) {
	setupTestEnv(t)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion:   core.UserSettingsSchemaVersion,
		CredentialStore: "file",
	}); err != nil {
		t.Fatal(err)
	}

	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatal(err)
	}

	// 1. User settings fallback when neither flag nor env is set.
	// Ambient settings must NOT set Fallback=true, so a later subcommand
	// --credential-store flag can override an ambient "file" setting without
	// triggering a --fallback conflict.
	inv, err := newInvocation(reg, "", false)
	if err != nil {
		t.Fatalf("newInvocation: %v", err)
	}
	resolved, err := inv.ResolveCredentialStore()
	if err != nil {
		t.Fatalf("ResolveCredentialStore(settings): %v", err)
	}
	if resolved.CredentialStore != "file" || resolved.StoreScope != "file" || resolved.Fallback {
		t.Fatalf("settings resolution = %+v, want file/file/!fallback", resolved)
	}

	// 2. Ambient env overrides settings; explicit flag overrides env.
	nativeID := ""
	for _, s := range reg.CredentialStores() {
		if s.Capabilities().Native {
			nativeID = s.Meta().ID
			break
		}
	}
	if nativeID != "" {
		// Subcommand --credential-store <native> overrides ambient file settings cleanly.
		overridden, err := resolved.WithCredentialStore(nativeID, false)
		if err != nil {
			t.Fatalf("WithCredentialStore(%q) after ambient file resolution failed: %v", nativeID, err)
		}
		overriddenResolved, err := overridden.ResolveCredentialStore()
		if err != nil {
			t.Fatalf("ResolveCredentialStore(overridden): %v", err)
		}
		if overriddenResolved.CredentialStore != nativeID || overriddenResolved.StoreScope != "native" {
			t.Fatalf("overridden resolution = %+v, want %s/native", overriddenResolved, nativeID)
		}

		t.Setenv(core.EnvCredentialStore, "file")
		invFlag, err := newInvocation(reg, nativeID, false)
		if err != nil {
			t.Fatalf("newInvocation(native): %v", err)
		}
		resolvedFlag, err := invFlag.ResolveCredentialStore()
		if err != nil {
			t.Fatalf("ResolveCredentialStore(native): %v", err)
		}
		if resolvedFlag.CredentialStore != nativeID || resolvedFlag.StoreScope != "native" || resolvedFlag.Fallback {
			t.Fatalf("explicit native resolution = %+v, want %s/native/!fallback", resolvedFlag, nativeID)
		}

		// 3. Conflicting global and subcommand store flags are rejected (EN and FR).
		i18ntest.UseLocale(t, i18n.LocaleEnglish)
		if _, err := invFlag.WithCredentialStore("file", false); err == nil || !strings.Contains(err.Error(), "Select exactly one credential store.") {
			t.Fatalf("expected English conflict between global native store and subcommand file store, got %v", err)
		}

		// 4. --fallback + non-file --credential-store is rejected (EN and FR).
		if _, err := newInvocation(reg, nativeID, true); err == nil || !strings.Contains(err.Error(), "--fallback and --credential-store") {
			t.Fatalf("expected English conflict between --fallback and native --credential-store, got %v", err)
		}
		t.Run("french conflicts", func(t *testing.T) {
			i18ntest.UseLocale(t, i18n.LocaleFrench)
			if _, err := invFlag.WithCredentialStore("file", false); err == nil || !strings.Contains(err.Error(), "Sélectionnez exactement un trousseau") {
				t.Fatalf("expected French store conflict, got %v", err)
			}
			if _, err := newInvocation(reg, nativeID, true); err == nil || !strings.Contains(err.Error(), "sont incompatibles") {
				t.Fatalf("expected French fallback conflict, got %v", err)
			}
		})
	}

	// 5. Context round-trip preserves InvocationContext and StoreScope.
	ctx := resolved.Context(context.Background())
	gotInv, ok := invocationFromContext(ctx)
	if !ok || gotInv.Registry != reg || gotInv.StoreScope != "file" {
		t.Fatalf("invocationFromContext = (%+v, %v), want reg+file", gotInv, ok)
	}
	if scope, ok := credentialStoreScopeFromContext(ctx); !ok || scope != "file" {
		t.Fatalf("credentialStoreScopeFromContext = (%q, %v), want file", scope, ok)
	}
}

func TestInvocationContextHonorsSecretSourceEnv(t *testing.T) {
	setupTestEnv(t)
	t.Setenv(core.EnvSecretSource, "local")
	inv, err := newDefaultInvocation()
	if err != nil {
		t.Fatal(err)
	}
	if inv.SecretSource != "local" {
		t.Fatalf("SecretSource = %q, want local", inv.SecretSource)
	}
}

func TestInvocationContextOpenAuthStoreUsesCustomPluginRegistry(t *testing.T) {
	setupTestEnv(t)
	fakeStore := &stubPluginCredentialStore{values: map[plugins.CredentialKind]string{}}
	fakePlugin := &stubCredentialStorePlugin{id: "custom-vault", store: fakeStore}
	reg := plugins.NewRegistry()
	if err := reg.RegisterCredentialStore(fakePlugin); err != nil {
		t.Fatal(err)
	}
	inv, err := newInvocation(reg, "custom-vault", false)
	if err != nil {
		t.Fatalf("newInvocation(custom-vault): %v", err)
	}
	store, kind, err := inv.OpenAuthStore()
	if err != nil {
		t.Fatalf("OpenAuthStore(custom-vault): %v", err)
	}
	if kind != "custom-vault" || store == nil {
		t.Fatalf("OpenAuthStore = (%v, %q), want non-nil store and kind custom-vault", store, kind)
	}
	if err := store.Put(context.Background(), codebox.CredentialOpenAICompatible, "secret-val"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := store.Get(context.Background(), codebox.CredentialOpenAICompatible)
	if err != nil || got != "secret-val" {
		t.Fatalf("Get = (%q, %v), want secret-val", got, err)
	}
}

type stubCredentialStorePlugin struct {
	id    string
	store plugins.CredentialStore
}

func (p *stubCredentialStorePlugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: p.id, DisplayName: "Custom Vault"}
}
func (p *stubCredentialStorePlugin) Capabilities() plugins.CredentialStoreCapabilities {
	return plugins.CredentialStoreCapabilities{}
}
func (p *stubCredentialStorePlugin) Priority() int                     { return 10 }
func (p *stubCredentialStorePlugin) ConfigFields() []plugins.FieldSpec { return nil }
func (p *stubCredentialStorePlugin) Open(json.RawMessage) (plugins.CredentialStore, error) {
	return p.store, nil
}

type stubPluginCredentialStore struct {
	values map[plugins.CredentialKind]string
}

func (s *stubPluginCredentialStore) Kind() string { return "custom-vault" }
func (s *stubPluginCredentialStore) Get(_ context.Context, k plugins.CredentialKind) (string, error) {
	v, ok := s.values[k]
	if !ok {
		return "", plugins.ErrCredentialNotFound
	}
	return v, nil
}
func (s *stubPluginCredentialStore) Put(_ context.Context, k plugins.CredentialKind, v string) error {
	s.values[k] = v
	return nil
}
func (s *stubPluginCredentialStore) Remove(_ context.Context, k plugins.CredentialKind) error {
	delete(s.values, k)
	return nil
}
func (s *stubPluginCredentialStore) Verify(context.Context) error { return nil }
func (s *stubPluginCredentialStore) Generation(context.Context, plugins.CredentialKind) (string, error) {
	return "gen-1", nil
}

func TestModelRefIsLocalMatchesCustomInstanceID(t *testing.T) {
	providers := []codebox.ProviderSettings{
		{ID: "openrouter", Kind: codebox.ProviderOpenAICompatible, Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1"},
		{ID: "ollama", Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://127.0.0.1:11434/v1"},
	}
	if !modelRefIsLocal("ollama/qwen2.5:3b", providers) {
		t.Fatal("expected custom local instance ollama/qwen2.5:3b to be recognized as local")
	}
	if !modelRefIsLocal("local/llama3", providers) {
		t.Fatal("expected built-in local/llama3 to be recognized as local")
	}
	if modelRefIsLocal("openrouter/gpt-4.1", providers) {
		t.Fatal("openrouter/gpt-4.1 must not be recognized as local")
	}
	// Verify error mentions the unknown store when an invalid store is passed.
	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := newInvocation(reg, "nonexistent-store", false)
	if _, err := inv.ResolveCredentialStore(); err == nil || !strings.Contains(err.Error(), "nonexistent-store") {
		t.Fatalf("expected error mentioning nonexistent-store, got %v", err)
	}
}

func TestReconcileUserModelsWithoutLocalPrunesCustomLocalInstance(t *testing.T) {
	previous := []codebox.ProviderSettings{
		{ID: "openrouter", Kind: codebox.ProviderOpenAICompatible, Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1"},
		{ID: "ollama", Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://127.0.0.1:11434/v1"},
	}
	remaining := []codebox.ProviderSettings{
		{ID: "openrouter", Kind: codebox.ProviderOpenAICompatible, Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1"},
	}
	models := []string{"ollama/qwen2.5:3b", "openrouter/gpt-4.1"}
	filtered, reconciledDefault, changed := reconcileUserModelsWithoutLocalWithPrevious(models, "ollama/qwen2.5:3b", previous, remaining)
	if !changed {
		t.Fatal("expected changed=true when pruning custom local instance model")
	}
	if len(filtered) != 1 || filtered[0] != "openrouter/gpt-4.1" {
		t.Fatalf("filtered = %v, want [openrouter/gpt-4.1]", filtered)
	}
	if reconciledDefault != "openrouter/gpt-4.1" {
		t.Fatalf("reconciledDefault = %q, want openrouter/gpt-4.1", reconciledDefault)
	}
}

func TestSetupWizardStoreUsesInvocationFromContext(t *testing.T) {
	setupTestEnv(t)
	fakeStore := &stubPluginCredentialStore{values: map[plugins.CredentialKind]string{}}
	fakePlugin := &stubCredentialStorePlugin{id: "custom-vault", store: fakeStore}
	reg := plugins.NewRegistry()
	if err := reg.RegisterCredentialStore(fakePlugin); err != nil {
		t.Fatal(err)
	}
	inv, err := newInvocation(reg, "custom-vault", false)
	if err != nil {
		t.Fatal(err)
	}
	w := newSetupWizardWithStore(codebox.DefaultFS, t.TempDir(), "custom-vault", false, nil, nil)
	store, err := w.Store(inv.Context(context.Background()))
	if err != nil {
		t.Fatalf("w.Store(inv.Context): %v", err)
	}
	if err := store.Put(context.Background(), codebox.CredentialOpenAICompatible, "tok-123"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got := fakeStore.values[plugins.CredentialKind(codebox.CredentialOpenAICompatible)]; got != "tok-123" {
		t.Fatalf("custom plugin store did not receive Put value, got %q", got)
	}
}

func TestRunPropagatesGlobalCredentialStoreFlags(t *testing.T) {
	setupTestEnv(t)

	origRevoke := authRevokeCredentialFn
	var revokedStore string
	authRevokeCredentialFn = func(_ context.Context, _ InvocationContext, _ string, storeName string, _ string) (core.RevokeReport, error) {
		revokedStore = storeName
		return core.RevokeReport{}, nil
	}
	t.Cleanup(func() { authRevokeCredentialFn = origRevoke })

	// Repeating the same --credential-store globally and on a subcommand must not conflict.
	if code, err := run([]string{"--credential-store", "file", "auth", "remove", "--credential-store", "file"}); code != 0 || err != nil {
		t.Fatalf("run(same global+subcommand store) = (%d, %v), want (0, nil)", code, err)
	}
	if revokedStore != "file" {
		t.Fatalf("revokedStore = %q, want file", revokedStore)
	}

	// Conflicting global and subcommand --credential-store flags must fail cleanly with exit 2.
	if code, err := run([]string{"--credential-store", "file", "auth", "remove", "--credential-store", "other"}); code != 2 || err == nil {
		t.Fatalf("run(conflicting global+subcommand store) = (%d, %v), want (2, error)", code, err)
	}

	// Read-only commands stay usable even when ambient user settings point to an unknown store.
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion:   core.UserSettingsSchemaVersion,
		CredentialStore: "missing-store",
	}); err != nil {
		t.Fatal(err)
	}
	if code, err := run([]string{"plugins"}); code != 0 || err != nil {
		t.Fatalf("run(plugins with invalid ambient settings store) = (%d, %v), want (0, nil)", code, err)
	}
}

func TestValidateInitOptionsRejectsClearLocalWithCustomLocalModel(t *testing.T) {
	setupTestEnv(t)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: core.UserSettingsSchemaVersion,
		Providers: []codebox.ProviderSettings{
			{ID: "ollama", Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://127.0.0.1:11434/v1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	opts := initOptions{
		LocalServer: "none",
		Model:       "ollama/qwen2.5:3b",
		Set:         map[string]bool{"local-server": true, "model": true},
	}
	if err := validateInitOptions(opts); err == nil {
		t.Fatal("expected validateInitOptions to reject --local-server none with custom local instance model ollama/qwen2.5:3b")
	}

	if _, _, ok := resolveCatalogueProviderForModel(nil, "mistral/"); ok {
		t.Fatal("resolveCatalogueProviderForModel(mistral/) should return ok=false")
	}
	if _, _, ok := resolveCatalogueProviderForModel(nil, "local/"); ok {
		t.Fatal("resolveCatalogueProviderForModel(local/) should return ok=false")
	}
}
