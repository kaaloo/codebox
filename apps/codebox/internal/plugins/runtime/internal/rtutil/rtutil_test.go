package rtutil

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

func TestShellQuoteAndJoin(t *testing.T) {
	t.Parallel()

	if got := ShellQuote(`a'b $HOME $(rm -rf /)`); got != `'a'\''b $HOME $(rm -rf /)'` {
		t.Fatalf("ShellQuote() = %q", got)
	}
	if got := ShellJoin([]string{"echo", "hello world", "it's"}); got != `'echo' 'hello world' 'it'\''s'` {
		t.Fatalf("ShellJoin() = %q", got)
	}
}

func TestValidateAndFormatPortMappings(t *testing.T) {
	t.Parallel()

	ports := []plugin.PortMapping{{Host: 8080, Guest: 80}, {Host: 3000, Guest: 3000}}
	if err := ValidatePortMappings(ports, DefaultBackendPort); err != nil {
		t.Fatalf("ValidatePortMappings() error = %v", err)
	}
	if ports[0].Host != 3000 || ports[1].Host != 8080 {
		t.Fatalf("ports not sorted: %+v", ports)
	}
	if err := ValidatePortMappings([]plugin.PortMapping{{Host: 0, Guest: 3000}}, DefaultBackendPort); err == nil {
		t.Fatal("expected error for port 0")
	}
	if err := ValidatePortMappings([]plugin.PortMapping{{Host: 4096, Guest: 3000}}, DefaultBackendPort); err == nil {
		t.Fatal("expected error for reserved host backend port")
	}
	if err := ValidatePortMappings([]plugin.PortMapping{{Host: 3000, Guest: 4096}}, DefaultBackendPort); err == nil {
		t.Fatal("expected error for reserved guest backend port")
	}
	if err := ValidatePortMappings([]plugin.PortMapping{{Host: 3000, Guest: 3000}, {Host: 3000, Guest: 3001}}, DefaultBackendPort); err == nil {
		t.Fatal("expected error for duplicate host port")
	}

	if got := FormatPortList([]uint16{4096, 3002, 3000, 3001, 5000, 5001, 3001}); got != "3000-3002, 4096, 5000, 5001" {
		t.Fatalf("FormatPortList() = %q", got)
	}
}

func TestDecodeStrictJSON(t *testing.T) {
	t.Parallel()

	type sample struct {
		CPUs int `json:"cpus"`
	}
	var s sample
	if err := DecodeStrictJSON(nil, &s); err != nil {
		t.Fatalf("empty json failed: %v", err)
	}
	if err := DecodeStrictJSON(json.RawMessage(`{"cpus":4}`), &s); err != nil || s.CPUs != 4 {
		t.Fatalf("valid json failed: s=%+v err=%v", s, err)
	}
	if err := DecodeStrictJSON(json.RawMessage(`{"unknown":1}`), &s); err == nil {
		t.Fatal("expected error for unknown JSON field")
	}
	if err := DecodeStrictJSON(json.RawMessage(`{"cpus":2}{"cpus":3}`), &s); err == nil {
		t.Fatal("expected error for trailing JSON token")
	}
}

func TestInstanceStatePersistenceAndSchemaGuard(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := InstanceStatePath(dir, "proj-a")

	st, err := ReadInstanceState(path)
	if err != nil || st != nil {
		t.Fatalf("missing file should yield (nil, nil), got (%v, %v)", st, err)
	}

	want := InstanceState{
		Instance:       "proj-a",
		RuntimeID:      "microsandbox",
		AgentID:        "opencode",
		Isolation:      "full",
		Image:          "ghcr.io/example/guest@sha256:aaa",
		ConfigRevision: "abc123",
		CredentialGen:  "openai-compatible@keychain:2",
		BoundRecords: []BoundCredentialRecord{
			{Entry: "openai-compatible:api.example.com", Store: "keychain", Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
		},
		Pending: []string{"start-vm", "refresh-credentials"},
	}
	if err := WriteInstanceState(path, want); err != nil {
		t.Fatalf("WriteInstanceState(): %v", err)
	}
	got, err := ReadInstanceState(path)
	if err != nil || got == nil {
		t.Fatalf("ReadInstanceState(): (%v, %v)", got, err)
	}
	if got.SchemaVersion != InstanceStateSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", got.SchemaVersion, InstanceStateSchemaVersion)
	}
	if !reflect.DeepEqual(got.Pending, []string{"refresh-credentials", "start-vm"}) {
		t.Fatalf("Pending = %v", got.Pending)
	}

	// Historical numeric credentialGen must remain readable.
	legacyJSON := `{"schemaVersion":2,"instance":"proj-a","credentialGen":0}`
	legacyPath := filepath.Join(dir, "legacy.json")
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	legacySt, err := ReadInstanceState(legacyPath)
	if err != nil || legacySt.CredentialGen != "" {
		t.Fatalf("legacy numeric credentialGen failed: st=%+v err=%v", legacySt, err)
	}

	// Future schemaVersion must fail closed.
	futurePath := filepath.Join(dir, "future.json")
	if err := os.WriteFile(futurePath, []byte(`{"schemaVersion":99,"instance":"proj-a"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadInstanceState(futurePath); err == nil || !strings.Contains(err.Error(), "schemaVersion 99") {
		t.Fatalf("expected fail-closed error for newer schemaVersion, got %v", err)
	}
}

func TestEvaluateBoundEntry(t *testing.T) {
	t.Parallel()

	st := &InstanceState{
		BoundRecords: []BoundCredentialRecord{
			{Entry: "github", Store: "keychain", Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
			{Entry: "github", Store: "keychain", Kind: "github", GuestEnv: "GITHUB_TOKEN", Provider: false},
		},
	}

	verdict, envs, inf := EvaluateBoundEntry(st, "github", "keychain", nil)
	if verdict != VerdictThisStore || !inf || !reflect.DeepEqual(envs, []string{"GITHUB_TOKEN", "OPENAI_COMPATIBLE_API_KEY"}) {
		t.Fatalf("keychain verdict = (%v, %v, %v)", verdict, envs, inf)
	}

	verdict, envs, inf = EvaluateBoundEntry(st, "github", "file", nil)
	if verdict != VerdictOther || len(envs) != 0 || inf {
		t.Fatalf("different store should return VerdictOther, got (%v, %v, %v)", verdict, envs, inf)
	}

	// Missing state fails conservatively as pending.
	verdict, envs, _ = EvaluateBoundEntry(nil, "openai-compatible", "", []string{"OPENAI_COMPATIBLE_API_KEY"})
	if verdict != VerdictPending || !reflect.DeepEqual(envs, []string{"OPENAI_COMPATIBLE_API_KEY"}) {
		t.Fatalf("nil state verdict = (%v, %v)", verdict, envs)
	}

	// Legacy string markers ("entry@store#binding") remain supported.
	legacy := &InstanceState{
		BoundCredentials: []string{"github@native#openai-compatible"},
	}
	verdict, envs, inf = EvaluateBoundEntry(legacy, "github", "native", nil)
	if verdict != VerdictThisStore || !inf || !reflect.DeepEqual(envs, []string{"OPENAI_COMPATIBLE_API_KEY"}) {
		t.Fatalf("legacy marker verdict = (%v, %v, %v)", verdict, envs, inf)
	}
}

func TestProbeHTTPHealth(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "opencode" || p != "secret-pass" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/global/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	ctx := context.Background()
	if !ProbeHTTPHealth(ctx, srv.Client(), srv.URL, "opencode", "secret-pass") {
		t.Fatal("expected healthy on /global/health with valid BasicAuth")
	}
	if ProbeHTTPHealth(ctx, srv.Client(), srv.URL, "opencode", "wrong") {
		t.Fatal("expected unhealthy with wrong password")
	}
}

func TestRuntimeInstanceStateIsolationAndLegacyFallback(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	msbPath := RuntimeInstanceStatePath(dir, "microsandbox", "proj-shared")
	avmPath := RuntimeInstanceStatePath(dir, "agent-vm", "proj-shared")
	if msbPath == avmPath {
		t.Fatalf("expected distinct state paths per runtime, both %q", msbPath)
	}

	if err := WriteInstanceState(msbPath, InstanceState{
		Instance:  "proj-shared",
		RuntimeID: "microsandbox",
		CPUs:      2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := WriteInstanceState(avmPath, InstanceState{
		Instance:  "proj-shared",
		RuntimeID: "agent-vm",
		CPUs:      8,
	}); err != nil {
		t.Fatal(err)
	}

	msbSt, err := ReadRuntimeInstanceState(dir, "microsandbox", "proj-shared")
	if err != nil || msbSt == nil || msbSt.CPUs != 2 || msbSt.RuntimeID != "microsandbox" {
		t.Fatalf("microsandbox state = (%+v, %v)", msbSt, err)
	}
	avmSt, err := ReadRuntimeInstanceState(dir, "agent-vm", "proj-shared")
	if err != nil || avmSt == nil || avmSt.CPUs != 8 || avmSt.RuntimeID != "agent-vm" {
		t.Fatalf("agent-vm state = (%+v, %v)", avmSt, err)
	}

	// Removing microsandbox state leaves agent-vm state untouched.
	RemoveRuntimeInstanceState(dir, "microsandbox", "proj-shared")
	if got, err := ReadRuntimeInstanceState(dir, "microsandbox", "proj-shared"); err != nil || got != nil {
		t.Fatalf("expected microsandbox state removed, got (%+v, %v)", got, err)
	}
	if got, err := ReadRuntimeInstanceState(dir, "agent-vm", "proj-shared"); err != nil || got == nil || got.CPUs != 8 {
		t.Fatalf("agent-vm state should survive microsandbox removal, got (%+v, %v)", got, err)
	}

	// Legacy reconcile.json with empty RuntimeID remains readable, while a legacy
	// file tagged for another runtime is ignored.
	legacyOwnedPath := InstanceStatePath(dir, "proj-legacy")
	if err := WriteInstanceState(legacyOwnedPath, InstanceState{
		Instance:  "proj-legacy",
		RuntimeID: "agent-vm",
		CPUs:      6,
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadRuntimeInstanceState(dir, "microsandbox", "proj-legacy"); err != nil || got != nil {
		t.Fatalf("microsandbox must ignore agent-vm legacy reconcile.json, got (%+v, %v)", got, err)
	}
	if got, err := ReadRuntimeInstanceState(dir, "agent-vm", "proj-legacy"); err != nil || got == nil || got.CPUs != 6 {
		t.Fatalf("agent-vm should read matching legacy reconcile.json, got (%+v, %v)", got, err)
	}

	legacyUntaggedPath := InstanceStatePath(dir, "proj-untagged")
	if err := WriteInstanceState(legacyUntaggedPath, InstanceState{
		Instance: "proj-untagged",
		CPUs:     3,
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadRuntimeInstanceState(dir, "microsandbox", "proj-untagged"); err != nil || got == nil || got.CPUs != 3 {
		t.Fatalf("microsandbox should fall back to untagged legacy reconcile.json, got (%+v, %v)", got, err)
	}
	// RemoveRuntimeInstanceState must NOT delete untagged legacy reconcile.json.
	RemoveRuntimeInstanceState(dir, "agent-vm", "proj-untagged")
	if _, err := os.Stat(legacyUntaggedPath); err != nil {
		t.Fatalf("untagged legacy reconcile.json should remain intact after agent-vm clean: %v", err)
	}
}

func TestAppliedGuestEnvsFromResolvedTracksEnvAndStoreExcludesInert(t *testing.T) {
	t.Parallel()

	bindings := []plugin.ResolvedSecretBinding{
		{
			Binding:   plugin.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
			Source:    "store",
			Store:     "keychain",
			Reference: "openai-compatible",
		},
		{
			Binding: plugin.SecretBinding{Kind: "github", GuestEnv: "GITHUB_TOKEN", Optional: true},
			Source:  "env",
		},
		{
			Binding: plugin.SecretBinding{Kind: "context7", GuestEnv: "CONTEXT7_API_KEY", Optional: true},
			Source:  "inert",
		},
	}

	applied := AppliedGuestEnvsFromResolved(bindings)
	if !reflect.DeepEqual(applied, []string{"GITHUB_TOKEN", "OPENAI_COMPATIBLE_API_KEY"}) {
		t.Fatalf("AppliedGuestEnvsFromResolved = %v, want [GITHUB_TOKEN OPENAI_COMPATIBLE_API_KEY]", applied)
	}
	records, _ := BoundRecordsFromResolved(bindings)
	if len(records) != 1 || records[0].GuestEnv != "OPENAI_COMPATIBLE_API_KEY" {
		t.Fatalf("BoundRecordsFromResolved must still exclude env-sourced bindings, got %+v", records)
	}
}
