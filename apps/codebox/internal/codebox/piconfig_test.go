package codebox

import (
	"encoding/json"
	"strings"
	"testing"
)

func defaultOpenAICompatibleOverlay() ManagedOverlay {
	return ManagedOverlay{
		Model:                   "openai-compatible/deepseek-v4-flash",
		OpenAICompatibleEnabled: true,
		Models: []OpenAICompatibleModelConfig{
			{ID: "deepseek-v4-flash", ModelID: "deepseek-ai/DeepSeek-V4-Flash-0731", Name: "DeepSeek V4 Flash", Context: 131072},
			{ID: "gemma-4", ModelID: "google/gemma-4-31B-it", Name: "Gemma 4", Context: 262144, Vision: true},
		},
	}
}

// Pi sends the model id it is given. The curated alias ("deepseek-v4-flash") is
// an OpenCode display id, so the API id has to reach Pi or every request fails.
func TestComposePiModelsConfigUsesAPIIDs(t *testing.T) {
	got, err := ComposePiModelsConfig(defaultOpenAICompatibleOverlay())
	if err != nil {
		t.Fatal(err)
	}
	var doc piModelsFile
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("composed document is not valid JSON: %v\n%s", err, got)
	}
	openAI, ok := doc.Providers["openai-compatible"]
	if !ok {
		t.Fatalf("no openai-compatible provider in %s", got)
	}
	if openAI.BaseURL != DefaultOpenAICompatibleBaseURL {
		t.Fatalf("baseUrl = %q, want %q", openAI.BaseURL, DefaultOpenAICompatibleBaseURL)
	}
	// The key is interpolated from the environment, never written: the guest
	// holds the value (or, under the Microsandbox proxy, only its placeholder).
	if openAI.APIKey != "$"+msbAPISecretEnv {
		t.Fatalf("apiKey = %q, want environment interpolation %q", openAI.APIKey, "$"+msbAPISecretEnv)
	}
	ids := map[string]piModel{}
	for _, m := range openAI.Models {
		ids[m.ID] = m
	}
	if _, ok := ids["deepseek-ai/DeepSeek-V4-Flash-0731"]; !ok {
		t.Fatalf("the API model id is missing from %v", ids)
	}
	if _, ok := ids["deepseek-v4-flash"]; ok {
		t.Fatal("the curated display alias was sent to the API")
	}
	if m := ids["google/gemma-4-31B-it"]; len(m.Input) != 2 || m.Input[0] != "text" || m.Input[1] != "image" {
		t.Fatalf("vision model inputs = %v, want text and image", m.Input)
	}
	if m := ids["deepseek-ai/DeepSeek-V4-Flash-0731"]; m.ContextWindow != 131072 || m.Name != "DeepSeek V4 Flash" {
		t.Fatalf("deepseek entry = %+v", m)
	}
}

// The curated defaults fill in for a Pi project that selected nothing, and the
// unsupported ones are dropped from that set (#347).
func TestPiDefaultModelIsCuratedAndSupported(t *testing.T) {
	if got := piDefaultModelRef(); got != "openai-compatible/deepseek-v4-flash" {
		t.Fatalf("pi default model = %q, want openai-compatible/deepseek-v4-flash", got)
	}
	if reason := PiUnsupportedModelReason(piDefaultModelRef()); reason != "" {
		t.Fatalf("the pi default model is refused by its own rule: %s", reason)
	}
	got, err := ComposePiModelsConfig(ManagedOverlay{OpenAICompatibleEnabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "Qwen/Qwen3-Coder-30B-A3B-Instruct") {
		t.Fatalf("the dropped model still reaches the guest:\n%s", got)
	}
	if !strings.Contains(got, "deepseek-ai/DeepSeek-V4-Flash-0731") {
		t.Fatalf("the curated defaults are missing from:\n%s", got)
	}
	// The alias form the overlay uses resolves to the same decision as the API
	// id the catalogue answers with.
	if PiUnsupportedModelReason("openai-compatible/qwen3-coder") == "" || PiUnsupportedModelReason("Qwen/Qwen3-Coder-30B-A3B-Instruct") == "" {
		t.Fatal("qwen3-coder must be recognised by alias and by model id")
	}
}

// An explicit selection Pi cannot run is refused, not silently replaced: the
// project asked for that model, and a launch on another one would hide it
// (#347).
func TestComposePiModelsConfigRefusesUnsupportedSelection(t *testing.T) {
	overlay := defaultOpenAICompatibleOverlay()
	overlay.Model = "openai-compatible/qwen3-coder"
	overlay.Models = append(overlay.Models, OpenAICompatibleModelConfig{ID: "qwen3-coder", ModelID: "Qwen/Qwen3-Coder-30B-A3B-Instruct", Name: "Qwen3 Coder"})
	_, err := ComposePiModelsConfig(overlay)
	if err == nil {
		t.Fatal("a model Pi cannot run was accepted")
	}
	if !strings.Contains(err.Error(), "écarté pour Pi") || !strings.Contains(err.Error(), "Qwen3 Coder 30B") {
		t.Fatalf("refusal = %v, want it to name the model and the harness", err)
	}
	// The overlay itself is left alone: the refusal changes nothing on disk.
	if overlay.Model != "openai-compatible/qwen3-coder" {
		t.Fatalf("composing rewrote the selection to %q", overlay.Model)
	}
}

func TestComposePiModelsConfigNonDefaultProviders(t *testing.T) {
	overlay := ManagedOverlay{
		Model: "mistral/mistral-medium-3",
		Providers: []ProviderOverlay{{
			Kind:      "mistral",
			Name:      "Mistral AI",
			BaseURL:   "https://api.mistral.ai/v1",
			APIKeyEnv: MistralAPIKeyEnv,
			Models:    []ProviderModelConfig{{ID: "mistral-medium-3", ModelID: "mistral-medium-3-5", Name: "Mistral Medium", Context: 128000, Output: 32768}},
		}},
	}
	got, err := ComposePiModelsConfig(overlay)
	if err != nil {
		t.Fatal(err)
	}
	var doc piModelsFile
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	mistral, ok := doc.Providers["mistral"]
	if !ok {
		t.Fatalf("no mistral provider in %s", got)
	}
	if mistral.APIKey != "$"+MistralAPIKeyEnv || mistral.API != piAPI {
		t.Fatalf("mistral provider = %+v", mistral)
	}
	if len(mistral.Models) != 1 || mistral.Models[0].ID != "mistral-medium-3-5" || mistral.Models[0].MaxTokens != 32768 {
		t.Fatalf("mistral models = %+v", mistral.Models)
	}
}

// The document is compared and diffed, so the same overlay must always produce
// the same bytes whatever order the catalogue returned its models in.
func TestComposePiModelsConfigIsDeterministic(t *testing.T) {
	first, err := ComposePiModelsConfig(defaultOpenAICompatibleOverlay())
	if err != nil {
		t.Fatal(err)
	}
	shuffled := defaultOpenAICompatibleOverlay()
	shuffled.Models[0], shuffled.Models[1] = shuffled.Models[1], shuffled.Models[0]
	second, err := ComposePiModelsConfig(shuffled)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("model order changed the document:\n%s\n%s", first, second)
	}
}

// Nothing to configure is a configuration problem the caller must see, not an
// empty models.json that leaves Pi without any provider.
func TestComposePiModelsConfigRequiresAPlatform(t *testing.T) {
	if _, err := ComposePiModelsConfig(ManagedOverlay{}); err == nil {
		t.Fatal("an overlay with no inference platform produced a document")
	}
}

func TestPiModelRefResolvesTheAPIID(t *testing.T) {
	overlay := defaultOpenAICompatibleOverlay()
	// The overlay selects the curated alias; Pi has to be handed the API id of
	// that same model, or the request fails on an id the API does not know.
	if got := PiModelRef(overlay); got != "openai-compatible/deepseek-ai/DeepSeek-V4-Flash-0731" {
		t.Fatalf("PiModelRef() = %q", got)
	}
	// A model the current catalogue did not list is passed through: the
	// selection may name something the catalogue fetch could not see.
	unknown := ManagedOverlay{Model: "openai-compatible/not-in-catalogue"}
	if got := PiModelRef(unknown); got != "openai-compatible/not-in-catalogue" {
		t.Fatalf("unknown alias = %q", got)
	}
	provider := ManagedOverlay{
		Model: "openai-compatible/alias-model",
		Providers: []ProviderOverlay{{
			Kind:   "openai-compatible",
			Models: []ProviderModelConfig{{ID: "alias-model", ModelID: "vendor/real-model"}},
		}},
	}
	if got := PiModelRef(provider); got != "openai-compatible/vendor/real-model" {
		t.Fatalf("provider model ref = %q", got)
	}
	// An overlay that names no model at all resolves through the effective
	// default, and for Pi that default is the curated model it can run.
	if got := PiModelRef(ManagedOverlay{OpenAICompatibleEnabled: true}); got != "openai-compatible/deepseek-ai/DeepSeek-V4-Flash-0731" {
		t.Fatalf("default overlay produced %q", got)
	}
}

// The models a project renders decide its fallback: a project connected to
// another platform must not be handed an OpenAI-compatible reference its own models.json
// does not contain (#347 review).
func TestPiFallbackFollowsTheRenderedModels(t *testing.T) {
	mistralOnly := ManagedOverlay{
		Providers: []ProviderOverlay{{
			Kind:      "mistral",
			Name:      "Mistral AI",
			BaseURL:   "https://api.mistral.ai/v1",
			APIKeyEnv: MistralAPIKeyEnv,
			Models:    []ProviderModelConfig{{ID: "mistral-medium-3", ModelID: "mistral-medium-3-5", Name: "Mistral Medium"}},
		}},
	}
	if got := piFallbackModelRef(mistralOnly); got != "" {
		t.Fatalf("a project with no OpenAI-compatible models fell back to %q", got)
	}
	got, err := ComposePiModelsConfig(mistralOnly)
	if err != nil {
		t.Fatal(err)
	}
	var doc piModelsFile
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.Providers["openai-compatible"]; ok {
		t.Fatalf("an OpenAI-compatible provider was written for a Mistral-only project:\n%s", got)
	}
	if _, ok := doc.Providers["mistral"]; !ok {
		t.Fatalf("no mistral provider in:\n%s", got)
	}

	// OpenAI-compatible connected, but the project listed a model set that holds none of
	// the curated defaults: the fallback is one of the models it did list, and
	// PiModelRef still resolves its alias to the id the API knows.
	gemmaOnly := ManagedOverlay{
		OpenAICompatibleEnabled: true,
		Models:                  []OpenAICompatibleModelConfig{{ID: "gemma-4", ModelID: "google/gemma-4-31B-it", Name: "Gemma 4"}},
	}
	if got := piFallbackModelRef(gemmaOnly); got != "openai-compatible/gemma-4" {
		t.Fatalf("explicit list fallback = %q", got)
	}
	if got := PiModelRef(gemmaOnly); got != "openai-compatible/google/gemma-4-31B-it" {
		t.Fatalf("PiModelRef() = %q", got)
	}

	// A curated default is preferred over that first-entry rule, so the default
	// path keeps starting on the model the init recap showed.
	if got := piFallbackModelRef(defaultOpenAICompatibleOverlay()); got != "openai-compatible/deepseek-v4-flash" {
		t.Fatalf("curated default was not preferred: %q", got)
	}
}

// A selection that belongs to a platform this run does not configure is refused
// with the platforms that are configured: Pi resolves the model on the command
// line alone, so the alternative is a session that fails on its first request
// (#347 review).
func TestPiRefusesAModelFromAnUnconfiguredPlatform(t *testing.T) {
	overlay := ManagedOverlay{
		Model: "openai-compatible/deepseek-v4-flash",
		Providers: []ProviderOverlay{{
			Kind:      "mistral",
			BaseURL:   "https://api.mistral.ai/v1",
			APIKeyEnv: MistralAPIKeyEnv,
			Models:    []ProviderModelConfig{{ID: "mistral-medium-3", ModelID: "mistral-medium-3-5"}},
		}},
	}
	_, err := ComposePiModelsConfig(overlay)
	if err == nil {
		t.Fatal("a model from an unconfigured platform was accepted")
	}
	for _, want := range []string{"openai-compatible/deepseek-v4-flash", "mistral"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal = %v, want it to name %q", err, want)
		}
	}
	// The same selection is fine once OpenAI-compatible is one of the connected platforms:
	// a known platform is not a promise that the model exists in a catalogue
	// fetched live.
	overlay.Models = defaultOpenAICompatibleOverlay().Models
	overlay.OpenAICompatibleEnabled = true
	if _, err := ComposePiModelsConfig(overlay); err != nil {
		t.Fatalf("OpenAI-compatible is configured but its model was refused: %v", err)
	}
}

func TestComposePiSettingsDisablesInstallTelemetry(t *testing.T) {
	got, err := ComposePiSettingsConfig()
	if err != nil {
		t.Fatal(err)
	}
	var settings piSettingsFile
	if err := json.Unmarshal([]byte(got), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.EnableInstallTelemetry {
		t.Fatal("install telemetry is still enabled in a managed guest")
	}
}

// The configuration travels the guest as shell text. A quote inside a model
// name must not be able to end the argument and turn the rest into commands.
func TestPiGuestConfigScriptQuotesTheJSON(t *testing.T) {
	overlay := defaultOpenAICompatibleOverlay()
	overlay.Models[0].Name = "Qwen's coder"
	script, err := piGuestConfigScript(overlay)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, `"$HOME/.pi/agent/models.json"`) || !strings.Contains(script, `"$HOME/.pi/agent/settings.json"`) || !strings.Contains(script, `"$HOME/.pi/agent/mcp.json"`) {
		t.Fatalf("script does not write all three managed files:\n%s", script)
	}
	mcp, err := ComposePiMCPConfig(overlay.MCPConnectors)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, shellQuote(mcp)+` > "$HOME/.pi/agent/mcp.json"`) {
		t.Fatalf("script does not write the composed MCP document:\n%s", script)
	}
	// shellQuote turns ' into '\''; the unescaped form must not survive.
	if strings.Contains(script, `Qwen's coder`) {
		t.Fatalf("an unescaped quote reached the shell text:\n%s", script)
	}
	if !strings.Contains(script, `Qwen'\''s coder`) {
		t.Fatalf("the quote was not escaped as expected:\n%s", script)
	}
}

func TestPiGuestInstallScriptPinsTheRelease(t *testing.T) {
	script := piGuestInstallScript()
	// The package and the version are quoted separately by shellQuote, so the
	// check is on the two values, not on their concatenation.
	if !strings.Contains(script, PiPackage) || !strings.Contains(script, PiVersion) {
		t.Fatalf("install script does not pin the release: %s", script)
	}
	if !strings.Contains(script, "npm install --global --prefix") {
		t.Fatalf("install script = %s", script)
	}
	// The install runs as the guest user, and the managed agent-vm template
	// leaves npm's global prefix root-owned: a plain global install fails there
	// with EACCES and Pi never launches. The prefix must stay user-owned.
	if !strings.Contains(script, `--prefix "$HOME/.local"`) {
		t.Fatalf("install script does not use a user-owned prefix: %s", script)
	}
	if strings.Contains(script, "npm install -g ") {
		t.Fatalf("install script still installs into the root-owned global prefix: %s", script)
	}
	// The fragment is run through `sh -c`, so a failure has to be an exit code.
	if !strings.Contains(script, "|| exit 1") {
		t.Fatalf("install script swallows a failed install: %s", script)
	}
}

// The install lands in a user-owned prefix, so the launch has to put that
// prefix on the guest PATH: nothing else does, and `exec pi` would otherwise
// not find the binary it just installed.
func TestPiAgentLaunchAddsTheInstallPrefixToPath(t *testing.T) {
	launch := piAgentLaunch("/tmp/codebox-agent.env", "/workspace", nil)
	if !strings.Contains(launch, "PATH="+piGuestBinDir+":$PATH") {
		t.Fatalf("launch does not search the install prefix: %s", launch)
	}
	if !strings.Contains(launch, "exec pi") {
		t.Fatalf("launch does not exec pi: %s", launch)
	}
}

func TestPiResumeArgs(t *testing.T) {
	if got := piResumeArgs(false); len(got) != 0 {
		t.Fatalf("a guest without sessions must start fresh, got %v", got)
	}
	if got := piResumeArgs(true); len(got) != 1 || got[0] != "--continue" {
		t.Fatalf("resume args = %v", got)
	}
}

func TestComposePiModelsConfigLocalProvider(t *testing.T) {
	t.Run("coexists with OpenAI-compatible in Pi models.json", func(t *testing.T) {
		overlay := defaultOpenAICompatibleOverlay()
		overlay.Providers = []ProviderOverlay{{
			Kind:    string(ProviderLocal),
			Name:    "Ollama",
			BaseURL: LocalGuestBaseURL(11434),
			Models:  []ProviderModelConfig{{ID: "qwen2.5:3b", Name: "qwen2.5:3b"}},
		}}
		got, err := ComposePiModelsConfig(overlay)
		if err != nil {
			t.Fatalf("ComposePiModelsConfig: %v", err)
		}
		var doc piModelsFile
		if err := json.Unmarshal([]byte(got), &doc); err != nil {
			t.Fatalf("invalid json: %v\n%s", err, got)
		}
		local, ok := doc.Providers["local"]
		if !ok {
			t.Fatalf("Pi models.json omitted local provider:\n%s", got)
		}
		if local.BaseURL != "http://host.microsandbox.internal:11434/v1" {
			t.Fatalf("local baseUrl = %q", local.BaseURL)
		}
		// Pi hides providers from /model unless apiKey resolves to a non-empty value.
		if local.APIKey == "" || strings.HasPrefix(local.APIKey, "$") {
			t.Fatalf("local apiKey = %q, want literal non-empty non-env placeholder for Pi", local.APIKey)
		}
		if len(local.Models) != 1 || local.Models[0].ID != "qwen2.5:3b" {
			t.Fatalf("local models = %+v", local.Models)
		}
	})

	t.Run("local-only project composes without OpenAI-compatible and picks local fallback", func(t *testing.T) {
		overlay := ManagedOverlay{
			Providers: []ProviderOverlay{{
				Kind:    string(ProviderLocal),
				Name:    "Ollama",
				BaseURL: LocalGuestBaseURL(11434),
				Models:  []ProviderModelConfig{{ID: "qwen2.5:3b", Name: "qwen2.5:3b"}},
			}},
		}
		got, err := ComposePiModelsConfig(overlay)
		if err != nil {
			t.Fatalf("ComposePiModelsConfig local-only: %v", err)
		}
		var doc piModelsFile
		if err := json.Unmarshal([]byte(got), &doc); err != nil {
			t.Fatalf("invalid json: %v\n%s", err, got)
		}
		if _, hasDefault := doc.Providers["openai-compatible"]; hasDefault {
			t.Fatalf("local-only Pi models.json leaked OpenAI-compatible provider:\n%s", got)
		}
		if _, hasLocal := doc.Providers["local"]; !hasLocal {
			t.Fatalf("local-only Pi models.json missing local provider:\n%s", got)
		}
		if ref := PiModelRef(overlay); ref != "local/qwen2.5:3b" {
			t.Fatalf("PiModelRef local-only = %q, want local/qwen2.5:3b", ref)
		}
	})
}
