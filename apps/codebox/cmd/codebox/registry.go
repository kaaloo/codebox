package main

import (
	"fmt"
	"sort"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// registrarEntry binds one compile-time plugin registrar with a deterministic
// priority order independent of Go init() file ordering. Build-tagged files
// (//go:build !no_<plugin>) append their registrar via registerPlugin.
type registrarEntry struct {
	order int
	name  string
	apply func(*plugin.Registry) error
}

var compiledRegistrars []registrarEntry

// registerPlugin appends a build-time plugin registrar executed whenever a
// fresh plugin.Registry is constructed.
func registerPlugin(order int, name string, apply func(*plugin.Registry) error) {
	compiledRegistrars = append(compiledRegistrars, registrarEntry{
		order: order,
		name:  name,
		apply: apply,
	})
}

// defaultBuildDefaults defines the preferred plugin IDs for the standard
// codebox distribution. Any default excluded at compile time (via build tags)
// or unsupported on the host OS falls back to the first OS-compatible plugin
// in registration order.
func defaultBuildDefaults() plugin.BuildDefaults {
	return plugin.BuildDefaults{
		Runtime:      "microsandbox",
		Agent:        "opencode",
		Provider:     "openai-compatible",
		SecretSource: "local",
	}
}

// newPluginRegistry constructs a fresh, isolated plugin registry populated
// from all compile-time registrars in deterministic (order, name) order.
func newPluginRegistry(opts ...plugin.RegistryOption) (*plugin.Registry, error) {
	return buildPluginRegistryFrom(compiledRegistrars, opts...)
}

func buildPluginRegistryFrom(entries []registrarEntry, opts ...plugin.RegistryOption) (*plugin.Registry, error) {
	allOpts := make([]plugin.RegistryOption, 0, len(opts)+1)
	allOpts = append(allOpts, plugin.WithDefaults(defaultBuildDefaults()))
	allOpts = append(allOpts, opts...)
	reg := plugin.NewRegistry(allOpts...)

	sorted := append([]registrarEntry(nil), entries...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].order != sorted[j].order {
			return sorted[i].order < sorted[j].order
		}
		return sorted[i].name < sorted[j].name
	})
	for _, entry := range sorted {
		if entry.apply == nil {
			return nil, fmt.Errorf("module plugin %q : fonction d'enregistrement absente", entry.name)
		}
		if err := entry.apply(reg); err != nil {
			return nil, fmt.Errorf("enregistrement du module plugin %q : %w", entry.name, err)
		}
	}
	if err := reg.Validate(); err != nil {
		return nil, err
	}
	return reg, nil
}

// compiledPluginModules returns the deterministic list of compiled-in plugin
// registrar names wired into this binary.
func compiledPluginModules() []string {
	sorted := append([]registrarEntry(nil), compiledRegistrars...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].order != sorted[j].order {
			return sorted[i].order < sorted[j].order
		}
		return sorted[i].name < sorted[j].name
	})
	out := make([]string, 0, len(sorted))
	for _, entry := range sorted {
		out = append(out, entry.name)
	}
	return out
}
