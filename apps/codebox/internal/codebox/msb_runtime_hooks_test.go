package codebox

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestMSBRuntimeHooksStateMatchesBuildTag(t *testing.T) {
	if microsandboxCompiled {
		if got := MSBSDKVersion(); got == "" {
			t.Fatal("MSBSDKVersion() is empty when built without -tags no_microsandbox")
		}
		if got := MSBRuntimeVersion(); got == "" {
			t.Fatal("MSBRuntimeVersion() is empty when built without -tags no_microsandbox")
		}
		if MSBSDKVersion() != MSBRuntimeVersion() {
			t.Fatalf("MSBSDKVersion() = %q != MSBRuntimeVersion() = %q", MSBSDKVersion(), MSBRuntimeVersion())
		}
		return
	}

	if got := MSBSDKVersion(); got != "" {
		t.Fatalf("MSBSDKVersion() = %q, want empty under -tags no_microsandbox", got)
	}
	if got := MSBRuntimeVersion(); got != "" {
		t.Fatalf("MSBRuntimeVersion() = %q, want empty under -tags no_microsandbox", got)
	}
	if err := EnsureMSBRuntime(context.Background()); !errors.Is(err, ErrMicrosandboxNotCompiled) {
		t.Fatalf("EnsureMSBRuntime() = %v, want ErrMicrosandboxNotCompiled", err)
	}
	if err := ValidateInstalledMSBRuntime(context.Background()); !errors.Is(err, ErrMicrosandboxNotCompiled) {
		t.Fatalf("ValidateInstalledMSBRuntime() = %v, want ErrMicrosandboxNotCompiled", err)
	}
}

func TestMSBRuntimeHooksUnsetFailClosedAndDoctorReportsUncompiled(t *testing.T) {
	prev := currentMSBHooks()
	RegisterMSBRuntimeHooks(MSBRuntimeHooks{})
	t.Cleanup(func() {
		RegisterMSBRuntimeHooks(prev)
	})

	if got := MSBSDKVersion(); got != "" {
		t.Fatalf("MSBSDKVersion() with unset hooks = %q, want empty", got)
	}
	if got := MSBRuntimeVersion(); got != "" {
		t.Fatalf("MSBRuntimeVersion() with unset hooks = %q, want empty", got)
	}
	if err := EnsureMSBRuntime(context.Background()); !errors.Is(err, ErrMicrosandboxNotCompiled) {
		t.Fatalf("EnsureMSBRuntime() with unset hooks = %v, want ErrMicrosandboxNotCompiled", err)
	}
	if err := ValidateInstalledMSBRuntime(context.Background()); !errors.Is(err, ErrMicrosandboxNotCompiled) {
		t.Fatalf("ValidateInstalledMSBRuntime() with unset hooks = %v, want ErrMicrosandboxNotCompiled", err)
	}
	if _, err := msbRuntimeHome(); !errors.Is(err, ErrMicrosandboxNotCompiled) {
		t.Fatalf("msbRuntimeHome() with unset hooks = %v, want ErrMicrosandboxNotCompiled", err)
	}
	if _, err := msbRuntimeBinary(); !errors.Is(err, ErrMicrosandboxNotCompiled) {
		t.Fatalf("msbRuntimeBinary() with unset hooks = %v, want ErrMicrosandboxNotCompiled", err)
	}
	if managedMSBRuntimeTrustedAt(t.TempDir(), "linux", "amd64") {
		t.Fatal("managedMSBRuntimeTrustedAt() with unset hooks = true, want false")
	}
	if installed, hint := RuntimeInstallCheck(RuntimeMicrosandbox); installed || hint != "" {
		t.Fatalf("RuntimeInstallCheck(RuntimeMicrosandbox) with unset hooks = (%v, %q), want (false, \"\")", installed, hint)
	}

	section := (Diagnostics{
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
	}).toolchainSection(context.Background())
	found := false
	for _, item := range section.Items {
		if item.Name != "Microsandbox SDK" {
			continue
		}
		found = true
		if item.Value != "not compiled" {
			t.Fatalf("Microsandbox SDK value = %q, want %q", item.Value, "not compiled")
		}
		if !strings.Contains(item.Detail, "-tags no_microsandbox") {
			t.Fatalf("SDK Microsandbox detail = %q, want mention of -tags no_microsandbox", item.Detail)
		}
	}
	if !found {
		t.Fatalf("toolchainSection missing SDK Microsandbox item: %+v", section.Items)
	}
}
