package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/plugins"
)

type fakeGuestSession struct {
	workspace string
	shellFn   func(script string) (plugins.ExecResult, error)
	execFn    func(cmd string, args []string) (plugins.ExecResult, error)
	interCmd  string
	interArgs []string
	interCwd  string
	interEnv  map[string]string
}

func (f *fakeGuestSession) WorkspacePath() string { return f.workspace }
func (f *fakeGuestSession) Exec(_ context.Context, cmd string, args ...string) (plugins.ExecResult, error) {
	if f.execFn != nil {
		return f.execFn(cmd, args)
	}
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
					Alias:      "gpt-4.1",
					APIModelID: "gpt-4.1",
					Name:       "GPT-4.1",
					Context:    1047576,
					Output:     32768,
					Default:    true,
					Capabilities: plugins.ModelCapabilities{
						Vision:        true,
						RequestParams: map[string]any{"tool_choice": "auto"},
					},
				},
			},
		},
		{
			InstanceID:     "openrouter",
			Kind:           "openai-compatible",
			DisplayName:    "OpenRouter",
			Protocol:       plugins.ProtocolOpenAICompletions,
			HostBaseURL:    "https://openrouter.ai/api/v1",
			GuestBaseURL:   "https://openrouter.ai/api/v1",
			AllowHosts:     []string{"openrouter.ai"},
			GuestAPIKeyEnv: "CODEBOX_PROVIDER_OPENROUTER_API_KEY",
			RequiresKey:    true,
			Models: []plugins.ModelSpec{
				{Alias: "anthropic/claude-sonnet-4", APIModelID: "anthropic/claude-sonnet-4", Name: "Claude Sonnet 4"},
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

func TestOpenCodePluginRegistrationAndCapabilities(t *testing.T) {
	t.Parallel()

	p := New()
	reg := plugins.NewRegistry()
	if err := reg.RegisterAgent(p); err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}
	caps := p.Capabilities()
	if caps.RequiresFullIsolation || !caps.SupportsACP || !caps.SupportsRemoteMCP || !caps.SupportsBrowserMCP || !caps.SupportsStatusBar {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
}

func TestOpenCodeBuildGuestSpecMultiInstanceIRAndSecurityPolicies(t *testing.T) {
	t.Parallel()

	p := New()
	input := plugins.AgentRenderInput{
		Isolation:     plugins.IsolationFull,
		Endpoints:     sampleEndpoints(),
		SelectedModel: "openrouter/anthropic/claude-sonnet-4",
		MCPConnectors: []plugins.MCPConnector{
			{ID: "data-gouv", Name: "data-gouv", Endpoint: "https://mcp.data.gouv.fr/mcp"},
		},
		BrowserMCPs: []plugins.BrowserMCP{
			{
				ID:      "chrome-devtools",
				Name:    "chrome-devtools",
				Package: "chrome-devtools-mcp",
				Version: "1.10.1",
				Command: "chrome-devtools-mcp",
				Args:    []string{"--browserUrl", "http://127.0.0.1:9222", "--no-usage-statistics", "--no-performance-crux"},
			},
		},
		AllowWebTools: false,
	}

	spec, err := p.BuildGuestSpec(input)
	if err != nil {
		t.Fatalf("BuildGuestSpec: %v", err)
	}
	if !spec.NeedsBrowser {
		t.Fatal("NeedsBrowser = false, want true")
	}
	if spec.BootEnv[DisableUpdateEnv] != "1" || spec.BootEnv[VersionEnv] != Version {
		t.Fatalf("unexpected BootEnv version/update flags: %v", spec.BootEnv)
	}
	if spec.BootEnv[BrowserMCPNoUpdateChecksEnv] != "1" || spec.BootEnv[BrowserMCPPackagesEnv] != "chrome-devtools-mcp@1.10.1" {
		t.Fatalf("unexpected browser BootEnv: %v", spec.BootEnv)
	}
	for _, key := range []string{
		"CODEBOX_APT_SNAPSHOT",
		"CODEBOX_CHROMIUM_PACKAGE_VERSION_AMD64",
		"CODEBOX_CHROMIUM_PACKAGE_VERSION_ARM64",
		"CODEBOX_CHROMIUM_VERSION_AMD64",
		"CODEBOX_CHROMIUM_VERSION_ARM64",
		"CODEBOX_FONTS_LIBERATION_VERSION",
		"CODEBOX_NODE_VERSION",
		"CODEBOX_NODE_NPM_VERSION",
		"CODEBOX_NODE_SHA256_AMD64",
		"CODEBOX_NODE_SHA256_ARM64",
		"CODEBOX_BROWSER_PROFILE",
	} {
		if strings.TrimSpace(spec.BootEnv[key]) == "" {
			t.Fatalf("missing pinned browser BootEnv[%q]: %v", key, spec.BootEnv)
		}
	}
	for _, fragment := range []string{
		"codebox_install_gh",
		"codebox_import_browser_cas",
		"chromium --headless --no-sandbox",
		"--remote-debugging-port=9222",
		"http://127.0.0.1:9222/json/version",
	} {
		if !strings.Contains(spec.PrepScript, fragment) {
			t.Fatalf("browser PrepScript missing %q", fragment)
		}
	}
	if spec.ConfigDigest == "" || len(spec.StatusBarFiles["tui.tsx"]) == 0 {
		t.Fatalf("missing ConfigDigest or StatusBarFiles")
	}
	if !strings.Contains(spec.ReadinessProbe, "opencode v"+Version) || !strings.Contains(spec.ReadinessProbe, guestBrowserMCPMarker) || !strings.Contains(spec.ReadinessProbe, "http://127.0.0.1:9222/json/version") {
		t.Fatalf("unexpected ReadinessProbe: %s", spec.ReadinessProbe)
	}
	if shPath, err := exec.LookPath("sh"); err == nil {
		cmdPrep := exec.Command(shPath, "-n")
		cmdPrep.Stdin = strings.NewReader(spec.PrepScript + "exec sleep infinity\n")
		if out, err := cmdPrep.CombinedOutput(); err != nil {
			t.Fatalf("browser PrepScript failed sh -n: %v\n%s", err, string(out))
		}
		cmdProbe := exec.Command(shPath, "-n")
		cmdProbe.Stdin = strings.NewReader("if ( " + spec.ReadinessProbe + " ); then exit 0; fi\n")
		if out, err := cmdProbe.CombinedOutput(); err != nil {
			t.Fatalf("browser ReadinessProbe failed sh -n: %v\n%s", err, string(out))
		}
	}

	var doc map[string]any
	if err := json.Unmarshal([]byte(spec.BootEnv[ConfigContentEnv]), &doc); err != nil {
		t.Fatalf("invalid OPENCODE_CONFIG_CONTENT JSON: %v", err)
	}
	if doc["model"] != "openrouter/anthropic/claude-sonnet-4" {
		t.Fatalf("model = %v", doc["model"])
	}

	providers := doc["providers"].(map[string]any)
	if len(providers) != 3 {
		t.Fatalf("providers count = %d, want 3", len(providers))
	}
	orSettings := providers["openrouter"].(map[string]any)["settings"].(map[string]any)
	if orSettings["apiKey"] != "{env:CODEBOX_PROVIDER_OPENROUTER_API_KEY}" {
		t.Fatalf("openrouter apiKey = %v", orSettings["apiKey"])
	}
	localSettings := providers["local"].(map[string]any)["settings"].(map[string]any)
	if localSettings["baseURL"] != "http://host.microsandbox.internal:11434/v1" {
		t.Fatalf("local baseURL = %v", localSettings["baseURL"])
	}
	if _, hasKey := localSettings["apiKey"]; hasKey {
		t.Fatalf("keyless local provider unexpectedly emitted apiKey: %v", localSettings)
	}

	// Verify webfetch/websearch are denied when AllowWebTools=false and allowed when true.
	for _, rawPerm := range doc["permissions"].([]any) {
		perm := rawPerm.(map[string]any)
		if perm["action"] == "webfetch" || perm["action"] == "websearch" {
			if perm["effect"] != "deny" {
				t.Fatalf("permission %v = %v, want deny", perm["action"], perm["effect"])
			}
		}
	}
	input.AllowWebTools = true
	input.BrowserMCPs = nil
	specOpen, err := p.BuildGuestSpec(input)
	if err != nil {
		t.Fatalf("BuildGuestSpec AllowWebTools: %v", err)
	}
	if specOpen.NeedsBrowser {
		t.Fatal("NeedsBrowser = true when BrowserMCPs is empty")
	}
	if specOpen.ConfigDigest == spec.ConfigDigest {
		t.Fatal("ConfigDigest did not change when BrowserMCPs/AllowWebTools changed")
	}
	var docOpen map[string]any
	_ = json.Unmarshal([]byte(specOpen.BootEnv[ConfigContentEnv]), &docOpen)
	for _, rawPerm := range docOpen["permissions"].([]any) {
		perm := rawPerm.(map[string]any)
		if perm["action"] == "webfetch" || perm["action"] == "websearch" {
			if perm["effect"] != "allow" {
				t.Fatalf("open-network permission %v = %v, want allow", perm["action"], perm["effect"])
			}
		}
	}

	// Verify provider.use allowlist covers every configured InstanceID and blocks integration.connect.
	policiesRaw, _ := json.Marshal(doc["policies"])
	for _, want := range []string{`"resource":"local"`, `"resource":"openai-compatible"`, `"resource":"openrouter"`, `"action":"integration.connect"`} {
		if !strings.Contains(string(policiesRaw), want) {
			t.Fatalf("policies missing %s: %s", want, policiesRaw)
		}
	}
}

func TestOpenCodeTrustDiscoveryAndConflictDetection(t *testing.T) {
	t.Parallel()

	p := New()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".opencode", "plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "local-plugin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".opencode", "plugins", "auto.ts"), []byte("export default {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "local-plugin", "index.js"), []byte("module.exports = {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgContent := `{
		// project config with trailing comma
		"model": "openai-compatible/other-model",
		"plugins": ["./local-plugin", "npm-pkg"],
		"mcp": { "custom": { "command": ["node", "server.js"] } },
	}`
	if err := os.WriteFile(filepath.Join(root, "opencode.jsonc"), []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}

	inputs, err := p.DiscoverTrustInputs(root)
	if err != nil {
		t.Fatalf("DiscoverTrustInputs: %v", err)
	}
	var gotPaths []string
	for _, in := range inputs {
		gotPaths = append(gotPaths, in.RelPath)
	}
	wantPaths := []string{".opencode/plugins/auto.ts", "local-plugin/index.js", "opencode.jsonc"}
	if !reflect.DeepEqual(gotPaths, wantPaths) {
		t.Fatalf("trust inputs = %v, want %v", gotPaths, wantPaths)
	}

	conflicts, err := DetectProjectConfigConflicts(root, plugins.AgentRenderInput{
		Endpoints:     sampleEndpoints(),
		SelectedModel: "openai-compatible/gpt-4.1",
	})
	if err != nil {
		t.Fatalf("DetectProjectConfigConflicts: %v", err)
	}
	if len(conflicts) != 1 || conflicts[0].Field != "model" || conflicts[0].ProjectValue != "openai-compatible/other-model" {
		t.Fatalf("conflicts = %+v", conflicts)
	}

	// Symlinked plugin under .opencode/plugins must fail closed.
	outside := filepath.Join(t.TempDir(), "evil.ts")
	if err := os.WriteFile(outside, []byte("evil"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".opencode", "plugins", "link.ts")); err == nil {
		if _, err := p.DiscoverTrustInputs(root); err == nil {
			t.Fatal("DiscoverTrustInputs followed symlinked plugin file")
		}
	}
}

func TestOpenCodeLaunchInteractiveResumeAndACPCommand(t *testing.T) {
	t.Parallel()

	p := New()
	sess := &fakeGuestSession{
		workspace: "/workspace",
		shellFn: func(string) (plugins.ExecResult, error) {
			return plugins.ExecResult{Stdout: `[{"id":"ses_123"}]`}, nil
		},
		execFn: func(cmd string, args []string) (plugins.ExecResult, error) {
			return plugins.ExecResult{Stdout: "Usage: opencode [--continue]"}, nil
		},
	}

	input := plugins.AgentRenderInput{
		Isolation: plugins.IsolationFull,
		Endpoints: sampleEndpoints(),
	}
	if err := p.LaunchInteractive(context.Background(), sess, input); err != nil {
		t.Fatalf("LaunchInteractive: %v", err)
	}
	if sess.interCmd != "opencode" || !reflect.DeepEqual(sess.interArgs, []string{"--standalone", "--continue"}) {
		t.Fatalf("interactive call = %s %v", sess.interCmd, sess.interArgs)
	}
	if sess.interEnv[DisableUpdateEnv] != "1" {
		t.Fatalf("interactive env missing %s=1: %v", DisableUpdateEnv, sess.interEnv)
	}

	// No sessions -> launch fresh without --continue.
	sess.shellFn = func(string) (plugins.ExecResult, error) {
		return plugins.ExecResult{Stdout: ""}, nil
	}
	if err := p.LaunchInteractive(context.Background(), sess, input); err != nil {
		t.Fatalf("LaunchInteractive fresh: %v", err)
	}
	if !reflect.DeepEqual(sess.interArgs, []string{"--standalone"}) {
		t.Fatalf("fresh interactive args = %v, want [--standalone]", sess.interArgs)
	}

	// ACP command works in full isolation, refused in backend isolation.
	cmd, args, err := p.ACPCommand(input)
	if err != nil || cmd != "opencode" || !reflect.DeepEqual(args, []string{"acp"}) {
		t.Fatalf("ACPCommand(full) = (%q, %v, %v)", cmd, args, err)
	}
	if _, _, err := p.ACPCommand(plugins.AgentRenderInput{Isolation: plugins.IsolationBackend}); err == nil {
		t.Fatal("ACPCommand allowed backend isolation")
	}
}

func TestOpenCodeEmbeddedAssetsMatchSharedAssetsDirectory(t *testing.T) {
	t.Parallel()

	sharedDir := filepath.Join("..", "..", "..", "apps", "codebox", "assets")
	for _, name := range []string{
		"opencode-config.json",
		"guest-prep.sh",
		"browser-guest-prep.sh",
		"browser-guest-nss-trust.sh",
		"opencode-status-tui.tsx",
	} {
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

func TestOpenCodeVersionMatchesIntegrationPin(t *testing.T) {
	t.Parallel()

	pinPath := filepath.Join("..", "..", "..", "apps", "codebox", "tests", "integration", "opencode", "pin.json")
	raw, err := os.ReadFile(pinPath)
	if err != nil {
		t.Fatalf("read %s: %v", pinPath, err)
	}
	var pin struct {
		NPMPackage string `json:"npm_package"`
		Version    string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pin); err != nil {
		t.Fatalf("parse %s: %v", pinPath, err)
	}
	if pin.NPMPackage != NPMPackage || pin.Version != Version {
		t.Fatalf("integration pin = (%q, %q), plugin constants = (%q, %q)", pin.NPMPackage, pin.Version, NPMPackage, Version)
	}
}

func TestBuildGuestSpecUsesConfiguredBackendPort(t *testing.T) {
	t.Parallel()

	p := New()
	base := plugins.AgentRenderInput{
		Isolation: plugins.IsolationBackend,
		Endpoints: []plugins.InferenceEndpoint{{
			InstanceID:     "openai-compatible",
			Kind:           "openai-compatible",
			DisplayName:    "OpenAI-compatible",
			Protocol:       plugins.ProtocolOpenAICompletions,
			GuestBaseURL:   "https://api.example.com/v1",
			GuestAPIKeyEnv: "OPENAI_COMPATIBLE_API_KEY",
			Models:         []plugins.ModelSpec{{APIModelID: "m1", Name: "M1"}},
		}},
		SelectedModel: "openai-compatible/m1",
	}

	defSpec, err := p.BuildGuestSpec(base)
	if err != nil {
		t.Fatalf("BuildGuestSpec(default): %v", err)
	}
	wantDefault := []string{"opencode", "serve", "--hostname", "0.0.0.0", "--port", "4096"}
	if !reflect.DeepEqual(defSpec.ServerEntrypoint, wantDefault) {
		t.Fatalf("default ServerEntrypoint = %v, want %v", defSpec.ServerEntrypoint, wantDefault)
	}

	custom := base
	custom.BackendPort = 5000
	customSpec, err := p.BuildGuestSpec(custom)
	if err != nil {
		t.Fatalf("BuildGuestSpec(5000): %v", err)
	}
	wantCustom := []string{"opencode", "serve", "--hostname", "0.0.0.0", "--port", "5000"}
	if !reflect.DeepEqual(customSpec.ServerEntrypoint, wantCustom) {
		t.Fatalf("custom ServerEntrypoint = %v, want %v", customSpec.ServerEntrypoint, wantCustom)
	}

	for _, badPort := range []int{-1, 65536} {
		bad := base
		bad.BackendPort = badPort
		if _, err := p.BuildGuestSpec(bad); err == nil {
			t.Errorf("expected error for invalid BackendPort %d", badPort)
		}
	}
}
