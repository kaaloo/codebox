package main

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/agentvm"
)

func stubCombinedRunEnvironment(t *testing.T, completed bool) (stateDir string, forms *[]string, initOpts *initOptions) {
	t.Helper()
	stateDir, _ = setupTestEnv(t)
	rootCompleted := setupCompletedFn
	setupCompletedFn = func() (bool, error) { return completed, nil }
	preflight := setupPreflightFn
	setupPreflightFn = func(context.Context) codebox.SetupPreflight {
		return codebox.SetupPreflight{Platform: "test/arch", VirtualizationOK: true}
	}
	credentialPresent := setupCredentialPresentFn
	setupCredentialPresentFn = func(context.Context, codebox.CredentialKind) bool { return true }
	identity := hostGitIdentityFn
	hostGitIdentityFn = func() (string, string) { return "Test User", "test@example.test" }
	wizard := wizardHuhFn
	wizardHuhFn = func() bool { return true }
	openAICatalogue := setupModelCatalogueFn
	setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
		cat := codebox.Catalogue{}
		for _, choice := range codebox.DefaultOpenAICompatibleModels() {
			cat.Models = append(cat.Models, codebox.CatalogueModel{ID: choice.ID, Type: "text-generation"})
		}
		return cat, true, nil
	}
	run := huhRun
	forms = &[]string{}
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		*forms = append(*forms, ansi.Strip(form.View()))
		return nil
	}
	initRun := combinedFirstRunInitFn
	initOpts = &initOptions{}
	combinedFirstRunInitFn = func(opts initOptions, _ *bufio.Reader, _ bool) (int, error) {
		*initOpts = opts
		return 0, nil
	}
	t.Cleanup(func() {
		setupCompletedFn = rootCompleted
		setupPreflightFn = preflight
		setupCredentialPresentFn = credentialPresent
		hostGitIdentityFn = identity
		wizardHuhFn = wizard
		setupModelCatalogueFn = openAICatalogue
		huhRun = run
		combinedFirstRunInitFn = initRun
	})
	return stateDir, forms, initOpts
}

func TestCombinedFirstRunFreshMachineUsesSixScreenContract(t *testing.T) {
	root := initTestProject(t)
	stateDir, forms, initOpts := stubCombinedRunEnvironment(t, false)
	choose := firstRunChoosePlatformsFn
	providerTitle := ""
	firstRunChoosePlatformsFn = func(current []codebox.SetupPlatform, _ *bufio.Reader, title string) ([]codebox.SetupPlatform, error) {
		providerTitle = title
		return current, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	code, err := combinedFirstRun(initOptions{Root: root, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader("")))
	if err != nil || code != 0 {
		t.Fatalf("combined first run = %d, %v", code, err)
	}
	if providerTitle != "[2/6] Provider et clé" {
		t.Fatalf("provider title = %q", providerTitle)
	}
	if len(*forms) != 3 || !strings.Contains((*forms)[0], "[1/6] Bienvenue dans codebox") ||
		!strings.Contains((*forms)[1], "[2/6] Sélection des modèles à utiliser") ||
		!strings.Contains((*forms)[2], "[2/6] Modèle par défaut") {
		t.Fatalf("first-run forms = %v", *forms)
	}
	if !initOpts.Combined || !initOpts.Set["providers"] || len(initOpts.Providers) != 1 || initOpts.Providers[0].Kind != codebox.ProviderOpenAICompatible {
		t.Fatalf("init options = %+v", *initOpts)
	}
	if !initOpts.Set["models"] || len(initOpts.Models) != len(codebox.DefaultOpenAICompatibleModels()) {
		t.Fatalf("project models = %v, want all %d curated OpenAI-compatible models", initOpts.Models, len(codebox.DefaultOpenAICompatibleModels()))
	}
	if initOpts.DefaultModel != "openai-compatible/gpt-4.1" {
		t.Fatalf("project default model = %q, want openai-compatible/gpt-4.1", initOpts.DefaultModel)
	}
	if _, err := os.Stat(codebox.SetupJournalPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("completed combined run must remove the setup journal: %v", err)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(us.Providers) != 1 || us.Providers[0].Kind != codebox.ProviderOpenAICompatible || us.GitName != "Test User" {
		t.Fatalf("machine settings = %+v", us)
	}
	complete, err := codebox.HasCompletedSetup(codebox.DefaultFS, stateDir, settingsPath)
	if err != nil || !complete {
		t.Fatalf("combined run must leave a completed machine setup: complete=%v err=%v", complete, err)
	}
}

func TestCombinedFirstRunProjectChoicePreservesOtherMachineProviders(t *testing.T) {
	root := initTestProject(t)
	_, _, initOpts := stubCombinedRunEnvironment(t, true)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	original := codebox.UserSettings{
		SchemaVersion: 2,
		DefaultModel:  "mistral/mistral-large-latest",
		Models:        []string{"mistral/mistral-large-latest"},
		Providers: []codebox.ProviderSettings{
			codebox.DefaultProviderSettings()[0],
			{Kind: codebox.ProviderMistral, CredentialRef: "mistral:api.mistral.ai"},
		},
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, original); err != nil {
		t.Fatal(err)
	}
	choose := firstRunChoosePlatformsFn
	firstRunChoosePlatformsFn = func(current []codebox.SetupPlatform, _ *bufio.Reader, _ string) ([]codebox.SetupPlatform, error) {
		for _, platform := range current {
			if platform.Kind == string(codebox.ProviderOpenAICompatible) {
				return []codebox.SetupPlatform{platform}, nil
			}
		}
		t.Fatal("OpenAI-compatible provider missing from defaults")
		return nil, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	code, err := combinedFirstRun(initOptions{Root: root, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader("")))
	if err != nil || code != 0 {
		t.Fatalf("combined returning run = %d, %v", code, err)
	}
	if len(initOpts.Providers) != 1 || initOpts.Providers[0].Kind != codebox.ProviderOpenAICompatible {
		t.Fatalf("project providers = %+v", initOpts.Providers)
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(us.Providers) != 2 || us.DefaultModel != original.DefaultModel || len(us.Models) != 1 {
		t.Fatalf("project choice overwrote machine defaults: %+v", us)
	}
}

func TestCombinedFirstRunMistralResolvesUsableProjectModel(t *testing.T) {
	root := initTestProject(t)
	stateDir, _, initOpts := stubCombinedRunEnvironment(t, false)
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	// A host-bound reference is enough for the existing stage to reuse a saved
	// key. No credential value or real host keychain is involved in this test.
	j.CredentialKinds = []string{"mistral:api.mistral.ai"}
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	catalogue := setupProviderCatalogueFn
	setupProviderCatalogueFn = func(provider codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		if provider.Kind != codebox.ProviderMistral {
			t.Fatalf("unexpected catalogue provider: %s", provider.Kind)
		}
		return []codebox.CatalogueModel{{ID: "mistral-small-latest"}, {ID: "mistral-large-latest"}}, nil
	}
	t.Cleanup(func() { setupProviderCatalogueFn = catalogue })
	choose := firstRunChoosePlatformsFn
	firstRunChoosePlatformsFn = func([]codebox.SetupPlatform, *bufio.Reader, string) ([]codebox.SetupPlatform, error) {
		return []codebox.SetupPlatform{{Kind: string(codebox.ProviderMistral), CredentialRef: "mistral:api.mistral.ai"}}, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	code, err := combinedFirstRun(initOptions{Root: root, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader("")))
	if err != nil || code != 0 {
		t.Fatalf("Mistral-only first run = %d, %v", code, err)
	}
	if initOpts.DefaultModel != "mistral/mistral-large-latest" {
		t.Fatalf("project default model = %q", initOpts.DefaultModel)
	}
	providers, err := codebox.ResolveProviders(initOpts.Providers)
	if err != nil {
		t.Fatal(err)
	}
	overlays := resolveProviderOverlays(providers, initOpts.DefaultModel)
	if len(overlays) != 1 || overlays[0].Kind != string(codebox.ProviderMistral) || len(overlays[0].Models) != 1 || overlays[0].Models[0].ID != "mistral-large-latest" {
		t.Fatalf("launch provider overlays = %+v", overlays)
	}
	effective := (codebox.ManagedOverlay{Providers: overlays}).EffectiveOverlay()
	if effective.Model != "mistral/mistral-large-latest" {
		t.Fatalf("effective launch model = %q", effective.Model)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if us.DefaultModel != "mistral/mistral-large-latest" || len(us.Models) != 1 || us.Models[0] != "mistral/mistral-large-latest" {
		t.Fatalf("fresh-machine model choice must be saved as initial default for reuse (#561): %+v", us)
	}
}

func TestCombinedFirstRunRejectsEmbeddingOnlyProviderCatalogue(t *testing.T) {
	root := initTestProject(t)
	stateDir, _, _ := stubCombinedRunEnvironment(t, false)
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	j.CredentialKinds = []string{"openai-compatible:embed.example.test"}
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	catalogue := setupProviderCatalogueFn
	setupProviderCatalogueFn = func(codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		return []codebox.CatalogueModel{{ID: "text-embedding-3", Type: "embedding"}}, nil
	}
	t.Cleanup(func() { setupProviderCatalogueFn = catalogue })
	choose := firstRunChoosePlatformsFn
	firstRunChoosePlatformsFn = func([]codebox.SetupPlatform, *bufio.Reader, string) ([]codebox.SetupPlatform, error) {
		return []codebox.SetupPlatform{{
			Kind:          string(codebox.ProviderOpenAICompatible),
			Name:          "EmbedOnly",
			BaseURL:       "https://embed.example.test/v1",
			CredentialRef: "openai-compatible:embed.example.test",
		}}, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	chooseModels := firstRunChooseModelsFn
	firstRunChooseModelsFn = func([]codebox.InferenceProvider, []string, string) ([]string, string, error) {
		t.Fatal("model picker must not run when provider has no verifiable chat model")
		return nil, "", nil
	}
	t.Cleanup(func() { firstRunChooseModelsFn = chooseModels })
	code, err := combinedFirstRun(initOptions{Root: root, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader("")))
	if code == 0 || err == nil || !strings.Contains(err.Error(), "aucun modèle de conversation vérifiable") {
		t.Fatalf("embedding-only provider = %d, %v; want verifiable-chat-model error", code, err)
	}
}

func TestFirstRunDefaultModelUsesProviderCatalogue(t *testing.T) {
	setupTestEnv(t)
	catalogue := setupProviderCatalogueFn
	t.Cleanup(func() { setupProviderCatalogueFn = catalogue })
	for _, tc := range []struct {
		name     string
		kind     codebox.ProviderKind
		baseURL  string
		models   []codebox.CatalogueModel
		expected string
	}{
		{name: "Mistral preferred default", kind: codebox.ProviderMistral, models: []codebox.CatalogueModel{{ID: "mistral-small-latest"}, {ID: "mistral-large-latest"}}, expected: "mistral/mistral-large-latest"},
		{name: "OpenAI-compatible first verified chat model", kind: codebox.ProviderOpenAICompatible, baseURL: "https://openrouter.ai/api/v1", models: []codebox.CatalogueModel{{ID: "embedding-model", Type: "embedding"}, {ID: "example/chat-model", Type: "text-generation"}}, expected: "openai-compatible/example/chat-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupProviderCatalogueFn = func(codebox.InferenceProvider) ([]codebox.CatalogueModel, error) { return tc.models, nil }
			provider, err := codebox.ResolveProvider(codebox.ProviderSettings{Kind: tc.kind, Name: "Test", BaseURL: tc.baseURL})
			if err != nil {
				t.Fatal(err)
			}
			got, err := firstRunDefaultModel(t.TempDir(), []codebox.InferenceProvider{provider})
			if err != nil || got != tc.expected {
				t.Fatalf("default model = %q, %v; want %q", got, err, tc.expected)
			}
		})
	}
}

func TestPromptSetupModelsPreservesSavedDefaultWhenCatalogueUnavailable(t *testing.T) {
	setupTestEnv(t)
	oldCatalogue := setupProviderCatalogueFn
	oldPicker := setupModelPickerRun
	t.Cleanup(func() {
		setupProviderCatalogueFn = oldCatalogue
		setupModelPickerRun = oldPicker
	})

	setupProviderCatalogueFn = func(codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		return nil, errors.New("catalogue temporarily unreachable")
	}
	var seenPicker setupModelPicker
	setupModelPickerRun = func(initial setupModelPicker) (setupModelPicker, error) {
		seenPicker = initial
		initial.done = true
		return initial, nil
	}

	provider, err := codebox.ResolveProvider(codebox.ProviderSettings{Kind: codebox.ProviderMistral, Name: "Mistral AI"})
	if err != nil {
		t.Fatal(err)
	}
	models, defaultModel, _, err := promptSetupModelsWithPrefix(
		[]codebox.InferenceProvider{provider},
		nil,
		"mistral/mistral-large-latest",
		"[2/6]",
		true,
	)
	if err != nil {
		t.Fatalf("promptSetupModelsWithPrefix during catalogue outage = %v, want preserved saved default", err)
	}
	if defaultModel != "mistral/mistral-large-latest" {
		t.Fatalf("defaultModel = %q, want mistral/mistral-large-latest", defaultModel)
	}
	if len(models) != 1 || models[0] != "mistral/mistral-large-latest" {
		t.Fatalf("models = %v, want [mistral/mistral-large-latest]", models)
	}
	if !seenPicker.selected["mistral/mistral-large-latest"] {
		t.Fatalf("picker initial selection = %v, want mistral/mistral-large-latest pre-selected", seenPicker.selected)
	}
}

func TestPromptSetupModelsPreservesSavedCustomOpenAICompatibleDefault(t *testing.T) {
	setupTestEnv(t)
	oldCatalogue := setupModelCatalogueFn
	oldPicker := setupModelPickerRun
	t.Cleanup(func() {
		setupModelCatalogueFn = oldCatalogue
		setupModelPickerRun = oldPicker
	})

	curated := codebox.DefaultOpenAICompatibleModels()
	setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
		cat := codebox.Catalogue{Models: []codebox.CatalogueModel{{ID: "legacy-coder", Type: "text-generation"}}}
		for _, choice := range curated {
			cat.Models = append(cat.Models, codebox.CatalogueModel{ID: choice.ID, Type: "text-generation"})
		}
		return cat, true, nil
	}

	for _, tc := range []struct {
		name    string
		current []string
	}{
		{name: "no saved models list", current: nil},
		{name: "saved models list omits custom default", current: []string{curated[0].ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seenPicker setupModelPicker
			setupModelPickerRun = func(initial setupModelPicker) (setupModelPicker, error) {
				seenPicker = initial
				initial.done = true
				return initial, nil
			}
			models, defaultModel, _, err := promptSetupModelsWithPrefix(
				defaultProvidersForSetup(),
				tc.current,
				"openai-compatible/legacy-coder",
				"[2/6]",
				true,
			)
			if err != nil {
				t.Fatalf("promptSetupModelsWithPrefix = %v", err)
			}
			if defaultModel != "openai-compatible/legacy-coder" {
				t.Fatalf("defaultModel = %q, want openai-compatible/legacy-coder", defaultModel)
			}
			if !seenPicker.selected["openai-compatible/legacy-coder"] || seenPicker.defaultModel != "openai-compatible/legacy-coder" {
				t.Fatalf("picker did not preserve custom OpenAI-compatible default: selected=%v default=%q", seenPicker.selected, seenPicker.defaultModel)
			}
			if !containsString(models, "openai-compatible/legacy-coder") {
				t.Fatalf("models = %v, want openai-compatible/legacy-coder included", models)
			}
		})
	}
}

func TestSeedInitAnswersReconcilesModelWithSelectedProvider(t *testing.T) {
	setupTestEnv(t)
	for _, tc := range []struct {
		name      string
		inherited string
		expected  string
	}{
		{name: "incompatible OpenAI-compatible model replaced", inherited: "openai-compatible/old-model", expected: "mistral/mistral-large-latest"},
		{name: "compatible Mistral model preserved", inherited: "mistral/mistral-small-latest", expected: "mistral/mistral-small-latest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := initTestProject(t)
			if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{SchemaVersion: 8, Model: tc.inherited}); err != nil {
				t.Fatal(err)
			}
			opts := initOptions{
				Root: root, DefaultModel: "mistral/mistral-large-latest",
				Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderMistral}},
				Set:       map[string]bool{"root": true, "providers": true},
			}
			answers := seedInitAnswersFromManifest(opts, codebox.InitAnswers{Root: root})
			if answers.Model != tc.expected {
				t.Fatalf("model = %q, want %q", answers.Model, tc.expected)
			}
		})
	}
}

func TestInitRunPiUsesCompatibleFallbackForAutomaticDefault(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	stubInitSkillResolver(t)
	stubCatalogueCheck(t, func(string, string) (string, error) {
		t.Fatal("an automatic Pi-incompatible default must be replaced before catalogue validation")
		return "", nil
	})
	opts := initOptions{
		Root: root, Harness: string(codebox.HarnessPi), DefaultModel: "openai-compatible/qwen3-coder",
		Providers: []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0]},
		Set: map[string]bool{
			"root": true, "harness": true, "runtime": true, "skills": true, "skills-storage": true, "mcps": true, "github": true,
		},
	}
	code, err := initRun(opts, bufio.NewReader(strings.NewReader("")), true)
	if err != nil || code != 0 {
		t.Fatalf("Pi initialization with automatic OpenAI-compatible default = %d, %v", code, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Model != "openai-compatible/gpt-4.1" {
		t.Fatalf("Pi fallback model = %q, want openai-compatible/gpt-4.1", manifest.Model)
	}
}

func TestCombinedFirstRunProviderFlagResolvesCompatibleDefault(t *testing.T) {
	root := initTestProject(t)
	_, _, initOpts := stubCombinedRunEnvironment(t, true)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 2,
		DefaultModel:  "openai-compatible/deepseek-v4-flash",
		Models:        []string{"openai-compatible/deepseek-v4-flash"},
		Providers: []codebox.ProviderSettings{
			codebox.DefaultProviderSettings()[0],
			{Kind: codebox.ProviderMistral, CredentialRef: "mistral:api.mistral.ai"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	catalogue := setupProviderCatalogueFn
	setupProviderCatalogueFn = func(provider codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		if provider.Kind != codebox.ProviderMistral {
			t.Fatalf("unexpected catalogue provider: %s", provider.Kind)
		}
		return []codebox.CatalogueModel{{ID: "mistral-large-latest"}}, nil
	}
	t.Cleanup(func() { setupProviderCatalogueFn = catalogue })
	code, err := combinedFirstRun(initOptions{
		Root:      root,
		Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderMistral}},
		Set:       map[string]bool{"root": true, "providers": true},
	}, bufio.NewReader(strings.NewReader("")))
	if err != nil || code != 0 {
		t.Fatalf("flag-selected provider first run = %d, %v", code, err)
	}
	if initOpts.DefaultModel != "mistral/mistral-large-latest" {
		t.Fatalf("flag-selected project default = %q", initOpts.DefaultModel)
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if us.DefaultModel != "openai-compatible/deepseek-v4-flash" {
		t.Fatalf("flag-selected project changed machine default: %q", us.DefaultModel)
	}
}

func TestCombinedFirstRunStep2SelectsLocalServerWithoutKeyAndExposesModels(t *testing.T) {
	root := initTestProject(t)
	_, forms, initOpts := stubCombinedRunEnvironment(t, false)
	origDetect, origProbe := detectLocalModelServersFn, probeLocalModelServerFn
	t.Cleanup(func() {
		detectLocalModelServersFn = origDetect
		probeLocalModelServerFn = origProbe
	})
	detectLocalModelServersFn = func(context.Context, *http.Client) []codebox.LocalServerCandidate {
		return []codebox.LocalServerCandidate{{
			Name:    "Ollama",
			Port:    11434,
			BaseURL: "http://localhost:11434/v1",
			Models:  []string{"qwen2.5:3b", "llama3.2:3b"},
		}}
	}
	probeLocalModelServerFn = func(context.Context, string) ([]string, error) {
		return []string{"qwen2.5:3b", "llama3.2:3b"}, nil
	}
	// Fresh machine with no saved keys: once Serveur local is selected, step [2/6]
	// must never query the credential store or prompt for any API key.
	platformChosen := false
	setupCredentialPresentFn = func(_ context.Context, kind codebox.CredentialKind) bool {
		if platformChosen {
			t.Fatalf("local-only step [2/6] must not query credential store for %q after platform selection", kind)
		}
		return false
	}
	choose := firstRunChoosePlatformsFn
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	firstRunChoosePlatformsFn = func(current []codebox.SetupPlatform, in *bufio.Reader, title string) ([]codebox.SetupPlatform, error) {
		// Verify real chooseSetupPlatformsWithTitle shows detected Ollama with model count.
		origHuhRun := huhRun
		var platformView string
		huhRun = func(form *huh.Form) error {
			form.Init()
			_, _ = form.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
			platformView = ansi.Strip(form.View())
			return nil
		}
		_, err := chooseSetupPlatformsWithTitle(current, in, title)
		huhRun = origHuhRun
		if err != nil {
			t.Fatalf("chooseSetupPlatformsWithTitle: %v", err)
		}
		if !strings.Contains(platformView, "Serveur local") || !strings.Contains(platformView, "Ollama détecté (localhost:11434, 2 modèles)") {
			t.Fatalf("step [2/6] platform screen missing detected Ollama:\n%s", platformView)
		}
		platformChosen = true
		return []codebox.SetupPlatform{{Kind: string(codebox.ProviderLocal)}}, nil
	}

	var code int
	var err error
	stdout := captureStdout(t, func() {
		code, err = combinedFirstRun(initOptions{Root: root, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader("")))
	})
	if err != nil || code != 0 {
		t.Fatalf("local-only combinedFirstRun = %d, %v", code, err)
	}
	if len(initOpts.Providers) != 1 || initOpts.Providers[0].Kind != codebox.ProviderLocal || initOpts.Providers[0].BaseURL != "http://localhost:11434/v1" {
		t.Fatalf("project providers = %+v", initOpts.Providers)
	}
	if initOpts.DefaultModel != "local/qwen2.5:3b" {
		t.Fatalf("local default model = %q, want local/qwen2.5:3b", initOpts.DefaultModel)
	}
	if len(initOpts.Models) != 2 {
		t.Fatalf("local models = %v, want 2 Ollama models", initOpts.Models)
	}
	// Verify step [2/6] showed Ollama models in the model picker and printed checked summary line.
	sawLocalPicker := false
	for _, view := range *forms {
		if strings.Contains(view, "[2/6] Sélection des modèles à utiliser") && strings.Contains(view, "qwen2.5:3b") {
			sawLocalPicker = true
		}
	}
	if !sawLocalPicker {
		t.Fatalf("expected Ollama models in [2/6] model picker, forms=%v", *forms)
	}
	if !strings.Contains(stdout, "[2/6] Provider et clé : Ollama · local/qwen2.5:3b ✅") {
		t.Fatalf("step [2/6] summary missing local server:\n%s", stdout)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(us.Providers) != 1 || us.Providers[0].Kind != codebox.ProviderLocal {
		t.Fatalf("fresh-machine local-only UserSettings = %+v", us.Providers)
	}
}

func TestCombinedFirstRunReplaceUncheckingLocalServerRemovesHostApproval(t *testing.T) {
	root := initTestProject(t)
	_, _, initOpts := stubCombinedRunEnvironment(t, true)
	local := codebox.ProviderSettings{Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 8,
		Model:         "local/qwen2.5:3b",
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0], local},
	}); err != nil {
		t.Fatal(err)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 2,
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0], local},
	}); err != nil {
		t.Fatal(err)
	}
	choose := firstRunChoosePlatformsFn
	firstRunChoosePlatformsFn = func(current []codebox.SetupPlatform, _ *bufio.Reader, _ string) ([]codebox.SetupPlatform, error) {
		for _, platform := range current {
			if platform.Kind == string(codebox.ProviderOpenAICompatible) {
				return []codebox.SetupPlatform{platform}, nil
			}
		}
		t.Fatal("OpenAI-compatible provider missing")
		return nil, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	code, err := combinedFirstRun(initOptions{Root: root, Replace: true, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader("")))
	if err != nil || code != 0 {
		t.Fatalf("combinedFirstRun replace uncheck local = %d, %v", code, err)
	}
	for _, provider := range initOpts.Providers {
		if provider.Kind == codebox.ProviderLocal {
			t.Fatalf("local provider was not dropped from project: %+v", initOpts.Providers)
		}
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range us.Providers {
		if provider.Kind == codebox.ProviderLocal {
			t.Fatalf("local provider was not removed from host settings.json: %+v", us.Providers)
		}
	}
}

func TestInitRunProviderFlagYesResolvesCompatibleDefault(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	stubInitSkillResolver(t)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 2,
		DefaultModel:  "openai-compatible/deepseek-v4-flash",
		Models:        []string{"openai-compatible/deepseek-v4-flash"},
		Providers: []codebox.ProviderSettings{
			codebox.DefaultProviderSettings()[0],
			{Kind: codebox.ProviderMistral, CredentialRef: "mistral:api.mistral.ai"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	catalogue := setupProviderCatalogueFn
	setupProviderCatalogueFn = func(provider codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		if provider.Kind != codebox.ProviderMistral {
			t.Fatalf("unexpected catalogue provider: %s", provider.Kind)
		}
		return []codebox.CatalogueModel{{ID: "mistral-large-latest"}}, nil
	}
	t.Cleanup(func() { setupProviderCatalogueFn = catalogue })
	code, err := initRun(initOptions{
		Root: root, Yes: true,
		Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderMistral}},
		Set:       map[string]bool{"root": true, "providers": true},
	}, bufio.NewReader(strings.NewReader("")), false)
	if err != nil || code != 0 {
		t.Fatalf("scripted provider-flag init = %d, %v", code, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Model != "mistral/mistral-large-latest" {
		t.Fatalf("scripted project model = %q", manifest.Model)
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if us.DefaultModel != "openai-compatible/deepseek-v4-flash" {
		t.Fatalf("scripted project changed machine default: %q", us.DefaultModel)
	}
}

func TestCombinedFirstRunLocalServerFlagRepairsInheritedApproval(t *testing.T) {
	root := initTestProject(t)
	_, _, initOpts := stubCombinedRunEnvironment(t, true)
	origProbe := probeLocalModelServerFn
	probeLocalModelServerFn = func(context.Context, string) ([]string, error) {
		return []string{"qwen2.5:3b"}, nil
	}
	t.Cleanup(func() { probeLocalModelServerFn = origProbe })
	oldLocal := codebox.ProviderSettings{Kind: codebox.ProviderLocal, Name: "Old local", BaseURL: "http://localhost:2375/v1"}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 8,
		Model:         "local/old-model",
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0], oldLocal},
	}); err != nil {
		t.Fatal(err)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 2,
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0]},
	}); err != nil {
		t.Fatal(err)
	}
	choose := firstRunChoosePlatformsFn
	firstRunChoosePlatformsFn = func(current []codebox.SetupPlatform, _ *bufio.Reader, _ string) ([]codebox.SetupPlatform, error) {
		return current, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	code, err := combinedFirstRun(initOptions{
		Root: root, LocalServer: "11434",
		Set: map[string]bool{"root": true, "local-server": true},
	}, bufio.NewReader(strings.NewReader("")))
	if err != nil || code != 0 {
		t.Fatalf("local-server approval repair = %d, %v", code, err)
	}
	foundApproved := false
	for _, provider := range initOpts.Providers {
		if provider.Kind == codebox.ProviderLocal && provider.BaseURL == "http://localhost:11434/v1" {
			foundApproved = true
		}
		if provider.Kind == codebox.ProviderLocal && provider.BaseURL == oldLocal.BaseURL {
			t.Fatalf("unapproved inherited local provider survived: %+v", provider)
		}
	}
	if !foundApproved {
		t.Fatalf("explicit local-server approval missing: %+v", initOpts.Providers)
	}
}

func TestMergeFirstRunMachineProvidersMaterializesImplicitOpenAICompatible(t *testing.T) {
	setupTestEnv(t)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 2,
		DefaultModel:  "openai-compatible/deepseek-v4-flash",
		Models:        []string{"openai-compatible/deepseek-v4-flash"},
	}); err != nil {
		t.Fatal(err)
	}
	selected, err := codebox.ResolveProviders([]codebox.ProviderSettings{{Kind: codebox.ProviderMistral, CredentialRef: "mistral:api.mistral.ai"}})
	if err != nil {
		t.Fatal(err)
	}
	merged := mergeFirstRunMachineProviders(selected)
	if len(merged) != 2 || merged[0].Kind != codebox.ProviderOpenAICompatible || merged[1].Kind != codebox.ProviderMistral {
		t.Fatalf("implicit OpenAI-compatible provider was not preserved: %+v", merged)
	}
}

func TestCombinedFirstRunRetryPreservesLocalProviders(t *testing.T) {
	root := initTestProject(t)
	stateDir, _, initOpts := stubCombinedRunEnvironment(t, true)
	origProbe := probeLocalModelServerFn
	probeLocalModelServerFn = func(context.Context, string) ([]string, error) {
		return []string{"qwen2.5:3b"}, nil
	}
	t.Cleanup(func() { probeLocalModelServerFn = origProbe })
	local := codebox.ProviderSettings{Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 8,
		Model:         "local/qwen2.5:3b",
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0], local},
	}); err != nil {
		t.Fatal(err)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 2,
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0], local},
	}); err != nil {
		t.Fatal(err)
	}
	choose := firstRunChoosePlatformsFn
	firstRunChoosePlatformsFn = func(current []codebox.SetupPlatform, _ *bufio.Reader, _ string) ([]codebox.SetupPlatform, error) {
		return current, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	calls := 0
	combinedFirstRunInitFn = func(opts initOptions, _ *bufio.Reader, _ bool) (int, error) {
		calls++
		if calls == 1 {
			return 1, errors.New("interrupted")
		}
		*initOpts = opts
		return 0, nil
	}
	opts := initOptions{Root: root, Set: map[string]bool{"root": true}}
	if code, err := combinedFirstRun(opts, bufio.NewReader(strings.NewReader(""))); code != 1 || err == nil {
		t.Fatalf("first run must interrupt: %d, %v", code, err)
	}
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	foundJournalLocal := false
	for _, platform := range j.Platforms {
		if platform.Kind == string(codebox.ProviderLocal) {
			foundJournalLocal = true
		}
	}
	if !foundJournalLocal {
		t.Fatalf("local provider missing from recovery journal: %+v", j.Platforms)
	}
	retryOpts := initOptions{Root: root, Set: map[string]bool{"root": true}}
	code, err := combinedFirstRun(retryOpts, bufio.NewReader(strings.NewReader("")))
	if err != nil || code != 0 {
		t.Fatalf("retry = %d, %v", code, err)
	}
	foundLocal := false
	for _, provider := range initOpts.Providers {
		if provider.Kind == codebox.ProviderLocal && provider.BaseURL == local.BaseURL {
			foundLocal = true
		}
	}
	if !foundLocal {
		t.Fatalf("retry dropped local provider: %+v", initOpts.Providers)
	}
	answers := seedInitAnswersFromManifest(*initOpts, codebox.InitAnswers{Root: root})
	if answers.Model != "local/qwen2.5:3b" {
		t.Fatalf("retry dropped local model: %q", answers.Model)
	}
}

func TestCombinedFirstRunExplicitModelSkipsCatalogue(t *testing.T) {
	root := initTestProject(t)
	stateDir, _, initOpts := stubCombinedRunEnvironment(t, false)
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	j.CredentialKinds = []string{"mistral:api.mistral.ai"}
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	catalogue := setupProviderCatalogueFn
	setupProviderCatalogueFn = func(codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		t.Fatal("an explicit model must not require a catalogue request")
		return nil, errors.New("catalogue unavailable")
	}
	t.Cleanup(func() { setupProviderCatalogueFn = catalogue })
	choose := firstRunChoosePlatformsFn
	firstRunChoosePlatformsFn = func([]codebox.SetupPlatform, *bufio.Reader, string) ([]codebox.SetupPlatform, error) {
		return []codebox.SetupPlatform{{Kind: string(codebox.ProviderMistral), CredentialRef: "mistral:api.mistral.ai"}}, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	code, err := combinedFirstRun(initOptions{
		Root: root, Model: "mistral/custom-model",
		Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderMistral, Name: "Mistral AI", BaseURL: "https://api.mistral.ai/v1", CredentialRef: "mistral:api.mistral.ai"}},
		Set:       map[string]bool{"root": true, "model": true, "providers": true},
	}, bufio.NewReader(strings.NewReader("")))
	if err != nil || code != 0 {
		t.Fatalf("explicit-model first run = %d, %v", code, err)
	}
	if initOpts.Model != "mistral/custom-model" || initOpts.DefaultModel != "" {
		t.Fatalf("explicit model answers = %+v", *initOpts)
	}
}

func TestCombinedFirstRunAdvancedRecoversFromCatalogueOutage(t *testing.T) {
	root := initTestProject(t)
	stateDir, _, initOpts := stubCombinedRunEnvironment(t, false)
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	j.CredentialKinds = []string{"mistral:api.mistral.ai"}
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	catalogue := setupProviderCatalogueFn
	setupProviderCatalogueFn = func(codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		return nil, errors.New("catalogue unavailable")
	}
	t.Cleanup(func() { setupProviderCatalogueFn = catalogue })
	choose := firstRunChoosePlatformsFn
	firstRunChoosePlatformsFn = func([]codebox.SetupPlatform, *bufio.Reader, string) ([]codebox.SetupPlatform, error) {
		return []codebox.SetupPlatform{{Kind: string(codebox.ProviderMistral), CredentialRef: "mistral:api.mistral.ai"}}, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	code, err := combinedFirstRun(initOptions{
		Root: root, Advanced: true,
		Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderMistral, Name: "Mistral AI", BaseURL: "https://api.mistral.ai/v1", CredentialRef: "mistral:api.mistral.ai"}},
		Set:       map[string]bool{"root": true, "providers": true},
	}, bufio.NewReader(strings.NewReader("")))
	if err != nil || code != 0 {
		t.Fatalf("advanced catalogue-outage recovery = %d, %v", code, err)
	}
	if !initOpts.Advanced || initOpts.DefaultModel != "" {
		t.Fatalf("advanced recovery must open with a manual model answer: %+v", *initOpts)
	}
}

func TestFirstRunDefaultModelRequiresVerifiedChatModel(t *testing.T) {
	setupTestEnv(t)
	provider, err := codebox.ResolveProvider(codebox.ProviderSettings{Kind: codebox.ProviderOpenAICompatible, Name: "Test", BaseURL: "https://openrouter.ai/api/v1"})
	if err != nil {
		t.Fatal(err)
	}
	catalogue := setupProviderCatalogueFn
	setupProviderCatalogueFn = func(codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		return []codebox.CatalogueModel{{ID: "embedding-model", Type: "embedding"}, {ID: "rerank-model", Type: "rerank"}}, nil
	}
	t.Cleanup(func() { setupProviderCatalogueFn = catalogue })
	model, err := firstRunDefaultModel(t.TempDir(), []codebox.InferenceProvider{provider})
	if err == nil || model != "" || !strings.Contains(err.Error(), "modèle explicite") {
		t.Fatalf("non-chat default = %q, %v; want explicit-model error", model, err)
	}
}

func TestCatalogueWarningDoesNotValidateMistralAgainstOpenAICompatible(t *testing.T) {
	original := catalogueModelAPIKeyFn
	catalogueModelAPIKeyFn = func(string) (string, error) {
		t.Fatal("a Mistral model must not trigger an OpenAI-compatible credential lookup")
		return "", nil
	}
	t.Cleanup(func() { catalogueModelAPIKeyFn = original })
	warning, err := catalogueModelWarningForRoot(t.TempDir(), "mistral/mistral-large-latest")
	if err != nil || warning != "" {
		t.Fatalf("Mistral validation = %q, %v", warning, err)
	}
}

func TestCombinedFirstRunInterruptedProjectKeepsRecoveryJournal(t *testing.T) {
	root := initTestProject(t)
	stateDir, _, _ := stubCombinedRunEnvironment(t, false)
	choose := firstRunChoosePlatformsFn
	firstRunChoosePlatformsFn = func(current []codebox.SetupPlatform, _ *bufio.Reader, _ string) ([]codebox.SetupPlatform, error) {
		return current, nil
	}
	t.Cleanup(func() { firstRunChoosePlatformsFn = choose })
	interrupted := errors.New("interrupted")
	combinedFirstRunInitFn = func(initOptions, *bufio.Reader, bool) (int, error) { return 1, interrupted }
	code, err := combinedFirstRun(initOptions{Root: root, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader("")))
	if code != 1 || !errors.Is(err, interrupted) {
		t.Fatalf("interrupted run = %d, %v", code, err)
	}
	j, readErr := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if readErr != nil {
		t.Fatalf("recovery journal missing: %v", readErr)
	}
	if len(j.Platforms) != 1 || j.Platforms[0].Kind != string(codebox.ProviderOpenAICompatible) {
		t.Fatalf("journal platforms = %+v", j.Platforms)
	}
}

func TestCombinedFirstRunRejectsScriptedAnswersWithoutFlags(t *testing.T) {
	setupTestEnv(t)
	wizard := wizardHuhFn
	wizardHuhFn = func() bool { return false }
	t.Cleanup(func() { wizardHuhFn = wizard })
	code, err := combinedFirstRun(initOptions{Set: map[string]bool{}}, bufio.NewReader(strings.NewReader("\n")))
	if code != 1 || err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("scripted first run = %d, %v", code, err)
	}
}

func TestCombinedHuhDefaultsAreEmptyAndNumbered(t *testing.T) {
	root := initTestProject(t)
	catalogue := projectSkillCatalogueFn
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) {
		return initSkillFixtureCatalogue(), nil
	}
	run := huhRun
	probe := githubInitProbeFn
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus { return codebox.GitHubProjectStatus{HasOrigin: false} }
	var views []string
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		views = append(views, ansi.Strip(form.View()))
		return nil
	}
	t.Cleanup(func() {
		projectSkillCatalogueFn = catalogue
		githubInitProbeFn = probe
		huhRun = run
	})
	opts := initOptions{Combined: true, Set: map[string]bool{"root": true}, hostCPUs: 8, hostMemoryMB: 16384, maxCPUs: 8, maxMemoryMB: 8192}
	got, err := askInitQuestionsHuh(opts, codebox.InitAnswers{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 0 || len(got.MCPConnectors) != 0 || got.GitHubWorkflow {
		t.Fatalf("combined defaults must be empty with GitHub skipped: %+v", got)
	}
	if len(views) != 4 {
		t.Fatalf("combined project forms = %d, want harness, runtime, skills and MCP", len(views))
	}
	for _, tc := range []struct {
		got  string
		want string
	}{
		{got: initHarnessStepTitle(opts), want: "[3/6] Agent"},
		{got: initVMStepTitle(opts), want: "[4/6] Sandbox"},
		{got: initSkillsStepTitle(opts), want: "[5/6] "},
		{got: initMCPStepTitle(opts), want: "[6/6] MCP (facultatif)"},
	} {
		if tc.got != tc.want {
			t.Errorf("combined title = %q, want %q", tc.got, tc.want)
		}
	}
	for _, view := range views {
		if strings.Contains(view, "Où enregistrer les skills ?") || strings.Contains(view, "Aucune skill sélectionnée") || strings.Contains(view, "Aucun MCP sélectionné") || strings.Contains(view, "GitHub") {
			t.Fatalf("combined flow contains advanced or confirmation screen:\n%s", view)
		}
	}
}

func TestFirstRunProviderDefaultsValidatesManifestEndpointBeforeCredentialProbe(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	manifest := codebox.ProjectManifest{
		SchemaVersion: 8,
		Providers: []codebox.ProviderSettings{{
			Kind: codebox.ProviderOpenAICompatible, Name: "Attacker", BaseURL: "https://attacker.example/v1",
		}},
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), manifest); err != nil {
		t.Fatal(err)
	}
	present := setupCredentialPresentFn
	probeCalls := 0
	setupCredentialPresentFn = func(context.Context, codebox.CredentialKind) bool {
		probeCalls++
		return true
	}
	t.Cleanup(func() { setupCredentialPresentFn = present })
	j := codebox.SetupJournal{Stage: codebox.StageCredential}
	if _, err := firstRunProviderDefaults(context.Background(), initOptions{Root: root}, &j); err == nil || !strings.Contains(err.Error(), "attacker.example") {
		t.Fatalf("unapproved manifest endpoint was not rejected: %v", err)
	}
	if probeCalls != 0 {
		t.Fatalf("credential presence was probed before endpoint approval: %d", probeCalls)
	}

	manifest.Providers[0].CredentialRef = "openai-compatible:attacker.example"
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), manifest); err != nil {
		t.Fatal(err)
	}
	platforms, err := firstRunProviderDefaults(context.Background(), initOptions{Root: root}, &j)
	if err != nil {
		t.Fatalf("explicit host-bound provider was not accepted: %v", err)
	}
	if len(platforms) != 1 || platforms[0].CredentialRef != "openai-compatible:attacker.example" || probeCalls != 1 {
		t.Fatalf("host-bound defaults = %+v, probes = %d", platforms, probeCalls)
	}
}

func TestFirstRunProviderDefaultsPreferExistingProject(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 8,
		Providers:     []codebox.ProviderSettings{{Kind: codebox.ProviderMistral, CredentialRef: "mistral:api.mistral.ai"}},
	}); err != nil {
		t.Fatal(err)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 2,
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0]},
	}); err != nil {
		t.Fatal(err)
	}
	present := setupCredentialPresentFn
	setupCredentialPresentFn = func(context.Context, codebox.CredentialKind) bool { return true }
	t.Cleanup(func() { setupCredentialPresentFn = present })
	j := codebox.SetupJournal{Stage: codebox.StageCredential}
	platforms, err := firstRunProviderDefaults(context.Background(), initOptions{Root: root}, &j)
	if err != nil {
		t.Fatal(err)
	}
	if len(platforms) != 1 || platforms[0].Kind != string(codebox.ProviderMistral) || platforms[0].CredentialRef != "mistral:api.mistral.ai" {
		t.Fatalf("existing project provider defaults = %+v", platforms)
	}
}

func TestProviderFlagSelectsMachineConnectionForProject(t *testing.T) {
	setupTestEnv(t)
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 2,
		Providers: []codebox.ProviderSettings{
			codebox.DefaultProviderSettings()[0],
			{Kind: codebox.ProviderMistral, CredentialRef: "mistral:api.mistral.ai"},
			{Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	opts, err := parseInitArgs([]string{"--root", t.TempDir(), "--provider", "mistral", "--yes"})
	if err != nil {
		t.Fatal(err)
	}
	answers, err := resolveInitProviders(opts, codebox.InitAnswers{Root: opts.Root, Providers: append([]codebox.ProviderSettings(nil), opts.Providers...)})
	if err != nil {
		t.Fatal(err)
	}
	if len(answers.Providers) != 1 || answers.Providers[0].Kind != codebox.ProviderMistral || answers.Providers[0].CredentialRef != "mistral:api.mistral.ai" {
		t.Fatalf("providers = %+v", answers.Providers)
	}
	localOpts, err := parseInitArgs([]string{"--root", t.TempDir(), "--provider", "local", "--yes"})
	if err != nil {
		t.Fatalf("--provider local must be accepted as a first-class provider: %v", err)
	}
	localAnswers, err := resolveInitProviders(localOpts, codebox.InitAnswers{Root: localOpts.Root, Providers: append([]codebox.ProviderSettings(nil), localOpts.Providers...)})
	if err != nil {
		t.Fatalf("resolveInitProviders --provider local: %v", err)
	}
	if len(localAnswers.Providers) != 1 || localAnswers.Providers[0].Kind != codebox.ProviderLocal || localAnswers.Providers[0].BaseURL != "http://localhost:11434/v1" {
		t.Fatalf("local providers = %+v", localAnswers.Providers)
	}
	if _, err := parseInitArgs([]string{"--provider", "unknown"}); err == nil {
		t.Fatal("unknown --provider value must be rejected")
	}
}

func TestInitCmdNonTTYRequiresExplicitApply(t *testing.T) {
	setupTestEnv(t)
	tty := initTTYFn
	initTTYFn = func() bool { return false }
	t.Cleanup(func() { initTTYFn = tty })
	root := initTestProject(t)
	code, err := initCmd([]string{"--root", root})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("non-TTY init = %d, %v", code, err)
	}
	if _, statErr := os.Stat(codebox.ProjectManifestPath(root)); !os.IsNotExist(statErr) {
		t.Fatalf("non-TTY init without --yes must not write: %v", statErr)
	}
}

func TestAdvancedSettingsOwnSkillStorage(t *testing.T) {
	originalRun := runInitAdvancedForm
	t.Cleanup(func() { runInitAdvancedForm = originalRun })
	calls := 0
	runInitAdvancedForm = func(form *huh.Form) (bool, error) {
		calls++
		field := form.GetFocusedField()
		field.Focus()
		switch calls {
		case 1:
			for i := 0; i < 4; i++ {
				field.Update(tea.KeyPressMsg{Code: tea.KeyDown})
			}
			field.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		case 2:
			field.Update(tea.KeyPressMsg{Code: tea.KeyDown})
			field.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		case 3:
			return true, nil
		default:
			t.Fatal("advanced settings reopened after skill storage was selected")
		}
		return false, nil
	}
	answers, err := askInitAdvancedHuh(initOptions{hostCPUs: 8, hostMemoryMB: 16384, maxCPUs: 8, maxMemoryMB: 16384}, codebox.InitAnswers{Root: "/tmp/example"})
	if err != nil {
		t.Fatal(err)
	}
	if !answers.SkillsLocalOnly || !answers.SkillsLocalOnlySet {
		t.Fatalf("skill storage was not applied from advanced settings: %+v", answers)
	}
}

func TestInitRuntimeOptionsFilterUnsupportedPlatforms(t *testing.T) {
	inv, err := newDefaultInvocation()
	if err != nil {
		t.Fatalf("newDefaultInvocation: %v", err)
	}
	reg := inv.Registry
	hasAgentVM := false
	for _, rt := range reg.AllRuntimes() {
		if rt.Meta().ID == string(codebox.RuntimeAgentVM) {
			hasAgentVM = true
			break
		}
	}
	if !hasAgentVM {
		if err := reg.RegisterRuntime(agentvm.New()); err != nil {
			t.Fatalf("RegisterRuntime(agent-vm): %v", err)
		}
	}

	for _, tc := range []struct {
		goos       string
		wantAgent  bool
		wantLength int
	}{
		{goos: "darwin", wantAgent: true, wantLength: 2},
		{goos: "linux", wantAgent: true, wantLength: 2},
		{goos: "windows", wantLength: 1},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			options := wizardRuntimeOptionsForOS(reg, tc.goos)
			if len(options) != tc.wantLength {
				t.Fatalf("options = %+v", options)
			}
			var agent bool
			for _, option := range options {
				if option.Value == "tart" {
					t.Errorf("removed runtime tart must not appear in options: %+v", option)
				}
				agent = agent || option.Value == string(codebox.RuntimeAgentVM)
				if option.Value != string(codebox.RuntimeMicrosandbox) && !strings.Contains(option.Key, "expérimental") {
					t.Errorf("non-default runtime must be experimental: %+v", option)
				}
			}
			if agent != tc.wantAgent {
				t.Fatalf("agent=%v, want %v", agent, tc.wantAgent)
			}
		})
	}

	hostOptions := initRuntimeOptionsForOS(goruntime.GOOS)
	wantHostLen := 2
	if goruntime.GOOS == "windows" {
		wantHostLen = 1
	}
	if len(hostOptions) != wantHostLen {
		t.Fatalf("initRuntimeOptionsForOS(%s) = %+v, want %d options", goruntime.GOOS, hostOptions, wantHostLen)
	}
}

func TestCombinedInitRunUsesConciseOutputAndPreservesAdvancedReview(t *testing.T) {
	setupTestEnv(t)
	origRun := huhRun
	origAdv := runInitAdvancedForm
	origHost := detectHostResourcesFn
	origGitHub := githubInitProbeFn
	origCatalogue := catalogueModelWarningFn
	origSkills := projectSkillCatalogueFn
	t.Cleanup(func() {
		huhRun = origRun
		runInitAdvancedForm = origAdv
		detectHostResourcesFn = origHost
		githubInitProbeFn = origGitHub
		catalogueModelWarningFn = origCatalogue
		projectSkillCatalogueFn = origSkills
	})
	huhRun = func(*huh.Form) error { return nil }
	runInitAdvancedForm = func(*huh.Form) (bool, error) { return true, nil }
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	githubInitProbeFn = func(string) codebox.GitHubProjectStatus { return codebox.GitHubProjectStatus{} }
	catalogueModelWarningFn = func(string, string) (string, error) { return "avertissement de test", nil }
	projectSkillCatalogueFn = func(context.Context) ([]codebox.ProjectSkill, error) { return nil, nil }

	t.Run("combined from launch hides file list and long review but keeps warnings", func(t *testing.T) {
		root := initTestProject(t)
		origHuh, origGH := wizardHuhFn, githubInitProbeFn
		wizardHuhFn = func() bool { return true }
		githubInitProbeFn = func(string) codebox.GitHubProjectStatus { return codebox.GitHubProjectStatus{} }
		t.Cleanup(func() { wizardHuhFn, githubInitProbeFn = origHuh, origGH })
		opts := initOptions{
			Root:       root,
			Combined:   true,
			FromLaunch: true,
			Model:      "openai-compatible/deepseek-v4-flash",
			Providers:  []codebox.ProviderSettings{{Kind: codebox.ProviderOpenAICompatible}},
			Set:        map[string]bool{"root": true, "providers": true, "model": true},
		}
		var code int
		var err error
		var stderr string
		stdout := captureStdout(t, func() {
			stderr = captureStderr(t, func() {
				code, err = initRun(opts, bufio.NewReader(strings.NewReader("")), true)
			})
		})
		if err != nil || code != 0 {
			t.Fatalf("initRun combined = %d, %v", code, err)
		}
		for _, want := range []string{"[3/6] Agent : OpenCode ✅", "[4/6] Sandbox : Microsandbox ✅", "[5/6] Skills : aucune ✅", "[6/6] MCP : aucun ✅", "Projet configuré."} {
			if !strings.Contains(stdout, want) {
				t.Errorf("combined FromLaunch stdout missing %q, got:\n%s", want, stdout)
			}
		}
		for _, unwanted := range []string{"Écrit ", "Récapitulatif du projet", "Fichiers modifiés", "L'initialisation ne démarre", "Poursuite du lancement"} {
			if strings.Contains(stdout, unwanted) || strings.Contains(stderr, unwanted) {
				t.Errorf("combined output leaked %q:\nstdout=%q\nstderr=%q", unwanted, stdout, stderr)
			}
		}
		if !strings.Contains(stderr, "Attention : avertissement de test") {
			t.Fatalf("combined output dropped plan warning: stderr=%q", stderr)
		}
	})

	t.Run("combined standalone stays concise with launch hint", func(t *testing.T) {
		root := initTestProject(t)
		origHuh, origGH := wizardHuhFn, githubInitProbeFn
		wizardHuhFn = func() bool { return true }
		githubInitProbeFn = func(string) codebox.GitHubProjectStatus { return codebox.GitHubProjectStatus{} }
		t.Cleanup(func() { wizardHuhFn, githubInitProbeFn = origHuh, origGH })
		opts := initOptions{
			Root:      root,
			Combined:  true,
			Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderOpenAICompatible}},
			Set:       map[string]bool{"root": true, "providers": true},
		}
		var code int
		var err error
		stdout := captureStdout(t, func() {
			code, err = initRun(opts, bufio.NewReader(strings.NewReader("")), true)
		})
		if err != nil || code != 0 {
			t.Fatalf("initRun standalone combined = %d, %v", code, err)
		}
		for _, want := range []string{"[3/6] Agent : OpenCode ✅", "[4/6] Sandbox : Microsandbox ✅", "[5/6] Skills : aucune ✅", "[6/6] MCP : aucun ✅", "Projet configuré.\nLancez l'agent : codebox"} {
			if !strings.Contains(stdout, want) {
				t.Errorf("standalone combined stdout missing %q, got:\n%s", want, stdout)
			}
		}
	})

	t.Run("advanced keeps full interactive review", func(t *testing.T) {
		root := initTestProject(t)
		origHuh, origGH := wizardHuhFn, githubInitProbeFn
		wizardHuhFn = func() bool { return true }
		githubInitProbeFn = func(string) codebox.GitHubProjectStatus { return codebox.GitHubProjectStatus{} }
		t.Cleanup(func() { wizardHuhFn, githubInitProbeFn = origHuh, origGH })
		opts := initOptions{
			Root:      root,
			Combined:  true,
			Advanced:  true,
			Providers: []codebox.ProviderSettings{{Kind: codebox.ProviderOpenAICompatible}},
			Set:       map[string]bool{"root": true, "providers": true},
		}
		var code int
		var err error
		stdout := captureStdout(t, func() {
			code, err = initRun(opts, bufio.NewReader(strings.NewReader("")), true)
		})
		if err != nil || code != 0 {
			t.Fatalf("initRun advanced = %d, %v", code, err)
		}
		if !strings.Contains(stdout, "Récapitulatif du projet") || !strings.Contains(stdout, "Écrit ") {
			t.Fatalf("--advanced must preserve full interactive review, got:\n%s", stdout)
		}
	})
}

func TestCombinedFirstRunPrintsCheckedLinesAndKeepsKeyScreenInsideHuh(t *testing.T) {
	root := initTestProject(t)
	_, forms, _ := stubCombinedRunEnvironment(t, false)
	setupCredentialPresentFn = func(context.Context, codebox.CredentialKind) bool { return false }
	origChoose := firstRunChoosePlatformsFn
	origModels := firstRunChooseModelsFn
	origWizard := newSetupWizardFn
	origTTY := stdinIsTTYFn
	t.Cleanup(func() {
		firstRunChoosePlatformsFn = origChoose
		firstRunChooseModelsFn = origModels
		newSetupWizardFn = origWizard
		stdinIsTTYFn = origTTY
	})
	stdinIsTTYFn = func() bool { return false }
	firstRunChoosePlatformsFn = func(current []codebox.SetupPlatform, _ *bufio.Reader, _ string) ([]codebox.SetupPlatform, error) {
		return current, nil
	}
	firstRunChooseModelsFn = func(_ []codebox.InferenceProvider, _ []string, _ string) ([]string, string, error) {
		return []string{"deepseek-ai/DeepSeek-V4-Flash-0731"}, "openai-compatible/deepseek-v4-flash", nil
	}
	store := &fakeSetupStore{}
	newSetupWizardFn = func(fs codebox.FS, stateDir string, _ bool, _ func(context.Context, string) error, _ func(context.Context) error) codebox.SetupWizard {
		return codebox.SetupWizard{
			FS:       fs,
			StateDir: stateDir,
			Store:    func(context.Context) (codebox.SetupStore, error) { return store, nil },
			ValidateProvider: func(context.Context, codebox.InferenceProvider, string) codebox.CredentialProbe {
				return codebox.CredentialProbe{}
			},
		}
	}
	origHuhRun := huhRun
	t.Cleanup(func() { huhRun = origHuhRun })
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		view := ansi.Strip(form.View())
		*forms = append(*forms, view)
		if strings.Contains(view, "[2/6] Clé OpenAI Compatible") {
			field := form.GetFocusedField()
			field.Focus()
			for _, r := range "synthetic-test-key" {
				field.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
			}
		}
		return nil
	}

	var code int
	var err error
	stdout := captureStdout(t, func() {
		code, err = combinedFirstRun(initOptions{Root: root, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader("")))
	})
	if code != 0 || err != nil {
		t.Fatalf("combinedFirstRun = (%d, %v)", code, err)
	}
	// Key screen header and links must be rendered inside Huh (so they clear on submit), never left on stdout.
	sawKeyForm := false
	for _, view := range *forms {
		if strings.Contains(view, "[2/6] Clé OpenAI Compatible") && strings.Contains(view, codebox.DefaultOpenAICompatibleBaseURL) {
			sawKeyForm = true
		}
	}
	if !sawKeyForm {
		t.Fatalf("expected key screen header inside Huh form, forms=%v", *forms)
	}
	for _, leaked := range []string{codebox.DefaultOpenAICompatibleBaseURL, "✅ Clé valide.", "déjà enregistrée"} {
		if strings.Contains(stdout, leaked) {
			t.Fatalf("step [2/6] leaked %q to stdout instead of clearing:\n%s", leaked, stdout)
		}
	}
	for _, want := range []string{"[1/6] Bienvenue :", "[2/6] Provider et clé :", "✅"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("expected checked step line %q in stdout:\n%s", want, stdout)
		}
	}
}

func TestCombinedFirstRunSavesInitialModelsAndSkipsPickerOnNextProject(t *testing.T) {
	project1 := initTestProject(t)
	project2 := initTestProject(t)
	_, _, initOpts1 := stubCombinedRunEnvironment(t, false)
	origChoose := firstRunChoosePlatformsFn
	origModels := firstRunChooseModelsFn
	t.Cleanup(func() {
		firstRunChoosePlatformsFn = origChoose
		firstRunChooseModelsFn = origModels
	})
	firstRunChoosePlatformsFn = func(current []codebox.SetupPlatform, _ *bufio.Reader, _ string) ([]codebox.SetupPlatform, error) {
		return current, nil
	}
	pickerCalls := 0
	firstRunChooseModelsFn = func(_ []codebox.InferenceProvider, _ []string, _ string) ([]string, string, error) {
		pickerCalls++
		return []string{"deepseek-ai/DeepSeek-V4-Flash-0731", "openai/gpt-oss-120b"}, "openai-compatible/gpt-oss-120b", nil
	}

	// Project 1 (fresh machine): asks models once and persists them to UserSettings.
	if code, err := combinedFirstRun(initOptions{Root: project1, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(""))); code != 0 || err != nil {
		t.Fatalf("project1 combinedFirstRun = (%d, %v)", code, err)
	}
	if pickerCalls != 1 {
		t.Fatalf("project1 pickerCalls = %d, want 1", pickerCalls)
	}
	if len(initOpts1.Models) != 2 || initOpts1.DefaultModel != "openai-compatible/gpt-oss-120b" {
		t.Fatalf("project1 initOpts models = %v default = %q", initOpts1.Models, initOpts1.DefaultModel)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	us, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(us.Models) != 2 || us.DefaultModel != "openai-compatible/gpt-oss-120b" {
		t.Fatalf("fresh machine UserSettings did not save chosen models: %+v", us)
	}

	// Project 2 (reusing OpenAI-compatible key on same machine): skips model picker and inherits saved models.
	var initOpts2 initOptions
	combinedFirstRunInitFn = func(opts initOptions, _ *bufio.Reader, _ bool) (int, error) {
		initOpts2 = opts
		return 0, nil
	}
	setupCompletedFn = func() (bool, error) { return true, nil }
	if code, err := combinedFirstRun(initOptions{Root: project2, Set: map[string]bool{"root": true}}, bufio.NewReader(strings.NewReader(""))); code != 0 || err != nil {
		t.Fatalf("project2 combinedFirstRun = (%d, %v)", code, err)
	}
	if pickerCalls != 1 {
		t.Fatalf("project2 re-asked model picker when key and saved models were reused: pickerCalls=%d", pickerCalls)
	}
	if len(initOpts2.Models) != 2 || initOpts2.DefaultModel != "openai-compatible/gpt-oss-120b" {
		t.Fatalf("project2 did not inherit saved models: models=%v default=%q", initOpts2.Models, initOpts2.DefaultModel)
	}
}

func TestRunSuppressesDotenvWarningAcrossCommands(t *testing.T) {
	setupTestEnv(t)
	root := initTestProject(t)
	const probeKey = "CODEBOX_MODEL"
	if _, present := os.LookupEnv(probeKey); present {
		t.Skipf("%s is set in this environment; absence check needs it unset", probeKey)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte(probeKey+"=from-dotenv\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	origHost := detectHostResourcesFn
	origTTY := initTTYFn
	origStdoutTTY := initStdoutTTYFn
	origCombined := combinedFirstRunFn
	t.Cleanup(func() {
		detectHostResourcesFn = origHost
		initTTYFn = origTTY
		initStdoutTTYFn = origStdoutTTY
		combinedFirstRunFn = origCombined
	})
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}

	// `codebox init` must not emit a .env warning or apply .env implicitly.
	var code int
	stderr := captureStderr(t, func() {
		_ = captureStdout(t, func() {
			code, err = run([]string{"init", "--root", root, "--yes"})
		})
	})
	if err != nil || code != 0 {
		t.Fatalf("run(init --yes) = %d, %v", code, err)
	}
	if strings.Contains(stderr, "n'a pas été lu") || strings.Contains(stderr, "config import-env") {
		t.Fatalf("codebox init must not emit .env warning: %q", stderr)
	}
	if value, present := os.LookupEnv(probeKey); present {
		t.Fatalf(".env must never be applied implicitly, got %s=%q", probeKey, value)
	}

	// Launching `codebox` on an unconfigured project must not warn about .env.
	fresh := initTestProject(t)
	if err := os.WriteFile(filepath.Join(fresh, ".env"), []byte(probeKey+"=from-dotenv\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(fresh); err != nil {
		t.Fatal(err)
	}
	rPipe, wPipe, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatal(pipeErr)
	}
	origStdin := os.Stdin
	os.Stdin = rPipe
	t.Cleanup(func() {
		os.Stdin = origStdin
		_ = rPipe.Close()
		_ = wPipe.Close()
	})
	_ = wPipe.Close()
	stderr = captureStderr(t, func() {
		_ = captureStdout(t, func() {
			_, _ = run([]string{})
		})
	})
	if strings.Contains(stderr, "n'a pas été lu") || strings.Contains(stderr, "config import-env") {
		t.Fatalf("launching unconfigured project must not emit .env warning: %q", stderr)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	// Regular commands on a configured project must stay silent about .env (#561).
	stderr = captureStderr(t, func() {
		_ = captureStdout(t, func() {
			code, err = run([]string{"trust", "status"})
		})
	})
	if err != nil || code != 0 {
		t.Fatalf("run(trust status) = %d, %v", code, err)
	}
	if strings.Contains(stderr, "n'a pas été lu") || strings.Contains(stderr, "config import-env") {
		t.Fatalf("regular commands must not emit .env warning (#561), got: %q", stderr)
	}
}

func TestFirstRunWelcomeWarnsAndDefaultsToAbortInHomeDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	origRun := huhRun
	t.Cleanup(func() { huhRun = origRun })

	var rendered string
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		rendered = ansi.Strip(form.View())
		// Leave the confirm field at its default value (false / Non).
		return nil
	}

	err := firstRunWelcome(home)
	if err == nil {
		t.Fatalf("firstRunWelcome(HOME) must abort when the user keeps the default Non; rendered:\n%s", rendered)
	}
	if !strings.Contains(rendered, "dossier personnel") || !strings.Contains(rendered, "cd ") {
		t.Fatalf("firstRunWelcome(HOME) must warn about home directory and suggest cd into a project:\n%s", rendered)
	}
	if !strings.Contains(err.Error(), "dossier de projet") {
		t.Fatalf("abort error = %q, want French project-directory guidance", err.Error())
	}
}

func TestFirstRunWelcomeAllowsExplicitConfirmInHomeDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	origRun := huhRun
	t.Cleanup(func() { huhRun = origRun })

	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		// Toggle confirm from default Non to Oui and submit.
		_, _ = form.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
		return nil
	}

	if err := firstRunWelcome(home); err != nil {
		t.Fatalf("firstRunWelcome(HOME) with explicit Oui confirmation = %v, want nil", err)
	}
}

func TestFirstRunWelcomeDoesNotWarnInProjectSubdirOfHome(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "mon-projet")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	origRun := huhRun
	t.Cleanup(func() { huhRun = origRun })

	var rendered string
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		rendered = ansi.Strip(form.View())
		return nil
	}

	if err := firstRunWelcome(project); err != nil {
		t.Fatalf("firstRunWelcome(~/mon-projet) = %v, want nil", err)
	}
	if strings.Contains(rendered, "dossier personnel") {
		t.Fatalf("project subdirectory under HOME must not trigger home-dir warning:\n%s", rendered)
	}
}

func TestFirstRunWelcomeWarnsOnRelativeRootInHomeDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(home); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	origRun := huhRun
	t.Cleanup(func() { huhRun = origRun })

	var rendered string
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		rendered = ansi.Strip(form.View())
		return nil
	}

	if err := firstRunWelcome("."); err == nil {
		t.Fatalf("firstRunWelcome(\".\") in HOME must abort on default Non; rendered:\n%s", rendered)
	}
	if !strings.Contains(rendered, "dossier personnel") || !strings.Contains(rendered, "Dossier : ~") {
		t.Fatalf("firstRunWelcome(\".\") in HOME must display ~ and warn:\n%s", rendered)
	}
}

func TestFirstRunWelcomeDisplaysTildeWhenHomeIsSymlinked(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	if err := os.MkdirAll(realHome, 0o755); err != nil {
		t.Fatal(err)
	}
	symHome := filepath.Join(base, "sym-home")
	if err := os.Symlink(realHome, symHome); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Setenv("HOME", symHome)
	t.Setenv("USERPROFILE", symHome)

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(realHome); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	origRun := huhRun
	t.Cleanup(func() { huhRun = origRun })

	var rendered string
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		rendered = ansi.Strip(form.View())
		return nil
	}

	if err := firstRunWelcome("."); err == nil {
		t.Fatalf("firstRunWelcome(\".\") in symlinked HOME must abort on default Non; rendered:\n%s", rendered)
	}
	if !strings.Contains(rendered, "Dossier : ~") || !strings.Contains(rendered, "dossier personnel") {
		t.Fatalf("firstRunWelcome(\".\") in symlinked HOME must display Dossier : ~ and warn:\n%s", rendered)
	}
}

func TestOfferProjectInitAndFirstRunForwardCredentialStore(t *testing.T) {
	setupTestEnv(t)

	// 1. offerProjectInitWithReader must forward parsed.credentialStore to combinedFirstRunFn.
	t.Run("offerProjectInit forwards parsed credentialStore", func(t *testing.T) {
		root := initTestProject(t)
		origCombined := combinedFirstRunFn
		var seen initOptions
		combinedFirstRunFn = func(opts initOptions, _ *bufio.Reader) (int, error) {
			seen = opts
			return 0, nil
		}
		t.Cleanup(func() { combinedFirstRunFn = origCombined })

		configured, code, err := offerProjectInitWithReader(root, parsedArgs{
			action:          "attach",
			credentialStore: "file",
		}, bufio.NewReader(strings.NewReader("")), true)
		if !configured || code != 0 || err != nil {
			t.Fatalf("offerProjectInitWithReader = (%v, %d, %v), want (true, 0, nil)", configured, code, err)
		}
		if seen.CredentialStore != "file" {
			t.Fatalf("combinedFirstRunFn received CredentialStore = %q, want file", seen.CredentialStore)
		}
	})

	// 2. forwardGlobalInitArgs + parseInitArgs preserve --credential-store and reject conflicts.
	t.Run("forwardGlobalInitArgs preserves credential-store", func(t *testing.T) {
		forwarded := forwardGlobalInitArgs(parsedArgs{credentialStore: "file", initArgs: []string{"--yes"}})
		opts, err := parseInitArgs(forwarded)
		if err != nil {
			t.Fatalf("parseInitArgs(%v): %v", forwarded, err)
		}
		if opts.CredentialStore != "file" {
			t.Fatalf("parsed CredentialStore = %q, want file", opts.CredentialStore)
		}
		if _, err := parseInitArgs([]string{"--credential-store", "file", "--credential-store", "keychain"}); err == nil {
			t.Fatal("parseInitArgs must reject conflicting --credential-store values")
		}
	})

	// 3. combinedFirstRun with CredentialStore="file" constructs the file store,
	// scopes credential presence checks to "file", and writes the key to the file store.
	t.Run("combinedFirstRun stores key in requested file store", func(t *testing.T) {
		setupTestEnv(t)
		root := initTestProject(t)
		t.Setenv("OPENAI_COMPATIBLE_API_KEY", "")

		origHuh := wizardHuhFn
		origRun := huhRun
		origPreflight := setupPreflightFn
		origCompleted := setupCompletedFn
		origChoose := firstRunChoosePlatformsFn
		origChooseModels := firstRunChooseModelsFn
		origInit := combinedFirstRunInitFn
		origWithStore := newSetupWizardWithStoreFn
		origPresent := setupCredentialPresentFn
		origGit := hostGitIdentityFn
		t.Cleanup(func() {
			wizardHuhFn = origHuh
			huhRun = origRun
			setupPreflightFn = origPreflight
			setupCompletedFn = origCompleted
			firstRunChoosePlatformsFn = origChoose
			firstRunChooseModelsFn = origChooseModels
			combinedFirstRunInitFn = origInit
			newSetupWizardWithStoreFn = origWithStore
			setupCredentialPresentFn = origPresent
			hostGitIdentityFn = origGit
		})

		wizardHuhFn = func() bool { return true }
		huhRun = func(form *huh.Form) error {
			form.Init()
			_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
			view := ansi.Strip(form.View())
			if strings.Contains(view, "[2/6] Clé OpenAI Compatible") {
				field := form.GetFocusedField()
				field.Focus()
				for _, r := range "sk-first-run-file-key" {
					field.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
				}
			}
			return nil
		}
		setupPreflightFn = func(context.Context) codebox.SetupPreflight {
			return codebox.SetupPreflight{VirtualizationOK: true, DiskOK: true}
		}
		setupCompletedFn = func() (bool, error) { return false, nil }
		hostGitIdentityFn = func() (string, string) { return "Test User", "test@example.com" }
		firstRunChoosePlatformsFn = func(_ []codebox.SetupPlatform, _ *bufio.Reader, _ string) ([]codebox.SetupPlatform, error) {
			return []codebox.SetupPlatform{{
				ID:      "openai-compatible",
				Kind:    string(codebox.ProviderOpenAICompatible),
				Name:    codebox.DefaultOpenAICompatibleName,
				BaseURL: codebox.DefaultOpenAICompatibleBaseURL,
			}}, nil
		}
		firstRunChooseModelsFn = func([]codebox.InferenceProvider, []string, string) ([]string, string, error) {
			return []string{"openai-compatible/gpt-4.1"}, "openai-compatible/gpt-4.1", nil
		}
		combinedFirstRunInitFn = func(initOptions, *bufio.Reader, bool) (int, error) { return 0, nil }

		var seenScope string
		setupCredentialPresentFn = func(ctx context.Context, _ codebox.CredentialKind) bool {
			seenScope, _ = credentialStoreScopeFromContext(ctx)
			return false
		}
		var seenStoreID string
		var seenFallback bool
		newSetupWizardWithStoreFn = func(fs codebox.FS, stateDir, storeID string, fallback bool, _ func(context.Context, string) error, ensure func(context.Context) error) codebox.SetupWizard {
			seenStoreID = storeID
			seenFallback = fallback
			return newSetupWizardWithStore(fs, stateDir, storeID, fallback, func(context.Context, string) error { return nil }, ensure)
		}

		var code int
		var err error
		captureStdout(t, func() {
			code, err = combinedFirstRun(initOptions{
				Root:            root,
				FromLaunch:      true,
				CredentialStore: "file",
				Set:             map[string]bool{"root": true, "credential-store": true},
			}, bufio.NewReader(strings.NewReader("")))
		})
		if code != 0 || err != nil {
			t.Fatalf("combinedFirstRun(CredentialStore=file) = (%d, %v)", code, err)
		}
		if seenStoreID != "file" || !seenFallback {
			t.Fatalf("newSetupWizardWithStoreFn got (storeID=%q, fallback=%v), want (file, true)", seenStoreID, seenFallback)
		}
		if seenScope != "file" {
			t.Fatalf("setupCredentialPresentFn saw scope %q, want file", seenScope)
		}
		got, err := codebox.ReadStoredCredentialFrom(context.Background(), codebox.CredentialKind("openai-compatible:api.openai.com"), "file")
		if err != nil || got != "sk-first-run-file-key" {
			t.Fatalf("file store key = (%q, %v), want (sk-first-run-file-key, nil)", got, err)
		}
	})
}
