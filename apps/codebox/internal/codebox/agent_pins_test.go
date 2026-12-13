package codebox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestOpenCodeVersionMatchesIntegrationPin keeps the Go constant and the host
// integration contract pin synchronized whenever OpenCode is bumped.
func TestOpenCodeVersionMatchesIntegrationPin(t *testing.T) {
	pinPath := filepath.Join("..", "..", "tests", "integration", "opencode", "pin.json")
	rawPin, err := os.ReadFile(pinPath)
	if err != nil {
		t.Fatalf("read %s: %v", pinPath, err)
	}
	var pin struct {
		NPMPackage string `json:"npm_package"`
		Version    string `json:"version"`
	}
	if err := json.Unmarshal(rawPin, &pin); err != nil {
		t.Fatalf("parse %s: %v", pinPath, err)
	}
	if pin.NPMPackage != "@opencode/cli" {
		t.Fatalf("opencode integration pin npm_package = %q, want @opencode/cli", pin.NPMPackage)
	}
	if pin.Version != OpenCodeVersion {
		t.Fatalf("opencode integration pin version = %q, want OpenCodeVersion %q", pin.Version, OpenCodeVersion)
	}
}
