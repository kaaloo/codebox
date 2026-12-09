package codebox

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestBrowserMCPOverlayUsesPinnedGuestLocalCommands(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{MCPConnectors: []string{"playwright", "chrome-devtools"}})
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		MCP map[string]struct {
			Type    string   `json:"type"`
			Command []string `json:"command"`
			Enabled bool     `json:"enabled"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"chrome-devtools": {
			"chrome-devtools-mcp",
			"--browserUrl", "http://127.0.0.1:9222",
			"--no-usage-statistics",
			"--no-performance-crux",
		},
	}
	for name, command := range want {
		got, ok := config.MCP[name]
		if !ok || got.Type != "local" || !got.Enabled || strings.Join(got.Command, "\x00") != strings.Join(command, "\x00") {
			t.Errorf("%s config = %+v", name, got)
		}
	}
	if _, ok := config.MCP["playwright"]; ok {
		t.Fatal("withdrawn playwright must stay inactive: no managed entry")
	}
	if strings.Contains(content, "latest") {
		t.Fatal("browser MCP config contains a floating package reference")
	}
	if _, ok := config.MCP["data-gouv"]; ok {
		t.Fatal("browser selection enabled an unrelated remote MCP")
	}
}

func TestDefaultMicrosandboxImageIsDigestPinned(t *testing.T) {
	if strings.Contains(msbImage, ":latest") || !strings.Contains(msbImage, "@sha256:") {
		t.Fatalf("default Microsandbox image is floating: %q", msbImage)
	}
	digest := strings.TrimPrefix(msbImage[strings.LastIndex(msbImage, "@sha256:"):], "@sha256:")
	if !isSHA256(digest) {
		t.Fatalf("default Microsandbox image has an invalid digest: %q", digest)
	}
}

func TestMCPSelectionCombinesRemoteAndBrowserWithoutInstallingUnselectedTools(t *testing.T) {
	ids, err := ValidateMCPNewSelection([]string{"chrome-devtools", "data-gouv"})
	if err != nil || strings.Join(ids, ",") != "chrome-devtools,data-gouv" {
		t.Fatalf("mixed MCP selection = %v, %v", ids, err)
	}
	content, err := ComposeConfigContent(ManagedOverlay{MCPConnectors: ids})
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		MCP map[string]map[string]any `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		t.Fatal(err)
	}
	if len(config.MCP) != 2 || config.MCP["chrome-devtools"]["type"] != "local" || config.MCP["data-gouv"]["type"] != "remote" {
		t.Fatalf("mixed MCP overlay = %#v", config.MCP)
	}
}

func TestBrowserMCPsHavePinnedPackageVersions(t *testing.T) {
	for _, connector := range BrowserMCPs() {
		if connector.Package == "" || connector.Version == "" || strings.Contains(connector.Version, "latest") {
			t.Errorf("browser MCP is not version-pinned: %+v", connector)
		}
	}
}

// The browser MCP server ships with Google usage statistics and CrUX trace-URL
// reporting enabled by default. Each opt-out is asserted separately so
// dropping one fails for its own reason rather than under a shared "command
// changed" message (#370).
func TestBrowserMCPDisablesUpstreamTelemetryAndUpdateChecks(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{MCPConnectors: []string{"chrome-devtools"}})
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		MCP map[string]struct {
			Command []string `json:"command"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		t.Fatal(err)
	}
	command := config.MCP["chrome-devtools"].Command
	if len(command) == 0 {
		t.Fatal("chrome-devtools has no composed command")
	}
	for _, flag := range []string{"--no-usage-statistics", "--no-performance-crux"} {
		if !slices.Contains(command, flag) {
			t.Errorf("chrome-devtools command %v must carry %s: upstream enables it by default", command, flag)
		}
	}
}
