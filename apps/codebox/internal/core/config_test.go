package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/plugins"
)

type cfgFakeRuntime struct {
	meta   plugins.PluginMeta
	caps   plugins.RuntimeCapabilities
	fields []plugins.FieldSpec
}

func (f cfgFakeRuntime) Meta() plugins.PluginMeta                      { return f.meta }
func (f cfgFakeRuntime) Capabilities() plugins.RuntimeCapabilities     { return f.caps }
func (f cfgFakeRuntime) ConfigFields() []plugins.FieldSpec             { return f.fields }
func (f cfgFakeRuntime) CheckInstalled(context.Context) (bool, string) { return true, "" }
func (f cfgFakeRuntime) GuestLoopbackURL(int) (string, error)          { return "", errors.New("unsupported") }
func (f cfgFakeRuntime) Open(plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	return nil, errors.New("not implemented")
}
func (f cfgFakeRuntime) RunningInstances(context.Context) ([]string, error) { return nil, nil }
func (f cfgFakeRuntime) StopInstance(context.Context, string) error         { return nil }
func (f cfgFakeRuntime) RevokeCredential(context.Context, plugins.RevokeRequest) (plugins.RevokeResult, error) {
	return plugins.RevokeResult{}, nil
}

type cfgFakeAgent struct {
	meta   plugins.PluginMeta
	caps   plugins.AgentCapabilities
	fields []plugins.FieldSpec
}

func (f cfgFakeAgent) Meta() plugins.PluginMeta                         { return f.meta }
func (f cfgFakeAgent) Capabilities() plugins.AgentCapabilities          { return f.caps }
func (f cfgFakeAgent) ConfigFields() []plugins.FieldSpec                { return f.fields }
func (f cfgFakeAgent) ValidateSelection(plugins.AgentRenderInput) error { return nil }
func (f cfgFakeAgent) DefaultModel([]plugins.InferenceEndpoint) string  { return "" }
func (f cfgFakeAgent) BuildGuestSpec(plugins.AgentRenderInput) (plugins.AgentGuestSpec, error) {
	return plugins.AgentGuestSpec{}, nil
}
func (f cfgFakeAgent) DiscoverTrustInputs(string) ([]plugins.TrustInput, error) { return nil, nil }
func (f cfgFakeAgent) LaunchInteractive(context.Context, plugins.GuestSession, plugins.AgentRenderInput) error {
	return nil
}
func (f cfgFakeAgent) ACPCommand(plugins.AgentRenderInput) (string, []string, error) {
	return "", nil, errors.New("unsupported")
}

type cfgFakeProvider struct {
	meta plugins.PluginMeta
	caps plugins.ProviderCapabilities
}

func (f cfgFakeProvider) Meta() plugins.PluginMeta                   { return f.meta }
func (f cfgFakeProvider) Capabilities() plugins.ProviderCapabilities { return f.caps }
func (f cfgFakeProvider) ConfigFields() []plugins.FieldSpec          { return nil }
func (f cfgFakeProvider) Resolve(cfg plugins.ProviderInstanceConfig) (plugins.InferenceEndpoint, error) {
	id := cfg.ID
	if id == "" {
		id = cfg.Kind
	}
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = "https://api.example.com/v1"
	}
	host := "api.example.com"
	if strings.Contains(baseURL, "openrouter.ai") {
		host = "openrouter.ai"
	}
	return plugins.InferenceEndpoint{
		InstanceID:     id,
		Kind:           cfg.Kind,
		DisplayName:    cfg.Name,
		Protocol:       plugins.ProtocolOpenAICompletions,
		HostBaseURL:    baseURL,
		GuestBaseURL:   baseURL,
		AllowHosts:     []string{host},
		GuestAPIKeyEnv: "TEST_API_KEY",
		RequiresKey:    f.caps.RequiresAPIKey,
		CredentialRef:  cfg.CredentialRef,
	}, nil
}
func (f cfgFakeProvider) VerifyCredential(context.Context, plugins.InferenceEndpoint, string, *http.Client) error {
	return nil
}
func (f cfgFakeProvider) ListModels(context.Context, plugins.InferenceEndpoint, string, plugins.CatalogCache, *http.Client) ([]plugins.ModelSpec, error) {
	return nil, nil
}

type cfgFakeStore struct {
	meta     plugins.PluginMeta
	priority int
	fields   []plugins.FieldSpec
}

func (f cfgFakeStore) Meta() plugins.PluginMeta { return f.meta }
func (f cfgFakeStore) Capabilities() plugins.CredentialStoreCapabilities {
	return plugins.CredentialStoreCapabilities{}
}
func (f cfgFakeStore) Priority() int                     { return f.priority }
func (f cfgFakeStore) ConfigFields() []plugins.FieldSpec { return f.fields }
func (f cfgFakeStore) Open(json.RawMessage) (plugins.CredentialStore, error) {
	return nil, errors.New("not implemented")
}

type cfgFakeSecretSource struct {
	meta   plugins.PluginMeta
	fields []plugins.FieldSpec
}

func (f cfgFakeSecretSource) Meta() plugins.PluginMeta { return f.meta }
func (f cfgFakeSecretSource) Capabilities() plugins.ProjectSecretSourceCapabilities {
	return plugins.ProjectSecretSourceCapabilities{}
}
func (f cfgFakeSecretSource) ConfigFields() []plugins.FieldSpec { return f.fields }
func (f cfgFakeSecretSource) Open(context.Context, json.RawMessage, plugins.CredentialStore, *http.Client) (plugins.ProjectSecretValueSource, error) {
	return nil, errors.New("not implemented")
}

func newTestConfigRegistry(t *testing.T, goos string) *plugins.Registry {
	t.Helper()
	reg := plugins.NewRegistry(
		plugins.WithGOOS(goos),
		plugins.WithDefaults(plugins.BuildDefaults{
			Runtime:      "rt-alpha",
			Agent:        "ag-one",
			Provider:     "prov-oai",
			SecretSource: "src-local",
		}),
	)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("register plugin: %v", err)
		}
	}
	must(reg.RegisterRuntime(cfgFakeRuntime{
		meta: plugins.PluginMeta{ID: "rt-alpha", DisplayName: "Alpha Runtime"},
		caps: plugins.RuntimeCapabilities{
			WorkspaceMode:        plugins.WorkspaceSealed,
			SecretTransport:      plugins.SecretTransportProxy,
			SupportsEgressPolicy: true,
		},
		fields: []plugins.FieldSpec{
			{
				Key:     "cpus",
				Label:   "CPU",
				Kind:    plugins.FieldInt,
				Default: 2,
				EnvVar:  "TEST_ALPHA_CPUS",
				Validate: func(v any) error {
					n, ok := v.(int)
					if !ok || n < 1 || n > 16 {
						return errors.New("cpus must be between 1 and 16")
					}
					return nil
				},
			},
			{
				Key:     "memoryMB",
				Label:   "Mémoire",
				Kind:    plugins.FieldInt,
				Default: 4096,
				EnvVar:  "TEST_ALPHA_MEM",
			},
			{
				Key:     "debugMode",
				Label:   "Mode diagnostic",
				Kind:    plugins.FieldBool,
				Default: false,
				EnvVar:  "TEST_ALPHA_DEBUG",
			},
			{
				Key:    "apiSecret",
				Label:  "Secret",
				Kind:   plugins.FieldSecret,
				EnvVar: "TEST_ALPHA_SECRET",
			},
		},
	}))
	must(reg.RegisterRuntime(cfgFakeRuntime{
		meta: plugins.PluginMeta{ID: "rt-beta", DisplayName: "Beta Runtime", Platforms: []string{"linux", "darwin"}},
		caps: plugins.RuntimeCapabilities{
			WorkspaceMode:   plugins.WorkspaceMounted,
			SecretTransport: plugins.SecretTransportProxy,
		},
		fields: []plugins.FieldSpec{
			{
				Key:     "template",
				Label:   "Template",
				Kind:    plugins.FieldString,
				Default: "base",
				EnvVar:  "TEST_BETA_TEMPLATE",
			},
		},
	}))
	must(reg.RegisterAgent(cfgFakeAgent{
		meta: plugins.PluginMeta{ID: "ag-one", DisplayName: "Agent One"},
		caps: plugins.AgentCapabilities{SupportedProtocols: []plugins.WireProtocol{plugins.ProtocolOpenAICompletions}},
		fields: []plugins.FieldSpec{
			{
				Key:     "theme",
				Label:   "Thème",
				Kind:    plugins.FieldSelect,
				Default: "dark",
				Options: []plugins.FieldOption{
					{Value: "dark", Label: "Sombre"},
					{Value: "light", Label: "Clair"},
				},
			},
		},
	}))
	must(reg.RegisterAgent(cfgFakeAgent{
		meta: plugins.PluginMeta{ID: "ag-two", DisplayName: "Agent Two"},
		caps: plugins.AgentCapabilities{SupportedProtocols: []plugins.WireProtocol{plugins.ProtocolOpenAICompletions}, RequiresFullIsolation: true},
	}))
	must(reg.RegisterProvider(cfgFakeProvider{
		meta: plugins.PluginMeta{ID: "prov-oai", DisplayName: "OpenAI Compatible"},
		caps: plugins.ProviderCapabilities{MultiInstance: true, RequiresAPIKey: true},
	}))
	must(reg.RegisterProvider(cfgFakeProvider{
		meta: plugins.PluginMeta{ID: "prov-fixed", DisplayName: "Fixed API"},
		caps: plugins.ProviderCapabilities{FixedEndpoint: true, RequiresAPIKey: true},
	}))
	must(reg.RegisterCredentialStore(cfgFakeStore{
		meta:     plugins.PluginMeta{ID: "store-file", DisplayName: "Fichier"},
		priority: 10,
		fields: []plugins.FieldSpec{
			{Key: "path", Label: "Chemin", Kind: plugins.FieldString, Advanced: true},
		},
	}))
	must(reg.RegisterCredentialStore(cfgFakeStore{
		meta:     plugins.PluginMeta{ID: "store-native", DisplayName: "Natif", Platforms: []string{"linux"}},
		priority: 100,
	}))
	must(reg.RegisterSecretSource(cfgFakeSecretSource{
		meta: plugins.PluginMeta{ID: "src-local", DisplayName: "Local"},
	}))
	must(reg.RegisterSecretSource(cfgFakeSecretSource{
		meta: plugins.PluginMeta{ID: "src-gw", DisplayName: "Passerelle"},
		fields: []plugins.FieldSpec{
			{Key: "projectId", Label: "Projet", Kind: plugins.FieldString, Required: true},
			{Key: "serverUrl", Label: "Serveur", Kind: plugins.FieldURL, EnvVar: "TEST_GW_URL"},
		},
	}))
	if err := reg.Validate(); err != nil {
		t.Fatalf("reg.Validate: %v", err)
	}
	return reg
}

func TestUserSettingsV3RoundTripAndCleanBreakRejections(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")

	// Missing file returns default empty v3 settings.
	empty, err := core.ReadUserSettings(path)
	if err != nil {
		t.Fatalf("ReadUserSettings(missing): %v", err)
	}
	if empty.SchemaVersion != core.UserSettingsSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", empty.SchemaVersion, core.UserSettingsSchemaVersion)
	}

	want := core.UserSettings{
		SchemaVersion:   core.UserSettingsSchemaVersion,
		CredentialStore: &core.PluginRef{ID: "store-native"},
		Defaults: core.UserDefaults{
			Runtime:   &core.PluginRef{ID: "rt-alpha", Config: json.RawMessage(`{"cpus":4}`)},
			Agent:     &core.PluginRef{ID: "ag-one", Config: json.RawMessage(`{"theme":"light"}`)},
			Isolation: plugins.IsolationFull,
			Model:     "prov-oai/model-1",
		},
		Providers: []plugins.ProviderInstanceConfig{
			{
				ID:            "prov-oai",
				Kind:          "prov-oai",
				Name:          "API",
				BaseURL:       "https://api.example.com/v1",
				CredentialRef: "prov-oai:api.example.com",
			},
			{
				ID:            "openrouter",
				Kind:          "prov-oai",
				Name:          "OpenRouter",
				BaseURL:       "https://openrouter.ai/api/v1",
				CredentialRef: "prov-oai:openrouter.ai",
			},
		},
		Models: []string{"prov-oai/model-1", "openrouter/claude-sonnet"},
		Git:    core.GitIdentity{Name: "Alice", Email: "alice@example.org"},
		Stats:  core.StatsSettings{Enabled: false, ConsentAsked: true},
	}
	if err := core.WriteUserSettings(path, want); err != nil {
		t.Fatalf("WriteUserSettings: %v", err)
	}
	got, err := core.ReadUserSettings(path)
	if err != nil {
		t.Fatalf("ReadUserSettings(roundtrip): %v", err)
	}
	if got.Defaults.Runtime == nil || got.Defaults.Runtime.ID != "rt-alpha" || len(got.Providers) != 2 || got.Git.Email != "alice@example.org" {
		t.Fatalf("unexpected round-trip settings: %+v", got)
	}

	// Clean-break rejections: legacy v1/v2, future v4, unknown legacy top-level fields, and nested secrets.
	badCases := []struct {
		name    string
		payload string
		wantErr string
	}{
		{"legacy-v1", `{"schemaVersion":1,"defaultRuntime":"microsandbox"}`, "no longer supported"},
		{"legacy-v2", `{"schemaVersion":2,"providers":[]}`, "no longer supported"},
		{"future-v4", `{"schemaVersion":4}`, "newer than supported"},
		{"missing-version", `{"git":{"name":"Alice"}}`, "missing or invalid schemaVersion"},
		{"unknown-legacy-field", `{"schemaVersion":3,"defaultRuntime":"microsandbox"}`, "defaultRuntime"},
		{"top-level-secret", `{"schemaVersion":3,"apiKey":"sk-leak"}`, "apiKey"},
		{"nested-secret-in-plugin-config", `{"schemaVersion":3,"defaults":{"runtime":{"id":"rt-alpha","config":{"token":"ghp-leak"}}}}`, "token"},
		{"nested-secret-in-provider-config", `{"schemaVersion":3,"providers":[{"id":"p1","kind":"prov-oai","config":{"password":"pw"}}]}`, "password"},
		{"secrets-block-in-user-settings", `{"schemaVersion":3,"secrets":{"source":"local"}}`, "secrets"},
		{"non-object-plugin-config", `{"schemaVersion":3,"defaults":{"runtime":{"id":"rt-alpha","config":[1,2]}}}`, "JSON object"},
		{"whitespace-plugin-id", `{"schemaVersion":3,"defaults":{"runtime":{"id":" rt-alpha "}}}`, "invalid plugin ID"},
		{"trailing-json", `{"schemaVersion":3}{"extra":1}`, "trailing JSON"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".json")
			if err := os.WriteFile(p, []byte(tc.payload), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := core.ReadUserSettings(p); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ReadUserSettings(%s) = %v, want error containing %q", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestProjectManifestV9RoundTripAndCleanBreakRejections(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := core.ProjectManifestPath(dir)

	if _, err := core.ReadProjectManifest(path); !os.IsNotExist(err) {
		t.Fatalf("ReadProjectManifest(missing) err = %v, want os.ErrNotExist", err)
	}

	want := core.ProjectManifest{
		SchemaVersion: core.ProjectManifestSchemaVersion,
		Runtime:       &core.PluginRef{ID: "rt-alpha", Config: json.RawMessage(`{"cpus":4,"memoryMB":8192,"networkMode":"registries"}`)},
		Agent:         &core.PluginRef{ID: "ag-one", Config: json.RawMessage(`{"theme":"dark"}`)},
		Isolation:     plugins.IsolationFull,
		Providers: []plugins.ProviderInstanceConfig{
			{
				ID:            "prov-oai",
				Kind:          "prov-oai",
				Name:          "API",
				BaseURL:       "https://api.example.com/v1",
				CredentialRef: "prov-oai:api.example.com",
			},
		},
		Model:  "prov-oai/model-1",
		Models: []string{"prov-oai/model-1"},
		MCP:    []string{"data-gouv"},
		Skills: []string{"official/anssi-guides"},
		Secrets: &core.ProjectSecretsConfig{
			Source: "src-gw",
			Config: json.RawMessage(`{"projectId":"550e8400-e29b-41d4-a716-446655440000"}`),
			Bindings: []core.ProjectSecretBindingHint{
				{Component: "backend/.env", Name: "DB_URL", Delivery: "guest"},
				{Component: "api/.env", Name: "STRIPE_KEY", Delivery: "proxy", GuestEnv: "STRIPE_API_KEY", Destinations: []string{"api.stripe.com"}},
			},
		},
	}
	if err := core.WriteProjectManifest(path, want); err != nil {
		t.Fatalf("WriteProjectManifest: %v", err)
	}
	got, err := core.ReadProjectManifest(path)
	if err != nil {
		t.Fatalf("ReadProjectManifest(roundtrip): %v", err)
	}
	if got.Runtime == nil || got.Runtime.ID != "rt-alpha" || got.Secrets == nil || got.Secrets.Source != "src-gw" || len(got.Secrets.Bindings) != 2 {
		t.Fatalf("unexpected round-trip manifest: %+v", got)
	}

	badCases := []struct {
		name    string
		payload string
		wantErr string
	}{
		{"legacy-v8", `{"schemaVersion":8,"runtime":"microsandbox","harness":"pi"}`, "no longer supported"},
		{"future-v10", `{"schemaVersion":10}`, "newer than supported"},
		{"unknown-legacy-harness", `{"schemaVersion":9,"harness":"pi"}`, "harness"},
		{"unknown-legacy-cpus", `{"schemaVersion":9,"cpus":4}`, "cpus"},
		{"secret-in-secrets-config", `{"schemaVersion":9,"secrets":{"source":"src-gw","config":{"token":"leak"}}}`, "token"},
		{"guest-binding-with-destinations", `{"schemaVersion":9,"secrets":{"source":"src-gw","bindings":[{"component":".env","name":"FOO","delivery":"guest","destinations":["example.com"]}]}}`, "destinations or guestEnv"},
		{"parent-traversal-component", `{"schemaVersion":9,"secrets":{"source":"src-gw","bindings":[{"component":"../.env","name":"FOO"}]}}`, "invalid dotenv component path"},
		{"duplicate-mcp", `{"schemaVersion":9,"mcp":["a","a"]}`, "duplicate"},
		{"bad-model-ref", `{"schemaVersion":9,"model":"no-slash"}`, "invalid model reference"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".json")
			if err := os.WriteFile(p, []byte(tc.payload), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := core.ReadProjectManifest(p); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ReadProjectManifest(%s) = %v, want error containing %q", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestConfigResolverPrecedencePluginScopedConfigAndEnvOverrides(t *testing.T) {
	t.Parallel()

	reg := newTestConfigRegistry(t, "linux")
	resolver, err := core.NewConfigResolver(reg)
	if err != nil {
		t.Fatalf("NewConfigResolver: %v", err)
	}

	user := &core.UserSettings{
		SchemaVersion:   core.UserSettingsSchemaVersion,
		CredentialStore: &core.PluginRef{ID: "store-file", Config: json.RawMessage(`{"path":"/tmp/creds.json"}`)},
		Defaults: core.UserDefaults{
			Runtime:   &core.PluginRef{ID: "rt-alpha", Config: json.RawMessage(`{"cpus":2,"memoryMB":4096,"networkMode":"strict"}`)},
			Agent:     &core.PluginRef{ID: "ag-one", Config: json.RawMessage(`{"theme":"dark"}`)},
			Isolation: plugins.IsolationBackend,
			Model:     "prov-oai/user-model",
		},
		Providers: []plugins.ProviderInstanceConfig{
			{ID: "prov-oai", Kind: "prov-oai", Name: "API", BaseURL: "https://api.example.com/v1", CredentialRef: "prov-oai:api.example.com"},
		},
		Models: []string{"prov-oai/user-model"},
		Git:    core.GitIdentity{Name: "Alice", Email: "alice@example.org"},
	}
	proj := &core.ProjectManifest{
		SchemaVersion: core.ProjectManifestSchemaVersion,
		Runtime:       &core.PluginRef{ID: "rt-alpha", Config: json.RawMessage(`{"cpus":6,"networkMode":"registries"}`)},
		Agent:         &core.PluginRef{ID: "ag-one", Config: json.RawMessage(`{"theme":"light"}`)},
		Isolation:     plugins.IsolationFull,
		Model:         "prov-oai/proj-model",
		Secrets: &core.ProjectSecretsConfig{
			Source: "src-gw",
			Config: json.RawMessage(`{"projectId":"550e8400-e29b-41d4-a716-446655440000"}`),
		},
	}

	envMap := map[string]string{
		"TEST_ALPHA_CPUS":   "8",
		"TEST_ALPHA_DEBUG":  "true",
		"TEST_ALPHA_SECRET": "must-never-appear-in-config-or-explain",
		"TEST_GW_URL":       "https://secrets.example.com",
	}
	lookup := func(k string) (string, bool) { v, ok := envMap[k]; return v, ok }

	res, err := resolver.Resolve(core.ResolveInput{
		Flags:   core.FlagOverrides{NetworkMode: "open"},
		Env:     lookup,
		User:    user,
		Project: proj,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	if res.Runtime.Ref.ID != "rt-alpha" || res.Runtime.Source != core.SourceProject {
		t.Fatalf("Runtime = (%q, %v), want (rt-alpha, project)", res.Runtime.Ref.ID, res.Runtime.Source)
	}
	// User memoryMB (4096) + Project networkMode + Env cpus (8) + Env debugMode (true) must merge cleanly,
	// while TEST_ALPHA_SECRET (FieldSecret) MUST NEVER enter Config JSON or Explain!
	var rtCfg map[string]any
	if err := json.Unmarshal(res.Runtime.Ref.Config, &rtCfg); err != nil {
		t.Fatalf("unmarshal runtime config: %v", err)
	}
	if rtCfg["cpus"] != float64(8) || rtCfg["memoryMB"] != float64(4096) || rtCfg["debugMode"] != true {
		t.Fatalf("unexpected merged runtime config: %+v", rtCfg)
	}
	if _, leaked := rtCfg["apiSecret"]; leaked {
		t.Fatal("FieldSecret leaked into runtime config JSON")
	}
	explainText := core.FormatExplain(res.Explain)
	if strings.Contains(explainText, "must-never-appear") || strings.Contains(explainText, "apiSecret") {
		t.Fatalf("secret leaked into Explain output:\n%s", explainText)
	}
	if res.NetworkMode != plugins.NetworkModeOpen || res.NetworkSource != core.SourceFlag {
		t.Fatalf("Network = (%q, %v), want (open, flag)", res.NetworkMode, res.NetworkSource)
	}
	if res.Isolation != plugins.IsolationFull || res.IsolationSource != core.SourceProject {
		t.Fatalf("Isolation = (%q, %v), want (full, project)", res.Isolation, res.IsolationSource)
	}
	if res.Model != "prov-oai/proj-model" || res.ModelSource != core.SourceProject {
		t.Fatalf("Model = (%q, %v), want (prov-oai/proj-model, project)", res.Model, res.ModelSource)
	}
	if res.CredentialStore.Ref.ID != "store-file" || res.CredentialStore.Source != core.SourceUser {
		t.Fatalf("CredentialStore = (%q, %v), want (store-file, user)", res.CredentialStore.Ref.ID, res.CredentialStore.Source)
	}
	if res.SecretSource.Ref.ID != "src-gw" || res.SecretSource.Source != core.SourceProject {
		t.Fatalf("SecretSource = (%q, %v), want (src-gw, project)", res.SecretSource.Ref.ID, res.SecretSource.Source)
	}
	var gwCfg map[string]any
	if err := json.Unmarshal(res.SecretSource.Ref.Config, &gwCfg); err != nil {
		t.Fatalf("unmarshal gw config: %v", err)
	}
	if gwCfg["serverUrl"] != "https://secrets.example.com" || gwCfg["projectId"] != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("unexpected merged secret source config: %+v", gwCfg)
	}

	// Switching --runtime to rt-beta MUST NOT leak rt-alpha's user/project config into rt-beta!
	switched, err := resolver.Resolve(core.ResolveInput{
		Flags:   core.FlagOverrides{Runtime: "rt-beta"},
		Env:     func(k string) (string, bool) { return "", false },
		User:    user,
		Project: proj,
	})
	if err != nil {
		t.Fatalf("Resolve(--runtime rt-beta): %v", err)
	}
	if switched.Runtime.Ref.ID != "rt-beta" || switched.Runtime.Source != core.SourceFlag {
		t.Fatalf("switched runtime = (%q, %v), want (rt-beta, flag)", switched.Runtime.Ref.ID, switched.Runtime.Source)
	}
	if len(switched.Runtime.Ref.Config) != 0 {
		t.Fatalf("switching runtime leaked prior runtime config into rt-beta: %s", string(switched.Runtime.Ref.Config))
	}
	// And networkMode from rt-alpha's config must not carry over either!
	if switched.NetworkMode != plugins.NetworkModeStrict || switched.NetworkSource != core.SourceDefault {
		t.Fatalf("switched network = (%q, %v), want (strict, default)", switched.NetworkMode, switched.NetworkSource)
	}
}

func TestConfigResolverFailsClosedOnUnknownPluginsBadFieldsAndWrongOS(t *testing.T) {
	t.Parallel()

	reg := newTestConfigRegistry(t, "windows")
	resolver, err := core.NewConfigResolver(reg)
	if err != nil {
		t.Fatalf("NewConfigResolver: %v", err)
	}

	// Default resolution on windows picks rt-alpha, ag-one, store-file (since store-native is linux-only!).
	def, err := resolver.Resolve(core.ResolveInput{Env: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatalf("Resolve(defaults on windows): %v", err)
	}
	if def.Runtime.Ref.ID != "rt-alpha" || def.Agent.Ref.ID != "ag-one" || def.CredentialStore.Ref.ID != "store-file" || def.SecretSource.Ref.ID != "src-local" {
		t.Fatalf("unexpected windows defaults: rt=%s ag=%s store=%s src=%s",
			def.Runtime.Ref.ID, def.Agent.Ref.ID, def.CredentialStore.Ref.ID, def.SecretSource.Ref.ID)
	}

	// Explicitly requesting linux/darwin-only rt-beta on windows fails closed listing available runtimes.
	if _, err := resolver.Resolve(core.ResolveInput{
		Flags: core.FlagOverrides{Runtime: "rt-beta"},
		Env:   func(string) (string, bool) { return "", false },
	}); err == nil || !strings.Contains(err.Error(), "rt-alpha") {
		t.Fatalf("expected OS-unsupported error listing rt-alpha, got %v", err)
	}

	// Unknown agent fails closed listing compiled-in agents.
	if _, err := resolver.Resolve(core.ResolveInput{
		Flags: core.FlagOverrides{Agent: "unknown-agent"},
		Env:   func(string) (string, bool) { return "", false },
	}); err == nil || !strings.Contains(err.Error(), "ag-one") {
		t.Fatalf("expected unknown agent error listing ag-one, got %v", err)
	}

	// Unknown provider kind in manifest fails closed.
	if _, err := resolver.Resolve(core.ResolveInput{
		Env: func(string) (string, bool) { return "", false },
		Project: &core.ProjectManifest{
			SchemaVersion: core.ProjectManifestSchemaVersion,
			Providers:     []plugins.ProviderInstanceConfig{{ID: "x", Kind: "missing-prov"}},
		},
	}); err == nil || !strings.Contains(err.Error(), "prov-oai") {
		t.Fatalf("expected unknown provider error listing prov-oai, got %v", err)
	}

	// FieldSpec.Validate failure via env override fails closed.
	if _, err := resolver.Resolve(core.ResolveInput{
		Env: func(k string) (string, bool) {
			if k == "TEST_ALPHA_CPUS" {
				return "99", true
			}
			return "", false
		},
	}); err == nil || !strings.Contains(err.Error(), "1 and 16") {
		t.Fatalf("expected FieldSpec validation error on TEST_ALPHA_CPUS=99, got %v", err)
	}

	// Missing Required field on explicitly declared secret source fails closed.
	if _, err := resolver.Resolve(core.ResolveInput{
		Env: func(string) (string, bool) { return "", false },
		Project: &core.ProjectManifest{
			SchemaVersion: core.ProjectManifestSchemaVersion,
			Secrets:       &core.ProjectSecretsConfig{Source: "src-gw", Config: json.RawMessage(`{}`)},
		},
	}); err == nil || !strings.Contains(err.Error(), "projectId") {
		t.Fatalf("expected required projectId error on src-gw, got %v", err)
	}

	// Invalid FieldSelect option in agent config fails closed.
	if _, err := resolver.Resolve(core.ResolveInput{
		Env: func(string) (string, bool) { return "", false },
		Project: &core.ProjectManifest{
			SchemaVersion: core.ProjectManifestSchemaVersion,
			Agent:         &core.PluginRef{ID: "ag-one", Config: json.RawMessage(`{"theme":"neon"}`)},
		},
	}); err == nil || !strings.Contains(err.Error(), "dark, light") {
		t.Fatalf("expected FieldSelect rejection listing allowed options, got %v", err)
	}
}

func TestHasCompletedSetupV3(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	settingsPath := filepath.Join(dir, "settings.json")

	// Missing settings -> false.
	done, err := core.HasCompletedSetup(stateDir, settingsPath)
	if err != nil || done {
		t.Fatalf("HasCompletedSetup(empty) = (%v, %v), want (false, nil)", done, err)
	}

	// Stats-only settings -> false.
	if err := core.WriteUserSettings(settingsPath, core.UserSettings{
		SchemaVersion: core.UserSettingsSchemaVersion,
		Stats:         core.StatsSettings{ConsentAsked: true},
	}); err != nil {
		t.Fatal(err)
	}
	done, err = core.HasCompletedSetup(stateDir, settingsPath)
	if err != nil || done {
		t.Fatalf("HasCompletedSetup(stats-only) = (%v, %v), want (false, nil)", done, err)
	}

	// Configured provider -> true.
	if err := core.WriteUserSettings(settingsPath, core.UserSettings{
		SchemaVersion: core.UserSettingsSchemaVersion,
		Providers:     []plugins.ProviderInstanceConfig{{ID: "p", Kind: "prov-oai"}},
	}); err != nil {
		t.Fatal(err)
	}
	done, err = core.HasCompletedSetup(stateDir, settingsPath)
	if err != nil || !done {
		t.Fatalf("HasCompletedSetup(configured) = (%v, %v), want (true, nil)", done, err)
	}

	// Pending setup journal overrides settings -> false.
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "setup-journal.json"), []byte(`{"schemaVersion":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	done, err = core.HasCompletedSetup(stateDir, settingsPath)
	if err != nil || done {
		t.Fatalf("HasCompletedSetup(with journal) = (%v, %v), want (false, nil)", done, err)
	}

	// Clone nil/non-nil check.
	var nilRef *core.PluginRef
	if nilRef.Clone() != nil {
		t.Fatal("nil PluginRef.Clone must return nil")
	}
	orig := &core.PluginRef{ID: "rt-alpha", Config: json.RawMessage(`{"cpus":2}`)}
	cloned := orig.Clone()
	cloned.Config[0] = 'X'
	if !reflect.DeepEqual(string(orig.Config), `{"cpus":2}`) {
		t.Fatal("PluginRef.Clone must deep-copy Config bytes")
	}
}

func TestReadProjectManifestRefusesSymlinkAndNonStringNetworkMode(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	realFile := filepath.Join(dir, "outside.json")
	if err := os.WriteFile(realFile, []byte(`{"schemaVersion":9}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "project.json")
	if err := os.Symlink(realFile, linkPath); err == nil {
		if _, err := core.ReadProjectManifest(linkPath); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("ReadProjectManifest(symlink) = %v, want symlink refusal", err)
		}
	}

	// Non-string networkMode in runtime config must fail closed.
	reg := newTestConfigRegistry(t, "linux")
	resolver, err := core.NewConfigResolver(reg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(core.ResolveInput{
		Env: func(string) (string, bool) { return "", false },
		Project: &core.ProjectManifest{
			SchemaVersion: core.ProjectManifestSchemaVersion,
			Runtime:       &core.PluginRef{ID: "rt-alpha", Config: json.RawMessage(`{"networkMode":123}`)},
		},
	}); err == nil || !strings.Contains(err.Error(), "networkMode") {
		t.Fatalf("expected non-string networkMode error, got %v", err)
	}

	// Invalid ProviderModelIDs key/value must be rejected.
	if err := core.ValidateUserSettings(core.UserSettings{
		SchemaVersion:    core.UserSettingsSchemaVersion,
		ProviderModelIDs: map[string]string{"bad-key": "m1"},
	}); err == nil {
		t.Fatal("expected ValidateUserSettings to reject malformed ProviderModelIDs key")
	}
}

func TestConfigResolverLanguagePrecedence(t *testing.T) {
	t.Parallel()

	reg := newTestConfigRegistry(t, "linux")
	resolver, err := core.NewConfigResolver(reg)
	if err != nil {
		t.Fatal(err)
	}
	envMap := func(m map[string]string) core.EnvLookup {
		return func(k string) (string, bool) {
			v, ok := m[k]
			return v, ok
		}
	}

	cases := []struct {
		name       string
		flags      core.FlagOverrides
		env        map[string]string
		userLang   string
		wantLang   string
		wantSource core.ConfigSource
		wantErr    bool
	}{
		{
			name:       "default english",
			wantLang:   "en",
			wantSource: core.SourceDefault,
		},
		{
			name:       "os locale auto-detects french",
			env:        map[string]string{"LANG": "fr_FR.UTF-8"},
			wantLang:   "fr",
			wantSource: core.SourceOS,
		},
		{
			name:       "user setting overrides os locale",
			env:        map[string]string{"LC_ALL": "fr_FR.UTF-8"},
			userLang:   "en",
			wantLang:   "en",
			wantSource: core.SourceUser,
		},
		{
			name:       "CODEBOX_LANG overrides user setting",
			env:        map[string]string{core.EnvLang: "fr-CA", "LANG": "en_US.UTF-8"},
			userLang:   "en",
			wantLang:   "fr",
			wantSource: core.SourceEnv,
		},
		{
			name:       "flag overrides CODEBOX_LANG and user setting",
			flags:      core.FlagOverrides{Lang: "en-GB"},
			env:        map[string]string{core.EnvLang: "fr"},
			userLang:   "fr",
			wantLang:   "en",
			wantSource: core.SourceFlag,
		},
		{
			name:    "invalid flag fails closed",
			flags:   core.FlagOverrides{Lang: "de"},
			wantErr: true,
		},
		{
			name:    "invalid CODEBOX_LANG fails closed",
			env:     map[string]string{core.EnvLang: "de"},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var user *core.UserSettings
			if tc.userLang != "" {
				user = &core.UserSettings{
					SchemaVersion: core.UserSettingsSchemaVersion,
					Language:      tc.userLang,
				}
			}
			res, err := resolver.Resolve(core.ResolveInput{
				Flags: tc.flags,
				Env:   envMap(tc.env),
				User:  user,
			})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Resolve succeeded (%q, %s), want error", res.Language, res.LanguageSource)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve unexpected error: %v", err)
			}
			if res.Language != tc.wantLang || res.LanguageSource != tc.wantSource {
				t.Fatalf("Language = (%q, %s), want (%q, %s)", res.Language, res.LanguageSource, tc.wantLang, tc.wantSource)
			}
			explainText := core.FormatExplain(res.Explain)
			wantRow := "language"
			found := false
			for _, entry := range res.Explain {
				if entry.Field == wantRow {
					found = true
					if entry.Value != tc.wantLang || entry.Source != tc.wantSource {
						t.Errorf("Explain language entry = (%q, %s), want (%q, %s)", entry.Value, entry.Source, tc.wantLang, tc.wantSource)
					}
				}
			}
			if !found || !strings.Contains(explainText, "language") {
				t.Errorf("Explain output missing language row:\n%s", explainText)
			}
		})
	}
}

func TestUserSettingsLanguageValidationAndCanonicalization(t *testing.T) {
	t.Parallel()

	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	if err := core.WriteUserSettings(settingsPath, core.UserSettings{
		SchemaVersion: core.UserSettingsSchemaVersion,
		Language:      "fr-CA",
		Git:           core.GitIdentity{Name: "Ada", Email: "ada@example.test"},
	}); err != nil {
		t.Fatalf("WriteUserSettings(fr-CA): %v", err)
	}
	loaded, err := core.ReadUserSettings(settingsPath)
	if err != nil {
		t.Fatalf("ReadUserSettings: %v", err)
	}
	if loaded.Language != "fr" {
		t.Fatalf("loaded.Language = %q, want canonical %q", loaded.Language, "fr")
	}
	if loaded.Git.Name != "Ada" || loaded.Git.Email != "ada@example.test" {
		t.Fatalf("loaded.Git = %+v, want preserved Ada identity", loaded.Git)
	}

	if err := core.WriteUserSettings(settingsPath, core.UserSettings{
		SchemaVersion: core.UserSettingsSchemaVersion,
		Language:      "de",
	}); err == nil {
		t.Fatal("WriteUserSettings(de) = nil, want error")
	}

	badPath := filepath.Join(t.TempDir(), "bad-settings.json")
	if err := os.WriteFile(badPath, []byte(`{"schemaVersion":3,"language":"de"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := core.ReadUserSettings(badPath); err == nil {
		t.Fatal("ReadUserSettings(language=de) = nil, want error")
	}
}

func TestConfigResolverRejectsRetiredAgentVMRuntimeFailClosed(t *testing.T) {
	t.Parallel()

	reg := plugins.NewRegistry(
		plugins.WithGOOS("linux"),
		plugins.WithDefaults(plugins.BuildDefaults{
			Runtime:      "microsandbox",
			Agent:        "ag-one",
			Provider:     "prov-oai",
			SecretSource: "src-local",
		}),
	)
	if err := reg.RegisterRuntime(cfgFakeRuntime{
		meta: plugins.PluginMeta{ID: "microsandbox", DisplayName: "Microsandbox"},
		caps: plugins.RuntimeCapabilities{
			WorkspaceMode:   plugins.WorkspaceSealed,
			SecretTransport: plugins.SecretTransportProxy,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAgent(cfgFakeAgent{
		meta: plugins.PluginMeta{ID: "ag-one", DisplayName: "Agent One"},
		caps: plugins.AgentCapabilities{SupportedProtocols: []plugins.WireProtocol{plugins.ProtocolOpenAICompletions}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterProvider(cfgFakeProvider{
		meta: plugins.PluginMeta{ID: "prov-oai", DisplayName: "OpenAI Compatible"},
		caps: plugins.ProviderCapabilities{MultiInstance: true, RequiresAPIKey: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterCredentialStore(cfgFakeStore{
		meta:     plugins.PluginMeta{ID: "store-file", DisplayName: "File"},
		priority: 10,
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterSecretSource(cfgFakeSecretSource{
		meta: plugins.PluginMeta{ID: "src-local", DisplayName: "Local"},
	}); err != nil {
		t.Fatal(err)
	}

	resolver, err := core.NewConfigResolver(reg)
	if err != nil {
		t.Fatal(err)
	}
	const wantErr = `unknown runtime "agent-vm" (available: microsandbox)`

	cases := []struct {
		name  string
		input core.ResolveInput
	}{
		{
			name: "project manifest",
			input: core.ResolveInput{
				Project: &core.ProjectManifest{
					SchemaVersion: core.ProjectManifestSchemaVersion,
					Runtime:       &core.PluginRef{ID: "agent-vm"},
				},
			},
		},
		{
			name: "user settings",
			input: core.ResolveInput{
				User: &core.UserSettings{
					SchemaVersion: core.UserSettingsSchemaVersion,
					Defaults: core.UserDefaults{
						Runtime: &core.PluginRef{ID: "agent-vm"},
					},
				},
			},
		},
		{
			name: "environment variable",
			input: core.ResolveInput{
				Env: func(k string) (string, bool) {
					if k == core.EnvRuntime {
						return "agent-vm", true
					}
					return "", false
				},
			},
		},
		{
			name: "cli flag",
			input: core.ResolveInput{
				Flags: core.FlagOverrides{Runtime: "agent-vm"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := resolver.Resolve(tc.input)
			if err == nil {
				t.Fatalf("Resolve(%s) = nil, want error %q", tc.name, wantErr)
			}
			if err.Error() != wantErr {
				t.Fatalf("Resolve(%s) error = %q, want %q", tc.name, err.Error(), wantErr)
			}
		})
	}
}
