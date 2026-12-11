// Package core implements codebox's runtime-, agent-, provider-, and
// secret-source-agnostic orchestration and security policy enforcement.
//
// Core depends exclusively on packages/plugins (root package) and the Go
// standard library; it never imports concrete plugins or plugin helper
// subpackages.
package core

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins"
)

// CanonicalCredentialRef derives the host-bound host-store reference
// ("<kind>:<host>") for a keyed InferenceEndpoint. Keyless endpoints (such as
// local loopback servers) have no credential reference and return "".
func CanonicalCredentialRef(ep plugins.InferenceEndpoint) string {
	if !ep.RequiresKey || len(ep.AllowHosts) == 0 {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(ep.AllowHosts[0]))
	if host == "" {
		return ""
	}
	return ep.Kind + ":" + host
}

// ValidateCredentialRef enforces that an explicit credentialRef matches the
// endpoint's provider kind and canonical allow-host, preventing cross-provider
// or cross-host credential reuse. Keyless endpoints forbid any credentialRef.
func ValidateCredentialRef(ep plugins.InferenceEndpoint, ref string) error {
	trimmed := strings.TrimSpace(ref)
	if !ep.RequiresKey {
		if trimmed != "" {
			return fmt.Errorf("provider %q does not use an API key; remove credentialRef %q", ep.InstanceID, trimmed)
		}
		return nil
	}
	if trimmed == "" {
		return nil
	}
	expected := CanonicalCredentialRef(ep)
	if expected == "" {
		return fmt.Errorf("provider %q has no canonical host to validate credentialRef %q", ep.InstanceID, trimmed)
	}
	if trimmed != expected {
		return fmt.Errorf("credentialRef %q does not belong to provider %s and host %s; expected: %s",
			trimmed, ep.Kind, ep.AllowHosts[0], expected)
	}
	return nil
}

// IsProviderCredentialRef reports whether ref has the canonical "<kind>:<host>"
// syntax for a keyed provider plugin registered in reg. For fixed-endpoint
// providers, host must match that provider's canonical fixed host.
func IsProviderCredentialRef(reg *plugins.Registry, ref string) bool {
	if reg == nil || ref == "" || ref != strings.TrimSpace(ref) {
		return false
	}
	kind, host, found := strings.Cut(ref, ":")
	if !found || kind == "" || host == "" || host != strings.ToLower(host) {
		return false
	}
	if !plugins.IsDNSName(host) {
		return false
	}
	p, err := reg.Provider(kind)
	if err != nil || !p.Capabilities().RequiresAPIKey {
		return false
	}
	if p.Capabilities().FixedEndpoint {
		ep, err := p.Resolve(plugins.ProviderInstanceConfig{Kind: kind})
		if err != nil || len(ep.AllowHosts) == 0 {
			return false
		}
		return strings.ToLower(ep.AllowHosts[0]) == host
	}
	return true
}

// ResolveProviderEndpoints resolves configured provider instances through reg,
// enforces multi-instance, host-disjointness, env-uniqueness, and
// host-bound credentialRef invariants, and translates host-loopback ports via
// rt when a runtime is provided.
func ResolveProviderEndpoints(reg *plugins.Registry, rt plugins.RuntimePlugin, configs []plugins.ProviderInstanceConfig) ([]plugins.InferenceEndpoint, error) {
	if reg == nil {
		return nil, fmt.Errorf("missing plugin registry")
	}
	if len(configs) == 0 {
		return nil, fmt.Errorf("at least one inference provider is required")
	}

	seenSingleKind := make(map[string]bool)
	seenInstances := make(map[string]bool, len(configs))
	seenKeyedHosts := make(map[string]string, len(configs))
	seenGuestEnvs := make(map[string]string, len(configs))
	seenLocalPorts := make(map[int]string, len(configs))

	out := make([]plugins.InferenceEndpoint, 0, len(configs))
	for _, cfg := range configs {
		p, err := reg.Provider(cfg.Kind)
		if err != nil {
			return nil, err
		}
		caps := p.Capabilities()
		if !caps.MultiInstance {
			if seenSingleKind[cfg.Kind] {
				return nil, fmt.Errorf("provider %q is configured multiple times", cfg.Kind)
			}
			seenSingleKind[cfg.Kind] = true
		}

		ep, err := p.Resolve(cfg)
		if err != nil {
			return nil, err
		}
		if ep.Kind == "" {
			ep.Kind = cfg.Kind
		}
		if err := plugins.ValidatePluginID(ep.InstanceID); err != nil {
			return nil, fmt.Errorf("invalid instance ID for provider %q: %w", cfg.Kind, err)
		}
		if seenInstances[ep.InstanceID] {
			return nil, fmt.Errorf("provider instance %q is configured multiple times", ep.InstanceID)
		}
		seenInstances[ep.InstanceID] = true

		if !ep.Protocol.Valid() {
			return nil, fmt.Errorf("provider %q declares unknown inference protocol %q", ep.InstanceID, ep.Protocol)
		}
		if err := ValidateCredentialRef(ep, ep.CredentialRef); err != nil {
			return nil, err
		}

		if caps.RequiresHostLoop || ep.LocalPort > 0 {
			if ep.LocalPort < 1 || ep.LocalPort > 65535 {
				return nil, fmt.Errorf("local provider %q does not specify a valid loopback port", ep.InstanceID)
			}
			if prev, dup := seenLocalPorts[ep.LocalPort]; dup {
				return nil, fmt.Errorf("local providers %q and %q use the same port %d", prev, ep.InstanceID, ep.LocalPort)
			}
			seenLocalPorts[ep.LocalPort] = ep.InstanceID

			if rt != nil {
				if !rt.Capabilities().SupportsHostLoopback {
					return nil, fmt.Errorf("provider %q requires host loopback access not supported by runtime %s", ep.InstanceID, rt.Meta().DisplayName)
				}
				guestURL, err := rt.GuestLoopbackURL(ep.LocalPort)
				if err != nil {
					return nil, fmt.Errorf("translating local URL for %q: %w", ep.InstanceID, err)
				}
				if strings.TrimSpace(guestURL) == "" {
					return nil, fmt.Errorf("runtime %s returned an empty guest loopback URL for port %d", rt.Meta().DisplayName, ep.LocalPort)
				}
				ep.GuestBaseURL = guestURL
				if len(ep.AllowHosts) == 0 {
					if u, perr := url.Parse(guestURL); perr == nil && u.Hostname() != "" {
						ep.AllowHosts = []string{strings.ToLower(u.Hostname())}
					}
				}
			}
		}

		if ep.RequiresKey {
			if len(ep.AllowHosts) == 0 {
				return nil, fmt.Errorf("provider %q requires at least one allowed host", ep.InstanceID)
			}
			normalizedHosts := make([]string, 0, len(ep.AllowHosts))
			for _, rawHost := range ep.AllowHosts {
				host := strings.ToLower(strings.TrimSpace(rawHost))
				if !plugins.IsDNSName(host) {
					return nil, fmt.Errorf("provider %q declares invalid allowed host %q", ep.InstanceID, rawHost)
				}
				if prev, dup := seenKeyedHosts[host]; dup {
					return nil, fmt.Errorf("providers %q and %q share host %s: a credential must have a single destination", prev, ep.InstanceID, host)
				}
				seenKeyedHosts[host] = ep.InstanceID
				normalizedHosts = append(normalizedHosts, host)
			}
			ep.AllowHosts = normalizedHosts

			envName := strings.TrimSpace(ep.GuestAPIKeyEnv)
			if envName == "" {
				return nil, fmt.Errorf("provider %q does not specify a guest environment variable for its API key", ep.InstanceID)
			}
			if prev, dup := seenGuestEnvs[envName]; dup {
				return nil, fmt.Errorf("providers %q and %q share guest variable %s", prev, ep.InstanceID, envName)
			}
			seenGuestEnvs[envName] = ep.InstanceID
			ep.GuestAPIKeyEnv = envName
		}

		out = append(out, ep)
	}
	return out, nil
}

// ValidateProjectProviders prevents a repository-controlled project manifest
// from redirecting an unpinned host credential to an arbitrary endpoint or
// opening an unapproved host-loopback port without host-local consent.
func ValidateProjectProviders(reg *plugins.Registry, projectConfigs, userConfigs []plugins.ProviderInstanceConfig) error {
	if len(projectConfigs) == 0 {
		return nil
	}
	resolvedProject, err := ResolveProviderEndpoints(reg, nil, projectConfigs)
	if err != nil {
		return err
	}

	approvedLocalPorts := make(map[int]bool)
	approvedUnpinnedCreds := make(map[string]bool)
	for _, us := range userConfigs {
		p, perr := reg.Provider(us.Kind)
		if perr != nil {
			continue
		}
		ep, rerr := p.Resolve(us)
		if rerr != nil {
			continue
		}
		if p.Capabilities().RequiresHostLoop || ep.LocalPort > 0 {
			if ep.LocalPort > 0 {
				approvedLocalPorts[ep.LocalPort] = true
			}
			continue
		}
		if !ep.RequiresKey || p.Capabilities().FixedEndpoint || strings.TrimSpace(ep.CredentialRef) != "" {
			continue
		}
		credKind := effectiveCredentialKind(ep)
		// Bind host approval to the exact credential-bearing instance (kind,
		// instance ID, guest env, host) so neither a named instance nor the
		// default instance can authorize redirecting another instance's
		// credential to a different host, while matching multi-instance
		// user settings remain accepted when inherited into a project.
		for _, host := range ep.AllowHosts {
			approvedUnpinnedCreds[unpinnedApprovalKey(credKind, ep.InstanceID, ep.GuestAPIKeyEnv, host)] = true
		}
	}

	for _, ep := range resolvedProject {
		p, err := reg.Provider(ep.Kind)
		if err != nil {
			return err
		}
		caps := p.Capabilities()
		if caps.RequiresHostLoop || ep.LocalPort > 0 {
			if !approvedLocalPorts[ep.LocalPort] {
				return fmt.Errorf(
					"project local server (%q, port %d) is not approved in your local settings; a repository cannot open a host loopback port without local approval",
					ep.InstanceID, ep.LocalPort,
				)
			}
			continue
		}
		if !ep.RequiresKey || caps.FixedEndpoint || strings.TrimSpace(ep.CredentialRef) != "" {
			continue
		}
		credKind := effectiveCredentialKind(ep)
		for _, host := range ep.AllowHosts {
			if !approvedUnpinnedCreds[unpinnedApprovalKey(credKind, ep.InstanceID, ep.GuestAPIKeyEnv, host)] {
				ref := CanonicalCredentialRef(ep)
				return fmt.Errorf(
					"project provider %q (%s) does not specify credentialRef and its host is not approved in your local settings; add credentialRef %q to the project manifest and save the key with 'codebox auth add %s'",
					ep.InstanceID, host, ref, ref,
				)
			}
		}
	}
	return nil
}

func unpinnedApprovalKey(credKind plugins.CredentialKind, instanceID, guestEnv, host string) string {
	return string(credKind) + "\x00" + strings.TrimSpace(instanceID) + "\x00" + strings.TrimSpace(guestEnv) + "\x00" + strings.ToLower(strings.TrimSpace(host))
}

// BuildProviderSecretBindings constructs non-secret proxy binding metadata for
// all keyed inference endpoints plus optional host-approved bindings (such as
// GitHub), enforcing disjoint AllowHosts and GuestEnvs across the full set and
// propagating provider AllowHosts to optional bindings' AllowPlaceholderFor so
// inert placeholders in agent outputs do not trigger proxy 403 errors.
func BuildProviderSecretBindings(endpoints []plugins.InferenceEndpoint, optionalBindings []plugins.SecretBinding) ([]plugins.SecretBinding, error) {
	bindings := make([]plugins.SecretBinding, 0, len(endpoints)+len(optionalBindings))
	seenHosts := make(map[string]string)
	seenEnvs := make(map[string]bool)
	providerHostSet := make(map[string]bool)

	for _, ep := range endpoints {
		if !ep.RequiresKey {
			continue
		}
		if len(ep.AllowHosts) == 0 {
			return nil, fmt.Errorf("provider %q has no allowed host for its secret binding", ep.InstanceID)
		}
		if strings.TrimSpace(ep.GuestAPIKeyEnv) == "" {
			return nil, fmt.Errorf("provider %q has no guest variable for its secret binding", ep.InstanceID)
		}
		if seenEnvs[ep.GuestAPIKeyEnv] {
			return nil, fmt.Errorf("duplicate guest environment variable: %s", ep.GuestAPIKeyEnv)
		}
		seenEnvs[ep.GuestAPIKeyEnv] = true

		hosts := make([]string, 0, len(ep.AllowHosts))
		for _, rawHost := range ep.AllowHosts {
			host := strings.ToLower(strings.TrimSpace(rawHost))
			if !plugins.IsDNSName(host) {
				return nil, fmt.Errorf("invalid allowed host %q for %q", rawHost, ep.InstanceID)
			}
			if prev, dup := seenHosts[host]; dup {
				return nil, fmt.Errorf("secret binding host conflict %q between %s and %s", host, prev, ep.GuestAPIKeyEnv)
			}
			seenHosts[host] = ep.GuestAPIKeyEnv
			providerHostSet[host] = true
			hosts = append(hosts, host)
		}

		kind := effectiveCredentialKind(ep)
		bindings = append(bindings, plugins.SecretBinding{
			Kind:       kind,
			GuestEnv:   ep.GuestAPIKeyEnv,
			AllowHosts: hosts,
			Optional:   false,
			Provider:   true,
		})
	}

	for _, opt := range optionalBindings {
		if strings.TrimSpace(opt.GuestEnv) == "" {
			return nil, fmt.Errorf("optional secret binding missing guest variable")
		}
		if seenEnvs[opt.GuestEnv] {
			return nil, fmt.Errorf("duplicate guest environment variable: %s", opt.GuestEnv)
		}
		seenEnvs[opt.GuestEnv] = true

		ownHosts := make(map[string]bool, len(opt.AllowHosts))
		normalizedHosts := make([]string, 0, len(opt.AllowHosts))
		for _, rawHost := range opt.AllowHosts {
			host := strings.ToLower(strings.TrimSpace(rawHost))
			if !plugins.IsDNSName(host) {
				return nil, fmt.Errorf("invalid allowed host %q for %s", rawHost, opt.GuestEnv)
			}
			if prev, dup := seenHosts[host]; dup {
				return nil, fmt.Errorf("secret binding host conflict %q between %s and %s", host, prev, opt.GuestEnv)
			}
			seenHosts[host] = opt.GuestEnv
			ownHosts[host] = true
			normalizedHosts = append(normalizedHosts, host)
		}

		placeholderHosts := mergePlaceholderHosts(opt.AllowPlaceholderFor, providerHostSet, ownHosts)
		copied := opt
		copied.AllowHosts = normalizedHosts
		copied.AllowPlaceholderFor = placeholderHosts
		bindings = append(bindings, copied)
	}

	return bindings, nil
}

func effectiveCredentialKind(ep plugins.InferenceEndpoint) plugins.CredentialKind {
	if ref := strings.TrimSpace(ep.CredentialRef); ref != "" {
		return plugins.CredentialKind(ref)
	}
	if ep.InstanceID != ep.Kind {
		if canonical := CanonicalCredentialRef(ep); canonical != "" {
			return plugins.CredentialKind(canonical)
		}
	}
	return plugins.CredentialKind(ep.Kind)
}

func mergePlaceholderHosts(existing []string, providerHosts, ownHosts map[string]bool) []string {
	seen := make(map[string]bool)
	var out []string
	for _, raw := range existing {
		h := strings.ToLower(strings.TrimSpace(raw))
		if h == "" || ownHosts[h] || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	for h := range providerHosts {
		if ownHosts[h] || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}
