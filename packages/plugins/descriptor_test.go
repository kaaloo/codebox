package plugins

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestValidatePluginID(t *testing.T) {
	t.Parallel()

	valid := []string{"microsandbox", "agent-vm", "openai-compatible", "opencode", "pi", "store_1", "a", "0abc"}
	for _, id := range valid {
		if err := ValidatePluginID(id); err != nil {
			t.Errorf("ValidatePluginID(%q) unexpected error: %v", id, err)
		}
	}

	invalid := []string{
		"",
		"Microsandbox",
		"-leading-dash",
		"_leading_underscore",
		"has space",
		"../escape",
		"provider/sub",
		"a:b",
		strings.Repeat("a", maxPluginIDLen+1),
	}
	for _, id := range invalid {
		if err := ValidatePluginID(id); err == nil {
			t.Errorf("ValidatePluginID(%q) expected error, got nil", id)
		}
	}
}

func TestPluginMetaValidateAndPlatforms(t *testing.T) {
	t.Parallel()

	meta := PluginMeta{
		ID:          "agent-vm",
		DisplayName: "agent-vm",
		Platforms:   []string{"darwin", "linux"},
	}
	if err := meta.Validate(); err != nil {
		t.Fatalf("meta.Validate(): %v", err)
	}
	if !meta.SupportsPlatform("darwin") || !meta.SupportsPlatform("linux") {
		t.Fatalf("expected darwin and linux support")
	}
	if meta.SupportsPlatform("windows") {
		t.Fatalf("expected windows to be unsupported")
	}

	allOS := PluginMeta{ID: "microsandbox", DisplayName: "Microsandbox"}
	if !allOS.SupportsPlatform("windows") || !allOS.SupportsPlatform("linux") {
		t.Fatalf("empty Platforms should support every OS")
	}

	for _, tc := range []struct {
		name string
		meta PluginMeta
	}{
		{"missing id", PluginMeta{DisplayName: "X"}},
		{"missing display name", PluginMeta{ID: "x", DisplayName: "   "}},
		{"invalid platform", PluginMeta{ID: "x", DisplayName: "X", Platforms: []string{"Linux"}}},
		{"duplicate platform", PluginMeta{ID: "x", DisplayName: "X", Platforms: []string{"linux", "linux"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.meta.Validate(); err == nil {
				t.Fatalf("expected validation error for %+v", tc.meta)
			}
		})
	}
}

func TestValidateFieldSpecs(t *testing.T) {
	t.Parallel()

	valid := []FieldSpec{
		{Key: "baseURL", Label: "URL de base", Kind: FieldURL, Required: true, EnvVar: "CODEBOX_BASE_URL"},
		{Key: "cpus", Label: "CPU", Kind: FieldInt, Default: 2, EnvVar: "CODEBOX_CPUS"},
		{Key: "apiKey", Label: "Clé API", Kind: FieldSecret, Required: true},
		{Key: "apiKeyEmptyDefault", Label: "Clé API optionnelle", Kind: FieldSecret, Default: ""},
		{
			Key:   "mode",
			Label: "Mode",
			Kind:  FieldSelect,
			Options: []FieldOption{
				{Value: "strict", Label: "Strict"},
				{Value: "open", Label: "Ouvert"},
			},
		},
		{
			Key:      "localPort",
			Label:    "Serveur local",
			Kind:     FieldSelect,
			Discover: func(context.Context) ([]FieldOption, error) { return nil, nil },
		},
	}
	if err := ValidateFieldSpecs(valid); err != nil {
		t.Fatalf("ValidateFieldSpecs(valid): %v", err)
	}

	badCases := []struct {
		name  string
		specs []FieldSpec
	}{
		{"empty key", []FieldSpec{{Key: "", Label: "A", Kind: FieldString}}},
		{"bad key chars", []FieldSpec{{Key: "bad key", Label: "A", Kind: FieldString}}},
		{"missing label", []FieldSpec{{Key: "k", Label: " ", Kind: FieldString}}},
		{"unknown kind", []FieldSpec{{Key: "k", Label: "K", Kind: FieldKind("yaml")}}},
		{"secret with default", []FieldSpec{{Key: "token", Label: "Token", Kind: FieldSecret, Default: "hardcoded-value"}}},
		{"secret with non-string default", []FieldSpec{{Key: "token", Label: "Token", Kind: FieldSecret, Default: 42}}},
		{"invalid env var lowercase", []FieldSpec{{Key: "k", Label: "K", Kind: FieldString, EnvVar: "lower_var"}}},
		{"invalid env var equals", []FieldSpec{{Key: "k", Label: "K", Kind: FieldString, EnvVar: "FOO=BAR"}}},
		{"select without options or discover", []FieldSpec{{Key: "k", Label: "K", Kind: FieldSelect}}},
		{"select empty option value", []FieldSpec{{Key: "k", Label: "K", Kind: FieldSelect, Options: []FieldOption{{Value: ""}}}}},
		{"select duplicate option", []FieldSpec{{Key: "k", Label: "K", Kind: FieldSelect, Options: []FieldOption{{Value: "a"}, {Value: "a"}}}}},
		{"duplicate field keys", []FieldSpec{
			{Key: "k", Label: "K1", Kind: FieldString},
			{Key: "k", Label: "K2", Kind: FieldInt},
		}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateFieldSpecs(tc.specs); err == nil {
				t.Fatalf("ValidateFieldSpecs(%s) expected error, got nil", tc.name)
			}
		})
	}
}

func TestSecretValueRedaction(t *testing.T) {
	t.Parallel()

	canary := "synthetic-secret-canary-do-not-leak"
	psv := ProjectSecretValue{
		Value:     canary,
		Source:    "gateway",
		Reference: "gateway-proj-rev-2",
	}
	for _, formatted := range []string{fmt.Sprintf("%s", psv), fmt.Sprintf("%v", psv), fmt.Sprintf("%#v", psv)} {
		if strings.Contains(formatted, canary) {
			t.Fatalf("ProjectSecretValue leaked secret value in %q", formatted)
		}
		if !strings.Contains(formatted, "gateway") || !strings.Contains(formatted, "[REDACTED]") {
			t.Fatalf("ProjectSecretValue missing expected metadata/redaction in %q", formatted)
		}
	}

	rsb := ResolvedSecretBinding{
		Binding: SecretBinding{GuestEnv: "OPENAI_COMPATIBLE_API_KEY"},
		Value:   canary,
		Source:  "keychain",
	}
	for _, formatted := range []string{fmt.Sprintf("%s", rsb), fmt.Sprintf("%v", rsb), fmt.Sprintf("%#v", rsb)} {
		if strings.Contains(formatted, canary) {
			t.Fatalf("ResolvedSecretBinding leaked secret value in %q", formatted)
		}
		if !strings.Contains(formatted, "OPENAI_COMPATIBLE_API_KEY") || !strings.Contains(formatted, "[REDACTED]") {
			t.Fatalf("ResolvedSecretBinding missing expected metadata/redaction in %q", formatted)
		}
	}
}

func TestResolveModelRef(t *testing.T) {
	t.Parallel()

	endpoints := []InferenceEndpoint{
		{
			InstanceID: "openrouter",
			Kind:       "openai-compatible",
			Protocol:   ProtocolOpenAICompletions,
			Models: []ModelSpec{
				{Alias: "sonnet", APIModelID: "anthropic/claude-sonnet-4"},
				{APIModelID: "openai/gpt-oss-120b"},
			},
		},
	}

	ep, model, ok := ResolveModelRef(endpoints, "openrouter/sonnet")
	if !ok || ep.InstanceID != "openrouter" || model.APIModelID != "anthropic/claude-sonnet-4" {
		t.Fatalf("ResolveModelRef alias = (%q, %+v, %v)", ep.InstanceID, model, ok)
	}

	ep, model, ok = ResolveModelRef(endpoints, "openrouter/anthropic/claude-sonnet-4")
	if !ok || ep.InstanceID != "openrouter" || model.EffectiveID() != "sonnet" {
		t.Fatalf("ResolveModelRef slashed API ID = (%q, %+v, %v)", ep.InstanceID, model, ok)
	}

	ep, model, ok = ResolveModelRef(endpoints, "openrouter/openai/gpt-oss-120b")
	if !ok || model.EffectiveID() != "openai/gpt-oss-120b" {
		t.Fatalf("ResolveModelRef unaliased slashed ID = (%q, %+v, %v)", ep.InstanceID, model, ok)
	}

	for _, miss := range []string{"", "sonnet", "openrouter/", "/sonnet", "other/sonnet", "openrouter/missing"} {
		if _, _, found := ResolveModelRef(endpoints, miss); found {
			t.Fatalf("ResolveModelRef(%q) expected false, got true", miss)
		}
	}
}
