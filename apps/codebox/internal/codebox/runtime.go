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

// allRuntimes is the deterministic ordering used by `stop` and `check`, matching
// the justfile's _running-runtimes.
var allRuntimes = []Runtime{RuntimeMicrosandbox, RuntimeAgentVM}

// currentGOOS is the platform indirection for tests: the fake-backends in
// dispatcher_test need to steer which runtimes get probed without rebuilding
// for Windows. It is not a knob; production callers read runtime.GOOS.
var currentGOOS = runtime.GOOS

// supportedRuntimes is the subset of allRuntimes that exists on this platform.
// Windows runs only the microsandbox runtime (via WHP): agent-vm is
// macOS/Linux-only, so probing it on Windows would only surface a raw
// "executable file not found" error from `stop` and `check`.
func supportedRuntimes() []Runtime {
	return supportedRuntimesOn(currentGOOS)
}

func supportedRuntimesOn(goos string) []Runtime {
	if goos == "windows" {
		return []Runtime{RuntimeMicrosandbox}
	}
	return allRuntimes
}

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

// Backend is the lifecycle of a single sandbox backend. Microsandbox and
// agent-vm each implement it.
type Backend interface {
	ID() Runtime
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	// Restart is non-destructive (P07): it stops and starts the existing
	// instance, preserving disk and guest state. The destructive rebuild is
	// Recreate, which is the only path that may delete an instance.
	Restart(ctx context.Context) error
	// Recreate is the explicit destructive rebuild: it deletes the instance
	// and creates a fresh one, losing guest sessions, guest-installed tools
	// and guest-only files. It names that loss in its output.
	Recreate(ctx context.Context) error
	Clean(ctx context.Context) error
	Doctor(ctx context.Context) error
	// Logs writes the current log and returns unless follow is true.
	Logs(ctx context.Context, follow bool) error
	// Shell runs attached to the terminal.
	Shell() error
	IsRunning(ctx context.Context) (bool, error)
	// Endpoint returns the host-reachable backend URL when running.
	Endpoint(ctx context.Context) (string, error)
	// RunAgent launches the OpenCode TUI in the foreground inside the guest
	// (isolation full), with the workspace as its working directory and the
	// host terminal passed through. It blocks until the TUI exits.
	RunAgent(ctx context.Context) error
	// Status describes the guest's current state for `check` in isolation
	// full, where there is no health endpoint to probe.
	Status(ctx context.Context) (string, error)
}

// Reconciler is the optional backend capability (P07) that applies
// configuration changes to an existing instance without recreating it,
// resuming interrupted applies from the persisted journal. Backends
// without persisted reconciliation state (agent-vm) do not
// implement it and keep their plain Start semantics.
type Reconciler interface {
	Reconcile(ctx context.Context) error
}

// StartOrReconcile starts the backend through its reconciliation path
// when it has one, so an existing instance is classified instead of
// blindly started. A nil Reconciler falls back to Start.
func StartOrReconcile(ctx context.Context, b Backend) error {
	if r, ok := b.(Reconciler); ok {
		return r.Reconcile(ctx)
	}
	return b.Start(ctx)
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
