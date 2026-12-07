//go:build !no_microsandbox && !no_agentvm && !no_opencode && !no_openaicompat && !no_local

package main

import (
	"reflect"
	"runtime"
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
