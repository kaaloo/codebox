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

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/internal/openaihttp"
)

const (
	// ID is the registered ProviderPlugin identifier.
	ID = "local"
	// DefaultDisplayName is used when a local server instance has no custom name.
	DefaultDisplayName = "Serveur local"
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
	Models  []plugin.ModelSpec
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

func (Plugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          ID,
		DisplayName: DefaultDisplayName,
		Description: "Serveur OpenAI-compatible sur le poste (Ollama, LM Studio, llama.cpp), sans clé API",
	}
}

func (Plugin) Capabilities() plugin.ProviderCapabilities {
	return plugin.ProviderCapabilities{
		MultiInstance:    true,
		FixedEndpoint:    false,
		RequiresAPIKey:   false,
		RequiresHostLoop: true,
	}
}

func (p Plugin) ConfigFields() []plugin.FieldSpec {
	return []plugin.FieldSpec{
		{
			Key:     "name",
			Label:   "Nom du serveur local",
			Kind:    plugin.FieldString,
			Default: DefaultDisplayName,
		},
		{
			Key:         "baseURL",
			Label:       "URL du serveur local",
			Description: "Par exemple http://localhost:11434/v1",
			Kind:        plugin.FieldSelect,
			Required:    true,
			Discover:    p.discoverOptions,
			Validate: func(v any) error {
				s, ok := v.(string)
				if !ok {
					return fmt.Errorf("une URL de base locale (http://localhost:<port>/v1) est requise")
				}
				_, _, err := openaihttp.NormalizeLocalBaseURL(s)
				return err
			},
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
		return plugin.InferenceEndpoint{}, fmt.Errorf("identifiant d'instance locale invalide : %w", err)
	}
	if ref := strings.TrimSpace(cfg.CredentialRef); ref != "" {
		return plugin.InferenceEndpoint{}, fmt.Errorf("un serveur local n'utilise pas de clé d'API ; supprimez credentialRef %q", ref)
	}
	if err := rejectExtraConfig(cfg.Config); err != nil {
		return plugin.InferenceEndpoint{}, err
	}
	baseURL, port, err := openaihttp.NormalizeLocalBaseURL(cfg.BaseURL)
	if err != nil {
		return plugin.InferenceEndpoint{}, err
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		name = DefaultDisplayName
	}
	return plugin.InferenceEndpoint{
		InstanceID:  instanceID,
		Kind:        ID,
		DisplayName: name,
		Protocol:    plugin.ProtocolOpenAICompletions,
		HostBaseURL: baseURL,
		// GuestBaseURL is filled by core using RuntimePlugin.GuestLoopbackURL(port)
		// so the local provider plugin stays completely runtime-agnostic.
		LocalPort:   port,
		RequiresKey: false,
	}, nil
}

func (Plugin) VerifyCredential(ctx context.Context, ep plugin.InferenceEndpoint, _ string, httpClient *http.Client) error {
	if strings.TrimSpace(ep.HostBaseURL) == "" {
		return fmt.Errorf("URL de base locale manquante pour %q", ep.InstanceID)
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return openaihttp.VerifyModelsEndpoint(probeCtx, httpClient, ep.HostBaseURL+"/models", "", false)
}

func (Plugin) ListModels(ctx context.Context, ep plugin.InferenceEndpoint, _ string, cache plugin.CatalogCache, httpClient *http.Client) ([]plugin.ModelSpec, error) {
	if strings.TrimSpace(ep.HostBaseURL) == "" {
		return nil, fmt.Errorf("URL de base locale manquante pour %q", ep.InstanceID)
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

func (p Plugin) discoverOptions(ctx context.Context) ([]plugin.FieldOption, error) {
	candidates := p.DetectServers(ctx, p.HTTPClient)
	opts := make([]plugin.FieldOption, 0, len(candidates))
	for _, cand := range candidates {
		desc := fmt.Sprintf("%s (%d modèle(s))", cand.BaseURL, len(cand.Models))
		opts = append(opts, plugin.FieldOption{
			Value:       cand.BaseURL,
			Label:       fmt.Sprintf("%s (port %d)", cand.Name, cand.Port),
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
	return fmt.Errorf("un serveur local n'accepte pas de bloc config personnalisé")
}
