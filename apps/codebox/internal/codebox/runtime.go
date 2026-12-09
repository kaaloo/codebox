// Package codebox implements the codebox CLI as a tested Go library — a
// single binary replacing the original justfile across the Microsandbox and
// agent-vm runtimes.
package codebox

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Runtime identifies a supported sandbox backend.
type Runtime string

const (
	RuntimeMicrosandbox Runtime = "microsandbox"
	RuntimeAgentVM      Runtime = "agent-vm"
)

// RuntimeInstallCheck reports whether rt is installed on this host and, when
// it is not, the command that installs it. The init wizard uses it to flag a
// runtime that cannot start yet (#170). The check is read-only; installation
// stays with setup.
func RuntimeInstallCheck(rt Runtime) (installed bool, installHint string) {
	switch rt {
	case RuntimeAgentVM:
		_, err := exec.LookPath("limactl")
		return err == nil, "brew install lima"
	default:
		// Microsandbox is downloaded automatically on first launch (#495, #506),
		// so there is no manual install command to print.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return validateInstalledMSBRuntime(ctx) == nil, ""
	}
}

// ResolveRuntime picks a runtime from an explicit --runtime value and the
// CODEBOX_RUNTIME / manifest preference. The explicit flag always wins.
// Without either, Microsandbox is the built-in default on every platform: it
// is the runtime with the sealed workspace, so the zero-flag path is the safe
// one. agent-vm remains explicitly selectable.
func ResolveRuntime(flag, preference string) (Runtime, error) {
	return resolveRuntimeOn(flag, preference, runtime.GOOS)
}

// resolveRuntimeOn is ResolveRuntime with the platform as an argument so the
// Windows contract can be exercised from any OS.
func resolveRuntimeOn(flag, preference, goos string) (Runtime, error) {
	if flag != "" {
		return parseRuntimeFlagOn(flag, goos)
	}
	if preference != "" {
		return parseRuntimeNameOn(preference, goos)
	}
	return RuntimeMicrosandbox, nil
}

func parseRuntimeFlagOn(flag, goos string) (Runtime, error) {
	if flag == "--microsandbox" || flag == "--agent-vm" {
		target := strings.TrimPrefix(flag, "--")
		return "", fmt.Errorf("l'option %s a été supprimée ; utilisez '--runtime %s'", flag, target)
	}
	return parseRuntimeNameOn(flag, goos)
}

func parseRuntimeName(name string) (Runtime, error) {
	return parseRuntimeNameOn(name, runtime.GOOS)
}

// parseRuntimeNameOn accepts microsandbox or agent-vm and rejects anything
// else with a message matching the --runtime / CODEBOX_RUNTIME surface.
func parseRuntimeNameOn(name, goos string) (Runtime, error) {
	switch strings.TrimSpace(name) {
	case string(RuntimeMicrosandbox):
		return RuntimeMicrosandbox, nil
	case string(RuntimeAgentVM):
		if goos == "windows" {
			return "", fmt.Errorf("agent-vm est réservé à macOS/Linux ; utilisez '--runtime microsandbox'")
		}
		return RuntimeAgentVM, nil
	default:
		return "", fmt.Errorf("runtime inconnu : attendu '--runtime microsandbox' ou '--runtime agent-vm' (CODEBOX_RUNTIME doit valoir microsandbox ou agent-vm)")
	}
}
