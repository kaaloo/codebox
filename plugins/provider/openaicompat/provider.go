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
		DisplayName: catalog.T("meta.display_name"),
		Description: catalog.T("meta.description"),
		TrustNotice: catalog.T("meta.trust_notice"),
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
			Label:    catalog.T("field.name.label"),
			Kind:     plugins.FieldString,
			Required: true,
			Validate: func(v any) error {
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return fmt.Errorf("an OpenAI-compatible platform requires a name")
				}
				return nil
			},
		},
		{
			Key:         "baseURL",
			Label:       catalog.T("field.baseURL.label"),
			Description: catalog.T("field.baseURL.description"),
			Kind:        plugins.FieldURL,
			Required:    true,
			Validate: func(v any) error {
				s, ok := v.(string)
				if !ok {
					return fmt.Errorf("an HTTPS base URL is required")
				}
				_, _, err := openaihttp.NormalizeHTTPSBaseURL(s)
				return err
			},
		},
		{
			Key:      "protocol",
			Label:    catalog.T("field.protocol.label"),
			Kind:     plugins.FieldSelect,
			Advanced: true,
			Default:  string(plugins.ProtocolOpenAICompletions),
			Options: []plugins.FieldOption{
				{Value: string(plugins.ProtocolOpenAICompletions), Label: catalog.T("field.protocol.option.openai_completions")},
				{Value: string(plugins.ProtocolOpenAIResponses), Label: catalog.T("field.protocol.option.openai_responses")},
			},
		},
		{
			Key:      "apiKey",
			Label:    catalog.T("field.apiKey.label"),
			Kind:     plugins.FieldSecret,
			Required: true,
			EnvVar:   DefaultAPIKeyEnv,
		},
	}
}

func (Plugin) Resolve(cfg plugins.ProviderInstanceConfig) (plugins.InferenceEndpoint, error) {
	if cfg.Kind != "" && cfg.Kind != ID {
		return plugins.InferenceEndpoint{}, fmt.Errorf("plugin %q cannot resolve kind %q", ID, cfg.Kind)
	}
	instanceID := strings.TrimSpace(cfg.ID)
	if instanceID == "" {
		instanceID = ID
	}
	if err := plugins.ValidatePluginID(instanceID); err != nil {
		return plugins.InferenceEndpoint{}, fmt.Errorf("invalid OpenAI-compatible instance ID: %w", err)
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		return plugins.InferenceEndpoint{}, fmt.Errorf("an OpenAI-compatible platform requires a name")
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
		return fmt.Errorf("missing base URL to verify %q", ep.InstanceID)
	}
	return openaihttp.VerifyModelsEndpoint(ctx, httpClient, ep.HostBaseURL+"/models", apiKey, false)
}

func (Plugin) ListModels(ctx context.Context, ep plugins.InferenceEndpoint, apiKey string, cache plugins.CatalogCache, httpClient *http.Client) ([]plugins.ModelSpec, error) {
	if strings.TrimSpace(ep.HostBaseURL) == "" {
		return nil, fmt.Errorf("missing base URL to list models for %q", ep.InstanceID)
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
		return "", fmt.Errorf("invalid OpenAI-compatible config: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return "", fmt.Errorf("invalid OpenAI-compatible config: unexpected trailing data")
	}
	if opts.Protocol == "" {
		return plugins.ProtocolOpenAICompletions, nil
	}
	switch opts.Protocol {
	case plugins.ProtocolOpenAICompletions, plugins.ProtocolOpenAIResponses:
		return opts.Protocol, nil
	default:
		return "", fmt.Errorf("protocol %q is not supported by %s (expected %s or %s)",
			opts.Protocol, ID, plugins.ProtocolOpenAICompletions, plugins.ProtocolOpenAIResponses)
	}
}
