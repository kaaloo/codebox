package plugins

import (
	"strings"
	"testing"
)

func TestIsDNSName(t *testing.T) {
	t.Parallel()

	for _, ok := range []string{
		"api.mistral.ai",
		"openrouter.ai",
		"llm-gateway.internal.example.org",
		"host.microsandbox.internal",
		"a1.b2.co",
	} {
		if !IsDNSName(ok) {
			t.Errorf("IsDNSName(%q) = false, want true", ok)
		}
	}

	for _, bad := range []string{
		"",
		"localhost",
		"127.0.0.1",
		"::1",
		"API.EXAMPLE.COM",
		"-bad.example.com",
		"bad-.example.com",
		"a..b.com",
		".example.com",
		"example.com.",
		"has_underscore.example.com",
		strings.Repeat("a", 64) + ".com",
		strings.Repeat("a.", 128) + "com",
	} {
		if IsDNSName(bad) {
			t.Errorf("IsDNSName(%q) = true, want false", bad)
		}
	}
}
