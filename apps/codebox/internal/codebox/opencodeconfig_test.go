package codebox

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestComposeConfigContentOverridesModelOnly(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{Model: "openai-compatible/gpt-oss-120b"})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatalf("composed content must be valid JSON: %v\n%s", err, content)
	}
	if parsed["model"] != "openai-compatible/gpt-oss-120b" {
		t.Fatalf("model = %v", parsed["model"])
	}
	if _, hasSmall := parsed["small_model"]; hasSmall {
		t.Fatalf("small_model should not be emitted: %v", parsed["small_model"])
	}
	// The base asset's provider block and permissions survive the compose.
	provider, ok := parsed["providers"].(map[string]any)
	if !ok {
		t.Fatalf("provider block lost: %v", parsed["providers"])
	}
	openAI, ok := provider["openai-compatible"].(map[string]any)
	if !ok || openAI["package"] != "@ai-sdk/openai-compatible" {
		t.Fatalf("openai-compatible provider lost: %v", provider)
	}
	if _, ok := parsed["permissions"]; !ok {
		t.Fatal("permissions block lost")
	}
	// The API key reference survives (never a literal).
	if !strings.Contains(content, "{env:OPENAI_COMPATIBLE_API_KEY}") {
		t.Fatal("the api key env reference must survive the compose")
	}
}

func TestComposeConfigContentDefaults(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["model"] != defaultOpencodeModel {
		t.Fatalf("default model = %v, want %s", parsed["model"], defaultOpencodeModel)
	}
}

func TestComposeConfigContentRestrictsProvidersAndConnectPolicy(t *testing.T) {
	extractPolicies := func(t *testing.T, content string) []map[string]any {
		t.Helper()
		var parsed map[string]any
		if err := json.Unmarshal([]byte(content), &parsed); err != nil {
			t.Fatalf("invalid composed JSON: %v", err)
		}
		raw, ok := parsed["policies"].([]any)
		if !ok {
			t.Fatalf("policies missing or wrong type: %#v", parsed["policies"])
		}
		out := make([]map[string]any, 0, len(raw))
		for _, item := range raw {
			m, ok := item.(map[string]any)
			if !ok {
				t.Fatalf("policy entry wrong type: %#v", item)
			}
			out = append(out, m)
		}
		return out
	}

	assertAllowedProviders := func(t *testing.T, policies []map[string]any, want ...string) {
		t.Helper()
		if len(policies) != len(want)+2 {
			t.Fatalf("policies len = %d, want %d: %#v", len(policies), len(want)+2, policies)
		}
		if policies[0]["action"] != "provider.use" || policies[0]["resource"] != "*" || policies[0]["effect"] != "deny" {
			t.Fatalf("first policy must deny all providers, got %#v", policies[0])
		}
		for i, id := range want {
			p := policies[i+1]
			if p["action"] != "provider.use" || p["resource"] != id || p["effect"] != "allow" {
				t.Fatalf("policy[%d] = %#v, want allow provider.use %q", i+1, p, id)
			}
		}
		last := policies[len(policies)-1]
		if last["action"] != "integration.connect" || last["resource"] != "*" || last["effect"] != "deny" {
			t.Fatalf("last policy must deny integration.connect *, got %#v", last)
		}
	}

	t.Run("default allows only openai-compatible", func(t *testing.T) {
		content, err := ComposeConfigContent(ManagedOverlay{})
		if err != nil {
			t.Fatal(err)
		}
		assertAllowedProviders(t, extractPolicies(t, content), "openai-compatible")
	})

	t.Run("mistral-only provider denies default openai-compatible", func(t *testing.T) {
		content, err := ComposeConfigContent(ManagedOverlay{
			Model: "mistral/mistral-large-latest",
			Providers: []ProviderOverlay{{
				Kind: "mistral", Name: "Mistral AI", BaseURL: "https://api.mistral.ai/v1", APIKeyEnv: MistralAPIKeyEnv,
				Models: []ProviderModelConfig{{ID: "mistral-large-latest", Name: "Mistral Large"}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertAllowedProviders(t, extractPolicies(t, content), "mistral")
	})

	t.Run("multiple configured providers stay sorted", func(t *testing.T) {
		content, err := ComposeConfigContent(ManagedOverlay{
			OpenAICompatibleEnabled: true,
			Model:                   "openai-compatible/deepseek-v4-flash",
			Providers: []ProviderOverlay{
				{
					Kind: "mistral", Name: "Mistral AI", BaseURL: "https://api.mistral.ai/v1", APIKeyEnv: MistralAPIKeyEnv,
					Models: []ProviderModelConfig{{ID: "mistral-large-latest", Name: "Mistral Large"}},
				},
				{
					Kind: "local", Name: "Serveur local", BaseURL: "http://127.0.0.1:11434/v1",
					Models: []ProviderModelConfig{{ID: "qwen", Name: "Qwen"}},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertAllowedProviders(t, extractPolicies(t, content), "local", "mistral", "openai-compatible")
	})
}

func TestComposeConfigContentRestrictsOpenAICompatibleModelsToSelection(t *testing.T) {
	choice := DefaultOpenAICompatibleModels()[1]
	content, err := ComposeConfigContent(ManagedOverlay{
		Model:  choice.Ref(),
		Models: []OpenAICompatibleModelConfig{choice.ModelConfig()},
	})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatal(err)
	}
	provider := parsed["providers"].(map[string]any)["openai-compatible"].(map[string]any)
	models := provider["models"].(map[string]any)
	if len(models) != 1 {
		t.Fatalf("models = %v; unselected base models must not remain visible", models)
	}
	selected := models[choice.OpenCodeID].(map[string]any)
	if selected["name"] != choice.Name || selected["limit"].(map[string]any)["context"] != float64(choice.Context) {
		t.Fatalf("selected model definition = %v", selected)
	}
	if selected["limit"].(map[string]any)["output"] != float64(choice.Output) {
		t.Fatalf("output token limit was lost: %v", selected["limit"])
	}
	if selected["modelID"] != choice.ID {
		t.Fatalf("OpenAI-compatible model ID = %v, want %s", selected["modelID"], choice.ID)
	}
	if selected["capabilities"].(map[string]any)["input"].([]any)[0] != "text" {
		t.Fatalf("model input capabilities = %v", selected["capabilities"])
	}

	// Custom requestBody overrides (such as tool_choice=auto) still render cleanly.
	withBody := choice.ModelConfig()
	withBody.RequestBody = map[string]any{"tool_choice": "auto"}
	bodyContent, err := ComposeConfigContent(ManagedOverlay{
		Model:  choice.Ref(),
		Models: []OpenAICompatibleModelConfig{withBody},
	})
	if err != nil {
		t.Fatal(err)
	}
	var bodyParsed map[string]any
	if err := json.Unmarshal([]byte(bodyContent), &bodyParsed); err != nil {
		t.Fatal(err)
	}
	bodyModel := bodyParsed["providers"].(map[string]any)["openai-compatible"].(map[string]any)["models"].(map[string]any)[choice.OpenCodeID].(map[string]any)
	if bodyModel["body"].(map[string]any)["tool_choice"] != "auto" {
		t.Fatalf("custom requestBody tool_choice was lost: %v", bodyModel)
	}
}

func TestComposeConfigContentMarksGemmaAsVisionCapable(t *testing.T) {
	choice := DefaultOpenAICompatibleModels()[3]
	content, err := ComposeConfigContent(ManagedOverlay{
		Model:  choice.Ref(),
		Models: []OpenAICompatibleModelConfig{choice.ModelConfig()},
	})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatal(err)
	}
	provider := parsed["providers"].(map[string]any)["openai-compatible"].(map[string]any)
	gemma := provider["models"].(map[string]any)[choice.OpenCodeID].(map[string]any)
	inputs := gemma["capabilities"].(map[string]any)["input"].([]any)
	if len(inputs) != 2 || inputs[0] != "text" || inputs[1] != "image" {
		t.Fatalf("Gemma input capabilities = %v", inputs)
	}
}

func TestComposeConfigContentNeverEmitsPartialModelLimits(t *testing.T) {
	for _, choice := range DefaultOpenAICompatibleModels() {
		t.Run(choice.OpenCodeID, func(t *testing.T) {
			content, err := ComposeConfigContent(ManagedOverlay{
				Model:  choice.Ref(),
				Models: []OpenAICompatibleModelConfig{choice.ModelConfig()},
			})
			if err != nil {
				t.Fatal(err)
			}
			var config map[string]any
			if err := json.Unmarshal([]byte(content), &config); err != nil {
				t.Fatal(err)
			}
			if config["model"] != choice.Ref() {
				t.Fatalf("model selection = %v, want %s", config["model"], choice.Ref())
			}
			models := config["providers"].(map[string]any)["openai-compatible"].(map[string]any)["models"].(map[string]any)
			if len(models) != 1 || models[choice.OpenCodeID] == nil {
				t.Fatalf("an unselected model survived selection: %v", models)
			}
			assertValidModelLimits(t, models)
		})
	}
}

func TestComposeConfigContentHandlesPartialProviderLimits(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{
		Model: "openai-compatible/complete",
		Providers: []ProviderOverlay{{
			Kind: "openai-compatible", Name: "Test", BaseURL: "https://api.example.com/v1", APIKeyEnv: OpenAICompatibleAPIKeyEnv,
			Models: []ProviderModelConfig{
				{ID: "complete", Name: "Complete", Context: 1024, Output: 256},
				{ID: "context-only", Name: "Context only", Context: 1024},
				{ID: "output-only", Name: "Output only", Output: 256},
				{ID: "unknown", Name: "Unknown"},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		t.Fatal(err)
	}
	models := config["providers"].(map[string]any)["openai-compatible"].(map[string]any)["models"].(map[string]any)
	assertValidModelLimits(t, models)

	complete := models["complete"].(map[string]any)
	limit := complete["limit"].(map[string]any)
	if limit["context"] != float64(1024) || limit["output"] != float64(256) {
		t.Fatalf("verified limits were lost: %v", limit)
	}
	for _, id := range []string{"context-only", "output-only", "unknown"} {
		model := models[id].(map[string]any)
		if _, exists := model["limit"]; exists {
			t.Errorf("%s must omit limit and let OpenCode apply its defaults: %v", id, model["limit"])
		}
	}
}

func assertValidModelLimits(t *testing.T, models map[string]any) {
	t.Helper()
	if len(models) == 0 {
		t.Fatal("model map must not be empty")
	}
	for id, raw := range models {
		model := raw.(map[string]any)
		limit, exists := model["limit"]
		if !exists {
			continue
		}
		fields := limit.(map[string]any)
		if fields["context"] == nil || fields["output"] == nil {
			t.Errorf("%s has a partial OpenCode limit: %v", id, fields)
		}
	}
}

func TestDetectOverlayConflicts(t *testing.T) {
	overlay := ManagedOverlay{Model: "openai-compatible/gpt-oss-120b"}
	project := map[string]any{
		"model":               "openai-compatible/deepseek-v4-flash",
		"totally_unknown_key": "kept",
	}
	conflicts := DetectOverlayConflicts(project, overlay)
	if len(conflicts) != 1 || conflicts[0].Field != "model" {
		t.Fatalf("conflicts = %+v", conflicts)
	}
	if conflicts[0].ProjectValue != "openai-compatible/deepseek-v4-flash" || conflicts[0].ManagedValue != "openai-compatible/gpt-oss-120b" {
		t.Fatalf("conflict values = %+v", conflicts[0])
	}
	// Matching values are not conflicts; unknown keys are ignored.
	agreeing := map[string]any{"model": "openai-compatible/gpt-oss-120b", "other": 1}
	if conflicts := DetectOverlayConflicts(agreeing, overlay); len(conflicts) != 0 {
		t.Fatalf("agreeing project must not conflict: %+v", conflicts)
	}
	// Absent fields are not conflicts.
	if conflicts := DetectOverlayConflicts(map[string]any{}, overlay); len(conflicts) != 0 {
		t.Fatalf("empty project must not conflict: %+v", conflicts)
	}
	// A non-string project value is reported with its raw JSON.
	weird := map[string]any{"model": 42}
	conflicts = DetectOverlayConflicts(weird, overlay)
	if len(conflicts) != 1 || conflicts[0].ProjectValue != "42" {
		t.Fatalf("non-string value = %+v", conflicts)
	}
}

func TestFormatConflictsNamesBothValues(t *testing.T) {
	msg := FormatConflicts([]ConfigConflict{{Field: "model", ProjectValue: "a/b", ManagedValue: "c/d"}})
	if !strings.Contains(msg, "model") || !strings.Contains(msg, "a/b") || !strings.Contains(msg, "c/d") {
		t.Fatalf("message = %q", msg)
	}
	if FormatConflicts(nil) != "" {
		t.Fatal("no conflicts must format empty")
	}
}

func TestDeepMergeMaps(t *testing.T) {
	dst := map[string]any{
		"provider": map[string]any{"openai-compatible": map[string]any{"npm": "x", "name": "OpenAI Compatible"}},
		"model":    "old",
	}
	src := map[string]any{
		"provider": map[string]any{"openai-compatible": map[string]any{"npm": "y"}},
		"model":    "new",
	}
	merged := deepMergeMaps(dst, src)
	if merged["model"] != "new" {
		t.Fatalf("scalar override = %v", merged["model"])
	}
	openAI := merged["provider"].(map[string]any)["openai-compatible"].(map[string]any)
	if openAI["npm"] != "y" || openAI["name"] != "OpenAI Compatible" {
		t.Fatalf("nested merge = %v", openAI)
	}
	// Inputs are not mutated.
	if dst["model"] != "old" {
		t.Fatal("dst was mutated")
	}
}

// TestManagedConfigDoesNotRelyOnAutoupdate guards the one mistake that would
// silently restore the notice: moving the opt-out into the managed overlay.
// At the pinned version the updater reads `autoupdate` from the guest global
// config only, so an overlay field compiles, looks right in the composed
// document, and does nothing. The load-bearing mechanism is the environment
// variable, and its presence at each launch site is asserted by the runtime
// tests (guest, agent-vm, Microsandbox).
func TestManagedConfigDoesNotRelyOnAutoupdate(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{})
	if err != nil {
		t.Fatalf("ComposeConfigContent: %v", err)
	}
	// The positive half: the composed config is real and reachable, so the
	// negative assertion below is not passing on an empty document.
	if !strings.Contains(content, `"openai-compatible"`) {
		t.Fatalf("composed config lost the provider block: %s", content)
	}
	if strings.Contains(content, "autoupdate") {
		t.Fatalf("managed config must not carry an inert autoupdate field: %s", content)
	}
}
