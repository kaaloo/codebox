// Package codebox implements the codebox CLI as a tested Go library — a
// single binary replacing the original justfile on the Microsandbox runtime.
package codebox

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"
)

// Runtime identifies a supported sandbox backend.
type Runtime string

// RuntimeMicrosandbox is the only supported sandbox runtime. It exposes only
// inert placeholders in the guest and substitutes secret values at the host
// network boundary, so no secret value ever enters the sandbox.
const RuntimeMicrosandbox Runtime = "microsandbox"

// RuntimeInstallCheck reports whether rt is installed on this host and, when
// it is not, the command that installs it. The init wizard uses it to flag a
// runtime that cannot start yet (#170). The check is read-only; installation
// stays with setup.
func RuntimeInstallCheck(Runtime) (installed bool, installHint string) {
	// Microsandbox is downloaded automatically on first launch (#495, #506),
	// so there is no manual install command to print.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return ValidateInstalledMSBRuntime(ctx) == nil, ""
}

// ResolveRuntime picks a runtime from an explicit --runtime value and the
// CODEBOX_RUNTIME / manifest preference. The explicit flag always wins.
// Without either, Microsandbox is the built-in default on every platform: it
// is the only supported runtime, with the sealed workspace and the host-side
// secret proxy. Any other value, including a retired runtime still recorded in
// an older manifest or environment, fails closed instead of being migrated.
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
	if strings.HasPrefix(flag, "--") {
		return "", fmt.Errorf("flag %s has been removed; use '--runtime %s'", flag, RuntimeMicrosandbox)
	}
	return parseRuntimeNameOn(flag, goos)
}

func parseRuntimeName(name string) (Runtime, error) {
	return parseRuntimeNameOn(name, runtime.GOOS)
}

// parseRuntimeNameOn accepts microsandbox and rejects anything else, on every
// platform, with a message matching the --runtime / CODEBOX_RUNTIME surface.
func parseRuntimeNameOn(name, _ string) (Runtime, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == string(RuntimeMicrosandbox) {
		return RuntimeMicrosandbox, nil
	}
	return "", UnsupportedRuntimeError(trimmed)
}

// UnsupportedRuntimeError is the fail-closed refusal for a runtime ID that is
// not microsandbox, such as a retired runtime still recorded in an older
// manifest, user settings, CODEBOX_RUNTIME, or --runtime. It names the value and
// the replacement so the user can fix the source instead of being silently
// migrated.
func UnsupportedRuntimeError(name string) error {
	return fmt.Errorf("unsupported runtime %q: %s is the only supported sandbox runtime; use '--runtime %s' or set runtime.id: %s (CODEBOX_RUNTIME must be %s)",
		name, RuntimeMicrosandbox, RuntimeMicrosandbox, RuntimeMicrosandbox, RuntimeMicrosandbox)
}
