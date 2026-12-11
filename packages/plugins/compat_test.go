package plugins

import (
	"strings"
	"testing"
)

func fullFeaturedRuntime() fakeRuntimePlugin {
	return fakeRuntimePlugin{
		meta: PluginMeta{ID: "microsandbox", DisplayName: "Microsandbox"},
		caps: RuntimeCapabilities{
			WorkspaceMode:        WorkspaceSealed,
			SecretTransport:      SecretTransportProxy,
			SupportsBackendMode:  true,
			SupportsNonTTYStream: true,
			SupportsHostLoopback: true,
			SupportsPortForward:  true,
			SupportsEgressPolicy: true,
			SupportsBrowserImage: true,
			SupportsReconcile:    true,
		},
	}
}

func plaintextRuntime() fakeRuntimePlugin {
	return fakeRuntimePlugin{
		meta: PluginMeta{ID: "agent-vm", DisplayName: "agent-vm"},
		caps: RuntimeCapabilities{
			WorkspaceMode:        WorkspaceMounted,
			SecretTransport:      SecretTransportPlaintext,
			SupportsBackendMode:  true,
			SupportsNonTTYStream: false,
			SupportsHostLoopback: false,
			SupportsPortForward:  false,
			SupportsEgressPolicy: false,
			SupportsBrowserImage: false,
		},
	}
}

func fullFeaturedAgent() fakeAgentPlugin {
	return fakeAgentPlugin{
		meta: PluginMeta{ID: "opencode", DisplayName: "OpenCode"},
		caps: AgentCapabilities{
			SupportedProtocols: []WireProtocol{ProtocolOpenAICompletions},
			SupportsACP:        true,
			SupportsRemoteMCP:  true,
			SupportsBrowserMCP: true,
			SupportsStatusBar:  true,
		},
	}
}

func fullOnlyAgent() fakeAgentPlugin {
	return fakeAgentPlugin{
		meta: PluginMeta{ID: "pi", DisplayName: "Pi"},
		caps: AgentCapabilities{
			SupportedProtocols:         []WireProtocol{ProtocolOpenAICompletions},
			RequiresFullIsolation:      true,
			RequiresReliableToolStream: true,
			SupportsACP:                false,
			SupportsRemoteMCP:          true,
			SupportsBrowserMCP:         false,
			SupportsStatusBar:          true,
		},
	}
}

func TestValidateCompatibilityHappyPath(t *testing.T) {
	t.Parallel()

	req := CompatibilityRequest{
		Runtime: fullFeaturedRuntime(),
		Agent:   fullFeaturedAgent(),
		ProviderCaps: map[string]ProviderCapabilities{
			"openai-compatible": {MultiInstance: true, RequiresAPIKey: true},
			"local":             {MultiInstance: true, RequiresHostLoop: true},
		},
		Endpoints: []InferenceEndpoint{
			{
				InstanceID:  "openrouter",
				Kind:        "openai-compatible",
				Protocol:    ProtocolOpenAICompletions,
				RequiresKey: true,
				Models: []ModelSpec{
					{Alias: "sonnet", APIModelID: "anthropic/claude-sonnet-4"},
				},
			},
			{
				InstanceID: "ollama",
				Kind:       "local",
				Protocol:   ProtocolOpenAICompletions,
				LocalPort:  11434,
			},
		},
		SelectedModel: "openrouter/sonnet",
		Isolation:     IsolationFull,
		NetworkMode:   NetworkModeOpen,
		UseACP:        true,
		UseRemoteMCP:  true,
		UseBrowserMCP: true,
		HasPorts:      true,
	}
	if err := ValidateCompatibility(req); err != nil {
		t.Fatalf("ValidateCompatibility(happy path): %v", err)
	}
}

func TestValidateCompatibilityMatrixFailures(t *testing.T) {
	t.Parallel()

	openAIEndpoint := InferenceEndpoint{
		InstanceID:  "openai-compatible",
		Kind:        "openai-compatible",
		Protocol:    ProtocolOpenAICompletions,
		RequiresKey: true,
		Models: []ModelSpec{
			{Alias: "reliable-model", APIModelID: "org/reliable-model"},
			{
				Alias:      "flaky-stream",
				APIModelID: "org/flaky-stream",
				Capabilities: ModelCapabilities{
					StreamingToolCallsUnreliable: true,
					StreamingToolCallsNote:       "instable en streaming sur cet endpoint",
				},
			},
		},
	}

	cases := []struct {
		name    string
		req     CompatibilityRequest
		wantSub string
	}{
		{
			name:    "nil runtime",
			req:     CompatibilityRequest{Agent: fullFeaturedAgent()},
			wantSub: "aucun runtime",
		},
		{
			name:    "nil agent",
			req:     CompatibilityRequest{Runtime: fullFeaturedRuntime()},
			wantSub: "aucun agent",
		},
		{
			name:    "invalid isolation",
			req:     CompatibilityRequest{Runtime: fullFeaturedRuntime(), Agent: fullFeaturedAgent(), Isolation: "hybrid"},
			wantSub: "niveau d'isolation invalide",
		},
		{
			name:    "invalid network mode",
			req:     CompatibilityRequest{Runtime: fullFeaturedRuntime(), Agent: fullFeaturedAgent(), NetworkMode: "wild"},
			wantSub: "mode réseau invalide",
		},
		{
			name: "agent requires full isolation",
			req: CompatibilityRequest{
				Runtime:   fullFeaturedRuntime(),
				Agent:     fullOnlyAgent(),
				Isolation: IsolationBackend,
			},
			wantSub: "isolation full",
		},
		{
			name: "runtime lacks backend mode",
			req: CompatibilityRequest{
				Runtime: fakeRuntimePlugin{
					meta: PluginMeta{ID: "full-only-rt", DisplayName: "FullOnly"},
					caps: RuntimeCapabilities{WorkspaceMode: WorkspaceSealed, SecretTransport: SecretTransportProxy, SupportsBackendMode: false},
				},
				Agent:     fullFeaturedAgent(),
				Isolation: IsolationBackend,
			},
			wantSub: "ne prend pas en charge l'isolation backend",
		},
		{
			name: "ACP requires full isolation",
			req: CompatibilityRequest{
				Runtime:   fullFeaturedRuntime(),
				Agent:     fullFeaturedAgent(),
				Isolation: IsolationBackend,
				UseACP:    true,
			},
			wantSub: "ACP nécessite l'isolation full",
		},
		{
			name: "ACP rejected when runtime lacks NonTTY stream",
			req: CompatibilityRequest{
				Runtime: plaintextRuntime(),
				Agent:   fullFeaturedAgent(),
				UseACP:  true,
			},
			wantSub: "flux ACP non-TTY",
		},
		{
			name: "ACP rejected when agent lacks ACP",
			req: CompatibilityRequest{
				Runtime: fullFeaturedRuntime(),
				Agent:   fullOnlyAgent(),
				UseACP:  true,
			},
			wantSub: "ne prend pas en charge ACP",
		},
		{
			name: "remote MCP rejected when agent lacks it",
			req: CompatibilityRequest{
				Runtime: fullFeaturedRuntime(),
				Agent: fakeAgentPlugin{
					meta: PluginMeta{ID: "minimal", DisplayName: "Minimal"},
					caps: AgentCapabilities{SupportedProtocols: []WireProtocol{ProtocolOpenAICompletions}},
				},
				UseRemoteMCP: true,
			},
			wantSub: "connecteurs MCP distants",
		},
		{
			name: "browser MCP rejected when agent lacks it",
			req: CompatibilityRequest{
				Runtime:       fullFeaturedRuntime(),
				Agent:         fullOnlyAgent(),
				UseBrowserMCP: true,
			},
			wantSub: "profil navigateur MCP",
		},
		{
			name: "browser MCP rejected when runtime lacks browser image",
			req: CompatibilityRequest{
				Runtime:       plaintextRuntime(),
				Agent:         fullFeaturedAgent(),
				UseBrowserMCP: true,
			},
			wantSub: "image ou de profil navigateur MCP",
		},
		{
			name: "ports rejected when runtime lacks port forwarding",
			req: CompatibilityRequest{
				Runtime:  plaintextRuntime(),
				Agent:    fullFeaturedAgent(),
				HasPorts: true,
			},
			wantSub: "redirection de ports",
		},
		{
			name: "egress policy rejected when runtime lacks support",
			req: CompatibilityRequest{
				Runtime:     plaintextRuntime(),
				Agent:       fullFeaturedAgent(),
				NetworkMode: NetworkModeRegistries,
			},
			wantSub: "politique réseau",
		},
		{
			name: "host loopback rejected via LocalPort",
			req: CompatibilityRequest{
				Runtime: plaintextRuntime(),
				Agent:   fullFeaturedAgent(),
				Endpoints: []InferenceEndpoint{
					{InstanceID: "ollama", Kind: "local", Protocol: ProtocolOpenAICompletions, LocalPort: 11434},
				},
			},
			wantSub: "loopback hôte",
		},
		{
			name: "host loopback rejected via ProviderCaps",
			req: CompatibilityRequest{
				Runtime:      plaintextRuntime(),
				Agent:        fullFeaturedAgent(),
				ProviderCaps: map[string]ProviderCapabilities{"local": {RequiresHostLoop: true}},
				Endpoints: []InferenceEndpoint{
					{InstanceID: "ollama", Kind: "local", Protocol: ProtocolOpenAICompletions},
				},
			},
			wantSub: "loopback hôte",
		},
		{
			name: "unsupported wire protocol",
			req: CompatibilityRequest{
				Runtime: fullFeaturedRuntime(),
				Agent:   fullFeaturedAgent(),
				Endpoints: []InferenceEndpoint{
					{InstanceID: "anthropic", Kind: "anthropic", Protocol: ProtocolAnthropicMessages, RequiresKey: true},
				},
			},
			wantSub: "protocole \"anthropic-messages\"",
		},
		{
			name: "plaintext runtime requires acknowledgement when provider uses API key",
			req: CompatibilityRequest{
				Runtime:                      plaintextRuntime(),
				Agent:                        fullFeaturedAgent(),
				Endpoints:                    []InferenceEndpoint{openAIEndpoint},
				GuestCredentialsAcknowledged: false,
			},
			wantSub: "--acknowledge-guest-credentials",
		},
		{
			name: "selected model missing instance prefix",
			req: CompatibilityRequest{
				Runtime:       fullFeaturedRuntime(),
				Agent:         fullFeaturedAgent(),
				Endpoints:     []InferenceEndpoint{openAIEndpoint},
				SelectedModel: "reliable-model",
			},
			wantSub: "<fournisseur>/<modèle>",
		},
		{
			name: "selected model targets unconfigured provider instance",
			req: CompatibilityRequest{
				Runtime:       fullFeaturedRuntime(),
				Agent:         fullFeaturedAgent(),
				Endpoints:     []InferenceEndpoint{openAIEndpoint},
				SelectedModel: "mistral/mistral-large",
			},
			wantSub: "fournisseur non configuré",
		},
		{
			name: "empty provider instance id",
			req: CompatibilityRequest{
				Runtime: fullFeaturedRuntime(),
				Agent:   fullFeaturedAgent(),
				Endpoints: []InferenceEndpoint{
					{InstanceID: "", Kind: "openai-compatible", Protocol: ProtocolOpenAICompletions},
				},
			},
			wantSub: "identifiant d'instance de fournisseur invalide",
		},
		{
			name: "slash in provider instance id",
			req: CompatibilityRequest{
				Runtime: fullFeaturedRuntime(),
				Agent:   fullFeaturedAgent(),
				Endpoints: []InferenceEndpoint{
					{InstanceID: "org/sub", Kind: "openai-compatible", Protocol: ProtocolOpenAICompletions},
				},
			},
			wantSub: "identifiant d'instance de fournisseur invalide",
		},
		{
			name: "duplicate provider instance id",
			req: CompatibilityRequest{
				Runtime: fullFeaturedRuntime(),
				Agent:   fullFeaturedAgent(),
				Endpoints: []InferenceEndpoint{
					{InstanceID: "openrouter", Kind: "openai-compatible", Protocol: ProtocolOpenAICompletions, AllowHosts: []string{"openrouter.ai"}, RequiresKey: true},
					{InstanceID: "openrouter", Kind: "openai-compatible", Protocol: ProtocolOpenAICompletions, AllowHosts: []string{"api.example.com"}, RequiresKey: true},
				},
			},
			wantSub: "configuré plusieurs fois",
		},
		{
			name: "shared allow host across keyed providers",
			req: CompatibilityRequest{
				Runtime: fullFeaturedRuntime(),
				Agent:   fullFeaturedAgent(),
				Endpoints: []InferenceEndpoint{
					{InstanceID: "p1", Kind: "openai-compatible", Protocol: ProtocolOpenAICompletions, AllowHosts: []string{"api.example.com"}, RequiresKey: true},
					{InstanceID: "p2", Kind: "openai-compatible", Protocol: ProtocolOpenAICompletions, AllowHosts: []string{"API.EXAMPLE.COM"}, RequiresKey: true},
				},
			},
			wantSub: "partagent l'hôte autorisé",
		},
		{
			name: "unreliable streaming model rejected by agent requiring reliable tool streaming",
			req: CompatibilityRequest{
				Runtime:       fullFeaturedRuntime(),
				Agent:         fullOnlyAgent(),
				Endpoints:     []InferenceEndpoint{openAIEndpoint},
				SelectedModel: "openai-compatible/flaky-stream",
			},
			wantSub: "instable en streaming sur cet endpoint",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCompatibility(tc.req)
			if err == nil {
				t.Fatalf("expected compatibility error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}

	// Keyless local endpoints may share the host-loopback hostname on distinct ports.
	if err := ValidateCompatibility(CompatibilityRequest{
		Runtime: fullFeaturedRuntime(),
		Agent:   fullFeaturedAgent(),
		Endpoints: []InferenceEndpoint{
			{InstanceID: "ollama", Kind: "local", Protocol: ProtocolOpenAICompletions, AllowHosts: []string{"host.microsandbox.internal"}, LocalPort: 11434, RequiresKey: false},
			{InstanceID: "lmstudio", Kind: "local", Protocol: ProtocolOpenAICompletions, AllowHosts: []string{"host.microsandbox.internal"}, LocalPort: 1234, RequiresKey: false},
		},
	}); err != nil {
		t.Fatalf("keyless local providers sharing loopback host should be allowed: %v", err)
	}

	// Zero-value ModelCapabilities must remain accepted by agents requiring reliable tool streaming.
	if err := ValidateCompatibility(CompatibilityRequest{
		Runtime:       fullFeaturedRuntime(),
		Agent:         fullOnlyAgent(),
		Endpoints:     []InferenceEndpoint{openAIEndpoint},
		SelectedModel: "openai-compatible/reliable-model",
	}); err != nil {
		t.Fatalf("zero-value ModelCapabilities should be accepted: %v", err)
	}

	// Agent without RequiresReliableToolStream allows models flagged StreamingToolCallsUnreliable.
	if err := ValidateCompatibility(CompatibilityRequest{
		Runtime:       fullFeaturedRuntime(),
		Agent:         fullFeaturedAgent(),
		Endpoints:     []InferenceEndpoint{openAIEndpoint},
		SelectedModel: "openai-compatible/flaky-stream",
	}); err != nil {
		t.Fatalf("agent without RequiresReliableToolStream should allow flagged model: %v", err)
	}

	// Plaintext runtime succeeds once acknowledged, or when no endpoint requires a key.
	if err := ValidateCompatibility(CompatibilityRequest{
		Runtime:                      plaintextRuntime(),
		Agent:                        fullFeaturedAgent(),
		Endpoints:                    []InferenceEndpoint{openAIEndpoint},
		GuestCredentialsAcknowledged: true,
	}); err != nil {
		t.Fatalf("acknowledged plaintext runtime should succeed: %v", err)
	}
	if err := ValidateCompatibility(CompatibilityRequest{
		Runtime: plaintextRuntime(),
		Agent:   fullFeaturedAgent(),
		Endpoints: []InferenceEndpoint{
			{InstanceID: "keyless", Kind: "openai-compatible", Protocol: ProtocolOpenAICompletions, RequiresKey: false},
		},
		GuestCredentialsAcknowledged: false,
	}); err != nil {
		t.Fatalf("plaintext runtime with keyless endpoint should not require ack: %v", err)
	}
}
