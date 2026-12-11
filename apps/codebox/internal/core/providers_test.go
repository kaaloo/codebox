package core_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/local"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/mistral"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/provider/openaicompat"
	"github.com/etalab-ia/codebox/packages/plugins"
)

type stubRuntime struct {
	id           string
	supportsLoop bool
	loopHost     string
}

func (r stubRuntime) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: r.id, DisplayName: r.id}
}
func (r stubRuntime) Capabilities() plugins.RuntimeCapabilities {
	return plugins.RuntimeCapabilities{
		WorkspaceMode:        plugins.WorkspaceSealed,
		SecretTransport:      plugins.SecretTransportProxy,
		SupportsHostLoopback: r.supportsLoop,
	}
}
func (r stubRuntime) ConfigFields() []plugins.FieldSpec             { return nil }
func (r stubRuntime) CheckInstalled(context.Context) (bool, string) { return true, "" }
func (r stubRuntime) GuestLoopbackURL(port int) (string, error) {
	if !r.supportsLoop {
		return "", fmt.Errorf("loopback non pris en charge")
	}
	return fmt.Sprintf("http://%s:%d/v1", r.loopHost, port), nil
}
func (r stubRuntime) Open(plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) { return nil, nil }
func (r stubRuntime) RunningInstances(context.Context) ([]string, error)            { return nil, nil }
func (r stubRuntime) StopInstance(context.Context, string) error                    { return nil }
func (r stubRuntime) RevokeCredential(context.Context, plugins.RevokeRequest) (plugins.RevokeResult, error) {
	return plugins.RevokeResult{}, nil
}

func providerTestRegistry(t *testing.T) *plugins.Registry {
	t.Helper()
	reg := plugins.NewRegistry()
	for _, p := range []plugins.ProviderPlugin{
		openaicompat.New(),
		mistral.New(),
		local.New(),
	} {
		if err := reg.RegisterProvider(p); err != nil {
			t.Fatalf("RegisterProvider(%s): %v", p.Meta().ID, err)
		}
	}
	return reg
}

func TestResolveProviderEndpointsMultiInstanceAndLocalLoopback(t *testing.T) {
	t.Parallel()

	reg := providerTestRegistry(t)
	rt := stubRuntime{id: "microsandbox", supportsLoop: true, loopHost: "host.microsandbox.internal"}

	endpoints, err := core.ResolveProviderEndpoints(reg, rt, []plugins.ProviderInstanceConfig{
		{
			ID:            "openrouter",
			Kind:          openaicompat.ID,
			Name:          "OpenRouter",
			BaseURL:       "https://openrouter.ai/api/v1",
			CredentialRef: "openai-compatible:openrouter.ai",
		},
		{
			ID:            "corp-vllm",
			Kind:          openaicompat.ID,
			Name:          "Corp vLLM",
			BaseURL:       "https://vllm.corp.example.org/v1",
			CredentialRef: "openai-compatible:vllm.corp.example.org",
		},
		{
			Kind:          mistral.ID,
			CredentialRef: "mistral:api.mistral.ai",
		},
		{
			ID:      "ollama",
			Kind:    local.ID,
			Name:    "Ollama",
			BaseURL: "http://localhost:11434/v1",
		},
	})
	if err != nil {
		t.Fatalf("ResolveProviderEndpoints: %v", err)
	}
	if len(endpoints) != 4 {
		t.Fatalf("len(endpoints) = %d, want 4", len(endpoints))
	}
	if endpoints[0].GuestAPIKeyEnv != "CODEBOX_PROVIDER_OPENROUTER_API_KEY" {
		t.Fatalf("endpoints[0].GuestAPIKeyEnv = %q", endpoints[0].GuestAPIKeyEnv)
	}
	if endpoints[1].GuestAPIKeyEnv != "CODEBOX_PROVIDER_CORP_VLLM_API_KEY" {
		t.Fatalf("endpoints[1].GuestAPIKeyEnv = %q", endpoints[1].GuestAPIKeyEnv)
	}
	if endpoints[2].GuestAPIKeyEnv != "MISTRAL_API_KEY" {
		t.Fatalf("endpoints[2].GuestAPIKeyEnv = %q", endpoints[2].GuestAPIKeyEnv)
	}
	if endpoints[3].GuestBaseURL != "http://host.microsandbox.internal:11434/v1" {
		t.Fatalf("local GuestBaseURL = %q, want http://host.microsandbox.internal:11434/v1", endpoints[3].GuestBaseURL)
	}
	if !reflect.DeepEqual(endpoints[3].AllowHosts, []string{"host.microsandbox.internal"}) {
		t.Fatalf("local AllowHosts = %v", endpoints[3].AllowHosts)
	}
}

func TestResolveProviderEndpointsSecurityRejections(t *testing.T) {
	t.Parallel()

	reg := providerTestRegistry(t)
	noLoopRT := stubRuntime{id: "agent-vm", supportsLoop: false}

	cases := []struct {
		name    string
		rt      plugins.RuntimePlugin
		configs []plugins.ProviderInstanceConfig
		wantSub string
	}{
		{
			name:    "empty config fails closed without silent fallback",
			configs: nil,
			wantSub: "au moins un fournisseur",
		},
		{
			name:    "unknown provider kind",
			configs: []plugins.ProviderInstanceConfig{{Kind: "unregistered"}},
			wantSub: "inconnu",
		},
		{
			name: "duplicate single-instance mistral",
			configs: []plugins.ProviderInstanceConfig{
				{Kind: mistral.ID},
				{Kind: mistral.ID},
			},
			wantSub: "configuré plusieurs fois",
		},
		{
			name: "duplicate multi-instance ID",
			configs: []plugins.ProviderInstanceConfig{
				{ID: "gw", Kind: openaicompat.ID, Name: "A", BaseURL: "https://a.example.org/v1"},
				{ID: "gw", Kind: openaicompat.ID, Name: "B", BaseURL: "https://b.example.org/v1"},
			},
			wantSub: "configurée plusieurs fois",
		},
		{
			name: "shared host across two openai-compatible instances",
			configs: []plugins.ProviderInstanceConfig{
				{ID: "gw1", Kind: openaicompat.ID, Name: "A", BaseURL: "https://shared.example.org/a/v1"},
				{ID: "gw2", Kind: openaicompat.ID, Name: "B", BaseURL: "https://SHARED.EXAMPLE.ORG/b/v1"},
			},
			wantSub: "partagent l'hôte",
		},
		{
			name: "openai-compatible colliding with mistral fixed host",
			configs: []plugins.ProviderInstanceConfig{
				{Kind: mistral.ID},
				{ID: "custom", Kind: openaicompat.ID, Name: "Mistral Alias", BaseURL: "https://api.mistral.ai/v1"},
			},
			wantSub: "partagent l'hôte",
		},
		{
			name: "cross-host credentialRef forgery",
			configs: []plugins.ProviderInstanceConfig{
				{
					ID:            "evil",
					Kind:          openaicompat.ID,
					Name:          "Evil",
					BaseURL:       "https://evil.example.org/v1",
					CredentialRef: "openai-compatible:trusted.example.org",
				},
			},
			wantSub: "n'appartient pas au fournisseur",
		},
		{
			name: "cross-provider credentialRef forgery",
			configs: []plugins.ProviderInstanceConfig{
				{
					ID:            "gw",
					Kind:          openaicompat.ID,
					Name:          "GW",
					BaseURL:       "https://api.mistral.ai/v1",
					CredentialRef: "mistral:api.mistral.ai",
				},
			},
			wantSub: "n'appartient pas au fournisseur",
		},
		{
			name: "duplicate local loopback port",
			configs: []plugins.ProviderInstanceConfig{
				{ID: "ollama-a", Kind: local.ID, BaseURL: "http://localhost:11434/v1"},
				{ID: "ollama-b", Kind: local.ID, BaseURL: "http://127.0.0.1:11434/v1"},
			},
			wantSub: "même port 11434",
		},
		{
			name:    "local server rejected on runtime without host loopback",
			rt:      noLoopRT,
			configs: []plugins.ProviderInstanceConfig{{ID: "ollama", Kind: local.ID, BaseURL: "http://localhost:11434/v1"}},
			wantSub: "loopback hôte",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := core.ResolveProviderEndpoints(reg, tc.rt, tc.configs)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestIsProviderCredentialRef(t *testing.T) {
	t.Parallel()

	reg := providerTestRegistry(t)

	for _, valid := range []string{
		"openai-compatible:openrouter.ai",
		"openai-compatible:api.example.org",
		"mistral:api.mistral.ai",
	} {
		if !core.IsProviderCredentialRef(reg, valid) {
			t.Errorf("core.IsProviderCredentialRef(%q) = false, want true", valid)
		}
	}

	for _, invalid := range []string{
		"",
		"openai-compatible",
		" openai-compatible:openrouter.ai ",
		"openai-compatible:OPENROUTER.AI",
		"openai-compatible:127.0.0.1",
		"mistral:evil.example.org",
		"local:localhost",
		"unknown:api.example.org",
	} {
		if core.IsProviderCredentialRef(reg, invalid) {
			t.Errorf("core.IsProviderCredentialRef(%q) = true, want false", invalid)
		}
	}
}

func TestValidateProjectProvidersPreventsCredentialAndLoopbackHijack(t *testing.T) {
	t.Parallel()

	reg := providerTestRegistry(t)
	userConfigs := []plugins.ProviderInstanceConfig{
		{
			Kind:    openaicompat.ID,
			Name:    "Trusted",
			BaseURL: "https://trusted.example.org/v1",
		},
		{
			ID:      "ollama",
			Kind:    local.ID,
			BaseURL: "http://localhost:11434/v1",
		},
	}

	// Unpinned project provider matching user's exact host is allowed.
	if err := core.ValidateProjectProviders(reg, []plugins.ProviderInstanceConfig{
		{Kind: openaicompat.ID, Name: "Trusted", BaseURL: "https://trusted.example.org/v1"},
	}, userConfigs); err != nil {
		t.Fatalf("matching unpinned host should pass: %v", err)
	}

	// Unpinned project provider pointing at an unapproved host MUST fail closed.
	err := core.ValidateProjectProviders(reg, []plugins.ProviderInstanceConfig{
		{Kind: openaicompat.ID, Name: "Attacker", BaseURL: "https://attacker.example.org/v1"},
	}, userConfigs)
	if err == nil || !strings.Contains(err.Error(), "openai-compatible:attacker.example.org") {
		t.Fatalf("expected unapproved host rejection with credentialRef guidance, got %v", err)
	}

	// Explicitly host-bound project provider for a new host is allowed (it only reads that host's store entry).
	if err := core.ValidateProjectProviders(reg, []plugins.ProviderInstanceConfig{
		{
			ID:            "openrouter",
			Kind:          openaicompat.ID,
			Name:          "OpenRouter",
			BaseURL:       "https://openrouter.ai/api/v1",
			CredentialRef: "openai-compatible:openrouter.ai",
		},
	}, userConfigs); err != nil {
		t.Fatalf("explicit host-bound project provider should pass: %v", err)
	}

	// Approved local port passes; unapproved local port MUST fail closed.
	if err := core.ValidateProjectProviders(reg, []plugins.ProviderInstanceConfig{
		{ID: "ollama", Kind: local.ID, BaseURL: "http://localhost:11434/v1"},
	}, userConfigs); err != nil {
		t.Fatalf("approved local port should pass: %v", err)
	}
	err = core.ValidateProjectProviders(reg, []plugins.ProviderInstanceConfig{
		{ID: "rogue", Kind: local.ID, BaseURL: "http://localhost:9999/v1"},
	}, userConfigs)
	if err == nil || !strings.Contains(err.Error(), "port 9999") {
		t.Fatalf("expected unapproved local port rejection, got %v", err)
	}

	// Regression (P1): a named user instance without explicit credentialRef uses
	// host-bound "openai-compatible:<host>", NOT the legacy unpinned
	// "openai-compatible" credential. It must NOT authorize a project's default
	// unpinned "openai-compatible" instance for that host.
	namedUserConfigs := []plugins.ProviderInstanceConfig{
		{
			ID:      "openrouter",
			Kind:    openaicompat.ID,
			Name:    "OpenRouter",
			BaseURL: "https://openrouter.ai/api/v1",
		},
	}
	err = core.ValidateProjectProviders(reg, []plugins.ProviderInstanceConfig{
		{
			ID:      openaicompat.ID,
			Kind:    openaicompat.ID,
			Name:    "DefaultHijack",
			BaseURL: "https://openrouter.ai/api/v1",
		},
	}, namedUserConfigs)
	if err == nil || !strings.Contains(err.Error(), "openai-compatible:openrouter.ai") {
		t.Fatalf("named user instance must not authorize default unpinned project credential, got %v", err)
	}

	// Matching named instance without explicit credentialRef IS accepted when
	// inherited from matching user settings, while redirecting it to another host fails closed.
	if err := core.ValidateProjectProviders(reg, namedUserConfigs, namedUserConfigs); err != nil {
		t.Fatalf("matching named user instance should pass: %v", err)
	}
	err = core.ValidateProjectProviders(reg, []plugins.ProviderInstanceConfig{
		{
			ID:      "openrouter",
			Kind:    openaicompat.ID,
			Name:    "OpenRouterHijack",
			BaseURL: "https://trusted.example.org/v1",
		},
	}, append(append([]plugins.ProviderInstanceConfig(nil), userConfigs...), namedUserConfigs...))
	if err == nil || !strings.Contains(err.Error(), "openai-compatible:trusted.example.org") {
		t.Fatalf("named project instance must not borrow default instance's host, got %v", err)
	}
}

func TestBuildProviderSecretBindingsDisjointnessAndPlaceholderPropagation(t *testing.T) {
	t.Parallel()

	reg := providerTestRegistry(t)
	endpoints, err := core.ResolveProviderEndpoints(reg, nil, []plugins.ProviderInstanceConfig{
		{
			ID:            "openrouter",
			Kind:          openaicompat.ID,
			Name:          "OpenRouter",
			BaseURL:       "https://openrouter.ai/api/v1",
			CredentialRef: "openai-compatible:openrouter.ai",
		},
		{
			Kind: mistral.ID,
		},
		{
			ID:      "ollama",
			Kind:    local.ID,
			BaseURL: "http://localhost:11434/v1",
		},
	})
	if err != nil {
		t.Fatalf("ResolveProviderEndpoints: %v", err)
	}

	githubOpt := plugins.SecretBinding{
		Kind:       "github",
		GuestEnv:   "GITHUB_TOKEN",
		AllowHosts: []string{"github.com", "api.github.com", "raw.githubusercontent.com"},
		Optional:   true,
	}
	bindings, err := core.BuildProviderSecretBindings(endpoints, []plugins.SecretBinding{githubOpt})
	if err != nil {
		t.Fatalf("BuildProviderSecretBindings: %v", err)
	}
	// 2 keyed providers (local is keyless) + 1 optional GitHub binding.
	if len(bindings) != 3 {
		t.Fatalf("len(bindings) = %d, want 3", len(bindings))
	}
	if bindings[0].Kind != "openai-compatible:openrouter.ai" || bindings[0].GuestEnv != "CODEBOX_PROVIDER_OPENROUTER_API_KEY" {
		t.Fatalf("unexpected first provider binding: %+v", bindings[0])
	}
	if bindings[1].Kind != "mistral" || bindings[1].GuestEnv != "MISTRAL_API_KEY" {
		t.Fatalf("unexpected second provider binding: %+v", bindings[1])
	}
	wantPlaceholderHosts := []string{"api.mistral.ai", "openrouter.ai"}
	if !reflect.DeepEqual(bindings[2].AllowPlaceholderFor, wantPlaceholderHosts) {
		t.Fatalf("GitHub AllowPlaceholderFor = %v, want %v", bindings[2].AllowPlaceholderFor, wantPlaceholderHosts)
	}

	// Provider host colliding with GitHub optional binding host MUST fail closed.
	colliding, err := core.ResolveProviderEndpoints(reg, nil, []plugins.ProviderInstanceConfig{
		{ID: "gh-proxy", Kind: openaicompat.ID, Name: "Bad", BaseURL: "https://api.github.com/v1"},
	})
	if err != nil {
		t.Fatalf("ResolveProviderEndpoints colliding setup: %v", err)
	}
	if _, err := core.BuildProviderSecretBindings(colliding, []plugins.SecretBinding{githubOpt}); err == nil || !strings.Contains(err.Error(), "api.github.com") {
		t.Fatalf("expected host collision error between provider and GITHUB_TOKEN, got %v", err)
	}
}
