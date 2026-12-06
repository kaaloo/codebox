// Package openaicompat implements the multi-instance generic OpenAI-compatible
// inference provider plugin. Any HTTPS OpenAI-compatible gateway (OpenRouter,
// LiteLLM, vLLM, self-hosted or institutional APIs) connects through this
// plugin without provider-specific hardcoding in core.
package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/internal/openaihttp"
)

const (
	// ID is the registered ProviderPlugin identifier.
	ID = "openai-compatible"
	// DefaultAPIKeyEnv is the guest env var name for the default instance.
	DefaultAPIKeyEnv = "OPENAI_COMPATIBLE_API_KEY"
)

type instanceOptions struct {
	Protocol plugin.WireProtocol `json:"protocol,omitempty"`
}

// Plugin implements plugin.ProviderPlugin for generic OpenAI-compatible APIs.
type Plugin struct{}

// New returns the OpenAI-compatible provider plugin.
func New() Plugin { return Plugin{} }

func (Plugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          ID,
		DisplayName: "Plateforme compatible OpenAI",
		Description: "Endpoint HTTPS compatible OpenAI (OpenRouter, vLLM, LiteLLM, passerelle interne…)",
		TrustNotice: "Les requêtes d'inférence sont envoyées uniquement vers l'hôte HTTPS configuré pour cette instance.",
	}
}

func (Plugin) Capabilities() plugin.ProviderCapabilities {
	return plugin.ProviderCapabilities{
		MultiInstance:  true,
		FixedEndpoint:  false,
		RequiresAPIKey: true,
	}
}

func (Plugin) ConfigFields() []plugin.FieldSpec {
	return []plugin.FieldSpec{
		{
			Key:      "name",
			Label:    "Nom de la plateforme",
			Kind:     plugin.FieldString,
			Required: true,
			Validate: func(v any) error {
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return fmt.Errorf("une plateforme compatible OpenAI a besoin d'un nom")
				}
				return nil
			},
		},
		{
			Key:         "baseURL",
			Label:       "URL de base HTTPS",
			Description: "Racine de l'API (par exemple https://api.example.com/v1)",
			Kind:        plugin.FieldURL,
			Required:    true,
			Validate: func(v any) error {
				s, ok := v.(string)
				if !ok {
					return fmt.Errorf("une URL de base HTTPS est requise")
				}
				_, _, err := openaihttp.NormalizeHTTPSBaseURL(s)
				return err
			},
		},
		{
			Key:      "protocol",
			Label:    "Protocole API",
			Kind:     plugin.FieldSelect,
			Advanced: true,
			Default:  string(plugin.ProtocolOpenAICompletions),
			Options: []plugin.FieldOption{
				{Value: string(plugin.ProtocolOpenAICompletions), Label: "OpenAI Chat Completions"},
				{Value: string(plugin.ProtocolOpenAIResponses), Label: "OpenAI Responses"},
			},
		},
		{
			Key:      "apiKey",
			Label:    "Clé API",
			Kind:     plugin.FieldSecret,
			Required: true,
			EnvVar:   DefaultAPIKeyEnv,
		},
	}
}

func (Plugin) Resolve(cfg plugin.ProviderInstanceConfig) (plugin.InferenceEndpoint, error) {
	if cfg.Kind != "" && cfg.Kind != ID {
		return plugin.InferenceEndpoint{}, fmt.Errorf("le plugin %q ne peut pas résoudre le type %q", ID, cfg.Kind)
	}
	instanceID := strings.TrimSpace(cfg.ID)
	if instanceID == "" {
		instanceID = ID
	}
	if err := plugin.ValidatePluginID(instanceID); err != nil {
		return plugin.InferenceEndpoint{}, fmt.Errorf("identifiant d'instance compatible OpenAI invalide : %w", err)
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		return plugin.InferenceEndpoint{}, fmt.Errorf("une plateforme compatible OpenAI a besoin d'un nom")
	}
	baseURL, host, err := openaihttp.NormalizeHTTPSBaseURL(cfg.BaseURL)
	if err != nil {
		return plugin.InferenceEndpoint{}, err
	}
	proto, err := parseOptions(cfg.Config)
	if err != nil {
		return plugin.InferenceEndpoint{}, err
	}
	return plugin.InferenceEndpoint{
		InstanceID:     instanceID,
		Kind:           ID,
		DisplayName:    name,
		Protocol:       proto,
		HostBaseURL:    baseURL,
		GuestBaseURL:   baseURL,
		AllowHosts:     []string{host},
		GuestAPIKeyEnv: openaihttp.GuestEnvForInstance(ID, instanceID),
		RequiresKey:    true,
		CredentialRef:  strings.TrimSpace(cfg.CredentialRef),
	}, nil
}

func (Plugin) VerifyCredential(ctx context.Context, ep plugin.InferenceEndpoint, apiKey string, httpClient *http.Client) error {
	if strings.TrimSpace(ep.HostBaseURL) == "" {
		return fmt.Errorf("URL de base manquante pour la vérification de %q", ep.InstanceID)
	}
	return openaihttp.VerifyModelsEndpoint(ctx, httpClient, ep.HostBaseURL+"/models", apiKey, false)
}

func (Plugin) ListModels(ctx context.Context, ep plugin.InferenceEndpoint, apiKey string, cache plugin.CatalogCache, httpClient *http.Client) ([]plugin.ModelSpec, error) {
	if strings.TrimSpace(ep.HostBaseURL) == "" {
		return nil, fmt.Errorf("URL de base manquante pour le catalogue de %q", ep.InstanceID)
	}
	return openaihttp.FetchModels(ctx, httpClient, ep.HostBaseURL+"/models", apiKey, cache, openaihttp.CatalogCacheKey(ep.InstanceID, ep.HostBaseURL))
}

func parseOptions(raw json.RawMessage) (plugin.WireProtocol, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return plugin.ProtocolOpenAICompletions, nil
	}
	var opts instanceOptions
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&opts); err != nil {
		return "", fmt.Errorf("configuration compatible OpenAI invalide : %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return "", fmt.Errorf("configuration compatible OpenAI invalide : données supplémentaires inattendues")
	}
	if opts.Protocol == "" {
		return plugin.ProtocolOpenAICompletions, nil
	}
	switch opts.Protocol {
	case plugin.ProtocolOpenAICompletions, plugin.ProtocolOpenAIResponses:
		return opts.Protocol, nil
	default:
		return "", fmt.Errorf("protocole %q non pris en charge par %s (attendu : %s ou %s)",
			opts.Protocol, ID, plugin.ProtocolOpenAICompletions, plugin.ProtocolOpenAIResponses)
	}
}
