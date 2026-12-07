package codebox

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// mapFS is an in-memory FS for the reader/writer tests. It mirrors realFS's
// contract exactly: WriteTemp creates a temp entry, RenameTmp moves it, and
// failRename simulates a crash between write and rename.
type mapFS struct {
	// mu guards the maps: tests exercise cross-process locking through
	// mapFS, so concurrent goroutines hit it from multiple registry objects.
	mu         sync.Mutex
	files      map[string][]byte
	perms      map[string]os.FileMode
	failRename bool
}

func newMapFS() *mapFS {
	return &mapFS{files: map[string][]byte{}, perms: map[string]os.FileMode{}}
}

func (m *mapFS) ReadFile(path string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if data, ok := m.files[path]; ok {
		return data, nil
	}
	return nil, os.ErrNotExist
}

func (m *mapFS) WriteFile(path string, data []byte, perm os.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[path] = data
	m.perms[path] = perm
	return nil
}

func (m *mapFS) MkdirAll(path string, perm os.FileMode) error { return nil }

func (m *mapFS) Remove(path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, path)
	return nil
}

func (m *mapFS) RenameTmp(oldPath, newPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRename {
		return os.ErrPermission
	}
	data, ok := m.files[oldPath]
	if !ok {
		return os.ErrNotExist
	}
	m.files[newPath] = data
	m.perms[newPath] = m.perms[oldPath]
	delete(m.files, oldPath)
	delete(m.perms, oldPath)
	return nil
}

func (m *mapFS) WriteTemp(dir, base string, data []byte, perm os.FileMode) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := dir + string(filepath.Separator) + "." + base + ".tmp-1"
	m.files[name] = data
	m.perms[name] = perm
	return name, nil
}

func (m *mapFS) CreateExclusive(path string, data []byte, perm os.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.files[path]; exists {
		return os.ErrExist
	}
	m.files[path] = data
	m.perms[path] = perm
	return nil
}

func TestResolvePrecedence(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		def     string
		flag    map[string]string
		env     map[string]string
		project map[string]string
		user    map[string]string
		want    string
		src     Source
	}{
		{
			name:    "flag wins over everything",
			key:     "runtime",
			def:     "microsandbox",
			flag:    map[string]string{"runtime": "agent-vm"},
			env:     map[string]string{"runtime": "microsandbox"},
			project: map[string]string{"runtime": "microsandbox"},
			user:    map[string]string{"runtime": "microsandbox"},
			want:    "agent-vm",
			src:     SourceFlag,
		},
		{
			name:    "env wins over project and user",
			key:     "isolation",
			def:     "backend",
			env:     map[string]string{"isolation": "full"},
			project: map[string]string{"isolation": "backend"},
			user:    map[string]string{"isolation": "backend"},
			want:    "full",
			src:     SourceEnv,
		},
		{
			name:    "project wins over user",
			key:     "model",
			def:     "",
			project: map[string]string{"model": "openai-compatible/x"},
			user:    map[string]string{"model": "openai-compatible/y"},
			want:    "openai-compatible/x",
			src:     SourceProject,
		},
		{
			name: "user wins over default",
			key:  "model",
			def:  "openai-compatible/default",
			user: map[string]string{"model": "openai-compatible/y"},
			want: "openai-compatible/y",
			src:  SourceUser,
		},
		{
			name: "default when nothing set",
			key:  "runtime",
			def:  "microsandbox",
			want: "microsandbox",
			src:  SourceDefault,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := Settings{Flag: tt.flag, Env: tt.env, Project: tt.project, User: tt.user}
			got := s.resolveValue(tt.key, tt.def)
			if got.Value != tt.want {
				t.Errorf("Value = %q, want %q", got.Value, tt.want)
			}
			if got.Source != tt.src {
				t.Errorf("Source = %v, want %v", got.Source, tt.src)
			}
		})
	}
}

func TestResolvePrecedenceValues(t *testing.T) {
	// Value-level checks, separate from the source-level table above.
	s := Settings{
		Flag:    map[string]string{"runtime": "agent-vm"},
		Env:     map[string]string{"isolation": "full"},
		Project: map[string]string{"model": "openai-compatible/x"},
		User:    map[string]string{"credential_ref": "main"},
	}
	if got := s.resolveValue("runtime", "microsandbox"); got.Value != "agent-vm" || !got.Set {
		t.Errorf("runtime = %+v, want agent-vm/set", got)
	}
	if got := s.resolveValue("isolation", "backend"); got.Value != "full" {
		t.Errorf("isolation = %+v, want full", got)
	}
	if got := s.resolveValue("model", ""); got.Value != "openai-compatible/x" || got.Source != SourceProject {
		t.Errorf("model = %+v, want openai-compatible/x from project", got)
	}
	if got := s.resolveValue("credential_ref", ""); got.Value != "main" || got.Source != SourceUser {
		t.Errorf("credential_ref = %+v, want main from user", got)
	}
	if got := s.resolveValue("workspace_dir", "./workspace"); got.Value != "./workspace" || got.Set {
		t.Errorf("workspace_dir = %+v, want default unset", got)
	}
}

func TestResolveExplicitEmptyWins(t *testing.T) {
	// An explicitly empty value means "turned off": it beats every lower
	// source, the same contract the legacy Config applies to the server
	// password.
	s := Settings{
		Env:     map[string]string{"model": ""},
		Project: map[string]string{"model": "openai-compatible/x"},
		User:    map[string]string{"model": "openai-compatible/y"},
	}
	got := s.resolveValue("model", "openai-compatible/default")
	if !got.Set || got.Value != "" {
		t.Errorf("model = %+v, want explicit empty (Set=true, Value=\"\")", got)
	}
	if got.Source != SourceEnv {
		t.Errorf("Source = %v, want env", got.Source)
	}
}

func TestResolveUnsetVsExplicitEmptyDistinct(t *testing.T) {
	s := Settings{}
	got := s.resolveValue("model", "openai-compatible/default")
	if got.Set {
		t.Error("Set = true for unset field, want false")
	}
	if got.Source != SourceDefault {
		t.Errorf("Source = %v, want default", got.Source)
	}
}

func TestEnvSettingsOnlyNamespaced(t *testing.T) {
	lookup := lookupFrom(map[string]string{
		"CODEBOX_RUNTIME":   "agent-vm",
		"CODEBOX_ISOLATION": "full",
		"RUNTIME":           "microsandbox", // legacy: must NOT be read
		"ISOLATION":         "backend",      // legacy: must NOT be read
		"CODEBOX_UNKNOWN":   "x",            // unknown namespaced: ignored
	})
	env := EnvSettings(lookup)
	if env["runtime"] != "agent-vm" {
		t.Errorf("runtime = %q, want agent-vm", env["runtime"])
	}
	if env["isolation"] != "full" {
		t.Errorf("isolation = %q, want full", env["isolation"])
	}
	if len(env) != 2 {
		t.Errorf("env = %v, want exactly 2 fields", env)
	}
}

func TestReadUserSettingsMissingFileIsDefaults(t *testing.T) {
	us, err := ReadUserSettings(newMapFS(), "/nowhere/settings.json")
	if err != nil {
		t.Fatalf("missing file: %v", err)
	}
	if us.SchemaVersion != userSettingsSchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d", us.SchemaVersion, userSettingsSchemaVersion)
	}
	if us.DefaultRuntime != "" {
		t.Errorf("DefaultRuntime = %q, want empty", us.DefaultRuntime)
	}
}

func TestReadUserSettingsRoundTrip(t *testing.T) {
	fs := newMapFS()
	path := "/x/settings.json"
	in := UserSettings{DefaultRuntime: "agent-vm", DefaultModel: "openai-compatible/x", CredentialRef: "main"}
	if err := WriteUserSettings(fs, path, in); err != nil {
		t.Fatalf("write: %v", err)
	}
	us, err := ReadUserSettings(fs, path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if us.DefaultRuntime != "agent-vm" || us.DefaultModel != "openai-compatible/x" || us.CredentialRef != "main" {
		t.Errorf("round trip = %+v", us)
	}
	if us.SchemaVersion != userSettingsSchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d", us.SchemaVersion, userSettingsSchemaVersion)
	}
}

func TestReadUserSettingsNewerSchemaRejected(t *testing.T) {
	fs := newMapFS()
	fs.WriteFile("/x/settings.json", []byte(`{"schemaVersion": 99, "defaultRuntime": "agent-vm"}`), 0o600)
	_, err := ReadUserSettings(fs, "/x/settings.json")
	if err == nil || !strings.Contains(err.Error(), "plus récent que ce que cette version prend en charge") {
		t.Fatalf("err = %v, want unsupported-schema error", err)
	}
}

func TestReadUserSettingsMissingSchemaVersionRejected(t *testing.T) {
	fs := newMapFS()
	fs.WriteFile("/x/settings.json", []byte(`{"defaultRuntime": "agent-vm"}`), 0o600)
	_, err := ReadUserSettings(fs, "/x/settings.json")
	if err == nil || !strings.Contains(err.Error(), "schemaVersion manquant ou invalide") {
		t.Fatalf("err = %v, want missing-schema error", err)
	}
}

func TestReadUserSettingsLegacySchemaRejected(t *testing.T) {
	for _, ver := range []string{"1", "2"} {
		fs := newMapFS()
		fs.WriteFile("/x/settings.json", []byte(`{"schemaVersion": `+ver+`, "defaultRuntime": "agent-vm"}`), 0o600)
		_, err := ReadUserSettings(fs, "/x/settings.json")
		if err == nil || !strings.Contains(err.Error(), "codebox setup") {
			t.Fatalf("v%s err = %v, want clean-break legacy rejection pointing at codebox setup", ver, err)
		}
	}
}

func TestReadUserSettingsSecretFieldRejected(t *testing.T) {
	fs := newMapFS()
	fs.WriteFile("/x/settings.json", []byte(`{"schemaVersion": 3, "apiKey": "sk-literal"}`), 0o600)
	_, err := ReadUserSettings(fs, "/x/settings.json")
	if err == nil || !strings.Contains(err.Error(), "credentialRef") {
		t.Fatalf("err = %v, want secret-field rejection pointing at credentialRef", err)
	}
}

func TestReadProjectManifestSecretFieldRejected(t *testing.T) {
	fs := newMapFS()
	fs.files["/root/.codebox/project.json"] = []byte(`{"schemaVersion": 9, "token": "ghp_literal"}`)
	_, err := ReadProjectManifest(fs, "/root/.codebox/project.json")
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("err = %v, want secret-field rejection naming token", err)
	}
}

func TestReadLockfileSecretFieldRejected(t *testing.T) {
	fs := newMapFS()
	fs.files["/root/.codebox/lock.json"] = []byte(`{"schemaVersion": 3, "entries": {}, "token": "ghp_literal"}`)
	_, err := ReadLockfile(fs, "/root/.codebox/lock.json")
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("err = %v, want secret-field rejection naming token", err)
	}
}

func TestProjectManifestV9CleanBreakAndRoundTrip(t *testing.T) {
	fs := newMapFS()
	path := "/root/.codebox/project.json"
	// Legacy versions v2, v7, v8 must fail closed under clean-break v9.
	for _, raw := range []string{
		`{"schemaVersion":2,"mcpConnectors":["context7"]}`,
		`{"schemaVersion":7,"secrets":{"projectId":"22222222-2222-4222-8222-222222222222","bindings":[]}}`,
		`{"schemaVersion":8,"runtime":"microsandbox"}`,
	} {
		fs.files[path] = []byte(raw)
		if _, err := ReadProjectManifest(fs, path); err == nil || !strings.Contains(err.Error(), "codebox init") {
			t.Fatalf("legacy manifest %s err = %v, want rejection pointing at codebox init", raw, err)
		}
	}

	// Valid v9 manifest with mcp and plugin-scoped secrets block round-trips cleanly.
	fs.files[path] = []byte(`{"schemaVersion":9,"mcp":["context7"],"secrets":{"source":"gateway","config":{"projectId":"22222222-2222-4222-8222-222222222222"},"bindings":[]}}`)
	manifest, err := ReadProjectManifest(fs, path)
	if err != nil || manifest.SchemaVersion != 9 || len(manifest.MCPConnectors) != 1 || manifest.MCPConnectors[0] != "context7" {
		t.Fatalf("v9 manifest = %+v, %v", manifest, err)
	}
	if manifest.Secrets == nil || manifest.Secrets.Source != "gateway" || manifest.Secrets.ProjectID != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("v9 secrets = %+v", manifest.Secrets)
	}
	if err := WriteProjectManifest(fs, path, manifest); err != nil {
		t.Fatal(err)
	}
	written := string(fs.files[path])
	for _, want := range []string{`"schemaVersion": 9`, `"mcp"`, `"context7"`, `"source": "gateway"`, `"22222222-2222-4222-8222-222222222222"`} {
		if !strings.Contains(written, want) {
			t.Fatalf("written v9 manifest missing %q: %s", want, written)
		}
	}

	// Future schema v10 is rejected.
	fs.files[path] = []byte(`{"schemaVersion":10}`)
	if _, err := ReadProjectManifest(fs, path); err == nil || !strings.Contains(err.Error(), "plus récent que ce que cette version prend en charge") {
		t.Fatalf("unsupported future manifest schema error = %v", err)
	}
}

func TestReadProjectManifestMissingIsNotExists(t *testing.T) {
	_, err := ReadProjectManifest(newMapFS(), "/root/.codebox/project.json")
	if !os.IsNotExist(err) {
		t.Fatalf("err = %v, want os.ErrNotExist-shaped error", err)
	}
}

func TestReadLockfileMissingIsEmpty(t *testing.T) {
	lf, err := ReadLockfile(newMapFS(), "/root/.codebox/lock.json")
	if err != nil {
		t.Fatalf("missing lock: %v", err)
	}
	if lf.SchemaVersion != lockfileSchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d", lf.SchemaVersion, lockfileSchemaVersion)
	}
}

func TestReadLockfileNewerSchemaRejected(t *testing.T) {
	fs := newMapFS()
	fs.files["/root/.codebox/lock.json"] = []byte(`{"schemaVersion": 4, "entries": {}}`)
	_, err := ReadLockfile(fs, "/root/.codebox/lock.json")
	if err == nil || !strings.Contains(err.Error(), "plus récent que ce que cette version prend en charge") {
		t.Fatalf("err = %v, want unsupported-schema error", err)
	}
}

func TestAtomicWriteLeavesNoTempOnRenameFailure(t *testing.T) {
	fs := newMapFS()
	path := "/x/.codebox/project.json"
	// Seed an existing manifest, then fail the rename of the temp file the
	// next write creates. atomicWrite removes the temp on rename failure,
	// and the original target must survive intact.
	if err := WriteProjectManifest(fs, path, ProjectManifest{Project: "first"}); err != nil {
		t.Fatalf("initial write: %v", err)
	}
	original := string(fs.files[path])
	fs.failRename = true
	err := WriteProjectManifest(fs, path, ProjectManifest{Project: "second"})
	if err == nil {
		t.Fatal("write succeeded despite rename failure")
	}
	if string(fs.files[path]) != original {
		t.Errorf("original target modified by failed write: %q", fs.files[path])
	}
	for name := range fs.files {
		if strings.Contains(name, ".tmp-") {
			t.Errorf("leftover temp file %s after failed rename", name)
		}
	}
}

func TestProjectPathsUsePlatformHelpers(t *testing.T) {
	root := string(filepath.Separator) + "proj"
	if ProjectManifestPath(root) != filepath.Join(root, ".codebox", "project.json") {
		t.Errorf("ProjectManifestPath = %q", ProjectManifestPath(root))
	}
	if ProjectLockPath(root) != filepath.Join(root, ".codebox", "lock.json") {
		t.Errorf("ProjectLockPath = %q", ProjectLockPath(root))
	}
}

func TestExplainRedactsNothingBecauseItNeverSeesSecrets(t *testing.T) {
	// Explain reads only managed fields; a credential literal can never
	// enter through the managed schema (rejected at parse). The test
	// proves the output contains only the reference name.
	s := Settings{
		User: map[string]string{"credential_ref": "main"},
	}
	out := FormatExplain(Explain(s))
	if strings.Contains(out, "sk-") || strings.Contains(out, "ghp_") {
		t.Errorf("explain output leaked a secret: %q", out)
	}
	if !strings.Contains(out, "main") {
		t.Errorf("explain output missing credential_ref value: %q", out)
	}
}

func TestExplainShowsSourcePerField(t *testing.T) {
	s := Settings{
		Env:     map[string]string{"isolation": "full"},
		Project: map[string]string{"model": "openai-compatible/x"},
	}
	out := FormatExplain(Explain(s))
	if !strings.Contains(out, "isolation") || !strings.Contains(out, "full") {
		t.Errorf("explain missing isolation: %q", out)
	}
	if !strings.Contains(out, "model") {
		t.Errorf("explain missing model: %q", out)
	}
}

func TestExplainShowsDefaultsAndExplicitEmptyWins(t *testing.T) {
	// P04 Codex fixes: unset fields print their built-in default (source
	// "default"), and an explicit empty project value wins over a user
	// value — it means "turn this field off", not "absent".
	out := FormatExplain(Explain(Settings{
		Project: map[string]string{"model": ""},
		User:    map[string]string{"model": "user-model"},
	}))
	if !strings.Contains(out, "runtime") || !strings.Contains(out, "microsandbox") {
		t.Errorf("default runtime must be visible: %q", out)
	}
	if !strings.Contains(out, "workspace_dir") || !strings.Contains(out, "./workspace") {
		t.Errorf("default workspace_dir must be visible: %q", out)
	}
	// The explicit project empty wins over the user value.
	s := Settings{
		Project: map[string]string{"model": ""},
		User:    map[string]string{"model": "user-model"},
	}
	if got := s.setting("model"); !got.Set || got.Value != "" || got.source != SourceProject {
		t.Errorf("explicit empty must win: %+v", got)
	}
}

func TestExplainFlagIsHighestPrecedence(t *testing.T) {
	s := Settings{
		Flag:    map[string]string{"runtime": "agent-vm"},
		Env:     map[string]string{"runtime": "microsandbox"},
		Project: map[string]string{"runtime": "microsandbox"},
	}
	if got := s.setting("runtime"); got.Value != "agent-vm" || got.source != SourceFlag {
		t.Errorf("flag must win: %+v", got)
	}
}

func TestCustomProviderCredentialRefDoesNotPolluteDefaultMirror(t *testing.T) {
	fs := newMapFS()
	userPath := "/home/u/.config/codebox/settings.json"
	usIn := UserSettings{
		SchemaVersion: 3,
		Providers: []ProviderSettings{
			{
				ID:      "openai-compatible",
				Kind:    ProviderOpenAICompatible,
				Name:    DefaultOpenAICompatibleName,
				BaseURL: DefaultOpenAICompatibleBaseURL,
			},
			{
				ID:            "openrouter",
				Kind:          ProviderOpenAICompatible,
				Name:          "OpenRouter",
				BaseURL:       "https://openrouter.ai/api/v1",
				CredentialRef: "openai-compatible:openrouter.ai",
			},
		},
	}
	if err := WriteUserSettings(fs, userPath, usIn); err != nil {
		t.Fatalf("WriteUserSettings: %v", err)
	}
	usOut, err := ReadUserSettings(fs, userPath)
	if err != nil {
		t.Fatalf("ReadUserSettings: %v", err)
	}
	if usOut.CredentialRef != "" {
		t.Fatalf("custom instance credentialRef leaked into UserSettings.CredentialRef: %q", usOut.CredentialRef)
	}
	// Round-tripping again (e.g. WriteStatsConsent) must not copy openrouter's ref onto the default provider.
	if err := WriteUserSettings(fs, userPath, usOut); err != nil {
		t.Fatalf("second WriteUserSettings: %v", err)
	}
	usAgain, err := ReadUserSettings(fs, userPath)
	if err != nil {
		t.Fatalf("second ReadUserSettings: %v", err)
	}
	if len(usAgain.Providers) != 2 || usAgain.Providers[0].CredentialRef != "" || usAgain.Providers[1].CredentialRef != "openai-compatible:openrouter.ai" {
		t.Fatalf("round-trip corrupted provider credentialRefs: %+v", usAgain.Providers)
	}

	// Same isolation for ProjectManifest.
	projPath := "/proj/.codebox/project.json"
	pmIn := ProjectManifest{
		SchemaVersion: 9,
		Providers:     usIn.Providers,
	}
	if err := WriteProjectManifest(fs, projPath, pmIn); err != nil {
		t.Fatalf("WriteProjectManifest: %v", err)
	}
	pmOut, err := ReadProjectManifest(fs, projPath)
	if err != nil {
		t.Fatalf("ReadProjectManifest: %v", err)
	}
	if pmOut.CredentialRef != "" {
		t.Fatalf("custom instance credentialRef leaked into ProjectManifest.CredentialRef: %q", pmOut.CredentialRef)
	}
	if err := WriteProjectManifest(fs, projPath, pmOut); err != nil {
		t.Fatalf("second WriteProjectManifest: %v", err)
	}
	pmAgain, err := ReadProjectManifest(fs, projPath)
	if err != nil {
		t.Fatalf("second ReadProjectManifest: %v", err)
	}
	if len(pmAgain.Providers) != 2 || pmAgain.Providers[0].CredentialRef != "" || pmAgain.Providers[1].CredentialRef != "openai-compatible:openrouter.ai" {
		t.Fatalf("project manifest round-trip corrupted provider credentialRefs: %+v", pmAgain.Providers)
	}
}
