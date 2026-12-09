package codebox

import (
	"fmt"
	"strings"
)

// NetworkMode controls outbound Internet egress for Microsandbox sandboxes
// (#552, ANSSI-PA-119 R35 / ANSSI-PA-114 3.9.10).
type NetworkMode string

const (
	// NetworkModeStrict is the default: deny-by-default egress permitting only
	// gateway DNS, configured LLM provider endpoints, explicitly approved
	// secret/GitHub binding hosts, enabled curated remote MCP endpoints, and
	// an optional local model server port. OpenCode webfetch/websearch are off.
	NetworkModeStrict NetworkMode = "strict"
	// NetworkModeRegistries is a temporary session-scoped DX mode that adds a
	// curated allowlist of software package registries on top of strict mode so
	// developers can install dependencies without opening unrestricted web
	// egress or webfetch/websearch.
	NetworkModeRegistries NetworkMode = "registries"
	// NetworkModeOpen is a temporary session-scoped DX mode permitting public
	// Internet egress (still blocking private LAN, loopback, link-local, and
	// cloud metadata) and enabling OpenCode webfetch/websearch for deep search.
	NetworkModeOpen NetworkMode = "open"
)

// ParseNetworkMode validates a user-supplied network mode string. Empty string
// defaults to NetworkModeStrict.
func ParseNetworkMode(raw string) (NetworkMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(NetworkModeStrict):
		return NetworkModeStrict, nil
	case string(NetworkModeRegistries):
		return NetworkModeRegistries, nil
	case string(NetworkModeOpen):
		return NetworkModeOpen, nil
	default:
		return "", fmt.Errorf("mode réseau non pris en charge %q (attendu : strict, registries ou open)", raw)
	}
}

// Effective normalizes an empty NetworkMode to NetworkModeStrict.
func (m NetworkMode) Effective() NetworkMode {
	if m == "" {
		return NetworkModeStrict
	}
	return m
}

// AllowsWebTools reports whether OpenCode webfetch and websearch permissions
// should be enabled in this mode.
func (m NetworkMode) AllowsWebTools() bool {
	return m.Effective() == NetworkModeOpen
}
