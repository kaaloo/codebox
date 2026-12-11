package codebox

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
)

// fakeSetupStore is an in-memory SetupStore for wizard tests.
type fakeSetupStore struct {
	verifyErr error
	putErr    error
	put       map[string]string
}

func (f *fakeSetupStore) Kind() string { return "fake" }
func (f *fakeSetupStore) Verify(ctx context.Context) error {
	return f.verifyErr
}
func (f *fakeSetupStore) Put(ctx context.Context, kind CredentialKind, value string) error {
	if f.put == nil {
		f.put = map[string]string{}
	}
	f.put[string(kind)] = value
	return f.putErr
}

func TestSetupJournalRoundTrip(t *testing.T) {
	dir := t.TempDir()
	j, err := ReadSetupJournal(DefaultFS, dir)
	if err != nil || j.Stage != StagePreflight {
		t.Fatalf("fresh journal: %+v, %v", j, err)
	}
	j.Stage = StageCredential
	j.CredentialKinds = []string{"openai-compatible"}
	verified := true
	j.OpenAICompatibleVerified = &verified
	j.GitHubLogin = "kaaloo"
	j.GitHubVerified = &verified
	j.GitName = "N"
	j.DefaultModel = "m"
	if err := WriteSetupJournal(DefaultFS, dir, j); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSetupJournal(DefaultFS, dir)
	if err != nil || got.Stage != StageCredential || len(got.CredentialKinds) != 1 || got.GitName != "N" || got.OpenAICompatibleVerified == nil || !*got.OpenAICompatibleVerified || got.GitHubLogin != "kaaloo" || got.GitHubVerified == nil || !*got.GitHubVerified {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	if err := RemoveSetupJournal(DefaultFS, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(SetupJournalPath(dir)); !os.IsNotExist(err) {
		t.Fatal("journal must be removed")
	}
}

func TestHasCompletedSetup(t *testing.T) {
	dir := t.TempDir()
	settingsPath := filepath.Join(dir, "settings.json")
	assertComplete := func(want bool) {
		t.Helper()
		got, err := HasCompletedSetup(DefaultFS, dir, settingsPath)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("HasCompletedSetup() = %v, want %v", got, want)
		}
	}

	assertComplete(false)
	settings := UserSettings{SchemaVersion: userSettingsSchemaVersion, StatsConsentAsked: true}
	if err := WriteUserSettings(DefaultFS, settingsPath, settings); err != nil {
		t.Fatal(err)
	}
	assertComplete(false) // A stats-only decision is not a completed setup.

	settings.Providers = []ProviderSettings{{Kind: ProviderOpenAICompatible}}
	if err := WriteUserSettings(DefaultFS, settingsPath, settings); err != nil {
		t.Fatal(err)
	}
	assertComplete(true)

	if err := WriteSetupJournal(DefaultFS, dir, SetupJournal{Stage: StageCredential}); err != nil {
		t.Fatal(err)
	}
	assertComplete(false) // An interrupted reconfiguration must resume.
	if err := RemoveSetupJournal(DefaultFS, dir); err != nil {
		t.Fatal(err)
	}

	settings.Providers = nil
	settings.CredentialRef = string(CredentialOpenAICompatible)
	if err := WriteUserSettings(DefaultFS, settingsPath, settings); err != nil {
		t.Fatal(err)
	}
	assertComplete(true) // Legacy settings predate the provider list.
}

func TestLegacySetupJournalCredentialStatusIsUnknown(t *testing.T) {
	dir := t.TempDir()
	raw := []byte(`{"schemaVersion":1,"stage":"credential","credentialKinds":["openai-compatible","github"]}`)
	if err := os.WriteFile(SetupJournalPath(dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSetupJournal(DefaultFS, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.OpenAICompatibleVerified != nil || got.GitHubVerified != nil || got.GitHubLogin != "" {
		t.Fatalf("legacy journal should preserve unknown credential state, got %+v", got)
	}
}

func TestSetupJournalCorruptFileNamesPathAndRemedy(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(SetupJournalPath(dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ReadSetupJournal(DefaultFS, dir)
	if err == nil {
		t.Fatal("a corrupt journal must fail")
	}
	if !stringsContainsLower(err.Error(), "delete it") || !stringsContainsLower(err.Error(), SetupJournalPath(dir)) {
		t.Fatalf("the error must name the path and the remedy: %v", err)
	}
}

func TestStoreCredentialJournalsKindNeverValue(t *testing.T) {
	dir := t.TempDir()
	store := &fakeSetupStore{}
	w := SetupWizard{FS: DefaultFS, StateDir: dir, Store: func(context.Context) (SetupStore, error) {
		return store, nil
	}}
	probe, err := w.StoreCredential(context.Background(), CredentialOpenAICompatible, "the-secret-value")
	if err != nil || probe.Rejected || probe.Unreachable {
		t.Fatalf("store: %+v, %v", probe, err)
	}
	got := mustJournal(t, dir)
	for _, k := range got.CredentialKinds {
		if k == "the-secret-value" {
			t.Fatal("the journal must never contain the credential value")
		}
	}
	if len(got.CredentialKinds) != 1 || got.CredentialKinds[0] != "openai-compatible" {
		t.Fatalf("the kind must be journaled: %+v", got.CredentialKinds)
	}
	// Structural check too: the raw file must not embed the value anywhere
	// (not just in the kinds field).
	raw, err := os.ReadFile(SetupJournalPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("the-secret-value")) {
		t.Fatal("the journal file must never contain the credential value")
	}
}

func mustJournal(t *testing.T, dir string) SetupJournal {
	t.Helper()
	j, err := ReadSetupJournal(DefaultFS, dir)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestStoreCredentialVerifyBeforePut(t *testing.T) {
	dir := t.TempDir()
	store := &fakeSetupStore{verifyErr: fmt.Errorf("locked")}
	w := SetupWizard{FS: DefaultFS, StateDir: dir, Store: func(context.Context) (SetupStore, error) {
		return store, nil
	}}
	if _, err := w.StoreCredential(context.Background(), CredentialOpenAICompatible, "v"); err == nil {
		t.Fatal("a locked store must fail before the credential is typed and stored")
	}
	if len(store.put) != 0 {
		t.Fatal("nothing may be stored when verification fails")
	}
}

func TestStoreCredentialDistinguishesRejectionFromNetwork(t *testing.T) {
	dir := t.TempDir()
	// Rejection: returned as probe.Rejected with no error, nothing stored
	// until the user retries.
	w := SetupWizard{
		FS: DefaultFS, StateDir: dir,
		Store: func(context.Context) (SetupStore, error) { return &fakeSetupStore{}, nil },
		ValidateOpenAICompatible: func(context.Context, string) error {
			return RejectedCredentialError{Detail: "HTTP 401"}
		},
	}
	probe, err := w.StoreCredential(context.Background(), CredentialOpenAICompatible, "bad")
	if err != nil {
		t.Fatalf("rejection is a probe, not a hard error: %v", err)
	}
	if !probe.Rejected || probe.Unreachable {
		t.Fatalf("probe = %+v", probe)
	}
	// Unreachable: the credential is stored (the user decides), and the
	// probe reports the network state.
	w.ValidateOpenAICompatible = func(context.Context, string) error {
		return fmt.Errorf("dial tcp: connection refused")
	}
	probe, err = w.StoreCredential(context.Background(), CredentialOpenAICompatible, "good")
	if err != nil || probe.Rejected || !probe.Unreachable {
		t.Fatalf("unreachable probe = %+v, %v", probe, err)
	}
}

func TestValidateGitHubTokenOutcomes(t *testing.T) {
	// A 401 (or 403) is a refusal: the token is wrong or revoked.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	probe := validateGitHubTokenAt(context.Background(), nil, "github_pat_x", srv.URL)
	if !probe.Rejected || probe.Unreachable {
		t.Fatalf("401 probe = %+v", probe)
	}

	// A valid fine-grained token reports the account and no scope warning.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"login":"moncompte"}`)
	}))
	defer srv2.Close()
	probe = validateGitHubTokenAt(context.Background(), nil, "github_pat_x", srv2.URL)
	if probe.Rejected || probe.Unreachable || probe.Login != "moncompte" || probe.BroadScope {
		t.Fatalf("fine-grained probe = %+v", probe)
	}

	// A valid token without the fine-grained prefix (classic ghp_, legacy
	// hex, OAuth) is broad-scope: the wizard warns.
	for _, token := range []string{"ghp_classic", "0123456789abcdef0123456789abcdef01234567", "gho_oauth"} {
		probe = validateGitHubTokenAt(context.Background(), nil, token, srv2.URL)
		if probe.Rejected || probe.Unreachable || !probe.BroadScope {
			t.Fatalf("classic %q probe = %+v", token, probe)
		}
	}

	// A redirect must never be followed: the Authorization header would be
	// replayed to another host. It reports unreachable, not valid.
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/", http.StatusFound)
	}))
	defer srv3.Close()
	probe = validateGitHubTokenAt(context.Background(), srv3.Client(), "github_pat_x", srv3.URL)
	if !probe.Unreachable || probe.Rejected {
		t.Fatalf("redirect probe = %+v", probe)
	}

	// A 200 without a login (captive portal, HTML error page) is not a
	// validated token.
	srv4 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html>login</html>`)
	}))
	defer srv4.Close()
	probe = validateGitHubTokenAt(context.Background(), nil, "github_pat_x", srv4.URL)
	if !probe.Unreachable || probe.Rejected {
		t.Fatalf("non-user probe = %+v", probe)
	}
}

func TestStoreCredentialGitHubUsesTheGitHubProbe(t *testing.T) {
	dir := t.TempDir()
	called := ""
	w := SetupWizard{
		FS: DefaultFS, StateDir: dir,
		Store: func(context.Context) (SetupStore, error) { return &fakeSetupStore{}, nil },
		ValidateGitHub: func(_ context.Context, token string) CredentialProbe {
			called = token
			return CredentialProbe{Rejected: true, Detail: "HTTP 401"}
		},
	}
	probe, err := w.StoreCredential(context.Background(), CredentialGithub, "tok")
	if err != nil {
		t.Fatalf("rejection is a probe, not a hard error: %v", err)
	}
	if called != "tok" {
		t.Fatalf("the GitHub probe was not called with the token: %q", called)
	}
	if !probe.Rejected {
		t.Fatalf("probe = %+v", probe)
	}
}

func TestValidateOpenAICompatibleKeyRejectsRedirectsAndNonCatalogueBodies(t *testing.T) {
	// A redirect must never be followed: the Authorization header would be
	// replayed to another host. It reports unreachable, not valid.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/", http.StatusFound)
	}))
	defer srv.Close()
	probe := validateOpenAICompatibleKeyAt(context.Background(), srv.Client(), "k", srv.URL)
	if !probe.Unreachable || probe.Rejected {
		t.Fatalf("redirect probe = %+v", probe)
	}
	// A 200 with a non-catalogue body (captive portal, HTML error page) is
	// not a validated key.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html>login</html>")
	}))
	defer srv2.Close()
	probe = validateOpenAICompatibleKeyAt(context.Background(), nil, "k", srv2.URL)
	if !probe.Unreachable || probe.Rejected {
		t.Fatalf("non-catalogue probe = %+v", probe)
	}
	// A 200 with a real catalogue listing validates.
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
	}))
	defer srv3.Close()
	probe = validateOpenAICompatibleKeyAt(context.Background(), nil, "k", srv3.URL)
	if probe.Unreachable || probe.Rejected {
		t.Fatalf("catalogue probe = %+v", probe)
	}
}

func TestPreflightFatalWithoutKVM(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the /dev/kvm probe is Linux-specific")
	}
	if _, err := os.Stat("/dev/kvm"); err == nil {
		t.Skip("host has KVM; the fatal path cannot be exercised")
	}
	// An empty RuntimeHome forces the not-installed path, so the primitive
	// probe runs even when the developer machine has a real runtime.
	empty := t.TempDir()
	p := SetupPreflighter{RuntimeHome: empty}
	res := p.RunPreflight(context.Background())
	if res.VirtualizationOK {
		t.Fatalf("expected the missing KVM to be fatal: %+v", res)
	}
	if !stringsContainsLower(res.VirtualizationDetail, "/dev/kvm") {
		t.Fatalf("detail must name the missing primitive: %q", res.VirtualizationDetail)
	}
	if !res.Fatal {
		t.Fatal("a missing virtualization primitive must be fatal")
	}
}

func TestPreflightDiskProbeSeam(t *testing.T) {
	p := SetupPreflighter{
		Doctor: func(context.Context) (string, error) { return "KVM: available", nil },
		StatFS: func(string) (int64, error) { return 4 << 30, nil },
	}
	// Pretend the runtime is installed by pointing RuntimeHome at a dir
	// with a trusted marker; simpler: the doctor seam still runs only when
	// installed — use RuntimeHome to an empty dir (not installed) and check
	// the primitive path on this host, then assert disk.
	res := p.RunPreflight(context.Background())
	if !res.DiskOK || res.DiskFreeBytes != 4<<30 {
		t.Fatalf("disk = %+v", res)
	}
}

// strings helper for case-insensitive contains (test-only).
func stringsContainsLower(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// TestInstallRuntimeCompletesAndClearsJournal pins resumability: after a
// successful runtime install, the journal is removed; a failed install
// (injectable) leaves it for the retry to skip the credential prompts.
func TestInstallRuntimeCompletesAndClearsJournal(t *testing.T) {
	dir := t.TempDir()
	// Journal mid-flow: credential stored, identity saved.
	j := SetupJournal{Stage: StageCredential, CredentialKinds: []string{"openai-compatible"}, GitName: "N", GitEmail: "e"}
	if err := WriteSetupJournal(DefaultFS, dir, j); err != nil {
		t.Fatal(err)
	}
	fail := fmt.Errorf("download interrupted")
	w := SetupWizard{FS: DefaultFS, StateDir: dir, EnsureRuntime: func(context.Context) error { return fail }}
	if err := w.InstallRuntime(context.Background()); err == nil {
		t.Fatal("a failed install must surface its error")
	}
	// Journal survives the failure: the retry resumes without re-asking.
	if _, err := ReadSetupJournal(DefaultFS, dir); err != nil {
		t.Fatalf("journal must survive a failed install: %v", err)
	}
	w.EnsureRuntime = func(context.Context) error { return nil }
	if err := w.InstallRuntime(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(SetupJournalPath(dir)); !os.IsNotExist(err) {
		t.Fatal("a completed setup must remove the journal")
	}
}

func TestSetupSaveSettingsPersistsProviders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))

	providers, err := ResolveProviders([]ProviderSettings{DefaultProviderSettings()[0], {Kind: ProviderMistral, CredentialRef: "mistral:api.mistral.ai"}})
	if err != nil {
		t.Fatal(err)
	}
	w := SetupWizard{FS: DefaultFS, StateDir: t.TempDir()}
	models := []string{"openai-compatible/Qwen/Qwen3-Coder-30B-A3B-Instruct", "mistral/mistral-large-latest"}
	if err := w.SaveSettings("mistral/mistral-large-latest", models, true, providers, false, false); err != nil {
		t.Fatal(err)
	}
	path, err := UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	us, err := ReadUserSettings(DefaultFS, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(us.Providers) != 2 || us.Providers[1].Kind != ProviderMistral || us.Providers[1].CredentialRef != "mistral:api.mistral.ai" {
		t.Fatalf("providers = %+v", us.Providers)
	}
	if us.DefaultModel != "mistral/mistral-large-latest" || len(us.Models) != 2 {
		t.Fatalf("model settings = %q %v", us.DefaultModel, us.Models)
	}
	if us.Providers[0].BaseURL != DefaultOpenAICompatibleBaseURL {
		t.Fatalf("resolved platform endpoints must be persisted: %+v", us.Providers[0])
	}
}

func TestSetupSaveSettingsUsesStoredOpenAICompatibleBeforeEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	providers, err := ResolveProviders(DefaultProviderSettings())
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	hostRef := ProviderCredentialRef(providers[0])
	j := SetupJournal{SchemaVersion: 1, Stage: StageCredential, CredentialKinds: []string{hostRef}}
	if err := WriteSetupJournal(DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	w := SetupWizard{FS: DefaultFS, StateDir: stateDir}
	if err := w.SaveSettings("", nil, false, providers, false, false); err != nil {
		t.Fatal(err)
	}
	path, err := UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	us, err := ReadUserSettings(DefaultFS, path)
	if err != nil {
		t.Fatal(err)
	}
	if us.CredentialRef != hostRef {
		t.Fatalf("credentialRef = %q, want %q", us.CredentialRef, hostRef)
	}
	value, source, _, _, err := resolveProviderWith(func(context.Context, CredentialKind, string) (string, string, error) {
		return "stored-secret", "file", nil
	}, context.Background(), Config{APIKey: "environment-secret", CredentialRef: us.CredentialRef}, providers[0], "")
	if err != nil || value != "stored-secret" || source != bindingSourceStore {
		t.Fatalf("resolution = %q from %q, err %v; want the stored replacement", value, source, err)
	}
}

func TestSetupSaveSettingsKeepsLegacyStoreEntryOutOfCredentialRef(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	providers, err := ResolveProviders([]ProviderSettings{{
		Kind:    ProviderOpenAICompatible,
		Name:    "CustomAPI",
		BaseURL: "https://custom.example/v1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	// Rerunning setup with an existing custom provider using the legacy fixed
	// "openai-compatible" store entry records only that legacy kind in the journal.
	j := SetupJournal{SchemaVersion: 1, Stage: StageCredential, CredentialKinds: []string{string(CredentialOpenAICompatible)}}
	if err := WriteSetupJournal(DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	w := SetupWizard{FS: DefaultFS, StateDir: stateDir}
	if err := w.SaveSettings("", nil, false, providers, false, false); err != nil {
		t.Fatal(err)
	}
	path, err := UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	us, err := ReadUserSettings(DefaultFS, path)
	if err != nil {
		t.Fatal(err)
	}
	if us.CredentialRef != "" {
		t.Fatalf("legacy store entry was promoted to explicit credentialRef = %q, want empty", us.CredentialRef)
	}
	// Subsequent launches must still resolve the legacy store entry cleanly.
	value, source, _, _, err := resolveProviderWith(func(_ context.Context, kind CredentialKind, _ string) (string, string, error) {
		if kind == CredentialOpenAICompatible {
			return "legacy-stored-secret", "file", nil
		}
		return "", "", ErrCredentialNotFound
	}, context.Background(), Config{CredentialRef: us.CredentialRef}, providers[0], "")
	if err != nil || value != "legacy-stored-secret" || source != bindingSourceStore {
		t.Fatalf("legacy launch resolution failed: value=%q source=%q err=%v", value, source, err)
	}
}

func TestSetupSaveSettingsPreservesCustomCredentialRef(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	path, err := UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteUserSettings(DefaultFS, path, UserSettings{SchemaVersion: 1, CredentialRef: "work"}); err != nil {
		t.Fatal(err)
	}
	providers, err := ResolveProviders(DefaultProviderSettings())
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	j := SetupJournal{SchemaVersion: 1, Stage: StageCredential, CredentialKinds: []string{ProviderCredentialRef(providers[0])}}
	if err := WriteSetupJournal(DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	w := SetupWizard{FS: DefaultFS, StateDir: stateDir}
	if err := w.SaveSettings("", nil, false, providers, false, false); err != nil {
		t.Fatal(err)
	}
	us, err := ReadUserSettings(DefaultFS, path)
	if err != nil {
		t.Fatal(err)
	}
	if us.CredentialRef != "work" {
		t.Fatalf("custom credentialRef was replaced: %q", us.CredentialRef)
	}
}

func TestSetupSaveSettingsReplacesWhitespaceCredentialRef(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	path, err := UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteUserSettings(DefaultFS, path, UserSettings{SchemaVersion: 1, CredentialRef: " \t"}); err != nil {
		t.Fatal(err)
	}
	providers, err := ResolveProviders(DefaultProviderSettings())
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	hostRef := ProviderCredentialRef(providers[0])
	j := SetupJournal{SchemaVersion: 1, Stage: StageCredential, CredentialKinds: []string{hostRef}}
	if err := WriteSetupJournal(DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	w := SetupWizard{FS: DefaultFS, StateDir: stateDir}
	if err := w.SaveSettings("", nil, false, providers, false, false); err != nil {
		t.Fatal(err)
	}
	us, err := ReadUserSettings(DefaultFS, path)
	if err != nil {
		t.Fatal(err)
	}
	if us.CredentialRef != hostRef {
		t.Fatalf("whitespace credentialRef = %q, want %q so runtime cannot fall back to the environment", us.CredentialRef, hostRef)
	}
}

func TestSetupWizardRegeneratesLegacyV2UserSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("AppData", filepath.Join(home, "AppData"))

	path, err := UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// Legacy v2 settings.json must fail closed on normal ReadUserSettings, but
	// report incomplete in HasCompletedSetup and regenerate cleanly via setup.
	legacy := []byte(`{"schemaVersion":2,"defaultModel":"openai-compatible/gpt-4.1","gitName":"Legacy"}`)
	if err := os.WriteFile(path, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadUserSettings(DefaultFS, path); err == nil || !strings.Contains(err.Error(), "codebox setup") {
		t.Fatalf("ReadUserSettings on legacy v2 = %v, want ErrLegacySchema guidance", err)
	}
	stateDir := t.TempDir()
	done, err := HasCompletedSetup(DefaultFS, stateDir, path)
	if err != nil || done {
		t.Fatalf("HasCompletedSetup on legacy v2 = (%v, %v), want (false, nil)", done, err)
	}
	w := SetupWizard{FS: DefaultFS, StateDir: stateDir}
	if err := w.SaveIdentity("Ada Lovelace", "ada@example.test"); err != nil {
		t.Fatalf("SaveIdentity on legacy v2 failed: %v", err)
	}
	providers, err := ResolveProviders(DefaultProviderSettings())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SaveSettings("openai-compatible/gpt-4.1", []string{"openai-compatible/gpt-4.1"}, true, providers, false, true); err != nil {
		t.Fatalf("SaveSettings on legacy v2 failed: %v", err)
	}
	if err := w.CompleteSetup(); err != nil {
		t.Fatalf("CompleteSetup failed: %v", err)
	}
	if done, err := HasCompletedSetup(DefaultFS, stateDir, path); err != nil || !done {
		t.Fatalf("HasCompletedSetup after regeneration = (%v, %v), want (true, nil)", done, err)
	}
	us, err := ReadUserSettings(DefaultFS, path)
	if err != nil {
		t.Fatalf("regenerated v3 ReadUserSettings failed: %v", err)
	}
	if us.SchemaVersion != userSettingsSchemaVersion || us.GitName != "Ada Lovelace" || us.DefaultModel != "openai-compatible/gpt-4.1" {
		t.Fatalf("unexpected regenerated settings: %+v", us)
	}

	// Future schema versions and secret-bearing files must still fail closed.
	for _, bad := range []struct {
		name string
		body string
	}{
		{name: "future v4", body: `{"schemaVersion":4}`},
		{name: "legacy with secret field", body: `{"schemaVersion":2,"apiKey":"never"}`},
	} {
		t.Run(bad.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(bad.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := HasCompletedSetup(DefaultFS, stateDir, path); err == nil {
				t.Fatalf("HasCompletedSetup must still fail closed on %s", bad.name)
			}
			if err := w.SaveSettings("openai-compatible/gpt-4.1", []string{"openai-compatible/gpt-4.1"}, true, providers, false, true); err == nil {
				t.Fatalf("SaveSettings must still fail closed on %s", bad.name)
			}
		})
	}
}

func TestSetupPreflightAndProbesRenderLocales(t *testing.T) {
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv401.Close()

	srvRedirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/", http.StatusFound)
	}))
	defer srvRedirect.Close()

	srvHTML := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html>login</html>")
	}))
	defer srvHTML.Close()

	runPreflight := func() SetupPreflight {
		return (SetupPreflighter{
			RuntimeHome: t.TempDir(),
			StatFS:      func(string) (int64, error) { return 4 << 30, nil },
		}).RunPreflight(context.Background())
	}

	t.Run("en", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		if got := (RejectedCredentialError{Detail: "HTTP 401"}).Error(); got != "API key was rejected: HTTP 401" {
			t.Errorf("EN RejectedCredentialError = %q", got)
		}
		if probe := validateOpenAICompatibleKeyAt(context.Background(), nil, "k", srv401.URL); !probe.Rejected || !strings.Contains(probe.Detail, "key was not accepted") {
			t.Errorf("EN OpenAI 401 probe = %+v", probe)
		}
		if probe := validateOpenAICompatibleKeyAt(context.Background(), srvRedirect.Client(), "k", srvRedirect.URL); !probe.Unreachable || !strings.Contains(probe.Detail, "redirect not followed") {
			t.Errorf("EN OpenAI redirect probe = %+v", probe)
		}
		if probe := validateOpenAICompatibleKeyAt(context.Background(), nil, "k", srvHTML.URL); !probe.Unreachable || !strings.Contains(probe.Detail, "not a model catalog") {
			t.Errorf("EN OpenAI HTML probe = %+v", probe)
		}
		if probe := validateGitHubTokenAt(context.Background(), nil, "github_pat_x", srv401.URL); !probe.Rejected || !strings.Contains(probe.Detail, "token was not accepted") {
			t.Errorf("EN GitHub 401 probe = %+v", probe)
		}
		if probe := validateGitHubTokenAt(context.Background(), nil, "github_pat_x", srvHTML.URL); !probe.Unreachable || !strings.Contains(probe.Detail, "not a user object") {
			t.Errorf("EN GitHub HTML probe = %+v", probe)
		}

		res := runPreflight()
		switch runtime.GOOS {
		case "linux":
			if res.VirtualizationOK {
				if !strings.Contains(res.VirtualizationDetail, "present and accessible") {
					t.Errorf("EN Linux KVM OK detail = %q", res.VirtualizationDetail)
				}
			} else if !strings.Contains(res.VirtualizationDetail, "missing or inaccessible") && !strings.Contains(res.VirtualizationDetail, "kvm group") {
				t.Errorf("EN Linux KVM failure detail = %q", res.VirtualizationDetail)
			}
		case "darwin":
			if !strings.Contains(res.VirtualizationDetail, "Hypervisor.framework") {
				t.Errorf("EN Darwin detail = %q", res.VirtualizationDetail)
			}
		default:
			if !strings.Contains(res.VirtualizationDetail, "virtualization will be checked") {
				t.Errorf("EN default preflight detail = %q", res.VirtualizationDetail)
			}
		}
	})

	t.Run("fr", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		if got := (RejectedCredentialError{Detail: "HTTP 401"}).Error(); got != "la clé API a été refusée : HTTP 401" {
			t.Errorf("FR RejectedCredentialError = %q", got)
		}
		if probe := validateOpenAICompatibleKeyAt(context.Background(), nil, "k", srv401.URL); !probe.Rejected || !strings.Contains(probe.Detail, "la clé n'a pas été acceptée") {
			t.Errorf("FR OpenAI 401 probe = %+v", probe)
		}
		if probe := validateOpenAICompatibleKeyAt(context.Background(), srvRedirect.Client(), "k", srvRedirect.URL); !probe.Unreachable || !strings.Contains(probe.Detail, "redirection non suivie") {
			t.Errorf("FR OpenAI redirect probe = %+v", probe)
		}
		if probe := validateOpenAICompatibleKeyAt(context.Background(), nil, "k", srvHTML.URL); !probe.Unreachable || !strings.Contains(probe.Detail, "catalogue de modèles") {
			t.Errorf("FR OpenAI HTML probe = %+v", probe)
		}
		if probe := validateGitHubTokenAt(context.Background(), nil, "github_pat_x", srv401.URL); !probe.Rejected || !strings.Contains(probe.Detail, "le token n'a pas été accepté") {
			t.Errorf("FR GitHub 401 probe = %+v", probe)
		}
		if probe := validateGitHubTokenAt(context.Background(), nil, "github_pat_x", srvHTML.URL); !probe.Unreachable || !strings.Contains(probe.Detail, "n'est pas un utilisateur") {
			t.Errorf("FR GitHub HTML probe = %+v", probe)
		}

		res := runPreflight()
		switch runtime.GOOS {
		case "linux":
			if res.VirtualizationOK {
				if !strings.Contains(res.VirtualizationDetail, "présent et accessible") {
					t.Errorf("FR Linux KVM OK detail = %q", res.VirtualizationDetail)
				}
			} else if !strings.Contains(res.VirtualizationDetail, "absent ou inaccessible") && !strings.Contains(res.VirtualizationDetail, "groupe kvm") {
				t.Errorf("FR Linux KVM failure detail = %q", res.VirtualizationDetail)
			}
		case "darwin":
			if !strings.Contains(res.VirtualizationDetail, "Hypervisor") {
				t.Errorf("FR Darwin detail = %q", res.VirtualizationDetail)
			}
		default:
			if !strings.Contains(res.VirtualizationDetail, "la virtualisation sera vérifiée") {
				t.Errorf("FR default preflight detail = %q", res.VirtualizationDetail)
			}
		}
	})
}
