package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/plugins"
)

type fakeGuestSession struct {
	workspace string
	shellFn   func(script string) (plugins.ExecResult, error)
	interCmd  string
	interArgs []string
	interCwd  string
	interEnv  map[string]string
}

func (f *fakeGuestSession) WorkspacePath() string { return f.workspace }
func (f *fakeGuestSession) Exec(context.Context, string, ...string) (plugins.ExecResult, error) {
	return plugins.ExecResult{}, nil
}
func (f *fakeGuestSession) ExecShell(_ context.Context, script string) (plugins.ExecResult, error) {
	if f.shellFn != nil {
		return f.shellFn(script)
	}
	return plugins.ExecResult{}, nil
}
func (f *fakeGuestSession) ExecInteractive(_ context.Context, cwd string, env map[string]string, cmd string, args ...string) error {
	f.interCwd = cwd
	f.interEnv = env
	f.interCmd = cmd
	f.interArgs = append([]string(nil), args...)
	return nil
}
func (f *fakeGuestSession) CopyFile(context.Context, string, string, os.FileMode) error { return nil }
func (f *fakeGuestSession) WriteBytes(context.Context, []byte, string, os.FileMode) error {
	return nil
}

func sampleEndpoints() []plugins.InferenceEndpoint {
	return []plugins.InferenceEndpoint{
		{
			InstanceID:     "openai-compatible",
			Kind:           "openai-compatible",
			DisplayName:    "OpenAI Compatible",
			Protocol:       plugins.ProtocolOpenAICompletions,
			HostBaseURL:    "https://api.openai.com/v1",
			GuestBaseURL:   "https://api.openai.com/v1",
			AllowHosts:     []string{"api.openai.com"},
			GuestAPIKeyEnv: "OPENAI_COMPATIBLE_API_KEY",
			RequiresKey:    true,
			Models: []plugins.ModelSpec{
				{
					Alias:      "unreliable-model",
					APIModelID: "vendor/unreliable-v1",
					Name:       "Unreliable Stream",
					Default:    true,
					Capabilities: plugins.ModelCapabilities{
						StreamingToolCallsUnreliable: true,
						StreamingToolCallsNote:       "streaming tool calls are unreliable for this model",
					},
				},
				{
					Alias:      "coder-fast",
					APIModelID: "gpt-4.1-mini",
					Name:       "GPT-4.1 Mini",
					Context:    1047576,
					Output:     32768,
					Default:    true,
					Capabilities: plugins.ModelCapabilities{
						Vision:    true,
						Reasoning: false,
					},
				},
			},
		},
		{
			InstanceID:   "local",
			Kind:         "local",
			DisplayName:  "Ollama",
			Protocol:     plugins.ProtocolOpenAICompletions,
			HostBaseURL:  "http://127.0.0.1:11434/v1",
			GuestBaseURL: "http://host.microsandbox.internal:11434/v1",
			LocalPort:    11434,
			RequiresKey:  false,
			Models: []plugins.ModelSpec{
				{Alias: "qwen2.5-coder", APIModelID: "qwen2.5-coder", Name: "Qwen 2.5 Coder"},
			},
		},
	}
}

func TestPiPluginRegistrationAndConstraints(t *testing.T) {
	t.Parallel()

	p := New()
	reg := plugins.NewRegistry()
	if err := reg.RegisterAgent(p); err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}
	caps := p.Capabilities()
	if !caps.RequiresFullIsolation || !caps.RequiresReliableToolStream || caps.SupportsACP || !caps.SupportsRemoteMCP || caps.SupportsBrowserMCP || !caps.SupportsStatusBar {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	// Backend isolation refused.
	if err := p.ValidateSelection(plugins.AgentRenderInput{Isolation: plugins.IsolationBackend, Endpoints: sampleEndpoints()}); err == nil {
		t.Fatal("Pi allowed backend isolation")
	}
	// Browser MCP refused.
	if err := p.ValidateSelection(plugins.AgentRenderInput{
		Isolation:   plugins.IsolationFull,
		Endpoints:   sampleEndpoints(),
		BrowserMCPs: []plugins.BrowserMCP{{ID: "chrome-devtools", Name: "chrome-devtools", Package: "chrome-devtools-mcp", Version: "1.10.1", Command: "chrome-devtools-mcp"}},
	}); err == nil {
		t.Fatal("Pi allowed browser MCP")
	}
	// Model marked StreamingToolCallsUnreliable refused with its data-driven note.
	err := p.ValidateSelection(plugins.AgentRenderInput{
		Isolation:     plugins.IsolationFull,
		Endpoints:     sampleEndpoints(),
		SelectedModel: "openai-compatible/unreliable-model",
	})
	if err == nil || !strings.Contains(err.Error(), "streaming tool calls are unreliable for this model") || !strings.Contains(err.Error(), "excluded for Pi") {
		t.Fatalf("unreliable model err = %v", err)
	}
	// ACP refused.
	if _, _, err := p.ACPCommand(plugins.AgentRenderInput{Isolation: plugins.IsolationFull}); err == nil {
		t.Fatal("Pi ACPCommand succeeded")
	}
}

func TestPiBuildGuestSpecFiltersUnreliableModelsAndUsesEnvInterpolation(t *testing.T) {
	t.Parallel()

	p := New()
	input := plugins.AgentRenderInput{
		Isolation: plugins.IsolationFull,
		Endpoints: sampleEndpoints(),
		MCPConnectors: []plugins.MCPConnector{
			{ID: "data-gouv", Name: "data-gouv", Endpoint: "https://mcp.data.gouv.fr/mcp"},
		},
	}

	// DefaultModel must skip the unreliable model even though it appears first with Default=true.
	if got := p.DefaultModel(input.Endpoints); got != "openai-compatible/coder-fast" {
		t.Fatalf("DefaultModel = %q, want openai-compatible/coder-fast", got)
	}

	spec, err := p.BuildGuestSpec(input)
	if err != nil {
		t.Fatalf("BuildGuestSpec: %v", err)
	}
	if spec.NeedsBrowser || len(spec.ServerEntrypoint) != 0 {
		t.Fatalf("unexpected browser/server settings: NeedsBrowser=%v ServerEntrypoint=%v", spec.NeedsBrowser, spec.ServerEntrypoint)
	}
	if spec.BootEnv[VersionEnv] != Version || spec.BootEnv[SkipVersionCheckEnv] != "1" {
		t.Fatalf("unexpected BootEnv version/skip flags: %v", spec.BootEnv)
	}
	if spec.BootEnv[ConfigFingerprintEnv] == "" || spec.ConfigDigest == "" || len(spec.StatusBarFiles["index.ts"]) == 0 {
		t.Fatal("missing fingerprint, digest, or status extension")
	}
	if !strings.Contains(spec.ReadinessProbe, guestPiConfigMarker) || !strings.Contains(spec.ReadinessProbe, ConfigFingerprintEnv) {
		t.Fatalf("unexpected ReadinessProbe: %s", spec.ReadinessProbe)
	}

	var modelsDoc modelsFile
	if err := json.Unmarshal([]byte(spec.BootEnv[ModelsEnv]), &modelsDoc); err != nil {
		t.Fatalf("invalid models.json: %v", err)
	}
	oai := modelsDoc.Providers["openai-compatible"]
	if oai.APIKey != "$OPENAI_COMPATIBLE_API_KEY" || oai.API != "openai-completions" {
		t.Fatalf("openai-compatible provider = %+v", oai)
	}
	if len(oai.Models) != 1 || oai.Models[0].ID != "gpt-4.1-mini" {
		t.Fatalf("openai-compatible models = %+v, want only reliable gpt-4.1-mini", oai.Models)
	}
	loc := modelsDoc.Providers["local"]
	if loc.APIKey != "local" || loc.BaseURL != "http://host.microsandbox.internal:11434/v1" {
		t.Fatalf("local provider = %+v", loc)
	}

	var mcpDoc mcpFile
	if err := json.Unmarshal([]byte(spec.BootEnv[MCPEnv]), &mcpDoc); err != nil {
		t.Fatalf("invalid mcp.json: %v", err)
	}
	if !mcpDoc.MCPServers["data-gouv"].Enabled || mcpDoc.MCPServers["data-gouv"].URL != "https://mcp.data.gouv.fr/mcp" {
		t.Fatalf("mcpDoc = %+v", mcpDoc)
	}
}

func TestPiLaunchInteractiveResolvesWireModelAndResume(t *testing.T) {
	t.Parallel()

	p := New()
	sess := &fakeGuestSession{
		workspace: "/workspace",
		shellFn: func(script string) (plugins.ExecResult, error) {
			return plugins.ExecResult{Stdout: "/root/.pi/agent/sessions/s1.jsonl\n"}, nil
		},
	}

	input := plugins.AgentRenderInput{
		Isolation:     plugins.IsolationFull,
		Endpoints:     sampleEndpoints(),
		SelectedModel: "openai-compatible/coder-fast",
	}
	if err := p.LaunchInteractive(context.Background(), sess, input); err != nil {
		t.Fatalf("LaunchInteractive: %v", err)
	}
	if sess.interCmd != "pi" || !reflect.DeepEqual(sess.interArgs, []string{"--model", "openai-compatible/gpt-4.1-mini", "--continue"}) {
		t.Fatalf("interactive call = %s %v", sess.interCmd, sess.interArgs)
	}
	if sess.interEnv[SkipVersionCheckEnv] != "1" {
		t.Fatalf("missing %s=1", SkipVersionCheckEnv)
	}

	// No saved session -> no --continue.
	sess.shellFn = func(string) (plugins.ExecResult, error) {
		return plugins.ExecResult{Stdout: ""}, nil
	}
	if err := p.LaunchInteractive(context.Background(), sess, input); err != nil {
		t.Fatalf("LaunchInteractive fresh: %v", err)
	}
	if !reflect.DeepEqual(sess.interArgs, []string{"--model", "openai-compatible/gpt-4.1-mini"}) {
		t.Fatalf("fresh args = %v", sess.interArgs)
	}
}

func TestPiResolveWireModelRefPreservesMatchingPrefixAPIModelID(t *testing.T) {
	t.Parallel()

	input := plugins.AgentRenderInput{
		Isolation:     plugins.IsolationFull,
		SelectedModel: "anthropic/sonnet",
		Endpoints: []plugins.InferenceEndpoint{{
			InstanceID:     "anthropic",
			Kind:           "openai-compatible",
			DisplayName:    "Anthropic Gateway",
			Protocol:       plugins.ProtocolOpenAICompletions,
			HostBaseURL:    "https://gateway.example.com/v1",
			GuestBaseURL:   "https://gateway.example.com/v1",
			AllowHosts:     []string{"gateway.example.com"},
			GuestAPIKeyEnv: "CODEBOX_PROVIDER_ANTHROPIC_API_KEY",
			RequiresKey:    true,
			Models: []plugins.ModelSpec{{
				Alias:      "sonnet",
				APIModelID: "anthropic/claude-sonnet-4",
				Name:       "Claude Sonnet 4",
				Default:    true,
			}},
		}},
	}
	cfgJSON, err := ComposeModelsConfig(input)
	if err != nil {
		t.Fatalf("ComposeModelsConfig: %v", err)
	}
	if !strings.Contains(cfgJSON, `"id": "anthropic/claude-sonnet-4"`) {
		t.Fatalf("ComposeModelsConfig did not register full API model ID: %s", cfgJSON)
	}
	if got := ResolveWireModelRef(input); got != "anthropic/anthropic/claude-sonnet-4" {
		t.Fatalf("ResolveWireModelRef = %q, want %q", got, "anthropic/anthropic/claude-sonnet-4")
	}
}

func TestPiTrustDiscoveryHandlesDeclaredExtensionsPackagesGlobsAndRefusesEscapes(t *testing.T) {
	t.Parallel()

	p := New()
	root := t.TempDir()
	for _, dir := range []string{".pi/extensions", "hooks", "local-pkg"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".pi", "extensions", "auto.ts"), []byte("export {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hooks", "lint.ts"), []byte("export {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "local-pkg", "mod.js"), []byte("module.exports = {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := `{
		"extensions": ["../hooks/*.ts", "!../hooks/ignored.ts"],
		"packages": [
			"npm:some-remote-pkg",
			{"source": "../local-pkg"}
		]
	}`
	if err := os.WriteFile(filepath.Join(root, ".pi", "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}

	inputs, err := p.DiscoverTrustInputs(root)
	if err != nil {
		t.Fatalf("DiscoverTrustInputs: %v", err)
	}
	var got []string
	for _, in := range inputs {
		got = append(got, in.RelPath)
	}
	want := []string{".pi/extensions/auto.ts", ".pi/settings.json", "hooks/lint.ts", "local-pkg/mod.js"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("trust inputs = %v, want %v", got, want)
	}

	// Home-relative, escaping, and root-anchored glob entries must all fail closed.
	for _, bad := range []string{
		`{"extensions": ["~/evil.ts"]}`,
		`{"extensions": ["../../outside.ts"]}`,
		`{"extensions": ["../*.ts"]}`,
	} {
		badRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(badRoot, ".pi"), 0o700)
		_ = os.WriteFile(filepath.Join(badRoot, ".pi", "settings.json"), []byte(bad), 0o600)
		if _, err := p.DiscoverTrustInputs(badRoot); err == nil {
			t.Errorf("DiscoverTrustInputs accepted unsafe settings %s", bad)
		}
	}
}

func TestPiEmbeddedAssetsMatchSharedAssetsDirectory(t *testing.T) {
	t.Parallel()

	sharedDir := filepath.Join("..", "..", "..", "apps", "codebox", "assets")
	for _, name := range []string{"pi-guest-prep.sh", "pi-status-extension.ts"} {
		embedded, err := embeddedAssets.ReadFile("assets/" + name)
		if err != nil {
			t.Fatalf("read embedded %s: %v", name, err)
		}
		shared, err := os.ReadFile(filepath.Join(sharedDir, name))
		if err != nil {
			t.Fatalf("read shared %s: %v", name, err)
		}
		if !bytes.Equal(embedded, shared) {
			t.Errorf("embedded %s drifted from apps/codebox/assets/%s", name, name)
		}
	}
}
