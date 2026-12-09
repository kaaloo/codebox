//go:build !no_microsandbox && !no_agentvm && !no_opencode && !no_openaicompat && !no_local

package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

func TestCompiledRuntimePluginsRegisteredInOrderAndPlatformFiltered(t *testing.T) {
	t.Parallel()

	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatalf("newPluginRegistry(): %v", err)
	}

	var gotIDs []string
	for _, rt := range reg.Runtimes() {
		gotIDs = append(gotIDs, rt.Meta().ID)
	}
	wantIDs := []string{"microsandbox", "agent-vm"}
	if runtime.GOOS == "windows" {
		wantIDs = []string{"microsandbox"}
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("compiled runtimes on %s = %v, want %v", runtime.GOOS, gotIDs, wantIDs)
	}

	def, err := reg.DefaultRuntime()
	if err != nil || def.Meta().ID != "microsandbox" {
		t.Fatalf("DefaultRuntime() = (%v, %v), want microsandbox", def, err)
	}

	// Platform filtering for Windows must exclude agent-vm everywhere.
	winReg, err := newPluginRegistry(plugin.WithGOOS("windows"))
	if err != nil {
		t.Fatalf("newPluginRegistry(windows): %v", err)
	}
	var winIDs []string
	for _, rt := range winReg.Runtimes() {
		winIDs = append(winIDs, rt.Meta().ID)
	}
	if !reflect.DeepEqual(winIDs, []string{"microsandbox"}) {
		t.Fatalf("windows runtimes = %v, want [microsandbox]", winIDs)
	}
	if _, err := winReg.Runtime("agent-vm"); err == nil {
		t.Fatal("expected agent-vm lookup to fail on windows GOOS")
	}

	// Verify real compiled plugins interoperate cleanly through core.Dispatcher.
	rt, err := reg.Runtime("microsandbox")
	if err != nil {
		t.Fatalf("Runtime(microsandbox): %v", err)
	}
	endpoints, err := core.ResolveProviderEndpoints(reg, rt, []plugin.ProviderInstanceConfig{
		{
			ID:      "openai-compatible",
			Kind:    "openai-compatible",
			Name:    "OpenAI Compatible",
			BaseURL: "https://api.example.com/v1",
		},
		{
			ID:      "local",
			Kind:    "local",
			Name:    "Local Ollama",
			BaseURL: "http://127.0.0.1:11434/v1",
		},
	})
	if err != nil {
		t.Fatalf("ResolveProviderEndpoints(): %v", err)
	}

	d, err := core.NewDispatcher(reg, core.ProjectLaunchContext{
		RuntimeID:    "microsandbox",
		AgentID:      "opencode",
		InstanceName: "proj-e2e",
		ProjectRoot:  t.TempDir(),
		StateDir:     t.TempDir(),
		Isolation:    plugin.IsolationFull,
		NetworkMode:  plugin.NetworkModeStrict,
		Endpoints:    endpoints,
		UseACP:       true,
	})
	if err != nil {
		t.Fatalf("NewDispatcher(): %v", err)
	}
	if err := d.ValidateCompatibility("microsandbox"); err != nil {
		t.Fatalf("expected microsandbox + opencode + ACP + local loopback to be compatible, got %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := d.ValidateCompatibility("agent-vm"); err == nil {
			t.Fatal("expected agent-vm + ACP + local loopback to fail compatibility check")
		}
	}
}

func TestCompiledAgentVMBlocksDotenvWorkspace(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("agent-vm is unavailable on windows")
	}

	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatalf("newPluginRegistry(): %v", err)
	}
	rt, err := reg.Runtime("agent-vm")
	if err != nil {
		t.Fatalf("Runtime(agent-vm): %v", err)
	}

	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, ".env"), []byte("SECRET_KEY=top-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	inst, err := rt.Open(plugin.RuntimeOpenSpec{
		InstanceName:                 "proj-dotenv",
		ProjectRoot:                  projectDir,
		StateDir:                     t.TempDir(),
		Isolation:                    plugin.IsolationFull,
		GuestCredentialsAcknowledged: true,
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	err = inst.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "fichier dotenv") {
		t.Fatalf("expected production agent-vm workspace gate to block .env file, got %v", err)
	}
}

func TestCompiledMicrosandboxUsesManagedRuntimeInstaller(t *testing.T) {
	// Not parallel: exercises process-wide MSB_PATH/MSB_LIBKRUNFW_PATH handling
	// inside codebox.EnsureMSBRuntime without performing network I/O.
	t.Setenv("MSB_PATH", filepath.Join(t.TempDir(), "msb"))
	t.Setenv("MSB_LIBKRUNFW_PATH", "")

	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatalf("newPluginRegistry(): %v", err)
	}
	rt, err := reg.Runtime("microsandbox")
	if err != nil {
		t.Fatalf("Runtime(microsandbox): %v", err)
	}
	inst, err := rt.Open(plugin.RuntimeOpenSpec{
		InstanceName: "proj-install-wiring",
		ProjectRoot:  t.TempDir(),
		StateDir:     t.TempDir(),
		Isolation:    plugin.IsolationFull,
	})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}

	const wantManagedInstallerMsg = "MSB_PATH et MSB_LIBKRUNFW_PATH"
	if err := inst.Start(context.Background()); err == nil || !strings.Contains(err.Error(), wantManagedInstallerMsg) {
		t.Fatalf("compiled microsandbox Start() = %v, want managed installer error containing %q", err, wantManagedInstallerMsg)
	}
	rec, ok := inst.(plugin.Reconciler)
	if !ok {
		t.Fatal("expected microsandbox instance to implement plugin.Reconciler")
	}
	if err := rec.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), wantManagedInstallerMsg) {
		t.Fatalf("compiled microsandbox Reconcile() = %v, want managed installer error containing %q", err, wantManagedInstallerMsg)
	}
}
