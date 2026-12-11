package codebox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/plugins"
)

// This file implements the P04 typed configuration resolver: pure sources in,
// typed values with per-field provenance out. It does not mutate the process
// environment and does not read any file implicitly; the caller supplies the
// user settings and project manifest as parsed values. Legacy environment
// handling (LoadConfig) stays untouched until P12; the resolver is internal
// and exercised by tests plus `codebox config explain`.

// Source ranks configuration sources for a non-secret field, strongest first.
// The order is the configuration contract of #29: explicit flags > namespaced
// environment > project manifest > user settings > built-in defaults.
type Source int

const (
	SourceFlag Source = iota
	SourceEnv
	SourceProject
	SourceUser
	SourceDefault
)

func (s Source) String() string {
	switch s {
	case SourceFlag:
		return "flag"
	case SourceEnv:
		return "env"
	case SourceProject:
		return "project"
	case SourceUser:
		return "user"
	default:
		return "default"
	}
}

// Setting is one explicitly supplied field value, whatever its source rank.
// Set distinguishes "unset" from "explicitly empty" (the same distinction the
// legacy Config keeps for the server password). source records the winning
// rank; the zero value (unset) reads as SourceDefault.
type Setting struct {
	Value  string
	Set    bool
	source Source
}

// Settings is a set of explicitly supplied values grouped by source rank.
type Settings struct {
	Flag    map[string]string
	Env     map[string]string
	Project map[string]string
	User    map[string]string
}

// setting resolves one field across the source ranks. An explicit empty string
// wins over any lower source (it means the user turned the field off), which
// is why presence is checked before value emptiness at each rank. The
// returned Setting carries the winning source.
func (s Settings) setting(key string) Setting {
	for _, rank := range []struct {
		src Source
		m   map[string]string
	}{
		{SourceFlag, s.Flag},
		{SourceEnv, s.Env},
		{SourceProject, s.Project},
		{SourceUser, s.User},
	} {
		if v, ok := rank.m[key]; ok {
			return Setting{Value: v, Set: true, source: rank.src}
		}
	}
	return Setting{}
}

// Resolved is a resolved field: its effective value, whether it was set at
// all (explicit empty included), and the winning source.
type Resolved struct {
	Value  string
	Set    bool
	Source Source
}

// resolveValue resolves key with def as the built-in default.
func (s Settings) resolveValue(key, def string) Resolved {
	st := s.setting(key)
	if st.Set {
		return Resolved{Value: st.Value, Set: true, Source: st.source}
	}
	return Resolved{Value: def, Set: false, Source: SourceDefault}
}

// UserSettings is the global user configuration view backed on disk by the
// clean-break v3 plugin-centric schema (~/.config/codebox/settings.json).
// It is strictly secret-free: credentials live in a CredentialStorePlugin and
// are referenced only by credentialRef.
type UserSettings struct {
	SchemaVersion         int                `json:"schemaVersion"`
	CredentialStore       string             `json:"credentialStore,omitempty"`
	CredentialStoreConfig json.RawMessage    `json:"credentialStoreConfig,omitempty"`
	DefaultRuntime        string             `json:"defaultRuntime,omitempty"`
	DefaultRuntimeConfig  json.RawMessage    `json:"defaultRuntimeConfig,omitempty"`
	DefaultAgent          string             `json:"defaultAgent,omitempty"`
	DefaultAgentConfig    json.RawMessage    `json:"defaultAgentConfig,omitempty"`
	DefaultIsolation      string             `json:"defaultIsolation,omitempty"`
	DefaultModel          string             `json:"defaultModel,omitempty"`
	Models                []string           `json:"models,omitempty"`
	Providers             []ProviderSettings `json:"providers,omitempty"`
	ProviderModelIDs      map[string]string  `json:"providerModelIDs,omitempty"`
	GitName               string             `json:"gitName,omitempty"`
	GitEmail              string             `json:"gitEmail,omitempty"`
	// CredentialRef mirrors the primary OpenAI-compatible provider's
	// credentialRef in memory; on disk in v3 it lives strictly on the provider
	// entry under providers[].credentialRef.
	CredentialRef     string `json:"-"`
	StatsEnabled      bool   `json:"statsEnabled,omitempty"`
	StatsConsentAsked bool   `json:"statsConsentAsked,omitempty"`
	Language          string `json:"language,omitempty"`
}

const userSettingsSchemaVersion = core.UserSettingsSchemaVersion
const maxSupportedSettingsSchema = core.UserSettingsSchemaVersion

// ToCoreUserSettings converts us into the canonical v3 core.UserSettings wire
// structure.
func (us UserSettings) ToCoreUserSettings() core.UserSettings {
	c := core.UserSettings{
		SchemaVersion:    core.UserSettingsSchemaVersion,
		Defaults:         core.UserDefaults{Isolation: plugins.Isolation(strings.TrimSpace(us.DefaultIsolation)), Model: strings.TrimSpace(us.DefaultModel)},
		Models:           append([]string(nil), us.Models...),
		ProviderModelIDs: cloneSettingsStringMap(us.ProviderModelIDs),
		Git:              core.GitIdentity{Name: us.GitName, Email: us.GitEmail},
		Stats:            core.StatsSettings{Enabled: us.StatsEnabled, ConsentAsked: us.StatsConsentAsked},
		Language:         strings.TrimSpace(us.Language),
	}
	if id := strings.TrimSpace(us.CredentialStore); id != "" {
		c.CredentialStore = &core.PluginRef{ID: id, Config: cloneRawJSON(us.CredentialStoreConfig)}
	}
	if id := strings.TrimSpace(us.DefaultRuntime); id != "" {
		c.Defaults.Runtime = &core.PluginRef{ID: id, Config: cloneRawJSON(us.DefaultRuntimeConfig)}
	}
	if id := strings.TrimSpace(us.DefaultAgent); id != "" {
		c.Defaults.Agent = &core.PluginRef{ID: id, Config: cloneRawJSON(us.DefaultAgentConfig)}
	}
	if len(us.Providers) > 0 {
		c.Providers = make([]plugins.ProviderInstanceConfig, 0, len(us.Providers))
		for _, p := range us.Providers {
			id := strings.TrimSpace(p.ID)
			if id == "" {
				id = string(p.Kind)
			}
			c.Providers = append(c.Providers, plugins.ProviderInstanceConfig{
				ID:            id,
				Kind:          string(p.Kind),
				Name:          p.Name,
				BaseURL:       p.BaseURL,
				CredentialRef: strings.TrimSpace(p.CredentialRef),
				Config:        cloneRawJSON(p.Config),
			})
		}
	}
	if ref := strings.TrimSpace(us.CredentialRef); ref != "" {
		attached := false
		for i := range c.Providers {
			if isDefaultOpenAICompatiblePluginRef(c.Providers[i].ID, c.Providers[i].Kind) {
				if strings.TrimSpace(c.Providers[i].CredentialRef) == "" {
					c.Providers[i].CredentialRef = ref
				}
				attached = true
				break
			}
		}
		if !attached {
			c.Providers = append(c.Providers, plugins.ProviderInstanceConfig{
				ID:            string(ProviderOpenAICompatible),
				Kind:          string(ProviderOpenAICompatible),
				Name:          DefaultOpenAICompatibleName,
				BaseURL:       DefaultOpenAICompatibleBaseURL,
				CredentialRef: ref,
			})
		}
	}
	return c
}

func isDefaultOpenAICompatiblePluginRef(id, kind string) bool {
	if kind != string(ProviderOpenAICompatible) {
		return false
	}
	trimmed := strings.TrimSpace(id)
	return trimmed == "" || trimmed == string(ProviderOpenAICompatible)
}

// FromCoreUserSettings builds a UserSettings view from a validated v3
// core.UserSettings document.
func FromCoreUserSettings(c core.UserSettings) UserSettings {
	us := UserSettings{
		SchemaVersion:     c.SchemaVersion,
		DefaultIsolation:  string(c.Defaults.Isolation),
		DefaultModel:      c.Defaults.Model,
		Models:            append([]string(nil), c.Models...),
		ProviderModelIDs:  cloneSettingsStringMap(c.ProviderModelIDs),
		GitName:           c.Git.Name,
		GitEmail:          c.Git.Email,
		StatsEnabled:      c.Stats.Enabled,
		StatsConsentAsked: c.Stats.ConsentAsked,
		Language:          strings.TrimSpace(c.Language),
	}
	if c.CredentialStore != nil {
		us.CredentialStore = c.CredentialStore.ID
		us.CredentialStoreConfig = cloneRawJSON(c.CredentialStore.Config)
	}
	if c.Defaults.Runtime != nil {
		us.DefaultRuntime = c.Defaults.Runtime.ID
		us.DefaultRuntimeConfig = cloneRawJSON(c.Defaults.Runtime.Config)
	}
	if c.Defaults.Agent != nil {
		us.DefaultAgent = c.Defaults.Agent.ID
		us.DefaultAgentConfig = cloneRawJSON(c.Defaults.Agent.Config)
	}
	if len(c.Providers) > 0 {
		us.Providers = make([]ProviderSettings, 0, len(c.Providers))
		for _, p := range c.Providers {
			us.Providers = append(us.Providers, ProviderSettings{
				ID:            p.ID,
				Kind:          ProviderKind(p.Kind),
				Name:          p.Name,
				BaseURL:       p.BaseURL,
				CredentialRef: p.CredentialRef,
				Config:        cloneRawJSON(p.Config),
			})
			if us.CredentialRef == "" && isDefaultOpenAICompatiblePluginRef(p.ID, p.Kind) && strings.TrimSpace(p.CredentialRef) != "" {
				us.CredentialRef = strings.TrimSpace(p.CredentialRef)
			}
		}
	}
	return us
}

// ProjectManifest is the version-controlled project manifest view backed on
// disk by the clean-break v9 plugin-centric schema (.codebox/project.json).
type ProjectManifest struct {
	SchemaVersion int             `json:"schemaVersion"`
	Project       string          `json:"-"`
	Runtime       string          `json:"runtime,omitempty"`
	RuntimeConfig json.RawMessage `json:"runtimeConfig,omitempty"`
	Isolation     string          `json:"isolation,omitempty"`
	Model         string          `json:"model,omitempty"`
	Models        []string        `json:"models,omitempty"`
	// Harness holds the selected coding agent plugin ID (serialized as
	// "agent": {"id": "...", "config": {...}} in v9 JSON).
	Harness         string          `json:"agent,omitempty"`
	AgentConfig     json.RawMessage `json:"agentConfig,omitempty"`
	CPUs            int             `json:"cpus,omitempty"`
	MemoryMB        int             `json:"memoryMB,omitempty"`
	Ports           []PortMapping   `json:"ports,omitempty"`
	PortsConfigured bool            `json:"portsConfigured,omitempty"`
	NetworkMode     string          `json:"networkMode,omitempty"`
	// CredentialRef mirrors the primary OpenAI-compatible provider's
	// credentialRef in memory; on disk in v9 it lives strictly on
	// providers[].credentialRef.
	CredentialRef   string                  `json:"-"`
	Providers       []ProviderSettings      `json:"providers,omitempty"`
	Storage         string                  `json:"-"`
	Skills          []string                `json:"skills,omitempty"`
	SkillsLocalOnly bool                    `json:"skillsLocalOnly,omitempty"`
	MCPConnectors   []string                `json:"mcp,omitempty"`
	DependencySetID string                  `json:"dependencySetId,omitempty"`
	Secrets         *ProjectSecretsManifest `json:"secrets,omitempty"`
}

// ProjectSecretsManifest is the version-controlled, secret-free declaration for
// a project's shared development secrets.
type ProjectSecretsManifest struct {
	// Source names the registered ProjectSecretSourcePlugin (e.g. "gateway").
	Source string `json:"source,omitempty"`
	// Config carries plugin-specific non-secret JSON configuration.
	Config json.RawMessage `json:"config,omitempty"`
	// ProjectID is the canonical lowercase UUIDv4 remote project ID for the
	// gateway source (stored inside Config as {"projectId": "..."} in v9).
	ProjectID string `json:"projectId,omitempty"`
	// Bindings describe how approved variables should be delivered.
	Bindings []ProjectSecretBindingHint `json:"bindings,omitempty"`
}

// ProjectSecretBindingHint is the manifest-level delivery hint for one dotenv
// variable.
type ProjectSecretBindingHint struct {
	Component    string   `json:"component"`
	Name         string   `json:"name"`
	Delivery     string   `json:"delivery,omitempty"`
	GuestEnv     string   `json:"guestEnv,omitempty"`
	Destinations []string `json:"destinations,omitempty"`
}

// PortMapping publishes a guest TCP port on a host loopback port.
type PortMapping struct {
	Host  uint16 `json:"host"`
	Guest uint16 `json:"guest"`
}

const projectManifestSchemaVersion = core.ProjectManifestSchemaVersion
const maxSupportedManifestSchema = core.ProjectManifestSchemaVersion

// ToCoreProjectManifest converts pm into the canonical v9 core.ProjectManifest
// wire structure.
func (pm ProjectManifest) ToCoreProjectManifest() (core.ProjectManifest, error) {
	c := core.ProjectManifest{
		SchemaVersion:   core.ProjectManifestSchemaVersion,
		Isolation:       plugins.Isolation(strings.TrimSpace(pm.Isolation)),
		Model:           strings.TrimSpace(pm.Model),
		Models:          append([]string(nil), pm.Models...),
		MCP:             append([]string(nil), pm.MCPConnectors...),
		Skills:          append([]string(nil), pm.Skills...),
		SkillsLocalOnly: pm.SkillsLocalOnly,
		DependencySetID: pm.DependencySetID,
	}

	rtCfgMap := map[string]any{}
	if trimmed := bytes.TrimSpace(pm.RuntimeConfig); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &rtCfgMap); err != nil {
			return core.ProjectManifest{}, fmt.Errorf("configuration runtime invalide : %w", err)
		}
	}
	if pm.CPUs != 0 {
		rtCfgMap["cpus"] = pm.CPUs
	}
	if pm.MemoryMB != 0 {
		rtCfgMap["memoryMB"] = pm.MemoryMB
	}
	if nm := strings.TrimSpace(pm.NetworkMode); nm != "" {
		rtCfgMap["networkMode"] = nm
	}
	if pm.PortsConfigured || pm.Ports != nil {
		if len(pm.Ports) > 0 {
			rtCfgMap["ports"] = pm.Ports
		} else {
			rtCfgMap["ports"] = []PortMapping{}
		}
	}
	if rtID := strings.TrimSpace(pm.Runtime); rtID != "" || len(rtCfgMap) > 0 {
		if rtID == "" {
			rtID = string(RuntimeMicrosandbox)
		}
		var rawCfg json.RawMessage
		if len(rtCfgMap) > 0 {
			b, err := json.Marshal(rtCfgMap)
			if err != nil {
				return core.ProjectManifest{}, err
			}
			rawCfg = b
		}
		c.Runtime = &core.PluginRef{ID: rtID, Config: rawCfg}
	}

	if agID := strings.TrimSpace(pm.Harness); agID != "" || len(bytes.TrimSpace(pm.AgentConfig)) > 0 {
		if agID == "" {
			agID = string(HarnessOpenCode)
		}
		c.Agent = &core.PluginRef{ID: agID, Config: cloneRawJSON(pm.AgentConfig)}
	}

	if len(pm.Providers) > 0 {
		c.Providers = make([]plugins.ProviderInstanceConfig, 0, len(pm.Providers))
		for _, p := range pm.Providers {
			id := strings.TrimSpace(p.ID)
			if id == "" {
				id = string(p.Kind)
			}
			c.Providers = append(c.Providers, plugins.ProviderInstanceConfig{
				ID:            id,
				Kind:          string(p.Kind),
				Name:          p.Name,
				BaseURL:       p.BaseURL,
				CredentialRef: strings.TrimSpace(p.CredentialRef),
				Config:        cloneRawJSON(p.Config),
			})
		}
	}
	if ref := strings.TrimSpace(pm.CredentialRef); ref != "" {
		attached := false
		for i := range c.Providers {
			if isDefaultOpenAICompatiblePluginRef(c.Providers[i].ID, c.Providers[i].Kind) {
				if strings.TrimSpace(c.Providers[i].CredentialRef) == "" {
					c.Providers[i].CredentialRef = ref
				}
				attached = true
				break
			}
		}
		if !attached {
			c.Providers = append(c.Providers, plugins.ProviderInstanceConfig{
				ID:            string(ProviderOpenAICompatible),
				Kind:          string(ProviderOpenAICompatible),
				Name:          DefaultOpenAICompatibleName,
				BaseURL:       DefaultOpenAICompatibleBaseURL,
				CredentialRef: ref,
			})
		}
	}

	if pm.Secrets != nil {
		src := strings.TrimSpace(pm.Secrets.Source)
		if src == "" && strings.TrimSpace(pm.Secrets.ProjectID) != "" {
			src = "gateway"
		}
		secCfg := cloneRawJSON(pm.Secrets.Config)
		if len(bytes.TrimSpace(secCfg)) == 0 && strings.TrimSpace(pm.Secrets.ProjectID) != "" {
			b, err := json.Marshal(map[string]string{"projectId": strings.TrimSpace(pm.Secrets.ProjectID)})
			if err != nil {
				return core.ProjectManifest{}, err
			}
			secCfg = b
		}
		hints := make([]core.ProjectSecretBindingHint, 0, len(pm.Secrets.Bindings))
		for _, b := range pm.Secrets.Bindings {
			hints = append(hints, core.ProjectSecretBindingHint{
				Component:    b.Component,
				Name:         b.Name,
				Delivery:     b.Delivery,
				GuestEnv:     b.GuestEnv,
				Destinations: append([]string(nil), b.Destinations...),
			})
		}
		c.Secrets = &core.ProjectSecretsConfig{
			Source:   src,
			Config:   secCfg,
			Bindings: hints,
		}
	}
	return c, nil
}

// FromCoreProjectManifest builds a ProjectManifest view from a validated v9
// core.ProjectManifest document.
func FromCoreProjectManifest(c core.ProjectManifest) (ProjectManifest, error) {
	pm := ProjectManifest{
		SchemaVersion:   c.SchemaVersion,
		Isolation:       string(c.Isolation),
		Model:           c.Model,
		Models:          append([]string(nil), c.Models...),
		MCPConnectors:   append([]string(nil), c.MCP...),
		Skills:          append([]string(nil), c.Skills...),
		SkillsLocalOnly: c.SkillsLocalOnly,
		DependencySetID: c.DependencySetID,
	}
	if c.Runtime != nil {
		pm.Runtime = c.Runtime.ID
		pm.RuntimeConfig = cloneRawJSON(c.Runtime.Config)
		if trimmed := bytes.TrimSpace(c.Runtime.Config); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			var known struct {
				CPUs        int            `json:"cpus"`
				MemoryMB    int            `json:"memoryMB"`
				Ports       *[]PortMapping `json:"ports"`
				NetworkMode string         `json:"networkMode"`
			}
			if err := json.Unmarshal(trimmed, &known); err != nil {
				return ProjectManifest{}, fmt.Errorf("configuration runtime.%s invalide : %w", c.Runtime.ID, err)
			}
			pm.CPUs = known.CPUs
			pm.MemoryMB = known.MemoryMB
			if known.Ports != nil {
				pm.PortsConfigured = true
				if len(*known.Ports) == 0 {
					pm.Ports = []PortMapping{}
				} else {
					pm.Ports = append([]PortMapping(nil), (*known.Ports)...)
				}
			}
			pm.NetworkMode = known.NetworkMode
		}
	}
	if c.Agent != nil {
		pm.Harness = c.Agent.ID
		pm.AgentConfig = cloneRawJSON(c.Agent.Config)
	}
	if len(c.Providers) > 0 {
		pm.Providers = make([]ProviderSettings, 0, len(c.Providers))
		for _, p := range c.Providers {
			pm.Providers = append(pm.Providers, ProviderSettings{
				ID:            p.ID,
				Kind:          ProviderKind(p.Kind),
				Name:          p.Name,
				BaseURL:       p.BaseURL,
				CredentialRef: p.CredentialRef,
				Config:        cloneRawJSON(p.Config),
			})
			if pm.CredentialRef == "" && isDefaultOpenAICompatiblePluginRef(p.ID, p.Kind) && strings.TrimSpace(p.CredentialRef) != "" {
				pm.CredentialRef = strings.TrimSpace(p.CredentialRef)
			}
		}
	}
	if c.Secrets != nil {
		sec := &ProjectSecretsManifest{
			Source: c.Secrets.Source,
			Config: cloneRawJSON(c.Secrets.Config),
		}
		if trimmed := bytes.TrimSpace(c.Secrets.Config); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			var cfgObj struct {
				ProjectID string `json:"projectId"`
			}
			if err := json.Unmarshal(trimmed, &cfgObj); err == nil {
				sec.ProjectID = cfgObj.ProjectID
			}
		}
		if len(c.Secrets.Bindings) > 0 {
			sec.Bindings = make([]ProjectSecretBindingHint, 0, len(c.Secrets.Bindings))
			for _, b := range c.Secrets.Bindings {
				sec.Bindings = append(sec.Bindings, ProjectSecretBindingHint{
					Component:    b.Component,
					Name:         b.Name,
					Delivery:     b.Delivery,
					GuestEnv:     b.GuestEnv,
					Destinations: append([]string(nil), b.Destinations...),
				})
			}
		}
		pm.Secrets = sec
	}
	return pm, nil
}

func cloneRawJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

func cloneSettingsStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Lockfile is the project lock (.codebox/lock.json): resolved revisions of
// everything the manifest pins (skills, images, connector packages), so a
// launch is reproducible without floating "latest" references.
type Lockfile struct {
	SchemaVersion int `json:"schemaVersion"`
	// DependencySetID must match the manifest when set. Empty is accepted for
	// pre-P18 projects.
	DependencySetID string `json:"dependencySetId,omitempty"`
	// Entries maps a manifest pin name to its resolved revision.
	Entries map[string]string `json:"entries,omitempty"`
	// Skills pins the selected catalogue artifacts by ID.
	Skills map[string]SkillLock `json:"skills,omitempty"`
}

const lockfileSchemaVersion = core.LockfileSchemaVersion
const maxSupportedLockfileSchema = core.LockfileSchemaVersion

// ValidateProjectSecretsManifest checks the version-controlled secrets block.
// It holds no values; for the gateway source it enforces a canonical lowercase
// UUIDv4 projectId alongside delivery hint invariants.
func ValidateProjectSecretsManifest(s *ProjectSecretsManifest) error {
	if s == nil {
		return nil
	}
	src := strings.TrimSpace(s.Source)
	if src == "" || src == "gateway" {
		if !validCanonicalUUIDv4(s.ProjectID) {
			return fmt.Errorf("secrets de projet : projectId doit être un UUIDv4 canonique en minuscules")
		}
	} else if err := plugins.ValidatePluginID(src); err != nil {
		return fmt.Errorf("secrets de projet : source invalide : %w", err)
	}
	seen := map[string]bool{}
	for _, hint := range s.Bindings {
		if err := ValidateComponentPathForManifest(hint.Component); err != nil {
			return fmt.Errorf("liaison de secrets de projet : %w", err)
		}
		if !validSecretIdentifier(hint.Name) {
			return fmt.Errorf("liaison de secrets de projet : nom de variable invalide %q", hint.Name)
		}
		id := hint.Component + "\x00" + hint.Name
		if seen[id] {
			return fmt.Errorf("liaison de secrets de projet : %s en double dans %s", hint.Name, hint.Component)
		}
		seen[id] = true
		switch hint.Delivery {
		case "", "proxy":
		case "guest":
			if len(hint.Destinations) > 0 || hint.GuestEnv != "" {
				return fmt.Errorf("liaison de secrets de projet %s (%s) : la livraison vers la sandbox ne doit déclarer ni destinations ni guestEnv", hint.Name, hint.Component)
			}
		default:
			return fmt.Errorf("liaison de secrets de projet %s (%s) : livraison non prise en charge %q", hint.Name, hint.Component, hint.Delivery)
		}
	}
	return nil
}

// ValidateComponentPathForManifest performs the structural component-path check
// without importing the shared secrets module into the CLI config model.
func ValidateComponentPathForManifest(p string) error {
	return core.ValidateComponentPath(p)
}

func validCanonicalUUIDv4(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		case 14:
			if c != '4' {
				return false
			}
		case 19:
			if c != '8' && c != '9' && c != 'a' && c != 'b' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return false
			}
		}
	}
	return true
}

// checkSchemaVersion rejects a version this build cannot interpret.
func checkSchemaVersion(kind string, got, max int) error {
	if got < 1 {
		return fmt.Errorf("%s : schemaVersion manquant ou invalide (%d)", kind, got)
	}
	if got > max {
		return fmt.Errorf("%s : schemaVersion %d est plus récent que ce que cette version prend en charge (%d) ; mettez à jour codebox pour le lire", kind, got, max)
	}
	return nil
}

// ErrLegacySchema marks a configuration file written with an obsolete
// pre-cutover schema version (settings v1-v2 or project manifest v1-v8).
var ErrLegacySchema = core.ErrLegacySchema

type legacySchemaError struct {
	msg string
}

func (e legacySchemaError) Error() string { return e.msg }
func (e legacySchemaError) Unwrap() error { return ErrLegacySchema }

func checkExactSchemaVersion(kind string, got, want int, regenerateHint string) error {
	if got < 1 {
		return fmt.Errorf("%s : schemaVersion manquant ou invalide (%d)", kind, got)
	}
	if got < want {
		return legacySchemaError{
			msg: fmt.Sprintf("%s : schemaVersion %d n'est plus pris en charge (version attendue : %d) ; relancez '%s' pour regénérer la configuration", kind, got, want, regenerateHint),
		}
	}
	if got > want {
		return fmt.Errorf("%s : schemaVersion %d est plus récent que ce que cette version prend en charge (%d) ; mettez à jour codebox pour le lire", kind, got, want)
	}
	return nil
}

// Platform directories. All paths go through these helpers so no build bakes
// in a Linux-only layout.

// UserConfigDir returns the directory holding the global user settings.
func UserConfigDir() (string, error) {
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, "codebox"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "codebox"), nil
}

// UserSettingsPath returns the global settings file path.
func UserSettingsPath() (string, error) {
	dir, err := UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "settings.json"), nil
}

// ProjectStateDir returns the version-controlled project state directory for
// a project root (the directory containing the manifest and lockfile).
func ProjectStateDir(projectRoot string) string {
	return filepath.Join(projectRoot, ".codebox")
}

// ProjectManifestPath returns the project manifest path for a root.
func ProjectManifestPath(projectRoot string) string {
	return filepath.Join(ProjectStateDir(projectRoot), "project.json")
}

// ProjectLockPath returns the project lockfile path for a root.
func ProjectLockPath(projectRoot string) string {
	return filepath.Join(ProjectStateDir(projectRoot), "lock.json")
}

// EnvNamespace is the prefix of namespaced environment variables read by the
// resolver (CODEBOX_*). Legacy unprefixed variables keep their documented
// meaning during the deprecation interval; the resolver itself only reads
// the namespaced forms.
const EnvNamespace = "CODEBOX_"

// namespacedEnvKey maps a logical field name to its namespaced variable.
func namespacedEnvKey(field string) string {
	return EnvNamespace + strings.ToUpper(field)
}

// NamespacedEnvKeys lists the namespaced variables the resolver reads, for
// documentation and the explain command.
var namespacedEnvFields = []string{
	"runtime",
	"isolation",
	"workspace_dir",
	"model",
	"cpus",
	"memory_mb",
	"credential_ref",
}

// EnvSettings extracts the namespaced CODEBOX_* values from a lookup
// without touching os.Environ. Only known fields are read; unknown
// namespaced variables are ignored (they may belong to a newer schema).
func EnvSettings(lookup EnvLookup) map[string]string {
	out := map[string]string{}
	for _, field := range namespacedEnvFields {
		if v, ok := lookup(namespacedEnvKey(field)); ok {
			out[field] = v
		}
	}
	return out
}

// secretFieldNames are the manifest/settings fields that must never hold a
// literal secret. The managed schema rejects them at parse time.
var secretFieldNames = map[string]bool{
	"apiKey": true, "api_key": true, "password": true, "secret": true,
	"token": true, "credentials": true,
}

// checkNoSecretFields rejects a raw parsed map containing secret-suggestive
// keys, so a literal credential can never enter a version-controlled file
// through the managed schema. Credential references (credentialRef) are the
// only supported form.
func checkNoSecretFields(kind string, raw map[string]any) error {
	var offenders []string
	for k := range raw {
		if secretFieldNames[k] {
			offenders = append(offenders, k)
		}
	}
	if len(offenders) == 0 {
		return nil
	}
	sort.Strings(offenders)
	return fmt.Errorf("%s : %s ne doit pas apparaître dans un fichier géré ; utilisez credentialRef pour nommer un identifiant stocké", kind, strings.Join(offenders, ", "))
}

// ExplainEntry is one row of the `config explain` output.
type ExplainEntry struct {
	Field  string
	Value  string
	Set    bool
	Source Source
}

// Explain renders the effective configuration with per-field provenance.
// Secret values (the credential reference target) are never included: only
// the reference name is shown.
func Explain(s Settings) []ExplainEntry {
	rows := []struct {
		field, def string
	}{
		{"runtime", "microsandbox"},
		{"isolation", "backend"},
		{"workspace_dir", "./workspace"},
		{"model", ""},
		{"cpus", "0"},
		{"memory_mb", "0"},
		{"credential_ref", ""},
	}
	out := make([]ExplainEntry, 0, len(rows))
	for _, r := range rows {
		v := s.resolveValue(r.field, r.def)
		out = append(out, ExplainEntry{Field: r.field, Value: v.Value, Set: v.Set, Source: v.Source})
	}
	return out
}

// FormatExplain renders explain entries as stable text rows. Unset fields
// still show their effective value — the built-in default — with source
// "default"; the Set flag distinguishes explicit values (explicit empty
// included) from defaults.
func FormatExplain(entries []ExplainEntry) string {
	var b strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&b, "%-16s %-8s %s\n", e.Field, e.Source, e.Value)
	}
	return b.String()
}
