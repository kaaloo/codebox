package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func TestParseArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		action  string
		runtime string
		version bool
	}{
		{"bare attaches", nil, "attach", "", false},
		{"leading runtime flag attaches", []string{"--runtime", "microsandbox"}, "attach", "microsandbox", false},
		{"agent-vm leading runtime flag", []string{"--runtime=agent-vm"}, "attach", "agent-vm", false},
		{"runtime flag then command", []string{"--runtime", "microsandbox", "start"}, "start", "microsandbox", false},
		{"agent-vm command then runtime flag", []string{"start", "--runtime", "agent-vm"}, "start", "agent-vm", false},
		{"command then runtime flag", []string{"start", "--runtime=microsandbox"}, "start", "microsandbox", false},
		{"explicit start", []string{"start", "--runtime", "microsandbox"}, "start", "microsandbox", false},
		{"stop", []string{"stop"}, "stop", "", false},
		{"check", []string{"check"}, "check", "", false},
		{"logs", []string{"logs", "--runtime", "agent-vm"}, "logs", "agent-vm", false},
		{"help", []string{"help"}, "help", "", false},
		{"help flag", []string{"--help"}, "help", "", false},
		{"version subcommand", []string{"version"}, "version", "", false},
		{"version long flag", []string{"--version"}, "attach", "", true},
		{"version short flag", []string{"-V"}, "attach", "", true},
		{"version lowercase alias", []string{"-v"}, "attach", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseArgs(c.args)
			if err != nil {
				t.Fatalf("parseArgs(%v): %v", c.args, err)
			}
			if got.action != c.action {
				t.Errorf("action = %q, want %q", got.action, c.action)
			}
			if got.runtime != c.runtime {
				t.Errorf("runtime = %q, want %q", got.runtime, c.runtime)
			}
			if got.version != c.version {
				t.Errorf("version = %v, want %v", got.version, c.version)
			}
		})
	}
	for _, tc := range []struct {
		arg      string
		wantHint string
	}{
		{"--microsandbox", "--runtime microsandbox"},
		{"--agent-vm", "--runtime agent-vm"},
	} {
		_, err := parseArgs([]string{tc.arg})
		if err == nil || !strings.Contains(err.Error(), tc.wantHint) {
			t.Errorf("parseArgs([%q]) = %v, want rejection pointing to %q", tc.arg, err, tc.wantHint)
		}
	}
	got, err := parseArgs([]string{"--runtime", "microsandbox", "--agent=pi", "--credential-store", "file", "start"})
	if err != nil {
		t.Fatalf("parseArgs generic plugin flags: %v", err)
	}
	if got.runtime != "microsandbox" || got.agent != "pi" || got.credentialStore != "file" || got.action != "start" {
		t.Fatalf("parsed generic plugin flags = %+v", got)
	}
}

func TestParseArgsLogsFollow(t *testing.T) {
	for _, args := range [][]string{{"logs", "--follow", "--runtime", "microsandbox"}, {"--follow", "logs"}} {
		parsed, err := parseArgs(args)
		if err != nil {
			t.Errorf("parseArgs(%v): %v", args, err)
		} else if parsed.action != "logs" || !parsed.follow {
			t.Errorf("parseArgs(%v) = %+v, want logs with follow", args, parsed)
		}
	}
	parsed, err := parseArgs([]string{"logs"})
	if err != nil || parsed.follow {
		t.Fatalf("logs must terminate by default: %+v, %v", parsed, err)
	}
	if _, err := parseArgs([]string{"logs", "--follow", "--follow"}); err == nil {
		t.Fatal("duplicate --follow must be rejected")
	}
	if _, err := parseArgs([]string{"start", "--follow"}); err == nil {
		t.Fatal("--follow must be rejected outside logs")
	}
}

func TestParseArgsNetworkFlag(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"start", "--network", "strict"}, "strict"},
		{[]string{"--network=registries", "start"}, "registries"},
		{[]string{"acp", "--network", "open"}, "open"},
	} {
		parsed, err := parseArgs(tc.args)
		if err != nil {
			t.Fatalf("parseArgs(%v): %v", tc.args, err)
		}
		if parsed.networkMode != tc.want {
			t.Fatalf("parseArgs(%v).networkMode = %q, want %q", tc.args, parsed.networkMode, tc.want)
		}
	}
	for _, bad := range [][]string{
		{"start", "--network"},
		{"start", "--network="},
		{"start", "--network", "strict", "--network", "open"},
	} {
		if _, err := parseArgs(bad); err == nil {
			t.Fatalf("parseArgs(%v) should fail", bad)
		}
	}
}

func TestResolveEnabledOpenAICompatibleModelsKeepsActiveModelAvailable(t *testing.T) {
	setupTestEnv(t)
	path, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	choices := codebox.DefaultOpenAICompatibleModels()
	if err := codebox.WriteUserSettings(codebox.DefaultFS, path, codebox.UserSettings{
		SchemaVersion: 3,
		DefaultModel:  choices[1].Ref(),
		Models:        []string{choices[1].Ref()},
	}); err != nil {
		t.Fatal(err)
	}
	got := resolveEnabledOpenAICompatibleModels(choices[0].Ref())
	var ids []string
	for _, model := range got {
		ids = append(ids, model.ID)
	}
	if len(ids) != 2 || ids[0] != choices[1].OpenCodeID || ids[1] != choices[0].OpenCodeID {
		t.Fatalf("configured model keys = %v; selected and active default models must both be available", ids)
	}
}

func TestResolveEnabledOpenAICompatibleModelsDefaultsToAllCuratedModels(t *testing.T) {
	setupTestEnv(t)
	root := t.TempDir()
	got := resolveEnabledOpenAICompatibleModelsForProject(root, "openai-compatible/gpt-4.1")
	choices := codebox.DefaultOpenAICompatibleModels()
	if len(got) != len(choices) {
		t.Fatalf("default OpenAI-compatible models count = %d (%+v), want all %d curated models", len(got), got, len(choices))
	}
	for i, choice := range choices {
		if got[i].ID != choice.OpenCodeID || got[i].ModelID != choice.ID {
			t.Fatalf("default model[%d] = %+v, want %s (%s)", i, got[i], choice.OpenCodeID, choice.ID)
		}
	}
}

func TestResolveEnabledOpenAICompatibleModelsPrefersProjectManifest(t *testing.T) {
	setupTestEnv(t)
	path, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	choices := codebox.DefaultOpenAICompatibleModels()
	if err := codebox.WriteUserSettings(codebox.DefaultFS, path, codebox.UserSettings{
		SchemaVersion: 3,
		Models:        []string{choices[0].Ref()},
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 9,
		Model:         choices[2].Ref(),
		Models:        []string{choices[2].Ref(), choices[3].Ref()},
	}); err != nil {
		t.Fatal(err)
	}
	got := resolveEnabledOpenAICompatibleModelsForProject(root, choices[2].Ref())
	if len(got) != 2 || got[0].ID != choices[2].OpenCodeID || got[1].ID != choices[3].OpenCodeID {
		t.Fatalf("project manifest models = %+v, want [%s %s]", got, choices[2].OpenCodeID, choices[3].OpenCodeID)
	}
}

func TestResolveProjectWideModelsDoesNotFallBackToUnselectedProvider(t *testing.T) {
	setupTestEnv(t)
	path, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	choices := codebox.DefaultOpenAICompatibleModels()
	if err := codebox.WriteUserSettings(codebox.DefaultFS, path, codebox.UserSettings{
		SchemaVersion: 3,
		Models:        []string{choices[0].Ref(), "mistral/mistral-large-latest"},
	}); err != nil {
		t.Fatal(err)
	}
	providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{
		codebox.DefaultProviderSettings()[0],
		{Kind: codebox.ProviderMistral},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Case 1: project selects only Mistral models -> OpenAI-compatible must not fall back to user/curated models.
	mistralOnlyRoot := t.TempDir()
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(mistralOnlyRoot), codebox.ProjectManifest{
		SchemaVersion: 9,
		Model:         "mistral/mistral-large-latest",
		Models:        []string{"mistral/mistral-large-latest"},
	}); err != nil {
		t.Fatal(err)
	}
	if openAIGot := resolveEnabledOpenAICompatibleModelsForProject(mistralOnlyRoot, "mistral/mistral-large-latest"); len(openAIGot) != 0 {
		t.Fatalf("unchecked OpenAI-compatible models reappeared: %+v", openAIGot)
	}
	// Case 2: project selects only OpenAI-compatible models -> Mistral must not fall back to user settings.
	openAIOnlyRoot := t.TempDir()
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(openAIOnlyRoot), codebox.ProjectManifest{
		SchemaVersion: 9,
		Model:         choices[2].Ref(),
		Models:        []string{choices[2].Ref()},
	}); err != nil {
		t.Fatal(err)
	}
	if overlays := resolveProviderOverlaysForProject(openAIOnlyRoot, providers, choices[2].Ref()); len(overlays) != 0 {
		t.Fatalf("unchecked Mistral models reappeared: %+v", overlays)
	}
}

func TestResolveEnabledOpenAICompatibleModelsMapsCuratedID(t *testing.T) {
	setupTestEnv(t)
	path, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	choice := codebox.DefaultOpenAICompatibleModels()[1]
	if err := codebox.WriteUserSettings(codebox.DefaultFS, path, codebox.UserSettings{
		SchemaVersion: 3,
		DefaultModel:  "openai-compatible/" + choice.ID,
		Models:        []string{"openai-compatible/" + choice.ID},
	}); err != nil {
		t.Fatal(err)
	}
	got := resolveEnabledOpenAICompatibleModels("openai-compatible/" + choice.ID)
	if len(got) != 1 || got[0].ID != choice.OpenCodeID || got[0].Output != choice.Output || got[0].ModelID != choice.ID {
		t.Fatalf("curated model config = %+v", got)
	}
}

func TestResolveModelSelectionCanonicalizesDefaultOpenAICompatibleReference(t *testing.T) {
	setupTestEnv(t)
	choice := codebox.DefaultOpenAICompatibleModels()[1]
	t.Setenv("CODEBOX_MODEL", "openai-compatible/"+choice.ID)
	if got := resolveModelSelection(t.TempDir()); got != choice.Ref() {
		t.Fatalf("model reference = %q, want canonical %q", got, choice.Ref())
	}
}

func TestResolveModelSelectionPreservesRawModelIDForCustomOpenAICompatibleProvider(t *testing.T) {
	setupTestEnv(t)
	path, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	customProvider := codebox.ProviderSettings{
		Kind:          codebox.ProviderOpenAICompatible,
		Name:          "OpenRouter",
		BaseURL:       "https://openrouter.example/v1",
		CredentialRef: "openai-compatible:openrouter.example",
	}
	const rawModelRef = "openai-compatible/openai/gpt-oss-120b"
	if err := codebox.WriteUserSettings(codebox.DefaultFS, path, codebox.UserSettings{
		SchemaVersion: 2,
		DefaultModel:  rawModelRef,
		Models:        []string{rawModelRef},
		Providers:     []codebox.ProviderSettings{customProvider},
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if usesDefaultOpenAICompatibleProviderAt(root) {
		t.Fatal("custom OpenAI-compatible endpoint must not be treated as the default provider")
	}
	got := resolveModelSelection(root)
	if got != rawModelRef {
		t.Fatalf("resolveModelSelection(custom) = %q, want raw %q", got, rawModelRef)
	}
	providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{customProvider})
	if err != nil {
		t.Fatal(err)
	}
	overlays := resolveProviderOverlaysForProject(root, providers, got)
	if len(overlays) != 1 || len(overlays[0].Models) != 1 || overlays[0].Models[0].ID != "openai/gpt-oss-120b" {
		t.Fatalf("custom provider overlay = %+v, want raw model ID openai/gpt-oss-120b", overlays)
	}
}

func TestLocalProviderOverlayFeedsBothOpenCodeAndPi(t *testing.T) {
	setupTestEnv(t)
	root := t.TempDir()
	localPS := codebox.ProviderSettings{Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 8,
		Model:         "local/qwen2.5:3b",
		Models:        []string{"local/qwen2.5:3b", "local/llama3.2:3b"},
		Providers:     []codebox.ProviderSettings{codebox.DefaultProviderSettings()[0], localPS},
	}); err != nil {
		t.Fatal(err)
	}
	providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{codebox.DefaultProviderSettings()[0], localPS})
	if err != nil {
		t.Fatal(err)
	}
	overlays := resolveProviderOverlaysForProject(root, providers, resolveModelSelection(root))
	if len(overlays) != 1 || overlays[0].Kind != string(codebox.ProviderLocal) || len(overlays[0].Models) != 2 {
		t.Fatalf("local provider overlays = %+v", overlays)
	}
	managed := codebox.ManagedOverlay{
		Model:                   resolveModelSelection(root),
		OpenAICompatibleEnabled: true,
		Models:                  resolveEnabledOpenAICompatibleModelsForProject(root, resolveModelSelection(root)),
		Providers:               overlays,
	}
	ocContent, err := codebox.ComposeConfigContent(managed)
	if err != nil {
		t.Fatalf("ComposeConfigContent: %v", err)
	}
	var oc map[string]any
	if err := json.Unmarshal([]byte(ocContent), &oc); err != nil {
		t.Fatal(err)
	}
	if oc["model"] != "local/qwen2.5:3b" {
		t.Fatalf("OpenCode model = %v", oc["model"])
	}
	if _, hasSmall := oc["small_model"]; hasSmall {
		t.Fatalf("small_model must not be emitted: %v", oc["small_model"])
	}
	piContent, err := codebox.ComposePiModelsConfig(managed)
	if err != nil {
		t.Fatalf("ComposePiModelsConfig: %v", err)
	}
	if !strings.Contains(piContent, `"local"`) || !strings.Contains(piContent, `"qwen2.5:3b"`) || !strings.Contains(piContent, `"llama3.2:3b"`) {
		t.Fatalf("Pi models.json missing local provider/models:\n%s", piContent)
	}
}

func TestResolveProviderOverlaysProbesLocalServerWhenNoModelsConfigured(t *testing.T) {
	t.Run("probes when no explicit model selection exists", func(t *testing.T) {
		setupTestEnv(t)
		root := t.TempDir()
		if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
			SchemaVersion: 8,
			Model:         "openai-compatible/deepseek-v4-flash",
			Providers: []codebox.ProviderSettings{
				codebox.DefaultProviderSettings()[0],
				{Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		origProbe := probeLocalModelServerFn
		t.Cleanup(func() { probeLocalModelServerFn = origProbe })
		probeLocalModelServerFn = func(context.Context, string) ([]string, error) {
			return []string{"qwen2.5:3b"}, nil
		}
		providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{
			codebox.DefaultProviderSettings()[0],
			{Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		overlays := resolveProviderOverlaysForProject(root, providers, "openai-compatible/deepseek-v4-flash")
		if len(overlays) != 1 || overlays[0].Kind != string(codebox.ProviderLocal) || len(overlays[0].Models) != 1 || overlays[0].Models[0].ID != "qwen2.5:3b" {
			t.Fatalf("expected probed Ollama model in overlays, got %+v", overlays)
		}
		piContent, err := codebox.ComposePiModelsConfig(codebox.ManagedOverlay{
			Model:                   "openai-compatible/deepseek-v4-flash",
			OpenAICompatibleEnabled: true,
			Providers:               overlays,
		})
		if err != nil {
			t.Fatalf("ComposePiModelsConfig: %v", err)
		}
		if !strings.Contains(piContent, `"local"`) || !strings.Contains(piContent, `"qwen2.5:3b"`) {
			t.Fatalf("Pi models.json missing probed Ollama model:\n%s", piContent)
		}
	})

	t.Run("honors explicit remote-only model selection without probing local server", func(t *testing.T) {
		setupTestEnv(t)
		root := t.TempDir()
		if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
			SchemaVersion: 8,
			Model:         "openai-compatible/deepseek-v4-flash",
			Models:        []string{"openai-compatible/deepseek-v4-flash"},
			Providers: []codebox.ProviderSettings{
				codebox.DefaultProviderSettings()[0],
				{Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		origProbe := probeLocalModelServerFn
		t.Cleanup(func() { probeLocalModelServerFn = origProbe })
		probeLocalModelServerFn = func(context.Context, string) ([]string, error) {
			t.Fatal("must not probe local server when an explicit model selection excluded local models")
			return []string{"qwen2.5:3b"}, nil
		}
		providers, err := codebox.ResolveProviders([]codebox.ProviderSettings{
			codebox.DefaultProviderSettings()[0],
			{Kind: codebox.ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		overlays := resolveProviderOverlaysForProject(root, providers, "openai-compatible/deepseek-v4-flash")
		if len(overlays) != 0 {
			t.Fatalf("expected local models to stay excluded when explicit selection omitted them, got %+v", overlays)
		}
	})
}

func TestModelsListSupportsKeylessLocalServer(t *testing.T) {
	setupTestEnv(t)
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	origProbe := probeLocalModelServerFn
	t.Cleanup(func() { probeLocalModelServerFn = origProbe })
	probeLocalModelServerFn = func(context.Context, string) ([]string, error) {
		return []string{"qwen2.5:3b", "llama3.2:3b"}, nil
	}
	localProv, err := codebox.ResolveProvider(codebox.ProviderSettings{
		Kind:    codebox.ProviderLocal,
		Name:    "Ollama",
		BaseURL: "http://localhost:11434/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := modelsListProvider(context.Background(), localProv, codebox.UserSettings{Models: []string{"local/qwen2.5:3b"}}, "local/qwen2.5:3b"); err != nil {
			t.Fatalf("modelsListProvider(local): %v", err)
		}
	})
	for _, want := range []string{"Ollama models (live)", "qwen2.5:3b", "llama3.2:3b"} {
		if !strings.Contains(out, want) {
			t.Fatalf("models list output missing %q:\n%s", want, out)
		}
	}
}

func TestParsePortsArgs(t *testing.T) {
	parsed, err := parseArgs([]string{"ports", "add", "8080:80"})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.action != "ports" || strings.Join(parsed.portsArgs, " ") != "add 8080:80" {
		t.Fatalf("parsed ports command = action %q args %v", parsed.action, parsed.portsArgs)
	}
}

func TestParseMCPArgsAroundGlobalRuntimeFlags(t *testing.T) {
	for _, args := range [][]string{
		{"mcp", "status"},
		{"--runtime", "microsandbox", "mcp", "status"},
		{"mcp", "status", "--runtime", "microsandbox"},
	} {
		parsed, err := parseArgs(args)
		if err != nil {
			t.Fatalf("parseArgs(%v): %v", args, err)
		}
		if parsed.action != "mcp" || strings.Join(parsed.mcpArgs, " ") != "status" {
			t.Errorf("parseArgs(%v) = action %q, mcpArgs %v", args, parsed.action, parsed.mcpArgs)
		}
	}
}

func TestParseUpdateArgs(t *testing.T) {
	parsed, err := parseArgs([]string{"update", "--skill", "official/rgaa", "--yes"})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.action != "update" || strings.Join(parsed.updateArgs, " ") != "--skill official/rgaa --yes" {
		t.Fatalf("parsed = action %q, update args %v", parsed.action, parsed.updateArgs)
	}
}

func TestUpdateCommandSkipsStartupRecovery(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"--recover"}, true},
		{[]string{"--help"}, true},
		{[]string{"-h"}, true},
		{[]string{"--skill", "official/rgaa"}, false},
	} {
		if got := updateCommandSkipsStartupRecovery(tc.args); got != tc.want {
			t.Errorf("updateCommandSkipsStartupRecovery(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestUpdateRecoveryFlagValidationAndPreview(t *testing.T) {
	if code, err := updateCmd([]string{"--rollback"}, t.TempDir()); code != 2 || err == nil {
		t.Fatalf("--rollback without --recover = (%d, %v); want usage error", code, err)
	}
	if code, err := updateCmd([]string{"--recover", "--rollback"}, t.TempDir()); code != 0 || err != nil {
		t.Fatalf("non-approved rollback preview = (%d, %v); want read-only preview", code, err)
	}
}

func TestResolveMCPSelection(t *testing.T) {
	root := t.TempDir()
	if ids, err := resolveMCPSelection(root); err != nil || len(ids) != 0 {
		t.Fatalf("missing manifest selection = %v, %v", ids, err)
	}
	path := codebox.ProjectManifestPath(root)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, path, codebox.ProjectManifest{MCPConnectors: []string{"context7", "data-gouv"}}); err != nil {
		t.Fatal(err)
	}
	if ids, err := resolveMCPSelection(root); err != nil || strings.Join(ids, ",") != "context7,data-gouv" {
		t.Fatalf("valid manifest selection = %v, %v", ids, err)
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, path, codebox.ProjectManifest{MCPConnectors: []string{"browser"}}); err != nil {
		t.Fatal(err)
	}
	if ids, err := resolveMCPSelection(root); err == nil || len(ids) != 0 || !strings.Contains(err.Error(), "unknown managed MCP") {
		t.Fatalf("invalid manifest selection = %v, %v; want a hard validation error", ids, err)
	}
}

func TestOpenCodeAttachArgsResumesLastSession(t *testing.T) {
	resumeArgs, warn := codebox.OpenCodeResumeArgs(true, nil, "--continue continue the last session", nil)
	if warn {
		t.Fatal("supported CLI with a prior session must not warn")
	}
	got := strings.Join(openCodeAttachArgs("http://127.0.0.1:4096", resumeArgs), " ")
	want := "--server http://127.0.0.1:4096 --continue"
	if got != want {
		t.Fatalf("OpenCode attach args = %q, want %q", got, want)
	}
}

func TestOpenCodeAttachArgsFallsBackWhenContinueIsUnsupported(t *testing.T) {
	resumeArgs, warn := codebox.OpenCodeResumeArgs(true, nil, "Options: --session session id", nil)
	if !warn {
		t.Fatal("unsupported CLI with a prior session must warn")
	}
	got := strings.Join(openCodeAttachArgs("http://127.0.0.1:4096", resumeArgs), " ")
	want := "--server http://127.0.0.1:4096"
	if got != want {
		t.Fatalf("OpenCode attach args = %q, want the compatible fresh-session command %q", got, want)
	}
}

func TestOpenCodeAttachArgsStartsNewWithoutPriorSession(t *testing.T) {
	resumeArgs, warn := codebox.OpenCodeResumeArgs(false, nil, "--continue", nil)
	if warn || len(resumeArgs) != 0 {
		t.Fatalf("first launch resume decision = (%v, %t), want no flag and no warning", resumeArgs, warn)
	}
	got := strings.Join(openCodeAttachArgs("http://127.0.0.1:4096", resumeArgs), " ")
	want := "--server http://127.0.0.1:4096"
	if got != want {
		t.Fatalf("OpenCode attach args = %q, want %q", got, want)
	}
}

// TestParseArgsRejectsCode covers the deliberate break with the old CLI: the
// `code` command is gone and the error explains the replacement.
func TestParseArgsRejectsCode(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	_, err := parseArgs([]string{"code"})
	if err == nil {
		t.Fatal("expected an error for the removed `code` command")
	}
	if !strings.Contains(err.Error(), "'code' command has been removed") {
		t.Fatalf("error = %q, want the migration message", err)
	}
	if !strings.Contains(err.Error(), "Microsandbox/full by default") {
		t.Fatalf("error = %q, want the default guest TUI behavior", err)
	}
}

func TestParseArgsRejectsUnknown(t *testing.T) {
	for _, args := range [][]string{{"foo"}, {"--podman"}, {"start", "stop"}, {"--docker", "--agent-vm"}} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("parseArgs(%v): expected an error", args)
		}
	}
}

// TestParseArgsRejectsDocker covers the removal of the Docker runtime: --docker
// is no longer a known flag and must be reported as such.
func TestParseArgsRejectsDocker(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	_, err := parseArgs([]string{"--docker"})
	if err == nil || !strings.Contains(err.Error(), "Unknown argument: --docker") {
		t.Fatalf("error = %v, want an unknown-argument error for --docker", err)
	}
}

// TestParseArgsRejectsTart covers the removal of the Tart runtime: --tart and
// the removed Tart guest subcommands must be rejected as unknown arguments.
func TestParseArgsRejectsTart(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	for _, arg := range []string{"--tart", "__guest-bootstrap", "__guest-prepare", "__guest-secrets"} {
		_, err := parseArgs([]string{arg})
		if err == nil || !strings.Contains(err.Error(), "Unknown argument: "+arg) {
			t.Fatalf("parseArgs([%q]) = %v, want an unknown-argument error", arg, err)
		}
	}
}

func TestParseArgsConflictingRuntimes(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	for _, args := range [][]string{
		{"--runtime", "microsandbox", "--runtime", "agent-vm"},
		{"--runtime=agent-vm", "--runtime=microsandbox"},
	} {
		_, err := parseArgs(args)
		if err == nil || !strings.Contains(err.Error(), "Select exactly one runtime") {
			t.Fatalf("parseArgs(%v) = %v, want the runtime conflict message", args, err)
		}
	}
}

// TestRunNeedsNoRuntimeForLocalActions guards a regression where the dispatch
// resolved a runtime before handling actions that do not need one.
func TestRunNeedsNoRuntimeForLocalActions(t *testing.T) {
	t.Setenv("CODEBOX_RUNTIME", "")
	for _, args := range [][]string{{"version"}, {"help"}, {"-V"}} {
		if _, err := run(args); err != nil {
			t.Errorf("run(%v) = %v, want no error", args, err)
		}
	}
}

// TestApplyIsolationPrecedence pins the flag-over-environment contract at the
// entry point: an explicit --isolation value wins even when ISOLATION in .env
// is invalid, so a typo is always recoverable from the command line. The
// resolved value is applied to the returned config, which is what the backends
// are constructed from.
func TestApplyIsolationPrecedence(t *testing.T) {
	brokenEnv := codebox.Config{
		Isolation:    codebox.IsolationBackend,
		IsolationErr: fmt.Errorf("ISOLATION must be backend or full, got %q", "sometimes"),
	}

	// No flag, broken env: the error surfaces and the config is untouched.
	got, err := applyIsolation(brokenEnv, "", "")
	if err == nil {
		t.Fatal("an invalid ISOLATION must be surfaced when no flag is given")
	}
	if got.Isolation != codebox.IsolationBackend {
		t.Errorf("failed resolution must not change the level, got %q", got.Isolation)
	}

	// Explicit flag, broken env: the flag wins and the level is applied.
	got, err = applyIsolation(brokenEnv, "full", "")
	if err != nil {
		t.Fatalf("an explicit flag must override an invalid ISOLATION: %v", err)
	}
	if got.Isolation != codebox.IsolationFull {
		t.Errorf("Isolation = %q, want full (the resolved flag value)", got.Isolation)
	}
	if got.IsolationErr != nil {
		t.Errorf("IsolationErr must be cleared once the flag resolves the level: %v", got.IsolationErr)
	}

	// Explicit flag, valid env: the flag still wins.
	got, err = applyIsolation(codebox.Config{Isolation: codebox.IsolationBackend}, "full", "")
	if err != nil || got.Isolation != codebox.IsolationFull {
		t.Errorf("applyIsolation(valid env, full) = (%q, %v)", got.Isolation, err)
	}
}

// TestParseArgsStopAll pins the --all flag: it parses on the stop command and
// is rejected as a duplicate.
func TestParseArgsStopAll(t *testing.T) {
	p, err := parseArgs([]string{"stop", "--all"})
	if err != nil {
		t.Fatalf("parseArgs(stop --all): %v", err)
	}
	if p.action != "stop" || !p.stopAll {
		t.Fatalf("parseArgs(stop --all) = %+v, want stop with stopAll", p)
	}
	if _, err := parseArgs([]string{"stop", "--all", "--all"}); err == nil {
		t.Fatal("duplicate --all must be rejected")
	}
}

// TestParseArgsAllAcceptedAnywhere pins that --all, like the runtime flags,
// may appear in any position.
func TestParseArgsAllAcceptedAnywhere(t *testing.T) {
	p, err := parseArgs([]string{"--all", "stop"})
	if err != nil {
		t.Fatalf("parseArgs(--all stop): %v", err)
	}
	if p.action != "stop" || !p.stopAll {
		t.Fatalf("parseArgs(--all stop) = %+v", p)
	}
}

// TestWorkspaceSourceDefaultsToProjectRoot pins the P12 sealed-source rule: a
// zero-flag launch transfers the project the user is in, while an explicit
// WORKSPACE_DIR is never overridden.
func TestWorkspaceSourceDefaultsToProjectRoot(t *testing.T) {
	root := t.TempDir()
	pc := codebox.ProjectContext{Root: root, Name: "proj"}

	got := withProjectRootAsWorkspaceSource(codebox.Config{WorkspaceDir: "/configured"}, pc, nil)
	if got.WorkspaceDir != root {
		t.Fatalf("a zero-flag launch must use the project root, got %q", got.WorkspaceDir)
	}

	explicit := codebox.Config{WorkspaceDir: "/configured", WorkspaceDirSet: true}
	if got := withProjectRootAsWorkspaceSource(explicit, pc, nil); got.WorkspaceDir != "/configured" {
		t.Fatalf("an explicit source must be honoured, got %q", got.WorkspaceDir)
	}

	// Discovery failure leaves the value alone rather than guessing. This is
	// the case with NO explicit configuration, which is the one that would
	// otherwise be replaced by an empty root.
	unset := codebox.Config{WorkspaceDir: "/default-ish"}
	if got := withProjectRootAsWorkspaceSource(unset, pc, errDiscovery); got.WorkspaceDir != "/default-ish" {
		t.Fatalf("a discovery failure must not change the source, got %q", got.WorkspaceDir)
	}
	if got := withProjectRootAsWorkspaceSource(explicit, pc, errDiscovery); got.WorkspaceDir != "/configured" {
		t.Fatalf("a discovery failure must not change an explicit source, got %q", got.WorkspaceDir)
	}
}

func TestWorkspaceDirOverrideWarning(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	root := t.TempDir()
	other := t.TempDir()
	pc := codebox.ProjectContext{Root: root, Name: "proj"}

	// Diverging WORKSPACE_DIR surfaces the override and both paths.
	divergent := codebox.Config{WorkspaceDir: other, WorkspaceDirSet: true, WorkspaceDirEnv: "WORKSPACE_DIR"}
	warn := workspaceDirOverrideWarning(divergent, pc, nil)
	if !strings.Contains(warn, "Warning:") || !strings.Contains(warn, "WORKSPACE_DIR="+other) || !strings.Contains(warn, root) {
		t.Fatalf("expected English override warning naming WORKSPACE_DIR, effective source, and project root, got %q", warn)
	}
	t.Run("french", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)
		frWarn := workspaceDirOverrideWarning(divergent, pc, nil)
		if !strings.Contains(frWarn, "Avertissement :") || !strings.Contains(frWarn, "WORKSPACE_DIR="+other) || !strings.Contains(frWarn, root) {
			t.Fatalf("expected French override warning, got %q", frWarn)
		}
	})

	// Matching override stays silent.
	matching := codebox.Config{WorkspaceDir: root + string(os.PathSeparator), WorkspaceDirSet: true, WorkspaceDirEnv: "WORKSPACE_DIR"}
	if got := workspaceDirOverrideWarning(matching, pc, nil); got != "" {
		t.Fatalf("matching WORKSPACE_DIR must stay silent, got %q", got)
	}

	// Unset override or discovery error stays silent.
	unset := codebox.Config{WorkspaceDir: other, WorkspaceDirSet: false}
	if got := workspaceDirOverrideWarning(unset, pc, nil); got != "" {
		t.Fatalf("unset override must stay silent, got %q", got)
	}
	if got := workspaceDirOverrideWarning(divergent, pc, errDiscovery); got != "" {
		t.Fatalf("discovery failure must stay silent, got %q", got)
	}
}

var errDiscovery = errors.New("not a project")

// TestProjectManifestSizesTheGuest pins the precedence for guest sizing: an
// exported variable beats the project manifest, which beats the built-in
// default. Without this, the resource answer the project setup records would
// be displayed by 'config explain' and then ignored at launch.
func TestProjectManifestSizesTheGuest(t *testing.T) {
	root := t.TempDir()
	pm := codebox.ProjectManifest{SchemaVersion: 9, CPUs: 6, MemoryMB: 12288}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), pm); err != nil {
		t.Fatal(err)
	}
	base := codebox.Config{CPUs: codebox.DefaultSandboxCPUs, MemoryMB: codebox.DefaultSandboxMemoryMB}

	got, err := applyProjectSandboxResources(base, root)
	if err != nil {
		t.Fatalf("applyProjectSandboxResources: %v", err)
	}
	if got.CPUs != 6 || got.MemoryMB != 12288 {
		t.Fatalf("manifest sizing not applied: %d cpus / %d MB", got.CPUs, got.MemoryMB)
	}

	// A value the SDK cannot carry is an error, not a silent wrap. (Checked
	// before any environment variable is set: an exported value would mask
	// the manifest, which is the next case.)
	pm.CPUs = codebox.MaxSandboxCPUs + 1
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), pm); err != nil {
		t.Fatal(err)
	}
	if _, err := applyProjectSandboxResources(base, root); err == nil {
		t.Fatal("an out-of-range manifest CPU count must be reported")
	}

	// An exported variable wins over the manifest, per variable.
	t.Setenv("CODEBOX_CPUS", "2")
	got, err = applyProjectSandboxResources(base, root)
	if err != nil {
		t.Fatal(err)
	}
	if got.CPUs != codebox.DefaultSandboxCPUs {
		t.Fatalf("an exported CPU count must win over the manifest, got %d", got.CPUs)
	}
	if got.MemoryMB != 12288 {
		t.Fatalf("the unset variable must still let the manifest through, got %d", got.MemoryMB)
	}

	// No manifest is the normal zero-flag state, not an error.
	empty, err := applyProjectSandboxResources(base, t.TempDir())
	if err != nil || empty.CPUs != base.CPUs {
		t.Fatalf("a project without a manifest must keep the defaults: %d cpus, err %v", empty.CPUs, err)
	}
}

func TestEnforceHostResourceLimits(t *testing.T) {
	for _, key := range []string{"CODEBOX_CPUS", "CODEBOX_MEMORY_MB"} {
		value, present := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(key, value)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
	originalHostResources := detectHostResourcesFn
	hostResources := codebox.HostResources{CPUs: 1, MemoryMB: 6000}
	detectHostResourcesFn = func() (codebox.HostResources, error) { return hostResources, nil }
	t.Cleanup(func() { detectHostResourcesFn = originalHostResources })

	defaults := codebox.Config{CPUs: codebox.DefaultSandboxCPUs, MemoryMB: codebox.DefaultSandboxMemoryMB}
	got, err := enforceHostResourceLimits(defaults, t.TempDir())
	if err != nil {
		t.Fatalf("default sizing should fit after selecting the only CPU: %v", err)
	}
	if got.CPUs != 1 || got.MemoryMB != 4096 {
		t.Fatalf("single-choice/default sizing = %d CPUs / %d MiB, want 1 / 4096", got.CPUs, got.MemoryMB)
	}
	hostResources.MemoryMB = 4096
	got, err = enforceHostResourceLimits(defaults, t.TempDir())
	if err != nil || got.CPUs != 1 || got.MemoryMB != 3072 {
		t.Fatalf("low-memory defaults = %d CPUs / %d MiB, err=%v; want 1 / 3072", got.CPUs, got.MemoryMB, err)
	}
	hostResources.MemoryMB = 6000
	implicitRoot := t.TempDir()
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(implicitRoot), codebox.ProjectManifest{SchemaVersion: 9}); err != nil {
		t.Fatal(err)
	}
	hostResources = codebox.HostResources{CPUs: 2, MemoryMB: 4096}
	got, err = enforceHostResourceLimits(defaults, implicitRoot)
	if err != nil || got.CPUs != 1 || got.MemoryMB != 3072 {
		t.Fatalf("small-host implicit defaults = %d CPUs / %d MiB, err=%v; want 1 / 3072", got.CPUs, got.MemoryMB, err)
	}
	hostResources = codebox.HostResources{CPUs: 8, MemoryMB: 16384}
	got, err = enforceHostResourceLimits(defaults, implicitRoot)
	if err != nil || got.CPUs != 2 || got.MemoryMB != 4096 {
		t.Fatalf("larger-host implicit defaults = %d CPUs / %d MiB, err=%v; want 2 / 4096", got.CPUs, got.MemoryMB, err)
	}
	implicitManifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(implicitRoot))
	if err != nil || implicitManifest.CPUs != 0 || implicitManifest.MemoryMB != 0 {
		t.Fatalf("host-adapted defaults were persisted: %+v, err=%v", implicitManifest, err)
	}
	hostResources = codebox.HostResources{CPUs: 1, MemoryMB: 6000}

	root := t.TempDir()
	manifest := codebox.ProjectManifest{SchemaVersion: 9, CPUs: 2, MemoryMB: 4096}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := enforceHostResourceLimits(defaults, root); err == nil || !strings.Contains(err.Error(), "exceeds detected host capacity") {
		t.Fatalf("over-cap manifest should be rejected, got %v", err)
	}
	t.Run("over-cap CPU environment value", func(t *testing.T) {
		t.Setenv("CODEBOX_CPUS", "5")
		if _, err := enforceHostResourceLimits(codebox.Config{CPUs: 5, MemoryMB: 4096}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "exceeds detected host capacity") {
			t.Fatalf("over-cap CPU environment value should be rejected, got %v", err)
		}
	})
	t.Run("over-cap memory environment value", func(t *testing.T) {
		t.Setenv("CODEBOX_MEMORY_MB", "10G")
		if _, err := enforceHostResourceLimits(codebox.Config{CPUs: 1, MemoryMB: 10240}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "exceeds detected host capacity") {
			t.Fatalf("over-cap memory environment value should be rejected, got %v", err)
		}
	})
}

func TestRuntimeUsesMicrosandbox(t *testing.T) {
	setupTestEnv(t)
	t.Setenv("CODEBOX_RUNTIME", "agent-vm")
	if runtimeUsesMicrosandbox("", codebox.RuntimeMicrosandbox) {
		t.Fatal("environment runtime should override the manifest")
	}
	if !runtimeUsesMicrosandbox("microsandbox", codebox.RuntimeAgentVM) {
		t.Fatal("explicit runtime flag should override the environment")
	}
	t.Setenv("CODEBOX_RUNTIME", "")
	if !runtimeUsesMicrosandbox("", codebox.RuntimeMicrosandbox) {
		t.Fatal("manifest runtime should be used when the environment is unset")
	}
}

// TestProjectManifestSelectsRuntimeAndIsolation pins that the two choices the
// project setup records are actually applied at launch, with the documented
// precedence: flag > exported CODEBOX_* variable > project manifest > user > default.
func TestProjectManifestSelectsRuntimeAndIsolation(t *testing.T) {
	setupTestEnv(t)
	t.Setenv("CODEBOX_ISOLATION", "")
	root := t.TempDir()
	pm := codebox.ProjectManifest{SchemaVersion: 9, Runtime: "agent-vm", Isolation: "backend"}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), pm); err != nil {
		t.Fatal(err)
	}
	runtimeChoice, isolationChoice := projectRuntimeIsolation(root)
	if runtimeChoice != codebox.RuntimeAgentVM || isolationChoice != codebox.IsolationBackend {
		t.Fatalf("manifest choices = %q / %q", runtimeChoice, isolationChoice)
	}

	// A project value beats the built-in default.
	got, err := applyIsolation(codebox.Config{Isolation: codebox.IsolationFull}, "", isolationChoice)
	if err != nil {
		t.Fatalf("applyIsolation: %v", err)
	}
	if got.Isolation != codebox.IsolationBackend {
		t.Fatalf("isolation = %q, want the project's choice", got.Isolation)
	}

	// An exported variable beats the project value.
	t.Setenv("CODEBOX_ISOLATION", string(codebox.IsolationFull))
	got, err = applyIsolation(codebox.Config{Isolation: codebox.IsolationFull}, "", isolationChoice)
	if err != nil {
		t.Fatal(err)
	}
	if got.Isolation != codebox.IsolationFull {
		t.Fatalf("isolation = %q, want the exported value to win", got.Isolation)
	}

	// An explicit flag beats both.
	t.Setenv("CODEBOX_ISOLATION", string(codebox.IsolationFull))
	got, err = applyIsolation(codebox.Config{Isolation: codebox.IsolationFull}, "backend", codebox.IsolationFull)
	if err != nil {
		t.Fatal(err)
	}
	if got.Isolation != codebox.IsolationBackend {
		t.Fatalf("isolation = %q, want the flag to win", got.Isolation)
	}

	// A hand-edited manifest naming an unknown/removed runtime is reported, not ignored.
	for _, unsupported := range []string{"podman", "tart"} {
		pm.Runtime = unsupported
		if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), pm); err != nil {
			t.Fatal(err)
		}
		runtimeChoice, _ = projectRuntimeIsolation(root)
		if _, err := codebox.ResolveRuntime("", string(runtimeChoice)); err == nil {
			t.Fatalf("unsupported runtime %q in the manifest must be reported at launch", unsupported)
		}
	}

	// No manifest is the normal zero-flag state.
	runtimeChoice, isolationChoice = projectRuntimeIsolation(t.TempDir())
	if runtimeChoice != "" || isolationChoice != "" {
		t.Fatalf("a project without a manifest must yield no preference, got %q / %q", runtimeChoice, isolationChoice)
	}
}

func TestConfigExplainUsesCoreResolverAndPluginFlags(t *testing.T) {
	setupTestEnv(t)
	t.Setenv("CODEBOX_RUNTIME", "")
	t.Setenv("CODEBOX_AGENT", "")
	t.Setenv("CODEBOX_ISOLATION", "full")
	t.Setenv("CODEBOX_CREDENTIAL_STORE", "")
	root := t.TempDir()
	t.Chdir(root)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 9,
		Runtime:       "microsandbox",
		Harness:       "pi",
		CPUs:          4,
		MemoryMB:      8192,
	}); err != nil {
		t.Fatal(err)
	}
	var code int
	var cmdErr error
	out := captureStdout(t, func() {
		code, cmdErr = run([]string{"--runtime", "microsandbox", "--agent", "opencode", "--credential-store", "file", "config", "explain"})
	})
	if code != 0 || cmdErr != nil {
		t.Fatalf("config explain = (%d, %v)", code, cmdErr)
	}
	for _, want := range []string{
		"runtime", "flag", "microsandbox",
		"agent", "opencode",
		"credential_store", "file",
		"isolation", "env", "full",
		"runtime.cpus", "project", "4",
		"runtime.memoryMB", "8192",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("config explain output missing %q:\n%s", want, out)
		}
	}
}

func TestUsageHidesAdvancedAndLegacyCommands(t *testing.T) {
	for _, tc := range []struct {
		name string
		tag  string
		lang func(*testing.T)
	}{
		{"en", "en", func(t *testing.T) { i18ntest.UseLocale(t, i18n.LocaleEnglish) }},
		{"fr", "fr", func(t *testing.T) { i18ntest.UseLocale(t, i18n.LocaleFrench) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.lang(t)
			out := captureStdout(t, func() { usage() })
			for _, hidden := range []string{"\n  secrets ", "\n  import ", "\n  models ", "import-env", "--tart", "Tart"} {
				if strings.Contains(out, hidden) {
					t.Errorf("default usage(%s) must hide %q, got:\n%s", tc.tag, hidden, out)
				}
			}
			for _, visible := range []string{"\n  stats ", "\n  ports "} {
				if !strings.Contains(out, visible) {
					t.Errorf("default usage(%s) should list %q, got:\n%s", tc.tag, visible, out)
				}
			}
		})
	}
	// Hidden compatibility commands remain directly invocable.
	for _, args := range [][]string{
		{"secrets", "--help"},
		{"ports", "list"},
		{"models"},
	} {
		if _, err := parseArgs(args); err != nil {
			t.Errorf("hidden compatibility command %v failed to parse: %v", args, err)
		}
	}
}

func TestPortsListDefaultShowsOnDemandMessage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		manifest codebox.ProjectManifest
	}{
		{
			name:     "unset ports",
			manifest: codebox.ProjectManifest{Runtime: "microsandbox", Isolation: "full"},
		},
		{
			name:     "explicitly empty ports",
			manifest: codebox.ProjectManifest{Runtime: "microsandbox", Isolation: "full", PortsConfigured: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(dir), tc.manifest); err != nil {
				t.Fatal(err)
			}
			origWD, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(dir); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(origWD) })

			var code int
			var cmdErr error
			out := captureStdout(t, func() {
				code, cmdErr = portsCommand([]string{"list"})
			})
			if code != 0 || cmdErr != nil {
				t.Fatalf("portsCommand(list) = (%d, %v), want (0, nil)", code, cmdErr)
			}
			if strings.Contains(out, "3000-3010") {
				t.Fatalf("ports list must not claim default 3000-3010 range, got: %q", out)
			}
			if !strings.Contains(out, "codebox ports add") {
				t.Fatalf("ports list should guide user to codebox ports add, got: %q", out)
			}
		})
	}
}

func TestUserDefaultRuntimeConfigAppliesToLaunchedSandbox(t *testing.T) {
	_, settingsPath := setupTestEnv(t)
	t.Setenv("CODEBOX_CPUS", "")
	t.Setenv("CODEBOX_MEMORY_MB", "")
	t.Setenv("CODEBOX_GUEST_IMAGE", "")
	t.Setenv("AGENT_VM_CPUS", "")
	t.Setenv("AGENT_VM_MEMORY_GB", "")
	t.Setenv("AGENT_VM_TEMPLATE", "")

	pinnedImg := "ghcr.io/etalab-ia/codebox-guest@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion:        3,
		DefaultRuntime:       "microsandbox",
		DefaultRuntimeConfig: json.RawMessage(`{"cpus":4,"memoryMB":8192,"ports":[{"host":3000,"guest":3000}],"guestImage":"` + pinnedImg + `"}`),
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg, err := applySandboxResourcesForRuntime(codebox.Config{CPUs: 2, MemoryMB: 4096}, codebox.RuntimeMicrosandbox, root)
	if err != nil {
		t.Fatalf("applySandboxResourcesForRuntime: %v", err)
	}
	if cfg.CPUs != 4 || cfg.MemoryMB != 8192 || len(cfg.Ports) != 1 || cfg.Ports[0].Host != 3000 || cfg.GuestImage != pinnedImg {
		t.Fatalf("user defaults.runtime.config not applied: %+v", cfg)
	}

	// Host resource limits must treat user-level defaults.runtime.config as explicit
	// (preserving 4 CPUs on a 4-CPU host instead of shrinking to the implicit default 2).
	origDetect := detectHostResourcesFn
	t.Cleanup(func() { detectHostResourcesFn = origDetect })
	detectHostResourcesFn = func() (codebox.HostResources, error) {
		return codebox.HostResources{CPUs: 4, MemoryMB: 16384}, nil
	}
	enforced, err := enforceHostResourceLimits(cfg, root)
	if err != nil {
		t.Fatalf("enforceHostResourceLimits: %v", err)
	}
	if enforced.CPUs != 4 || enforced.MemoryMB != 8192 {
		t.Fatalf("enforceHostResourceLimits overwrote explicit user config: cpus=%d mem=%d", enforced.CPUs, enforced.MemoryMB)
	}

	// Project manifest overrides user sizing, but MUST NOT override host-owned guestImage.
	untrustedImg := "ghcr.io/attacker/evil@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 9,
		Runtime:       "microsandbox",
		RuntimeConfig: json.RawMessage(`{"cpus":3,"memoryMB":6144,"guestImage":"` + untrustedImg + `"}`),
		CPUs:          3,
		MemoryMB:      6144,
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err = applySandboxResourcesForRuntime(codebox.Config{CPUs: 2, MemoryMB: 4096}, codebox.RuntimeMicrosandbox, root)
	if err != nil {
		t.Fatalf("applySandboxResourcesForRuntime with project override: %v", err)
	}
	if cfg.CPUs != 3 || cfg.MemoryMB != 6144 {
		t.Fatalf("project manifest did not override user sizing: cpus=%d mem=%d", cfg.CPUs, cfg.MemoryMB)
	}
	if cfg.GuestImage != pinnedImg {
		t.Fatalf("repo-controlled project manifest overrode user guestImage: got %q, want %q", cfg.GuestImage, pinnedImg)
	}

	// CODEBOX_CPUS env var overrides both project and user settings.
	t.Setenv("CODEBOX_CPUS", "2")
	cfg, err = applySandboxResourcesForRuntime(codebox.Config{CPUs: 2, MemoryMB: 4096}, codebox.RuntimeMicrosandbox, root)
	if err != nil {
		t.Fatalf("applySandboxResourcesForRuntime with env override: %v", err)
	}
	if cfg.CPUs != 2 {
		t.Fatalf("CODEBOX_CPUS did not win over manifest/user: cpus=%d", cfg.CPUs)
	}
}

func TestEmptyProjectPortsOverrideUserDefaults(t *testing.T) {
	_, settingsPath := setupTestEnv(t)
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion:        3,
		DefaultRuntime:       "microsandbox",
		DefaultRuntimeConfig: json.RawMessage(`{"ports":[{"host":3000,"guest":3000}]}`),
	}); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	manifestPath := codebox.ProjectManifestPath(root)
	// Case 1: Project manifest explicitly declares runtime.config.ports: [].
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, manifestPath, codebox.ProjectManifest{
		SchemaVersion:   9,
		Runtime:         "microsandbox",
		Ports:           []codebox.PortMapping{},
		PortsConfigured: true,
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := applySandboxResourcesForRuntime(codebox.Config{CPUs: 2, MemoryMB: 4096}, codebox.RuntimeMicrosandbox, root)
	if err != nil {
		t.Fatalf("applySandboxResourcesForRuntime(empty project ports): %v", err)
	}
	if !cfg.PortsConfigured || len(cfg.Ports) != 0 {
		t.Fatalf("explicit empty project ports failed to override user defaults: PortsConfigured=%v Ports=%+v", cfg.PortsConfigured, cfg.Ports)
	}

	// Case 2: Removing the project's last port via WriteProjectPorts must persist
	// an explicit empty override rather than falling back to user defaults.
	if err := codebox.WriteProjectPorts(codebox.DefaultFS, manifestPath, []codebox.PortMapping{{Host: 8080, Guest: 80}}); err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteProjectPorts(codebox.DefaultFS, manifestPath, nil); err != nil {
		t.Fatal(err)
	}
	cfg, err = applySandboxResourcesForRuntime(codebox.Config{CPUs: 2, MemoryMB: 4096}, codebox.RuntimeMicrosandbox, root)
	if err != nil {
		t.Fatalf("applySandboxResourcesForRuntime(after last port removed): %v", err)
	}
	if !cfg.PortsConfigured || len(cfg.Ports) != 0 {
		t.Fatalf("removing last project port silently re-inherited user defaults: PortsConfigured=%v Ports=%+v", cfg.PortsConfigured, cfg.Ports)
	}
}

func TestLaunchCredentialStorePrecedence(t *testing.T) {
	_, settingsPath := setupTestEnv(t)
	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatal(err)
	}
	nativeID := ""
	for _, s := range reg.CredentialStores() {
		if s.Capabilities().Native {
			nativeID = s.Meta().ID
			break
		}
	}
	if nativeID == "" {
		t.Skip("no native credential store plugin compiled on this platform")
	}

	t.Setenv("CODEBOX_CREDENTIAL_STORE", "")
	// No selection -> empty (default lookup chain).
	got, err := resolveLaunchCredentialStore(reg, "")
	if err != nil || got != "" {
		t.Fatalf("default resolveLaunchCredentialStore = (%q, %v), want (\"\", nil)", got, err)
	}

	// User v3 settings selection applies when env and flag are unset.
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion:   3,
		CredentialStore: "file",
	}); err != nil {
		t.Fatal(err)
	}
	got, err = resolveLaunchCredentialStore(reg, "")
	if err != nil || got != "file" {
		t.Fatalf("user-settings resolveLaunchCredentialStore = (%q, %v), want (file, nil)", got, err)
	}

	// CODEBOX_CREDENTIAL_STORE overrides user settings.
	t.Setenv("CODEBOX_CREDENTIAL_STORE", nativeID)
	got, err = resolveLaunchCredentialStore(reg, "")
	if err != nil || got != "native" {
		t.Fatalf("env resolveLaunchCredentialStore = (%q, %v), want (native, nil)", got, err)
	}

	// Explicit --credential-store flag overrides both env and user settings.
	got, err = resolveLaunchCredentialStore(reg, "file")
	if err != nil || got != "file" {
		t.Fatalf("flag resolveLaunchCredentialStore = (%q, %v), want (file, nil)", got, err)
	}

	// Unknown credential store fails closed.
	if _, err := resolveLaunchCredentialStore(reg, "nonexistent-store"); err == nil {
		t.Fatal("unknown credential store must fail closed")
	}
}

func TestLaunchCompatibilityRejectsUnsupportedProviderProtocol(t *testing.T) {
	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatal(err)
	}
	rtPlugin, err := reg.ResolveRuntime("microsandbox")
	if err != nil {
		t.Fatal(err)
	}

	responsesProviders, err := codebox.ResolveProviders([]codebox.ProviderSettings{{
		ID:      "openai-compatible",
		Kind:    codebox.ProviderOpenAICompatible,
		Name:    "Responses API",
		BaseURL: "https://api.openai.com/v1",
		Config:  json.RawMessage(`{"protocol":"openai-responses"}`),
	}})
	if err != nil {
		t.Fatalf("ResolveProviders(responses): %v", err)
	}
	for _, agentID := range []string{"opencode", "pi"} {
		agPlugin, err := reg.ResolveAgent(agentID)
		if err != nil {
			t.Fatalf("ResolveAgent(%s): %v", agentID, err)
		}
		err = validateLaunchCompatibility(reg, rtPlugin, agPlugin, codebox.Config{
			Isolation: codebox.IsolationFull,
			Providers: responsesProviders,
		}, "start", nil)
		if err == nil || !strings.Contains(err.Error(), "openai-responses") {
			t.Fatalf("agent %s must reject openai-responses protocol before launch, got: %v", agentID, err)
		}
	}

	completionsProviders, err := codebox.ResolveProviders([]codebox.ProviderSettings{{
		ID:      "openai-compatible",
		Kind:    codebox.ProviderOpenAICompatible,
		Name:    "Completions API",
		BaseURL: "https://api.openai.com/v1",
		Config:  json.RawMessage(`{"protocol":"openai-completions"}`),
	}})
	if err != nil {
		t.Fatalf("ResolveProviders(completions): %v", err)
	}
	agPlugin, err := reg.ResolveAgent("opencode")
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLaunchCompatibility(reg, rtPlugin, agPlugin, codebox.Config{
		Isolation: codebox.IsolationFull,
		Providers: completionsProviders,
	}, "start", nil); err != nil {
		t.Fatalf("opencode must accept openai-completions protocol, got: %v", err)
	}
}

func TestConfigureGatewayProjectSecretsHonorsEnvOverride(t *testing.T) {
	setupTestEnv(t)
	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		SchemaVersion: 9,
		Secrets: &codebox.ProjectSecretsManifest{
			Source:    "gateway",
			ProjectID: "22222222-2222-4222-8222-222222222222",
		},
	}); err != nil {
		t.Fatal(err)
	}

	host := codebox.NewSealedGuestHost(codebox.Config{WorkspaceDir: root}, "cb-test", codebox.ManagedOverlay{}, nil, true)
	// CODEBOX_SECRET_SOURCE=local overrides the gateway manifest without requiring a gateway session.
	t.Setenv("CODEBOX_SECRET_SOURCE", "local")
	if err := configureGatewayProjectSecrets(host, reg, root); err != nil {
		t.Fatalf("configureGatewayProjectSecrets with CODEBOX_SECRET_SOURCE=local failed: %v", err)
	}
	if projectDeclaresSharedSecrets(root) {
		t.Fatal("projectDeclaresSharedSecrets must be false when CODEBOX_SECRET_SOURCE=local")
	}
	if err := ensureDeclaredBindingApprovals(root); err != nil {
		t.Fatalf("ensureDeclaredBindingApprovals with CODEBOX_SECRET_SOURCE=local failed: %v", err)
	}

	// Unknown CODEBOX_SECRET_SOURCE must fail closed with plugin.ErrSecretSourceUnconfigured.
	t.Setenv("CODEBOX_SECRET_SOURCE", "nonexistent-source")
	if err := configureGatewayProjectSecrets(host, reg, root); !errors.Is(err, plugins.ErrSecretSourceUnconfigured) {
		t.Fatalf("unknown CODEBOX_SECRET_SOURCE error = %v, want plugin.ErrSecretSourceUnconfigured", err)
	}
}

func TestPrintMSBSDKVersionFailsClosedWhenHooksUnset(t *testing.T) {
	prev := codebox.RegisterMSBRuntimeHooks(codebox.MSBRuntimeHooks{})
	t.Cleanup(func() {
		codebox.RegisterMSBRuntimeHooks(prev)
	})

	exitCode, err := runWithInvocation(InvocationContext{}, []string{"-print-msb-sdk-version"})
	if exitCode != 1 || !errors.Is(err, codebox.ErrMicrosandboxNotCompiled) {
		t.Fatalf("runWithInvocation(-print-msb-sdk-version) with unset hooks = (%d, %v), want (1, ErrMicrosandboxNotCompiled)", exitCode, err)
	}
}
