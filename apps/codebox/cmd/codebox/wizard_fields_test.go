package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

func boolPtr(b bool) *bool { return &b }

func TestPromptPluginFieldsLineModeAllKindsValidationAndSecretSeparation(t *testing.T) {
	t.Parallel()

	meta := plugin.PluginMeta{
		ID:          "demo",
		DisplayName: "Plugin Démo",
		TrustNotice: "Ce plugin envoie des requêtes vers un service externe.",
	}
	fields := []plugin.FieldSpec{
		{
			Key:      "name",
			Label:    "Nom",
			Kind:     plugin.FieldString,
			Required: true,
		},
		{
			Key:      "baseURL",
			Label:    "URL",
			Kind:     plugin.FieldURL,
			Required: true,
			Validate: func(v any) error {
				s, _ := v.(string)
				if !strings.HasPrefix(s, "https://") {
					return errors.New("HTTPS requis")
				}
				return nil
			},
		},
		{
			Key:     "cpus",
			Label:   "CPU",
			Kind:    plugin.FieldInt,
			Default: 2,
			Validate: func(v any) error {
				n, _ := v.(int)
				if n < 1 || n > 8 {
					return errors.New("entre 1 et 8")
				}
				return nil
			},
		},
		{
			Key:      "advancedFlag",
			Label:    "Mode avancé",
			Kind:     plugin.FieldBool,
			Advanced: true,
			Default:  false,
		},
		{
			Key:   "endpoint",
			Label: "Serveur détecté",
			Kind:  plugin.FieldSelect,
			Discover: func(context.Context) ([]plugin.FieldOption, error) {
				return []plugin.FieldOption{
					{Value: "http://localhost:11434/v1", Label: "Ollama", Description: "port 11434"},
				}, nil
			},
		},
		{
			Key:      "apiKey",
			Label:    "Clé API",
			Kind:     plugin.FieldSecret,
			Required: true,
		},
	}

	// Simulate user input:
	// - name: empty first (triggers Required retry), then "Mon API"
	// - baseURL: "http://bad" (triggers Validate retry), then "https://api.example.com/v1"
	// - cpus: "abc" (int error), "99" (Validate error), then "4"
	// - advancedFlag: skipped when IncludeAdvanced=false
	// - endpoint: "2" (choose manual entry) then "http://localhost:8080/v1"
	// - apiKey: read via ReadSecretLine ("sk-secret-never-in-json")
	input := strings.Join([]string{
		"",
		"Mon API",
		"http://bad",
		"https://api.example.com/v1",
		"abc",
		"99",
		"4",
		"2",
		"http://localhost:8080/v1",
	}, "\n") + "\n"

	var outBuf, errBuf bytes.Buffer
	res, err := PromptPluginFields(context.Background(), meta, fields, FieldPromptOptions{
		IncludeAdvanced: false,
		UseHuh:          boolPtr(false),
		In:              strings.NewReader(input),
		Out:             &outBuf,
		Err:             &errBuf,
		ReadSecretLine: func(label string) (string, error) {
			if label != "Clé API" {
				t.Errorf("ReadSecretLine label = %q, want Clé API", label)
			}
			return "sk-secret-never-in-json", nil
		},
	})
	if err != nil {
		t.Fatalf("PromptPluginFields: %v\nstderr:\n%s", err, errBuf.String())
	}

	if !strings.Contains(errBuf.String(), meta.TrustNotice) {
		t.Fatalf("expected TrustNotice on stderr, got:\n%s", errBuf.String())
	}
	if res.Config["name"] != "Mon API" {
		t.Errorf("Config[name] = %v, want Mon API", res.Config["name"])
	}
	if res.Config["baseURL"] != "https://api.example.com/v1" {
		t.Errorf("Config[baseURL] = %v, want https://api.example.com/v1", res.Config["baseURL"])
	}
	if res.Config["cpus"] != 4 {
		t.Errorf("Config[cpus] = %v, want 4", res.Config["cpus"])
	}
	if _, hasAdv := res.Config["advancedFlag"]; hasAdv {
		t.Errorf("advanced field must be skipped when IncludeAdvanced=false: %+v", res.Config)
	}
	if res.Config["endpoint"] != "http://localhost:8080/v1" {
		t.Errorf("Config[endpoint] = %v, want manual entry http://localhost:8080/v1", res.Config["endpoint"])
	}
	if res.Secrets["apiKey"] != "sk-secret-never-in-json" {
		t.Errorf("Secrets[apiKey] = %q, want sk-secret-never-in-json", res.Secrets["apiKey"])
	}
	if _, leaked := res.Config["apiKey"]; leaked {
		t.Fatalf("FieldSecret leaked into Config map: %+v", res.Config)
	}

	rawJSON, err := res.ConfigJSON()
	if err != nil {
		t.Fatalf("ConfigJSON: %v", err)
	}
	if strings.Contains(string(rawJSON), "sk-secret-never-in-json") || strings.Contains(string(rawJSON), "apiKey") {
		t.Fatalf("secret leaked into serialized ConfigJSON: %s", string(rawJSON))
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal ConfigJSON: %v", err)
	}
	if decoded["cpus"] != float64(4) {
		t.Fatalf("ConfigJSON cpus = %v, want 4", decoded["cpus"])
	}
}

func TestPromptPluginFieldsAdvancedBoolAndDiscoverErrorFallback(t *testing.T) {
	t.Parallel()

	fields := []plugin.FieldSpec{
		{
			Key:      "enabled",
			Label:    "Activer",
			Kind:     plugin.FieldBool,
			Advanced: true,
			Default:  false,
		},
		{
			Key:   "localURL",
			Label: "URL locale",
			Kind:  plugin.FieldSelect,
			Discover: func(context.Context) ([]plugin.FieldOption, error) {
				return nil, errors.New("aucun port joignable")
			},
			Required: true,
		},
	}

	var outBuf, errBuf bytes.Buffer
	res, err := PromptPluginFields(context.Background(), plugin.PluginMeta{ID: "p", DisplayName: "P"}, fields, FieldPromptOptions{
		IncludeAdvanced: true,
		UseHuh:          boolPtr(false),
		In:              strings.NewReader("o\nhttp://localhost:11434/v1\n"),
		Out:             &outBuf,
		Err:             &errBuf,
	})
	if err != nil {
		t.Fatalf("PromptPluginFields: %v", err)
	}
	if res.Config["enabled"] != true {
		t.Fatalf("enabled = %v, want true", res.Config["enabled"])
	}
	if res.Config["localURL"] != "http://localhost:11434/v1" {
		t.Fatalf("localURL = %v, want http://localhost:11434/v1", res.Config["localURL"])
	}
	if !strings.Contains(errBuf.String(), "détection automatique indisponible") {
		t.Fatalf("expected discovery warning on stderr, got:\n%s", errBuf.String())
	}
}

func TestPromptPluginFieldsHuhModeCapturesFormsAndPropagatesAbort(t *testing.T) {
	// Not parallel: stubs package-level huhRun seam.
	origRun := huhRun
	t.Cleanup(func() { huhRun = origRun })

	var forms []*huh.Form
	huhRun = func(form *huh.Form) error {
		forms = append(forms, form)
		return nil
	}

	meta := plugin.PluginMeta{
		ID:          "demo-huh",
		DisplayName: "Démo Huh",
		TrustNotice: "Notice de confiance",
	}
	fields := []plugin.FieldSpec{
		{Key: "name", Label: "Nom", Kind: plugin.FieldString, Default: "Alpha"},
		{Key: "cpus", Label: "CPU", Kind: plugin.FieldInt, Default: 4},
		{Key: "flag", Label: "Option", Kind: plugin.FieldBool, Default: true},
		{
			Key:     "mode",
			Label:   "Mode",
			Kind:    plugin.FieldSelect,
			Default: "b",
			Options: []plugin.FieldOption{
				{Value: "a", Label: "Option A"},
				{Value: "b", Label: "Option B"},
			},
		},
	}

	res, err := PromptPluginFields(context.Background(), meta, fields, FieldPromptOptions{
		UseHuh: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("PromptPluginFields(huh): %v", err)
	}
	// 1 TrustNotice note form + 4 field forms.
	if len(forms) != 5 {
		t.Fatalf("expected 5 Huh forms (1 trust notice + 4 fields), got %d", len(forms))
	}
	if res.Config["name"] != "Alpha" || res.Config["cpus"] != 4 || res.Config["flag"] != true || res.Config["mode"] != "b" {
		t.Fatalf("unexpected defaults preserved through Huh stub: %+v", res.Config)
	}

	// Abort propagation (Ctrl+C).
	huhRun = func(*huh.Form) error { return huh.ErrUserAborted }
	if _, err := PromptPluginFields(context.Background(), meta, fields, FieldPromptOptions{UseHuh: boolPtr(true)}); !errors.Is(err, huh.ErrUserAborted) {
		t.Fatalf("expected huh.ErrUserAborted, got %v", err)
	}
}

func TestCompatibilityAwarePluginPickersFilterAndExplainIncompatibilities(t *testing.T) {
	t.Parallel()

	reg, err := newPluginRegistry(plugin.WithGOOS("linux"))
	if err != nil {
		t.Fatalf("newPluginRegistry(linux): %v", err)
	}

	msbRT, err := reg.Runtime("microsandbox")
	if err != nil {
		t.Skipf("microsandbox runtime not compiled in: %v", err)
	}
	ocAg, err := reg.Agent("opencode")
	if err != nil {
		t.Skipf("opencode agent not compiled in: %v", err)
	}

	// In backend isolation, Pi (which requires full isolation) must be marked incompatible!
	agentOpts := AgentPickerOptions(reg, msbRT, plugin.IsolationBackend)
	foundOC, foundPi := false, false
	for _, opt := range agentOpts {
		switch opt.Meta.ID {
		case "opencode":
			foundOC = true
			if !opt.Compatible {
				t.Errorf("opencode should be compatible with microsandbox/backend, got reason=%q", opt.Reason)
			}
		case "pi":
			foundPi = true
			if opt.Compatible || !strings.Contains(opt.Reason, "full") {
				t.Errorf("pi must be incompatible with backend isolation mentioning full, got compatible=%v reason=%q", opt.Compatible, opt.Reason)
			}
		}
	}
	if !foundOC {
		t.Fatal("expected opencode in AgentPickerOptions")
	}

	// SelectPluginOption in line mode must hide Pi and explain why in output while selecting opencode cleanly.
	var outBuf, errBuf bytes.Buffer
	chosenAgent, err := SelectPluginOption("Agent", "Choisissez un agent", agentOpts, "", FieldPromptOptions{
		UseHuh: boolPtr(false),
		In:     strings.NewReader("1\n"),
		Out:    &outBuf,
		Err:    &errBuf,
	})
	if err != nil {
		t.Fatalf("SelectPluginOption: %v", err)
	}
	if chosenAgent != "opencode" {
		t.Fatalf("chosenAgent = %q, want opencode", chosenAgent)
	}
	if foundPi && !strings.Contains(outBuf.String(), "Options masquées") {
		t.Fatalf("expected masked incompatibility notice for Pi, got:\n%s", outBuf.String())
	}

	// On agent-vm (no host loopback support), local provider must be marked incompatible!
	if avmRT, avmErr := reg.Runtime("agent-vm"); avmErr == nil {
		provOpts := ProviderPickerOptions(reg, avmRT, ocAg)
		for _, opt := range provOpts {
			if opt.Meta.ID == "local" && (opt.Compatible || !strings.Contains(opt.Reason, "loopback")) {
				t.Errorf("local provider must be marked incompatible with agent-vm mentioning loopback, got compatible=%v reason=%q", opt.Compatible, opt.Reason)
			}
			if opt.Meta.ID == "openai-compatible" && !opt.Compatible {
				t.Errorf("openai-compatible should be compatible with agent-vm, got reason=%q", opt.Reason)
			}
		}
	}

	// MultiSelectPluginOptions parses comma-separated indices/IDs from compiled-in compatible providers.
	provOpts := ProviderPickerOptions(reg, msbRT, ocAg)
	var compatIDs []string
	for _, opt := range provOpts {
		if opt.Compatible {
			compatIDs = append(compatIDs, opt.Meta.ID)
		}
	}
	if len(compatIDs) >= 2 {
		var multiOut, multiErr bytes.Buffer
		picked, err := MultiSelectPluginOptions("Fournisseurs", "", provOpts, []string{compatIDs[0]}, FieldPromptOptions{
			UseHuh: boolPtr(false),
			In:     strings.NewReader("1," + compatIDs[1] + "\n"),
			Out:    &multiOut,
			Err:    &multiErr,
		})
		if err != nil {
			t.Fatalf("MultiSelectPluginOptions: %v", err)
		}
		want := []string{compatIDs[0], compatIDs[1]}
		if !reflect.DeepEqual(picked, want) {
			t.Fatalf("MultiSelectPluginOptions = %v, want %v", picked, want)
		}
	}
}
