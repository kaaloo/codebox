package codebox

import (
	"context"
	"errors"
	"sync"
)

// ErrMicrosandboxNotCompiled is returned when Microsandbox runtime operations
// are invoked in a binary built with `-tags no_microsandbox`.
var ErrMicrosandboxNotCompiled = errors.New("le plugin runtime Microsandbox n'est pas compilé dans ce binaire (-tags no_microsandbox)")

// MSBRuntimeHooks decouples pure-Go codebox host services (diagnostics,
// preflight, setup wizard, and -print-msb-sdk-version) from the CGO
// plugins/runtime/microsandbox module. When built without `-tags no_microsandbox`,
// msb_runtime_wire.go registers the real Microsandbox implementations in init().
type MSBRuntimeHooks struct {
	SDKVersion            func() string
	RuntimeVersion        string
	EnsureRuntime         func(ctx context.Context) error
	ValidateInstalled     func(ctx context.Context) error
	RuntimeHome           func() (string, error)
	ManagedRuntimeTrusted func(home, goos, goarch string) bool
	RuntimeBinary         func() (string, error)
}

var (
	msbHooksMu sync.RWMutex
	msbHooks   MSBRuntimeHooks
)

// RegisterMSBRuntimeHooks installs the compiled-in Microsandbox runtime hooks
// and returns the previously installed hooks.
func RegisterMSBRuntimeHooks(hooks MSBRuntimeHooks) MSBRuntimeHooks {
	msbHooksMu.Lock()
	defer msbHooksMu.Unlock()
	prev := msbHooks
	msbHooks = hooks
	return prev
}

func currentMSBHooks() MSBRuntimeHooks {
	msbHooksMu.RLock()
	defer msbHooksMu.RUnlock()
	return msbHooks
}

// MSBSDKVersion returns the Microsandbox SDK version embedded in this build,
// or "" when built with `-tags no_microsandbox`.
func MSBSDKVersion() string {
	h := currentMSBHooks()
	if h.SDKVersion == nil {
		return ""
	}
	return h.SDKVersion()
}

// MSBRuntimeVersion returns the pinned Microsandbox hosted runtime version, or
// "" when built with `-tags no_microsandbox`.
func MSBRuntimeVersion() string {
	return currentMSBHooks().RuntimeVersion
}

// EnsureMSBRuntime verifies or installs the pinned managed Microsandbox
// runtime (or validates explicit MSB_PATH/MSB_LIBKRUNFW_PATH overrides).
func EnsureMSBRuntime(ctx context.Context) error {
	h := currentMSBHooks()
	if h.EnsureRuntime == nil {
		return ErrMicrosandboxNotCompiled
	}
	return h.EnsureRuntime(ctx)
}

// ValidateInstalledMSBRuntime performs read-only integrity, provenance, and
// version validation of the managed or external Microsandbox runtime without
// downloading or mutating trust markers.
func ValidateInstalledMSBRuntime(ctx context.Context) error {
	h := currentMSBHooks()
	if h.ValidateInstalled == nil {
		return ErrMicrosandboxNotCompiled
	}
	return h.ValidateInstalled(ctx)
}

func msbRuntimeHome() (string, error) {
	h := currentMSBHooks()
	if h.RuntimeHome == nil {
		return "", ErrMicrosandboxNotCompiled
	}
	return h.RuntimeHome()
}

func managedMSBRuntimeTrustedAt(home, goos, goarch string) bool {
	h := currentMSBHooks()
	if h.ManagedRuntimeTrusted == nil {
		return false
	}
	return h.ManagedRuntimeTrusted(home, goos, goarch)
}

func msbRuntimeBinary() (string, error) {
	h := currentMSBHooks()
	if h.RuntimeBinary == nil {
		return "", ErrMicrosandboxNotCompiled
	}
	return h.RuntimeBinary()
}
