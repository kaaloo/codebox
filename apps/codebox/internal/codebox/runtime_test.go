package codebox

import (
	"strings"
	"testing"
)

// The runtime-selection contract differs by platform: Windows defaults to and
// only supports microsandbox, so the cases are exercised per-platform rather
// than asserting behavior that cannot hold everywhere. resolveRuntimeOn takes
// the platform explicitly so the Windows cases run in normal (non-Windows) CI.
func TestResolveRuntimeOnWindows(t *testing.T) {
	got, err := resolveRuntimeOn("", "", "windows")
	if err != nil {
		t.Fatalf("resolveRuntimeOn(\"\", \"\", windows): %v", err)
	}
	if got != RuntimeMicrosandbox {
		t.Errorf("resolveRuntimeOn(\"\", \"\", windows) = %q, want microsandbox", got)
	}
	// agent-vm is macOS/Linux only: on Windows it must fail with a platform
	// message that points at the runtime that does work there, not a raw exec
	// lookup error. Tart was removed and is rejected on every platform.
	for _, arg := range []struct{ flag, pref string }{
		{"--tart", ""},
		{"", "tart"},
		{"agent-vm", ""},
		{"", "agent-vm"},
	} {
		_, err := resolveRuntimeOn(arg.flag, arg.pref, "windows")
		if err == nil {
			t.Fatalf("resolveRuntimeOn(%q, %q, windows): expected error", arg.flag, arg.pref)
		}
		if !strings.Contains(err.Error(), "microsandbox") {
			t.Errorf("resolveRuntimeOn(%q, %q, windows) = %v, want a message pointing at --runtime microsandbox", arg.flag, arg.pref, err)
		}
	}
	if got, err := resolveRuntimeOn("microsandbox", "", "windows"); err != nil || got != RuntimeMicrosandbox {
		t.Errorf("resolveRuntimeOn(microsandbox, \"\", windows) = %q, %v", got, err)
	}
}

func TestResolveRuntimeFlag(t *testing.T) {
	cases := []struct {
		flag, pref string
		want       Runtime
	}{
		{"microsandbox", "", RuntimeMicrosandbox},
		{"agent-vm", "", RuntimeAgentVM},
		{"agent-vm", "microsandbox", RuntimeAgentVM}, // explicit flag wins
		{"microsandbox", "agent-vm", RuntimeMicrosandbox},
		{"microsandbox", "tart", RuntimeMicrosandbox}, // explicit flag overrides stale preference
		{"agent-vm", "tart", RuntimeAgentVM},
	}
	for _, c := range cases {
		got, err := resolveRuntimeOn(c.flag, c.pref, "linux")
		if err != nil {
			t.Fatalf("resolveRuntimeOn(%q, %q, linux): %v", c.flag, c.pref, err)
		}
		if got != c.want {
			t.Errorf("resolveRuntimeOn(%q, %q, linux) = %q, want %q", c.flag, c.pref, got, c.want)
		}
	}
	// Legacy boolean flags --microsandbox and --agent-vm are rejected with
	// guidance pointing at --runtime <id>.
	for _, legacy := range []struct {
		flag, wantHint string
	}{
		{"--microsandbox", "--runtime microsandbox"},
		{"--agent-vm", "--runtime agent-vm"},
	} {
		_, err := resolveRuntimeOn(legacy.flag, "", "linux")
		if err == nil {
			t.Fatalf("resolveRuntimeOn(%q, \"\", linux): expected rejection", legacy.flag)
		}
		if !strings.Contains(err.Error(), legacy.wantHint) {
			t.Errorf("resolveRuntimeOn(%q) = %v, want hint %q", legacy.flag, err, legacy.wantHint)
		}
	}
}

func TestResolveRuntimePreference(t *testing.T) {
	for _, name := range []string{"microsandbox", "agent-vm"} {
		got, err := resolveRuntimeOn("", name, "linux")
		if err != nil {
			t.Fatalf("resolveRuntimeOn(\"\", %q, linux): %v", name, err)
		}
		if string(got) != name {
			t.Errorf("resolveRuntimeOn(\"\", %q, linux) = %q", name, got)
		}
	}
	// Docker and Tart were removed: both must be rejected on every platform,
	// with an error that names only the supported runtimes.
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, arg := range []struct{ flag, pref string }{
			{"--tart", ""},
			{"", "tart"},
			{"", "docker"},
		} {
			_, err := resolveRuntimeOn(arg.flag, arg.pref, goos)
			if err == nil {
				t.Errorf("resolveRuntimeOn(%q, %q, %s): expected error", arg.flag, arg.pref, goos)
				continue
			}
			if !strings.Contains(err.Error(), "microsandbox") || !strings.Contains(err.Error(), "agent-vm") {
				t.Errorf("resolveRuntimeOn(%q, %q, %s) = %v, want supported runtimes listed", arg.flag, arg.pref, goos, err)
			}
			if strings.Contains(err.Error(), "--tart") {
				t.Errorf("resolveRuntimeOn(%q, %q, %s) = %v, must not advertise --tart", arg.flag, arg.pref, goos, err)
			}
		}
	}
}

func TestResolveRuntimeErrors(t *testing.T) {
	cases := []struct{ flag, pref string }{
		{"--podman", ""},
		{"", "podman"},
		{"--tart", ""},
		{"", "tart"},
		{"--", ""},
		{"--microsandbox", ""},
		{"--agent-vm", ""},
	}
	for _, c := range cases {
		if _, err := resolveRuntimeOn(c.flag, c.pref, "linux"); err == nil {
			t.Errorf("resolveRuntimeOn(%q, %q, linux): expected error", c.flag, c.pref)
		}
	}
	// An empty selection is never an error: Microsandbox is the built-in
	// default on every platform (P12).
	for _, goos := range []string{"linux", "darwin", "windows"} {
		got, err := resolveRuntimeOn("", "", goos)
		if err != nil {
			t.Errorf("resolveRuntimeOn(\"\", \"\", %s): %v", goos, err)
		}
		if got != RuntimeMicrosandbox {
			t.Errorf("resolveRuntimeOn(\"\", \"\", %s) = %q, want microsandbox", goos, got)
		}
	}
}

func TestSupportedRuntimesOn(t *testing.T) {
	if got := supportedRuntimesOn("windows"); len(got) != 1 || got[0] != RuntimeMicrosandbox {
		t.Errorf("supportedRuntimesOn(windows) = %v, want [microsandbox]", got)
	}
	if got := supportedRuntimesOn("linux"); len(got) != 2 || got[0] != RuntimeMicrosandbox || got[1] != RuntimeAgentVM {
		t.Errorf("supportedRuntimesOn(linux) = %v, want [microsandbox agent-vm]", got)
	}
	if got := supportedRuntimesOn("darwin"); len(got) != 2 || got[0] != RuntimeMicrosandbox || got[1] != RuntimeAgentVM {
		t.Errorf("supportedRuntimesOn(darwin) = %v, want [microsandbox agent-vm]", got)
	}
}
