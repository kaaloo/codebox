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

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/internal/openaihttp"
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

func (Plugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          ID,
		DisplayName: "Mistral AI",
		Description: "API hébergée Mistral AI (api.mistral.ai)",
		TrustNotice: "Mistral AI est une plateforme externe ; vérifiez que votre projet autorise l'envoi de code vers api.mistral.ai.",
	}
}

func (Plugin) Capabilities() plugin.ProviderCapabilities {
	return plugin.ProviderCapabilities{
		MultiInstance:  false,
		FixedEndpoint:  true,
		RequiresAPIKey: true,
	}
}

func (Plugin) ConfigFields() []plugin.FieldSpec {
	return []plugin.FieldSpec{
		{
			Key:      "apiKey",
			Label:    "Clé API Mistral AI",
			Kind:     plugin.FieldSecret,
			Required: true,
			EnvVar:   APIKeyEnv,
		},
	}
}

func (Plugin) Resolve(cfg plugin.ProviderInstanceConfig) (plugin.InferenceEndpoint, error) {
	if cfg.Kind != "" && cfg.Kind != ID {
		return plugin.InferenceEndpoint{}, fmt.Errorf("le plugin %q ne peut pas résoudre le type %q", ID, cfg.Kind)
	}
	if id := strings.TrimSpace(cfg.ID); id != "" && id != ID {
		return plugin.InferenceEndpoint{}, fmt.Errorf("Mistral AI est un fournisseur à instance unique (identifiant attendu %q, obtenu %q)", ID, id)
	}
	if raw := strings.TrimSpace(cfg.BaseURL); raw != "" && openaihttp.NormalizeBaseURL(raw) != BaseURL {
		return plugin.InferenceEndpoint{}, fmt.Errorf("Mistral AI utilise un endpoint fixe ; supprimez l'URL de base personnalisée")
	}
	if err := rejectExtraConfig(cfg.Config); err != nil {
		return plugin.InferenceEndpoint{}, err
	}
	return plugin.InferenceEndpoint{
		InstanceID:     ID,
		Kind:           ID,
		DisplayName:    "Mistral AI",
		Protocol:       plugin.ProtocolOpenAICompletions,
		HostBaseURL:    BaseURL,
		GuestBaseURL:   BaseURL,
		AllowHosts:     []string{Host},
		GuestAPIKeyEnv: APIKeyEnv,
		RequiresKey:    true,
		CredentialRef:  strings.TrimSpace(cfg.CredentialRef),
	}, nil
}

func (Plugin) VerifyCredential(ctx context.Context, ep plugin.InferenceEndpoint, apiKey string, httpClient *http.Client) error {
	return openaihttp.VerifyModelsEndpoint(ctx, httpClient, BaseURL+"/models", apiKey, true)
}

func (Plugin) ListModels(ctx context.Context, ep plugin.InferenceEndpoint, apiKey string, cache plugin.CatalogCache, httpClient *http.Client) ([]plugin.ModelSpec, error) {
	return openaihttp.FetchModels(ctx, httpClient, BaseURL+"/models", apiKey, cache, openaihttp.CatalogCacheKey(ID, BaseURL))
}

func rejectExtraConfig(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return nil
	}
	return fmt.Errorf("Mistral AI n'accepte pas de bloc config personnalisé")
}
