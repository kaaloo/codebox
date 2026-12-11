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

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/openaihttp"
)

const (
	// ID is the registered ProviderPlugin identifier.
	ID = "openai-compatible"
	// DefaultAPIKeyEnv is the guest env var name for the default instance.
	DefaultAPIKeyEnv = "OPENAI_COMPATIBLE_API_KEY"
)

type instanceOptions struct {
	Protocol plugins.WireProtocol `json:"protocol,omitempty"`
}

// Plugin implements plugin.ProviderPlugin for generic OpenAI-compatible APIs.
type Plugin struct{}

// New returns the OpenAI-compatible provider plugin.
func New() Plugin { return Plugin{} }

func (Plugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{
		ID:          ID,
		DisplayName: "Plateforme compatible OpenAI",
		Description: "Endpoint HTTPS compatible OpenAI (OpenRouter, vLLM, LiteLLM, passerelle interne…)",
		TrustNotice: "Les requêtes d'inférence sont envoyées uniquement vers l'hôte HTTPS configuré pour cette instance.",
	}
}

func (Plugin) Capabilities() plugins.ProviderCapabilities {
	return plugins.ProviderCapabilities{
		MultiInstance:  true,
		FixedEndpoint:  false,
		RequiresAPIKey: true,
	}
}

func (Plugin) ConfigFields() []plugins.FieldSpec {
	return []plugins.FieldSpec{
		{
			Key:      "name",
			Label:    "Nom de la plateforme",
			Kind:     plugins.FieldString,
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
			Kind:        plugins.FieldURL,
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
			Kind:     plugins.FieldSelect,
			Advanced: true,
			Default:  string(plugins.ProtocolOpenAICompletions),
			Options: []plugins.FieldOption{
				{Value: string(plugins.ProtocolOpenAICompletions), Label: "OpenAI Chat Completions"},
				{Value: string(plugins.ProtocolOpenAIResponses), Label: "OpenAI Responses"},
			},
		},
		{
			Key:      "apiKey",
			Label:    "Clé API",
			Kind:     plugins.FieldSecret,
			Required: true,
			EnvVar:   DefaultAPIKeyEnv,
		},
	}
}

func (Plugin) Resolve(cfg plugins.ProviderInstanceConfig) (plugins.InferenceEndpoint, error) {
	if cfg.Kind != "" && cfg.Kind != ID {
		return plugins.InferenceEndpoint{}, fmt.Errorf("le plugin %q ne peut pas résoudre le type %q", ID, cfg.Kind)
	}
	instanceID := strings.TrimSpace(cfg.ID)
	if instanceID == "" {
		instanceID = ID
	}
	if err := plugins.ValidatePluginID(instanceID); err != nil {
		return plugins.InferenceEndpoint{}, fmt.Errorf("identifiant d'instance compatible OpenAI invalide : %w", err)
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		return plugins.InferenceEndpoint{}, fmt.Errorf("une plateforme compatible OpenAI a besoin d'un nom")
	}
	baseURL, host, err := openaihttp.NormalizeHTTPSBaseURL(cfg.BaseURL)
	if err != nil {
		return plugins.InferenceEndpoint{}, err
	}
	proto, err := parseOptions(cfg.Config)
	if err != nil {
		return plugins.InferenceEndpoint{}, err
	}
	return plugins.InferenceEndpoint{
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

func (Plugin) VerifyCredential(ctx context.Context, ep plugins.InferenceEndpoint, apiKey string, httpClient *http.Client) error {
	if strings.TrimSpace(ep.HostBaseURL) == "" {
		return fmt.Errorf("URL de base manquante pour la vérification de %q", ep.InstanceID)
	}
	return openaihttp.VerifyModelsEndpoint(ctx, httpClient, ep.HostBaseURL+"/models", apiKey, false)
}

func (Plugin) ListModels(ctx context.Context, ep plugins.InferenceEndpoint, apiKey string, cache plugins.CatalogCache, httpClient *http.Client) ([]plugins.ModelSpec, error) {
	if strings.TrimSpace(ep.HostBaseURL) == "" {
		return nil, fmt.Errorf("URL de base manquante pour le catalogue de %q", ep.InstanceID)
	}
	return openaihttp.FetchModels(ctx, httpClient, ep.HostBaseURL+"/models", apiKey, cache, openaihttp.CatalogCacheKey(ep.InstanceID, ep.HostBaseURL))
}

func parseOptions(raw json.RawMessage) (plugins.WireProtocol, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return plugins.ProtocolOpenAICompletions, nil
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
		return plugins.ProtocolOpenAICompletions, nil
	}
	switch opts.Protocol {
	case plugins.ProtocolOpenAICompletions, plugins.ProtocolOpenAIResponses:
		return opts.Protocol, nil
	default:
		return "", fmt.Errorf("protocole %q non pris en charge par %s (attendu : %s ou %s)",
			opts.Protocol, ID, plugins.ProtocolOpenAICompletions, plugins.ProtocolOpenAIResponses)
	}
}
