package core

import (
	"reflect"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

func TestResolveModelRefMultiInstance(t *testing.T) {
	t.Parallel()

	targets := ProviderTargetsFromConfigs([]plugin.ProviderInstanceConfig{
		{ID: "openai-compatible", Kind: "openai-compatible"},
		{ID: "openrouter", Kind: "openai-compatible"},
		{ID: "ollama", Kind: "local"},
		{ID: "mistral-eu", Kind: "mistral"},
	})

	for _, tc := range []struct {
		raw      string
		wantInst string
		wantKind string
		wantID   string
		wantOK   bool
	}{
		{raw: "openrouter/gpt-4.1", wantInst: "openrouter", wantKind: "openai-compatible", wantID: "gpt-4.1", wantOK: true},
		{raw: "openrouter/anthropic/claude-sonnet", wantInst: "openrouter", wantKind: "openai-compatible", wantID: "anthropic/claude-sonnet", wantOK: true},
		{raw: "ollama/qwen2.5:3b", wantInst: "ollama", wantKind: "local", wantID: "qwen2.5:3b", wantOK: true},
		{raw: "mistral-eu/mistral-large-latest", wantInst: "mistral-eu", wantKind: "mistral", wantID: "mistral-large-latest", wantOK: true},
		{raw: "openai-compatible/gpt-4.1", wantInst: "openai-compatible", wantKind: "openai-compatible", wantID: "gpt-4.1", wantOK: true},
		// Bare & slash-containing HuggingFace IDs resolve to default openai-compatible.
		{raw: "gpt-4.1", wantInst: "openai-compatible", wantKind: "openai-compatible", wantID: "gpt-4.1", wantOK: true},
		{raw: "Qwen/Qwen3-Coder-30B-A3B-Instruct", wantInst: "openai-compatible", wantKind: "openai-compatible", wantID: "Qwen/Qwen3-Coder-30B-A3B-Instruct", wantOK: true},
		// Unconfigured built-in prefix must NOT leak into default openai-compatible.
		{raw: "mistral/mistral-large-latest", wantOK: false},
		{raw: "local/qwen2.5:3b", wantOK: false},
		// Empty segments must be rejected.
		{raw: "", wantOK: false},
		{raw: "openrouter/", wantOK: false},
		{raw: "openai-compatible/", wantOK: false},
	} {
		got, ok := ResolveModelRef(tc.raw, targets)
		if ok != tc.wantOK {
			t.Errorf("ResolveModelRef(%q) ok=%v, want %v (got=%+v)", tc.raw, ok, tc.wantOK, got)
			continue
		}
		if !tc.wantOK {
			continue
		}
		if got.InstanceID != tc.wantInst || got.ProviderKind != tc.wantKind || got.ModelID != tc.wantID {
			t.Errorf("ResolveModelRef(%q) = %+v, want inst=%q kind=%q id=%q",
				tc.raw, got, tc.wantInst, tc.wantKind, tc.wantID)
		}
	}
}

func TestResolveModelRefCustomOnlyDoesNotAcceptBareOrDefaultPrefix(t *testing.T) {
	t.Parallel()

	openRouterOnly := ProviderTargetsFromEndpoints([]plugin.InferenceEndpoint{
		{InstanceID: "openrouter", Kind: "openai-compatible"},
	})
	if ref, ok := ResolveModelRef("openrouter/gpt-4.1", openRouterOnly); !ok || ref.InstanceID != "openrouter" || ref.ModelID != "gpt-4.1" {
		t.Fatalf("ResolveModelRef(openrouter/gpt-4.1) = (%+v, %v)", ref, ok)
	}
	for _, rejected := range []string{"gpt-4.1", "openai-compatible/gpt-4.1", "mistral/mistral-large-latest", "local/qwen"} {
		if ref, ok := ResolveModelRef(rejected, openRouterOnly); ok {
			t.Errorf("custom-only openrouter must reject %q, got %+v", rejected, ref)
		}
	}
}

func TestMatchAndFilterModelRefsForInstance(t *testing.T) {
	t.Parallel()

	targets := ProviderTargetsFromConfigs([]plugin.ProviderInstanceConfig{
		{ID: "openai-compatible", Kind: "openai-compatible"},
		{ID: "openrouter", Kind: "openai-compatible"},
		{ID: "ollama", Kind: "local"},
	})
	refs := []string{
		"openai-compatible/gpt-4.1",
		"Qwen/Qwen3-Coder",
		"openrouter/anthropic/claude-sonnet",
		"openrouter/gpt-4.1",
		"ollama/qwen2.5:3b",
	}

	gotDefault := FilterModelRefsForInstance(refs, targets[0], targets)
	if len(gotDefault) != 2 || gotDefault[0].ModelID != "gpt-4.1" || gotDefault[1].ModelID != "Qwen/Qwen3-Coder" {
		t.Fatalf("default refs = %+v", gotDefault)
	}
	gotOR := FilterModelRefsForInstance(refs, targets[1], targets)
	if len(gotOR) != 2 || gotOR[0].ModelID != "anthropic/claude-sonnet" || gotOR[1].ModelID != "gpt-4.1" {
		t.Fatalf("openrouter refs = %+v", gotOR)
	}
	gotStrict := FilterModelIDsForInstance(refs, "openai-compatible")
	if !reflect.DeepEqual(gotStrict, []string{"gpt-4.1"}) {
		t.Fatalf("FilterModelIDsForInstance(openai-compatible) = %v, want [gpt-4.1]", gotStrict)
	}
}
