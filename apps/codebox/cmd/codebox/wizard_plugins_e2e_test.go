package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/url"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// --- Synthetic test plugins (zero CLI switch edits) ---

type syntheticWizardProvider struct {
	id               string
	displayName      string
	description      string
	trustNotice      string
	requiresKey      bool
	requiresHostLoop bool
	fixedEndpoint    bool
	validKey         string
	verifyCalls      *[]string
}

func (p syntheticWizardProvider) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          p.id,
		DisplayName: p.displayName,
		Description: p.description,
		TrustNotice: p.trustNotice,
	}
}

func (p syntheticWizardProvider) Capabilities() plugin.ProviderCapabilities {
	return plugin.ProviderCapabilities{
		MultiInstance:    !p.fixedEndpoint,
		FixedEndpoint:    p.fixedEndpoint,
		RequiresAPIKey:   p.requiresKey,
		RequiresHostLoop: p.requiresHostLoop,
	}
}

func (p syntheticWizardProvider) ConfigFields() []plugin.FieldSpec {
	if p.requiresHostLoop {
		return nil
	}
	return []plugin.FieldSpec{
		{
			Key:      "name",
			Label:    "Nom de la plateforme Acme",
			Kind:     plugin.FieldString,
			Required: true,
		},
		{
			Key:      "baseURL",
			Label:    "URL de base Acme",
			Kind:     plugin.FieldURL,
			Required: true,
			Default:  "https://api.acme.example/v1",
		},
		{
			Key:      "region",
			Label:    "Région souveraine",
			Kind:     plugin.FieldSelect,
			Required: true,
			Default:  "eu-west",
			Options: []plugin.FieldOption{
				{Value: "eu-west", Label: "Europe Ouest"},
				{Value: "eu-central", Label: "Europe Centrale"},
			},
		},
		{
			Key:      "debugHeader",
			Label:    "En-tête avancé",
			Kind:     plugin.FieldString,
			Advanced: true,
		},
		{
			Key:         "apiKey",
			Label:       "Clé API Acme",
			Description: "Créez votre clé sur https://console.acme.example",
			Kind:        plugin.FieldSecret,
			Required:    true,
		},
	}
}

func (p syntheticWizardProvider) Resolve(cfg plugin.ProviderInstanceConfig) (plugin.InferenceEndpoint, error) {
	id := strings.TrimSpace(cfg.ID)
	if id == "" {
		id = p.id
	}
	if p.requiresHostLoop {
		return plugin.InferenceEndpoint{
			InstanceID:   id,
			Kind:         p.id,
			DisplayName:  p.displayName,
			Protocol:     plugin.ProtocolOpenAICompletions,
			HostBaseURL:  "http://localhost:19090/v1",
			LocalPort:    19090,
			RequiresKey:  false,
			GuestBaseURL: "http://host.docker.internal:19090/v1",
		}, nil
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return plugin.InferenceEndpoint{}, fmt.Errorf("URL de base requise pour %s", p.displayName)
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return plugin.InferenceEndpoint{}, fmt.Errorf("URL HTTPS invalide : %q", base)
	}
	if len(cfg.Config) > 0 {
		var parsed struct {
			Region string `json:"region"`
		}
		if err := json.Unmarshal(cfg.Config, &parsed); err != nil {
			return plugin.InferenceEndpoint{}, fmt.Errorf("configuration Acme invalide : %w", err)
		}
		if parsed.Region != "" && parsed.Region != "eu-west" && parsed.Region != "eu-central" {
			return plugin.InferenceEndpoint{}, fmt.Errorf("région Acme inconnue : %q", parsed.Region)
		}
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		name = p.displayName
	}
	return plugin.InferenceEndpoint{
		InstanceID:     id,
		Kind:           p.id,
		DisplayName:    name,
		Protocol:       plugin.ProtocolOpenAICompletions,
		HostBaseURL:    base,
		AllowHosts:     []string{strings.ToLower(u.Hostname())},
		GuestAPIKeyEnv: "ACME_INFERENCE_API_KEY",
		RequiresKey:    p.requiresKey,
		CredentialRef:  strings.TrimSpace(cfg.CredentialRef),
	}, nil
}

func (p syntheticWizardProvider) VerifyCredential(_ context.Context, _ plugin.InferenceEndpoint, apiKey string, _ *http.Client) error {
	if p.verifyCalls != nil {
		*p.verifyCalls = append(*p.verifyCalls, apiKey)
	}
	if p.validKey != "" && apiKey != p.validKey {
		return codebox.RejectedCredentialError{Detail: "HTTP 401"}
	}
	return nil
}

func (p syntheticWizardProvider) ListModels(_ context.Context, _ plugin.InferenceEndpoint, _ string, _ plugin.CatalogCache, _ *http.Client) ([]plugin.ModelSpec, error) {
	return []plugin.ModelSpec{
		{Alias: "acme-code-1", APIModelID: "acme-code-1", Name: "Acme Code 1", Default: true},
	}, nil
}

type syntheticWizardAgent struct {
	id                         string
	displayName                string
	description                string
	requiresFullIsolation      bool
	requiresReliableToolStream bool
}

func (a syntheticWizardAgent) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          a.id,
		DisplayName: a.displayName,
		Description: a.description,
	}
}

func (a syntheticWizardAgent) Capabilities() plugin.AgentCapabilities {
	return plugin.AgentCapabilities{
		SupportedProtocols:         []plugin.WireProtocol{plugin.ProtocolOpenAICompletions},
		RequiresFullIsolation:      a.requiresFullIsolation,
		RequiresReliableToolStream: a.requiresReliableToolStream,
	}
}

func (a syntheticWizardAgent) ConfigFields() []plugin.FieldSpec {
	return []plugin.FieldSpec{
		{
			Key:     "profile",
			Label:   "Profil d'exécution",
			Kind:    plugin.FieldSelect,
			Default: "strict",
			Options: []plugin.FieldOption{
				{Value: "strict", Label: "Strict"},
				{Value: "rapide", Label: "Rapide"},
			},
		},
		{
			Key:      "debug",
			Label:    "Journalisation avancée",
			Kind:     plugin.FieldBool,
			Default:  false,
			Advanced: true,
		},
	}
}

func (a syntheticWizardAgent) ValidateSelection(plugin.AgentRenderInput) error { return nil }
func (a syntheticWizardAgent) DefaultModel([]plugin.InferenceEndpoint) string  { return "" }
func (a syntheticWizardAgent) BuildGuestSpec(plugin.AgentRenderInput) (plugin.AgentGuestSpec, error) {
	return plugin.AgentGuestSpec{}, nil
}
func (a syntheticWizardAgent) DiscoverTrustInputs(string) ([]plugin.TrustInput, error) {
	return nil, nil
}
func (a syntheticWizardAgent) LaunchInteractive(context.Context, plugin.GuestSession, plugin.AgentRenderInput) error {
	return nil
}
func (a syntheticWizardAgent) ACPCommand(plugin.AgentRenderInput) (string, []string, error) {
	return "", nil, nil
}

type syntheticWizardRuntime struct {
	id                   string
	displayName          string
	description          string
	trustNotice          string
	platforms            []string
	workspaceMode        plugin.WorkspaceMode
	secretTransport      plugin.SecretTransportMode
	supportsHostLoopback bool
	installed            bool
	installHint          string
	fields               []plugin.FieldSpec
}

func (r syntheticWizardRuntime) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          r.id,
		DisplayName: r.displayName,
		Description: r.description,
		TrustNotice: r.trustNotice,
		Platforms:   r.platforms,
	}
}

func (r syntheticWizardRuntime) Capabilities() plugin.RuntimeCapabilities {
	return plugin.RuntimeCapabilities{
		WorkspaceMode:        r.workspaceMode,
		SecretTransport:      r.secretTransport,
		SupportsHostLoopback: r.supportsHostLoopback,
	}
}

func (r syntheticWizardRuntime) ConfigFields() []plugin.FieldSpec {
	return r.fields
}

func (r syntheticWizardRuntime) CheckInstalled(context.Context) (bool, string) {
	return r.installed, r.installHint
}

func (r syntheticWizardRuntime) GuestLoopbackURL(port int) (string, error) {
	return fmt.Sprintf("http://host.acme.internal:%d/v1", port), nil
}

func (r syntheticWizardRuntime) Open(plugin.RuntimeOpenSpec) (plugin.RuntimeInstance, error) {
	return nil, errors.New("not used in wizard test")
}

func (r syntheticWizardRuntime) RunningInstances(context.Context) ([]string, error) { return nil, nil }
func (r syntheticWizardRuntime) StopInstance(context.Context, string) error         { return nil }
func (r syntheticWizardRuntime) RevokeCredential(context.Context, plugin.RevokeRequest) (plugin.RevokeResult, error) {
	return plugin.RevokeResult{}, nil
}

type memoryWizardSetupStore struct {
	items map[codebox.CredentialKind]string
}

func (s *memoryWizardSetupStore) Kind() string                 { return "memory-test" }
func (s *memoryWizardSetupStore) Verify(context.Context) error { return nil }
func (s *memoryWizardSetupStore) Put(_ context.Context, kind codebox.CredentialKind, value string) error {
	if s.items == nil {
		s.items = map[codebox.CredentialKind]string{}
	}
	s.items[kind] = value
	return nil
}

func newSyntheticWizardRegistry(t *testing.T, verifyCalls *[]string) *plugin.Registry {
	t.Helper()
	inv, err := newDefaultInvocation()
	if err != nil {
		t.Fatalf("newDefaultInvocation: %v", err)
	}
	reg := inv.Registry
	otherOS := "plan9"
	if goruntime.GOOS == "plan9" {
		otherOS = "windows"
	}

	if err := reg.RegisterProvider(syntheticWizardProvider{
		id:            "acme-inference",
		displayName:   "Acme Inférence",
		description:   "Passerelle IA souveraine Acme",
		trustNotice:   "Clé envoyée uniquement à l'hôte Acme approuvé.",
		requiresKey:   true,
		fixedEndpoint: false,
		validKey:      "acme-valid-token",
		verifyCalls:   verifyCalls,
	}); err != nil {
		t.Fatalf("RegisterProvider(acme-inference): %v", err)
	}
	if err := reg.RegisterProvider(syntheticWizardProvider{
		id:               "acme-local",
		displayName:      "Acme Local",
		description:      "Serveur loopback synthétique",
		requiresKey:      false,
		requiresHostLoop: true,
		fixedEndpoint:    true,
	}); err != nil {
		t.Fatalf("RegisterProvider(acme-local): %v", err)
	}
	if err := reg.RegisterAgent(syntheticWizardAgent{
		id:                         "acme-coder",
		displayName:                "Acme Coder",
		description:                "Agent de développement autonome Acme",
		requiresFullIsolation:      true,
		requiresReliableToolStream: true,
	}); err != nil {
		t.Fatalf("RegisterAgent(acme-coder): %v", err)
	}
	if err := reg.RegisterRuntime(syntheticWizardRuntime{
		id:                   "acme-sandbox",
		displayName:          "Acme Sandbox",
		description:          "Micro-isolation matérielle Acme",
		trustNotice:          "Isolation matérielle Acme activée.",
		platforms:            []string{goruntime.GOOS},
		workspaceMode:        plugin.WorkspaceSealed,
		secretTransport:      plugin.SecretTransportProxy,
		supportsHostLoopback: false,
		installed:            false,
		installHint:          "acme-cli install",
		fields: []plugin.FieldSpec{
			{Key: "pool", Label: "Pool d'exécution", Kind: plugin.FieldString, Default: "default-pool"},
			{Key: "secretToken", Label: "Jeton secret", Kind: plugin.FieldSecret},
		},
	}); err != nil {
		t.Fatalf("RegisterRuntime(acme-sandbox): %v", err)
	}
	if err := reg.RegisterRuntime(syntheticWizardRuntime{
		id:                   "acme-shared",
		displayName:          "Acme Shared",
		description:          "Montage hôte Acme",
		platforms:            []string{goruntime.GOOS},
		workspaceMode:        plugin.WorkspaceMounted,
		secretTransport:      plugin.SecretTransportPlaintext,
		supportsHostLoopback: false,
		installed:            true,
	}); err != nil {
		t.Fatalf("RegisterRuntime(acme-shared): %v", err)
	}
	if err := reg.RegisterRuntime(syntheticWizardRuntime{
		id:                   "acme-other-os",
		displayName:          "Acme Autre OS",
		description:          "Runtime réservé à une autre plateforme",
		platforms:            []string{otherOS},
		workspaceMode:        plugin.WorkspaceSealed,
		secretTransport:      plugin.SecretTransportProxy,
		supportsHostLoopback: false,
		installed:            true,
	}); err != nil {
		t.Fatalf("RegisterRuntime(acme-other-os): %v", err)
	}
	return reg
}

func TestSyntheticProviderSetupWizardEndToEnd(t *testing.T) {
	stateDir, settingsPath := setupTestEnv(t)
	forceLineWizard(t)
	origDetect := detectLocalModelServersFn
	detectLocalModelServersFn = func(context.Context, *http.Client) []codebox.LocalServerCandidate { return nil }
	t.Cleanup(func() { detectLocalModelServersFn = origDetect })

	var verifyCalls []string
	reg := newSyntheticWizardRegistry(t, &verifyCalls)

	// 1. Line-mode picker lists acme-inference and selects it by plugin ID.
	var chosen []codebox.SetupPlatform
	var err error
	out := captureStdout(t, func() {
		chosen, err = chooseSetupPlatformsWithRegistry(reg, nil, bufio.NewReader(strings.NewReader("acme-inference\n")), "[1/3] Plateformes d'inférence")
	})
	if err != nil {
		t.Fatalf("chooseSetupPlatformsWithRegistry(line): %v", err)
	}
	if !strings.Contains(out, "Acme Inférence") || !strings.Contains(out, "Passerelle IA souveraine Acme") {
		t.Fatalf("line platform list omitted synthetic provider metadata:\n%s", out)
	}
	if len(chosen) != 1 || chosen[0].Kind != "acme-inference" {
		t.Fatalf("chosen = %+v, want [acme-inference]", chosen)
	}

	// 2. Huh-mode picker exposes acme-inference in its rendered MultiSelect view.
	origHuhFn, origHuhRun := wizardHuhFn, huhRun
	wizardHuhFn = func() bool { return true }
	var huhView string
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
		huhView = ansi.Strip(form.View())
		return nil
	}
	_, err = chooseSetupPlatformsWithRegistry(reg, []codebox.SetupPlatform{{Kind: "acme-inference"}}, bufio.NewReader(strings.NewReader("")), "[1/3] Plateformes d'inférence")
	wizardHuhFn, huhRun = origHuhFn, origHuhRun
	if err != nil {
		t.Fatalf("chooseSetupPlatformsWithRegistry(huh): %v", err)
	}
	if !strings.Contains(huhView, "Acme Inférence") {
		t.Fatalf("huh platform MultiSelect omitted synthetic provider:\n%s", huhView)
	}

	// 3. Display name, resume confirmation, and key screen header use PluginMeta + FieldSecret.
	if got := setupPlatformDisplayNameWithRegistry(reg, "acme-inference"); got != "Acme Inférence" {
		t.Fatalf("setupPlatformDisplayNameWithRegistry = %q, want Acme Inférence", got)
	}
	origTTY := stdinIsTTYFn
	stdinIsTTYFn = func() bool { return true }
	resumeOut := captureStdout(t, func() {
		keep, rerr := confirmResumePlatformsWithRegistry(reg, chosen, bufio.NewReader(strings.NewReader("c\n")), stateDir)
		if rerr != nil || !keep {
			t.Fatalf("confirmResumePlatformsWithRegistry = (%v, %v), want (true, nil)", keep, rerr)
		}
	})
	stdinIsTTYFn = origTTY
	if !strings.Contains(resumeOut, "Acme Inférence") {
		t.Fatalf("resume screen omitted synthetic DisplayName:\n%s", resumeOut)
	}

	header := providerKeyScreenHeaderWithRegistry(reg, codebox.InferenceProvider{
		ID:      "acme-inference",
		Kind:    "acme-inference",
		Name:    "Acme Prod",
		BaseURL: "https://prod.acme.example/v1",
	}, true)
	for _, want := range []string{
		"[1/3] Clé Acme Prod",
		"Passerelle IA souveraine Acme",
		"URL de base : https://prod.acme.example/v1",
		"Créez votre clé sur https://console.acme.example",
		"Clé envoyée uniquement à l'hôte Acme approuvé.",
	} {
		if !strings.Contains(header, want) {
			t.Fatalf("providerKeyScreenHeaderWithRegistry missing %q:\n%s", want, header)
		}
	}

	// 4. Full setupSelectedPlatformStage: collects ConfigFields (skipping Advanced and
	// FieldSecret), rejects bad key via ProviderPlugin.VerifyCredential, accepts good key,
	// stores under host-bound ref, and writes secret-free v3 user settings.
	forcePipedWizard(t)
	store := &memoryWizardSetupStore{}
	inv := InvocationContext{Registry: reg}
	ctx := inv.Context(context.Background())

	w := codebox.SetupWizard{
		FS:       codebox.DefaultFS,
		StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) {
			return store, nil
		},
		ValidateProvider: func(vctx context.Context, provider codebox.InferenceProvider, key string) codebox.CredentialProbe {
			return validateWizardProviderKey(vctx, wizardRegistryFromContext(vctx), provider, key)
		},
	}
	j := codebox.SetupJournal{SchemaVersion: 1, Stage: codebox.StageCredential}
	// Field prompt order for acme-inference (non-secret, non-advanced):
	// 1) name, 2) baseURL, 3) region (choice "2" -> eu-central),
	// followed by the masked key prompt loop (bad key rejected, then valid key stored).
	lineInput := "Acme Prod\nhttps://prod.acme.example/v1\n2\nacme-bad-token\nacme-valid-token\n"
	var providers []codebox.InferenceProvider
	captureStdout(t, func() {
		providers, err = setupSelectedPlatformStage(ctx, w, bufio.NewReader(strings.NewReader(lineInput)), true, &j, codebox.DefaultFS, stateDir, chosen, func(p codebox.InferenceProvider, fb bool) string {
			return providerKeyScreenHeaderWithRegistry(reg, p, fb)
		})
	})
	if err != nil {
		t.Fatalf("setupSelectedPlatformStage(synthetic): %v", err)
	}
	if len(verifyCalls) != 2 || verifyCalls[0] != "acme-bad-token" || verifyCalls[1] != "acme-valid-token" {
		t.Fatalf("ProviderPlugin.VerifyCredential calls = %v, want [acme-bad-token acme-valid-token]", verifyCalls)
	}
	wantRef := codebox.CredentialKind("acme-inference:prod.acme.example")
	if store.items[wantRef] != "acme-valid-token" {
		t.Fatalf("stored credential at %q = %q, want acme-valid-token (store=%+v)", wantRef, store.items[wantRef], store.items)
	}
	if len(providers) != 1 || providers[0].Kind != "acme-inference" || providers[0].Name != "Acme Prod" || providers[0].BaseURL != "https://prod.acme.example/v1" {
		t.Fatalf("resolved synthetic providers = %+v", providers)
	}
	if strings.Contains(string(providers[0].Config), "acme-valid-token") || strings.Contains(string(providers[0].Config), "apiKey") {
		t.Fatalf("secret leaked into provider Config: %s", string(providers[0].Config))
	}
	var cfg map[string]any
	if err := json.Unmarshal(providers[0].Config, &cfg); err != nil || cfg["region"] != "eu-central" {
		t.Fatalf("synthetic provider Config = %q (err=%v), want region=eu-central", string(providers[0].Config), err)
	}

	if err := w.SaveSettings("acme-inference/acme-code-1", []string{"acme-inference/acme-code-1"}, true, providers, false, false); err != nil {
		t.Fatalf("SaveSettings(synthetic): %v", err)
	}
	saved, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatalf("ReadUserSettings: %v", err)
	}
	if len(saved.Providers) != 1 || saved.Providers[0].Kind != "acme-inference" || saved.Providers[0].CredentialRef != string(wantRef) {
		t.Fatalf("saved synthetic provider settings = %+v", saved.Providers)
	}
}

func TestSyntheticAgentAndRuntimeInitWizardEndToEnd(t *testing.T) {
	setupTestEnv(t)
	reg := newSyntheticWizardRegistry(t, nil)
	inv := InvocationContext{Registry: reg}
	opts := initOptions{
		Invocation: &inv,
		Set:        map[string]bool{},
	}

	// 1. Huh mode: agent picker lists acme-coder and collects its non-advanced FieldSpec;
	// runtime picker lists acme-sandbox & acme-shared, excludes acme-other-os, shows TrustNotice
	// + CheckInstalled hint, and collects acme-sandbox's non-secret FieldSpec.
	origHuhFn, origHuhRun := wizardHuhFn, huhRun
	wizardHuhFn = func() bool { return true }
	t.Cleanup(func() { wizardHuhFn, huhRun = origHuhFn, origHuhRun })

	var agentViews []string
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
		agentViews = append(agentViews, ansi.Strip(form.View()))
		return nil
	}
	answers, err := askHarnessStepHuh(opts, codebox.InitAnswers{Harness: "acme-coder"})
	if err != nil {
		t.Fatalf("askHarnessStepHuh(synthetic): %v", err)
	}
	if len(agentViews) != 2 {
		t.Fatalf("expected 2 Huh forms (agent select + 1 non-advanced field 'profile'), got %d", len(agentViews))
	}
	if !strings.Contains(agentViews[0], "Acme Coder") || !strings.Contains(agentViews[0], "Agent de développement autonome Acme") {
		t.Fatalf("agent Select form omitted synthetic AgentPlugin:\n%s", agentViews[0])
	}
	if !strings.Contains(agentViews[1], "Profil d'exécution") {
		t.Fatalf("agent config form omitted 'profile' FieldSpec:\n%s", agentViews[1])
	}
	var agentCfg map[string]any
	if err := json.Unmarshal(answers.AgentConfig, &agentCfg); err != nil || agentCfg["profile"] != "strict" {
		t.Fatalf("answers.AgentConfig = %q (err=%v), want profile=strict", string(answers.AgentConfig), err)
	}
	if _, hasAdvanced := agentCfg["debug"]; hasAdvanced {
		t.Fatalf("advanced field 'debug' should not be prompted in default init step: %+v", agentCfg)
	}

	var runtimeViews []string
	huhRun = func(form *huh.Form) error {
		form.Init()
		_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
		runtimeViews = append(runtimeViews, ansi.Strip(form.View()))
		return nil
	}
	answers, err = askVMStepHuh(opts, codebox.InitAnswers{Runtime: "acme-sandbox"})
	if err != nil {
		t.Fatalf("askVMStepHuh(synthetic): %v", err)
	}
	if len(runtimeViews) < 2 {
		t.Fatalf("expected runtime select + trust/config forms, got %d", len(runtimeViews))
	}
	if !strings.Contains(runtimeViews[0], "Acme Sandbox") || !strings.Contains(runtimeViews[0], "Acme Shared") {
		t.Fatalf("runtime Select omitted synthetic runtimes:\n%s", runtimeViews[0])
	}
	if strings.Contains(runtimeViews[0], "Acme Autre OS") {
		t.Fatalf("runtime Select failed to filter out unsupported-OS runtime:\n%s", runtimeViews[0])
	}
	if !strings.Contains(runtimeViews[0], "Isolation matérielle Acme activée.") || !strings.Contains(runtimeViews[0], "acme-cli install") {
		t.Fatalf("runtime Select omitted TrustNotice or CheckInstalled hint:\n%s", runtimeViews[0])
	}
	var rtCfg map[string]any
	if err := json.Unmarshal(answers.RuntimeConfig, &rtCfg); err != nil || rtCfg["pool"] != "default-pool" {
		t.Fatalf("answers.RuntimeConfig = %q (err=%v), want pool=default-pool", string(answers.RuntimeConfig), err)
	}
	if _, hasSecret := rtCfg["secretToken"]; hasSecret {
		t.Fatalf("FieldSecret 'secretToken' must never be collected into RuntimeConfig: %+v", rtCfg)
	}

	// 2. Line mode: selecting acme-coder and acme-sandbox collects custom FieldSpecs.
	wizardHuhFn = func() bool { return false }
	lineAnswers := codebox.InitAnswers{}
	captureStdout(t, func() {
		// Agent: "acme-coder", then FieldSelect profile choice "2" ("rapide").
		lineAnswers, err = askHarnessStepLine(bufio.NewReader(strings.NewReader("acme-coder\n2\n")), opts, lineAnswers)
	})
	if err != nil {
		t.Fatalf("askHarnessStepLine(synthetic): %v", err)
	}
	if lineAnswers.Harness != "acme-coder" {
		t.Fatalf("line Harness = %q, want acme-coder", lineAnswers.Harness)
	}
	if err := json.Unmarshal(lineAnswers.AgentConfig, &agentCfg); err != nil || agentCfg["profile"] != "rapide" {
		t.Fatalf("line AgentConfig = %q, want profile=rapide", string(lineAnswers.AgentConfig))
	}
	captureStdout(t, func() {
		// Runtime: "acme-sandbox", then FieldString pool "gpu-eu".
		lineAnswers, err = askVMStepLine(bufio.NewReader(strings.NewReader("acme-sandbox\ngpu-eu\n")), opts, lineAnswers)
	})
	if err != nil {
		t.Fatalf("askVMStepLine(synthetic): %v", err)
	}
	if lineAnswers.Runtime != "acme-sandbox" {
		t.Fatalf("line Runtime = %q, want acme-sandbox", lineAnswers.Runtime)
	}
	if err := json.Unmarshal(lineAnswers.RuntimeConfig, &rtCfg); err != nil || rtCfg["pool"] != "gpu-eu" {
		t.Fatalf("line RuntimeConfig = %q, want pool=gpu-eu", string(lineAnswers.RuntimeConfig))
	}

	// 3. Capability-driven validation (isolation, unreliable tool stream, loopback, GitHub).
	if err := wizardValidateIsolationChoice(reg, "backend", lineAnswers); err == nil || !strings.Contains(err.Error(), "Acme Coder") {
		t.Fatalf("expected RequiresFullIsolation refusal naming Acme Coder, got %v", err)
	}
	if _, err := validateInitModelInputForProvidersWithRegistry(context.Background(), reg, t.TempDir(), nil, "openai-compatible/qwen3-coder", "acme-coder"); err == nil || !strings.Contains(err.Error(), "Acme Coder") {
		t.Fatalf("expected RequiresReliableToolStream refusal naming Acme Coder, got %v", err)
	}
	if wizardRuntimeSupportsHostLoopback(reg, "acme-sandbox") {
		t.Fatal("acme-sandbox declares SupportsHostLoopback=false")
	}
	if err := validateInitOptions(initOptions{
		Invocation:  &inv,
		Runtime:     "acme-sandbox",
		LocalServer: "11434",
		Set:         map[string]bool{"runtime": true, "local-server": true},
	}); err == nil || !strings.Contains(err.Error(), "Acme Sandbox") {
		t.Fatalf("expected loopback refusal naming Acme Sandbox, got %v", err)
	}
	if !wizardRuntimeSupportsGitHubWorkflow(reg, "acme-sandbox") {
		t.Fatal("acme-sandbox (WorkspaceSealed + SecretTransportProxy) should support GitHub workflow")
	}
	if wizardRuntimeSupportsGitHubWorkflow(reg, "acme-shared") {
		t.Fatal("acme-shared (WorkspaceMounted) must not support GitHub workflow")
	}

	// 4. InitWizard{Registry: reg}.Plan & Apply: capability checks, review text, and v9 manifest persistence.
	projectRoot := t.TempDir()
	wizard := codebox.InitWizard{Registry: reg}

	if _, err := wizard.Plan(codebox.InitAnswers{
		Root:      projectRoot,
		Runtime:   "acme-sandbox",
		Harness:   "acme-coder",
		Providers: []codebox.ProviderSettings{{Kind: "acme-local"}},
	}); err == nil || !strings.Contains(err.Error(), "Acme Sandbox") {
		t.Fatalf("InitWizard.Plan should reject RequiresHostLoop provider on acme-sandbox, got %v", err)
	}

	if _, err := wizard.Plan(codebox.InitAnswers{
		Root:           projectRoot,
		Runtime:        "acme-shared",
		Harness:        "acme-coder",
		GitHubWorkflow: true,
		GitHubRemote:   codebox.GitHubRemote{URL: "https://github.com/org/repo.git", Repo: "org/repo"},
	}); err == nil || !strings.Contains(err.Error(), "Acme Shared") {
		t.Fatalf("InitWizard.Plan should reject GitHub workflow on mounted acme-shared runtime, got %v", err)
	}

	plan, err := wizard.Plan(codebox.InitAnswers{
		Root:          projectRoot,
		Runtime:       "acme-sandbox",
		RuntimeConfig: lineAnswers.RuntimeConfig,
		Harness:       "acme-coder",
		AgentConfig:   lineAnswers.AgentConfig,
		Isolation:     codebox.IsolationFull,
		Model:         "acme-inference/acme-code-1",
		Providers: []codebox.ProviderSettings{
			{
				ID:            "acme-inference",
				Kind:          "acme-inference",
				Name:          "Acme Prod",
				BaseURL:       "https://prod.acme.example/v1",
				CredentialRef: "acme-inference:prod.acme.example",
				Config:        json.RawMessage(`{"region":"eu-central"}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("InitWizard.Plan(synthetic): %v", err)
	}
	interactiveReview := codebox.FormatInteractiveInitReview(plan)
	if !strings.Contains(interactiveReview, "Acme Sandbox") || !strings.Contains(interactiveReview, "Acme Coder") {
		t.Fatalf("FormatInteractiveInitReview omitted synthetic plugin DisplayNames:\n%s", interactiveReview)
	}
	fullReview := codebox.FormatInitReview(plan)
	if !strings.Contains(fullReview, "copie filtrée du projet") {
		t.Fatalf("FormatInitReview misclassified sealed synthetic runtime as mounted:\n%s", fullReview)
	}
	if err := wizard.Apply(plan, false); err != nil {
		t.Fatalf("InitWizard.Apply(synthetic): %v", err)
	}

	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		t.Fatalf("ReadProjectManifest: %v", err)
	}
	if manifest.Runtime != "acme-sandbox" || manifest.Harness != "acme-coder" {
		t.Fatalf("manifest runtime/agent = (%q, %q), want (acme-sandbox, acme-coder)", manifest.Runtime, manifest.Harness)
	}
	if err := json.Unmarshal(manifest.RuntimeConfig, &rtCfg); err != nil || rtCfg["pool"] != "gpu-eu" {
		t.Fatalf("manifest RuntimeConfig = %q, want pool=gpu-eu", string(manifest.RuntimeConfig))
	}
	if err := json.Unmarshal(manifest.AgentConfig, &agentCfg); err != nil || agentCfg["profile"] != "rapide" {
		t.Fatalf("manifest AgentConfig = %q, want profile=rapide", string(manifest.AgentConfig))
	}
	if len(manifest.Providers) != 1 || manifest.Providers[0].Kind != "acme-inference" || manifest.Providers[0].CredentialRef != "acme-inference:prod.acme.example" {
		t.Fatalf("manifest Providers = %+v", manifest.Providers)
	}
}

func TestSyntheticPluginsNonInteractiveInitCmdEndToEnd(t *testing.T) {
	_, settingsPath := setupTestEnv(t)
	origTTY := initTTYFn
	initTTYFn = func() bool { return false }
	t.Cleanup(func() { initTTYFn = origTTY })
	origHost := detectHostResourcesFn
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 8, MemoryMB: 16384}, nil
	}
	t.Cleanup(func() { detectHostResourcesFn = origHost })

	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		Providers: []codebox.ProviderSettings{
			{
				ID:            "acme-inference",
				Kind:          "acme-inference",
				Name:          "Acme Prod",
				BaseURL:       "https://prod.acme.example/v1",
				CredentialRef: "acme-inference:prod.acme.example",
				Config:        json.RawMessage(`{"region":"eu-west"}`),
			},
		},
	}); err != nil {
		t.Fatalf("WriteUserSettings: %v", err)
	}

	reg := newSyntheticWizardRegistry(t, nil)
	inv := InvocationContext{Registry: reg}
	projectRoot := t.TempDir()

	var code int
	var err error
	captureStdout(t, func() {
		code, err = initCmdWithInvocation(inv, []string{
			"--root", projectRoot,
			"--runtime", "acme-sandbox",
			"--agent", "acme-coder",
			"--provider", "acme-inference",
			"--model", "acme-inference/acme-code-1",
			"--yes",
		})
	})
	if err != nil || code != 0 {
		t.Fatalf("initCmdWithInvocation(synthetic) = (%d, %v), want (0, nil)", code, err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		t.Fatalf("ReadProjectManifest: %v", err)
	}
	if manifest.Runtime != "acme-sandbox" || manifest.Harness != "acme-coder" || len(manifest.Providers) != 1 || manifest.Providers[0].Kind != "acme-inference" {
		t.Fatalf("non-interactive init manifest = %+v", manifest)
	}
}

// TestWizardFilesRouteProviderAndSelectionThroughRegistry prevents regressions
// back to hardcoded provider resolvers or plugin-kind switches in the wizard
// entry points.
func TestWizardFilesRouteProviderAndSelectionThroughRegistry(t *testing.T) {
	wizardFiles := []string{"setup.go", "huh_ui.go", "init.go", "first_run.go"}
	forbiddenCalls := map[string]bool{
		"ResolveProviders":         true,
		"ValidateProjectProviders": true,
	}
	noSwitchFuncs := map[string]bool{
		"chooseSetupPlatformsWithRegistry": true,
		"setupPlatformDisplayName":         true,
		"askHarnessStepHuh":                true,
		"askVMStepHuh":                     true,
		"askHarnessStepLine":               true,
		"askVMStepLine":                    true,
		"initHarnessDisplayName":           true,
		"initRuntimeDisplayName":           true,
		"gitHubAvailableForRuntime":        true,
	}

	fset := token.NewFileSet()
	for _, name := range wizardFiles {
		file, err := parser.ParseFile(fset, filepath.Clean(name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "codebox" && forbiddenCalls[sel.Sel.Name] {
							pos := fset.Position(call.Pos())
							t.Errorf("%s:%d (%s): direct codebox.%s call; use registry-backed wizard helpers in wizard_plugins.go", name, pos.Line, fn.Name.Name, sel.Sel.Name)
						}
					}
				}
				if noSwitchFuncs[fn.Name.Name] {
					if sw, ok := n.(*ast.SwitchStmt); ok && sw.Tag != nil {
						pos := fset.Position(sw.Pos())
						t.Errorf("%s:%d (%s): hardcoded switch in plugin-driven wizard function; query plugin.Registry instead", name, pos.Line, fn.Name.Name)
					}
				}
				return true
			})
		}
	}
}
