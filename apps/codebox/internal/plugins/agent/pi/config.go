package pi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/internal/agentutil"
)

type modelsFile struct {
	Providers map[string]providerEntry `json:"providers"`
}

type providerEntry struct {
	BaseURL string       `json:"baseUrl"`
	API     string       `json:"api"`
	APIKey  string       `json:"apiKey"`
	Models  []modelEntry `json:"models"`
}

type modelEntry struct {
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	Reasoning     bool     `json:"reasoning,omitempty"`
	Input         []string `json:"input,omitempty"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	MaxTokens     int      `json:"maxTokens,omitempty"`
}

type settingsFile struct {
	EnableInstallTelemetry bool `json:"enableInstallTelemetry"`
}

type mcpFile struct {
	MCPServers map[string]mcpServer `json:"mcpServers"`
}

type mcpServer struct {
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`
}

// ComposeModelsConfig renders Pi's deterministic ~/.pi/agent/models.json from
// the provider-agnostic AgentRenderInput IR. Unreliable streaming models are
// filtered out using ModelCapabilities rather than hardcoded model names, and
// no raw secret ever enters the document.
func ComposeModelsConfig(input plugin.AgentRenderInput) (string, error) {
	providers := make(map[string]providerEntry, len(input.Endpoints))
	for _, ep := range input.Endpoints {
		inst := strings.TrimSpace(ep.InstanceID)
		baseURL := agentutil.EffectiveGuestBaseURL(ep)
		if inst == "" || baseURL == "" {
			continue
		}
		if ep.RequiresKey && strings.TrimSpace(ep.GuestAPIKeyEnv) == "" {
			continue
		}

		models := make([]modelEntry, 0, len(ep.Models))
		for _, m := range ep.Models {
			if !m.Capabilities.SupportsStreamingToolCalls() {
				continue
			}
			wireID := strings.TrimSpace(m.APIModelID)
			if wireID == "" {
				wireID = strings.TrimSpace(m.Alias)
			}
			if wireID == "" {
				continue
			}
			name := strings.TrimSpace(m.Name)
			if name == "" {
				name = wireID
			}
			inputs := []string{"text"}
			if m.Capabilities.Vision {
				inputs = append(inputs, "image")
			}
			models = append(models, modelEntry{
				ID:            wireID,
				Name:          name,
				Reasoning:     m.Capabilities.Reasoning,
				Input:         inputs,
				ContextWindow: m.Context,
				MaxTokens:     m.Output,
			})
		}
		if len(models) == 0 {
			continue
		}
		sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })

		// Pi 1.x hides custom providers unless apiKey resolves to a non-empty
		// string: keyed endpoints use "$ENV_VAR" interpolation, while keyless
		// local servers use a non-secret literal token.
		apiKey := "local"
		if ep.RequiresKey {
			apiKey = "$" + strings.TrimSpace(ep.GuestAPIKeyEnv)
		}
		providers[inst] = providerEntry{
			BaseURL: baseURL,
			API:     string(ep.Protocol),
			APIKey:  apiKey,
			Models:  models,
		}
	}
	if len(providers) == 0 {
		return "", errors.New("aucune plateforme d'inférence compatible à configurer pour Pi")
	}

	if sel := strings.TrimSpace(input.SelectedModel); sel != "" {
		if parsed, err := plugin.ParseStrictModelRef(sel); err == nil {
			if _, exists := providers[parsed.InstanceID]; !exists {
				names := make([]string, 0, len(providers))
				for name := range providers {
					names = append(names, name)
				}
				sort.Strings(names)
				return "", fmt.Errorf("le modèle %q appartient à la plateforme %q, qui n'a aucun modèle compatible pour Pi (plateformes configurées : %s)", sel, parsed.InstanceID, strings.Join(names, ", "))
			}
		}
	}

	data, err := json.MarshalIndent(modelsFile{Providers: providers}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data) + "\n", nil
}

// ComposeSettingsConfig renders Pi's managed ~/.pi/agent/settings.json with
// install telemetry disabled.
func ComposeSettingsConfig() (string, error) {
	data, err := json.MarshalIndent(settingsFile{EnableInstallTelemetry: false}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data) + "\n", nil
}

// ComposeMCPConfig renders Pi's native ~/.pi/agent/mcp.json for curated remote
// connectors.
func ComposeMCPConfig(connectors []plugin.MCPConnector) (string, error) {
	servers := make(map[string]mcpServer, len(connectors))
	for _, c := range connectors {
		name := strings.TrimSpace(c.Name)
		endpoint := strings.TrimSpace(c.Endpoint)
		if name == "" || endpoint == "" {
			continue
		}
		servers[name] = mcpServer{URL: endpoint, Enabled: true}
	}
	data, err := json.MarshalIndent(mcpFile{MCPServers: servers}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data) + "\n", nil
}

// ResolveWireModelRef translates the selected (or default) "<instance>/<alias>"
// model reference into the "<instance>/<apiModelID>" form Pi expects on
// --model. Unknown aliases pass through unchanged so live catalog models work.
func ResolveWireModelRef(input plugin.AgentRenderInput) string {
	selection := strings.TrimSpace(input.SelectedModel)
	if selection == "" {
		selection = agentutil.DefaultModelFromEndpoints(input.Endpoints, func(m plugin.ModelSpec) bool {
			return m.Capabilities.SupportsStreamingToolCalls()
		})
	}
	if selection == "" {
		return ""
	}
	parsed, err := plugin.ParseStrictModelRef(selection)
	if err != nil {
		return selection
	}
	for _, ep := range input.Endpoints {
		if ep.InstanceID != parsed.InstanceID {
			continue
		}
		if m, found := ep.FindModel(parsed.ModelID); found {
			if wire := strings.TrimSpace(m.APIModelID); wire != "" {
				return (plugin.ModelRef{InstanceID: parsed.InstanceID, ModelID: wire}).String()
			}
			return selection
		}
	}
	return selection
}

// ConfigFingerprint returns the hex SHA-256 digest of the three composed Pi
// documents used to verify guest config readiness.
func ConfigFingerprint(models, settings, mcp string) string {
	sum := sha256.Sum256([]byte(models + "\x00" + settings + "\x00" + mcp))
	return hex.EncodeToString(sum[:])
}
