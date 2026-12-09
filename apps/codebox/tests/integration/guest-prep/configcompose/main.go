// Command configcompose materializes the embedded guest preparation scripts,
// pinned OCI image references, versions, and Go-composed Pi configuration files
// exercised by the containerized guest-prep integration suite.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/assets"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
)

func main() {
	if len(os.Args) != 2 {
		fatalf("usage: go run ./tests/integration/guest-prep/configcompose <output-dir>")
	}
	dir := os.Args[1]
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fatalf("create output directory: %v", err)
	}

	for _, name := range []string{
		"guest-prep.sh",
		"pi-guest-prep.sh",
		"browser-guest-prep.sh",
		"browser-guest-nss-trust.sh",
		"pi-status-extension.ts",
		"status-core.ts",
	} {
		raw, err := assets.Read(name)
		if err != nil {
			fatalf("read embedded asset %s: %v", name, err)
		}
		write(filepath.Join(dir, name), string(raw), 0o644)
	}

	defaultOverlay := codebox.ManagedOverlay{
		OpenAICompatibleEnabled: true,
		MCPConnectors:           []string{"data-gouv"},
	}
	piModels, err := codebox.ComposePiModelsConfig(defaultOverlay)
	if err != nil {
		fatalf("compose default Pi models config: %v", err)
	}
	piSettings, err := codebox.ComposePiSettingsConfig()
	if err != nil {
		fatalf("compose Pi settings config: %v", err)
	}
	piMCP, err := codebox.ComposePiMCPConfig(defaultOverlay.MCPConnectors)
	if err != nil {
		fatalf("compose Pi MCP config: %v", err)
	}
	piFingerprint := codebox.PiConfigFingerprint(piModels, piSettings, piMCP)

	write(filepath.Join(dir, "pi-models.json"), piModels, 0o644)
	write(filepath.Join(dir, "pi-settings.json"), piSettings, 0o644)
	write(filepath.Join(dir, "pi-mcp.json"), piMCP, 0o644)
	write(filepath.Join(dir, "pi-fingerprint.txt"), piFingerprint, 0o644)

	// Secondary configs validated for schema & composition completeness.
	mistralOverlay := codebox.ManagedOverlay{
		Model: "mistral/mistral-large-latest",
		Providers: []codebox.ProviderOverlay{{
			Kind:      string(codebox.ProviderMistral),
			Name:      "Mistral AI",
			BaseURL:   "https://api.mistral.ai/v1",
			APIKeyEnv: "MISTRAL_API_KEY",
			Models: []codebox.ProviderModelConfig{
				{ID: "mistral-large-latest", Name: "Mistral Large", Context: 128000, Output: 8192},
			},
		}},
	}
	mistralModels, err := codebox.ComposePiModelsConfig(mistralOverlay)
	if err != nil {
		fatalf("compose Mistral Pi models config: %v", err)
	}
	emptyMCP, err := codebox.ComposePiMCPConfig(nil)
	if err != nil {
		fatalf("compose empty Pi MCP config: %v", err)
	}
	write(filepath.Join(dir, "pi-models-mistral.json"), mistralModels, 0o644)
	write(filepath.Join(dir, "pi-mcp-empty.json"), emptyMCP, 0o644)

	var browserPkgs, browserBins []string
	for _, connector := range codebox.BrowserMCPs() {
		browserPkgs = append(browserPkgs, connector.Package+"@"+connector.Version)
		browserBins = append(browserBins, connector.Command)
	}

	versionsEnv := fmt.Sprintf(
		"CODEBOX_GUEST_IMAGE=%q\nCODEBOX_BROWSER_IMAGE=%q\nCODEBOX_OPENCODE_VERSION=%q\nCODEBOX_PI_VERSION=%q\nCODEBOX_BROWSER_MCP_PACKAGES=%q\nCODEBOX_BROWSER_MCP_BINARIES=%q\n",
		codebox.DefaultGuestImage(),
		codebox.BrowserGuestImage(),
		codebox.OpenCodeVersion,
		codebox.PiVersion,
		strings.Join(browserPkgs, " "),
		strings.Join(browserBins, " "),
	)
	write(filepath.Join(dir, "versions.env"), versionsEnv, 0o644)
}

func write(path, content string, mode os.FileMode) {
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		fatalf("write %s: %v", path, err)
	}
}

func fatalf(format string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
