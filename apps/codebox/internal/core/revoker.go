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
// registered RuntimePlugin:
//
//  1. Phase 1a (Proxy dry-run): queries every SecretTransportProxy runtime with
//     DryRun=true (zero mutations) to discover all guest environment variables
//     the removed entry feeds (including custom credentialRef mappings).
//  2. Phase 1b (Plaintext fail-closed guard): queries every
//     SecretTransportPlaintext runtime with the escalated AffectsInference
//     verdict. If ANY plaintext runtime blocks (returning *ErrRevocationBlocked
//     or non-empty BlockedInstances), Revoke aborts immediately BEFORE mutating
//     any proxy runtime.
//  3. Phase 2 (Proxy mutation): executes live/stopped revocation across every
//     SecretTransportProxy runtime and aggregates the sorted report.
type Revoker struct {
	Registry *plugins.Registry
	StateDir string
	// ActiveCredentialRef names the active project's explicit provider
	// credentialRef when known, ensuring removing it triggers the plaintext
	// inference guard even before any sandbox state exists.
	ActiveCredentialRef string
	// ProviderGuestEnvs supplements provider env vars discovered from Registry.
	ProviderGuestEnvs []string
}

// Revoke performs two-phase fail-closed credential revocation across all
// OS-compatible runtimes registered in r.Registry.
func (r Revoker) Revoke(ctx context.Context, req plugins.RevokeRequest) (RevokeReport, error) {
	if r.Registry == nil {
		return RevokeReport{}, errors.New("registre de plugins manquant")
	}
	entry := strings.TrimSpace(req.EffectiveEntry())
	if entry == "" {
		return RevokeReport{}, errors.New("nom d'entrée d'identifiant requis pour la révocation")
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

	var proxyRuntimes []plugins.RuntimePlugin
	var plaintextRuntimes []plugins.RuntimePlugin
	for _, rt := range r.Registry.Runtimes() {
		switch rt.Capabilities().SecretTransport {
		case plugins.SecretTransportPlaintext:
			plaintextRuntimes = append(plaintextRuntimes, rt)
		default:
			proxyRuntimes = append(proxyRuntimes, rt)
		}
	}

	// Phase 1a: dry-run proxy runtimes to discover whether entry fed any
	// inference guest variable via persisted credentialRef state.
	dryReq := req
	dryReq.DryRun = true
	dryReq.AffectsInference = affectsInference
	for _, rt := range proxyRuntimes {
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

	// Phase 1b: fail-closed check across every plaintext-transport runtime
	// BEFORE any proxy runtime is mutated.
	plainReq := req
	plainReq.DryRun = true
	plainReq.AffectsInference = affectsInference
	for _, rt := range plaintextRuntimes {
		res, err := rt.RevokeCredential(ctx, plainReq)
		if err != nil {
			return RevokeReport{}, err
		}
		if len(res.BlockedInstances) > 0 {
			instances := append([]string(nil), res.BlockedInstances...)
			sort.Strings(instances)
			return RevokeReport{}, &plugins.ErrRevocationBlocked{
				RuntimeID: rt.Meta().ID,
				Kind:      plugins.CredentialKind(entry),
				Instances: instances,
			}
		}
	}

	// Phase 2: apply revocation across all proxy-transport runtimes.
	liveReq := req
	liveReq.DryRun = false
	liveReq.AffectsInference = affectsInference

	var report RevokeReport
	for _, rt := range proxyRuntimes {
		res, err := rt.RevokeCredential(ctx, liveReq)
		if err != nil {
			return report, err
		}
		if len(res.BlockedInstances) > 0 {
			instances := append([]string(nil), res.BlockedInstances...)
			sort.Strings(instances)
			return report, &plugins.ErrRevocationBlocked{
				RuntimeID: rt.Meta().ID,
				Kind:      plugins.CredentialKind(entry),
				Instances: instances,
			}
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
		return false, false, errors.New("registre de plugins manquant pour la révocation d'instance")
	}
	inst := strings.TrimSpace(instance)
	env := strings.TrimSpace(guestEnv)
	if inst == "" || env == "" {
		return false, false, fmt.Errorf("type d'identifiant ou instance invalide (%q / %q)", kind, instance)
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

// FormatRevokeSummary formats a concise French user-facing summary of rep.
func FormatRevokeSummary(entry string, rep RevokeReport) string {
	var parts []string
	if len(rep.LiveRevoked) > 0 {
		parts = append(parts, fmt.Sprintf("révoqué à chaud sur %s", strings.Join(rep.LiveRevoked, ", ")))
	}
	if len(rep.StoppedCleared) > 0 {
		parts = append(parts, fmt.Sprintf("effacé pour le prochain démarrage sur %s", strings.Join(rep.StoppedCleared, ", ")))
	}
	if len(rep.Pending) > 0 {
		parts = append(parts, fmt.Sprintf("révocation prudente (source non confirmée) sur %s", strings.Join(rep.Pending, ", ")))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("aucune sandbox active n'était associée à %q", entry)
	}
	return strings.Join(parts, " ; ")
}
