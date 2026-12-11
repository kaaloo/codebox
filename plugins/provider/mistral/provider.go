// Package mistral implements the fixed-endpoint Mistral AI inference provider
// plugin. Custom BaseURL overrides are refused so a typo cannot redirect a
// Mistral API key to another host.
package mistral

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/openaihttp"
)

const (
	// ID is the registered ProviderPlugin identifier.
	ID = "mistral"
	// BaseURL is Mistral AI's fixed HTTPS API root.
	BaseURL = "https://api.mistral.ai/v1"
	// Host is the sole proxy allow-host permitted for the Mistral key.
	Host = "api.mistral.ai"
	// APIKeyEnv is the guest environment variable holding the Mistral key.
	APIKeyEnv = "MISTRAL_API_KEY"
)

// Plugin implements plugin.ProviderPlugin for Mistral AI.
type Plugin struct{}

// New returns the Mistral AI provider plugin.
func New() Plugin { return Plugin{} }

func (Plugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{
		ID:          ID,
		DisplayName: catalog.T("meta.display_name"),
		Description: catalog.T("meta.description"),
		TrustNotice: catalog.T("meta.trust_notice"),
	}
}

func (Plugin) Capabilities() plugins.ProviderCapabilities {
	return plugins.ProviderCapabilities{
		MultiInstance:  false,
		FixedEndpoint:  true,
		RequiresAPIKey: true,
	}
}

func (Plugin) ConfigFields() []plugins.FieldSpec {
	return []plugins.FieldSpec{
		{
			Key:      "apiKey",
			Label:    catalog.T("field.apiKey.label"),
			Kind:     plugins.FieldSecret,
			Required: true,
			EnvVar:   APIKeyEnv,
		},
	}
}

func (Plugin) Resolve(cfg plugins.ProviderInstanceConfig) (plugins.InferenceEndpoint, error) {
	if cfg.Kind != "" && cfg.Kind != ID {
		return plugins.InferenceEndpoint{}, fmt.Errorf("plugin %q cannot resolve kind %q", ID, cfg.Kind)
	}
	if id := strings.TrimSpace(cfg.ID); id != "" && id != ID {
		return plugins.InferenceEndpoint{}, fmt.Errorf("Mistral AI is a single-instance provider (expected ID %q, got %q)", ID, id)
	}
	if raw := strings.TrimSpace(cfg.BaseURL); raw != "" && openaihttp.NormalizeBaseURL(raw) != BaseURL {
		return plugins.InferenceEndpoint{}, fmt.Errorf("Mistral AI uses a fixed endpoint; remove the custom base URL")
	}
	if err := rejectExtraConfig(cfg.Config); err != nil {
		return plugins.InferenceEndpoint{}, err
	}
	return plugins.InferenceEndpoint{
		InstanceID:     ID,
		Kind:           ID,
		DisplayName:    catalog.T("meta.display_name"),
		Protocol:       plugins.ProtocolOpenAICompletions,
		HostBaseURL:    BaseURL,
		GuestBaseURL:   BaseURL,
		AllowHosts:     []string{Host},
		GuestAPIKeyEnv: APIKeyEnv,
		RequiresKey:    true,
		CredentialRef:  strings.TrimSpace(cfg.CredentialRef),
	}, nil
}

func (Plugin) VerifyCredential(ctx context.Context, ep plugins.InferenceEndpoint, apiKey string, httpClient *http.Client) error {
	return openaihttp.VerifyModelsEndpoint(ctx, httpClient, BaseURL+"/models", apiKey, true)
}

func (Plugin) ListModels(ctx context.Context, ep plugins.InferenceEndpoint, apiKey string, cache plugins.CatalogCache, httpClient *http.Client) ([]plugins.ModelSpec, error) {
	return openaihttp.FetchModels(ctx, httpClient, BaseURL+"/models", apiKey, cache, openaihttp.CatalogCacheKey(ID, BaseURL))
}

func rejectExtraConfig(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return nil
	}
	return fmt.Errorf("Mistral AI does not accept a custom config block")
}
