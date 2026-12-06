//go:build !no_openaicompat && !no_mistral && !no_local

package main

import (
	"reflect"
	"testing"
)

func TestCompiledProviderPluginsRegisteredInOrder(t *testing.T) {
	t.Parallel()

	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatalf("newPluginRegistry(): %v", err)
	}

	var gotIDs []string
	for _, p := range reg.Providers() {
		gotIDs = append(gotIDs, p.Meta().ID)
	}
	wantIDs := []string{"openai-compatible", "mistral", "local"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("compiled providers = %v, want %v", gotIDs, wantIDs)
	}

	def, err := reg.DefaultProvider()
	if err != nil || def.Meta().ID != "openai-compatible" {
		t.Fatalf("DefaultProvider() = (%v, %v), want openai-compatible", def, err)
	}
}
