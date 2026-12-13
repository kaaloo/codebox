package codebox

import (
	"strings"
	"testing"
)

// Microsandbox is the only supported runtime on every platform. resolveRuntimeOn
// takes the platform explicitly so all OS cases run in normal CI.
func TestResolveRuntimeOnAllPlatforms(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		got, err := resolveRuntimeOn("", "", goos)
		if err != nil {
			t.Fatalf("resolveRuntimeOn(\"\", \"\", %s): %v", goos, err)
		}
		if got != RuntimeMicrosandbox {
			t.Errorf("resolveRuntimeOn(\"\", \"\", %s) = %q, want microsandbox", goos, got)
		}
		got, err = resolveRuntimeOn("microsandbox", "", goos)
		if err != nil || got != RuntimeMicrosandbox {
			t.Errorf("resolveRuntimeOn(microsandbox, \"\", %s) = %q, %v", goos, got, err)
		}
		got, err = resolveRuntimeOn("", "microsandbox", goos)
		if err != nil || got != RuntimeMicrosandbox {
			t.Errorf("resolveRuntimeOn(\"\", microsandbox, %s) = %q, %v", goos, got, err)
		}
	}
}

func TestResolveRuntimeFlagOverridesStalePreference(t *testing.T) {
	cases := []struct {
		flag, pref string
		want       Runtime
	}{
		{"microsandbox", "", RuntimeMicrosandbox},
		{"microsandbox", "agent-vm", RuntimeMicrosandbox},
		{"microsandbox", "tart", RuntimeMicrosandbox},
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
	// guidance pointing at --runtime microsandbox.
	for _, legacy := range []string{"--microsandbox", "--agent-vm"} {
		_, err := resolveRuntimeOn(legacy, "", "linux")
		if err == nil {
			t.Fatalf("resolveRuntimeOn(%q, \"\", linux): expected rejection", legacy)
		}
		if !strings.Contains(err.Error(), "microsandbox") {
			t.Errorf("resolveRuntimeOn(%q) = %v, want hint naming microsandbox", legacy, err)
		}
	}
}

func TestResolveRuntimeRejectsRetiredAndUnknownOnEveryPlatform(t *testing.T) {
	// Retired runtimes (agent-vm, docker, tart) and unknown values must fail
	// closed on every platform with an actionable error naming microsandbox.
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, arg := range []struct{ flag, pref string }{
			{"agent-vm", ""},
			{"", "agent-vm"},
			{"--agent-vm", ""},
			{"--tart", ""},
			{"", "tart"},
			{"", "docker"},
			{"--podman", ""},
			{"", "podman"},
			{"--", ""},
		} {
			_, err := resolveRuntimeOn(arg.flag, arg.pref, goos)
			if err == nil {
				t.Errorf("resolveRuntimeOn(%q, %q, %s): expected error", arg.flag, arg.pref, goos)
				continue
			}
			if !strings.Contains(err.Error(), "microsandbox") {
				t.Errorf("resolveRuntimeOn(%q, %q, %s) = %v, want guidance naming microsandbox", arg.flag, arg.pref, goos, err)
			}
		}
	}
}
