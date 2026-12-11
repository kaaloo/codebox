package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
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
	if strings.TrimSpace(out) != "language: fr" {
		t.Fatalf("config lang fr-CA output = %q, want %q", strings.TrimSpace(out), "language: fr")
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
	if strings.TrimSpace(out) != "language: auto (fr, os)" {
		t.Fatalf("config lang auto output = %q, want %q", strings.TrimSpace(out), "language: auto (fr, os)")
	}
	rawJSON, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if strings.Contains(string(rawJSON), `"language"`) {
		t.Fatalf("settings.json still contains language key after auto:\n%s", string(rawJSON))
	}

	// 6. Fail-closed rejections.
	for _, badArgs := range [][]string{
		{"--lang", "de", "config", "lang"},
		{"--lang", "en", "--lang", "fr", "config", "lang"},
		{"config", "lang", "de"},
		{"config", "lang", "en", "fr"},
	} {
		code, err, _ = captureRunOutput(t, badArgs...)
		if code != 2 || err == nil {
			t.Errorf("run(%v) = (%d, %v), want exit 2 and error", badArgs, code, err)
		}
	}

	t.Setenv(i18n.EnvLang, "es")
	code, err, _ = captureRunOutput(t, "config", "lang")
	if code != 2 || err == nil {
		t.Errorf("invalid CODEBOX_LANG = (%d, %v), want exit 2 and error", code, err)
	}
}
