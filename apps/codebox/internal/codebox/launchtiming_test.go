package codebox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	if strings.Contains(u.LaunchLine(), "30 secondes") {
		t.Fatal("unmeasured launch must not promise a duration")
	}
	u.RecordFirstStart()
	u.Observe(125 * time.Second)
	if !strings.Contains(u.LaunchLine(), "2 minutes") {
		t.Fatal(u.LaunchLine())
	}
	u.AddWarning("ressources limitées")
	u.AddWarning("ressources limitées")
	u.AddWarning("secret non recherché")
	lines := u.Checklist()
	count := 0
	for _, line := range lines {
		if strings.Contains(line, "⚠") {
			count++
			if !strings.Contains(line, "ressources limitées") || !strings.Contains(line, "secret non recherché") {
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
		want    string
	}{
		{"one second", 1, "1 seconde"},
		{"several seconds", 25, "25 secondes"},
		{"just under a minute", 59, "59 secondes"},
		{"about a minute", 75, "environ 1 minute"},
		{"about minutes", 130, "environ 2 minutes"},
		{"non positive", 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatLaunchSeconds(tc.seconds); got != tc.want {
				t.Fatalf("FormatLaunchSeconds(%d) = %q, want %q", tc.seconds, got, tc.want)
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
	if got, want := u.transferLine(), "Copie du projet (1 fichier ; 1 fichier .env et 1 fichier sensible exclus)"; got != want {
		t.Fatalf("transferLine() = %q, want %q", got, want)
	}
	singleDotenv := &LaunchUX{}
	singleDotenv.RecordTransfer(TransferManifest{Entries: []TransferEntry{
		{Included: true},
		{Included: true},
		{Exclusion: TransferExclusionDotenv},
	}})
	if got, want := singleDotenv.transferLine(), "Copie du projet (2 fichiers ; 1 fichier .env exclu)"; got != want {
		t.Fatalf("single dotenv transferLine() = %q, want %q", got, want)
	}
}

func TestLaunchUXWarmStartAfterMeasuredColdStartOmitsUnmeasuredPhrase(t *testing.T) {
	store := NewLaunchTimingStore(DefaultFS, t.TempDir())
	if err := store.Observe("proj", LaunchCold, 95*time.Second); err != nil {
		t.Fatal(err)
	}
	u := &LaunchUX{TimingStore: store, TimingKey: "proj", AgentRuntime: "OpenCode"}
	if got := u.LaunchLine(); strings.Contains(got, "durée pas encore mesurée") {
		t.Fatalf("warm start after measured first start must not say 'durée pas encore mesurée', got %q", got)
	}
	if err := store.Observe("proj", LaunchWarm, 12*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := u.LaunchLine(); !strings.Contains(got, "12 secondes") {
		t.Fatalf("measured warm start should show duration, got %q", got)
	}
}

func TestFormatByteSizeUsesFrenchUnits(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{42, "42 o"},
		{1434, "1,4 Ko"},
		{2 * 1024 * 1024, "2,0 Mo"},
		{3 * 1024 * 1024 * 1024, "3,0 Go"},
	}
	for _, tc := range cases {
		if got := FormatByteSize(tc.n); got != tc.want {
			t.Errorf("FormatByteSize(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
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
