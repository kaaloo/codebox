package codebox

import (
	"path/filepath"
	"strings"
	"testing"
)

// The harness is a project setting: it must survive a manifest round trip, and
// a manifest without it must keep meaning "OpenCode".
func TestProjectManifestHarnessRoundTrip(t *testing.T) {
	fs := newMapFS()
	path := filepath.Join("/project", ".codebox", "project.json")
	if err := WriteProjectManifest(fs, path, ProjectManifest{Harness: string(HarnessPi)}); err != nil {
		t.Fatal(err)
	}
	pm, err := ReadProjectManifest(fs, path)
	if err != nil {
		t.Fatal(err)
	}
	if pm.Harness != string(HarnessPi) {
		t.Fatalf("harness = %q after a round trip", pm.Harness)
	}
	if !strings.Contains(string(fs.files[path]), `"agent"`) || !strings.Contains(string(fs.files[path]), `"id": "pi"`) {
		t.Fatalf("agent is not written to the v9 manifest: %s", fs.files[path])
	}

	legacy := filepath.Join("/legacy", ".codebox", "project.json")
	if err := WriteProjectManifest(fs, legacy, ProjectManifest{Model: "openai-compatible/deepseek-v4-flash"}); err != nil {
		t.Fatal(err)
	}
	pm, err = ReadProjectManifest(fs, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if pm.Harness != "" {
		t.Fatalf("a manifest with no harness carries %q; empty means the default", pm.Harness)
	}
	if hm, err := ResolveHarness(pm.Harness); err != nil || hm != HarnessOpenCode {
		t.Fatalf("resolved harness = %q, %v", hm, err)
	}
}

// The launch line is the last thing between the user and the agent: it must
// exec Pi with the model the project selected, resume only when there is
// something to resume, and keep every value quoted (workspace paths may
// contain spaces).
func TestPiAgentLaunch(t *testing.T) {
	overlay := defaultOpenAICompatibleOverlay()
	const ref = "openai-compatible/deepseek-ai/DeepSeek-V4-Flash-0731"

	fresh := piAgentLaunch("/tmp/codebox-agent.env", "/Volumes/My Shared Files/workspace", piModelArgs(overlay))
	if !strings.Contains(fresh, "exec pi"+` '--model' '`+ref+`'`) {
		t.Fatalf("fresh launch does not carry the selected model: %s", fresh)
	}
	if strings.Contains(fresh, "--continue") {
		t.Fatalf("a fresh launch must not resume: %s", fresh)
	}
	resumed := piAgentLaunch("/tmp/codebox-agent.env", "/workspace", append(piModelArgs(overlay), "--continue"))
	if !strings.Contains(resumed, "'--continue'") {
		t.Fatalf("resumed launch lost --continue: %s", resumed)
	}
}

// The prep script and the probe have to agree on where readiness is recorded,
// and the marker has to be written after the configuration it describes: a
// marker published earlier reports a guest ready before it has a provider.
func TestPiPrepPublishesTheConfigurationMarkerLast(t *testing.T) {
	models := strings.Index(piGuestPrepScript, `> "$HOME/.pi/agent/models.json"`)
	settings := strings.Index(piGuestPrepScript, `> "$HOME/.pi/agent/settings.json"`)
	marker := strings.Index(piGuestPrepScript, "/var/lib/codebox/pi-config-ready")
	if models < 0 || settings < 0 || marker < 0 {
		t.Fatalf("the Pi prep script lost a configuration step:\n%s", piGuestPrepScript)
	}
	if marker < models || marker < settings {
		t.Fatalf("the Pi prep script publishes the readiness marker before the configuration it describes")
	}
	if !strings.Contains(piGuestPrepScript, PiConfigFingerprintEnv) {
		t.Fatalf("the Pi prep script does not publish the fingerprint the probe compares")
	}
}

// The fingerprint is what ties a marker to the configuration it was written
// for: two different configurations must not share one, or a restarted guest
// reports ready on the previous configuration while the prep rewrites it.
func TestPiConfigFingerprintTracksTheConfiguration(t *testing.T) {
	emptyMCP := `{"mcpServers":{}}`
	base := PiConfigFingerprint(`{"a":1}`, `{"b":2}`, emptyMCP)
	if base == "" {
		t.Fatal("fingerprint is empty")
	}
	if base != PiConfigFingerprint(`{"a":1}`, `{"b":2}`, emptyMCP) {
		t.Fatal("the same configuration produced two fingerprints")
	}
	if base == PiConfigFingerprint(`{"a":1}`, `{"b":3}`, emptyMCP) {
		t.Fatal("a changed setting did not change the fingerprint")
	}
	if base == PiConfigFingerprint(`{"a":9}`, `{"b":2}`, emptyMCP) {
		t.Fatal("a changed model document did not change the fingerprint")
	}
	if base == PiConfigFingerprint(`{"a":1}`, `{"b":2}`, `{"mcpServers":{"data-gouv":{}}}`) {
		t.Fatal("a changed MCP document did not change the fingerprint")
	}
	// The documents must not be able to trade content for one another.
	if PiConfigFingerprint(`{"a":1}`, `{"b":2}`, emptyMCP) == PiConfigFingerprint(`{"a":1}{"b":2}`, ``, emptyMCP) {
		t.Fatal("the fingerprint does not separate the documents")
	}
}
