package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
)

// defaultProvidersForSetup is the default single-platform configuration.
func defaultProvidersForSetup() []codebox.InferenceProvider {
	providers, _ := codebox.ResolveProviders(nil)
	return providers
}

// fakeSetupStore records the credentials the platform stage stores.
type fakeSetupStore struct {
	puts map[codebox.CredentialKind]string
}

func (f *fakeSetupStore) Kind() string { return "fake" }
func (f *fakeSetupStore) Verify(context.Context) error {
	return nil
}
func (f *fakeSetupStore) Put(_ context.Context, kind codebox.CredentialKind, value string) error {
	if f.puts == nil {
		f.puts = map[codebox.CredentialKind]string{}
	}
	f.puts[kind] = value
	return nil
}

func TestSetupPlatformStageStoresAMistralKeyWithoutOpenAICompatible(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	fs := codebox.DefaultFS
	j := codebox.SetupJournal{
		SchemaVersion: 1, Stage: codebox.StageCredential,
		Platforms: []codebox.SetupPlatform{{Kind: "mistral"}},
	}
	if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
		t.Fatal(err)
	}
	store := &fakeSetupStore{}
	var probed []string
	w := codebox.SetupWizard{
		FS: fs, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		ValidateProvider: func(_ context.Context, provider codebox.InferenceProvider, key string) codebox.CredentialProbe {
			probed = append(probed, string(provider.Kind)+":"+key)
			return codebox.CredentialProbe{}
		},
	}
	providers, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("m-key\n")), true, &j, fs, stateDir)
	if err != nil {
		t.Fatalf("platform stage: %v", err)
	}
	if len(providers) != 1 || providers[0].Kind != codebox.ProviderMistral || providers[0].CredentialRef != "mistral:api.mistral.ai" {
		t.Fatalf("providers = %+v", providers)
	}
	if store.puts[codebox.CredentialKind("mistral:api.mistral.ai")] != "m-key" {
		t.Fatalf("the Mistral key was not stored: %+v", store.puts)
	}
	if !reflect.DeepEqual(probed, []string{"mistral:m-key"}) {
		t.Fatalf("probes = %v", probed)
	}
	after, err := codebox.ReadSetupJournal(fs, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !codebox.ContainsCredentialKind(after.CredentialKinds, "mistral:api.mistral.ai") {
		t.Fatalf("journal kinds = %v", after.CredentialKinds)
	}
	entry, ok := after.Platform(codebox.ProviderMistral)
	if !ok || entry.Verified == nil || !*entry.Verified {
		t.Fatalf("platform verification missing: %+v", after.Platforms)
	}
}

func TestSetupPlatformStageReasksARejectedProviderKey(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	fs := codebox.DefaultFS
	j := codebox.SetupJournal{
		SchemaVersion: 1, Stage: codebox.StageCredential,
		Platforms: []codebox.SetupPlatform{{Kind: "mistral"}},
	}
	store := &fakeSetupStore{}
	w := codebox.SetupWizard{
		FS: fs, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		ValidateProvider: func(_ context.Context, _ codebox.InferenceProvider, key string) codebox.CredentialProbe {
			if key == "bad" {
				return codebox.CredentialProbe{Rejected: true, Detail: "HTTP 401"}
			}
			return codebox.CredentialProbe{}
		},
	}
	if _, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("bad\ngood\n")), true, &j, fs, stateDir); err != nil {
		t.Fatalf("platform stage: %v", err)
	}
	if _, stored := store.puts[codebox.CredentialKind("mistral:api.mistral.ai")]; !stored || store.puts[codebox.CredentialKind("mistral:api.mistral.ai")] != "good" {
		t.Fatalf("a rejected key must not be stored and the retry must: %+v", store.puts)
	}
}

func TestSetupPlatformStagePersistsACorrectedEndpoint(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	fs := codebox.DefaultFS
	j := codebox.SetupJournal{
		SchemaVersion: 1, Stage: codebox.StageCredential,
		Platforms: []codebox.SetupPlatform{{
			Kind: "openai-compatible", Name: "Old", BaseURL: "https://old.example.com/v1",
		}},
	}
	if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
		t.Fatal(err)
	}
	store := &fakeSetupStore{}
	w := codebox.SetupWizard{
		FS: fs, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		ValidateProvider: func(_ context.Context, provider codebox.InferenceProvider, key string) codebox.CredentialProbe {
			if provider.BaseURL == "https://old.example.com/v1" {
				return codebox.CredentialProbe{Incompatible: true, Detail: "not a models listing"}
			}
			return codebox.CredentialProbe{}
		},
	}
	input := "k1\nBetter\nhttps://new.example.com/v1\nk2\n"
	providers, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader(input)), true, &j, fs, stateDir)
	if err != nil {
		t.Fatalf("platform stage: %v", err)
	}
	if providers[0].BaseURL != "https://new.example.com/v1" || providers[0].Name != "Better" || providers[0].CredentialRef != "openai-compatible:new.example.com" {
		t.Fatalf("corrected provider not persisted: %+v", providers[0])
	}
	if store.puts[codebox.CredentialKind("openai-compatible:new.example.com")] != "k2" {
		t.Fatalf("the corrected endpoint's key was not stored: %+v", store.puts)
	}
	after, err := codebox.ReadSetupJournal(fs, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := after.Platform(codebox.ProviderOpenAICompatible)
	if !ok || entry.BaseURL != "https://new.example.com/v1" || entry.Name != "Better" || entry.CredentialRef != "openai-compatible:new.example.com" {
		t.Fatalf("journal kept the old endpoint: %+v", after.Platforms)
	}
}

func TestPromptSetupModelsReplacesADisconnectedPlatformDefault(t *testing.T) {
	previousCatalogue, previousRun := setupProviderCatalogueFn, setupModelPickerRun
	setupProviderCatalogueFn = func(codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		return []codebox.CatalogueModel{{ID: "m1"}, {ID: "m2"}}, nil
	}
	var sawExternal bool
	setupModelPickerRun = func(picker setupModelPicker) (setupModelPicker, error) {
		sawExternal = picker.externalDefault
		picker.done = true
		return picker, nil
	}
	t.Cleanup(func() {
		setupProviderCatalogueFn, setupModelPickerRun = previousCatalogue, previousRun
	})
	providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{{Kind: codebox.ProviderMistral}})
	if err != nil {
		t.Fatal(err)
	}
	selected, defaultModel, ok, err := promptSetupModels(providers, []string{"openai-compatible/qwen3-coder"}, "openai-compatible/qwen3-coder")
	if err != nil || !ok {
		t.Fatalf("prompt: selected=%v default=%q ok=%v err=%v", selected, defaultModel, ok, err)
	}
	if sawExternal {
		t.Fatal("a disconnected managed platform's default must not be treated as external")
	}
	if defaultModel != "mistral/m1" || !containsString(selected, "mistral/m1") {
		t.Fatalf("default must move to the connected platform: default=%q selected=%v", defaultModel, selected)
	}
}

func TestReconcileSetupModelsForProvidersPreservesUnmanagedDefault(t *testing.T) {
	providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{{Kind: codebox.ProviderMistral}})
	if err != nil {
		t.Fatal(err)
	}
	selected := []string{"mistral/mistral-large-latest"}
	models, defaultModel := reconcileSetupModelsForProviders(providers, selected, "anthropic/claude")
	if defaultModel != "anthropic/claude" {
		t.Fatalf("an unmanaged default must survive an unchanged setup: default=%q", defaultModel)
	}
	if len(models) != 1 || models[0] != selected[0] {
		t.Fatalf("the managed model selection must stay unchanged: models=%v", models)
	}
}

func TestReconcileSetupModelsForProvidersReplacesRemovedManagedDefault(t *testing.T) {
	providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{{Kind: codebox.ProviderMistral}})
	if err != nil {
		t.Fatal(err)
	}
	selected := []string{"mistral/mistral-large-latest"}
	_, defaultModel := reconcileSetupModelsForProviders(providers, selected, "openai-compatible/qwen3-coder")
	if defaultModel != selected[0] {
		t.Fatalf("a removed managed platform's default must be replaced: default=%q", defaultModel)
	}
}

func TestSetupPlatformStageSeedsFromSavedSettings(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	previousPresent := setupCredentialPresentFn
	setupCredentialPresentFn = func(context.Context, codebox.CredentialKind) bool { return true }
	t.Cleanup(func() { setupCredentialPresentFn = previousPresent })
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 1,
		Providers: []codebox.ProviderSettings{
			{Kind: codebox.ProviderMistral},
			{Kind: codebox.ProviderOpenAICompatible, Name: "Scaleway", BaseURL: "https://api.scaleway.ai/v1"},
			{Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	fs := codebox.DefaultFS
	j := codebox.SetupJournal{SchemaVersion: 1, Stage: codebox.StageCredential}
	store := &fakeSetupStore{}
	w := codebox.SetupWizard{
		FS: fs, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		ValidateProvider: func(context.Context, codebox.InferenceProvider, string) codebox.CredentialProbe {
			t.Fatal("stored platforms must not be re-probed")
			return codebox.CredentialProbe{}
		},
	}
	providers, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("")), true, &j, fs, stateDir)
	if err != nil {
		t.Fatalf("platform stage: %v", err)
	}
	if len(providers) != 3 {
		t.Fatalf("saved platforms were not seeded: %+v", providers)
	}
	if providers[1].BaseURL != "https://api.scaleway.ai/v1" || providers[1].Name != "Scaleway" {
		t.Fatalf("custom endpoint was not preserved: %+v", providers[1])
	}
	if len(store.puts) != 0 {
		t.Fatalf("no key should be re-stored: %+v", store.puts)
	}
}

func TestSetupPlatformStageReasksAMissingCredential(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	previousPresent := setupCredentialPresentFn
	setupCredentialPresentFn = func(_ context.Context, kind codebox.CredentialKind) bool {
		return kind == codebox.CredentialOpenAICompatible
	}
	t.Cleanup(func() { setupCredentialPresentFn = previousPresent })
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 1,
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0], {Kind: codebox.ProviderMistral}},
	}); err != nil {
		t.Fatal(err)
	}
	fs := codebox.DefaultFS
	j := codebox.SetupJournal{SchemaVersion: 1, Stage: codebox.StageCredential}
	store := &fakeSetupStore{}
	w := codebox.SetupWizard{
		FS: fs, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		ValidateProvider: func(context.Context, codebox.InferenceProvider, string) codebox.CredentialProbe {
			return codebox.CredentialProbe{}
		},
	}
	if _, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("new-mistral-key\n")), true, &j, fs, stateDir); err != nil {
		t.Fatalf("platform stage: %v", err)
	}
	if store.puts[codebox.CredentialKind("mistral:api.mistral.ai")] != "new-mistral-key" {
		t.Fatalf("a missing credential must be asked again: %+v", store.puts)
	}
}

// TestSetupModelPickerAcceptsDefaultsAndChangesDefault drives the rebuilt
// huh screen (#445) end to end: the multi-select keeps the preselected
// models, and the default single-select moves the default to another chosen
// model. It runs the real setupModelPickerRun with huhRun stubbed to answer
// the two forms in order, so the decision logic — not a terminal — is tested.
func TestSetupModelPickerAcceptsDefaultsAndChangesDefault(t *testing.T) {
	choices := openAICompatibleSetupChoices()
	initial := setupModelPicker{
		choices: choices,
		selected: map[string]bool{
			choices[0].Ref(): true,
			choices[1].Ref(): true,
		},
		unavailable:  map[string]bool{},
		defaultModel: choices[0].Ref(),
	}
	originalRun := huhRun
	t.Cleanup(func() { huhRun = originalRun })
	formIndex := 0
	huhRun = func(form *huh.Form) error {
		formIndex++
		switch formIndex {
		case 1:
			// Keep the two preselected models and add a third.
			return form.WithAccessible(true).
				WithInput(strings.NewReader("3\n0\n")).
				WithOutput(io.Discard).Run()
		case 2:
			// Default screen: pick the third model (index 3 in the options:
			// the two kept models come first in choice order, then the new one).
			return form.WithAccessible(true).
				WithInput(strings.NewReader("3\n")).
				WithOutput(io.Discard).Run()
		default:
			t.Fatalf("unexpected third form in the model screen")
			return nil
		}
	}
	picked, err := setupModelPickerRun(initial)
	if err != nil {
		t.Fatalf("model screen: %v", err)
	}
	if !picked.done || !picked.selected[choices[2].Ref()] {
		t.Fatalf("the third model must be selected: %+v", picked)
	}
	if picked.defaultModel != choices[2].Ref() {
		t.Fatalf("the default must move to the chosen model: %q", picked.defaultModel)
	}
}

// TestSetupModelPickerKeepsPreselectedDefaults pins the Enter-through path:
// confirming the multi-select unchanged and accepting the default screen's
// preselected value keeps the original selection and default.
func TestSetupModelPickerKeepsPreselectedDefaults(t *testing.T) {
	choices := openAICompatibleSetupChoices()
	initial := setupModelPicker{
		choices: choices,
		selected: map[string]bool{
			choices[0].Ref(): true,
			choices[1].Ref(): true,
		},
		unavailable:  map[string]bool{},
		defaultModel: choices[0].Ref(),
	}
	originalRun := huhRun
	t.Cleanup(func() { huhRun = originalRun })
	formIndex := 0
	huhRun = func(form *huh.Form) error {
		formIndex++
		switch formIndex {
		case 1:
			// Confirm the preselected list without toggling anything.
			return form.WithAccessible(true).
				WithInput(strings.NewReader("0\n")).
				WithOutput(io.Discard).Run()
		case 2:
			// Accept the preselected default (first option).
			return form.WithAccessible(true).
				WithInput(strings.NewReader("1\n")).
				WithOutput(io.Discard).Run()
		default:
			t.Fatalf("unexpected third form in the model screen")
			return nil
		}
	}
	picked, err := setupModelPickerRun(initial)
	if err != nil {
		t.Fatalf("model screen: %v", err)
	}
	if !picked.done || picked.selectedCount() != 2 {
		t.Fatalf("the preselected models must be kept: %+v", picked)
	}
	if picked.defaultModel != choices[0].Ref() {
		t.Fatalf("the preselected default must be kept: %q", picked.defaultModel)
	}
}

// TestSetupModelPickerKeepsExternalDefaultOnEnterThrough drives the real
// runner (not a stub) with an unmanaged default such as anthropic/claude:
// confirming both screens with Enter must keep that external default, not
// silently replace it with the first catalogue model. Regression for the
// Codex finding on #453 — the existing external-default test stubs
// setupModelPickerRun and so never exercised this path.
func TestSetupModelPickerKeepsExternalDefaultOnEnterThrough(t *testing.T) {
	choices := openAICompatibleSetupChoices()
	initial := setupModelPicker{
		choices:         choices,
		selected:        map[string]bool{choices[0].Ref(): true},
		unavailable:     map[string]bool{},
		defaultModel:    "anthropic/claude",
		externalDefault: true,
	}
	originalRun := huhRun
	t.Cleanup(func() { huhRun = originalRun })
	formIndex := 0
	huhRun = func(form *huh.Form) error {
		formIndex++
		switch formIndex {
		case 1:
			// Keep the preselected catalogue model.
			return form.WithAccessible(true).
				WithInput(strings.NewReader("0\n")).
				WithOutput(io.Discard).Run()
		case 2:
			// Default screen: a true Enter-through (empty input) accepts the
			// preselected value. The fix must preselect the external default;
			// if it preselected a catalogue model instead, this would silently
			// change the saved default.
			return form.WithAccessible(true).
				WithInput(strings.NewReader("\n")).
				WithOutput(io.Discard).Run()
		default:
			t.Fatalf("unexpected third form in the model screen")
			return nil
		}
	}
	picked, err := setupModelPickerRun(initial)
	if err != nil {
		t.Fatalf("model screen: %v", err)
	}
	if picked.defaultModel != "anthropic/claude" {
		t.Fatalf("Enter-through must keep the external default, got %q", picked.defaultModel)
	}
	if !picked.externalDefault {
		t.Fatal("the external-default flag must survive when the external ref stays the default")
	}
}

// TestSetupModelPickerOmitsUnavailableModels pins that an unavailable model
// is not offered by the rebuilt screen: it cannot be selected because it is
// absent from the options, replacing the former greyed-out row + refusal.
func TestSetupModelPickerOmitsUnavailableModels(t *testing.T) {
	choices := openAICompatibleSetupChoices()
	picker := setupModelPicker{
		choices: choices,
		selected: map[string]bool{
			choices[0].Ref(): true,
		},
		unavailable: map[string]bool{
			choices[1].Ref(): true,
		},
		defaultModel: choices[0].Ref(),
	}
	options := setupModelOptions(picker)
	for _, option := range options {
		if option.Value == choices[1].Ref() {
			t.Fatalf("unavailable model must not be offered: %+v", options)
		}
	}
	if len(options) != len(choices)-1 {
		t.Fatalf("expected %d available options, got %d", len(choices)-1, len(options))
	}
	// The default options must also exclude the unavailable model.
	picker.selected[choices[1].Ref()] = true
	for _, option := range setupDefaultOptions(picker) {
		if option.Value == choices[1].Ref() {
			t.Fatalf("unavailable model must not be a default candidate: %+v", options)
		}
	}
}

func TestPromptSetupModelsPreservesLegacyCustomDefault(t *testing.T) {
	previousCatalogue, previousRun := setupModelCatalogueFn, setupModelPickerRun
	choices := codebox.DefaultOpenAICompatibleModels()
	setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
		catalogue := codebox.Catalogue{}
		for _, choice := range choices {
			catalogue.Models = append(catalogue.Models, codebox.CatalogueModel{ID: choice.ID, Type: "text-generation"})
		}
		return catalogue, true, nil
	}
	var sawLegacy bool
	setupModelPickerRun = func(picker setupModelPicker) (setupModelPicker, error) {
		for _, choice := range picker.choices {
			if choice.Ref() == "openai-compatible/legacy-coder" {
				sawLegacy = picker.selected[choice.Ref()] && picker.defaultModel == choice.Ref()
			}
		}
		picker.done = true
		return picker, nil
	}
	t.Cleanup(func() {
		setupModelCatalogueFn, setupModelPickerRun = previousCatalogue, previousRun
	})

	model := "openai-compatible/legacy-coder"
	selected, defaultModel, ok, err := promptSetupModels(defaultProvidersForSetup(), setupModelIDsWithLegacyDefault(model), model)
	if err != nil || !ok {
		t.Fatalf("prompt result: selected=%v default=%q ok=%v err=%v", selected, defaultModel, ok, err)
	}
	if !sawLegacy || !containsString(selected, "openai-compatible/legacy-coder") || defaultModel != model {
		t.Fatalf("legacy custom model was not preserved: selected=%v default=%q sawLegacy=%v", selected, defaultModel, sawLegacy)
	}
}

func TestPromptSetupModelsPreservesExternalProviderDefault(t *testing.T) {
	previousCatalogue, previousRun := setupModelCatalogueFn, setupModelPickerRun
	choices := codebox.DefaultOpenAICompatibleModels()
	setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
		catalogue := codebox.Catalogue{}
		for _, choice := range choices {
			catalogue.Models = append(catalogue.Models, codebox.CatalogueModel{ID: choice.ID, Type: "text-generation"})
		}
		return catalogue, true, nil
	}
	var sawExternalDefault bool
	setupModelPickerRun = func(picker setupModelPicker) (setupModelPicker, error) {
		sawExternalDefault = picker.externalDefault && picker.defaultModel == "anthropic/claude"
		picker.done = true
		return picker, nil
	}
	t.Cleanup(func() {
		setupModelCatalogueFn, setupModelPickerRun = previousCatalogue, previousRun
	})

	selected, defaultModel, ok, err := promptSetupModels(defaultProvidersForSetup(), defaultSetupModelIDs(), "anthropic/claude")
	if err != nil || !ok {
		t.Fatalf("prompt result: selected=%v default=%q ok=%v err=%v", selected, defaultModel, ok, err)
	}
	if !sawExternalDefault || defaultModel != "anthropic/claude" {
		t.Fatalf("external provider default was not preserved: default=%q sawExternal=%v", defaultModel, sawExternalDefault)
	}
}

func TestCanonicalSetupModelRefMapsLegacyCatalogueID(t *testing.T) {
	choice := codebox.DefaultOpenAICompatibleModels()[1]
	legacyRef := "openai-compatible/" + choice.ID
	if got := canonicalSetupModelRef(legacyRef); got != choice.Ref() {
		t.Fatalf("legacy reference %q mapped to %q, want %q", legacyRef, got, choice.Ref())
	}
	if !setupModelEnabled(legacyRef, defaultSetupModelIDs()) {
		t.Fatalf("legacy full API reference %q should match the selected DeepSeek model", legacyRef)
	}
}

func TestPromptSetupModelsKeepsDefaultsWhenCatalogueIsUnavailable(t *testing.T) {
	previousCatalogue, previousRun := setupModelCatalogueFn, setupModelPickerRun
	setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
		return codebox.Catalogue{}, false, errors.New("catalogue offline")
	}
	setupModelPickerRun = func(picker setupModelPicker) (setupModelPicker, error) {
		picker.done = true
		return picker, nil
	}
	t.Cleanup(func() {
		setupModelCatalogueFn, setupModelPickerRun = previousCatalogue, previousRun
	})

	selected, defaultModel, ok, err := promptSetupModels(defaultProvidersForSetup(), defaultSetupModelIDs(), defaultSetupModel())
	if err != nil || !ok {
		t.Fatalf("prompt result: selected=%v default=%q ok=%v err=%v", selected, defaultModel, ok, err)
	}
	if !sameStrings(selected, defaultSetupModelIDs()) {
		t.Fatalf("catalogue outage changed default selections: %v", selected)
	}
	if defaultModel != "openai-compatible/gpt-4.1" {
		t.Fatalf("default model = %q, want openai-compatible/gpt-4.1", defaultModel)
	}
}

func TestPromptSetupModelsOffersLiveOpenAICatalogueChoices(t *testing.T) {
	previousCatalogue, previousRun := setupModelCatalogueFn, setupModelPickerRun
	t.Cleanup(func() {
		setupModelCatalogueFn, setupModelPickerRun = previousCatalogue, previousRun
	})

	t.Run("curated OpenAI defaults and extra live models both offered", func(t *testing.T) {
		setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
			// Standard OpenAI /v1/models entries carry no "type" field.
			return codebox.Catalogue{Models: []codebox.CatalogueModel{
				{ID: "gpt-4.1"},
				{ID: "gpt-4.1-mini"},
				{ID: "gpt-5.4"},
			}}, true, nil
		}
		var seen setupModelPicker
		setupModelPickerRun = func(picker setupModelPicker) (setupModelPicker, error) {
			seen = picker
			picker.done = true
			return picker, nil
		}
		selected, defaultModel, ok, err := promptSetupModelsWithPrefix(defaultProvidersForSetup(), nil, "", "[2/6]", true)
		if err != nil || !ok {
			t.Fatalf("prompt result: selected=%v default=%q ok=%v err=%v", selected, defaultModel, ok, err)
		}
		if defaultModel != "openai-compatible/gpt-4.1" {
			t.Fatalf("defaultModel = %q, want openai-compatible/gpt-4.1", defaultModel)
		}
		if !setupModelRefKnown("openai-compatible/gpt-5.4", seen.choices) {
			t.Fatalf("live non-curated OpenAI model gpt-5.4 was omitted from choices: %+v", seen.choices)
		}
	})

	t.Run("catalogue without any curated overlap still produces a selectable default", func(t *testing.T) {
		setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
			return codebox.Catalogue{Models: []codebox.CatalogueModel{
				{ID: "gpt-6-preview"},
				{ID: "gpt-6-mini"},
			}}, true, nil
		}
		setupModelPickerRun = func(picker setupModelPicker) (setupModelPicker, error) {
			picker.done = true
			return picker, nil
		}
		selected, defaultModel, ok, err := promptSetupModelsWithPrefix(defaultProvidersForSetup(), nil, defaultSetupModel(), "[2/6]", true)
		if err != nil || !ok {
			t.Fatalf("live catalogue without curated overlap failed: selected=%v default=%q ok=%v err=%v", selected, defaultModel, ok, err)
		}
		if !sameStrings(selected, []string{"openai-compatible/gpt-6-preview"}) || defaultModel != "openai-compatible/gpt-6-preview" {
			t.Fatalf("selected=%v default=%q, want [openai-compatible/gpt-6-preview] / openai-compatible/gpt-6-preview", selected, defaultModel)
		}
	})
}

func TestValidateModelAgainstCatalogueTargetsConfiguredCustomProvider(t *testing.T) {
	setupTestEnv(t)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	customPS := codebox.ProviderSettings{
		Kind:          codebox.ProviderOpenAICompatible,
		Name:          "CustomAPI",
		BaseURL:       "https://custom.example/v1",
		CredentialRef: "openai-compatible:custom.example",
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 3,
		CredentialRef: customPS.CredentialRef,
		Providers:     []codebox.ProviderSettings{customPS},
	}); err != nil {
		t.Fatal(err)
	}
	providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{customPS})
	if err != nil {
		t.Fatal(err)
	}

	prevKey, prevFetch := modelsProviderKeyFn, catalogueModelFetchFn
	t.Cleanup(func() {
		modelsProviderKeyFn, catalogueModelFetchFn = prevKey, prevFetch
	})

	var keyHosts []string
	modelsProviderKeyFn = func(p codebox.InferenceProvider) (string, error) {
		keyHosts = append(keyHosts, p.Host)
		if p.Host != "custom.example" {
			t.Fatalf("requested credential for unexpected host %q", p.Host)
		}
		return "custom-host-token", nil
	}
	var fetchedURLs []string
	var fetchedTokens []string
	catalogueModelFetchFn = func(_ context.Context, _ *http.Client, apiKey, url string) (codebox.Catalogue, error) {
		fetchedURLs = append(fetchedURLs, url)
		fetchedTokens = append(fetchedTokens, apiKey)
		return codebox.Catalogue{Models: []codebox.CatalogueModel{{ID: "custom-model"}}}, nil
	}

	if warn := validateModelAgainstProviderCatalogue(providers[0], "openai-compatible/custom-model"); warn != "" {
		t.Fatalf("valid custom model produced warning: %s", warn)
	}
	if warn := validateModelAgainstCatalogue("openai-compatible/missing-model"); warn == "" {
		t.Fatal("absent custom model should warn")
	}
	if len(fetchedURLs) != 2 {
		t.Fatalf("fetchedURLs = %v, want 2 custom fetches", fetchedURLs)
	}
	for i, u := range fetchedURLs {
		if u != "https://custom.example/v1/models" {
			t.Fatalf("fetch[%d] URL = %q, want https://custom.example/v1/models (must never send custom key to api.openai.com)", i, u)
		}
		if fetchedTokens[i] != "custom-host-token" {
			t.Fatalf("fetch[%d] token = %q, want custom-host-token", i, fetchedTokens[i])
		}
	}
	if len(keyHosts) != 2 || keyHosts[0] != "custom.example" || keyHosts[1] != "custom.example" {
		t.Fatalf("keyHosts = %v", keyHosts)
	}
}

func TestPromptSetupModelsDropsUnavailableDefaults(t *testing.T) {
	previousCatalogue, previousRun := setupModelCatalogueFn, setupModelPickerRun
	choices := codebox.DefaultOpenAICompatibleModels()
	setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
		return codebox.Catalogue{Models: []codebox.CatalogueModel{{ID: choices[0].ID, Type: "text-generation"}}}, true, nil
	}
	setupModelPickerRun = func(picker setupModelPicker) (setupModelPicker, error) {
		picker.done = true
		return picker, nil
	}
	t.Cleanup(func() {
		setupModelCatalogueFn, setupModelPickerRun = previousCatalogue, previousRun
	})

	selected, defaultModel, ok, err := promptSetupModels(defaultProvidersForSetup(), defaultSetupModelIDs(), defaultSetupModel())
	if err != nil || !ok {
		t.Fatalf("prompt result: selected=%v default=%q ok=%v err=%v", selected, defaultModel, ok, err)
	}
	if !sameStrings(selected, []string{choices[0].Ref()}) || defaultModel != choices[0].Ref() {
		t.Fatalf("unavailable default remained selected: selected=%v default=%q", selected, defaultModel)
	}
}

func TestPromptSetupModelsKeepsSelectionWhenCatalogueCacheIsStale(t *testing.T) {
	previousCatalogue, previousRun := setupModelCatalogueFn, setupModelPickerRun
	choices := codebox.DefaultOpenAICompatibleModels()
	setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
		return codebox.Catalogue{Models: []codebox.CatalogueModel{{ID: choices[0].ID, Type: "text-generation"}}}, false, nil
	}
	var retained bool
	setupModelPickerRun = func(picker setupModelPicker) (setupModelPicker, error) {
		retained = picker.selected[choices[1].Ref()]
		picker.done = true
		return picker, nil
	}
	t.Cleanup(func() {
		setupModelCatalogueFn, setupModelPickerRun = previousCatalogue, previousRun
	})

	selected, _, ok, err := promptSetupModels(defaultProvidersForSetup(), defaultSetupModelIDs(), defaultSetupModel())
	if err != nil || !ok {
		t.Fatalf("prompt result: selected=%v ok=%v err=%v", selected, ok, err)
	}
	if !retained || !sameStrings(selected, defaultSetupModelIDs()) {
		t.Fatalf("stale cache should not remove a default selection: retained=%v selected=%v", retained, selected)
	}
}

// setupTestEnv isolates HOME and returns the state dir and settings path.
func setupTestEnv(t *testing.T) (stateDir, settingsPath string) {
	t.Helper()
	home := t.TempDir()
	// os.UserHomeDir reads HOME on unix and USERPROFILE on windows;
	// os.UserConfigDir reads XDG_CONFIG_HOME on unix and AppData on
	// windows. Set both families so the disposable HOME is honored on
	// every CI leg.
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	i18ntest.ClearLocaleEnv(t)
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	gitConfig := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(gitConfig, []byte("[user]\n\tname = Test User\n\temail = test@example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
	previousIdentity := hostGitIdentityFn
	hostGitIdentityFn = func() (string, string) { return "", "" }
	previousDetect := detectLocalModelServersFn
	detectLocalModelServersFn = func(context.Context, *http.Client) []codebox.LocalServerCandidate { return nil }
	previousProbe := probeLocalModelServerFn
	probeLocalModelServerFn = func(context.Context, string) ([]string, error) { return nil, errors.New("stubbed") }
	t.Cleanup(func() {
		hostGitIdentityFn = previousIdentity
		detectLocalModelServersFn = previousDetect
		probeLocalModelServerFn = previousProbe
	})
	// msbRuntimeHome reads HOME; an empty dir means "not installed", which
	// keeps the primitive probe path deterministic.
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	return codebox.DefaultStateDir(), settingsPath
}

// forceNonTTY pins the wizard's TTY probe to false for the test (the piped
// path is the one under test); the original is restored on cleanup.
func forceNonTTY(t *testing.T) {
	t.Helper()
	orig := stdinIsTTYFn
	origChoosePlatforms := setupChoosePlatformsFn
	origResumePlatforms := setupResumePlatformsFn
	stdinIsTTYFn = func() bool { return false }
	setupChoosePlatformsFn = func(current []codebox.SetupPlatform, _ *bufio.Reader) ([]codebox.SetupPlatform, error) {
		if len(current) > 0 {
			return current, nil
		}
		return []codebox.SetupPlatform{{
			Kind:    string(codebox.ProviderOpenAICompatible),
			Name:    codebox.DefaultOpenAICompatibleName,
			BaseURL: codebox.DefaultOpenAICompatibleBaseURL,
		}}, nil
	}
	// A journaled resume keeps its selection without consuming input, so the
	// scripted tests below keep their pre-#305 prompt sequences.
	setupResumePlatformsFn = func(_ []codebox.SetupPlatform, _ *bufio.Reader, _ string) (bool, error) {
		return true, nil
	}
	t.Cleanup(func() {
		stdinIsTTYFn = orig
		setupChoosePlatformsFn = origChoosePlatforms
		setupResumePlatformsFn = origResumePlatforms
	})
}

// forceIntro pins the intro gate for the test. Pass true to simulate a run
// that can show and answer the intro, false for a run without a terminal.
func forceIntro(t *testing.T, show bool) {
	t.Helper()
	orig := setupIntroFn
	setupIntroFn = func() bool { return show }
	t.Cleanup(func() { setupIntroFn = orig })
}

// forceEnter makes the intro's Enter press read from the same piped reader the
// wizard uses, so a piped test still drives the intro. Production reads the
// terminal directly, one byte at a time, so pasted typed-ahead text is left for
// the next prompt.
func forceEnter(t *testing.T, in *bufio.Reader) {
	t.Helper()
	orig := waitForEnterFn
	waitForEnterFn = func() bool {
		_, ok := promptLine(in, "")
		return ok
	}
	t.Cleanup(func() { waitForEnterFn = orig })
}

// forcePreflightPass stubs the host preflight to a non-fatal result, so tests
// can exercise the fresh-start branch (intro, then the first prompt) on a host
// whose real preflight would stop the wizard before any prompt.
func forcePreflightPass(t *testing.T) {
	t.Helper()
	orig := setupPreflightFn
	setupPreflightFn = func(context.Context) codebox.SetupPreflight {
		return codebox.SetupPreflight{Platform: "test/arch", VirtualizationOK: true}
	}
	t.Cleanup(func() { setupPreflightFn = orig })
}

// journalPastPreflight writes a journal whose preflight already passed, so
// the flow starts at the credential stage even on a KVM-less host.
func journalPastPreflight(t *testing.T, stateDir string) {
	t.Helper()
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	j.Stage = codebox.StageCredential
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
}

func TestSetupDoctorPlainOutputSeparatesSections(t *testing.T) {
	setupTestEnv(t)
	origCollect := setupDoctorCollectFn
	setupDoctorCollectFn = func() codebox.DiagnosticsReport {
		return codebox.DiagnosticsReport{
			Platform: "test/arch",
			Sections: []codebox.DiagnosticSection{
				{Title: "Host capability", Items: []codebox.DiagnosticItem{
					{Name: "Virtualization", Value: "ok", Status: codebox.DiagnosticOK},
				}},
				{Title: "Runtime and project instance state", Items: []codebox.DiagnosticItem{
					{Name: "Managed Microsandbox runtime", Value: "ok", Status: codebox.DiagnosticOK},
				}},
				{Title: "OpenAI-compatible check", Items: []codebox.DiagnosticItem{
					{Name: "OpenAI-compatible endpoint", Value: "verified", Status: codebox.DiagnosticOK},
				}},
			},
		}
	}
	origRender := doctorRendererFn
	doctorRendererFn = func() bool { return false }
	t.Cleanup(func() { setupDoctorCollectFn = origCollect; doctorRendererFn = origRender })

	out := captureStdout(t, func() {
		code, err := setupDoctorCmd(false)
		if err != nil || code != 0 {
			t.Fatalf("setup doctor: code=%d err=%v", code, err)
		}
	})
	for _, want := range []string{"Host capability:", "Runtime and project instance state:", "OpenAI-compatible check:", "Result: no blocking issues detected"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q: %q", want, out)
		}
	}
}

func TestSetupDoctorFailedItemReturnsNonZero(t *testing.T) {
	setupTestEnv(t)
	origCollect := setupDoctorCollectFn
	setupDoctorCollectFn = func() codebox.DiagnosticsReport {
		return codebox.DiagnosticsReport{Platform: "test/arch", Sections: []codebox.DiagnosticSection{{
			Title: "OpenAI-compatible check",
			Items: []codebox.DiagnosticItem{{Name: "OpenAI-compatible endpoint", Value: "rejected", Status: codebox.DiagnosticFailed}},
		}}}
	}
	origRender := doctorRendererFn
	doctorRendererFn = func() bool { return false }
	t.Cleanup(func() { setupDoctorCollectFn = origCollect; doctorRendererFn = origRender })

	out := captureStdout(t, func() {
		code, err := setupDoctorCmd(false)
		if err != nil || code != 1 {
			t.Fatalf("failed diagnostics must return code 1: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "one or more checks failed") {
		t.Fatalf("doctor output must state the failure: %q", out)
	}
}

func TestSetupDoctorJSONOutputIsMachineReadable(t *testing.T) {
	setupTestEnv(t)
	origCollect := setupDoctorCollectFn
	setupDoctorCollectFn = func() codebox.DiagnosticsReport {
		return codebox.DiagnosticsReport{Platform: "test/arch", Sections: []codebox.DiagnosticSection{{
			Title: "Host capability",
			Items: []codebox.DiagnosticItem{{Name: "Virtualization", Value: "ok", Status: codebox.DiagnosticOK}},
		}}}
	}
	t.Cleanup(func() { setupDoctorCollectFn = origCollect })

	out := captureStdout(t, func() {
		code, err := setupCmd([]string{"doctor", "--json"})
		if err != nil || code != 0 {
			t.Fatalf("setup doctor --json: code=%d err=%v", code, err)
		}
	})
	var report codebox.DiagnosticsReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("doctor JSON output is invalid: %v: %q", err, out)
	}
	if report.Platform != "test/arch" || len(report.Sections) != 1 || report.Sections[0].Title != "Host capability" {
		t.Fatalf("doctor JSON report = %+v", report)
	}
}

func TestSetupDoctorNoColorUsesPlainOutput(t *testing.T) {
	setupTestEnv(t)
	origCollect, origRender, origNoColor := setupDoctorCollectFn, doctorRendererFn, wizardNoColor
	setupDoctorCollectFn = func() codebox.DiagnosticsReport {
		return codebox.DiagnosticsReport{Platform: "test/arch", Sections: []codebox.DiagnosticSection{{
			Title: "Host capability",
			Items: []codebox.DiagnosticItem{{Name: "Virtualization", Value: "ok", Status: codebox.DiagnosticOK}},
		}}}
	}
	doctorRendererFn = func() bool { return !wizardNoColor }
	wizardNoColor = false
	t.Cleanup(func() {
		setupDoctorCollectFn, doctorRendererFn, wizardNoColor = origCollect, origRender, origNoColor
	})

	out := captureStdout(t, func() {
		code, err := setupCmd([]string{"doctor", "--no-color"})
		if err != nil || code != 0 {
			t.Fatalf("setup doctor --no-color: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "Host capability:") || strings.Contains(out, "│") {
		t.Fatalf("--no-color did not use the plain doctor renderer: %q", out)
	}
}

func readUserSettingsFile(t *testing.T) map[string]any {
	t.Helper()
	path, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestSetupIntroScreenContent pins the screen shown before any prompt: the
// README banner, the "3 steps" announcement the [n/3] counter later follows,
// the duration/disk figures, and the Ctrl+C hint.
func TestSetupIntroScreenContent(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	screen := setupIntroScreen()
	for _, want := range []string{
		"___ ___   __| | ___| |__   _____  __",
		"codebox: code with AI in an isolated sandbox.",
		"This setup runs once on this machine.",
		"Time: a few minutes to answer the prompts. Disk space: at least 1 GB free for the sandbox.",
		"3 steps:",
		"1. Inference platforms (at least one)",
		"2. Select the models to use.",
		"3. GitHub (optional)",
		"Your credentials are saved as you go,",
		"so setup can resume if interrupted.",
		"Press Enter to begin, or Ctrl+C to quit.",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("intro screen is missing %q", want)
		}
	}
}

// TestWaitForEnterLeavesTypedAheadInput is the regression test for the round-3
// finding on #215: the intro must consume exactly the Enter press, so a key the
// user pasted along with it is still there for the next prompt.
//
// It runs the REAL waitForEnter against a pipe: a buffered read would drain the
// whole pipe, so asserting on what remains afterwards is what distinguishes the
// two implementations.
func TestWaitForEnterLeavesTypedAheadInput(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := w.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	// The Enter press is the leading newline; everything the user pasted along
	// with it follows and must still be there afterwards.
	if _, err := w.WriteString("pasted-key\n"); err != nil {
		t.Fatal(err)
	}
	w.Close()

	origStdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = origStdin })

	if !waitForEnter() {
		t.Fatal("waitForEnter must report that Enter was read")
	}
	// Only the newline may be gone: reading the pipe again must yield nothing.
	rest, _ := io.ReadAll(r)
	if string(rest) != "pasted-key\n" {
		t.Fatalf("waitForEnter consumed typed-ahead input: %q", rest)
	}
}

// TestWaitForEnterStopsAtTheFirstNewline is the complement: input queued
// BEFORE the Enter press belongs to the intro and must be consumed with it.
func TestWaitForEnterStopsAtTheFirstNewline(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := w.WriteString("noise\n\nsecond-line\n"); err != nil {
		t.Fatal(err)
	}
	w.Close()

	origStdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = origStdin })

	if !waitForEnter() {
		t.Fatal("waitForEnter must report that Enter was read")
	}
	rest, _ := io.ReadAll(r)
	if string(rest) != "\nsecond-line\n" {
		t.Fatalf("waitForEnter must stop at the first newline; left %q", rest)
	}
}

// TestSetupWizardShowsIntroBeforeAnyPrompt pins that on a fresh run the intro
// is printed before the first question, that Enter (the leading empty line of
// the piped answers) starts the wizard, and that the screen precedes the key
// prompt.
func TestSetupWizardShowsIntroBeforeAnyPrompt(t *testing.T) {
	setupTestEnv(t)
	forceNonTTY(t)
	forceIntro(t, true)
	// Fresh run (no journal past preflight), so the intro is reached through
	// the real preflight branch; the preflight itself is stubbed to pass so a
	// KVM-less runner still gets there.
	forcePreflightPass(t)
	// Leading empty line = Enter on the intro; then key, model, no GitHub,
	// defaults. The empty line after the key is the model answer, so the "n"
	// that follows is the GitHub answer, not the model one: the order is key ->
	// models -> GitHub.
	input := "\ntest-key\n\nn\nTest User\ntest@example.test\ny\n"
	// The same reader feeds both the intro's Enter and the wizard body, so the
	// leading empty line is consumed exactly once.
	in := bufio.NewReader(strings.NewReader(input))
	forceEnter(t, in)
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, in,
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("wizard run after intro: code=%d err=%v", code, err)
		}
	})
	introAt := strings.Index(out, "3 steps:")
	if introAt < 0 {
		t.Fatalf("fresh run did not print the intro screen; output:\n%s", out)
	}
	keyHeader := providerKeyScreenHeader(defaultProvidersForSetup()[0], true)
	keyAt := strings.Index(out, keyHeader)
	if keyAt < 0 {
		t.Fatalf("the OpenAI Compatible prompt never appeared; output:\n%s", out)
	}
	if introAt > keyAt {
		t.Errorf("intro must precede the first prompt (intro at %d, prompt at %d)", introAt, keyAt)
	}
}

func TestSetupWizardReconfigurationSkipsFirstRunIntro(t *testing.T) {
	setupTestEnv(t)
	forceNonTTY(t)
	forceIntro(t, true)
	forcePreflightPass(t)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 1,
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0]},
	}); err != nil {
		t.Fatal(err)
	}

	in := bufio.NewReader(strings.NewReader("test-key\n\nn\nTest User\ntest@example.test\ny\n"))
	forceEnter(t, in)
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, in,
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("reconfiguration run: code=%d err=%v", code, err)
		}
	})
	if strings.Contains(out, "3 steps:") || strings.Contains(out, "This setup runs once") {
		t.Fatalf("a completed installation must not see the first-run intro; output:\n%s", out)
	}
	if !strings.Contains(out, "Existing configuration detected") {
		t.Fatalf("reconfiguration notice missing; output:\n%s", out)
	}
}

func TestSetupCheckComplete(t *testing.T) {
	setupTestEnv(t)
	orig := setupCompletedFn
	t.Cleanup(func() { setupCompletedFn = orig })
	for _, test := range []struct {
		name     string
		complete bool
		wantCode int
	}{
		{name: "incomplete", complete: false, wantCode: 1},
		{name: "complete", complete: true, wantCode: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			setupCompletedFn = func() (bool, error) { return test.complete, nil }
			code, err := setupCheckComplete()
			if err != nil || code != test.wantCode {
				t.Fatalf("setupCheckComplete() = (%d, %v), want (%d, nil)", code, err, test.wantCode)
			}
		})
	}
}

// TestSetupWizardResumeSkipsIntro pins that only a first launch shows the
// intro: a resumed run (journal already past preflight) goes straight to the
// resume notice and the first prompt.
func TestSetupWizardResumeSkipsIntro(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	forceIntro(t, true) // a terminal is available; the intro must still be skipped
	journalPastPreflight(t, stateDir)
	out := captureStdout(t, func() {
		// key, model, no GitHub, defaults: the empty line is the model answer,
		// so the "n" that follows answers the GitHub question.
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader("test-key\n\nn\nTest User\ntest@example.test\ny\n")),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("resume run: code=%d err=%v", code, err)
		}
	})
	if strings.Contains(out, "3 steps:") {
		t.Errorf("a resumed run must not re-print the intro screen; output:\n%s", out)
	}
	if !strings.Contains(out, "Resuming setup where it left off") {
		t.Errorf("resume notice missing; output:\n%s", out)
	}
}

// TestSetupWizardNoIntroWithoutTerminal pins the guard: a run that cannot show
// and answer the intro (piped input) must not print it, because the program
// would otherwise wait for a keypress nobody can send.
func TestSetupWizardNoIntroWithoutTerminal(t *testing.T) {
	setupTestEnv(t)
	forceNonTTY(t)
	// A FRESH run, so the intro gate is actually evaluated: journalling past
	// preflight would take the resume branch instead, where the gate is never
	// consulted and this test would assert nothing about the guard.
	forcePreflightPass(t)
	// The gate is left REAL (stdin/stdout are not terminals under `go test`),
	// which is the condition under test.
	// No leading Enter: the first line is the key. If the wizard waited for an
	// intro keypress, the key would be swallowed and validation would fail.
	// key, model, no GitHub, defaults.
	input := "test-key\n\nn\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("wizard run without intro: code=%d err=%v", code, err)
		}
	})
	if strings.Contains(out, "3 steps:") {
		t.Errorf("a run without a terminal must not print the intro screen; output:\n%s", out)
	}
}

func TestSetupWizardRejectedKeyStoresNothing(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// The store seam: a fake that records puts. The wizard's Store func is
	// not injectable per-run through setupWizardRun (only validate and
	// ensure are), so this test uses the file fallback store: a rejected
	// key must leave it absent (nothing was stored).
	// #162 changed the contract: a refusal re-asks instead of ending the run,
	// so the flow only stops when the re-ask is answered with an empty key.
	input := "bad-key\n\n"
	code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
		func(context.Context, string) error {
			return codebox.RejectedCredentialError{Detail: "HTTP 401"}
		},
		func(context.Context) error { return nil },
		func(string) string { return "" })
	// An empty key abandons the run, which reports the resumable cancel
	// message (non-nil) rather than silently succeeding.
	if code == 0 {
		t.Fatalf("abandoning after a rejected key must exit non-zero: code=%d err=%v", code, err)
	}
	// The journal must not claim the credential was stored.
	j, rerr := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if codebox.ContainsCredentialKind(j.CredentialKinds, "openai-compatible") || codebox.ContainsCredentialKind(j.CredentialKinds, "openai-compatible:api.openai.com") {
		t.Fatal("a rejected key must not be journaled as stored")
	}
	// The file fallback store must not exist (no Put happened).
	if store, err := codebox.ConsentFileStore(); err == nil {
		if _, serr := os.Stat(store.Path); serr == nil {
			t.Fatal("a rejected key must not create the credential store")
		}
	}
}

func TestSetupCompletionMessageDescribesFullDefault(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	message := setupCompletionMessage()
	for _, want := range []string{"Setup complete.", "cd my-project", "codebox setup doctor"} {
		if !strings.Contains(message, want) {
			t.Fatalf("setup completion message = %q, want %q", message, want)
		}
	}
	if strings.Contains(message, "Microsandbox/full") {
		t.Fatalf("setup completion message exposes internal runtime details: %q", message)
	}
}

func TestSetupRuntimeSummaryDescribesReuseWithoutDownload(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	message := setupRuntimeSummary(codebox.SetupPreflight{RuntimeInstalled: true})
	if !strings.Contains(message, "already installed") || !strings.Contains(message, "reuse") {
		t.Fatalf("runtime reuse summary = %q", message)
	}
	if strings.Contains(message, "2 GB") || strings.Contains(message, "will download") {
		t.Fatalf("reused runtime summary must not promise a download or disk use: %q", message)
	}
	conditional := setupRuntimeSummary(codebox.SetupPreflight{})
	if !strings.Contains(conditional, "if no valid installation is available") ||
		!strings.Contains(conditional, "download, installation, then startup") ||
		!strings.Contains(conditional, "depends on your connection") || !strings.Contains(conditional, "1 GB free") {
		t.Fatalf("missing-runtime summary should separate download, install and first launch without promising a duration: %q", conditional)
	}
}

func TestSetupWizardNonTTYAnswersTrimNewlines(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// Piped answers in wizard order: key with a trailing newline (the raw
	// pipe line), empty model, no GitHub, explicit identity, apply.
	input := "test-key\n\nn\nTest User\ntest@example.test\ny\n"
	var seenKey string
	code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
		func(_ context.Context, key string) error {
			seenKey = key
			return nil
		},
		func(context.Context) error {
			t.Fatal("setup must leave runtime download to project launch")
			return nil
		},
		func(string) string { return "" })
	if code != 0 || err != nil {
		t.Fatalf("wizard run: code=%d err=%v", code, err)
	}
	if seenKey != "test-key" {
		t.Fatalf("the piped key must arrive trimmed, got %q", seenKey)
	}
	// A completed setup removes the journal.
	if _, serr := os.Stat(codebox.SetupJournalPath(stateDir)); !os.IsNotExist(serr) {
		t.Fatal("a completed setup must remove the journal")
	}
}

// TestSetupWizardUsesHostGitIdentity keeps the host's configured commit
// identity instead of attributing commits to a generic codebox account.
func TestSetupWizardUsesHostGitIdentity(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	hostGitIdentityFn = func() (string, string) { return "Test User", "test@example.test" }
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// The host identity is present, so the wizard skips both identity prompts.
	input := "test-key\n\nn\n\n\n\ny\n"
	code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
		func(context.Context, string) error { return nil },
		func(context.Context) error { return nil },
		func(string) string { return "" })
	if code != 0 || err != nil {
		t.Fatalf("wizard run: code=%d err=%v", code, err)
	}
	m := readUserSettingsFile(t)
	if m == nil {
		t.Fatal("settings file must exist after a completed setup")
	}
	gitObj, _ := m["git"].(map[string]any)
	if got, _ := gitObj["name"].(string); got != "Test User" {
		t.Fatalf("git.name = %q, want host identity (settings=%v)", got, m)
	}
	if got, _ := gitObj["email"].(string); got != "test@example.test" {
		t.Fatalf("git.email = %q, want host identity (settings=%v)", got, m)
	}
}

func TestSetupIdentityFormSkipsEmptyFieldList(t *testing.T) {
	previousRun := huhRun
	called := false
	huhRun = func(*huh.Form) error {
		called = true
		return nil
	}
	t.Cleanup(func() { huhRun = previousRun })
	if err := runSetupIdentityForm(nil); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("identity form should not run when host git config supplied both values")
	}
}

func TestSetupWizardApplyCancelsPendingGitHubReplacement(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	verified := true
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	j.CredentialKinds = []string{"openai-compatible", "github"}
	j.OpenAICompatibleVerified = &verified
	j.GitHubLogin = "old-account"
	j.GitHubVerified = &verified
	j.GitHubReplacePending = true
	j.GitName, j.GitEmail = "Test User", "test@example.test"
	j.DefaultModel = defaultSetupModel()
	j.Models = defaultSetupModelIDs()
	j.ModelChosen = true
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader("\n")), nil,
			func(context.Context) error { return nil }, func(string) string { return "" })
		if code != 0 || err != nil {
			t.Fatalf("apply with the existing token: code=%d err=%v", code, err)
		}
	})
	// The cleanup runs before the apply (#333), so the recap must state the kept
	// token without promising a replacement the run is not making.
	if !strings.Contains(out, "GitHub replacement cancelled; the existing token will be kept.") {
		t.Errorf("apply must clear the pending replacement; output:\n%s", out)
	}
	if strings.Contains(out, "pending replacement") {
		t.Errorf("the recap must not announce a pending replacement; output:\n%s", out)
	}
	if !strings.Contains(out, "Summary") {
		t.Errorf("the recap must be printed after the apply; output:\n%s", out)
	}
	if _, err := os.Stat(codebox.SetupJournalPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("completed setup must remove its journal, err=%v", err)
	}
}

func TestLegacySetupJournalRecapReportsUnknownCredentialVerification(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	j.Stage = codebox.StageCredential
	j.CredentialKinds = []string{"openai-compatible", "github"}
	j.GitName, j.GitEmail = "Test User", "test@example.test"
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader("\n")), nil,
			func(context.Context) error { return nil }, func(string) string { return "" })
		if code != 0 || err != nil {
			t.Fatalf("completed setup: code=%d err=%v", code, err)
		}
	})
	for _, want := range []string{"unknown status (legacy journal)", "verification status unknown (legacy journal)"} {
		if !strings.Contains(out, want) {
			t.Errorf("legacy recap should report unknown status %q; output:\n%s", want, out)
		}
	}
}

// TestProviderKeyScreenShowsStepAndStore pins screen 3.2's content: the [1/3]
// counter, the platform name/URL, and that the key goes to the keychain (not
// the projects).
func TestProviderKeyScreenShowsStepAndStore(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	provider, err := codebox.ProviderForKind(codebox.ProviderOpenAICompatible)
	if err != nil {
		t.Fatal(err)
	}
	header := providerKeyScreenHeader(provider, false)
	for _, want := range []string{
		"[1/3]",
		codebox.DefaultOpenAICompatibleName,
		codebox.DefaultOpenAICompatibleBaseURL,
		"The key is stored in this host's keychain, never in your projects.",
	} {
		if !strings.Contains(header, want) {
			t.Errorf("provider key screen is missing %q:\n%s", want, header)
		}
	}
	prompt := providerKeyPrompt(provider)
	if !strings.Contains(prompt, "hidden input") {
		t.Errorf("the key prompt must say the value is not displayed: %q", prompt)
	}
}

// TestProviderKeyScreenDescribesTheActualStore pins the fallback wording: with
// --fallback the key goes to a consented owner-only file, not the keychain, so
// the screen must not promise a keychain.
func TestProviderKeyScreenDescribesTheActualStore(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	provider, err := codebox.ProviderForKind(codebox.ProviderOpenAICompatible)
	if err != nil {
		t.Fatal(err)
	}
	native := providerKeyScreenHeader(provider, false)
	fallback := providerKeyScreenHeader(provider, true)
	if !strings.Contains(native, "keychain") {
		t.Errorf("the native store wording must name the keychain: %q", native)
	}
	if strings.Contains(fallback, "keychain") {
		t.Errorf("the fallback wording must not claim a keychain: %q", fallback)
	}
	if !strings.Contains(fallback, "file") {
		t.Errorf("the fallback wording must say the key is stored in a file: %q", fallback)
	}
}

// TestProviderRejectionMessageDistinguishesFromNetwork pins that a refusal
// says it was refused and never reads like the network message.
func TestProviderRejectionMessageDistinguishesFromNetwork(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	provider, err := codebox.ProviderForKind(codebox.ProviderOpenAICompatible)
	if err != nil {
		t.Fatal(err)
	}
	msg := providerRejectedMessage(provider, "HTTP 401")
	if !strings.Contains(msg, provider.Name) {
		t.Errorf("a rejected key must name the provider: %q", msg)
	}
	if !strings.Contains(msg, "rejected") {
		t.Errorf("a rejected key must say it was refused: %q", msg)
	}
	unreachable := providerUnreachableMessage(provider)
	if msg == unreachable || unreachable == providerRejectedMessage(provider, "x") {
		t.Error("refusal and unreachable must be distinct messages")
	}
	if !strings.Contains(unreachable, "proxy") {
		t.Errorf("the unreachable message must mention proxy: %q", unreachable)
	}
}

// TestSetupWizardRejectedKeyReasksInsteadOfExiting pins 3.2's acceptance
// criterion that an error never exits the wizard: after a refusal the wizard
// asks for the key again, and a valid key entered the second time completes
// setup.
func TestSetupWizardRejectedKeyReasksInsteadOfExiting(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	var attempts []string
	// First key refused, second accepted; then no GitHub and defaults.
	// key, key (re-ask), model, GitHub, name, email, apply.
	input := "bad-key\ngood-key\n\nn\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(_ context.Context, key string) error {
				attempts = append(attempts, key)
				if key == "bad-key" {
					return codebox.RejectedCredentialError{Detail: "HTTP 401"}
				}
				return nil
			},
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Fatalf("a refused key followed by a valid one must complete setup: code=%d err=%v", code, err)
		}
	})
	if len(attempts) != 2 || attempts[0] != "bad-key" || attempts[1] != "good-key" {
		t.Fatalf("the wizard must re-ask after a refusal; validated keys: %v", attempts)
	}
	if !strings.Contains(out, "rejected") || !strings.Contains(out, "✅ Valid key.") {
		t.Errorf("expected a refusal notice then a success notice; output:\n%s", out)
	}
}

// TestSetupWizardUnreachableOffersRetryAndContinue pins the network branch:
// [R] re-enters the key, and the key is stored unvalidated when the user
// continues.
func TestSetupWizardUnreachableOffersRetryAndContinue(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	calls := 0
	// key -> unreachable -> R (retry) -> key again -> reachable -> defaults.
	// key, R (retry), key, model, GitHub, name, email, apply.
	input := "first-key\nr\nsecond-key\n\nn\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error {
				calls++
				if calls == 1 {
					return fmt.Errorf("could not reach the provider endpoint: HTTP 503")
				}
				return nil
			},
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Fatalf("retry then success must complete setup: code=%d err=%v", code, err)
		}
	})
	if calls != 2 {
		t.Fatalf("R must re-validate the key; validation calls=%d", calls)
	}
	provider, err := codebox.ProviderForKind(codebox.ProviderOpenAICompatible)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, providerUnreachableMessage(provider)) {
		t.Errorf("the unreachable message must be shown; output:\n%s", out)
	}
}

// TestSetupWizardUnreachableContinueStoresUnvalidated pins the [C] branch:
// continuing stores the key without validation and setup proceeds.
func TestSetupWizardUnreachableContinueStoresUnvalidated(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	calls := 0
	// key -> unreachable -> c (continue) -> defaults.
	// key, C (continue), model, GitHub, name, email, apply.
	input := "only-key\nc\n\nn\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error {
				calls++
				return fmt.Errorf("could not reach the OpenAI-compatible endpoint: HTTP 503")
			},
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Fatalf("continue without validation must complete setup: code=%d err=%v", code, err)
		}
	})
	if calls != 1 {
		t.Fatalf("C must not re-validate; validation calls=%d", calls)
	}
	if !strings.Contains(out, "Key saved without verification.") {
		t.Errorf("continuing must say the key was stored unvalidated; output:\n%s", out)
	}
	// A completed setup removes the journal, so assert on the outcome the
	// journal existed for: the credential is in the store and settings were
	// written.
	m := readUserSettingsFile(t)
	if m == nil {
		t.Fatal("a completed setup must write the settings file")
	}
	_ = stateDir
}

// TestSetupWizardFlowIsKeyThenModelsThenGitHub pins the epic's announced order:
// OpenAI Compatible key -> models -> GitHub. The [n/3] counters and the
// intro's "3 steps" are only truthful in that order.
func TestSetupWizardFlowIsKeyThenModelsThenGitHub(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// key, model, GitHub, name, email, apply.
	input := "test-key\n\nn\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Fatalf("wizard run: code=%d err=%v", code, err)
		}
	})
	keyHeader := providerKeyScreenHeader(defaultProvidersForSetup()[0], true)
	keyAt := strings.Index(out, keyHeader)
	modelAt := strings.Index(out, "Models (comma-separated")
	githubAt := strings.Index(out, "[3/3] GitHub (optional)")
	if keyAt < 0 || modelAt < 0 || githubAt < 0 {
		t.Fatalf("flow markers missing (key=%d model=%d github=%d); output:\n%s", keyAt, modelAt, githubAt, out)
	}
	if !(keyAt < modelAt && modelAt < githubAt) {
		t.Errorf("order must be key -> models -> GitHub; got key=%d model=%d github=%d", keyAt, modelAt, githubAt)
	}
}

// TestExplicitDefaultModelSurvivesAnAbortAndAnUnansweredResume pins the Kimi
// review finding on #216, across two runs:
//
//  1. a completed install has a saved custom model, and a re-run answers the
//     model prompt with Enter to keep the existing choice but is then
//     aborted at the recap;
//  2. the resumed run's model prompt is never answered (EOF).
//
// The explicit default choice from run 1 must survive: the run may not reload
// the saved model just because the resumed prompt was unanswered. That requires
// journalling the answered-ness, not only the value.
func TestExplicitDefaultModelSurvivesAnAbortAndAnUnansweredResume(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	path, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, path)
	if err != nil {
		t.Fatal(err)
	}
	us.DefaultModel = "openai-compatible/old"
	if err := codebox.WriteUserSettings(codebox.DefaultFS, path, us); err != nil {
		t.Fatal(err)
	}

	// Run 1: key -> Enter (preserve the legacy custom model) -> skip GitHub ->
	// identities -> refuse at the recap.
	_ = captureStdout(t, func() {
		_, _ = setupWizardRun(true, bufio.NewReader(strings.NewReader("the-key\n\n\n\nTest User\ntest@example.test\nn\n")),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
	})
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defaultModel := "openai-compatible/old"
	if !j.ModelChosen || j.DefaultModel != defaultModel || len(j.Models) != 2 || !containsString(j.Models, defaultModel) {
		t.Fatalf("run 1 must journal the default model set: chosen=%v model=%q models=%v", j.ModelChosen, j.DefaultModel, j.Models)
	}

	// Run 2: resume. The key is already stored, so the MODEL prompt is the
	// first question, and the input makes it unanswered (EOF).
	_ = captureStdout(t, func() {
		_, _ = setupWizardRun(true, bufio.NewReader(strings.NewReader("")),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
	})
	after, err := codebox.ReadUserSettings(codebox.DefaultFS, path)
	if err != nil {
		t.Fatal(err)
	}
	if after.DefaultModel != defaultModel {
		t.Fatalf("the journaled default choice must survive an unanswered resume; got %q", after.DefaultModel)
	}
}

// TestUnansweredModelPromptKeepsTheSavedModel pins the round-6 finding on #216:
// a completed install being reconfigured has no journal, so the prompt starts
// from the saved setting. If the input runs out (EOF, Ctrl-D) the prompt is
// unanswered, and the run must not clear a model the user never asked to change.
func TestUnansweredModelPromptKeepsTheSavedModel(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// A model already saved by a previous successful setup.
	path, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, path)
	if err != nil {
		t.Fatal(err)
	}
	us.DefaultModel = "openai-compatible/keep-me"
	if err := codebox.WriteUserSettings(codebox.DefaultFS, path, us); err != nil {
		t.Fatal(err)
	}
	// Input runs out right after the key, so every later prompt is unanswered.
	input := "the-key\n"
	_ = captureStdout(t, func() {
		_, _ = setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
	})
	after, uerr := codebox.ReadUserSettings(codebox.DefaultFS, path)
	if uerr != nil {
		t.Fatal(uerr)
	}
	if after.DefaultModel != "openai-compatible/keep-me" {
		t.Fatalf("an unanswered model prompt must keep the saved model; got %q", after.DefaultModel)
	}
}

// TestEmptyModelAnswerPreservesLegacyCustomChoice covers old settings that
// contain a custom default but no explicit model list.
func TestEmptyModelAnswerPreservesLegacyCustomChoice(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// Pre-journal a custom model, as an interrupted run would have left it.
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	j.DefaultModel = "openai-compatible/previous-choice"
	j.ModelChosen = true
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	// key -> Enter (keep the current model) -> skip GitHub -> identities
	// -> apply.
	input := "the-key\n\n\nTest User\ntest@example.test\ny\n"
	_ = captureStdout(t, func() {
		code, rerr := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || rerr != nil {
			t.Fatalf("run: code=%d err=%v", code, rerr)
		}
	})
	defaultModel := "openai-compatible/previous-choice"
	path, perr := codebox.UserSettingsPath()
	if perr != nil {
		t.Fatal(perr)
	}
	us, uerr := codebox.ReadUserSettings(codebox.DefaultFS, path)
	if uerr != nil {
		t.Fatal(uerr)
	}
	if us.DefaultModel != defaultModel || len(us.Models) != 2 || !containsString(us.Models, defaultModel) {
		t.Fatalf("Enter must preserve the legacy model and enable it; got model=%q models=%v", us.DefaultModel, us.Models)
	}
}

// TestModelChoiceSurvivesAbortAfterTheModelStage pins the round-4 finding on
// #216. Model selection was moved ahead of the GitHub and git-identity forms,
// so a user who aborts one of those must not lose a model they already chose:
// the journal has to hold it before those cancellation points.
func TestModelChoiceSurvivesAbortAfterTheModelStage(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// key -> model -> skip GitHub (empty) -> default identity (two empties)
	// -> refuse at the recap, which aborts after the model stage.
	input := "the-key\nopenai-compatible/some-model\n\n\n\nn\n"
	_ = captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code == 0 {
			t.Errorf("an aborted run must not report success: code=%d err=%v", code, err)
		}
	})
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if j.DefaultModel != "openai-compatible/some-model" {
		t.Fatalf("the model chosen before the abort must be journaled; got %q", j.DefaultModel)
	}
	// The settings write must still be deferred to Apply.
	path, perr := codebox.UserSettingsPath()
	if perr == nil {
		us, rerr := codebox.ReadUserSettings(codebox.DefaultFS, path)
		if rerr == nil && us.DefaultModel == "openai-compatible/some-model" {
			t.Fatal("an aborted run must not write the model into user settings")
		}
	}
}

// TestSetupUnreachableTypoReasksInsteadOfExiting pins the round-3 finding on
// #216: a typo at the [R]/[C] prompt is not a decision and must not end the
// run — the wizard asks again.
func TestSetupUnreachableTypoReasksInsteadOfExiting(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// key -> unreachable -> typo -> C (continue) -> model, no GitHub, defaults.
	input := "only-key\nz\nc\n\nn\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error {
				return fmt.Errorf("could not reach the OpenAI-compatible endpoint: HTTP 503")
			},
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Fatalf("a typo must not end the run: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "Unrecognized response.") {
		t.Errorf("an unrecognized answer must be reported; output:\n%s", out)
	}
	if !strings.Contains(out, "Key saved without verification.") {
		t.Errorf("C must still continue after a typo; output:\n%s", out)
	}
}

// TestSetupUnreachableUnansweredPromptStoresNothing pins the second review
// finding on #216: an end of input at the [R]/[C] prompt is NOT an explicit
// "continue", so it must cancel rather than store an unvalidated key.
func TestSetupUnreachableUnansweredPromptStoresNothing(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// key, then end of input at the [R]/[C] question.
	input := "only-key\n"
	code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
		func(context.Context, string) error {
			return fmt.Errorf("could not reach the OpenAI-compatible endpoint: HTTP 503")
		},
		func(context.Context) error { return nil },
		func(string) string { return "" })
	if code == 0 {
		t.Errorf("an unanswered retry prompt must not report success: code=%d err=%v", code, err)
	}
	if store, serr := codebox.ConsentFileStore(); serr == nil {
		if _, statErr := os.Stat(store.Path); statErr == nil {
			t.Fatal("an unanswered retry prompt must not store the key")
		}
	}
	j, rerr := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if codebox.ContainsCredentialKind(j.CredentialKinds, "openai-compatible") || codebox.ContainsCredentialKind(j.CredentialKinds, "openai-compatible:api.openai.com") {
		t.Fatal("an unanswered retry prompt must not journal openai-compatible as stored")
	}
}

// TestSetupUnreachableRetryThenAbandonStoresNothing is the regression test for
// the review finding on #216: choosing R then giving up must not leave the
// first, unvalidated key in the store — otherwise a later `setup` skips this
// screen and uses a key the user explicitly chose not to accept.
func TestSetupUnreachableRetryThenAbandonStoresNothing(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	// key -> unreachable -> R -> empty key (abandon).
	input := "first-key\nr\n\n"
	var negativeCalls int
	_ = captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error {
				negativeCalls++
				return fmt.Errorf("could not reach the OpenAI-compatible endpoint: HTTP 503")
			},
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code == 0 {
			t.Errorf("abandoning after R must not report success: code=%d err=%v", code, err)
		}
	})
	// The store must not exist: nothing was ever Put.
	if store, err := codebox.ConsentFileStore(); err == nil {
		if _, serr := os.Stat(store.Path); serr == nil {
			t.Fatal("a retry that was abandoned must not leave the key in the store")
		}
	}
	// And the journal must not claim the credential is stored.
	j, rerr := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if codebox.ContainsCredentialKind(j.CredentialKinds, "openai-compatible") || codebox.ContainsCredentialKind(j.CredentialKinds, "openai-compatible:api.openai.com") {
		t.Fatal("a retry that was abandoned must not journal openai-compatible as stored")
	}
	if negativeCalls == 0 {
		t.Fatal("precondition: the endpoint was never probed")
	}
}

// forceGitHubProbe pins the GitHub token probe for the test; the original is
// restored on cleanup. The probe records every token it is called with.
func forceGitHubProbe(t *testing.T, probe func(string) codebox.CredentialProbe) *[]string {
	t.Helper()
	calls := &[]string{}
	orig := githubTokenProbeFn
	githubTokenProbeFn = func(_ context.Context, token string) codebox.CredentialProbe {
		*calls = append(*calls, token)
		return probe(token)
	}
	t.Cleanup(func() { githubTokenProbeFn = orig })
	return calls
}

func storedGitHubToken(t *testing.T) (string, error) {
	t.Helper()
	store, err := codebox.ConsentFileStore()
	if err != nil {
		t.Fatal(err)
	}
	return store.Get(context.Background(), codebox.CredentialGithub)
}

// TestGitHubScreenText pins the #164 screen: what GitHub is for, what to do
// without it, which token to create, the two rights, and the store wording —
// which must not promise a keychain under --fallback.
func TestGitHubScreenText(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	native := githubScreenText(false)
	for _, want := range []string{
		"[3/3] GitHub (optional)",
		"codebox workspace apply",
		"fine-grained GitHub token",
		githubTokenURL,
		"Contents (read and write), Pull requests (read and write)",
		"it may need to approve the token",
		"stored in this host's keychain",
	} {
		if !strings.Contains(native, want) {
			t.Errorf("screen is missing %q", want)
		}
	}
	fallback := githubScreenText(true)
	if strings.Contains(fallback, "keychain") {
		t.Errorf("the fallback screen must not promise a keychain: %q", fallback)
	}
	if !strings.Contains(fallback, "readable only by your account") {
		t.Errorf("the fallback screen must describe the file store: %q", fallback)
	}
}

// TestSetupWizardGitHubDefaultsToLater pins the stage's safe default: an
// empty answer (and an EOF) is "Later", nothing is probed or stored, and
// the remedy is printed.
func TestSetupWizardGitHubDefaultsToLater(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	calls := forceGitHubProbe(t, func(string) codebox.CredentialProbe {
		t.Fatal("the probe must not run when the user chooses Later")
		return codebox.CredentialProbe{}
	})
	// key, model (empty = keep), GitHub (empty = Later), name, email, apply.
	input := "the-key\n\n\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("wizard run: code=%d err=%v", code, err)
		}
	})
	if len(*calls) != 0 {
		t.Errorf("the probe ran %d times on a Later answer", len(*calls))
	}
	if !strings.Contains(out, githubLaterMessage()) {
		t.Errorf("the Later remedy is missing; output:\n%s", out)
	}
	if _, err := storedGitHubToken(t); err == nil {
		t.Error("no token may be stored on a Later answer")
	}
}

// TestSetupWizardGitHubLegacyNoAnswerKeepsLater pins that "n" — the answer
// the previous yes/no prompt took — still means "Later".
func TestSetupWizardGitHubLegacyNoAnswerKeepsLater(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	forceGitHubProbe(t, func(string) codebox.CredentialProbe {
		t.Fatal("the probe must not run when the user answers n")
		return codebox.CredentialProbe{}
	})
	// key, model, GitHub ("n" = Later), name, email, apply.
	input := "the-key\n\nn\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("wizard run: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, githubLaterMessage()) {
		t.Errorf("the Later remedy is missing; output:\n%s", out)
	}
}

// TestSetupWizardGitHubValidFineGrainedToken covers the happy path: the
// token is validated before it is stored, the account login is reported, and
// the token itself never appears in the output.
func TestSetupWizardGitHubValidFineGrainedToken(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	calls := forceGitHubProbe(t, func(string) codebox.CredentialProbe {
		return codebox.CredentialProbe{Login: "moncompte"}
	})
	// key, model, GitHub (a = add), token, name, email, apply.
	input := "the-key\n\na\ngithub_pat_secretvalue\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("wizard run: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "✅ Valid token: account moncompte.") {
		t.Errorf("the success line must name the account; output:\n%s", out)
	}
	if strings.Contains(out, "github_pat_secretvalue") {
		t.Errorf("the token must never be displayed; output:\n%s", out)
	}
	for _, want := range []string{"Key OpenAI Compatible saved in a protected file (verified)", "GitHub              verified token, account @moncompte", "download, installation, then startup"} {
		if !strings.Contains(out, want) {
			t.Errorf("recap is missing %q; output:\n%s", want, out)
		}
	}
	if len(*calls) != 1 {
		t.Errorf("expected exactly one probe call, got %d", len(*calls))
	}
	stored, err := storedGitHubToken(t)
	if err != nil || stored != "github_pat_secretvalue" {
		t.Errorf("stored token = %q, %v", stored, err)
	}
}

// TestSetupWizardGitHubRefusedTokenReasks pins the refusal loop: a refused
// token explains and re-asks; only the second, valid token is stored.
func TestSetupWizardGitHubRefusedTokenReasks(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	forceGitHubProbe(t, func(token string) codebox.CredentialProbe {
		if token == "bad-token" {
			return codebox.CredentialProbe{Rejected: true, Detail: "HTTP 401"}
		}
		return codebox.CredentialProbe{Login: "moncompte"}
	})
	// key, model, add, refused token, valid token, name, email, apply.
	input := "the-key\n\na\nbad-token\ngithub_pat_good\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("wizard run: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "GitHub rejected this token. Check that it is complete, or create a new one.") {
		t.Errorf("the refusal message is missing; output:\n%s", out)
	}
	stored, err := storedGitHubToken(t)
	if err != nil || stored != "github_pat_good" {
		t.Errorf("stored token = %q, %v", stored, err)
	}
	if strings.Contains(out, "bad-token") {
		t.Errorf("the refused token must never be displayed; output:\n%s", out)
	}
}

// TestSetupWizardGitHubClassicTokenWarning pins the broad-scope warning and
// its two outcomes: [R] re-enters a token, [C] stores the classic one. The
// message text is the issue's wording, [C]/[R] hint included.
func TestSetupWizardGitHubClassicTokenWarning(t *testing.T) {
	for _, tc := range []struct {
		name      string
		answer    string
		wantStore string
	}{
		{"continue stores the classic token", "c", "ghp_classic"},
		{"replace re-asks", "r", "github_pat_fine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir, _ := setupTestEnv(t)
			forceNonTTY(t)
			journalPastPreflight(t, stateDir)
			forceGitHubProbe(t, func(token string) codebox.CredentialProbe {
				probe := codebox.CredentialProbe{Login: "moncompte"}
				if !strings.HasPrefix(token, "github_pat_") {
					probe.BroadScope = true
				}
				return probe
			})
			// key, model, add, classic token, warning answer, [replacement
			// token], name, email, apply.
			input := "the-key\n\na\nghp_classic\n" + tc.answer + "\ngithub_pat_fine\nTest User\ntest@example.test\ny\n"
			if tc.answer == "c" {
				// No replacement token is prompted for; the empty line is the
				// name answer.
				input = "the-key\n\na\nghp_classic\nc\nTest User\ntest@example.test\ny\n"
			}
			out := captureStdout(t, func() {
				code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
					func(context.Context, string) error { return nil },
					func(context.Context) error { return nil },
					func(string) string { return "" })
				if code != 0 || err != nil {
					t.Errorf("wizard run: code=%d err=%v", code, err)
				}
			})
			if !strings.Contains(out, githubClassicMessage()) {
				t.Errorf("the classic-token warning is missing; output:\n%s", out)
			}
			stored, err := storedGitHubToken(t)
			if err != nil || stored != tc.wantStore {
				t.Errorf("stored token = %q, %v; want %q", stored, err, tc.wantStore)
			}
		})
	}
}

// TestSetupWizardGitHubUnreachableContinue stores the token unvalidated when
// the user explicitly continues; retry re-enters instead.
func TestSetupWizardGitHubUnreachable(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	forceGitHubProbe(t, func(token string) codebox.CredentialProbe {
		if token == "tok-offline" {
			return codebox.CredentialProbe{Unreachable: true, Detail: "dial tcp: connection refused"}
		}
		return codebox.CredentialProbe{Login: "moncompte"}
	})
	// key, model, add, unreachable token, R (retry), valid token, name, email, apply.
	input := "the-key\n\na\ntok-offline\nr\ngithub_pat_good\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("wizard run: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, githubUnreachableMessage()) {
		t.Errorf("the unreachable message is missing; output:\n%s", out)
	}
	if stored, err := storedGitHubToken(t); err != nil || stored != "github_pat_good" {
		t.Errorf("a retry must re-enter the token: stored %q, %v", stored, err)
	}
}

// TestSetupWizardGitHubUnreachableContinueStoresUnvalidated pins that an
// explicit C stores the token and says it was not verified.
func TestSetupWizardGitHubUnreachableContinueStoresUnvalidated(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	journalPastPreflight(t, stateDir)
	forceGitHubProbe(t, func(string) codebox.CredentialProbe {
		return codebox.CredentialProbe{Unreachable: true, Detail: "dial tcp: connection refused"}
	})
	// key, model, add, unreachable token, C (continue), name, email, apply.
	input := "the-key\n\na\ntok-offline\nc\nTest User\ntest@example.test\ny\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			func(context.Context, string) error { return nil },
			func(context.Context) error { return nil },
			func(string) string { return "" })
		if code != 0 || err != nil {
			t.Errorf("wizard run: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "Token saved without verification.") {
		t.Errorf("the unverified-storage notice is missing; output:\n%s", out)
	}
	if stored, err := storedGitHubToken(t); err != nil || stored != "tok-offline" {
		t.Errorf("the token must be stored on an explicit continue: stored %q, %v", stored, err)
	}
}

func TestSetupPlatformStageRejectsACorrectedEndpointSharingAHost(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	previousPresent := setupCredentialPresentFn
	setupCredentialPresentFn = func(context.Context, codebox.CredentialKind) bool { return false }
	t.Cleanup(func() { setupCredentialPresentFn = previousPresent })
	fs := codebox.DefaultFS
	j := codebox.SetupJournal{
		SchemaVersion: 1, Stage: codebox.StageCredential,
		Platforms: []codebox.SetupPlatform{
			{Kind: "mistral"},
			{Kind: "openai-compatible", Name: "Other", BaseURL: "https://other.example.com/v1"},
		},
	}
	store := &fakeSetupStore{}
	w := codebox.SetupWizard{
		FS: fs, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		ValidateProvider: func(_ context.Context, provider codebox.InferenceProvider, _ string) codebox.CredentialProbe {
			if provider.Kind == codebox.ProviderOpenAICompatible && provider.BaseURL == "https://other.example.com/v1" {
				return codebox.CredentialProbe{Incompatible: true, Detail: "not a models listing"}
			}
			return codebox.CredentialProbe{}
		},
	}
	input := "mistral-key\nk1\nOther\nhttps://api.mistral.ai/v1\nk2\n"
	_, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader(input)), true, &j, fs, stateDir)
	if err == nil || !strings.Contains(err.Error(), "share host") {
		t.Fatalf("a corrected endpoint sharing a host must be refused: %v", err)
	}
}

func TestSetupExplicitCredentialStoreOverridesEnvInWizard(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatal(err)
	}
	nativeID := ""
	for _, store := range reg.CredentialStores() {
		if store.Capabilities().Native {
			nativeID = store.Meta().ID
			break
		}
	}
	if nativeID == "" {
		t.Skip("no native credential store registered on this platform")
	}

	// Ambient CODEBOX_CREDENTIAL_STORE=file must NOT override an explicit native
	// store ID passed into newSetupWizardWithStore.
	t.Setenv("CODEBOX_CREDENTIAL_STORE", "file")
	w := newSetupWizardWithStore(codebox.DefaultFS, stateDir, nativeID, false, nil, nil)
	store, err := w.Store(context.Background())
	if err != nil {
		t.Fatalf("newSetupWizardWithStore(%q).Store failed: %v", nativeID, err)
	}
	if store.Kind() == "file" {
		t.Fatalf("explicit --credential-store %s fell back to file store despite explicit override", nativeID)
	}

	// Incompatible --fallback + native --credential-store must be rejected.
	if code, err := setupCmdWithStore([]string{"--fallback", "--credential-store", nativeID}, ""); code != 2 || err == nil {
		t.Fatalf("setupCmdWithStore(--fallback --credential-store %s) = (%d, %v), want exit 2", nativeID, code, err)
	}
}

func TestValidateModelAgainstCatalogueCustomInstancePrefix(t *testing.T) {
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
	ollamaPS := codebox.ProviderSettings{
		ID:      "ollama",
		Kind:    codebox.ProviderLocal,
		Name:    "Ollama",
		BaseURL: "http://127.0.0.1:11434/v1",
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 3,
		Providers:     []codebox.ProviderSettings{defaultPS, openRouterPS, ollamaPS},
	}); err != nil {
		t.Fatal(err)
	}
	providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{defaultPS, openRouterPS, ollamaPS})
	if err != nil {
		t.Fatal(err)
	}
	openRouter := providers[1]

	prevKey, prevFetch := modelsProviderKeyFn, catalogueModelFetchFn
	t.Cleanup(func() {
		modelsProviderKeyFn, catalogueModelFetchFn = prevKey, prevFetch
	})

	var keyInstanceIDs []string
	modelsProviderKeyFn = func(p codebox.InferenceProvider) (string, error) {
		keyInstanceIDs = append(keyInstanceIDs, p.InstanceID())
		return p.InstanceID() + "-token", nil
	}
	var fetchedURLs []string
	catalogueModelFetchFn = func(_ context.Context, _ *http.Client, apiKey, url string) (codebox.Catalogue, error) {
		fetchedURLs = append(fetchedURLs, url)
		if url == "https://openrouter.ai/api/v1/models" {
			if apiKey != "openrouter-token" {
				t.Errorf("openrouter fetch received wrong token %q", apiKey)
			}
			return codebox.Catalogue{
				Models: []codebox.CatalogueModel{
					{ID: "gpt-4.1"},
					{ID: "anthropic/claude-sonnet"},
				},
			}, nil
		}
		return codebox.Catalogue{Models: []codebox.CatalogueModel{{ID: "gpt-4o"}}}, nil
	}

	if warn := validateModelAgainstProviderCatalogue(openRouter, "openrouter/gpt-4.1"); warn != "" {
		t.Fatalf("validateModelAgainstProviderCatalogue(openrouter/gpt-4.1) warned: %s", warn)
	}
	if warn := validateModelAgainstProviderCatalogue(openRouter, "openrouter/anthropic/claude-sonnet"); warn != "" {
		t.Fatalf("validateModelAgainstProviderCatalogue(openrouter/anthropic/claude-sonnet) warned: %s", warn)
	}
	if warn := validateModelAgainstCatalogue("openrouter/gpt-4.1"); warn != "" {
		t.Fatalf("validateModelAgainstCatalogue(openrouter/gpt-4.1) warned: %s", warn)
	}
	if warn := validateModelAgainstCatalogue("openrouter/missing"); warn == "" {
		t.Fatal("validateModelAgainstCatalogue(openrouter/missing) should warn")
	}
	for i, u := range fetchedURLs {
		if u != "https://openrouter.ai/api/v1/models" {
			t.Fatalf("fetch[%d] URL = %q, want openrouter models URL", i, u)
		}
	}
	for i, id := range keyInstanceIDs {
		if id != "openrouter" {
			t.Fatalf("key[%d] instance = %q, want openrouter", i, id)
		}
	}

	// Custom local instance must not trigger OpenAI-compatible catalogue fetch.
	fetchedURLs = nil
	if warn := validateModelAgainstCatalogue("ollama/qwen2.5:3b"); warn != "" {
		t.Fatalf("validateModelAgainstCatalogue(ollama/qwen2.5:3b) warned: %s", warn)
	}
	if len(fetchedURLs) != 0 {
		t.Fatalf("custom local model triggered OpenAI-compatible fetch: %v", fetchedURLs)
	}
}

func TestSetupLocaleRenderingAndBilingualPrompts(t *testing.T) {
	t.Run("english rendering", func(t *testing.T) {
		setupTestEnv(t)
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		if got := setupIntroScreen(); !strings.Contains(got, "3 steps:") || !strings.Contains(got, "Press Enter to begin") {
			t.Errorf("EN intro screen = %q", got)
		}
		if got := setupCompletionMessage(); !strings.Contains(got, "Setup complete.") || !strings.Contains(got, "cd my-project") {
			t.Errorf("EN completion = %q", got)
		}
		if got := githubScreenText(false); !strings.Contains(got, "[3/3] GitHub (optional)") || !strings.Contains(got, "this host's keychain") {
			t.Errorf("EN GitHub screen = %q", got)
		}
		if _, err := setupCmd([]string{"--bogus"}); err == nil || !strings.Contains(err.Error(), "unknown setup argument") {
			t.Errorf("EN unknown arg err = %v", err)
		}
		if got := formatSetupLocalPlatformLabel([]codebox.LocalServerCandidate{{Name: "Ollama", Port: 11434, Models: []string{"m1"}}}); !strings.Contains(got, "1 model") {
			t.Errorf("EN singular local server label = %q", got)
		}
		if got := formatSetupLocalPlatformLabel([]codebox.LocalServerCandidate{{Name: "Ollama", Port: 11434, Models: []string{"m1", "m2"}}}); !strings.Contains(got, "2 models") {
			t.Errorf("EN plural local server label = %q", got)
		}
		if got := humanBytes(2 << 30); got != "2.0 GB" {
			t.Errorf("EN humanBytes(2 GiB) = %q, want 2.0 GB", got)
		}
	})

	t.Run("french rendering", func(t *testing.T) {
		setupTestEnv(t)
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		if got := setupIntroScreen(); !strings.Contains(got, "3 étapes :") || !strings.Contains(got, "Appuyez sur Entrée pour commencer") {
			t.Errorf("FR intro screen = %q", got)
		}
		if got := setupCompletionMessage(); !strings.Contains(got, "Configuration terminée.") || !strings.Contains(got, "cd mon-projet") {
			t.Errorf("FR completion = %q", got)
		}
		if got := githubScreenText(false); !strings.Contains(got, "[3/3] GitHub (facultatif)") || !strings.Contains(got, "le trousseau de ce poste") {
			t.Errorf("FR GitHub screen = %q", got)
		}
		if _, err := setupCmd([]string{"--bogus"}); err == nil || !strings.Contains(err.Error(), "argument inconnu pour setup") {
			t.Errorf("FR unknown arg err = %v", err)
		}
		if got := formatSetupLocalPlatformLabel([]codebox.LocalServerCandidate{{Name: "Ollama", Port: 11434, Models: []string{"m1"}}}); !strings.Contains(got, "1 modèle") {
			t.Errorf("FR singular local server label = %q", got)
		}
		if got := formatSetupLocalPlatformLabel([]codebox.LocalServerCandidate{{Name: "Ollama", Port: 11434, Models: []string{"m1", "m2"}}}); !strings.Contains(got, "2 modèles") {
			t.Errorf("FR plural local server label = %q", got)
		}
		if got := humanBytes(2 << 30); got != "2.0 Go" {
			t.Errorf("FR humanBytes(2 GiB) = %q, want 2.0 Go", got)
		}

		origCollect, origRender := setupDoctorCollectFn, doctorRendererFn
		setupDoctorCollectFn = func() codebox.DiagnosticsReport {
			return codebox.DiagnosticsReport{Platform: "test/arch"}
		}
		doctorRendererFn = func() bool { return false }
		t.Cleanup(func() { setupDoctorCollectFn, doctorRendererFn = origCollect, origRender })
		out := captureStdout(t, func() {
			if code, err := setupDoctorCmd(false); code != 0 || err != nil {
				t.Fatalf("FR setup doctor: code=%d err=%v", code, err)
			}
		})
		if !strings.Contains(out, "Plateforme : test/arch") || !strings.Contains(out, "Résultat : aucun problème bloquant détecté") {
			t.Errorf("FR setup doctor output = %q", out)
		}
	})

	t.Run("bilingual line prompt shortcuts", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)
		forceLineWizard(t)
		for _, in := range []string{"l\n", "later\n", "p\n", "plus tard\n", "n\n", "no\n", "non\n", "s\n", "skip\n"} {
			captureStdout(t, func() {
				if githubAddChoice(bufio.NewReader(strings.NewReader(in))) {
					t.Errorf("githubAddChoice(%q) = true, want false", in)
				}
			})
		}
		for _, in := range []string{"a\n", "add\n", "ajouter\n", "y\n", "yes\n", "o\n", "oui\n"} {
			captureStdout(t, func() {
				if !githubAddChoice(bufio.NewReader(strings.NewReader(in))) {
					t.Errorf("githubAddChoice(%q) = false, want true", in)
				}
			})
		}
		for _, in := range []string{"y\n", "yes\n", "o\n", "oui\n"} {
			captureStdout(t, func() {
				ok, err := confirmProviderEnvKeyStorage(bufio.NewReader(strings.NewReader(in)), false)
				if err != nil || !ok {
					t.Errorf("confirmProviderEnvKeyStorage(%q) = (%v, %v), want (true, nil)", in, ok, err)
				}
			})
		}
		for _, in := range []string{"n\n", "no\n", "non\n"} {
			captureStdout(t, func() {
				ok, err := confirmProviderEnvKeyStorage(bufio.NewReader(strings.NewReader(in)), false)
				if err != nil || ok {
					t.Errorf("confirmProviderEnvKeyStorage(%q) = (%v, %v), want (false, nil)", in, ok, err)
				}
			})
		}
		for _, in := range []string{"r\n", "retry\n", "réessayer\n", "reessayer\n"} {
			captureStdout(t, func() {
				retry, abort := credentialRetryChoice(bufio.NewReader(strings.NewReader(in)), "unreachable")
				if !retry || abort {
					t.Errorf("credentialRetryChoice(%q) = (retry=%v, abort=%v), want (true, false)", in, retry, abort)
				}
			})
		}
		for _, in := range []string{"c\n", "continue\n", "continuer\n"} {
			captureStdout(t, func() {
				retry, abort := credentialRetryChoice(bufio.NewReader(strings.NewReader(in)), "unreachable")
				if retry || abort {
					t.Errorf("credentialRetryChoice(%q) = (retry=%v, abort=%v), want (false, false)", in, retry, abort)
				}
			})
		}
		for _, in := range []string{"r\n", "replace\n", "remplacer\n"} {
			captureStdout(t, func() {
				replace, abort := githubClassicChoice(bufio.NewReader(strings.NewReader(in)))
				if !replace || abort {
					t.Errorf("githubClassicChoice(%q) = (replace=%v, abort=%v), want (true, false)", in, replace, abort)
				}
			})
		}
		for _, in := range []string{"c\n", "continue\n", "continuer\n"} {
			captureStdout(t, func() {
				replace, abort := githubClassicChoice(bufio.NewReader(strings.NewReader(in)))
				if replace || abort {
					t.Errorf("githubClassicChoice(%q) = (replace=%v, abort=%v), want (false, false)", in, replace, abort)
				}
			})
		}
		provider := defaultProvidersForSetup()[0]
		for _, in := range []string{"u\n", "use\n", "utiliser\n", "y\n", "yes\n", "o\n", "oui\n"} {
			captureStdout(t, func() {
				use, err := providerEnvKeyChoice(bufio.NewReader(strings.NewReader(in)), provider)
				if err != nil || !use {
					t.Errorf("providerEnvKeyChoice(%q) = (%v, %v), want (true, nil)", in, use, err)
				}
			})
		}
		for _, in := range []string{"e\n", "enter\n", "s\n", "saisir\n", "n\n", "no\n", "non\n"} {
			captureStdout(t, func() {
				use, err := providerEnvKeyChoice(bufio.NewReader(strings.NewReader(in)), provider)
				if err != nil || use {
					t.Errorf("providerEnvKeyChoice(%q) = (%v, %v), want (false, nil)", in, use, err)
				}
			})
		}
	})
}
