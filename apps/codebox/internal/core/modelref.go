package core

import (
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// ModelRef aliases plugin.ModelRef so callers importing internal/core work
// directly with the shared typed model reference.
type ModelRef = plugin.ModelRef

// FormatModelRef constructs the canonical "<instanceID>/<modelID>" reference.
func FormatModelRef(instanceID, modelID string) string {
	return plugin.FormatModelRef(instanceID, modelID)
}

// ParseStrictModelRef parses a canonical "<instanceID>/<modelID>" reference.
func ParseStrictModelRef(raw string) (ModelRef, error) {
	return plugin.ParseStrictModelRef(raw)
}

// Built-in provider kind identifiers retained for recognizing explicit
// unconfigured built-in prefixes during parsing.
const (
	ProviderKindOpenAICompatible = "openai-compatible"
	ProviderKindMistral          = "mistral"
	ProviderKindLocal            = "local"
)

// ProviderTarget describes one configured provider instance for resolving
// raw "<instanceID>/<modelID>" or legacy bare model references.
type ProviderTarget struct {
	InstanceID  string
	Kind        string
	AcceptsBare bool
}

// EffectiveInstanceID returns InstanceID, falling back to Kind when InstanceID
// is unset.
func (t ProviderTarget) EffectiveInstanceID() string {
	if id := strings.TrimSpace(t.InstanceID); id != "" {
		return id
	}
	return strings.TrimSpace(t.Kind)
}

// IsBuiltinProviderKind reports whether kind is one of the legacy built-in
// provider kinds whose prefix ("openai-compatible/", "mistral/", "local/")
// carries reserved meaning when no configured instance matches.
func IsBuiltinProviderKind(kind string) bool {
	switch strings.TrimSpace(kind) {
	case ProviderKindOpenAICompatible, ProviderKindMistral, ProviderKindLocal:
		return true
	}
	return false
}

// ProviderTargetsFromEndpoints builds ProviderTarget descriptors from resolved
// plugin.InferenceEndpoints.
func ProviderTargetsFromEndpoints(endpoints []plugin.InferenceEndpoint) []ProviderTarget {
	out := make([]ProviderTarget, 0, len(endpoints))
	for _, ep := range endpoints {
		inst := strings.TrimSpace(ep.InstanceID)
		kind := strings.TrimSpace(ep.Kind)
		if inst == "" {
			inst = kind
		}
		out = append(out, ProviderTarget{
			InstanceID:  inst,
			Kind:        kind,
			AcceptsBare: kind == ProviderKindOpenAICompatible && inst == ProviderKindOpenAICompatible,
		})
	}
	return out
}

// ProviderTargetsFromConfigs builds ProviderTarget descriptors from configured
// ProviderInstanceConfig entries.
func ProviderTargetsFromConfigs(cfgs []plugin.ProviderInstanceConfig) []ProviderTarget {
	out := make([]ProviderTarget, 0, len(cfgs))
	for _, cfg := range cfgs {
		kind := strings.TrimSpace(cfg.Kind)
		inst := strings.TrimSpace(cfg.ID)
		if inst == "" {
			inst = kind
		}
		out = append(out, ProviderTarget{
			InstanceID:  inst,
			Kind:        kind,
			AcceptsBare: kind == ProviderKindOpenAICompatible && inst == ProviderKindOpenAICompatible,
		})
	}
	return out
}

// ParseBuiltinModelRef parses raw only when it begins with an explicit built-in
// provider prefix ("openai-compatible/", "mistral/", or "local/") followed by
// a non-empty model ID.
func ParseBuiltinModelRef(raw string) (ModelRef, bool) {
	trimmed := strings.TrimSpace(raw)
	inst, modelID, ok := strings.Cut(trimmed, "/")
	if !ok || !IsBuiltinProviderKind(inst) || modelID == "" {
		return ModelRef{}, false
	}
	return ModelRef{
		InstanceID:   inst,
		ProviderKind: inst,
		ModelID:      modelID,
		Raw:          trimmed,
	}, true
}

// ResolveModelRef parses raw against the configured provider instances.
//
// Resolution precedence:
//  1. Exact "<instanceID>/" prefix match against a configured target (handling
//     both custom OpenAI-compatible instances like "openrouter/anthropic/claude"
//     and custom local/Mistral instances like "ollama/qwen2.5:3b").
//  2. Explicit built-in prefix ("openai-compatible/", "mistral/", "local/")
//     that matched no configured target returns false (never leaking across
//     instances).
//  3. Unprefixed (or slash-containing bare API ID such as "Qwen/Qwen3-Coder")
//     matches the first target with AcceptsBare == true (the default
//     "openai-compatible" instance).
func ResolveModelRef(raw string, targets []ProviderTarget) (ModelRef, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ModelRef{}, false
	}
	for _, t := range targets {
		inst := t.EffectiveInstanceID()
		if inst == "" || !strings.HasPrefix(trimmed, inst+"/") {
			continue
		}
		modelID := strings.TrimPrefix(trimmed, inst+"/")
		if modelID == "" {
			return ModelRef{}, false
		}
		return ModelRef{
			InstanceID:   inst,
			ProviderKind: strings.TrimSpace(t.Kind),
			ModelID:      modelID,
			Raw:          trimmed,
		}, true
	}
	if _, isBuiltin := ParseBuiltinModelRef(trimmed); isBuiltin {
		return ModelRef{}, false
	}
	if prefix, rest, ok := strings.Cut(trimmed, "/"); ok && rest == "" && IsBuiltinProviderKind(prefix) {
		return ModelRef{}, false
	}
	for _, t := range targets {
		if t.AcceptsBare {
			inst := t.EffectiveInstanceID()
			if inst == "" {
				continue
			}
			return ModelRef{
				InstanceID:   inst,
				ProviderKind: strings.TrimSpace(t.Kind),
				ModelID:      trimmed,
				Raw:          trimmed,
			}, true
		}
	}
	return ModelRef{}, false
}

// MatchModelRefForInstance resolves raw against allTargets and reports whether
// it belongs specifically to target.
func MatchModelRefForInstance(raw string, target ProviderTarget, allTargets []ProviderTarget) (ModelRef, bool) {
	ref, ok := ResolveModelRef(raw, allTargets)
	if !ok {
		return ModelRef{}, false
	}
	wantID := target.EffectiveInstanceID()
	if wantID == "" || ref.InstanceID != wantID {
		return ModelRef{}, false
	}
	return ref, true
}

// FilterModelRefsForInstance returns every parsed ModelRef in refs that
// belongs to target within allTargets, preserving order.
func FilterModelRefsForInstance(refs []string, target ProviderTarget, allTargets []ProviderTarget) []ModelRef {
	var out []ModelRef
	for _, raw := range refs {
		if ref, ok := MatchModelRefForInstance(raw, target, allTargets); ok {
			out = append(out, ref)
		}
	}
	return out
}

// FilterModelIDsForInstance returns the model IDs belonging strictly to
// instanceID (matching only "<instanceID>/<modelID>" without accepting bare
// unprefixed entries).
func FilterModelIDsForInstance(refs []string, instanceID string) []string {
	inst := strings.TrimSpace(instanceID)
	if inst == "" {
		return nil
	}
	prefix := inst + "/"
	var out []string
	for _, raw := range refs {
		if strings.HasPrefix(raw, prefix) {
			if modelID := strings.TrimPrefix(raw, prefix); modelID != "" {
				out = append(out, modelID)
			}
		}
	}
	return out
}
