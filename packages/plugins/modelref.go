package plugins

import (
	"fmt"
	"strings"
)

// ModelRef identifies one model on one configured provider instance.
//
// In canonical form a ModelRef serializes as "<instanceID>/<modelID>".
// ModelID may itself contain slashes (for example "anthropic/claude-sonnet" on
// an "openrouter" instance, yielding "openrouter/anthropic/claude-sonnet").
type ModelRef struct {
	InstanceID   string
	ProviderKind string
	ModelID      string
	Raw          string
}

// IsZero reports whether the reference carries neither an instance nor a model ID.
func (m ModelRef) IsZero() bool {
	return m.InstanceID == "" && m.ModelID == ""
}

// String formats the canonical "<instanceID>/<modelID>" representation when
// both fields are populated, preserving ModelID verbatim even when its first
// slash-delimited segment equals InstanceID (for example instance "anthropic"
// with API model ID "anthropic/claude-sonnet-4" -> "anthropic/anthropic/claude-sonnet-4").
func (m ModelRef) String() string {
	inst := strings.TrimSpace(m.InstanceID)
	id := strings.TrimSpace(m.ModelID)
	if inst != "" && id != "" {
		return inst + "/" + id
	}
	if id != "" {
		return id
	}
	return m.Raw
}

// FormatModelRef constructs the canonical "<instanceID>/<modelID>" reference
// from a potentially already-prefixed string, stripping a duplicate leading
// "<instanceID>/" prefix when present. Callers that already hold separated
// (instanceID, modelID) pairs should use ModelRef{InstanceID, ModelID}.String()
// so model IDs whose own first segment matches instanceID are preserved verbatim.
func FormatModelRef(instanceID, modelID string) string {
	inst := strings.TrimSpace(instanceID)
	id := strings.TrimSpace(modelID)
	if inst == "" {
		return id
	}
	id = strings.TrimPrefix(id, inst+"/")
	if id == "" {
		return ""
	}
	return inst + "/" + id
}

// ParseStrictModelRef parses a canonical "<instanceID>/<modelID>" reference.
// It rejects empty strings, missing separators, and empty instance or model
// segments, while preserving slashes within the model ID.
func ParseStrictModelRef(raw string) (ModelRef, error) {
	trimmed := strings.TrimSpace(raw)
	inst, modelID, ok := strings.Cut(trimmed, "/")
	if !ok || inst == "" || modelID == "" {
		return ModelRef{}, fmt.Errorf("référence de modèle invalide %q : format attendu <fournisseur>/<modèle>", trimmed)
	}
	return ModelRef{
		InstanceID: inst,
		ModelID:    modelID,
		Raw:        trimmed,
	}, nil
}
