package codebox

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// This file composes Pi's managed configuration from the same overlay the
// OpenCode composer uses. The overlay is harness-independent on purpose: it
// describes the inference platforms, the model selection and the project's
// execution inputs, and each harness renders it into its own format. That
// keeps one source of truth for "what the project asked for" and lets a
// harness be added without duplicating the resolution rules (#176).
//
// Pi has no equivalent of OpenCode's final-merge overlay: it reads
// ~/.pi/agent/models.json and ~/.pi/agent/settings.json as plain files, with a
// project-local .pi/settings.json overriding the global one. codebox writes
// the global files inside the guest only; a project's own .pi/ files remain
// the project's business, exactly like a project opencode.jsonc.

// piModelsFile is the models.json document: custom providers and their models.
type piModelsFile struct {
	Providers map[string]piProvider `json:"providers"`
}

// piProvider is one provider entry. Pi 1.x resolves apiKey through "$NAME"
// environment interpolation or a "!command"; codebox always uses the
// environment form that the guest secret delivery already populates. A bare
// name would be treated as a literal key rather than read from the environment.
type piProvider struct {
	BaseURL string    `json:"baseUrl"`
	API     string    `json:"api"`
	APIKey  string    `json:"apiKey"`
	Models  []piModel `json:"models"`
}

// piModel is one model entry. id is what Pi sends to the API, so a curated
// entry carries the API model id and not the display alias.
type piModel struct {
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	Reasoning     bool     `json:"reasoning,omitempty"`
	Input         []string `json:"input,omitempty"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	MaxTokens     int      `json:"maxTokens,omitempty"`
}

// piSettingsFile is the subset of settings.json codebox manages. Pi keeps
// user settings in the same file, so the guest copy is written once at
// preparation time and never rewritten under a running session.
type piSettingsFile struct {
	// EnableInstallTelemetry is disabled: a managed guest is installed by the
	// runtime, not by a user opting in, so the anonymous install ping has no
	// consent behind it. Pi's update check is disabled separately through
	// PI_SKIP_VERSION_CHECK (see PiSkipVersionCheckEnv).
	EnableInstallTelemetry bool `json:"enableInstallTelemetry"`
}

// piAPI is the only API type codebox's managed platforms speak:
// OpenAI-compatible platforms, Mistral AI, and local servers all use Chat
// Completions.
const piAPI = "openai-completions"

// piUnsupportedModels names the curated models a Pi project must not be given
// (#347, decided 2026-11-09). Qwen3 Coder 30B is unreliable in streaming, so
// OpenCode keeps offering it for existing setups while Pi drops it from its
// selectable set.
var piUnsupportedModels = map[string]string{
	"qwen3-coder":                       "Qwen3 Coder 30B est instable en streaming",
	"Qwen/Qwen3-Coder-30B-A3B-Instruct": "Qwen3 Coder 30B est instable en streaming",
}

// PiUnsupportedModelReason reports why a model an overlay selected cannot run
// under Pi, or "" when nothing rules it out. A selection may name the curated
// alias ("openai-compatible/qwen3-coder") or the API model id, so both are
// recognised: the overlay carries aliases and the catalogue answers with ids.
func PiUnsupportedModelReason(selection string) string {
	name := strings.TrimPrefix(strings.TrimSpace(selection), string(ProviderOpenAICompatible)+"/")
	if name == "" {
		return ""
	}
	if reason, ok := piUnsupportedModels[name]; ok {
		return reason
	}
	for _, choice := range DefaultOpenAICompatibleModels() {
		config := choice.ModelConfig()
		if name != config.ModelID {
			continue
		}
		if reason, ok := piUnsupportedModels[config.ID]; ok {
			return reason
		}
	}
	return ""
}

// piOpenAICompatibleRendered reports whether this overlay gets the default
// OpenAI-compatible provider block from o.Models/o.OpenAICompatibleEnabled in
// models.json rather than an explicit custom entry in o.Providers.
func piOpenAICompatibleRendered(o ManagedOverlay) bool {
	if overlayHasProvider(o.Providers, string(ProviderOpenAICompatible)) {
		return false
	}
	return len(o.Models) > 0 || o.OpenAICompatibleEnabled
}

// piDefaultModelRef is the default model an init wizard names for a Pi project
// that selected none, and the one it writes to the manifest. OpenCode falls
// back to the embedded asset's model; Pi has no embedded asset, so the first
// curated default Pi can actually run is taken instead.
func piDefaultModelRef() string {
	return piFallbackModelRef(ManagedOverlay{OpenAICompatibleEnabled: true})
}

// piFallbackModelRef is the model a Pi project starts on when it selected none,
// taken from the models this overlay actually renders (#347 review).
func piFallbackModelRef(o ManagedOverlay) string {
	if !piOpenAICompatibleRendered(o) {
		return ""
	}
	rendered := piOpenAICompatibleModels(o)
	aliases := make([]string, 0, len(rendered))
	present := make(map[string]bool, len(rendered))
	for _, m := range rendered {
		alias := m.ID
		if alias == "" {
			alias = m.ModelID
		}
		if alias == "" || present[alias] {
			continue
		}
		present[alias] = true
		aliases = append(aliases, alias)
	}
	for _, choice := range DefaultOpenAICompatibleModels() {
		if choice.Default && present[choice.OpenCodeID] {
			return choice.Ref()
		}
	}
	if len(aliases) == 0 {
		return ""
	}
	sort.Strings(aliases)
	return string(ProviderOpenAICompatible) + "/" + aliases[0]
}

// piEffectiveOverlay applies Pi's own defaults to the harness-independent
// overlay. The difference from OpenCode is the fallback model.
func piEffectiveOverlay(o ManagedOverlay) ManagedOverlay {
	selected := strings.TrimSpace(o.Model)
	effective := o.EffectiveOverlay()
	if selected == "" {
		if model := piFallbackModelRef(o); model != "" {
			effective.Model = model
		}
	}
	return effective
}

// ComposePiModelsConfig renders the managed overlay as Pi's models.json. The
// document is deterministic (sorted providers, sorted models) because it is
// compared and diffed: the same overlay must always produce the same bytes.
func ComposePiModelsConfig(o ManagedOverlay) (string, error) {
	if selected := strings.TrimSpace(o.Model); selected != "" {
		if reason := PiUnsupportedModelReason(selected); reason != "" {
			return "", fmt.Errorf("%s. Ce modèle est écarté pour Pi : choisissez un autre modèle principal, ou OpenCode", reason)
		}
	}
	o = piEffectiveOverlay(o)
	providers := piProviders(o)
	if len(providers) == 0 {
		return "", fmt.Errorf("aucune plateforme d'inférence à configurer pour Pi")
	}
	if err := validatePiModelPlatform(o, providers); err != nil {
		return "", err
	}
	document := piModelsFile{Providers: providers}
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data) + "\n", nil
}

// validatePiModelPlatform refuses a launch whose selected model belongs to a
// platform this run does not configure.
func validatePiModelPlatform(o ManagedOverlay, providers map[string]piProvider) error {
	ref := strings.TrimSpace(o.Model)
	if ref == "" {
		return nil
	}
	kind, _, ok := strings.Cut(ref, "/")
	if !ok || kind == "" {
		return nil
	}
	if _, configured := providers[kind]; configured {
		return nil
	}
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return fmt.Errorf("le modèle %q appartient à la plateforme %q, qui n'est pas configurée pour ce projet ; plateformes configurées : %s. Choisissez un modèle de l'une d'elles (codebox init --model …), ou retirez le modèle du manifeste pour prendre celui de la plateforme connectée", ref, kind, strings.Join(names, ", "))
}

// piProviders builds the provider blocks of models.json. A platform appears only
// when it has at least one model to advertise: a provider entry with an empty
// model list would give Pi a choice it cannot honour.
func piProviders(o ManagedOverlay) map[string]piProvider {
	providers := map[string]piProvider{}
	if piOpenAICompatibleRendered(o) {
		models := make([]piModel, 0, len(o.Models))
		for _, m := range piOpenAICompatibleModels(o) {
			if entry, ok := piModelFromCurated(m); ok {
				models = append(models, entry)
			}
		}
		if len(models) > 0 {
			sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
			providers[string(ProviderOpenAICompatible)] = piProvider{
				BaseURL: DefaultOpenAICompatibleBaseURL,
				API:     piAPI,
				// The guest secret delivery populates this variable; with the
				// Microsandbox proxy the guest only ever holds the placeholder.
				APIKey: "$" + OpenAICompatibleAPIKeyEnv,
				Models: models,
			}
		}
	}
	for _, provider := range o.Providers {
		if provider.Kind == "" || provider.BaseURL == "" {
			continue
		}
		if provider.APIKeyEnv == "" && !provider.NoKey && provider.Kind != string(ProviderLocal) {
			continue
		}
		models := make([]piModel, 0, len(provider.Models))
		for _, m := range provider.Models {
			id := m.ModelID
			if id == "" {
				id = m.ID
			}
			if id == "" {
				continue
			}
			name := m.Name
			if name == "" {
				name = id
			}
			models = append(models, piModel{
				ID:            id,
				Name:          name,
				Input:         []string{"text"},
				ContextWindow: m.Context,
				MaxTokens:     m.Output,
			})
		}
		if len(models) == 0 {
			continue
		}
		sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
		// Pi hides a custom provider from /model unless apiKey resolves to a
		// non-empty string; for keyless local servers (Ollama, LM Studio,
		// llama.cpp) a literal non-secret token satisfies Pi without reading
		// any guest environment variable.
		apiKey := "local"
		if provider.APIKeyEnv != "" {
			apiKey = "$" + provider.APIKeyEnv
		}
		providers[provider.Kind] = piProvider{
			BaseURL: provider.BaseURL,
			API:     piAPI,
			APIKey:  apiKey,
			Models:  models,
		}
	}
	return providers
}

// piOpenAICompatibleModels resolves the default OpenAI-compatible model set a
// Pi configuration must describe.
func piOpenAICompatibleModels(o ManagedOverlay) []OpenAICompatibleModelConfig {
	configured := o.Models
	if len(configured) == 0 {
		for _, choice := range DefaultOpenAICompatibleModels() {
			if choice.Default {
				configured = append(configured, choice.ModelConfig())
			}
		}
	}
	models := make([]OpenAICompatibleModelConfig, 0, len(configured))
	for _, m := range configured {
		if PiUnsupportedModelReason(m.ID) != "" || PiUnsupportedModelReason(m.ModelID) != "" {
			continue
		}
		models = append(models, m)
	}
	return models
}

// piModelFromCurated maps a curated model to a Pi entry. The curated ID is the
// display alias ("deepseek-v4-flash"); Pi must send the API id, which the
// curated entry carries as ModelID.
func piModelFromCurated(m OpenAICompatibleModelConfig) (piModel, bool) {
	id := m.ModelID
	if id == "" {
		id = m.ID
	}
	if id == "" {
		return piModel{}, false
	}
	name := m.Name
	if name == "" {
		name = m.ID
	}
	inputs := []string{"text"}
	if m.Vision {
		inputs = append(inputs, "image")
	}
	return piModel{
		ID:            id,
		Name:          name,
		Input:         inputs,
		ContextWindow: m.Context,
		MaxTokens:     m.Output,
	}, true
}

// ComposePiSettingsConfig renders the managed Pi settings.json.
func ComposePiSettingsConfig() (string, error) {
	data, err := json.MarshalIndent(piSettingsFile{EnableInstallTelemetry: false}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data) + "\n", nil
}

// piMCPFile is Pi 1.x's native ~/.pi/agent/mcp.json document. Curated remote
// servers are anonymous and carry no headers or credential references. The
// OpenCode-only browser profile is deliberately not rendered here: selecting it
// does not install Chrome in a Pi guest.
type piMCPFile struct {
	MCPServers map[string]piMCPServer `json:"mcpServers"`
}

type piMCPServer struct {
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`
}

// ComposePiMCPConfig renders the curated remote MCP selection in Pi's native
// format. Removed and browser-only ids follow the same inactive-selection rule
// as the existing managed OpenCode overlay.
func ComposePiMCPConfig(ids []string) (string, error) {
	valid, err := ValidateMCPConnectorIDs(ids)
	if err != nil {
		return "", err
	}
	servers := make(map[string]piMCPServer)
	for _, id := range valid {
		connector, ok := mcpCatalogue[id]
		if !ok {
			continue
		}
		servers[connector.Name] = piMCPServer{URL: connector.Endpoint, Enabled: true}
	}
	data, err := json.MarshalIndent(piMCPFile{MCPServers: servers}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data) + "\n", nil
}

// PiModelRef resolves the overlay's model selection to the "provider/id" form
// Pi expects on --model. The overlay carries curated aliases
// ("openai-compatible/deepseek-v4-flash"); Pi has to be given the API id, so
// the curated entry is looked up. An unknown alias is passed through unchanged
// rather than silently replaced: the catalogue is fetched live, and a project
// may legitimately name a model the current catalogue did not list.
func PiModelRef(o ManagedOverlay) string {
	o = piEffectiveOverlay(o)
	selection := strings.TrimSpace(o.Model)
	if selection == "" {
		return ""
	}
	kind, alias, ok := strings.Cut(selection, "/")
	if !ok {
		return selection
	}
	if ProviderKind(kind) == ProviderOpenAICompatible && piOpenAICompatibleRendered(o) {
		for _, m := range piOpenAICompatibleModels(o) {
			if m.ID == alias {
				if m.ModelID != "" {
					return kind + "/" + m.ModelID
				}
				return selection
			}
		}
		return selection
	}
	for _, provider := range o.Providers {
		if provider.Kind != kind {
			continue
		}
		for _, m := range provider.Models {
			if m.ID == alias && m.ModelID != "" {
				return kind + "/" + m.ModelID
			}
		}
	}
	return selection
}

// PiConfigFingerprint digests the managed Pi configuration so a guest can
// report which configuration it actually has on disk. The prep writes it to a
// marker next to the files, and the readiness probe compares the marker to the
// fingerprint the host is currently sending: matching means the guest holds the
// configuration this launch wants, and a mismatch means preparation still has
// to run, even when an older marker and the installed binary already exist.
func PiConfigFingerprint(models, settings, mcp string) string {
	sum := sha256.Sum256([]byte(models + "\x00" + settings + "\x00" + mcp))
	return hex.EncodeToString(sum[:])
}
