package codebox

import (
	"fmt"
	"net/netip"
	"net/url"
	"sort"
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

// msbAllowedDestination is one exact domain (or ".suffix") + TCP port allowed
// for Microsandbox outbound traffic under strict/registries network modes.
type msbAllowedDestination struct {
	Host string
	Port string
}

// curatedRegistryDestinations lists the HTTPS package registries allowed in
// temporary NetworkModeRegistries sessions for dependency installation.
var curatedRegistryDestinations = []msbAllowedDestination{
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

// msbBootstrapDestinationsForImage returns the minimal outbound hosts required
// for first-boot guest provisioning when a caller explicitly overrides
// CODEBOX_GUEST_IMAGE / CODEBOX_BROWSER_IMAGE back to an unbaked upstream base
// image (msbBaseImage / msbBrowserBaseImage). For the default prebaked guest
// images (msbImage / msbBrowserImage, #549) and any custom prebaked image,
// this returns nil so strict mode permits zero package-manager downloads.
func msbBootstrapDestinationsForImage(image string) []msbAllowedDestination {
	switch image {
	case msbBaseImage:
		return []msbAllowedDestination{
			{Host: "dl-cdn.alpinelinux.org", Port: "80"},
			{Host: "dl-cdn.alpinelinux.org", Port: "443"},
			{Host: "registry.npmjs.org", Port: "443"},
		}
	case msbBrowserBaseImage:
		return []msbAllowedDestination{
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

// msbStrictAllowedDestinations derives the deterministic, sorted set of exact
// outbound HTTPS/TCP destinations required by configured LLM providers,
// explicitly approved proxy bindings, enabled remote MCP servers, and
// (when explicitly overridden to an unbaked base image) guest bootstrap hosts.
func msbStrictAllowedDestinations(image string, providers []InferenceProvider, bindings []msbSecretBinding, mcpIDs []string) []msbAllowedDestination {
	seen := make(map[msbAllowedDestination]struct{})
	add := func(host, port string) {
		h, ok := normalizeAllowedDestinationHost(host)
		if !ok {
			return
		}
		p := strings.TrimSpace(port)
		if p == "" {
			p = "443"
		}
		seen[msbAllowedDestination{Host: h, Port: p}] = struct{}{}
	}
	for _, d := range msbBootstrapDestinationsForImage(image) {
		add(d.Host, d.Port)
	}
	addURL := func(raw string) {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Hostname() == "" {
			return
		}
		port := u.Port()
		if port == "" {
			if strings.EqualFold(u.Scheme, "http") {
				port = "80"
			} else {
				port = "443"
			}
		}
		add(u.Hostname(), port)
	}

	if len(providers) == 0 {
		add(msbAllowHost, "443")
	} else {
		for _, p := range providers {
			switch p.Kind {
			case ProviderMistral:
				if p.BaseURL != "" {
					addURL(p.BaseURL)
				} else {
					addURL(mistralBaseURL)
				}
			case ProviderOpenAICompatible:
				if p.BaseURL != "" {
					addURL(p.BaseURL)
				} else {
					add(msbAllowHost, "443")
				}
			case ProviderLocal:
				// Handled via the narrow host:<LocalModelPort> rule, never a domain rule.
			}
		}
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
	// On unbaked standard base overrides with GitHub binding approved,
	// githubCLIInstallScript fetches the SHA-256-verified gh release tarball
	// via GitHub release asset redirects. Prebaked msbImage already ships gh.
	if hasGitHubBinding && image == msbBaseImage {
		add("objects.githubusercontent.com", "443")
		add("release-assets.githubusercontent.com", "443")
	}

	for _, id := range mcpIDs {
		if connector, ok := mcpCatalogue[id]; ok && connector.Endpoint != "" {
			addURL(connector.Endpoint)
		}
	}

	out := make([]msbAllowedDestination, 0, len(seen))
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

// normalizeAllowedDestinationHost converts a secret-binding or URL host into a
// Microsandbox PolicyRule.Destination value (plain domain or ".suffix"), while
// refusing wildcard "*" and reserved network-group keywords so a misconfigured
// host can never accidentally open broad network classes.
func normalizeAllowedDestinationHost(raw string) (string, bool) {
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
	// Reject bare "." or reserved Microsandbox group names.
	switch h {
	case ".", "public", "private", "host", "loopback", "link-local", "metadata", "multicast", LocalModelHost:
		return "", false
	}
	if strings.HasPrefix(h, ".") {
		// Require at least two labels after the leading dot (e.g. ".example.com",
		// never bare TLD suffixes like ".com").
		if !strings.Contains(h[1:], ".") {
			return "", false
		}
		return h, true
	}
	// Reject non-public IP literals (private, loopback, link-local, metadata,
	// multicast, unspecified) so allowlist rules never punch holes into LAN/host.
	if addr, err := netip.ParseAddr(h); err == nil {
		addr = addr.WithZone("").Unmap()
		if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
			return "", false
		}
		return addr.String(), true
	}
	return h, true
}

func msbAllowedDestinationKeys(dests []msbAllowedDestination) []string {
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

// hasAddedDestinations reports whether desired contains any destination absent
// from applied. Removing a destination (for example after revoking a secret
// binding) does NOT require recreating the VM: the secret proxy removes the
// revoked credential in place via OpRefreshCredentials + OpRestartVM.
// Callers distinguish legacy unrecorded state via InstanceState.NetworkMode;
// an empty applied slice on a recorded policy is a valid empty allowlist.
func hasAddedDestinations(applied, desired []string) bool {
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
