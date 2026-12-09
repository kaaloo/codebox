package agentutil

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

func TestConfinedProjectPathRefusesEscapeAndSymlinks(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".opencode", "plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	goodFile := filepath.Join(root, ".opencode", "plugins", "ok.ts")
	if err := os.WriteFile(goodFile, []byte("export default {}"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ConfinedProjectPath(root, filepath.Join(".opencode", "plugins", "ok.ts"))
	if err != nil || got != goodFile {
		t.Fatalf("ConfinedProjectPath valid = (%q, %v), want %q", got, err, goodFile)
	}
	if _, err := ConfinedProjectPath(root, "../outside"); err == nil {
		t.Fatal("accepted parent traversal")
	}
	if _, err := ConfinedProjectPath(root, outside); err == nil {
		t.Fatal("accepted absolute path")
	}

	linkDir := filepath.Join(root, ".opencode", "escape")
	if err := os.Symlink(outside, linkDir); err == nil {
		if _, err := ConfinedProjectPath(root, filepath.Join(".opencode", "escape", "secret.txt")); err == nil {
			t.Fatal("followed intermediate symlink")
		}
		if _, err := WalkConfinedRegularFiles(root, ".opencode"); err == nil {
			t.Fatal("WalkConfinedRegularFiles did not fail closed on symlinked dir")
		}
	}
}

func TestReadConfinedRegularFileBoundsSize(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	p := filepath.Join(root, "config.json")
	if err := os.WriteFile(p, []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadConfinedRegularFile(root, "config.json", 64)
	if err != nil || string(data) != `{"ok":true}` {
		t.Fatalf("ReadConfinedRegularFile = (%q, %v)", data, err)
	}
	if _, err := ReadConfinedRegularFile(root, "config.json", 4); err == nil {
		t.Fatal("file exceeding maxBytes was not rejected")
	}
}

func TestParseJSONCAndStrictJSON(t *testing.T) {
	t.Parallel()

	src := `{
		// line comment with "quotes"
		"url": "https://example.com//keep", /* block comment */
		"items": ["a", "b",],
	}`
	parsed, err := ParseJSONC([]byte(src))
	if err != nil {
		t.Fatalf("ParseJSONC: %v", err)
	}
	if parsed["url"] != "https://example.com//keep" {
		t.Fatalf("url = %v, comment stripping corrupted string literal", parsed["url"])
	}
	if !reflect.DeepEqual(parsed["items"], []any{"a", "b"}) {
		t.Fatalf("items = %#v", parsed["items"])
	}

	var empty struct{}
	if err := DecodeStrictJSON([]byte(`{"unknown":1}`), &empty); err == nil {
		t.Fatal("DecodeStrictJSON accepted unknown field")
	}
	if err := DecodeStrictJSON([]byte(`{} {}`), &empty); err == nil {
		t.Fatal("DecodeStrictJSON accepted trailing token")
	}
}

func TestShellQuoteAndDefaultModelFromEndpoints(t *testing.T) {
	t.Parallel()

	if got := ShellQuote("a'b"); got != `'a'\''b'` {
		t.Fatalf("ShellQuote = %q", got)
	}

	endpoints := []plugin.InferenceEndpoint{
		{
			InstanceID: "openrouter",
			Models: []plugin.ModelSpec{
				{Alias: "bad-stream", APIModelID: "m1", Default: true, Capabilities: plugin.ModelCapabilities{StreamingToolCallsUnreliable: true}},
				{Alias: "good-model", APIModelID: "m2"},
			},
		},
		{
			InstanceID: "mistral",
			Models: []plugin.ModelSpec{
				{Alias: "devstral", APIModelID: "devstral-latest", Default: true},
			},
		},
	}

	if got := DefaultModelFromEndpoints(endpoints, nil); got != "openrouter/bad-stream" {
		t.Fatalf("unfiltered default = %q, want openrouter/bad-stream", got)
	}
	if got := DefaultModelFromEndpoints(endpoints, func(m plugin.ModelSpec) bool {
		return m.Capabilities.SupportsStreamingToolCalls()
	}); got != "mistral/devstral" {
		t.Fatalf("filtered default = %q, want mistral/devstral", got)
	}
}
