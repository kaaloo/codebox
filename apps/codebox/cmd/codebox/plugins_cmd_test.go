package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func TestParseArgsPluginsSubcommand(t *testing.T) {
	t.Parallel()

	p, err := parseArgs([]string{"plugins", "--json"})
	if err != nil {
		t.Fatalf("parseArgs(plugins --json): %v", err)
	}
	if p.action != "plugins" || len(p.pluginsArgs) != 1 || p.pluginsArgs[0] != "--json" {
		t.Fatalf("unexpected parsedArgs: %+v", p)
	}

	p2, err := parseArgs([]string{"plugins"})
	if err != nil {
		t.Fatalf("parseArgs(plugins): %v", err)
	}
	if p2.action != "plugins" || len(p2.pluginsArgs) != 0 {
		t.Fatalf("unexpected parsedArgs: %+v", p2)
	}
}

func TestWritePluginsReportTextAndJSON(t *testing.T) {
	t.Parallel()

	// 1. Real host registry: every axis is populated and has a default.
	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatalf("newPluginRegistry(): %v", err)
	}

	var textBuf bytes.Buffer
	code, err := writePluginsReport(&textBuf, reg, false)
	if err != nil || code != 0 {
		t.Fatalf("writePluginsReport(text) = (%d, %v)", code, err)
	}
	text := textBuf.String()
	for _, want := range []string{
		"Compiled-in plugins (platform: " + reg.GOOS() + ")",
		"Runtimes:",
		"Agents:",
		"Inference providers:",
		"Credential stores:",
		"Project secret sources:",
		"[default]",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text report missing %q:\n%s", want, text)
		}
	}

	var jsonBuf bytes.Buffer
	code, err = writePluginsReport(&jsonBuf, reg, true)
	if err != nil || code != 0 {
		t.Fatalf("writePluginsReport(json) = (%d, %v)", code, err)
	}
	var report PluginsReport
	if err := json.Unmarshal(jsonBuf.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal plugins JSON: %v\n%s", err, jsonBuf.String())
	}
	if report.GOOS != reg.GOOS() {
		t.Errorf("report.GOOS = %q, want %q", report.GOOS, reg.GOOS())
	}
	if len(report.Runtimes) == 0 || len(report.Agents) == 0 || len(report.Providers) == 0 || len(report.CredentialStores) == 0 || len(report.SecretSources) == 0 {
		t.Fatalf("expected non-empty plugin inventory across all 5 axes: %+v", report)
	}

	// 2. Simulated foreign OS: OS-restricted native stores become unsupported and
	// the cross-platform file store becomes the fallback default.
	foreignReg, err := newPluginRegistry(plugins.WithGOOS("plan9"))
	if err != nil {
		t.Fatalf("newPluginRegistry(plan9): %v", err)
	}
	var foreignText bytes.Buffer
	if code, err := writePluginsReport(&foreignText, foreignReg, false); err != nil || code != 0 {
		t.Fatalf("writePluginsReport(plan9 text) = (%d, %v)", code, err)
	}
	if !strings.Contains(foreignText.String(), "unsupported on plan9") {
		t.Errorf("expected unsupported-OS notice for plan9:\n%s", foreignText.String())
	}
	foreignReport := buildPluginsReport(foreignReg)
	defaultStore := ""
	for _, s := range foreignReport.CredentialStores {
		if s.Default {
			defaultStore = s.ID
		}
		if s.ID != "file" && s.Supported {
			t.Errorf("native store %q should not be Supported on plan9", s.ID)
		}
	}
	if defaultStore != "file" {
		t.Errorf("plan9 fallback default credential store = %q, want file", defaultStore)
	}
}

func TestPluginsCmdEndToEndAndErrors(t *testing.T) {
	// Uses captureStdout so keep non-parallel.
	out := captureStdout(t, func() {
		code, err := run([]string{"plugins", "--json"})
		if err != nil || code != 0 {
			t.Fatalf("run(plugins --json) = (%d, %v)", code, err)
		}
	})
	var report PluginsReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("run(plugins --json) invalid JSON: %v\n%s", err, out)
	}
	if len(report.Runtimes) == 0 || len(report.Agents) == 0 {
		t.Fatalf("expected compiled-in runtimes and agents in JSON output: %+v", report)
	}

	code, err := pluginsCmd([]string{"--unknown"})
	if code != 2 || err == nil {
		t.Fatalf("pluginsCmd(--unknown) = (%d, %v), want (2, error)", code, err)
	}

	helpOut := captureStdout(t, func() {
		code, err := pluginsCmd([]string{"--help"})
		if code != 0 || err != nil {
			t.Fatalf("pluginsCmd(--help) = (%d, %v)", code, err)
		}
	})
	if !strings.Contains(helpOut, "codebox plugins [--json]") {
		t.Fatalf("unexpected plugins --help output:\n%s", helpOut)
	}
}

func TestPluginsCmdLocalizesMetadataAcrossLanguages(t *testing.T) {
	_, _ = setupTestEnv(t)
	i18ntest.UseLocale(t, i18n.LocaleEnglish)

	readReport := func(lang string) PluginsReport {
		t.Helper()
		out := captureStdout(t, func() {
			code, err := run([]string{"--lang", lang, "plugins", "--json"})
			if err != nil || code != 0 {
				t.Fatalf("run(--lang %s plugins --json) = (%d, %v)", lang, code, err)
			}
		})
		var report PluginsReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("unmarshal plugins JSON (%s): %v\n%s", lang, err, out)
		}
		return report
	}

	en := readReport("en")
	fr := readReport("fr")

	findByID := func(entries []PluginAxisReport, id string) (PluginAxisReport, bool) {
		for _, e := range entries {
			if e.ID == id {
				return e, true
			}
		}
		return PluginAxisReport{}, false
	}

	enLocal, ok := findByID(en.Providers, "local")
	if !ok {
		t.Fatalf("missing local provider in en report: %+v", en.Providers)
	}
	frLocal, ok := findByID(fr.Providers, "local")
	if !ok {
		t.Fatalf("missing local provider in fr report: %+v", fr.Providers)
	}
	if enLocal.DisplayName == frLocal.DisplayName || enLocal.Description == frLocal.Description {
		t.Fatalf("local provider metadata did not localize across en/fr: en=%+v fr=%+v", enLocal, frLocal)
	}
	if !strings.Contains(enLocal.DisplayName, "Local") || !strings.Contains(frLocal.DisplayName, "Serveur local") {
		t.Fatalf("unexpected local provider display names: en=%q fr=%q", enLocal.DisplayName, frLocal.DisplayName)
	}

	enFile, ok := findByID(en.CredentialStores, "file")
	if !ok {
		t.Fatalf("missing file credential store in en report: %+v", en.CredentialStores)
	}
	frFile, ok := findByID(fr.CredentialStores, "file")
	if !ok {
		t.Fatalf("missing file credential store in fr report: %+v", fr.CredentialStores)
	}
	if enFile.DisplayName == frFile.DisplayName {
		t.Fatalf("file store display name did not localize: en=%q fr=%q", enFile.DisplayName, frFile.DisplayName)
	}

	enText := captureStdout(t, func() {
		code, err := run([]string{"--lang", "en", "plugins"})
		if err != nil || code != 0 {
			t.Fatalf("run(--lang en plugins) = (%d, %v)", code, err)
		}
	})
	for _, want := range []string{
		"Compiled-in plugins (platform: ",
		"Runtimes:",
		"Agents:",
		"Inference providers:",
		"Credential stores:",
		"Project secret sources:",
		"[default]",
	} {
		if !strings.Contains(enText, want) {
			t.Errorf("en text report missing %q:\n%s", want, enText)
		}
	}

	frText := captureStdout(t, func() {
		code, err := run([]string{"--lang", "fr", "plugins"})
		if err != nil || code != 0 {
			t.Fatalf("run(--lang fr plugins) = (%d, %v)", code, err)
		}
	})
	for _, want := range []string{
		"Plugins compilés (plateforme : ",
		"Runtimes :",
		"Agents :",
		"Fournisseurs d'inférence :",
		"Trousseaux d'identifiants :",
		"Sources de secrets de projet :",
		"[défaut]",
	} {
		if !strings.Contains(frText, want) {
			t.Errorf("fr text report missing %q:\n%s", want, frText)
		}
	}
}
