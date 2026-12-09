// Package plugin defines the internal plugin contracts, capability descriptors,
// inference intermediate representation (IR), compatibility checks, and explicit
// registry shared by codebox's core orchestrator, CLI, and built-in plugins.
//
// This package depends exclusively on the Go standard library so plugin
// implementations can import it without introducing cycles or pulling UI/SDK
// dependencies across plugin boundaries.
package plugin

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

const maxPluginIDLen = 64

// ValidatePluginID enforces a stable, lowercase ASCII plugin identifier so IDs
// remain safe in manifests, CLI flags, env-var derivations, and file paths.
func ValidatePluginID(id string) error {
	if id == "" {
		return fmt.Errorf("identifiant de plugin vide")
	}
	if len(id) > maxPluginIDLen {
		return fmt.Errorf("identifiant de plugin %q trop long (%d caractères, maximum %d)", id, len(id), maxPluginIDLen)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLower && !isDigit {
				return fmt.Errorf("identifiant de plugin invalide %q : doit commencer par une lettre minuscule ou un chiffre", id)
			}
			continue
		}
		if !isLower && !isDigit && c != '-' && c != '_' {
			return fmt.Errorf("identifiant de plugin invalide %q : caractères autorisés a-z, 0-9, '-' et '_'", id)
		}
	}
	return nil
}

// ValidateFieldKey checks a plugin configuration field key (non-empty ASCII
// identifier without whitespace or path separators).
func ValidateFieldKey(key string) error {
	if key == "" {
		return fmt.Errorf("clé de champ de configuration vide")
	}
	if len(key) > maxPluginIDLen {
		return fmt.Errorf("clé de champ %q trop longue (maximum %d caractères)", key, maxPluginIDLen)
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isAlpha && !isDigit {
				return fmt.Errorf("clé de champ invalide %q : doit commencer par une lettre ou un chiffre", key)
			}
			continue
		}
		if !isAlpha && !isDigit && c != '-' && c != '_' && c != '.' {
			return fmt.Errorf("clé de champ invalide %q : caractères autorisés a-z, A-Z, 0-9, '-', '_' et '.'", key)
		}
	}
	return nil
}

// PluginMeta describes a plugin for registry lookup, CLI help, diagnostics,
// and interactive wizard rendering without coupling plugins to any TUI library.
type PluginMeta struct {
	// ID is the stable machine identifier (e.g. "microsandbox", "opencode",
	// "openai-compatible").
	ID string
	// DisplayName is the human-readable name shown in wizards and diagnostics.
	DisplayName string
	// Description is a concise user-facing summary shown in interactive pickers.
	Description string
	// TrustNotice is an optional warning displayed before enabling or starting
	// the plugin (for example plaintext guest credentials or external endpoints).
	TrustNotice string
	// Platforms restricts which runtime.GOOS values support this plugin. Empty
	// means all platforms are supported.
	Platforms []string
}

// Validate checks that metadata satisfies registry invariants.
func (m PluginMeta) Validate() error {
	if err := ValidatePluginID(m.ID); err != nil {
		return err
	}
	if strings.TrimSpace(m.DisplayName) == "" {
		return fmt.Errorf("plugin %q : nom d'affichage manquant", m.ID)
	}
	seen := make(map[string]bool, len(m.Platforms))
	for _, goos := range m.Platforms {
		if err := ValidatePluginID(goos); err != nil {
			return fmt.Errorf("plugin %q : plateforme invalide %q : %w", m.ID, goos, err)
		}
		if seen[goos] {
			return fmt.Errorf("plugin %q : plateforme %q déclarée plusieurs fois", m.ID, goos)
		}
		seen[goos] = true
	}
	return nil
}

// SupportsPlatform reports whether this plugin can run on goos.
func (m PluginMeta) SupportsPlatform(goos string) bool {
	if len(m.Platforms) == 0 {
		return true
	}
	return slices.Contains(m.Platforms, goos)
}

// FieldKind classifies a declarative plugin configuration field rendered by
// the CLI layer.
type FieldKind string

const (
	FieldString FieldKind = "string"
	FieldURL    FieldKind = "url"
	FieldInt    FieldKind = "int"
	FieldBool   FieldKind = "bool"
	FieldSelect FieldKind = "select"
	// FieldSecret marks a sensitive input that must be stored via a
	// CredentialStore and never persisted in JSON manifests or settings.
	FieldSecret FieldKind = "secret"
)

// Valid reports whether k is one of the recognized field kinds.
func (k FieldKind) Valid() bool {
	switch k {
	case FieldString, FieldURL, FieldInt, FieldBool, FieldSelect, FieldSecret:
		return true
	default:
		return false
	}
}

// FieldOption is one selectable choice for a FieldSelect field.
type FieldOption struct {
	Value       string
	Label       string
	Description string
}

// DiscoverFunc probes the local environment or remote service for dynamic
// select options (such as local model servers listening on loopback ports).
type DiscoverFunc func(ctx context.Context) ([]FieldOption, error)

// FieldSpec declaratively describes one plugin configuration setting so the CLI
// can render Huh forms, line-mode prompts, flags, and config explanations
// generically without pulling UI dependencies into plugin packages.
type FieldSpec struct {
	Key         string
	Label       string
	Description string
	Kind        FieldKind
	Required    bool
	Advanced    bool
	Default     any
	EnvVar      string
	Options     []FieldOption
	Discover    DiscoverFunc
	Validate    func(any) error
}

// ValidateSpec verifies that a field descriptor is well-formed and safe.
func (f FieldSpec) ValidateSpec() error {
	if err := ValidateFieldKey(f.Key); err != nil {
		return err
	}
	if strings.TrimSpace(f.Label) == "" {
		return fmt.Errorf("champ %q : libellé manquant", f.Key)
	}
	if !f.Kind.Valid() {
		return fmt.Errorf("champ %q : type de champ inconnu %q", f.Key, f.Kind)
	}
	if f.EnvVar != "" {
		if err := validateEnvVarName(f.EnvVar); err != nil {
			return fmt.Errorf("champ %q : %w", f.Key, err)
		}
	}
	if f.Kind == FieldSecret && f.Default != nil {
		if s, ok := f.Default.(string); !ok || s != "" {
			return fmt.Errorf("champ secret %q : une valeur par défaut est interdite", f.Key)
		}
	}
	if f.Kind == FieldSelect {
		if len(f.Options) == 0 && f.Discover == nil {
			return fmt.Errorf("champ de sélection %q : au moins une option ou une fonction de découverte est requise", f.Key)
		}
		seenOpt := make(map[string]bool, len(f.Options))
		for _, opt := range f.Options {
			if strings.TrimSpace(opt.Value) == "" {
				return fmt.Errorf("champ de sélection %q : valeur d'option vide", f.Key)
			}
			if seenOpt[opt.Value] {
				return fmt.Errorf("champ de sélection %q : option %q déclarée plusieurs fois", f.Key, opt.Value)
			}
			seenOpt[opt.Value] = true
		}
	}
	return nil
}

// ValidateFieldSpecs validates a plugin's full field specification list,
// rejecting invalid specs and duplicate keys.
func ValidateFieldSpecs(specs []FieldSpec) error {
	seen := make(map[string]bool, len(specs))
	for _, spec := range specs {
		if err := spec.ValidateSpec(); err != nil {
			return err
		}
		if seen[spec.Key] {
			return fmt.Errorf("champ de configuration %q déclaré plusieurs fois", spec.Key)
		}
		seen[spec.Key] = true
	}
	return nil
}

func validateEnvVarName(name string) error {
	if name == "" {
		return fmt.Errorf("nom de variable d'environnement vide")
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isUpper && c != '_' {
				return fmt.Errorf("nom de variable d'environnement invalide %q : doit commencer par A-Z ou '_'", name)
			}
			continue
		}
		if !isUpper && !isDigit && c != '_' {
			return fmt.Errorf("nom de variable d'environnement invalide %q : caractères autorisés A-Z, 0-9 et '_'", name)
		}
	}
	return nil
}
