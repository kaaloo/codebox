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

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(done)
	}()

	code, runErr := run(args)
	os.Stdout = origStdout
	_ = w.Close()
	<-done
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
	// `config lang <code|auto>` switches the active locale before printing its
	// confirmation, so setting French confirms in French and setting English
	// confirms in English.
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

	// 2b. `config lang` reports persisted user preference.
	code, err, out = captureRunOutput(t, "config", "lang")
	if code != 0 || err != nil {
		t.Fatalf("config lang (saved fr) = (%d, %v), want (0, nil)", code, err)
	}
	if strings.TrimSpace(out) != "fr (user)" {
		t.Fatalf("config lang (saved fr) output = %q, want %q", strings.TrimSpace(out), "fr (user)")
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

	// 4b. Setting English via BCP-47 variant confirms in English.
	code, err, out = captureRunOutput(t, "config", "lang", "en-GB")
	if code != 0 || err != nil {
		t.Fatalf("config lang en-GB = (%d, %v), want (0, nil)", code, err)
	}
	if strings.TrimSpace(out) != "language: en" {
		t.Fatalf("config lang en-GB output = %q, want %q", strings.TrimSpace(out), "language: en")
	}

	// 5. `config lang auto` clears persisted language and falls back to OS locale (FR -> confirms in FR).
	t.Setenv("LANG", "fr_FR.UTF-8")
	code, err, out = captureRunOutput(t, "config", "lang", "auto")
	if code != 0 || err != nil {
		t.Fatalf("config lang auto (OS fr) = (%d, %v), want (0, nil)", code, err)
	}
	if strings.TrimSpace(out) != "langue : auto (fr, os)" {
		t.Fatalf("config lang auto (OS fr) output = %q, want %q", strings.TrimSpace(out), "langue : auto (fr, os)")
	}
	rawJSON, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if strings.Contains(string(rawJSON), `"language"`) {
		t.Fatalf("settings.json still contains language key after auto:\n%s", string(rawJSON))
	}

	// 5b. `config lang auto` without OS locale falls back to EN default and confirms in EN.
	t.Setenv("LANG", "")
	code, err, out = captureRunOutput(t, "config", "lang", "auto")
	if code != 0 || err != nil {
		t.Fatalf("config lang auto (default en) = (%d, %v), want (0, nil)", code, err)
	}
	if strings.TrimSpace(out) != "language: auto (en, default)" {
		t.Fatalf("config lang auto (default en) output = %q, want %q", strings.TrimSpace(out), "language: auto (en, default)")
	}

	// 6. Fail-closed rejections under English default.
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	for _, tc := range []struct {
		args        []string
		wantContain string
	}{
		{[]string{"--lang", "de", "config", "lang"}, "unsupported language"},
		{[]string{"--lang", "en", "--lang", "fr", "config", "lang"}, "Select exactly one language"},
		{[]string{"config", "lang", "de"}, "unsupported language"},
		{[]string{"config", "lang", "en", "fr"}, "Usage: codebox config lang"},
	} {
		code, err, _ = captureRunOutput(t, tc.args...)
		if code != 2 || err == nil || !strings.Contains(err.Error(), tc.wantContain) {
			t.Errorf("EN run(%v) = (%d, %v), want exit 2 containing %q", tc.args, code, err, tc.wantContain)
		}
	}

	// 7. Fail-closed rejections under French active locale.
	t.Run("french fail-closed errors", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)
		for _, tc := range []struct {
			args        []string
			wantContain string
		}{
			{[]string{"--lang", "de", "config", "lang"}, "langue non prise en charge"},
			{[]string{"--lang", "en", "--lang", "fr", "config", "lang"}, "Sélectionnez exactement une langue"},
			{[]string{"--lang", "fr", "config", "lang", "de"}, "langue non prise en charge"},
			{[]string{"--lang", "fr", "config", "lang", "en", "fr"}, "Usage : codebox config lang"},
		} {
			code, err, _ := captureRunOutput(t, tc.args...)
			if code != 2 || err == nil || !strings.Contains(err.Error(), tc.wantContain) {
				t.Errorf("FR run(%v) = (%d, %v), want exit 2 containing %q", tc.args, code, err, tc.wantContain)
			}
		}
	})

	// 8. Invalid CODEBOX_LANG fails closed in English default and French locale.
	t.Setenv(i18n.EnvLang, "es")
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	code, err, _ = captureRunOutput(t, "config", "lang")
	if code != 2 || err == nil || !strings.Contains(err.Error(), "unsupported language") {
		t.Errorf("invalid CODEBOX_LANG (EN) = (%d, %v), want exit 2 with English error", code, err)
	}
	i18ntest.UseLocale(t, i18n.LocaleFrench)
	code, err, _ = captureRunOutput(t, "config", "lang")
	if code != 2 || err == nil || !strings.Contains(err.Error(), "langue non prise en charge") {
		t.Errorf("invalid CODEBOX_LANG (FR) = (%d, %v), want exit 2 with French error", code, err)
	}
}

func TestUsageAndConfigSubcommandsRenderENAndFR(t *testing.T) {
	setupTestEnv(t)
	i18ntest.ClearLocaleEnv(t)
	i18ntest.UseLocale(t, i18n.LocaleEnglish)

	code, err, enUsage := captureRunOutput(t, "--lang", "en", "help")
	if code != 0 || err != nil {
		t.Fatalf("run(--lang en help) = (%d, %v), want (0, nil)", code, err)
	}
	for _, want := range []string{
		"codebox — manage the isolated coding sandbox",
		"Commands:",
		"Plugin selection (runtime, agent, credential store):",
		"Isolation:",
	} {
		if !strings.Contains(enUsage, want) {
			t.Errorf("EN usage missing %q:\n%s", want, enUsage)
		}
	}

	code, err, frUsage := captureRunOutput(t, "--lang", "fr", "help")
	if code != 0 || err != nil {
		t.Fatalf("run(--lang fr help) = (%d, %v), want (0, nil)", code, err)
	}
	for _, want := range []string{
		"codebox — gérer la sandbox de codage isolée",
		"Commandes :",
		"Sélection des plugins (runtime, agent, trousseau) :",
		"Isolation :",
	} {
		if !strings.Contains(frUsage, want) {
			t.Errorf("FR usage missing %q:\n%s", want, frUsage)
		}
	}

	code, err, _ = captureRunOutput(t, "--lang", "en", "config", "bogus")
	if code != 2 || err == nil || !strings.Contains(err.Error(), "Unknown config command: bogus") {
		t.Errorf("EN unknown config subcmd = (%d, %v)", code, err)
	}
	code, err, _ = captureRunOutput(t, "--lang", "fr", "config", "bogus")
	if code != 2 || err == nil || !strings.Contains(err.Error(), "Commande config inconnue : bogus") {
		t.Errorf("FR unknown config subcmd = (%d, %v)", code, err)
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
	if code != 2 || err == nil || !strings.Contains(err.Error(), "unsupported language") {
		t.Fatalf("run(version) with invalid saved language = (%d, %v), want exit 2 with unsupported language error", code, err)
	}

	// An explicit higher-priority --lang override still wins over settings.json.
	code, err, _ = captureRunOutput(t, "--lang", "en", "version")
	if code != 0 || err != nil {
		t.Fatalf("run(--lang en version) with invalid saved language = (%d, %v), want (0, nil)", code, err)
	}
}

func TestParseErrorsRespectResolvedLocale(t *testing.T) {
	t.Run("explicit --lang before broken flag", func(t *testing.T) {
		setupTestEnv(t)
		i18ntest.ClearLocaleEnv(t)
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		code, err, _ := captureRunOutput(t, "--lang", "fr", "--runtime")
		if code != 2 || err == nil || !strings.Contains(err.Error(), "--runtime exige un identifiant de runtime") {
			t.Fatalf("run(--lang fr --runtime) = (%d, %v), want exit 2 with French missing-runtime error", code, err)
		}
	})

	t.Run("explicit --lang after broken flag and = variant", func(t *testing.T) {
		setupTestEnv(t)
		i18ntest.ClearLocaleEnv(t)
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		for _, args := range [][]string{
			{"--runtime", "--lang", "fr"},
			{"--lang=fr-CA", "--runtime"},
			{"--runtime", "config", "--lang", "fr", "--bogus"},
		} {
			i18n.SetLocale(i18n.LocaleEnglish)
			code, err, _ := captureRunOutput(t, args...)
			if code != 2 || err == nil {
				t.Fatalf("run(%v) = (%d, %v), want exit 2 error", args, code, err)
			}
			want := "--runtime exige un identifiant de runtime"
			if args[len(args)-1] == "--bogus" {
				want = "Argument inconnu : --bogus"
			}
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("run(%v) = %q, want substring %q", args, err.Error(), want)
			}
		}
	})

	t.Run("CODEBOX_LANG env applies to parser errors", func(t *testing.T) {
		setupTestEnv(t)
		i18ntest.ClearLocaleEnv(t)
		i18ntest.UseLocale(t, i18n.LocaleEnglish)
		t.Setenv(i18n.EnvLang, "fr")

		code, err, _ := captureRunOutput(t, "--runtime")
		if code != 2 || err == nil || !strings.Contains(err.Error(), "--runtime exige un identifiant de runtime") {
			t.Fatalf("CODEBOX_LANG=fr run(--runtime) = (%d, %v), want exit 2 with French error", code, err)
		}

		// Higher-priority --lang en still overrides CODEBOX_LANG=fr.
		code, err, _ = captureRunOutput(t, "--lang", "en", "--runtime")
		if code != 2 || err == nil || !strings.Contains(err.Error(), "--runtime requires a runtime ID") {
			t.Fatalf("CODEBOX_LANG=fr run(--lang en --runtime) = (%d, %v), want exit 2 with English error", code, err)
		}
	})

	t.Run("saved user language applies to parser and fail-closed locale errors", func(t *testing.T) {
		_, settingsPath := setupTestEnv(t)
		i18ntest.ClearLocaleEnv(t)
		i18ntest.UseLocale(t, i18n.LocaleEnglish)
		if err := core.WriteUserSettings(settingsPath, core.UserSettings{
			SchemaVersion: core.UserSettingsSchemaVersion,
			Language:      "fr",
		}); err != nil {
			t.Fatalf("WriteUserSettings: %v", err)
		}

		for _, tc := range []struct {
			args        []string
			wantContain string
		}{
			{[]string{"--runtime"}, "--runtime exige un identifiant de runtime"},
			{[]string{"--lang"}, "--lang exige une langue"},
			{[]string{"--lang", "en", "--lang", "fr", "--runtime"}, "Sélectionnez exactement une langue"},
			{[]string{"--lang", "de", "version"}, "langue non prise en charge"},
			{[]string{"--lang", "en", "--runtime"}, "--runtime requires a runtime ID"},
		} {
			i18n.SetLocale(i18n.LocaleEnglish)
			code, err, _ := captureRunOutput(t, tc.args...)
			if code != 2 || err == nil || !strings.Contains(err.Error(), tc.wantContain) {
				t.Errorf("saved fr run(%v) = (%d, %v), want exit 2 containing %q", tc.args, code, err, tc.wantContain)
			}
		}
	})

	t.Run("OS locale applies to parser errors and does not leak across runs", func(t *testing.T) {
		setupTestEnv(t)
		i18ntest.ClearLocaleEnv(t)
		i18ntest.UseLocale(t, i18n.LocaleEnglish)
		t.Setenv("LANG", "fr_FR.UTF-8")

		code, err, _ := captureRunOutput(t, "--runtime")
		if code != 2 || err == nil || !strings.Contains(err.Error(), "--runtime exige un identifiant de runtime") {
			t.Fatalf("LANG=fr_FR.UTF-8 run(--runtime) = (%d, %v), want exit 2 with French error", code, err)
		}

		// Clearing LANG on a subsequent invocation must revert to English default
		// rather than keeping the previous run's French locale.
		t.Setenv("LANG", "")
		code, err, _ = captureRunOutput(t, "--runtime")
		if code != 2 || err == nil || !strings.Contains(err.Error(), "--runtime requires a runtime ID") {
			t.Fatalf("cleared LANG run(--runtime) = (%d, %v), want exit 2 with English default error", code, err)
		}
	})

	t.Run("subcommand args do not leak as global --lang and explicit --lang overrides invalid settings", func(t *testing.T) {
		_, settingsPath := setupTestEnv(t)
		i18ntest.ClearLocaleEnv(t)
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		// --lang after `config` belongs to the config subcommand, not top-level argv.
		code, err, _ := captureRunOutput(t, "config", "--lang", "fr")
		if code != 2 || err == nil || !strings.Contains(err.Error(), "Unknown config command: --lang") {
			t.Fatalf("run(config --lang fr) = (%d, %v), want English unknown config command error", code, err)
		}

		// Explicit --lang fr still overrides an invalid saved settings.json language on parse errors.
		if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settingsPath, []byte(`{"schemaVersion":3,"language":"de"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		i18n.SetLocale(i18n.LocaleEnglish)
		code, err, _ = captureRunOutput(t, "--lang", "fr", "--runtime")
		if code != 2 || err == nil || !strings.Contains(err.Error(), "--runtime exige un identifiant de runtime") {
			t.Fatalf("invalid saved lang + run(--lang fr --runtime) = (%d, %v), want French missing-runtime error", code, err)
		}
	})
}
