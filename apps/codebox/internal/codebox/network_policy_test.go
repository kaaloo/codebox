package codebox

import (
	"encoding/json"
	"testing"
)

func TestParseNetworkMode(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw  string
		want NetworkMode
	}{
		{"", NetworkModeStrict},
		{"strict", NetworkModeStrict},
		{"  STRICT ", NetworkModeStrict},
		{"registries", NetworkModeRegistries},
		{"open", NetworkModeOpen},
	}
	for _, tc := range cases {
		got, err := ParseNetworkMode(tc.raw)
		if err != nil {
			t.Fatalf("ParseNetworkMode(%q) error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("ParseNetworkMode(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	if _, err := ParseNetworkMode("public"); err == nil {
		t.Fatal("ParseNetworkMode(\"public\") should fail closed")
	}
}

func TestOpenCodeWebToolsDeniedByDefaultAndAllowedOnlyInOpenMode(t *testing.T) {
	t.Parallel()

	checkPermissions := func(raw string, wantEffect string) {
		t.Helper()
		var doc struct {
			Permissions []struct {
				Action string `json:"action"`
				Effect string `json:"effect"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("unmarshal composed config: %v", err)
		}
		found := map[string]string{}
		for _, p := range doc.Permissions {
			if p.Action == "webfetch" || p.Action == "websearch" {
				found[p.Action] = p.Effect
			}
		}
		for _, action := range []string{"webfetch", "websearch"} {
			if found[action] != wantEffect {
				t.Fatalf("permission %q effect = %q, want %q", action, found[action], wantEffect)
			}
		}
	}

	// Default strict mode denies webfetch & websearch.
	strictContent, err := ComposeConfigContent(ManagedOverlay{})
	if err != nil {
		t.Fatalf("ComposeConfigContent(strict): %v", err)
	}
	checkPermissions(strictContent, "deny")

	// Open mode allows webfetch & websearch.
	openContent, err := ComposeConfigContent(ManagedOverlay{AllowWebTools: true})
	if err != nil {
		t.Fatalf("ComposeConfigContent(open): %v", err)
	}
	checkPermissions(openContent, "allow")
}

func TestLoadConfigNetworkMode(t *testing.T) {
	t.Parallel()

	cfg := LoadConfig(func(k string) (string, bool) {
		if k == "CODEBOX_NETWORK" {
			return "registries", true
		}
		return "", false
	})
	if cfg.NetworkModeErr != nil || cfg.NetworkMode != NetworkModeRegistries {
		t.Fatalf("got mode=%q err=%v, want registries/nil", cfg.NetworkMode, cfg.NetworkModeErr)
	}

	badCfg := LoadConfig(func(k string) (string, bool) {
		if k == "CODEBOX_NETWORK" {
			return "invalid", true
		}
		return "", false
	})
	if badCfg.NetworkModeErr == nil {
		t.Fatal("expected NetworkModeErr for invalid CODEBOX_NETWORK")
	}
}
