//go:build !no_opencode && !no_pi

package main

import (
	"reflect"
	"testing"
)

func TestCompiledAgentPluginsRegisteredInOrder(t *testing.T) {
	t.Parallel()

	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatalf("newPluginRegistry(): %v", err)
	}

	var gotIDs []string
	for _, a := range reg.Agents() {
		gotIDs = append(gotIDs, a.Meta().ID)
	}
	wantIDs := []string{"opencode", "pi"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("compiled agents = %v, want %v", gotIDs, wantIDs)
	}

	def, err := reg.DefaultAgent()
	if err != nil || def.Meta().ID != "opencode" {
		t.Fatalf("DefaultAgent() = (%v, %v), want opencode", def, err)
	}
}
