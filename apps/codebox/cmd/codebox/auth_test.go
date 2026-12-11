package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
)

// CLI auth tests (P08): argument parsing and dispatch. Store behavior is
// covered by the internal package's tests; these pin the CLI surface.

func TestParseArgsAuthCapturesSubcommand(t *testing.T) {
	p, err := parseArgs([]string{"auth", "add", "--stdin"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if p.action != "auth" {
		t.Fatalf("action = %q, want auth", p.action)
	}
	if strings.Join(p.authArgs, " ") != "add --stdin" {
		t.Fatalf("authArgs = %v", p.authArgs)
	}
}

func TestParseArgsAuthStandalone(t *testing.T) {
	p, err := parseArgs([]string{"auth"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if p.action != "auth" || len(p.authArgs) != 0 {
		t.Fatalf("parsed = %+v", p)
	}
}

func TestParseAuthArgsDefaultsAndRejects(t *testing.T) {
	kind, stdin, fallback, err := parseAuthArgs(nil)
	if err != nil || kind != codebox.CredentialOpenAICompatible || stdin || fallback {
		t.Fatalf("defaults = %q, %v, %v, %v", kind, stdin, fallback, err)
	}
	if _, _, _, err := parseAuthArgs([]string{"gitlab"}); err == nil {
		t.Fatal("unknown kind accepted")
	}
	for _, known := range []string{"openai-compatible", "mistral", "github", "context7"} {
		kind, _, _, err := parseAuthArgs([]string{known})
		if err != nil || kind != codebox.CredentialKind(known) {
			t.Fatalf("known kind %q: %q, %v", known, kind, err)
		}
	}
	for _, ref := range []string{"mistral:api.mistral.ai", "openai-compatible:openrouter.ai"} {
		kind, _, _, err := parseAuthArgs([]string{ref})
		if err != nil || kind != codebox.CredentialKind(ref) {
			t.Fatalf("provider reference %q: %q, %v", ref, kind, err)
		}
	}
	for _, invalid := range []string{"mistral@api.mistral.ai", "other:api.example.com", "mistral:api.mistral.ai:443"} {
		if _, _, _, err := parseAuthArgs([]string{invalid}); err == nil {
			t.Fatalf("malformed provider reference %q accepted", invalid)
		}
	}
	if _, _, _, err := parseAuthArgs([]string{"openai-compatible", "--stdin", "--fallback"}); err != nil {
		t.Fatalf("valid flags: %v", err)
	}
	kind, stdin, fallback, storeID, err := parseAuthArgsWithStore([]string{"github", "--stdin", "--credential-store", "file"}, "")
	if err != nil || kind != codebox.CredentialGithub || !stdin || !fallback || storeID != "file" {
		t.Fatalf("--credential-store file = %q, %v, %v, %q, %v", kind, stdin, fallback, storeID, err)
	}
	if _, _, _, _, err := parseAuthArgsWithStore([]string{"github", "--credential-store=nonexistent"}, ""); err == nil {
		t.Fatal("unknown --credential-store accepted")
	}
	if _, _, _, _, err := parseAuthArgsWithStore([]string{"github", "--fallback", "--credential-store", "secret-service"}, ""); err == nil {
		t.Fatal("conflicting --fallback and non-file --credential-store accepted")
	}
}

func TestResolveCredentialRefForAuthUsesOpenAICompatibleProviderReference(t *testing.T) {
	setupTestEnv(t)
	root := t.TempDir()
	t.Chdir(root)
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), codebox.ProjectManifest{
		Providers: []codebox.ProviderSettings{{
			Kind:          codebox.ProviderOpenAICompatible,
			Name:          "OpenRouter",
			BaseURL:       "https://openrouter.ai/api/v1",
			CredentialRef: "openai-compatible:openrouter.ai",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{CredentialRef: "legacy-user"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEBOX_CREDENTIAL_REF", "")
	if got := resolveCredentialRefForAuth(); got != "openai-compatible:openrouter.ai" {
		t.Fatalf("provider reference was not visible to auth: %q", got)
	}
	t.Setenv("CODEBOX_CREDENTIAL_REF", "openai-compatible:api.openai.com")
	if got := resolveCredentialRefForAuth(); got != "openai-compatible:api.openai.com" {
		t.Fatalf("environment precedence changed: %q", got)
	}
}

func TestAuthCmdUnknownSubcommand(t *testing.T) {
	code, err := authCmd([]string{"list"})
	if code != 2 || err == nil {
		t.Fatalf("code = %d, err = %v; want 2, error", code, err)
	}
}

func TestAuthCmdUsage(t *testing.T) {
	code, err := authCmd(nil)
	if code != 2 || err != nil {
		t.Fatalf("code = %d, err = %v; want 2, nil", code, err)
	}
}

func TestAuthAddFallbackCreatesStoreOnlyAfterNonemptySecret(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the CLI path test uses XDG/HOME credential directories")
	}
	home := t.TempDir()
	config := t.TempDir()
	state := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("APPDATA", config)

	store, err := codebox.ConsentFileStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(store.Path); !os.IsNotExist(err) {
		t.Fatalf("precondition: fallback store already exists: %v", err)
	}
	withAuthTestStdin(t, "\n")
	if code, err := authAddCmd([]string{"github", "--stdin", "--fallback"}); code != 1 || err == nil {
		t.Fatalf("empty fallback credential: code=%d err=%v", code, err)
	}
	if _, err := os.Stat(store.Path); !os.IsNotExist(err) {
		t.Fatalf("empty input created the fallback store: %v", err)
	}

	const testValue = "not-a-real-github-token"
	withAuthTestStdin(t, testValue+"\n")
	if code, err := authAddCmd([]string{"github", "--stdin", "--fallback"}); code != 0 || err != nil {
		t.Fatalf("first explicit fallback write: code=%d err=%v", code, err)
	}
	got, err := store.Get(context.Background(), codebox.CredentialGithub)
	if err != nil || got != testValue {
		t.Fatalf("stored test value = %q, err=%v", got, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(store.Path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("fallback store mode = %o, want 0600", info.Mode().Perm())
		}
	}
	// The write records the store it used, so a later start reads the value
	// back from the file instead of probing a native adapter that may be
	// unreachable (#201).
	if recorded := codebox.RecordedCredentialStoreForKind(codebox.DefaultStateDir(), codebox.CredentialGithub); recorded != "file" {
		t.Fatalf("recorded store = %q, want file", recorded)
	}
}

// TestAuthUseFallbackRecordsAnExistingValue covers the migration path: a host
// that stored with --fallback before the store choice was recorded can declare
// it without re-entering a secret it cannot read back.
func TestAuthUseFallbackRecordsAnExistingValue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the CLI path test uses XDG/HOME credential directories")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())

	// Nothing stored yet: recording would pin a store that holds nothing, so it
	// must refuse and leave no record.
	if code, err := authUseFallbackCmd([]string{"openai-compatible"}); code != 1 || err == nil {
		t.Fatalf("no stored value: code=%d err=%v", code, err)
	}
	if recorded := codebox.RecordedCredentialStoreForKind(codebox.DefaultStateDir(), codebox.CredentialOpenAICompatible); recorded != "" {
		t.Fatalf("a refused command recorded %q", recorded)
	}

	store, err := codebox.ConsentFileStore()
	if err != nil {
		t.Fatal(err)
	}
	const testValue = "not-a-real-openai-compat-key"
	if err := store.Put(context.Background(), codebox.CredentialOpenAICompatible, testValue); err != nil {
		t.Fatal(err)
	}
	if code, err := authUseFallbackCmd([]string{"openai-compatible"}); code != 0 || err != nil {
		t.Fatalf("record existing fallback value: code=%d err=%v", code, err)
	}
	if recorded := codebox.RecordedCredentialStoreForKind(codebox.DefaultStateDir(), codebox.CredentialOpenAICompatible); recorded != "file" {
		t.Fatalf("recorded store = %q, want file", recorded)
	}
	// Recording must not read or rewrite the value.
	got, err := store.Get(context.Background(), codebox.CredentialOpenAICompatible)
	if err != nil || got != testValue {
		t.Fatalf("the stored value changed: %q, %v", got, err)
	}
}

// TestAuthStatusReportsTheRecordedStore covers the user-visible half of #201: a
// host that stored with --fallback must be able to see which store a start will
// read from, including when the fallback file was never created (the early
// return that the record display has to survive).
func TestAuthStatusReportsTheRecordedStore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the CLI path test uses XDG/HOME credential directories")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())

	if code, err := authStatusCmd(); code != 0 || err != nil {
		t.Fatalf("status with no record: code=%d err=%v", code, err)
	}
	if err := codebox.RecordCredentialStore(codebox.DefaultStateDir(), codebox.CredentialOpenAICompatible, "file"); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if code, err := authStatusCmd(); code != 0 || err != nil {
			t.Fatalf("status: code=%d err=%v", code, err)
		}
	})
	if !strings.Contains(out, "openai-compatible: read from the file store") {
		t.Fatalf("status did not report the recorded store:\n%s", out)
	}
	t.Run("french", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)
		frOut := captureStdout(t, func() {
			if code, err := authStatusCmd(); code != 0 || err != nil {
				t.Fatalf("status (fr): code=%d err=%v", code, err)
			}
		})
		if !strings.Contains(frOut, "openai-compatible : lu depuis le magasin file") {
			t.Fatalf("french status did not report the recorded store:\n%s", frOut)
		}
	})
}

func withAuthTestStdin(t *testing.T, input string) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, input); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	previous := os.Stdin
	os.Stdin = reader
	t.Cleanup(func() {
		os.Stdin = previous
		_ = reader.Close()
	})
}

func TestAuthAndLaunchHonorConfiguredFileCredentialStorePath(t *testing.T) {
	_, settingsPath := setupTestEnv(t)
	t.Setenv("CODEBOX_CREDENTIAL_STORE", "")
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "")

	customPath := filepath.Join(t.TempDir(), "custom-creds.json")
	cfgJSON, err := json.Marshal(map[string]string{"path": customPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion:         3,
		CredentialStore:       "file",
		CredentialStoreConfig: cfgJSON,
	}); err != nil {
		t.Fatal(err)
	}

	// authStoreFor must open and write to customPath, leaving the default path untouched.
	store, storeKind, err := authStoreFor("", false)
	if err != nil || storeKind != "file" {
		t.Fatalf("authStoreFor = (%v, %q, %v), want file store", store, storeKind, err)
	}
	const wantSecret = "custom-path-secret-value"
	if err := store.Put(context.Background(), codebox.CredentialOpenAICompatible, wantSecret); err != nil {
		t.Fatalf("store.Put: %v", err)
	}
	if _, err := os.Stat(customPath); err != nil {
		t.Fatalf("custom credential file was not created at %s: %v", customPath, err)
	}
	defaultDir, err := codebox.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(defaultDir, "credentials.json")); !os.IsNotExist(err) {
		t.Fatalf("default credentials.json must not be created when custom path is configured, stat err=%v", err)
	}

	// Launch-time credential resolution (ResolveProviderKey with CredentialStore: "file")
	// must read from customPath.
	providers, err := codebox.ResolveProviders(nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := codebox.ResolveProviderKey(context.Background(), codebox.Config{CredentialStore: "file"}, providers[0])
	if err != nil || got != wantSecret {
		t.Fatalf("ResolveProviderKey(file) = (%q, %v), want (%q, nil)", got, err, wantSecret)
	}

	// Removing from the configured file store must delete from customPath.
	if err := store.Remove(context.Background(), codebox.CredentialOpenAICompatible); err != nil {
		t.Fatalf("store.Remove: %v", err)
	}
	if _, err := codebox.ResolveProviderKey(context.Background(), codebox.Config{CredentialStore: "file"}, providers[0]); err == nil {
		t.Fatal("credential must be absent after removal from configured custom file store")
	}
}
