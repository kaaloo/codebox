package codebox

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/assets"
)

// OpenCodeVersion is the managed v2 CLI release (npm package @opencode/cli).
const OpenCodeVersion = "2.4.1"

var (
	guestPrepScript        = mustAsset("guest-prep.sh")
	piGuestPrepScript      = mustAsset("pi-guest-prep.sh")
	browserGuestPrepScript = mustAsset("browser-guest-prep.sh")
	opencodeConfigContent  = mustAsset("opencode-config.json")
)

func mustAsset(name string) string {
	data, err := assets.Read(name)
	if err != nil {
		panic(fmt.Sprintf("codebox : ressource embarquée %s manquante : %v", name, err))
	}
	return string(data)
}

// This file implements the P10 OpenCode configuration composer. Per
// docs/decisions/2026-09-23-opencode-configuration-contract.md (D-001):
//
//   - OPENCODE_CONFIG_CONTENT is OpenCode's official final-merge mechanism:
//     the inline content deep-merges on top of the user global and project
//     configs, so the managed overlay must carry ONLY managed fields.
//   - OpenCode silently ignores unknown top-level keys, so codebox must
//     detect managed-field conflicts itself, before overriding user settings.
//   - User JSONC files are never rewritten; the managed layer lives in the
//     inline overlay exclusively.

// ManagedOverlay is the set of OpenCode configuration fields codebox
// manages. Only these fields may appear in the overlay: every field placed
// here overrides the same field from the project and user configs (final
// merge wins), so an unconsidered addition silently disables user settings.
// Selected curated MCP entries are added separately by the catalogue.
type ManagedOverlay struct {
	// Model is the effective model ("provider/model-id"). Empty keeps the
	// embedded default.
	Model string
	// Models replaces the managed default OpenAI-compatible provider model map
	// when non-empty.
	Models []OpenAICompatibleModelConfig
	// Providers describes explicit managed inference platforms (Mistral AI,
	// custom OpenAI-compatible endpoints, or local servers). When both Models
	// and Providers are empty, the embedded OpenAI-compatible configuration is
	// used unchanged.
	Providers []ProviderOverlay
	// OpenAICompatibleEnabled records that the default OpenAI-compatible
	// platform is connected. When another provider is present and this is
	// false, the embedded openai-compatible block is removed: advertising
	// models whose key is not bound in the guest would produce broken choices.
	OpenAICompatibleEnabled bool
	// MCPConnectors selects managed remote and guest-local entries. User-owned
	// entries with other names remain untouched.
	MCPConnectors []string
	// AllowWebTools enables OpenCode's webfetch and websearch permissions for
	// temporary elevated --network=open sessions (#552). False keeps both denied.
	AllowWebTools bool
}

// ProviderModelConfig is one model exposed by a managed provider overlay.
type ProviderModelConfig struct {
	ID      string `json:"id"`
	ModelID string `json:"modelID,omitempty"`
	Name    string `json:"name"`
	Context int    `json:"context,omitempty"`
	Output  int    `json:"output,omitempty"`
}

// ProviderOverlay is a fully described managed provider: the OpenCode
// provider key, its endpoint and the environment variable holding the key.
// The credential value itself never enters the overlay.
type ProviderOverlay struct {
	Kind      string                `json:"kind"`
	Name      string                `json:"name"`
	BaseURL   string                `json:"baseURL"`
	APIKeyEnv string                `json:"apiKeyEnv"`
	NoKey     bool                  `json:"noKey,omitempty"`
	Models    []ProviderModelConfig `json:"models"`
}

// OpenAICompatibleModelConfig is one curated model exposed by the default
// OpenAI-compatible provider.
type OpenAICompatibleModelConfig struct {
	ID          string         `json:"id"`
	ModelID     string         `json:"modelID,omitempty"`
	Name        string         `json:"name"`
	Context     int            `json:"context,omitempty"`
	Output      int            `json:"output,omitempty"`
	RequestBody map[string]any `json:"requestBody,omitempty"`
	Vision      bool           `json:"vision,omitempty"`
}

// overlayHasProvider reports whether providers explicitly declares kind.
func overlayHasProvider(providers []ProviderOverlay, kind string) bool {
	for _, p := range providers {
		if p.Kind == kind && len(p.Models) > 0 {
			return true
		}
	}
	return false
}

// opencodeManagedField describes one top-level field the overlay may set.
type opencodeManagedField struct {
	name  string
	value func(o ManagedOverlay) string
}

// managedOverlayFields lists the scalar managed fields in a stable order.
// Curated MCP entries are checked separately against the connector catalogue.
var managedOverlayFields = []opencodeManagedField{
	{"model", func(o ManagedOverlay) string { return o.Model }},
}

// EffectiveOverlay returns the overlay with defaults applied: the embedded
// model (or first configured provider model) when none is chosen.
func (o ManagedOverlay) EffectiveOverlay() ManagedOverlay {
	if o.Model == "" {
		o.Model = o.firstProviderModel()
	}
	return o
}

// firstProviderModel is the fallback model when nothing is selected: the
// embedded OpenAI-compatible default when default models are in use, otherwise
// the first model of the first configured platform.
func (o ManagedOverlay) firstProviderModel() string {
	if (len(o.Models) > 0 && !overlayHasProvider(o.Providers, string(ProviderOpenAICompatible))) || len(o.Providers) == 0 {
		return defaultOpencodeModel
	}
	for _, p := range o.Providers {
		for _, m := range p.Models {
			return p.Kind + "/" + m.ID
		}
	}
	return defaultOpencodeModel
}

// defaultOpencodeModel mirrors assets/opencode-config.json's "model" field.
// The embedded asset stays the baseline; this constant is what the composer
// writes when the user selected nothing.
const defaultOpencodeModel = "openai-compatible/gpt-4.1"

// ComposeConfigContent builds the full OPENCODE_CONFIG_CONTENT from the
// embedded base and the managed overlay by deep-merging them host-side: the
// base's provider block and permissions survive, and the overlay's managed
// fields override their base counterparts. This keeps one document (no
// reliance on OpenCode parsing multiple concatenated documents) while the
// project and user configs still merge underneath at load time.
func ComposeConfigContent(o ManagedOverlay) (string, error) {
	effective := o.EffectiveOverlay()
	var base map[string]any
	if err := json.Unmarshal([]byte(opencodeConfigContent), &base); err != nil {
		return "", fmt.Errorf("analyse de la configuration OpenCode embarquée : %w", err)
	}
	overlayJSON, err := renderOverlayJSON(effective)
	if err != nil {
		return "", err
	}
	var overlay map[string]any
	if err := json.Unmarshal([]byte(overlayJSON), &overlay); err != nil {
		return "", fmt.Errorf("analyse de la surcouche générée : %w", err)
	}
	// The embedded base always carries a default openai-compatible provider.
	// Remove it whenever other providers are configured without default
	// openai-compatible enabled, or whenever an explicit openai-compatible
	// provider overlay replaces it (e.g. a custom endpoint such as Scaleway).
	hasExplicitOpenAICompat := overlayHasProvider(o.Providers, string(ProviderOpenAICompatible))
	if hasExplicitOpenAICompat || (!o.OpenAICompatibleEnabled && len(o.Providers) > 0) {
		if provider, ok := base["providers"].(map[string]any); ok {
			delete(provider, string(ProviderOpenAICompatible))
		}
	} else if len(o.Models) > 0 {
		provider, _ := base["providers"].(map[string]any)
		openAICompat, _ := provider[string(ProviderOpenAICompatible)].(map[string]any)
		if openAICompat != nil {
			openAICompat["models"] = map[string]any{}
		}
	}
	merged := deepMergeMaps(base, overlay)
	merged["permissions"] = applyWebToolsPermissions(merged["permissions"], effective.AllowWebTools)
	merged["policies"] = managedProviderPolicies(merged["providers"])
	out, err := json.Marshal(merged)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// applyWebToolsPermissions enforces webfetch and websearch permission effects
// according to the active network mode: denied by default (#552), allowed only
// when explicitly running in an elevated open-network session.
func applyWebToolsPermissions(raw any, allow bool) any {
	effect := "deny"
	if allow {
		effect = "allow"
	}
	list, ok := raw.([]any)
	if !ok {
		return raw
	}
	out := make([]any, 0, len(list)+2)
	sawFetch, sawSearch := false, false
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			out = append(out, item)
			continue
		}
		cloned := make(map[string]any, len(entry))
		for k, v := range entry {
			cloned[k] = v
		}
		switch cloned["action"] {
		case "webfetch":
			cloned["effect"] = effect
			sawFetch = true
		case "websearch":
			cloned["effect"] = effect
			sawSearch = true
		}
		out = append(out, cloned)
	}
	if !sawFetch {
		out = append(out, map[string]any{"action": "webfetch", "resource": "*", "effect": effect})
	}
	if !sawSearch {
		out = append(out, map[string]any{"action": "websearch", "resource": "*", "effect": effect})
	}
	return out
}

// managedProviderPolicies restricts OpenCode to the providers configured by
// codebox and blocks unmanaged /connect provider onboarding (#523).
func managedProviderPolicies(rawProviders any) []map[string]any {
	providers, _ := rawProviders.(map[string]any)
	ids := make([]string, 0, len(providers))
	for id := range providers {
		if strings.TrimSpace(id) != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	policies := make([]map[string]any, 0, len(ids)+2)
	policies = append(policies, map[string]any{
		"action":   "provider.use",
		"resource": "*",
		"effect":   "deny",
	})
	for _, id := range ids {
		policies = append(policies, map[string]any{
			"action":   "provider.use",
			"resource": id,
			"effect":   "allow",
		})
	}
	policies = append(policies, map[string]any{
		"action":   "integration.connect",
		"resource": "*",
		"effect":   "deny",
	})
	return policies
}

// deepMergeMaps merges src over dst recursively, map values merging and all
// other values replacing. Neither input is mutated.
func deepMergeMaps(dst, src map[string]any) map[string]any {
	out := make(map[string]any, len(dst)+len(src))
	for k, v := range dst {
		out[k] = v
	}
	for k, v := range src {
		if srcMap, ok := v.(map[string]any); ok {
			if dstMap, ok := out[k].(map[string]any); ok {
				out[k] = deepMergeMaps(dstMap, srcMap)
				continue
			}
		}
		out[k] = v
	}
	return out
}

// completeModelLimit returns an OpenCode limit only when both values are
// known. OpenCode rejects a partial limit object; unknown metadata therefore
// omits the whole object and leaves OpenCode's defaults in effect.
func completeModelLimit(context, output int) map[string]any {
	if context <= 0 || output <= 0 {
		return nil
	}
	return map[string]any{"context": context, "output": output}
}

// renderOverlayJSON renders the managed overlay as the JSON injected into
// OPENCODE_CONFIG_CONTENT. It carries managed fields ONLY — the provider
// block, permissions and schema come from the embedded asset, which remains
// the base configuration; this overlay merges on top of it.
func renderOverlayJSON(o ManagedOverlay) (string, error) {
	fields := map[string]any{}
	for _, f := range managedOverlayFields {
		if v := f.value(o); v != "" {
			fields[f.name] = v
		}
	}
	if len(o.Models) > 0 && !overlayHasProvider(o.Providers, string(ProviderOpenAICompatible)) {
		models := make(map[string]any, len(o.Models))
		for _, model := range o.Models {
			definition := map[string]any{"name": model.Name}
			if model.ModelID != "" {
				definition["modelID"] = model.ModelID
			}
			inputs := []string{"text"}
			if model.Vision {
				inputs = append(inputs, "image")
			}
			definition["capabilities"] = map[string]any{
				"tools":  true,
				"input":  inputs,
				"output": []string{"text"},
			}
			if limit := completeModelLimit(model.Context, model.Output); limit != nil {
				definition["limit"] = limit
			}
			if len(model.RequestBody) > 0 {
				definition["body"] = model.RequestBody
			}
			models[model.ID] = definition
		}
		fields["providers"] = map[string]any{string(ProviderOpenAICompatible): map[string]any{"models": models}}
	}
	if len(o.Providers) > 0 {
		providers, _ := fields["providers"].(map[string]any)
		if providers == nil {
			providers = map[string]any{}
		}
		for _, provider := range o.Providers {
			if provider.Kind == "" || len(provider.Models) == 0 {
				continue
			}
			models := make(map[string]any, len(provider.Models))
			for _, model := range provider.Models {
				if model.ID == "" {
					continue
				}
				name := model.Name
				if name == "" {
					name = model.ID
				}
				definition := map[string]any{
					"name": name,
					"capabilities": map[string]any{
						"tools":  true,
						"input":  []string{"text"},
						"output": []string{"text"},
					},
				}
				if model.ModelID != "" {
					definition["modelID"] = model.ModelID
				}
				if limit := completeModelLimit(model.Context, model.Output); limit != nil {
					definition["limit"] = limit
				}
				models[model.ID] = definition
			}
			if len(models) == 0 {
				continue
			}
			settings := map[string]any{
				"baseURL": provider.BaseURL,
			}
			if provider.APIKeyEnv != "" {
				settings["apiKey"] = "{env:" + provider.APIKeyEnv + "}"
			}
			providers[provider.Kind] = map[string]any{
				"package":  "@ai-sdk/openai-compatible",
				"name":     provider.Name,
				"settings": settings,
				"models":   models,
			}
		}
		if len(providers) > 0 {
			fields["providers"] = providers
		}
	}
	if len(o.MCPConnectors) > 0 {
		mcp, err := managedMCPOverlay(o.MCPConnectors)
		if err != nil {
			return "", err
		}
		fields["mcp"] = mcp
	}
	// Stable key order: the content travels through env files sourced by
	// shells and is diffed in tests; a canonical form avoids noise.
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("{")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return "", err
		}
		vb, err := json.Marshal(fields[k])
		if err != nil {
			return "", err
		}
		b.Write(kb)
		b.WriteString(":")
		b.Write(vb)
	}
	b.WriteString("}")
	return b.String(), nil
}

// ConfigConflict is one managed field set differently by the project config.
// The project value is the one OpenCode would otherwise use; the overlay
// wins by design (final merge), so the conflict is surfaced, not silently
// applied.
type ConfigConflict struct {
	Field        string
	ProjectValue string
	ManagedValue string
}

// DetectOverlayConflicts compares the managed overlay against a parsed
// project config (any JSON object; JSONC is pre-stripped by the caller). A
// conflict exists when the project sets a managed field to a different value
// than the overlay: the final-merge semantics mean the overlay would
// silently override the project. Unknown top-level keys are ignored —
// OpenCode ignores them too, and they are the user's to manage.
func DetectOverlayConflicts(project map[string]any, overlay ManagedOverlay) []ConfigConflict {
	overlay = overlay.EffectiveOverlay()
	var conflicts []ConfigConflict
	for _, f := range managedOverlayFields {
		managed := f.value(overlay)
		if managed == "" {
			continue
		}
		raw, present := project[f.name]
		if !present {
			continue
		}
		projectValue, ok := raw.(string)
		if !ok {
			// A non-string value in a string field is a project misshape the
			// overlay would replace; report it with its raw JSON.
			rawJSON, _ := json.Marshal(raw)
			projectValue = string(rawJSON)
		}
		if projectValue != managed {
			conflicts = append(conflicts, ConfigConflict{
				Field:        f.name,
				ProjectValue: projectValue,
				ManagedValue: managed,
			})
		}
	}
	managedMCP, err := managedMCPOverlay(overlay.MCPConnectors)
	if err == nil {
		projectMCP, _ := project["mcp"].(map[string]any)
		if native, ok := projectMCP["servers"].(map[string]any); ok {
			projectMCP = deepMergeMaps(projectMCP, native)
		}
		for name, managed := range managedMCP {
			if projectValue, exists := projectMCP[name]; exists && canonicalMCPEntry(projectValue) != canonicalMCPEntry(managed) {
				conflicts = append(conflicts, ConfigConflict{Field: "mcp." + name, ProjectValue: canonicalMCPEntry(projectValue), ManagedValue: canonicalMCPEntry(managed)})
			}
		}
	}
	return conflicts
}

// FormatConflicts renders the conflict list as user-facing lines, one per
// field, with both values named. The overlay still wins (final merge), so
// the message states that rather than implying the project was preserved.
func FormatConflicts(conflicts []ConfigConflict) string {
	if len(conflicts) == 0 {
		return ""
	}
	sorted := append([]ConfigConflict(nil), conflicts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Field < sorted[j].Field })
	var lines []string
	for _, c := range sorted {
		lines = append(lines, fmt.Sprintf("  %s : project=%s, codebox=%s (la valeur codebox l'emporte ; alignez le champ du projet ou modifiez la sélection gérée)", c.Field, c.ProjectValue, c.ManagedValue))
	}
	return strings.Join(lines, "\n")
}

// OpenCodeDisableUpdateEnv turns off OpenCode's update check in a process.
//
// The managed guest CLI and host connection client must remain on the tested
// release. In v2.2.5 packages/cli/src/services/updater.ts checks this variable
// before automatic update discovery; a legacy inline `autoupdate` field is not
// the process-level control. Carry it in both environments and sourced secret
// files, without rewriting the user's global config. One-shot --help/--version
// probes do not start the updater. A bare codebox shell does not source the
// managed environment; deliberate manual upgrades remain the user's choice.
const OpenCodeDisableUpdateEnv = "OPENCODE_DISABLE_AUTOUPDATE"

// OpenCodeDisableUpdateAssignment is the KEY=VALUE form for exec environments
// and sourced secrets files.
const OpenCodeDisableUpdateAssignment = OpenCodeDisableUpdateEnv + "=1"
