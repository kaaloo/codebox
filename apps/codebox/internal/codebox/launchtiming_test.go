package codebox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
)

func TestLaunchHygieneDetailStaysInNonInteractiveLogs(t *testing.T) {
	withNoGitleaks(t)
	for _, terminal := range []bool{false, true} {
		t.Run(fmt.Sprintf("terminal=%v", terminal), func(t *testing.T) {
			isolateHostState(t)
			h := newTestSealedGuestHost(t, &fakeGuestRuntime{exists: true, status: "stopped"})
			h.Launch = &LaunchUX{Terminal: terminal}
			if err := os.WriteFile(filepath.Join(h.cfg.WorkspaceDir, ".env"), []byte("FIXTURE=value\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			output := captureStderr(t, func() {
				h.NoteWorkspaceHygiene(context.Background())
			})
			if strings.Contains(output, ".env file (excluded from transfer)") == terminal {
				t.Fatalf("incorrect launch hygiene output: %q", output)
			}
		})
	}
}

func TestLaunchTimingPersistence(t *testing.T) {
	dir := t.TempDir()
	store := NewLaunchTimingStore(DefaultFS, dir)
	if _, _, ok := store.Observation("test", LaunchCold); ok {
		t.Fatal("missing measurements must not invent an estimate")
	}
	if err := store.Observe("test", LaunchCold, 125*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := store.Observe("test", LaunchWarm, 12*time.Second); err != nil {
		t.Fatal(err)
	}
	reloaded := NewLaunchTimingStore(DefaultFS, dir)
	for kind, want := range map[LaunchKind]int64{LaunchCold: 125, LaunchWarm: 12} {
		low, high, ok := reloaded.Observation("test", kind)
		if !ok || low != want || high != want {
			t.Fatalf("%s = %d %d %v", kind, low, high, ok)
		}
	}
	for i := 0; i < maxLaunchSamples+2; i++ {
		if err := reloaded.Observe("test", LaunchCold, 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if got := reloaded.load().Entries["test"].FirstColdSeconds; got != 125 {
		t.Fatalf("first cold baseline overwritten: %d", got)
	}
	if err := os.WriteFile(filepath.Join(dir, launchTimingsFile), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := reloaded.Observation("test", LaunchCold); ok {
		t.Fatal("corrupt history must not produce an estimate")
	}
}

func TestLaunchTimingFingerprintIncludesImageDigest(t *testing.T) {
	key := func(image string) string {
		return LaunchTimingKey(image, OpenCodeVersion, IsolationFull, 2, 4096, "linux", "arm64")
	}
	if key("debian@sha256:a") == key("debian@sha256:b") {
		t.Fatal("new images must not inherit old timing samples")
	}
}

func TestLaunchTimingUsesSelectedGuestImage(t *testing.T) {
	for _, isolation := range []Isolation{IsolationFull, IsolationBackend} {
		for _, ids := range [][]string{nil, {"chrome-devtools"}} {
			h := NewSealedGuestHost(Config{Isolation: isolation}, "cb-timing", ManagedOverlay{MCPConnectors: ids}, nil, true)
			u := &LaunchUX{}
			h.SetLaunchUX(u)
			want := LaunchTimingKeyFor(h.cfg, msbImageForMCPs(ids))
			if u.TimingKey != want {
				t.Errorf("isolation=%s MCPs=%v: timing image differs from guest image", isolation, ids)
			}
		}
	}
}

func TestLaunchUXMeasuredHintsAndWarningSynthesis(t *testing.T) {
	u := &LaunchUX{TimingStore: NewLaunchTimingStore(DefaultFS, t.TempDir()), TimingKey: "test", AgentRuntime: "OpenCode"}
	if strings.Contains(u.LaunchLine(), "30 seconds") {
		t.Fatal("unmeasured launch must not promise a duration")
	}
	u.RecordFirstStart()
	u.Observe(125 * time.Second)
	if !strings.Contains(u.LaunchLine(), "2 minutes") {
		t.Fatal(u.LaunchLine())
	}
	u.AddWarning("limited resources")
	u.AddWarning("limited resources")
	u.AddWarning("secrets unscanned")
	lines := u.Checklist()
	count := 0
	for _, line := range lines {
		if strings.Contains(line, "⚠") {
			count++
			if !strings.Contains(line, "limited resources") || !strings.Contains(line, "secrets unscanned") {
				t.Fatal(line)
			}
		}
	}
	if count != 1 {
		t.Fatalf("got %d warning lines: %v", count, lines)
	}
}

func TestFormatLaunchSeconds(t *testing.T) {
	cases := []struct {
		name    string
		seconds int64
		wantEN  string
		wantFR  string
	}{
		{"one second", 1, "1 second", "1 seconde"},
		{"several seconds", 25, "25 seconds", "25 secondes"},
		{"just under a minute", 59, "59 seconds", "59 secondes"},
		{"about a minute", 75, "about 1 minute", "environ 1 minute"},
		{"about minutes", 130, "about 2 minutes", "environ 2 minutes"},
		{"non positive", 0, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/en", func(t *testing.T) {
			i18ntest.UseLocale(t, i18n.LocaleEnglish)
			if got := FormatLaunchSeconds(tc.seconds); got != tc.wantEN {
				t.Fatalf("FormatLaunchSeconds(%d) = %q, want %q", tc.seconds, got, tc.wantEN)
			}
		})
		t.Run(tc.name+"/fr", func(t *testing.T) {
			i18ntest.UseLocale(t, i18n.LocaleFrench)
			if got := FormatLaunchSeconds(tc.seconds); got != tc.wantFR {
				t.Fatalf("FormatLaunchSeconds(%d) = %q, want %q", tc.seconds, got, tc.wantFR)
			}
		})
	}
}

func TestLaunchTransferCountsAreStructuredAndIdempotent(t *testing.T) {
	u := &LaunchUX{}
	manifest := TransferManifest{Entries: []TransferEntry{
		{Included: true},
		{Exclusion: TransferExclusionDotenv, Reason: "arbitrary wording"},
		{Exclusion: TransferExclusionSecret, Reason: "arbitrary wording"},
		{Exclusion: TransferExclusionGitIgnored},
	}}
	u.RecordTransfer(manifest)
	u.RecordTransfer(manifest)
	if u.copiedFiles != 1 || u.dotenvExcluded != 1 || u.secretExcluded != 1 {
		t.Fatalf("incorrect counts: %+v", u)
	}
	if got, want := u.transferLine(), "Project copy (1 file; 1 .env file and 1 sensitive file excluded)"; got != want {
		t.Fatalf("transferLine() = %q, want %q", got, want)
	}
	singleDotenv := &LaunchUX{}
	singleDotenv.RecordTransfer(TransferManifest{Entries: []TransferEntry{
		{Included: true},
		{Included: true},
		{Exclusion: TransferExclusionDotenv},
	}})
	if got, want := singleDotenv.transferLine(), "Project copy (2 files; 1 .env file excluded)"; got != want {
		t.Fatalf("single dotenv transferLine() = %q, want %q", got, want)
	}

	t.Run("french locale", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)
		if got, want := u.transferLine(), "Copie du projet (1 fichier ; 1 fichier .env et 1 fichier sensible exclus)"; got != want {
			t.Fatalf("FR transferLine() = %q, want %q", got, want)
		}
		if got, want := singleDotenv.transferLine(), "Copie du projet (2 fichiers ; 1 fichier .env exclu)"; got != want {
			t.Fatalf("FR single dotenv transferLine() = %q, want %q", got, want)
		}
	})
}

func TestLaunchUXLocalizedENAndFR(t *testing.T) {
	store := NewLaunchTimingStore(DefaultFS, t.TempDir())
	if err := store.Observe("proj", LaunchCold, 125*time.Second); err != nil {
		t.Fatal(err)
	}
	buildUX := func() *LaunchUX {
		u := &LaunchUX{TimingStore: store, TimingKey: "proj", AgentRuntime: "OpenCode"}
		u.RecordFirstStart()
		u.RecordTransfer(TransferManifest{Entries: []TransferEntry{{Included: true}}})
		u.RecordSkills(nil)
		u.RecordMCP([]string{"data-gouv"})
		u.RecordModel("Qwen3")
		return u
	}

	t.Run("en", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)
		u := buildUX()
		if got, want := u.LaunchLine(), "  First start: installing tools, about 2 minutes."; got != want {
			t.Fatalf("EN LaunchLine() = %q, want %q", got, want)
		}
		joined := strings.Join(u.Checklist(), "\n")
		for _, want := range []string{"Project copy (1 file)", "Skills: none", "MCP: data-gouv", "Agent ready (OpenCode, Qwen3)"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("EN Checklist() missing %q:\n%s", want, joined)
			}
		}
	})

	t.Run("fr", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)
		u := buildUX()
		if got, want := u.LaunchLine(), "  Premier démarrage : installation des outils, environ 2 minutes."; got != want {
			t.Fatalf("FR LaunchLine() = %q, want %q", got, want)
		}
		joined := strings.Join(u.Checklist(), "\n")
		for _, want := range []string{"Copie du projet (1 fichier)", "Skills : aucune", "MCP : data-gouv", "Agent prêt (OpenCode, Qwen3)"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("FR Checklist() missing %q:\n%s", want, joined)
			}
		}
	})
}

func TestLaunchUXWarmStartAfterMeasuredColdStartOmitsUnmeasuredPhrase(t *testing.T) {
	store := NewLaunchTimingStore(DefaultFS, t.TempDir())
	if err := store.Observe("proj", LaunchCold, 95*time.Second); err != nil {
		t.Fatal(err)
	}
	u := &LaunchUX{TimingStore: store, TimingKey: "proj", AgentRuntime: "OpenCode"}
	if got := u.LaunchLine(); strings.Contains(got, "duration not yet measured") {
		t.Fatalf("warm start after measured first start must not say 'duration not yet measured', got %q", got)
	}
	if err := store.Observe("proj", LaunchWarm, 12*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := u.LaunchLine(); !strings.Contains(got, "12 seconds") {
		t.Fatalf("measured warm start should show duration, got %q", got)
	}
}

func TestFormatByteSizeLocalizedUnits(t *testing.T) {
	cases := []struct {
		n      int64
		wantEN string
		wantFR string
	}{
		{42, "42 B", "42 o"},
		{1434, "1.4 KiB", "1,4 Ko"},
		{2 * 1024 * 1024, "2.0 MiB", "2,0 Mo"},
		{3 * 1024 * 1024 * 1024, "3.0 GiB", "3,0 Go"},
	}
	t.Run("en", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)
		for _, tc := range cases {
			if got := FormatByteSize(tc.n); got != tc.wantEN {
				t.Errorf("EN FormatByteSize(%d) = %q, want %q", tc.n, got, tc.wantEN)
			}
		}
	})
	t.Run("fr", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)
		for _, tc := range cases {
			if got := FormatByteSize(tc.n); got != tc.wantFR {
				t.Errorf("FR FormatByteSize(%d) = %q, want %q", tc.n, got, tc.wantFR)
			}
		}
	})
}

func TestApproveReviewedInputsRejectsChanges(t *testing.T) {
	for _, change := range []string{"unchanged", "changed", "added", "unreadable"} {
		t.Run(change, func(t *testing.T) {
			root, state := trustProject(t), t.TempDir()
			inputs, err := DiscoverUnapprovedInputs(DefaultFS, state, root)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "changed":
				err = os.WriteFile(filepath.Join(root, ".opencode/plugin/hook.js"), []byte("// changed"), 0o600)
			case "added":
				err = os.WriteFile(filepath.Join(root, ".opencode/plugin/new.js"), []byte("// new"), 0o600)
			case "unreadable":
				inputs[0].Hash = ""
			}
			if err != nil {
				t.Fatal(err)
			}
			err = ApproveReviewedInputs(DefaultFS, state, root, inputs)
			if (err == nil) != (change == "unchanged") {
				t.Fatalf("approval result: %v", err)
			}
			remaining, err := DiscoverUnapprovedInputs(DefaultFS, state, root)
			if err != nil {
				t.Fatal(err)
			}
			if change != "unchanged" && len(remaining) == 0 {
				t.Fatal("unreviewed content gained approval")
			}
		})
	}
}
