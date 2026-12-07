package agentutil

import (
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// ShellQuote wraps s in POSIX single quotes, escaping embedded single quotes.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// EffectiveGuestBaseURL returns the guest-reachable base URL for ep, falling
// back to HostBaseURL when the endpoint did not need runtime loopback rewriting.
func EffectiveGuestBaseURL(ep plugin.InferenceEndpoint) string {
	if u := strings.TrimSpace(ep.GuestBaseURL); u != "" {
		return u
	}
	return strings.TrimSpace(ep.HostBaseURL)
}

// DefaultModelFromEndpoints picks the preferred "<instanceID>/<modelID>" across
// endpoints, preferring the first model marked Default: true (that satisfies
// filter when non-nil) and otherwise falling back to the first matching model.
func DefaultModelFromEndpoints(endpoints []plugin.InferenceEndpoint, filter func(plugin.ModelSpec) bool) string {
	var firstFallback string
	for _, ep := range endpoints {
		inst := strings.TrimSpace(ep.InstanceID)
		if inst == "" {
			continue
		}
		for _, m := range ep.Models {
			if filter != nil && !filter(m) {
				continue
			}
			id := m.EffectiveID()
			if id == "" {
				continue
			}
			ref := inst + "/" + id
			if m.Default {
				return ref
			}
			if firstFallback == "" {
				firstFallback = ref
			}
		}
	}
	return firstFallback
}
