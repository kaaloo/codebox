package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func boolPtr(b bool) *bool { return &b }

func TestPromptPluginFieldsLineModeAllKindsValidationAndSecretSeparation(t *testing.T) {
	t.Parallel()

	meta := plugins.PluginMeta{
		ID:          "demo",
		DisplayName: "Plugin Démo",
		TrustNotice: "Ce plugin envoie des requêtes vers un service externe.",
	}
	fields := []plugins.FieldSpec{
		{
			Key:      "name",
			Label:    "Nom",
			Kind:     plugins.FieldString,
			Required: true,
		},
		{
			Key:      "baseURL",
			Label:    "URL",
			Kind:     plugins.FieldURL,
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
			Kind:    plugins.FieldInt,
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
			Kind:     plugins.FieldBool,
			Advanced: true,
			Default:  false,
		},
		{
			Key:   "endpoint",
			Label: "Serveur détecté",
			Kind:  plugins.FieldSelect,
			Discover: func(context.Context) ([]plugins.FieldOption, error) {
				return []plugins.FieldOption{
					{Value: "http://localhost:11434/v1", Label: "Ollama", Description: "port 11434"},
				}, nil
			},
		},
		{
			Key:      "apiKey",
			Label:    "Clé API",
			Kind:     plugins.FieldSecret,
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

	fields := []plugins.FieldSpec{
		{
			Key:      "enabled",
			Label:    "Activer",
			Kind:     plugins.FieldBool,
			Advanced: true,
			Default:  false,
		},
		{
			Key:   "localURL",
			Label: "URL locale",
			Kind:  plugins.FieldSelect,
			Discover: func(context.Context) ([]plugins.FieldOption, error) {
				return nil, errors.New("aucun port joignable")
			},
			Required: true,
		},
	}

	var outBuf, errBuf bytes.Buffer
	res, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "p", DisplayName: "P"}, fields, FieldPromptOptions{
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
	if !strings.Contains(errBuf.String(), "automatic detection unavailable") {
		t.Fatalf("expected discovery warning on stderr, got:\n%s", errBuf.String())
	}
	if !initialFieldBool("yes") || !initialFieldBool("Y") || !initialFieldBool("oui") || !initialFieldBool("O") {
		t.Fatal("initialFieldBool must accept both English (y/yes) and French (o/oui) values")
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

	meta := plugins.PluginMeta{
		ID:          "demo-huh",
		DisplayName: "Démo Huh",
		TrustNotice: "Notice de confiance",
	}
	fields := []plugins.FieldSpec{
		{Key: "name", Label: "Nom", Kind: plugins.FieldString, Default: "Alpha"},
		{Key: "cpus", Label: "CPU", Kind: plugins.FieldInt, Default: 4},
		{Key: "flag", Label: "Option", Kind: plugins.FieldBool, Default: true},
		{
			Key:     "mode",
			Label:   "Mode",
			Kind:    plugins.FieldSelect,
			Default: "b",
			Options: []plugins.FieldOption{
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

	reg, err := newPluginRegistry(plugins.WithGOOS("linux"))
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
	agentOpts := AgentPickerOptions(reg, msbRT, plugins.IsolationBackend)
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
	if foundPi && !strings.Contains(outBuf.String(), "Hidden options") {
		t.Fatalf("expected masked incompatibility notice for Pi, got:\n%s", outBuf.String())
	}

	// On a runtime without host loopback support, local provider must be marked incompatible.
	noLoopbackRT := syntheticWizardRuntime{
		id:                   "other-rt",
		displayName:          "Other Runtime",
		platforms:            []string{"darwin", "linux", "windows"},
		workspaceMode:        plugins.WorkspaceSealed,
		secretTransport:      plugins.SecretTransportProxy,
		supportsHostLoopback: false,
		installed:            true,
	}
	noLoopbackOpts := ProviderPickerOptions(reg, noLoopbackRT, ocAg)
	for _, opt := range noLoopbackOpts {
		if opt.Meta.ID == "local" && (opt.Compatible || !strings.Contains(opt.Reason, "loopback")) {
			t.Errorf("local provider must be marked incompatible with non-loopback runtime mentioning loopback, got compatible=%v reason=%q", opt.Compatible, opt.Reason)
		}
		if opt.Meta.ID == "openai-compatible" && !opt.Compatible {
			t.Errorf("openai-compatible should be compatible with non-loopback runtime, got reason=%q", opt.Reason)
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

func TestSequentialLineModePromptsPreserveSharedInput(t *testing.T) {
	t.Parallel()

	fields := []plugins.FieldSpec{
		{Key: "val", Label: "Valeur", Kind: plugins.FieldString, Required: true},
	}
	pickerOpts := []PluginPickerOption{
		{Meta: plugins.PluginMeta{ID: "a", DisplayName: "Plugin A"}, Compatible: true},
		{Meta: plugins.PluginMeta{ID: "b", DisplayName: "Plugin B"}, Compatible: true},
	}

	// Case 1: unbuffered shared io.Reader across two PromptPluginFields calls
	// followed by MultiSelectPluginOptions must not lose lines to read-ahead.
	sharedIn := strings.NewReader("first\nsecond\n1,2\n")
	var outBuf, errBuf bytes.Buffer
	opts := FieldPromptOptions{
		UseHuh: boolPtr(false),
		In:     sharedIn,
		Out:    &outBuf,
		Err:    &errBuf,
	}

	res1, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "p1", DisplayName: "P1"}, fields, opts)
	if err != nil {
		t.Fatalf("first PromptPluginFields: %v", err)
	}
	if res1.Config["val"] != "first" {
		t.Fatalf("first PromptPluginFields val = %v, want first", res1.Config["val"])
	}

	res2, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "p2", DisplayName: "P2"}, fields, opts)
	if err != nil {
		t.Fatalf("second PromptPluginFields: %v", err)
	}
	if res2.Config["val"] != "second" {
		t.Fatalf("second PromptPluginFields val = %v, want second", res2.Config["val"])
	}

	picked, err := MultiSelectPluginOptions("Choix", "", pickerOpts, nil, opts)
	if err != nil {
		t.Fatalf("MultiSelectPluginOptions: %v", err)
	}
	if !reflect.DeepEqual(picked, []string{"a", "b"}) {
		t.Fatalf("MultiSelectPluginOptions = %v, want [a b]", picked)
	}

	// Case 2: explicit shared *bufio.Reader via FieldPromptOptions.Reader across
	// consecutive PromptPluginFields and SelectPluginOption calls.
	sharedBuf := bufio.NewReader(strings.NewReader("alpha\nbeta\n2\n"))
	bufOpts := FieldPromptOptions{
		UseHuh:   boolPtr(false),
		Reader:   sharedBuf,
		Out:      &outBuf,
		Err:      &errBuf,
		Existing: map[string]any{"plugin": "a"},
	}

	res3, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "p3", DisplayName: "P3"}, fields, bufOpts)
	if err != nil {
		t.Fatalf("first buffered PromptPluginFields: %v", err)
	}
	if res3.Config["val"] != "alpha" {
		t.Fatalf("first buffered val = %v, want alpha", res3.Config["val"])
	}

	res4, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "p4", DisplayName: "P4"}, fields, bufOpts)
	if err != nil {
		t.Fatalf("second buffered PromptPluginFields: %v", err)
	}
	if res4.Config["val"] != "beta" {
		t.Fatalf("second buffered val = %v, want beta", res4.Config["val"])
	}

	selected, err := SelectPluginOption("Sélection", "", pickerOpts, "a", bufOpts)
	if err != nil {
		t.Fatalf("SelectPluginOption: %v", err)
	}
	if selected != "b" {
		t.Fatalf("SelectPluginOption = %q, want b", selected)
	}
}

func TestFieldSelectPreservesExistingValueAbsentFromDiscoveryLineMode(t *testing.T) {
	t.Parallel()

	fields := []plugins.FieldSpec{
		{
			Key:      "baseURL",
			Label:    "Serveur local",
			Kind:     plugins.FieldSelect,
			Required: true,
			Validate: func(v any) error {
				s, _ := v.(string)
				if !strings.HasPrefix(s, "http://") {
					return errors.New("HTTP requis")
				}
				return nil
			},
			Discover: func(context.Context) ([]plugins.FieldOption, error) {
				return []plugins.FieldOption{
					{Value: "http://localhost:11434/v1", Label: "Ollama", Description: "port 11434"},
				}, nil
			},
		},
	}

	// Blank Enter must preserve existing custom port 9999 rather than replacing it with discovered Ollama.
	var outBuf, errBuf bytes.Buffer
	res, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "local", DisplayName: "Local"}, fields, FieldPromptOptions{
		UseHuh:   boolPtr(false),
		Existing: map[string]any{"baseURL": "http://localhost:9999/v1"},
		In:       strings.NewReader("\n"),
		Out:      &outBuf,
		Err:      &errBuf,
	})
	if err != nil {
		t.Fatalf("PromptPluginFields(blank): %v", err)
	}
	if res.Config["baseURL"] != "http://localhost:9999/v1" {
		t.Fatalf("baseURL = %v, want http://localhost:9999/v1", res.Config["baseURL"])
	}
	if !strings.Contains(outBuf.String(), "current value") {
		t.Fatalf("expected current-value label in output, got:\n%s", outBuf.String())
	}

	// Selecting option 2 must still allow switching to the discovered Ollama endpoint.
	outBuf.Reset()
	errBuf.Reset()
	resSwitch, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "local", DisplayName: "Local"}, fields, FieldPromptOptions{
		UseHuh:   boolPtr(false),
		Existing: map[string]any{"baseURL": "http://localhost:9999/v1"},
		In:       strings.NewReader("2\n"),
		Out:      &outBuf,
		Err:      &errBuf,
	})
	if err != nil {
		t.Fatalf("PromptPluginFields(switch): %v", err)
	}
	if resSwitch.Config["baseURL"] != "http://localhost:11434/v1" {
		t.Fatalf("baseURL after selecting 2 = %v, want http://localhost:11434/v1", resSwitch.Config["baseURL"])
	}

	// An invalid existing value must not be prepended; accepting default falls back to discovered option.
	outBuf.Reset()
	errBuf.Reset()
	resInvalid, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "local", DisplayName: "Local"}, fields, FieldPromptOptions{
		UseHuh:   boolPtr(false),
		Existing: map[string]any{"baseURL": "not-a-valid-url"},
		In:       strings.NewReader("\n"),
		Out:      &outBuf,
		Err:      &errBuf,
	})
	if err != nil {
		t.Fatalf("PromptPluginFields(invalid existing): %v", err)
	}
	if resInvalid.Config["baseURL"] != "http://localhost:11434/v1" {
		t.Fatalf("baseURL with invalid existing = %v, want http://localhost:11434/v1", resInvalid.Config["baseURL"])
	}
}

func TestFieldSelectPreservesExistingValueAbsentFromDiscoveryHuhMode(t *testing.T) {
	// Not parallel: stubs package-level huhRun seam.
	origRun := huhRun
	t.Cleanup(func() { huhRun = origRun })
	huhRun = func(*huh.Form) error { return nil }

	fields := []plugins.FieldSpec{
		{
			Key:      "baseURL",
			Label:    "Serveur local",
			Kind:     plugins.FieldSelect,
			Required: true,
			Discover: func(context.Context) ([]plugins.FieldOption, error) {
				return []plugins.FieldOption{
					{Value: "http://localhost:11434/v1", Label: "Ollama", Description: "port 11434"},
				}, nil
			},
		},
	}

	res, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "local", DisplayName: "Local"}, fields, FieldPromptOptions{
		UseHuh:   boolPtr(true),
		Existing: map[string]any{"baseURL": "http://localhost:9999/v1"},
	})
	if err != nil {
		t.Fatalf("PromptPluginFields(huh): %v", err)
	}
	if res.Config["baseURL"] != "http://localhost:9999/v1" {
		t.Fatalf("baseURL = %v, want http://localhost:9999/v1", res.Config["baseURL"])
	}
}
