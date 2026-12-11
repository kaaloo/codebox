package main

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/plugins"
)

type stubProvider struct {
	id string
}

func (s stubProvider) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: s.id, DisplayName: s.id}
}
func (s stubProvider) Capabilities() plugins.ProviderCapabilities {
	return plugins.ProviderCapabilities{}
}
func (s stubProvider) ConfigFields() []plugins.FieldSpec { return nil }
func (s stubProvider) Resolve(plugins.ProviderInstanceConfig) (plugins.InferenceEndpoint, error) {
	return plugins.InferenceEndpoint{}, nil
}
func (s stubProvider) VerifyCredential(context.Context, plugins.InferenceEndpoint, string, *http.Client) error {
	return nil
}
func (s stubProvider) ListModels(context.Context, plugins.InferenceEndpoint, string, plugins.CatalogCache, *http.Client) ([]plugins.ModelSpec, error) {
	return nil, nil
}

func TestDefaultBuildDefaultsUseGenericOpenAICompatible(t *testing.T) {
	t.Parallel()

	defaults := defaultBuildDefaults()
	if defaults.Runtime != "microsandbox" {
		t.Fatalf("Runtime default = %q, want microsandbox", defaults.Runtime)
	}
	if defaults.Agent != "opencode" {
		t.Fatalf("Agent default = %q, want opencode", defaults.Agent)
	}
	if defaults.Provider != "openai-compatible" {
		t.Fatalf("Provider default = %q, want openai-compatible", defaults.Provider)
	}
	if defaults.SecretSource != "local" {
		t.Fatalf("SecretSource default = %q, want local", defaults.SecretSource)
	}
}

func TestBuildPluginRegistryDeterministicOrderingAndIsolation(t *testing.T) {
	t.Parallel()

	entries := []registrarEntry{
		{
			order: 20,
			name:  "provider/mistral",
			apply: func(r *plugins.Registry) error { return r.RegisterProvider(stubProvider{id: "mistral"}) },
		},
		{
			order: 10,
			name:  "provider/z-second",
			apply: func(r *plugins.Registry) error { return r.RegisterProvider(stubProvider{id: "z-second"}) },
		},
		{
			order: 10,
			name:  "provider/a-first",
			apply: func(r *plugins.Registry) error { return r.RegisterProvider(stubProvider{id: "a-first"}) },
		},
	}

	reg1, err := buildPluginRegistryFrom(entries, plugins.WithGOOS("linux"))
	if err != nil {
		t.Fatalf("buildPluginRegistryFrom: %v", err)
	}
	reg2, err := buildPluginRegistryFrom(entries, plugins.WithGOOS("darwin"))
	if err != nil {
		t.Fatalf("buildPluginRegistryFrom second instance: %v", err)
	}
	if reg1 == reg2 {
		t.Fatal("expected distinct isolated Registry instances")
	}

	var gotIDs []string
	for _, p := range reg1.Providers() {
		gotIDs = append(gotIDs, p.Meta().ID)
	}
	wantIDs := []string{"a-first", "z-second", "mistral"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("provider order = %v, want %v", gotIDs, wantIDs)
	}

	// Default provider "openai-compatible" is absent here -> falls back to first registered ("a-first").
	def, err := reg1.DefaultProvider()
	if err != nil || def.Meta().ID != "a-first" {
		t.Fatalf("DefaultProvider fallback = (%v, %v), want a-first", def, err)
	}
}

func TestBuildPluginRegistryRejectsNilApplyAndPropagatesError(t *testing.T) {
	t.Parallel()

	if _, err := buildPluginRegistryFrom([]registrarEntry{{order: 1, name: "broken", apply: nil}}); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("expected error naming nil registrar, got %v", err)
	}

	dupEntries := []registrarEntry{
		{order: 1, name: "p1", apply: func(r *plugins.Registry) error { return r.RegisterProvider(stubProvider{id: "dup"}) }},
		{order: 2, name: "p2", apply: func(r *plugins.Registry) error { return r.RegisterProvider(stubProvider{id: "dup"}) }},
	}
	if _, err := buildPluginRegistryFrom(dupEntries); err == nil || !strings.Contains(err.Error(), "p2") {
		t.Fatalf("expected error propagating duplicate registration from p2, got %v", err)
	}
}

func TestRegisterPluginAndNewPluginRegistry(t *testing.T) {
	saved := append([]registrarEntry(nil), compiledRegistrars...)
	t.Cleanup(func() { compiledRegistrars = saved })

	compiledRegistrars = nil
	registerPlugin(30, "provider/local", func(r *plugins.Registry) error {
		return r.RegisterProvider(stubProvider{id: "local"})
	})
	registerPlugin(10, "provider/openaicompat", func(r *plugins.Registry) error {
		return r.RegisterProvider(stubProvider{id: "openai-compatible"})
	})

	modules := compiledPluginModules()
	wantModules := []string{"provider/openaicompat", "provider/local"}
	if !reflect.DeepEqual(modules, wantModules) {
		t.Fatalf("compiledPluginModules() = %v, want %v", modules, wantModules)
	}

	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatalf("newPluginRegistry(): %v", err)
	}
	def, err := reg.DefaultProvider()
	if err != nil || def.Meta().ID != "openai-compatible" {
		t.Fatalf("DefaultProvider() = (%v, %v), want openai-compatible", def, err)
	}
}
