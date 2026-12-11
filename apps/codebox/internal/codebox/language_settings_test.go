package codebox

import (
	"path/filepath"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
)

func TestUserSettingsLanguagePreservedAcrossCodeboxRoundTrip(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "settings.json")
	if err := core.WriteUserSettings(path, core.UserSettings{
		SchemaVersion: core.UserSettingsSchemaVersion,
		Language:      "fr",
		Git:           core.GitIdentity{Name: "Ada", Email: "ada@example.test"},
	}); err != nil {
		t.Fatalf("core.WriteUserSettings: %v", err)
	}

	us, err := ReadUserSettings(DefaultFS, path)
	if err != nil {
		t.Fatalf("codebox.ReadUserSettings: %v", err)
	}
	if us.Language != "fr" {
		t.Fatalf("us.Language = %q, want %q", us.Language, "fr")
	}

	// Simulate an unrelated setup/stats write through codebox.WriteUserSettings:
	// it must preserve the saved language rather than dropping it.
	us.StatsEnabled = true
	us.StatsConsentAsked = true
	if err := WriteUserSettings(DefaultFS, path, us); err != nil {
		t.Fatalf("codebox.WriteUserSettings: %v", err)
	}

	reloaded, err := core.ReadUserSettings(path)
	if err != nil {
		t.Fatalf("core.ReadUserSettings after codebox write: %v", err)
	}
	if reloaded.Language != "fr" {
		t.Fatalf("reloaded.Language = %q, want preserved %q", reloaded.Language, "fr")
	}
	if !reloaded.Stats.Enabled || !reloaded.Stats.ConsentAsked {
		t.Fatalf("reloaded.Stats = %+v, want enabled and asked", reloaded.Stats)
	}

	// Canonicalization and fail-closed rejection must also hold via codebox.WriteUserSettings.
	us.Language = "fr-CA"
	if err := WriteUserSettings(DefaultFS, path, us); err != nil {
		t.Fatalf("codebox.WriteUserSettings(fr-CA): %v", err)
	}
	reloaded, err = core.ReadUserSettings(path)
	if err != nil || reloaded.Language != "fr" {
		t.Fatalf("reloaded after fr-CA = (%q, %v), want (fr, nil)", reloaded.Language, err)
	}

	us.Language = "de"
	if err := WriteUserSettings(DefaultFS, path, us); err == nil {
		t.Fatal("codebox.WriteUserSettings(de) = nil, want error")
	}
}
