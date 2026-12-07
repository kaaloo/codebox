package microsandbox

import (
	"net/netip"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// curatedRegistryDestinations lists the HTTPS software package registries
// added under NetworkModeRegistries for temporary dependency installation.
var curatedRegistryDestinations = []plugin.EgressDestination{
	{Host: "crates.io", Port: "443"},
	{Host: "deb.debian.org", Port: "443"},
	{Host: "dl-cdn.alpinelinux.org", Port: "443"},
	{Host: "files.pythonhosted.org", Port: "443"},
	{Host: "github.com", Port: "443"},
	{Host: "index.crates.io", Port: "443"},
	{Host: "nodejs.org", Port: "443"},
	{Host: "objects.githubusercontent.com", Port: "443"},
	{Host: "proxy.golang.org", Port: "443"},
	{Host: "pypi.org", Port: "443"},
	{Host: "registry.npmjs.org", Port: "443"},
	{Host: "release-assets.githubusercontent.com", Port: "443"},
	{Host: "security.debian.org", Port: "443"},
	{Host: "snapshot.debian.org", Port: "443"},
	{Host: "static.crates.io", Port: "443"},
	{Host: "storage.googleapis.com", Port: "443"},
	{Host: "sum.golang.org", Port: "443"},
}

// CuratedRegistryDestinations returns a copy of the curated package registries
// permitted under NetworkModeRegistries.
func CuratedRegistryDestinations() []plugin.EgressDestination {
	return append([]plugin.EgressDestination(nil), curatedRegistryDestinations...)
}

// BootstrapDestinationsForImage returns the minimal outbound bootstrap hosts
// required only when the caller explicitly overrides the prebaked guest image
// back to an unbaked upstream base image. Prebaked images require zero runtime
// package-manager network access under strict mode.
func BootstrapDestinationsForImage(image string) []plugin.EgressDestination {
	switch image {
	case UpstreamBaseImage:
		return []plugin.EgressDestination{
			{Host: "dl-cdn.alpinelinux.org", Port: "80"},
			{Host: "dl-cdn.alpinelinux.org", Port: "443"},
			{Host: "registry.npmjs.org", Port: "443"},
		}
	case UpstreamBrowserBaseImage:
		return []plugin.EgressDestination{
			{Host: "github.com", Port: "443"},
			{Host: "nodejs.org", Port: "443"},
			{Host: "objects.githubusercontent.com", Port: "443"},
			{Host: "registry.npmjs.org", Port: "443"},
			{Host: "release-assets.githubusercontent.com", Port: "443"},
			{Host: "snapshot.debian.org", Port: "443"},
		}
	default:
		return nil
	}
}

// NormalizeAllowedDestinationHost converts a secret-binding or URL host into a
// Microsandbox PolicyRule destination (plain domain or ".suffix"), rejecting
// wildcards "*", reserved network group keywords, bare TLDs, and non-public IP
// literals so allowlist rules can never punch holes into host/LAN/metadata.
func NormalizeAllowedDestinationHost(raw string) (string, bool) {
	h := strings.ToLower(strings.TrimSpace(raw))
	h = strings.TrimSuffix(h, ".")
	if h == "" || h == "*" || strings.ContainsAny(h, " \t\r\n/") {
		return "", false
	}
	if strings.HasPrefix(h, "*.") {
		h = "." + strings.TrimPrefix(h, "*.")
	}
	if strings.Contains(h, "*") {
		return "", false
	}
	switch h {
	case ".", "public", "private", "host", "loopback", "link-local", "metadata", "multicast", LocalModelHost:
		return "", false
	}
	if strings.HasPrefix(h, ".") {
		if !strings.Contains(h[1:], ".") {
			return "", false
		}
		return h, true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		addr = addr.WithZone("").Unmap()
		if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
			return "", false
		}
		return addr.String(), true
	}
	return h, true
}

// StrictAllowedDestinations derives the deterministic, sorted outbound TCP
// destinations permitted under strict/registries egress modes from generic
// core destinations, approved secret bindings, and optional unbaked image
// bootstrap hosts.
func StrictAllowedDestinations(image string, extra []plugin.EgressDestination, bindings []SecretBindingSpec) []plugin.EgressDestination {
	seen := make(map[plugin.EgressDestination]struct{})
	add := func(host, port string) {
		h, ok := NormalizeAllowedDestinationHost(host)
		if !ok {
			return
		}
		p := strings.TrimSpace(port)
		if p == "" {
			p = "443"
		}
		seen[plugin.EgressDestination{Host: h, Port: p}] = struct{}{}
	}

	for _, d := range BootstrapDestinationsForImage(image) {
		add(d.Host, d.Port)
	}
	for _, d := range extra {
		add(d.Host, d.Port)
	}

	hasGitHubBinding := false
	for _, b := range bindings {
		for _, h := range b.AllowHosts {
			add(h, "443")
			if strings.EqualFold(strings.TrimSpace(h), "github.com") {
				hasGitHubBinding = true
			}
		}
		for _, h := range b.AllowPlaceholderFor {
			add(h, "443")
		}
	}
	if hasGitHubBinding && image == UpstreamBaseImage {
		add("objects.githubusercontent.com", "443")
		add("release-assets.githubusercontent.com", "443")
	}

	out := make([]plugin.EgressDestination, 0, len(seen))
	for dest := range seen {
		out = append(out, dest)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Port < out[j].Port
	})
	return out
}

// AllowedDestinationKeys formats sorted "host:port" keys for reconcile state.
func AllowedDestinationKeys(dests []plugin.EgressDestination) []string {
	if len(dests) == 0 {
		return nil
	}
	out := make([]string, 0, len(dests))
	for _, d := range dests {
		out = append(out, d.Host+":"+d.Port)
	}
	sort.Strings(out)
	return out
}

// HasAddedDestinations reports whether desired introduces any destination
// absent from applied (adding an egress destination is creation-fixed).
func HasAddedDestinations(applied, desired []string) bool {
	existing := make(map[string]struct{}, len(applied))
	for _, d := range applied {
		existing[d] = struct{}{}
	}
	for _, d := range desired {
		if _, ok := existing[d]; !ok {
			return true
		}
	}
	return false
}
