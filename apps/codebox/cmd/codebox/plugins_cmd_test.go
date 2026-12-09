package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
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
		"Plugins compilés (plateforme : " + reg.GOOS() + ")",
		"Runtimes :",
		"Agents :",
		"Fournisseurs d'inférence :",
		"Trousseaux d'identifiants :",
		"Sources de secrets de projet :",
		"[défaut]",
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
	foreignReg, err := newPluginRegistry(plugin.WithGOOS("plan9"))
	if err != nil {
		t.Fatalf("newPluginRegistry(plan9): %v", err)
	}
	var foreignText bytes.Buffer
	if code, err := writePluginsReport(&foreignText, foreignReg, false); err != nil || code != 0 {
		t.Fatalf("writePluginsReport(plan9 text) = (%d, %v)", code, err)
	}
	if !strings.Contains(foreignText.String(), "non pris en charge sur plan9") {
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
