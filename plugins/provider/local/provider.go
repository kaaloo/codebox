// Package local implements the host-local OpenAI-compatible inference provider
// plugin (Ollama, LM Studio, llama.cpp). It requires no API key and delegates
// guest-side loopback hostname translation to the active Sandbox Runtime plugin
// via RuntimePlugin.GuestLoopbackURL.
package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/openaihttp"
)

const (
	// ID is the registered ProviderPlugin identifier.
	ID = "local"
	// DefaultDisplayName is the default English name used when a local server instance has no custom name.
	DefaultDisplayName = "Local server"
	probeTimeout       = 1500 * time.Millisecond
)

// ServerPort describes one well-known host-local OpenAI-compatible server port.
type ServerPort struct {
	Port int
	Name string
}

// DefaultServerPorts lists standard host loopback ports probed during discovery.
var DefaultServerPorts = []ServerPort{
	{Port: 11434, Name: "Ollama"},
	{Port: 1234, Name: "LM Studio"},
	{Port: 8080, Name: "llama.cpp"},
}

// ServerCandidate describes one reachable host-local OpenAI-compatible server.
type ServerCandidate struct {
	Name    string
	Port    int
	BaseURL string
	Models  []plugins.ModelSpec
}

// Plugin implements plugin.ProviderPlugin for host-local model servers.
type Plugin struct {
	// HTTPClient optionally overrides the client used by discovery probes.
	HTTPClient *http.Client
	// Ports optionally overrides DefaultServerPorts (primarily for tests).
	Ports []ServerPort
}

// New returns a local provider plugin with production discovery defaults.
func New() Plugin { return Plugin{} }

func (Plugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{
		ID:          ID,
		DisplayName: catalog.T("meta.display_name"),
		Description: catalog.T("meta.description"),
	}
}

func (Plugin) Capabilities() plugins.ProviderCapabilities {
	return plugins.ProviderCapabilities{
		MultiInstance:    true,
		FixedEndpoint:    false,
		RequiresAPIKey:   false,
		RequiresHostLoop: true,
	}
}

func (p Plugin) ConfigFields() []plugins.FieldSpec {
	return []plugins.FieldSpec{
		{
			Key:     "name",
			Label:   catalog.T("field.name.label"),
			Kind:    plugins.FieldString,
			Default: catalog.T("meta.display_name"),
		},
		{
			Key:         "baseURL",
			Label:       catalog.T("field.baseURL.label"),
			Description: catalog.T("field.baseURL.description"),
			Kind:        plugins.FieldSelect,
			Required:    true,
			Discover:    p.discoverOptions,
			Validate: func(v any) error {
				s, ok := v.(string)
				if !ok {
					return fmt.Errorf("a local base URL (http://localhost:<port>/v1) is required")
				}
				_, _, err := openaihttp.NormalizeLocalBaseURL(s)
				return err
			},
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
		return plugins.InferenceEndpoint{}, fmt.Errorf("invalid local instance ID: %w", err)
	}
	if ref := strings.TrimSpace(cfg.CredentialRef); ref != "" {
		return plugins.InferenceEndpoint{}, fmt.Errorf("local server does not use an API key; remove credentialRef %q", ref)
	}
	if err := rejectExtraConfig(cfg.Config); err != nil {
		return plugins.InferenceEndpoint{}, err
	}
	baseURL, port, err := openaihttp.NormalizeLocalBaseURL(cfg.BaseURL)
	if err != nil {
		return plugins.InferenceEndpoint{}, err
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		name = catalog.T("meta.display_name")
	}
	return plugins.InferenceEndpoint{
		InstanceID:  instanceID,
		Kind:        ID,
		DisplayName: name,
		Protocol:    plugins.ProtocolOpenAICompletions,
		HostBaseURL: baseURL,
		// GuestBaseURL is filled by core using RuntimePlugin.GuestLoopbackURL(port)
		// so the local provider plugin stays completely runtime-agnostic.
		LocalPort:   port,
		RequiresKey: false,
	}, nil
}

func (Plugin) VerifyCredential(ctx context.Context, ep plugins.InferenceEndpoint, _ string, httpClient *http.Client) error {
	if strings.TrimSpace(ep.HostBaseURL) == "" {
		return fmt.Errorf("missing local base URL for %q", ep.InstanceID)
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return openaihttp.VerifyModelsEndpoint(probeCtx, httpClient, ep.HostBaseURL+"/models", "", false)
}

func (Plugin) ListModels(ctx context.Context, ep plugins.InferenceEndpoint, _ string, cache plugins.CatalogCache, httpClient *http.Client) ([]plugins.ModelSpec, error) {
	if strings.TrimSpace(ep.HostBaseURL) == "" {
		return nil, fmt.Errorf("missing local base URL for %q", ep.InstanceID)
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return openaihttp.FetchModels(probeCtx, httpClient, ep.HostBaseURL+"/models", "", cache, openaihttp.CatalogCacheKey(ep.InstanceID, ep.HostBaseURL))
}

// DetectServers probes the configured local ports concurrently and returns all
// reachable OpenAI-compatible servers in canonical port order.
func (p Plugin) DetectServers(ctx context.Context, client *http.Client) []ServerCandidate {
	ports := p.Ports
	if len(ports) == 0 {
		ports = DefaultServerPorts
	}
	if client == nil {
		client = p.HTTPClient
	}
	results := make([]*ServerCandidate, len(ports))
	var wg sync.WaitGroup
	for i, entry := range ports {
		wg.Add(1)
		go func(idx int, sp ServerPort) {
			defer wg.Done()
			baseURL := fmt.Sprintf("http://localhost:%d/v1", sp.Port)
			probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
			defer cancel()
			models, err := openaihttp.FetchModels(probeCtx, client, baseURL+"/models", "", nil, "")
			if err != nil {
				return
			}
			results[idx] = &ServerCandidate{
				Name:    sp.Name,
				Port:    sp.Port,
				BaseURL: baseURL,
				Models:  models,
			}
		}(i, entry)
	}
	wg.Wait()
	found := make([]ServerCandidate, 0, len(results))
	for _, cand := range results {
		if cand != nil {
			found = append(found, *cand)
		}
	}
	return found
}

func (p Plugin) discoverOptions(ctx context.Context) ([]plugins.FieldOption, error) {
	candidates := p.DetectServers(ctx, p.HTTPClient)
	opts := make([]plugins.FieldOption, 0, len(candidates))
	for _, cand := range candidates {
		desc := catalog.Tp("discover.option.description", len(cand.Models), map[string]any{
			"BaseURL": cand.BaseURL,
		})
		opts = append(opts, plugins.FieldOption{
			Value:       cand.BaseURL,
			Label:       catalog.Tf("discover.option.label", map[string]any{"Name": cand.Name, "Port": cand.Port}),
			Description: desc,
		})
	}
	return opts, nil
}

func rejectExtraConfig(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return nil
	}
	return fmt.Errorf("local server does not accept a custom config block")
}
