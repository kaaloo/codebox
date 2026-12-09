package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// combinedFirstRunInitFn is the project plan/apply seam. Tests replace it to
// verify orchestration without touching a project or the host credential store.
var combinedFirstRunInitFn = initRun
var combinedFirstRunFn = combinedFirstRun

var firstRunChoosePlatformsFn = chooseSetupPlatformsWithTitle
var newSetupWizardFn = newSetupWizard
var newSetupWizardWithStoreFn = newSetupWizardWithStore

// firstRunChooseModelsFn runs the per-project model selection inside step [2/6].
// Tests can stub it independently of setupModelPickerRun when needed.
var firstRunChooseModelsFn = defaultFirstRunChooseModels

func defaultFirstRunChooseModels(providers []codebox.InferenceProvider, current []string, currentDefault string) ([]string, string, error) {
	models, defaultModel, _, err := promptSetupModelsWithPrefix(providers, current, currentDefault, "[2/6]", true)
	return models, defaultModel, err
}

// combinedFirstRun runs the approved six-screen flow: welcome, provider/key &
// models, agent, runtime, skills and MCP. The last four screens belong to
// initRun; GitHub and advanced settings are conditional, not additional
// default steps.
func combinedFirstRun(opts initOptions, in *bufio.Reader) (int, error) {
	if !wizardHuhFn() {
		return 1, fmt.Errorf("le premier parcours interactif utilise un terminal ; en script, fournissez les options nécessaires et --yes, sans réponses sur stdin")
	}
	storeID := strings.TrimSpace(opts.CredentialStore)
	var inv InvocationContext
	var err error
	if opts.Invocation != nil {
		inv, err = opts.Invocation.WithCredentialStore(storeID, false)
		if err != nil {
			return 2, err
		}
	} else {
		inv, err = newInvocation(nil, storeID, false)
		if err != nil {
			return 2, err
		}
	}
	inv, storeErr := inv.ResolveCredentialStore()
	if storeErr != nil {
		return 2, storeErr
	}
	opts.Invocation = &inv
	if storeID == "" {
		storeID = inv.ExplicitStore
	}
	storeScope := inv.StoreScope
	if err := firstRunWelcome(opts.Root); err != nil {
		return 1, err
	}
	fmt.Printf("[1/6] Bienvenue : %s ✅\n", firstRunProjectName(opts.Root))

	ctx := inv.Context(context.Background())
	fs := codebox.DefaultFS
	stateDir := codebox.DefaultStateDir()
	j, err := codebox.ReadSetupJournal(fs, stateDir)
	if err != nil {
		return 1, err
	}
	fallback := j.StoreKind == "file"
	if storeScope != "" {
		fallback = storeScope == "file"
		if j.StoreKind != "" && j.StoreKind != storeScope {
			j.StoreKind = ""
		}
	} else if fallback {
		inv.StoreScope = "file"
		ctx = inv.Context(ctx)
	}
	completed, err := setupCompletedFn()
	if err != nil {
		return 1, err
	}
	if !completed && j.Stage == codebox.StagePreflight && len(j.CredentialKinds) == 0 && j.GitName == "" {
		res := setupPreflightFn(ctx)
		j.Preflight = res
		if res.Fatal {
			fmt.Println("Ce poste ne peut pas exécuter la sandbox de codebox :")
			printPreflight(res)
			_ = codebox.WriteSetupJournal(fs, stateDir, j)
			return 1, fmt.Errorf("installation interrompue : corrigez les points ci-dessus, puis relancez 'codebox'")
		}
		j.Stage = codebox.StageCredential
		if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
			return 1, err
		}
	}

	var w codebox.SetupWizard
	if storeID != "" {
		w = newSetupWizardWithStoreFn(fs, stateDir, storeID, fallback, nil, nil)
	} else {
		w = newSetupWizardFn(fs, stateDir, fallback, nil, nil)
	}
	providersCollected := !opts.Set["providers"]
	anyKeyAdded := false
	dropLocal := false
	var resolvedMachineProviders []codebox.InferenceProvider
	var statsEnabled, statsAsked bool
	if providersCollected {
		current, err := firstRunProviderDefaults(ctx, opts, &j)
		if err != nil {
			return 1, err
		}
		hadLocal := setupPlatformsContain(current, codebox.ProviderLocal)
		var chosen []codebox.SetupPlatform
		if isDefaultFunc(firstRunChoosePlatformsFn, chooseSetupPlatformsWithTitle) {
			chosen, err = chooseSetupPlatformsWithRegistry(inv.Registry, current, in, "[2/6] Provider et clé")
		} else {
			chosen, err = firstRunChoosePlatformsFn(current, in, "[2/6] Provider et clé")
		}
		if err != nil {
			return 1, err
		}
		keyHeader := func(provider codebox.InferenceProvider, fb bool) string {
			return firstRunProviderKeyScreenHeaderWithRegistry(inv.Registry, provider, fb)
		}
		providers, added, err := setupSelectedPlatformStageWithOptions(ctx, w, in, fallback, &j, fs, stateDir, chosen, keyHeader, true)
		if err != nil {
			return 1, err
		}
		anyKeyAdded = added
		j.SetPlatforms(providers)
		if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
			return 1, err
		}
		opts.Providers = providerSettingsOf(providers)
		opts.Set["providers"] = true

		dropLocal = (opts.Set["local-server"] && isClearLocalServerValue(opts.LocalServer)) ||
			(opts.Replace && hadLocal && !providersContain(providers, codebox.ProviderLocal))
		machineProviders := mergeFirstRunMachineProvidersWithOptions(providers, dropLocal)
		resolvedMachineProviders, err = resolveWizardProviders(inv.Registry, machineProviders)
		if err != nil {
			return 1, err
		}
		statsEnabled, statsAsked = codebox.ReadStatsConsent(fs, userSettingsPathOrEmpty())
		if j.StatsConsentAsked {
			statsEnabled, statsAsked = j.StatsEnabled, true
		}
	}

	providerAnswers, err := resolveInitProviders(opts, codebox.InitAnswers{
		Root:                opts.Root,
		Providers:           append([]codebox.ProviderSettings(nil), opts.Providers...),
		LocalServerApproved: providersCollected && providersContain(resolvedMachineProviders, codebox.ProviderLocal),
	})
	if err != nil {
		return 1, err
	}
	opts.Providers = providerAnswers.Providers
	defaultProviders, err := resolveWizardProviders(inv.Registry, opts.Providers)
	if err != nil {
		return 1, err
	}
	modelsPicked := false
	if !opts.Set["model"] {
		defaultModel, defaultErr := firstRunDefaultModelWithContext(ctx, opts.Root, defaultProviders)
		if defaultErr != nil {
			if !opts.Advanced {
				return 1, defaultErr
			}
			fmt.Fprintf(os.Stderr, "Attention : %v\n", defaultErr)
		} else if providersCollected {
			currentModels := firstRunModelDefaults(opts.Root, defaultProviders)
			reuseSavedModels := !anyKeyAdded && !opts.Replace && len(currentModels) > 0 && providersHaveSavedModels(defaultProviders, currentModels)
			if reuseSavedModels {
				opts.Models = currentModels
				opts.Set["models"] = true
				opts.DefaultModel = defaultModel
			} else {
				var chosenModels []string
				var chosenDefault string
				var pickErr error
				if isDefaultFunc(firstRunChooseModelsFn, defaultFirstRunChooseModels) {
					chosenModels, chosenDefault, _, pickErr = promptSetupModelsWithPrefixContext(ctx, defaultProviders, currentModels, defaultModel, "[2/6]", true)
				} else {
					chosenModels, chosenDefault, pickErr = firstRunChooseModelsFn(defaultProviders, currentModels, defaultModel)
				}
				if pickErr != nil {
					if errors.Is(pickErr, huh.ErrUserAborted) {
						return 1, pickErr
					}
					if !opts.Advanced {
						return 1, pickErr
					}
					fmt.Fprintf(os.Stderr, "Attention : %v\n", pickErr)
				} else {
					opts.Models = chosenModels
					opts.Set["models"] = true
					opts.DefaultModel = chosenDefault
					modelsPicked = true
				}
			}
		} else {
			opts.DefaultModel = defaultModel
		}
	}

	if providersCollected {
		existingUS, hasUS := currentUserSettings()
		saveModels := modelsPicked && (!hasUS || (len(existingUS.Models) == 0 && existingUS.DefaultModel == ""))
		saveDefault := ""
		var saveList []string
		if saveModels {
			saveDefault = opts.DefaultModel
			saveList = opts.Models
		} else if dropLocal {
			filtered, reconciledDefault, changed := reconcileUserModelsWithoutLocalWithPrevious(existingUS.Models, existingUS.DefaultModel, existingUS.Providers, providerSettingsOf(resolvedMachineProviders))
			if changed {
				saveModels = true
				saveList = filtered
				saveDefault = reconciledDefault
				if saveDefault == "" && modelsPicked {
					saveDefault = opts.DefaultModel
					if len(saveList) == 0 {
						saveList = opts.Models
					}
				}
			}
		}
		if err := w.SaveSettings(saveDefault, saveList, saveModels, resolvedMachineProviders, statsEnabled, statsAsked); err != nil {
			return 1, err
		}
		if err := firstRunSaveIdentity(w, &j, fs, stateDir); err != nil {
			return 1, err
		}
	}

	activeModel := opts.Model
	if activeModel == "" {
		activeModel = opts.DefaultModel
	}
	fmt.Printf("[2/6] Provider et clé : %s ✅\n", formatFirstRunStep2Summary(defaultProviders, activeModel))

	opts.Combined = true
	code, err := combinedFirstRunInitFn(opts, in, true)
	if err != nil || code != 0 {
		return code, err
	}
	if providersCollected {
		if err := w.CompleteSetup(); err != nil {
			return 1, fmt.Errorf("le projet est configuré, mais l'état final du poste n'a pas pu être écrit : %w", err)
		}
	}
	return 0, nil
}

func firstRunProjectName(root string) string {
	if root == "" {
		root, _ = os.Getwd()
	} else if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	project := filepath.Base(filepath.Clean(root))
	if project == "." || project == string(filepath.Separator) || project == "" {
		return root
	}
	return project
}

func setupPlatformsContain(platforms []codebox.SetupPlatform, kind codebox.ProviderKind) bool {
	for _, p := range platforms {
		if codebox.ProviderKind(p.Kind) == kind {
			return true
		}
	}
	return false
}

func providersHaveSavedModels(providers []codebox.InferenceProvider, saved []string) bool {
	if len(saved) == 0 {
		return false
	}
	for _, provider := range providers {
		found := false
		for _, raw := range saved {
			if _, ok := providerInstanceModelID(raw, provider, providers); ok {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func formatFirstRunStep2Summary(providers []codebox.InferenceProvider, defaultModel string) string {
	names := make([]string, 0, len(providers))
	for _, provider := range providers {
		if strings.TrimSpace(provider.Name) != "" {
			names = append(names, provider.Name)
		} else {
			names = append(names, string(provider.Kind))
		}
	}
	parts := make([]string, 0, 2)
	if len(names) > 0 {
		parts = append(parts, strings.Join(names, ", "))
	}
	if strings.TrimSpace(defaultModel) != "" {
		parts = append(parts, initModelDisplayName(defaultModel))
	}
	if len(parts) == 0 {
		return "configuré"
	}
	return strings.Join(parts, " · ")
}

func firstRunWelcome(root string) error {
	if root == "" {
		root, _ = os.Getwd()
	} else if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	project := filepath.Base(filepath.Clean(root))
	if project == "." || project == string(filepath.Separator) || project == "" {
		project = root
	}
	displayRoot := root
	home, _ := os.UserHomeDir()
	inHome := home != "" && isSameDir(root, home)
	if inHome {
		displayRoot = "~"
	} else if home != "" {
		if rel, ok := relWithinDir(home, root); ok {
			displayRoot = filepath.Join("~", rel)
		}
	}
	if inHome {
		proceed := false
		err := huhRun(huh.NewForm(huh.NewGroup(
			huh.NewConfirm().
				Title("[1/6] Bienvenue dans codebox — dossier personnel (~)").
				Description(fmt.Sprintf("Projet : %s\nDossier : %s\n\nAttention : vous êtes dans votre dossier personnel (~), pas dans un dossier de projet.\nPlacez-vous plutôt dans un dossier de projet ('cd mon-projet && codebox').\n\nContinuer quand même dans %s ?", project, displayRoot, displayRoot)).
				Affirmative("Oui").
				Negative("Non").
				Value(&proceed),
		)))
		if err != nil {
			return err
		}
		if !proceed {
			return fmt.Errorf("configuration annulée : placez-vous dans un dossier de projet (par exemple 'cd mon-projet') puis relancez 'codebox'")
		}
		return nil
	}
	return huhRun(huh.NewForm(huh.NewGroup(
		huh.NewNote().
			Title("[1/6] Bienvenue dans codebox").
			Description(fmt.Sprintf("Projet : %s\nDossier : %s\n\nSix écrans courts configurent le poste si nécessaire, puis ce projet. Les réglages techniques restent disponibles avec 'codebox init --advanced'.\n\nAppuyez sur Entrée pour commencer, ou sur Ctrl+C pour quitter.", project, displayRoot)),
	)))
}

func relWithinDir(base, target string) (string, bool) {
	if rel, err := filepath.Rel(base, target); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel, true
	}
	realBase, errBase := filepath.EvalSymlinks(base)
	realTarget, errTarget := filepath.EvalSymlinks(target)
	if errBase != nil || errTarget != nil {
		return "", false
	}
	rel, err := filepath.Rel(realBase, realTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func isSameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if absA, err := filepath.Abs(a); err == nil {
		a = absA
	}
	if absB, err := filepath.Abs(b); err == nil {
		b = absB
	}
	cleanA := filepath.Clean(a)
	cleanB := filepath.Clean(b)
	if cleanA == cleanB {
		return true
	}
	if infoA, errA := os.Stat(cleanA); errA == nil {
		if infoB, errB := os.Stat(cleanB); errB == nil {
			return os.SameFile(infoA, infoB)
		}
	}
	realA, errA := filepath.EvalSymlinks(cleanA)
	realB, errB := filepath.EvalSymlinks(cleanB)
	return errA == nil && errB == nil && filepath.Clean(realA) == filepath.Clean(realB)
}

// firstRunProviderDefaults seeds a project choice from an interrupted journal,
// then from an existing project manifest, and finally from machine settings.
// Credential values are never read here: only their presence is recorded.
func firstRunProviderDefaults(ctx context.Context, opts initOptions, j *codebox.SetupJournal) ([]codebox.SetupPlatform, error) {
	root := opts.Root
	var settings []codebox.ProviderSettings
	if len(j.Platforms) > 0 {
		settings = j.PlatformSettings()
	}
	fromManifest := false
	if len(settings) == 0 {
		if pc, err := codebox.DiscoverProject(root); err == nil {
			if manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(pc.Root)); err == nil && len(manifest.Providers) > 0 {
				settings = append(settings, manifest.Providers...)
				fromManifest = true
			}
		}
	}
	if fromManifest {
		var userProviders []codebox.ProviderSettings
		if us, ok := currentUserSettings(); ok {
			userProviders = append(userProviders, us.Providers...)
		}
		if opts.Set["local-server"] {
			if isClearLocalServerValue(opts.LocalServer) {
				filteredUser := make([]codebox.ProviderSettings, 0, len(userProviders))
				for _, provider := range userProviders {
					if provider.Kind != codebox.ProviderLocal {
						filteredUser = append(filteredUser, provider)
					}
				}
				userProviders = filteredUser
				filteredSettings := make([]codebox.ProviderSettings, 0, len(settings))
				for _, provider := range settings {
					if provider.Kind != codebox.ProviderLocal {
						filteredSettings = append(filteredSettings, provider)
					}
				}
				settings = filteredSettings
			} else {
				local, err := resolveInitLocalServer(ctx, opts.LocalServer)
				if err != nil {
					return nil, err
				}
				if len(userProviders) == 0 {
					userProviders = codebox.DefaultProviderSettings()
				}
				filtered := make([]codebox.ProviderSettings, 0, len(userProviders)+1)
				for _, provider := range userProviders {
					if provider.Kind != codebox.ProviderLocal {
						filtered = append(filtered, provider)
					}
				}
				userProviders = append(filtered, local)
				filteredSettings := make([]codebox.ProviderSettings, 0, len(settings)+1)
				for _, provider := range settings {
					if provider.Kind != codebox.ProviderLocal {
						filteredSettings = append(filteredSettings, provider)
					}
				}
				settings = append(filteredSettings, local)
			}
		}
		if err := validateWizardProjectProviders(opts.registry(), settings, userProviders); err != nil {
			return nil, fmt.Errorf("la plateforme du projet ne peut pas être approuvée avant de réutiliser un identifiant : %w", err)
		}
	}
	if len(settings) == 0 {
		if us, ok := currentUserSettings(); ok {
			settings = append(settings, us.Providers...)
		}
	}
	providers, err := resolveWizardProviders(opts.registry(), settings)
	if err != nil {
		return nil, err
	}
	platforms := make([]codebox.SetupPlatform, 0, len(providers))
	for _, provider := range providers {
		platforms = append(platforms, setupPlatformOf(provider))
		if provider.NoKey {
			continue
		}
		if setupCredentialPresentFn(ctx, setupProviderStoreKind(provider)) {
			j.CredentialKinds = addCredentialKind(j.CredentialKinds, string(setupProviderStoreKind(provider)))
		}
	}
	return platforms, nil
}

// firstRunModelDefaults seeds the per-project model picker from an existing
// project manifest first, then from compatible machine-level user settings.
// Returning nil triggers fresh provider defaults.
func firstRunModelDefaults(root string, providers []codebox.InferenceProvider) []string {
	filter := func(models []string) []string {
		var out []string
		for _, raw := range models {
			for _, provider := range providers {
				if _, ok := providerInstanceModelID(raw, provider, providers); ok {
					out = append(out, raw)
					break
				}
			}
		}
		return out
	}
	if pc, err := codebox.DiscoverProject(root); err == nil {
		if manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(pc.Root)); err == nil && len(manifest.Models) > 0 {
			if compatible := filter(manifest.Models); len(compatible) > 0 {
				return compatible
			}
		}
	}
	if us, ok := currentUserSettings(); ok && len(us.Models) > 0 {
		if compatible := filter(us.Models); len(compatible) > 0 {
			return compatible
		}
	}
	return nil
}

// firstRunDefaultModel resolves the model recorded in the project manifest.
// Existing compatible defaults win, the default OpenAI-compatible provider
// keeps its built-in default, and custom/Mistral/local providers use their own
// catalogue.
func firstRunDefaultModel(root string, providers []codebox.InferenceProvider) (string, error) {
	return firstRunDefaultModelWithContext(context.Background(), root, providers)
}

func firstRunDefaultModelWithContext(ctx context.Context, root string, providers []codebox.InferenceProvider) (string, error) {
	reg := wizardRegistryFromContext(ctx)
	if pc, err := codebox.DiscoverProject(root); err == nil {
		if manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(pc.Root)); err == nil && manifest.Model != "" {
			for _, provider := range providers {
				if _, ok := providerInstanceModelID(manifest.Model, provider, providers); ok {
					return manifest.Model, nil
				}
			}
		}
	}
	if us, ok := currentUserSettings(); ok && us.DefaultModel != "" {
		for _, provider := range providers {
			if _, ok := providerInstanceModelID(us.DefaultModel, provider, providers); ok {
				return us.DefaultModel, nil
			}
		}
	}
	for _, provider := range providers {
		if isDefaultOpenAICompatibleProvider(provider) {
			if model := defaultSetupModel(); model != "" {
				return model, nil
			}
		}
	}
	for _, provider := range providers {
		if isDefaultOpenAICompatibleProvider(provider) {
			continue
		}
		if us, ok := currentUserSettings(); ok {
			for _, raw := range us.Models {
				if id, ok := providerInstanceModelID(raw, provider, providers); ok {
					return providerInstanceModelRef(provider, id), nil
				}
			}
		}
		models, err := fetchWizardProviderCatalogue(ctx, reg, provider)
		if err != nil {
			return "", fmt.Errorf("aucun modèle par défaut n'a pu être résolu pour %s : son catalogue est indisponible (%w) ; relancez le parcours ou choisissez un modèle avec 'codebox init --advanced'", provider.Name, err)
		}
		if len(models) == 0 {
			return "", fmt.Errorf("aucun modèle n'est disponible sur %s ; choisissez un modèle avec 'codebox init --advanced'", provider.Name)
		}
		for _, model := range models {
			if provider.Kind == codebox.ProviderMistral && model.ID == "mistral-large-latest" {
				return providerInstanceModelRef(provider, model.ID), nil
			}
		}
		for _, model := range models {
			if model.Type != "text-generation" && !(provider.Kind == codebox.ProviderLocal && model.Type == "") {
				continue
			}
			return providerInstanceModelRef(provider, model.ID), nil
		}
		return "", fmt.Errorf("aucun modèle de conversation vérifiable n'est disponible sur %s ; indiquez un modèle explicite avec --model ou 'codebox init --advanced'", provider.Name)
	}
	return "", fmt.Errorf("aucun modèle par défaut n'est disponible pour la plateforme choisie ; choisissez un modèle avec 'codebox init --advanced'")
}

// mergeFirstRunMachineProviders updates the selected provider connections while
// preserving unselected machine connections for other projects. A project
// chooses a subset; it never revokes the other saved provider choices.
func mergeFirstRunMachineProviders(selected []codebox.InferenceProvider) []codebox.ProviderSettings {
	return mergeFirstRunMachineProvidersWithOptions(selected, false)
}

func mergeFirstRunMachineProvidersWithOptions(selected []codebox.InferenceProvider, dropLocal bool) []codebox.ProviderSettings {
	var existing []codebox.ProviderSettings
	if path, err := codebox.UserSettingsPath(); err == nil {
		if _, statErr := os.Stat(path); statErr == nil {
			if us, readErr := codebox.ReadUserSettings(codebox.DefaultFS, path); readErr == nil {
				existing = append(existing, us.Providers...)
				if len(existing) == 0 {
					existing = codebox.DefaultProviderSettings()
				}
			}
		}
	}
	merged := make([]codebox.ProviderSettings, 0, len(existing)+len(selected))
	for _, p := range existing {
		if dropLocal && p.Kind == codebox.ProviderLocal {
			continue
		}
		merged = append(merged, p)
	}
	for _, provider := range selected {
		settings := providerSettingsOf([]codebox.InferenceProvider{provider})[0]
		replaced := false
		for i := range merged {
			mergedID := strings.TrimSpace(merged[i].ID)
			if mergedID == "" {
				mergedID = string(merged[i].Kind)
			}
			if mergedID == settings.ID {
				merged[i] = settings
				replaced = true
				break
			}
		}
		if !replaced {
			merged = append(merged, settings)
		}
	}
	return merged
}

func firstRunProviderKeyScreenHeaderWithRegistry(reg *plugin.Registry, provider codebox.InferenceProvider, fallback bool) string {
	return strings.Replace(providerKeyScreenHeaderWithRegistry(reg, provider, fallback), "[1/3]", "[2/6]", 1)
}

func firstRunSaveIdentity(w codebox.SetupWizard, j *codebox.SetupJournal, fs codebox.FS, stateDir string) error {
	name, email := j.GitName, j.GitEmail
	if us, ok := currentUserSettings(); ok {
		if name == "" {
			name = us.GitName
		}
		if email == "" {
			email = us.GitEmail
		}
	}
	hostName, hostEmail := hostGitIdentityFn()
	if name == "" {
		name = hostName
	}
	if email == "" {
		email = hostEmail
	}
	var fields []huh.Field
	if strings.TrimSpace(name) == "" {
		fields = append(fields, huh.NewInput().Title("Prénom et nom").Value(&name))
	}
	if strings.TrimSpace(email) == "" {
		fields = append(fields, huh.NewInput().Title("Adresse e-mail").Value(&email))
	}
	if err := runSetupIdentityForm(fields); err != nil {
		if errors.Is(err, huh.ErrUserAborted) {
			recordSetupAbandon(stateDir, "identity")
		}
		return err
	}
	if strings.TrimSpace(name) == "" || strings.TrimSpace(email) == "" {
		return fmt.Errorf("le nom et l'adresse e-mail sont nécessaires pour signer les commits")
	}
	if err := w.SaveIdentity(strings.TrimSpace(name), strings.TrimSpace(email)); err != nil {
		return err
	}
	j.GitName, j.GitEmail = strings.TrimSpace(name), strings.TrimSpace(email)
	return codebox.WriteSetupJournal(fs, stateDir, *j)
}
