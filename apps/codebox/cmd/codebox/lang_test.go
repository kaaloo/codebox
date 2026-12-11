package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func captureRunOutput(t *testing.T, args ...string) (int, error, string) {
	t.Helper()
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = origStdout }()

	code, runErr := run(args)
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return code, runErr, buf.String()
}

func TestConfigLangAndLocalePrecedenceCLI(t *testing.T) {
	_, settingsPath := setupTestEnv(t)
	i18ntest.ClearLocaleEnv(t)
	i18ntest.UseLocale(t, i18n.LocaleEnglish)

	// Seed an existing v3 settings file to verify `config lang` preserves sibling fields.
	if err := core.WriteUserSettings(settingsPath, core.UserSettings{
		SchemaVersion: core.UserSettingsSchemaVersion,
		Git:           core.GitIdentity{Name: "Ada", Email: "ada@example.test"},
	}); err != nil {
		t.Fatalf("seed settings.json: %v", err)
	}

	// 1. Default without overrides resolves to en (default).
	code, err, out := captureRunOutput(t, "config", "lang")
	if code != 0 || err != nil {
		t.Fatalf("config lang = (%d, %v), want (0, nil)", code, err)
	}
	if strings.TrimSpace(out) != "en (default)" {
		t.Fatalf("config lang output = %q, want %q", strings.TrimSpace(out), "en (default)")
	}
	if got := i18n.ActiveCode(); got != "en" {
		t.Fatalf("ActiveCode = %q, want en", got)
	}

	// 2. Persist French via BCP-47 variant (canonicalized to "fr") and verify sibling fields survive.
	code, err, out = captureRunOutput(t, "config", "lang", "fr-CA")
	if code != 0 || err != nil {
		t.Fatalf("config lang fr-CA = (%d, %v), want (0, nil)", code, err)
	}
	if strings.TrimSpace(out) != "langue : fr" {
		t.Fatalf("config lang fr-CA output = %q, want %q", strings.TrimSpace(out), "langue : fr")
	}
	us, err := core.ReadUserSettings(settingsPath)
	if err != nil {
		t.Fatalf("ReadUserSettings: %v", err)
	}
	if us.Language != "fr" {
		t.Fatalf("persisted Language = %q, want fr", us.Language)
	}
	if us.Git.Name != "Ada" || us.Git.Email != "ada@example.test" {
		t.Fatalf("config lang clobbered Git identity: %+v", us.Git)
	}

	// 3. `config explain` reflects saved user language.
	code, err, out = captureRunOutput(t, "config", "explain")
	if code != 0 || err != nil {
		t.Fatalf("config explain = (%d, %v), want (0, nil)", code, err)
	}
	if !strings.Contains(out, "language") || !strings.Contains(out, "user") || !strings.Contains(out, "fr") {
		t.Fatalf("config explain missing saved language row:\n%s", out)
	}
	if got := i18n.ActiveCode(); got != "fr" {
		t.Fatalf("ActiveCode after saved fr = %q, want fr", got)
	}

	// 4. Global --lang flag overrides saved settings and updates ActiveCode.
	code, err, out = captureRunOutput(t, "--lang", "en", "config", "explain")
	if code != 0 || err != nil {
		t.Fatalf("--lang en config explain = (%d, %v), want (0, nil)", code, err)
	}
	if got := i18n.ActiveCode(); got != "en" {
		t.Fatalf("ActiveCode after --lang en = %q, want en", got)
	}
	foundFlagRow := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "language") && strings.Contains(line, "flag") && strings.HasSuffix(strings.TrimSpace(line), "en") {
			foundFlagRow = true
		}
	}
	if !foundFlagRow {
		t.Fatalf("expected language flag en row in config explain:\n%s", out)
	}

	// 5. `config lang auto` clears persisted language and falls back to OS locale.
	t.Setenv("LANG", "fr_FR.UTF-8")
	code, err, out = captureRunOutput(t, "config", "lang", "auto")
	if code != 0 || err != nil {
		t.Fatalf("config lang auto = (%d, %v), want (0, nil)", code, err)
	}
	if strings.TrimSpace(out) != "langue : auto (fr, os)" {
		t.Fatalf("config lang auto output = %q, want %q", strings.TrimSpace(out), "langue : auto (fr, os)")
	}
	rawJSON, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if strings.Contains(string(rawJSON), `"language"`) {
		t.Fatalf("settings.json still contains language key after auto:\n%s", string(rawJSON))
	}

	// 6. Fail-closed rejections (French errors matching Layer 1 AGENTS.md policy).
	for _, tc := range []struct {
		args        []string
		wantContain string
	}{
		{[]string{"--lang", "de", "config", "lang"}, "langue non prise en charge"},
		{[]string{"--lang", "en", "--lang", "fr", "config", "lang"}, "exactement une langue"},
		{[]string{"config", "lang", "de"}, "langue non prise en charge"},
		{[]string{"config", "lang", "en", "fr"}, "Usage : codebox config lang"},
	} {
		code, err, _ = captureRunOutput(t, tc.args...)
		if code != 2 || err == nil || !strings.Contains(err.Error(), tc.wantContain) {
			t.Errorf("run(%v) = (%d, %v), want exit 2 containing %q", tc.args, code, err, tc.wantContain)
		}
	}

	t.Setenv(i18n.EnvLang, "es")
	code, err, _ = captureRunOutput(t, "config", "lang")
	if code != 2 || err == nil || !strings.Contains(err.Error(), "langue non prise en charge") {
		t.Errorf("invalid CODEBOX_LANG = (%d, %v), want exit 2 with French error", code, err)
	}
}

type customLangTestRuntime struct {
	plugins.RuntimePlugin
}

func (customLangTestRuntime) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: "custom-rt", DisplayName: "Custom RT"}
}

func (customLangTestRuntime) Capabilities() plugins.RuntimeCapabilities {
	return plugins.RuntimeCapabilities{
		WorkspaceMode:   plugins.WorkspaceSealed,
		SecretTransport: plugins.SecretTransportProxy,
	}
}

func (customLangTestRuntime) ConfigFields() []plugins.FieldSpec {
	return []plugins.FieldSpec{
		{Key: "endpoint", Label: "Endpoint", Kind: plugins.FieldString, EnvVar: "TEST_CUSTOM_RT_ENDPOINT"},
	}
}

func TestBuildCoreRuntimeConfigsPreservesRuntimeConfigWhenCodeboxLangOverridden(t *testing.T) {
	_, _ = setupTestEnv(t)
	i18ntest.UseLocale(t, i18n.LocaleEnglish)

	// Simulate an invalid ambient CODEBOX_LANG that was overridden at startup
	// via `--lang en` (so ActiveLocale is valid English).
	t.Setenv(i18n.EnvLang, "invalid-lang")
	t.Setenv("TEST_CUSTOM_RT_ENDPOINT", "https://runtime.example.test")

	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatalf("newPluginRegistry: %v", err)
	}
	if err := reg.RegisterRuntime(customLangTestRuntime{}); err != nil {
		t.Fatalf("RegisterRuntime: %v", err)
	}

	configs := buildCoreRuntimeConfigs(reg, codebox.Config{}, "", "")
	raw, ok := configs["custom-rt"]
	if !ok {
		t.Fatalf("custom-rt config was dropped when CODEBOX_LANG was invalid despite valid active locale; got keys %v", configs)
	}
	if !strings.Contains(string(raw), "https://runtime.example.test") {
		t.Fatalf("custom-rt config = %s, want endpoint preserved", string(raw))
	}
}

func TestStartupFailsClosedOnInvalidSavedLanguage(t *testing.T) {
	_, settingsPath := setupTestEnv(t)
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte(`{"schemaVersion":3,"language":"de"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Without a higher-priority --lang or CODEBOX_LANG override, startup must
	// fail closed on an invalid explicit saved language rather than falling back.
	code, err, _ := captureRunOutput(t, "version")
	if code != 2 || err == nil || !strings.Contains(err.Error(), "langue non prise en charge") {
		t.Fatalf("run(version) with invalid saved language = (%d, %v), want exit 2 with French language error", code, err)
	}

	// An explicit higher-priority --lang override still wins over settings.json.
	code, err, _ = captureRunOutput(t, "--lang", "en", "version")
	if code != 0 || err != nil {
		t.Fatalf("run(--lang en version) with invalid saved language = (%d, %v), want (0, nil)", code, err)
	}
}
