package rtutil

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/packages/plugins"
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

	ports := []plugins.PortMapping{{Host: 8080, Guest: 80}, {Host: 3000, Guest: 3000}}
	if err := ValidatePortMappings(ports, DefaultBackendPort); err != nil {
		t.Fatalf("ValidatePortMappings() error = %v", err)
	}
	if ports[0].Host != 3000 || ports[1].Host != 8080 {
		t.Fatalf("ports not sorted: %+v", ports)
	}
	if err := ValidatePortMappings([]plugins.PortMapping{{Host: 0, Guest: 3000}}, DefaultBackendPort); err == nil {
		t.Fatal("expected error for port 0")
	}
	if err := ValidatePortMappings([]plugins.PortMapping{{Host: 4096, Guest: 3000}}, DefaultBackendPort); err == nil {
		t.Fatal("expected error for reserved host backend port")
	}
	if err := ValidatePortMappings([]plugins.PortMapping{{Host: 3000, Guest: 4096}}, DefaultBackendPort); err == nil {
		t.Fatal("expected error for reserved guest backend port")
	}
	if err := ValidatePortMappings([]plugins.PortMapping{{Host: 3000, Guest: 3000}, {Host: 3000, Guest: 3001}}, DefaultBackendPort); err == nil {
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
	otherPath := RuntimeInstanceStatePath(dir, "other-rt", "proj-shared")
	if msbPath == otherPath {
		t.Fatalf("expected distinct state paths per runtime, both %q", msbPath)
	}

	if err := WriteInstanceState(msbPath, InstanceState{
		Instance:  "proj-shared",
		RuntimeID: "microsandbox",
		CPUs:      2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := WriteInstanceState(otherPath, InstanceState{
		Instance:  "proj-shared",
		RuntimeID: "other-rt",
		CPUs:      8,
	}); err != nil {
		t.Fatal(err)
	}

	msbSt, err := ReadRuntimeInstanceState(dir, "microsandbox", "proj-shared")
	if err != nil || msbSt == nil || msbSt.CPUs != 2 || msbSt.RuntimeID != "microsandbox" {
		t.Fatalf("microsandbox state = (%+v, %v)", msbSt, err)
	}
	otherSt, err := ReadRuntimeInstanceState(dir, "other-rt", "proj-shared")
	if err != nil || otherSt == nil || otherSt.CPUs != 8 || otherSt.RuntimeID != "other-rt" {
		t.Fatalf("other-rt state = (%+v, %v)", otherSt, err)
	}

	// Removing microsandbox state leaves other-rt state untouched.
	RemoveRuntimeInstanceState(dir, "microsandbox", "proj-shared")
	if got, err := ReadRuntimeInstanceState(dir, "microsandbox", "proj-shared"); err != nil || got != nil {
		t.Fatalf("expected microsandbox state removed, got (%+v, %v)", got, err)
	}
	if got, err := ReadRuntimeInstanceState(dir, "other-rt", "proj-shared"); err != nil || got == nil || got.CPUs != 8 {
		t.Fatalf("other-rt state should survive microsandbox removal, got (%+v, %v)", got, err)
	}

	// Legacy reconcile.json with empty RuntimeID remains readable, while a legacy
	// file tagged for another runtime is ignored.
	legacyOwnedPath := InstanceStatePath(dir, "proj-legacy")
	if err := WriteInstanceState(legacyOwnedPath, InstanceState{
		Instance:  "proj-legacy",
		RuntimeID: "other-rt",
		CPUs:      6,
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadRuntimeInstanceState(dir, "microsandbox", "proj-legacy"); err != nil || got != nil {
		t.Fatalf("microsandbox must ignore other-rt legacy reconcile.json, got (%+v, %v)", got, err)
	}
	if got, err := ReadRuntimeInstanceState(dir, "other-rt", "proj-legacy"); err != nil || got == nil || got.CPUs != 6 {
		t.Fatalf("other-rt should read matching legacy reconcile.json, got (%+v, %v)", got, err)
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
	RemoveRuntimeInstanceState(dir, "other-rt", "proj-untagged")
	if _, err := os.Stat(legacyUntaggedPath); err != nil {
		t.Fatalf("untagged legacy reconcile.json should remain intact after other-rt clean: %v", err)
	}
}

func TestAppliedGuestEnvsFromResolvedTracksEnvAndStoreExcludesInert(t *testing.T) {
	t.Parallel()

	bindings := []plugins.ResolvedSecretBinding{
		{
			Binding:   plugins.SecretBinding{Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
			Source:    "store",
			Store:     "keychain",
			Reference: "openai-compatible",
		},
		{
			Binding: plugins.SecretBinding{Kind: "github", GuestEnv: "GITHUB_TOKEN", Optional: true},
			Source:  "env",
		},
		{
			Binding: plugins.SecretBinding{Kind: "context7", GuestEnv: "CONTEXT7_API_KEY", Optional: true},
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

func TestInstanceStateEffectiveAgentIDLegacyHarnessMigration(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		jsonBody string
		want     string
	}{
		{
			name:     "plugin-agent-id",
			jsonBody: `{"schemaVersion":2,"instance":"p","runtimeID":"microsandbox","agentID":"pi","isolation":"full"}`,
			want:     "pi",
		},
		{
			name:     "legacy-harness-opencode",
			jsonBody: `{"schemaVersion":2,"instance":"p","harness":"opencode","isolation":"full"}`,
			want:     "opencode",
		},
		{
			name:     "legacy-harness-pi",
			jsonBody: `{"schemaVersion":2,"instance":"p","harness":"pi","isolation":"full"}`,
			want:     "pi",
		},
		{
			name:     "legacy-pre-harness-defaults-opencode",
			jsonBody: `{"schemaVersion":2,"instance":"p","isolation":"full"}`,
			want:     "opencode",
		},
		{
			name:     "plugin-state-without-agent-id-stays-empty",
			jsonBody: `{"schemaVersion":2,"instance":"p","runtimeID":"microsandbox","isolation":"full"}`,
			want:     "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "state.json")
			if err := os.WriteFile(path, []byte(tc.jsonBody), 0o600); err != nil {
				t.Fatal(err)
			}
			st, err := ReadInstanceState(path)
			if err != nil {
				t.Fatalf("ReadInstanceState(): %v", err)
			}
			if got := st.EffectiveAgentID(); got != tc.want {
				t.Fatalf("EffectiveAgentID() = %q, want %q (state=%+v)", got, tc.want, st)
			}
		})
	}
}

func TestInstanceLockSerializesRecoversDeadPIDAndHonorsContext(t *testing.T) {
	t.Parallel()

	t.Run("serializes-concurrent-waiters", func(t *testing.T) {
		t.Parallel()
		lockPath := InstanceLockPath(t.TempDir(), "proj-concurrent")
		var active int32
		var maxActive int32
		var wg sync.WaitGroup
		const workers = 4
		errs := make(chan error, workers)

		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				l := &InstanceLock{Path: lockPath, WaitTimeout: 5 * time.Second, PollInterval: 5 * time.Millisecond}
				release, err := l.Acquire(context.Background())
				if err != nil {
					errs <- err
					return
				}
				cur := atomic.AddInt32(&active, 1)
				for {
					prev := atomic.LoadInt32(&maxActive)
					if cur <= prev || atomic.CompareAndSwapInt32(&maxActive, prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				atomic.AddInt32(&active, -1)
				release()
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent Acquire failed: %v", err)
		}
		if maxActive != 1 {
			t.Fatalf("max concurrent holders = %d, want 1", maxActive)
		}
	})

	t.Run("timeout-and-context-cancel-on-live-holder", func(t *testing.T) {
		t.Parallel()
		lockPath := InstanceLockPath(t.TempDir(), "proj-live")
		holder := &InstanceLock{Path: lockPath}
		release, err := holder.Acquire(context.Background())
		if err != nil {
			t.Fatalf("holder Acquire: %v", err)
		}
		defer release()

		waiter := &InstanceLock{Path: lockPath, WaitTimeout: 60 * time.Millisecond, PollInterval: 5 * time.Millisecond}
		if _, err := waiter.Acquire(context.Background()); err == nil || !strings.Contains(err.Error(), "PID") {
			t.Fatalf("expected timeout error naming PID, got %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		longWaiter := &InstanceLock{Path: lockPath, WaitTimeout: 5 * time.Second, PollInterval: 5 * time.Millisecond}
		if _, err := longWaiter.Acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
	})

	t.Run("reclaims-dead-pid-lock-on-unix", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows processAlive is intentionally conservative")
		}
		t.Parallel()
		lockPath := InstanceLockPath(t.TempDir(), "proj-stale")
		if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
			t.Fatal(err)
		}
		// PID 99999999 is non-existent on Linux/macOS and must be reclaimed.
		if err := os.WriteFile(lockPath, []byte("99999999 1 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		l := &InstanceLock{Path: lockPath, WaitTimeout: 2 * time.Second, PollInterval: 5 * time.Millisecond}
		release, err := l.Acquire(context.Background())
		if err != nil {
			t.Fatalf("Acquire over stale dead PID failed: %v", err)
		}
		release()
	})
}

func TestEvaluateBoundEntryChecksRetainedLegacyMarkersAlongsideBoundRecords(t *testing.T) {
	t.Parallel()

	// 1. Legacy state upgraded with structured BoundRecords for openai-compatible
	// while retaining github@keychain#github in BoundCredentials during an
	// interrupted refresh: revoking github from keychain MUST return VerdictThisStore.
	upgraded := &InstanceState{
		Instance:  "proj-upgrade",
		RuntimeID: "microsandbox",
		BoundRecords: []BoundCredentialRecord{
			{Entry: "openai-compatible", Store: "keychain", Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
		},
		BoundCredentials: []string{
			"github@keychain#github",
			"openai-compatible@keychain#openai-compatible",
		},
	}
	verdict, envs, affectsInf := EvaluateBoundEntry(upgraded, "github", "keychain", nil)
	if verdict != VerdictThisStore || !reflect.DeepEqual(envs, []string{"GITHUB_TOKEN"}) || affectsInf {
		t.Fatalf("EvaluateBoundEntry(retained legacy github) = (%v, %v, %v), want (VerdictThisStore, [GITHUB_TOKEN], false)", verdict, envs, affectsInf)
	}

	// 2. Store switch interrupted mid-refresh: BoundRecords has github@file while
	// BoundCredentials still retains github@keychain#github. Revoking github from
	// keychain MUST still match VerdictThisStore.
	storeSwitch := &InstanceState{
		Instance:  "proj-switch",
		RuntimeID: "microsandbox",
		BoundRecords: []BoundCredentialRecord{
			{Entry: "github", Store: "file", Kind: "github", GuestEnv: "GITHUB_TOKEN"},
		},
		BoundCredentials: []string{
			"github@file#github",
			"github@keychain#github",
		},
	}
	verdict, envs, _ = EvaluateBoundEntry(storeSwitch, "github", "keychain", nil)
	if verdict != VerdictThisStore || !reflect.DeepEqual(envs, []string{"GITHUB_TOKEN"}) {
		t.Fatalf("EvaluateBoundEntry(interrupted store switch) = (%v, %v), want (VerdictThisStore, [GITHUB_TOKEN])", verdict, envs)
	}

	// 3. Completed store switch (only file in both BoundRecords and BoundCredentials):
	// revoking github from keychain MUST return VerdictOther.
	switched := &InstanceState{
		Instance:         "proj-switched",
		RuntimeID:        "microsandbox",
		BoundRecords:     []BoundCredentialRecord{{Entry: "github", Store: "file", Kind: "github", GuestEnv: "GITHUB_TOKEN"}},
		BoundCredentials: []string{"github@file#github"},
	}
	if v, _, _ := EvaluateBoundEntry(switched, "github", "keychain", nil); v != VerdictOther {
		t.Fatalf("EvaluateBoundEntry(completed store switch) = %v, want VerdictOther", v)
	}

	// 4. Structured match for a settled multi-instance provider must return ONLY
	// the exact structured GuestEnv without polluting with the legacy kind env.
	multiInst := &InstanceState{
		Instance:  "proj-openrouter",
		RuntimeID: "microsandbox",
		BoundRecords: []BoundCredentialRecord{
			{Entry: "openai-compatible:openrouter.ai", Store: "keychain", Kind: "openai-compatible", GuestEnv: "CODEBOX_PROVIDER_OPENROUTER_API_KEY", Provider: true},
		},
		BoundCredentials: []string{"openai-compatible:openrouter.ai@keychain#openai-compatible"},
	}
	verdict, envs, affectsInf = EvaluateBoundEntry(multiInst, "openai-compatible:openrouter.ai", "keychain", nil)
	if verdict != VerdictThisStore || !reflect.DeepEqual(envs, []string{"CODEBOX_PROVIDER_OPENROUTER_API_KEY"}) || !affectsInf {
		t.Fatalf("EvaluateBoundEntry(multi-instance) = (%v, %v, %v), want (VerdictThisStore, [CODEBOX_PROVIDER_OPENROUTER_API_KEY], true)", verdict, envs, affectsInf)
	}

	// 5. Same store entry ("github") feeding BOTH a newly structured inference
	// binding (credentialRef="github") AND a retained legacy optional binding
	// (github@keychain#github) during an interrupted upgrade: MUST union both
	// GITHUB_TOKEN and OPENAI_COMPATIBLE_API_KEY.
	sameEntryDual := &InstanceState{
		Instance:  "proj-dual-github",
		RuntimeID: "microsandbox",
		BoundRecords: []BoundCredentialRecord{
			{Entry: "github", Store: "keychain", Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
		},
		BoundCredentials: []string{
			"github@keychain#github",
			"github@keychain#openai-compatible",
		},
	}
	verdict, envs, affectsInf = EvaluateBoundEntry(sameEntryDual, "github", "keychain", nil)
	wantDual := []string{"GITHUB_TOKEN", "OPENAI_COMPATIBLE_API_KEY"}
	if verdict != VerdictThisStore || !reflect.DeepEqual(envs, wantDual) || !affectsInf {
		t.Fatalf("EvaluateBoundEntry(same-entry dual) = (%v, %v, %v), want (VerdictThisStore, %v, true)", verdict, envs, affectsInf, wantDual)
	}

	// 6. Interrupted in-flight migration from legacy kind env to instance-specific
	// provider env (Pending non-empty): MUST union both guest vars.
	inFlightMulti := *multiInst
	inFlightMulti.Pending = []string{"refresh-credentials"}
	verdict, envs, affectsInf = EvaluateBoundEntry(&inFlightMulti, "openai-compatible:openrouter.ai", "keychain", nil)
	wantInFlight := []string{"CODEBOX_PROVIDER_OPENROUTER_API_KEY", "OPENAI_COMPATIBLE_API_KEY"}
	if verdict != VerdictThisStore || !reflect.DeepEqual(envs, wantInFlight) || !affectsInf {
		t.Fatalf("EvaluateBoundEntry(in-flight multi) = (%v, %v, %v), want (VerdictThisStore, %v, true)", verdict, envs, affectsInf, wantInFlight)
	}

	// 7. BoundCredentials marker carrying an instance-specific provider guest env
	// directly (#CODEBOX_PROVIDER_OPENROUTER_API_KEY) resolves that exact env and
	// marks inference affected even without BoundRecords.
	legacyCustom := &InstanceState{
		Instance:         "proj-openrouter-legacy",
		RuntimeID:        "microsandbox",
		BoundCredentials: []string{"openai-compatible:openrouter.ai@native#CODEBOX_PROVIDER_OPENROUTER_API_KEY"},
	}
	verdict, envs, affectsInf = EvaluateBoundEntry(legacyCustom, "openai-compatible:openrouter.ai", "native", nil)
	if verdict != VerdictThisStore || !reflect.DeepEqual(envs, []string{"CODEBOX_PROVIDER_OPENROUTER_API_KEY"}) || !affectsInf {
		t.Fatalf("EvaluateBoundEntry(legacy custom env) = (%v, %v, %v), want (VerdictThisStore, [CODEBOX_PROVIDER_OPENROUTER_API_KEY], true)", verdict, envs, affectsInf)
	}
}

func TestEvaluateBoundEntryMatchesLegacyNativeAndConcreteNativeStores(t *testing.T) {
	t.Parallel()

	legacyNative := &InstanceState{
		Instance:         "proj-legacy-native",
		RuntimeID:        "microsandbox",
		BoundCredentials: []string{"openai-compatible@native#openai-compatible"},
	}
	for _, nativeStore := range []string{"native", "keychain", "secret-service", "wincred", "credential-manager"} {
		verdict, envs, affectsInf := EvaluateBoundEntry(legacyNative, "openai-compatible", nativeStore, nil)
		if verdict != VerdictThisStore || !reflect.DeepEqual(envs, []string{"OPENAI_COMPATIBLE_API_KEY"}) || !affectsInf {
			t.Fatalf("legacy native record vs store %q = (%v, %v, %v), want (VerdictThisStore, [OPENAI_COMPATIBLE_API_KEY], true)", nativeStore, verdict, envs, affectsInf)
		}
	}
	if verdict, _, _ := EvaluateBoundEntry(legacyNative, "openai-compatible", "file", nil); verdict != VerdictOther {
		t.Fatalf("legacy native record vs file store = %v, want VerdictOther", verdict)
	}
	if verdict, _, _ := EvaluateBoundEntry(legacyNative, "openai-compatible", "custom-vault", nil); verdict != VerdictOther {
		t.Fatalf("legacy native record vs custom-vault store = %v, want VerdictOther", verdict)
	}

	structuredKeychain := &InstanceState{
		Instance:  "proj-keychain-structured",
		RuntimeID: "microsandbox",
		BoundRecords: []BoundCredentialRecord{
			{Entry: "openai-compatible", Store: "keychain", Kind: "openai-compatible", GuestEnv: "OPENAI_COMPATIBLE_API_KEY", Provider: true},
		},
	}
	verdict, envs, affectsInf := EvaluateBoundEntry(structuredKeychain, "openai-compatible", "native", nil)
	if verdict != VerdictThisStore || !reflect.DeepEqual(envs, []string{"OPENAI_COMPATIBLE_API_KEY"}) || !affectsInf {
		t.Fatalf("structured keychain record vs native scope = (%v, %v, %v), want (VerdictThisStore, [OPENAI_COMPATIBLE_API_KEY], true)", verdict, envs, affectsInf)
	}
	if verdict, _, _ := EvaluateBoundEntry(structuredKeychain, "openai-compatible", "file", nil); verdict != VerdictOther {
		t.Fatalf("structured keychain record vs file scope = %v, want VerdictOther", verdict)
	}
}
