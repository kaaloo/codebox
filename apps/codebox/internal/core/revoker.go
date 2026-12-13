package core

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins"
)

// RevokeReport aggregates revocation outcomes across all OS-compatible
// registered Sandbox Runtime plugins.
type RevokeReport struct {
	LiveRevoked        []string
	StoppedCleared     []string
	SkippedEnv         []string
	RevokedEnvs        []string
	Pending            []string
	PlaceholderDangles bool
}

// Revoker coordinates two-phase fail-closed credential revocation across every
// registered RuntimePlugin. The registry only accepts SecretTransportProxy
// runtimes, so no guest ever holds a raw credential and revocation never has
// to be refused:
//
//  1. Phase 1 (dry-run): queries every runtime with DryRun=true (zero
//     mutations) to discover all guest environment variables the removed
//     entry feeds (including custom credentialRef mappings) and escalate the
//     AffectsInference verdict.
//  2. Phase 2 (mutation): executes live/stopped revocation across every
//     runtime and aggregates the sorted report.
type Revoker struct {
	Registry *plugins.Registry
	StateDir string
	// ActiveCredentialRef names the active project's explicit provider
	// credentialRef when known, ensuring removing it is treated as affecting
	// inference even before any sandbox state exists.
	ActiveCredentialRef string
	// ProviderGuestEnvs supplements provider env vars discovered from Registry.
	ProviderGuestEnvs []string
}

// Revoke performs two-phase fail-closed credential revocation across all
// OS-compatible runtimes registered in r.Registry.
func (r Revoker) Revoke(ctx context.Context, req plugins.RevokeRequest) (RevokeReport, error) {
	if r.Registry == nil {
		return RevokeReport{}, errors.New("missing plugin registry")
	}
	entry := strings.TrimSpace(req.EffectiveEntry())
	if entry == "" {
		return RevokeReport{}, errors.New("credential entry name is required for revocation")
	}

	req.Entry = entry
	if req.Kind == "" {
		req.Kind = plugins.CredentialKind(entry)
	}
	if strings.TrimSpace(req.StateDir) == "" {
		req.StateDir = r.StateDir
	}

	providerEnvs := r.knownProviderGuestEnvs()
	req.GuestEnvs = mergeUniqueSorted(req.GuestEnvs, r.fallbackGuestEnvsForEntry(entry, providerEnvs))
	affectsInference := req.AffectsInference ||
		r.entryInherentlyAffectsInference(entry)

	runtimes := r.Registry.Runtimes()

	// Phase 1: dry-run every runtime to discover whether entry fed any
	// inference guest variable via persisted credentialRef state.
	dryReq := req
	dryReq.DryRun = true
	dryReq.AffectsInference = affectsInference
	for _, rt := range runtimes {
		res, err := rt.RevokeCredential(ctx, dryReq)
		if err != nil {
			return RevokeReport{}, err
		}
		for _, env := range res.RevokedEnvs {
			if isInferenceGuestEnv(env, providerEnvs) {
				affectsInference = true
			}
		}
	}

	// Phase 2: apply revocation across every runtime.
	liveReq := req
	liveReq.DryRun = false
	liveReq.AffectsInference = affectsInference

	var report RevokeReport
	for _, rt := range runtimes {
		res, err := rt.RevokeCredential(ctx, liveReq)
		if err != nil {
			return report, err
		}
		report.LiveRevoked = mergeUniqueSorted(report.LiveRevoked, res.LiveRevoked)
		report.StoppedCleared = mergeUniqueSorted(report.StoppedCleared, res.StoppedCleared)
		report.SkippedEnv = mergeUniqueSorted(report.SkippedEnv, res.SkippedEnv)
		report.RevokedEnvs = mergeUniqueSorted(report.RevokedEnvs, res.RevokedEnvs)
		report.Pending = mergeUniqueSorted(report.Pending, res.Pending)
		if res.PlaceholderDangles {
			report.PlaceholderDangles = true
		}
	}
	return report, nil
}

// RevokeInstanceBinding drops a single optional binding's proxy registration
// from one project-scoped sandbox instance across all registered
// SecretTransportProxy RuntimePlugins (live when running, next-start when
// stopped). It returns (false, false, nil) when no runtime holds the instance.
func RevokeInstanceBinding(ctx context.Context, reg *plugins.Registry, instance string, kind plugins.CredentialKind, guestEnv string) (revoked bool, live bool, err error) {
	if reg == nil {
		return false, false, errors.New("missing plugin registry for instance revocation")
	}
	inst := strings.TrimSpace(instance)
	env := strings.TrimSpace(guestEnv)
	if inst == "" || env == "" {
		return false, false, fmt.Errorf("invalid credential kind or instance (%q / %q)", kind, instance)
	}
	for _, rt := range reg.Runtimes() {
		if rt.Capabilities().SecretTransport != plugins.SecretTransportProxy {
			continue
		}
		res, rerr := rt.RevokeCredential(ctx, plugins.RevokeRequest{
			Instance:  inst,
			Entry:     string(kind),
			Kind:      kind,
			GuestEnvs: []string{env},
		})
		if rerr != nil {
			return false, false, rerr
		}
		if len(res.LiveRevoked) > 0 {
			revoked = true
			live = true
		}
		if len(res.StoppedCleared) > 0 {
			revoked = true
		}
	}
	return revoked, live, nil
}

func (r Revoker) entryInherentlyAffectsInference(entry string) bool {
	if ref := strings.TrimSpace(r.ActiveCredentialRef); ref != "" && ref == entry {
		return true
	}
	if IsProviderCredentialRef(r.Registry, entry) {
		return true
	}
	if p, err := r.Registry.Provider(entry); err == nil && p.Capabilities().RequiresAPIKey {
		return true
	}
	return false
}

func (r Revoker) knownProviderGuestEnvs() map[string]bool {
	envs := make(map[string]bool, len(r.ProviderGuestEnvs)+4)
	for _, env := range r.ProviderGuestEnvs {
		if trimmed := strings.TrimSpace(env); trimmed != "" {
			envs[trimmed] = true
		}
	}
	for _, p := range r.Registry.Providers() {
		for _, env := range providerPluginGuestEnvs(p) {
			envs[env] = true
		}
	}
	return envs
}

func providerPluginGuestEnvs(p plugins.ProviderPlugin) []string {
	if p == nil {
		return nil
	}
	caps := p.Capabilities()
	if !caps.RequiresAPIKey {
		return nil
	}
	var out []string
	for _, field := range p.ConfigFields() {
		if field.Kind == plugins.FieldSecret && strings.TrimSpace(field.EnvVar) != "" {
			out = append(out, strings.TrimSpace(field.EnvVar))
		}
	}
	meta := p.Meta()
	cfg := plugins.ProviderInstanceConfig{
		ID:   meta.ID,
		Kind: meta.ID,
		Name: meta.DisplayName,
	}
	if !caps.FixedEndpoint {
		cfg.BaseURL = "https://probe.example.com/v1"
	}
	if ep, err := p.Resolve(cfg); err == nil && strings.TrimSpace(ep.GuestAPIKeyEnv) != "" {
		out = append(out, strings.TrimSpace(ep.GuestAPIKeyEnv))
	}
	return mergeUniqueSorted(nil, out)
}

// fallbackGuestEnvsForEntry resolves conservative guest environment variable
// names an entry could feed when a sandbox's persisted state is absent or
// unreadable:
//   - Keyed provider entries ("<kind>" or canonical "<kind>:<host>") map to
//     that provider plugin's declared guest API key variable(s).
//   - Built-in optional entries ("github", "context7") map to their optional
//     guest variable plus all known provider guest variables (because a custom
//     credentialRef could have fed an inference provider from that entry).
//   - An entry matching r.ActiveCredentialRef maps to all known provider guest
//     variables.
//   - Unrecognized custom entries return nil so proxy runtimes fail closed on
//     untracked/unreadable sandboxes instead of silently skipping revocation.
func (r Revoker) fallbackGuestEnvsForEntry(entry string, providerEnvs map[string]bool) []string {
	var out []string
	allProviderEnvs := func() []string {
		res := make([]string, 0, len(providerEnvs))
		for env := range providerEnvs {
			res = append(res, env)
		}
		sort.Strings(res)
		return res
	}

	instanceProviderEnvs := func() []string {
		var res []string
		for env := range providerEnvs {
			if strings.HasPrefix(env, "CODEBOX_PROVIDER_") && strings.HasSuffix(env, "_API_KEY") {
				res = append(res, env)
			}
		}
		sort.Strings(res)
		return res
	}

	if ref := strings.TrimSpace(r.ActiveCredentialRef); ref != "" && ref == entry {
		out = mergeUniqueSorted(out, allProviderEnvs())
	}

	if p, err := r.Registry.Provider(entry); err == nil {
		out = mergeUniqueSorted(out, providerPluginGuestEnvs(p))
		out = mergeUniqueSorted(out, instanceProviderEnvs())
	} else if IsProviderCredentialRef(r.Registry, entry) {
		kind, _, _ := strings.Cut(entry, ":")
		if p, perr := r.Registry.Provider(kind); perr == nil {
			out = mergeUniqueSorted(out, providerPluginGuestEnvs(p))
		}
		out = mergeUniqueSorted(out, instanceProviderEnvs())
	}

	switch entry {
	case "github":
		out = mergeUniqueSorted(out, []string{"GITHUB_TOKEN"})
		out = mergeUniqueSorted(out, allProviderEnvs())
	case "context7":
		out = mergeUniqueSorted(out, []string{"CONTEXT7_API_KEY"})
		out = mergeUniqueSorted(out, allProviderEnvs())
	}
	return out
}

func isInferenceGuestEnv(env string, known map[string]bool) bool {
	if known[env] {
		return true
	}
	return strings.HasPrefix(env, "CODEBOX_PROVIDER_") && strings.HasSuffix(env, "_API_KEY")
}

func mergeUniqueSorted(dst, src []string) []string {
	if len(src) == 0 {
		return dst
	}
	seen := make(map[string]bool, len(dst)+len(src))
	out := make([]string, 0, len(dst)+len(src))
	for _, s := range dst {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range src {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// FormatRevokeSummary formats a concise user-facing summary of rep.
func FormatRevokeSummary(entry string, rep RevokeReport) string {
	var parts []string
	if len(rep.LiveRevoked) > 0 {
		parts = append(parts, fmt.Sprintf("live-revoked on %s", strings.Join(rep.LiveRevoked, ", ")))
	}
	if len(rep.StoppedCleared) > 0 {
		parts = append(parts, fmt.Sprintf("cleared for next start on %s", strings.Join(rep.StoppedCleared, ", ")))
	}
	if len(rep.Pending) > 0 {
		parts = append(parts, fmt.Sprintf("precautionary revocation (unconfirmed source) on %s", strings.Join(rep.Pending, ", ")))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("no active sandbox was associated with %q", entry)
	}
	return strings.Join(parts, "; ")
}
