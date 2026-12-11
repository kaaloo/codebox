package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/plugins"
)

const (
	// UserSettingsSchemaVersion is the clean-break plugin-centric schema version
	// for ~/.config/codebox/settings.json. Legacy v1-v2 files are rejected rather
	// than silently migrated.
	UserSettingsSchemaVersion = 3

	// ProjectManifestSchemaVersion is the clean-break plugin-centric schema
	// version for .codebox/project.json. Legacy v1-v8 files are rejected rather
	// than silently migrated.
	ProjectManifestSchemaVersion = 9

	// LockfileSchemaVersion is the current .codebox/lock.json schema version.
	LockfileSchemaVersion = 3

	maxConfigFileBytes = 1 << 20
)

// Standard namespaced environment variables recognized by ConfigResolver.
const (
	EnvRuntime         = "CODEBOX_RUNTIME"
	EnvAgent           = "CODEBOX_AGENT"
	EnvCredentialStore = "CODEBOX_CREDENTIAL_STORE"
	EnvSecretSource    = "CODEBOX_SECRET_SOURCE"
	EnvIsolation       = "CODEBOX_ISOLATION"
	EnvNetwork         = "CODEBOX_NETWORK"
	EnvModel           = "CODEBOX_MODEL"
	EnvLang            = i18n.EnvLang
)

// ConfigSource ranks non-secret configuration sources, strongest first:
// explicit flags > CODEBOX_* environment > project manifest > user settings > OS locale > defaults.
type ConfigSource int

const (
	SourceFlag ConfigSource = iota
	SourceEnv
	SourceProject
	SourceUser
	SourceDefault
	SourceOS
)

func (s ConfigSource) String() string {
	switch s {
	case SourceFlag:
		return "flag"
	case SourceEnv:
		return "env"
	case SourceProject:
		return "project"
	case SourceUser:
		return "user"
	case SourceOS:
		return "os"
	default:
		return "default"
	}
}

// EnvLookup is an injectable subset of os.LookupEnv so resolution never mutates
// or depends implicitly on the process environment.
type EnvLookup func(string) (string, bool)

// PluginRef binds a registered plugin ID to its plugin-owned typed JSON
// configuration object. Secret values are forbidden in Config.
type PluginRef struct {
	ID     string          `json:"id"`
	Config json.RawMessage `json:"config,omitempty"`
}

// Clone returns a deep copy of r.
func (r *PluginRef) Clone() *PluginRef {
	if r == nil {
		return nil
	}
	cp := &PluginRef{ID: r.ID}
	if len(r.Config) > 0 {
		cp.Config = append(json.RawMessage(nil), r.Config...)
	}
	return cp
}

// GitIdentity holds non-secret git commit author metadata propagated to guests.
type GitIdentity struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

// StatsSettings records opt-in product statistics consent (non-secret).
type StatsSettings struct {
	Enabled      bool `json:"enabled,omitempty"`
	ConsentAsked bool `json:"consentAsked,omitempty"`
}

// UserDefaults holds user-level default plugin selections and launch preferences.
type UserDefaults struct {
	Runtime   *PluginRef        `json:"runtime,omitempty"`
	Agent     *PluginRef        `json:"agent,omitempty"`
	Isolation plugins.Isolation `json:"isolation,omitempty"`
	Model     string            `json:"model,omitempty"`
}

// UserSettings is the clean-break v3 global user configuration file
// (~/.config/codebox/settings.json). It is strictly secret-free: credentials
// live in a CredentialStorePlugin and are referenced only by credentialRef.
type UserSettings struct {
	SchemaVersion    int                              `json:"schemaVersion"`
	CredentialStore  *PluginRef                       `json:"credentialStore,omitempty"`
	Defaults         UserDefaults                     `json:"defaults,omitempty"`
	Providers        []plugins.ProviderInstanceConfig `json:"providers,omitempty"`
	Models           []string                         `json:"models,omitempty"`
	ProviderModelIDs map[string]string                `json:"providerModelIDs,omitempty"`
	Git              GitIdentity                      `json:"git,omitempty"`
	Stats            StatsSettings                    `json:"stats,omitempty"`
	Language         string                           `json:"language,omitempty"`
}

// ProjectSecretsConfig is the secret-free project-level secret source block in
// .codebox/project.json. Host-local approvals remain authoritative; raw secret
// values never appear here.
type ProjectSecretsConfig struct {
	Source   string                     `json:"source"`
	Config   json.RawMessage            `json:"config,omitempty"`
	Bindings []ProjectSecretBindingHint `json:"bindings,omitempty"`
}

// ProjectSecretBindingHint describes how an approved project secret variable
// should be delivered into the sandbox. It carries no secret value.
type ProjectSecretBindingHint struct {
	Component    string   `json:"component"`
	Name         string   `json:"name"`
	Delivery     string   `json:"delivery,omitempty"`
	GuestEnv     string   `json:"guestEnv,omitempty"`
	Destinations []string `json:"destinations,omitempty"`
}

// ProjectManifest is the clean-break v9 version-controlled project manifest
// (.codebox/project.json). It is strictly secret-free and free of host-absolute paths.
type ProjectManifest struct {
	SchemaVersion   int                              `json:"schemaVersion"`
	Runtime         *PluginRef                       `json:"runtime,omitempty"`
	Agent           *PluginRef                       `json:"agent,omitempty"`
	Isolation       plugins.Isolation                `json:"isolation,omitempty"`
	Providers       []plugins.ProviderInstanceConfig `json:"providers,omitempty"`
	Model           string                           `json:"model,omitempty"`
	Models          []string                         `json:"models,omitempty"`
	MCP             []string                         `json:"mcp,omitempty"`
	Skills          []string                         `json:"skills,omitempty"`
	SkillsLocalOnly bool                             `json:"skillsLocalOnly,omitempty"`
	DependencySetID string                           `json:"dependencySetId,omitempty"`
	Secrets         *ProjectSecretsConfig            `json:"secrets,omitempty"`
}

// UserConfigDir returns the platform user configuration directory for codebox.
func UserConfigDir() (string, error) {
	if dir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(dir) != "" {
		return filepath.Join(dir, "codebox"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "codebox"), nil
}

// UserSettingsPath returns the global v3 settings file path.
func UserSettingsPath() (string, error) {
	dir, err := UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "settings.json"), nil
}

// ProjectStateDir returns the version-controlled .codebox directory under projectRoot.
func ProjectStateDir(projectRoot string) string {
	return filepath.Join(projectRoot, ".codebox")
}

// ProjectManifestPath returns the .codebox/project.json path under projectRoot.
func ProjectManifestPath(projectRoot string) string {
	return filepath.Join(ProjectStateDir(projectRoot), "project.json")
}

// ProjectLockPath returns the .codebox/lock.json path under projectRoot.
func ProjectLockPath(projectRoot string) string {
	return filepath.Join(ProjectStateDir(projectRoot), "lock.json")
}

var forbiddenSecretKeys = map[string]bool{
	"apikey":        true,
	"api_key":       true,
	"api-key":       true,
	"password":      true,
	"passwd":        true,
	"secret":        true,
	"secretkey":     true,
	"secret_key":    true,
	"secret-key":    true,
	"token":         true,
	"accesstoken":   true,
	"access_token":  true,
	"access-token":  true,
	"refreshtoken":  true,
	"refresh_token": true,
	"refresh-token": true,
	"privatekey":    true,
	"private_key":   true,
	"private-key":   true,
	"credentials":   true,
	"authtoken":     true,
	"auth_token":    true,
	"auth-token":    true,
	"bearer":        true,
}

// CheckNoSecretFields recursively inspects a parsed JSON document and rejects
// any secret-suggestive key so raw credentials can never enter settings.json,
// project.json, or plugin config objects.
func CheckNoSecretFields(label string, doc any, allowTopLevelSecretsBlock bool) error {
	var offenders []string
	var walk func(v any, depth int, prefix string)
	walk = func(v any, depth int, prefix string) {
		switch typed := v.(type) {
		case map[string]any:
			for k, child := range typed {
				lower := strings.ToLower(strings.TrimSpace(k))
				fullKey := k
				if prefix != "" {
					fullKey = prefix + "." + k
				}
				if forbiddenSecretKeys[lower] || (lower == "secrets" && !(depth == 0 && allowTopLevelSecretsBlock)) {
					offenders = append(offenders, fullKey)
				}
				walk(child, depth+1, fullKey)
			}
		case []any:
			for idx, child := range typed {
				walk(child, depth+1, fmt.Sprintf("%s[%d]", prefix, idx))
			}
		}
	}
	walk(doc, 0, "")
	if len(offenders) == 0 {
		return nil
	}
	sort.Strings(offenders)
	return fmt.Errorf("%s : %s ne doit pas apparaître dans un fichier géré ; utilisez credentialRef pour nommer un identifiant stocké", label, strings.Join(offenders, ", "))
}

func readBoundedConfigFile(path string, refuseSymlink bool) ([]byte, error) {
	var linfo os.FileInfo
	if refuseSymlink {
		var err error
		linfo, err = os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return nil, fmt.Errorf("%s est un lien symbolique ou un fichier non régulier ; refus de lecture", path)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s n'est pas un fichier régulier", path)
	}
	if refuseSymlink && !os.SameFile(linfo, info) {
		return nil, fmt.Errorf("%s a changé pendant son ouverture ; refus de lecture", path)
	}
	if info.Size() > maxConfigFileBytes {
		return nil, fmt.Errorf("%s dépasse la taille maximale autorisée (%d octets)", path, maxConfigFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigFileBytes {
		return nil, fmt.Errorf("%s dépasse la taille maximale autorisée (%d octets)", path, maxConfigFileBytes)
	}
	return data, nil
}

// ErrLegacySchema marks a configuration file written with an obsolete
// pre-cutover schema version (settings v1-v2 or project manifest v1-v8).
// Normal launches fail closed on it; only explicit regeneration commands
// (`codebox setup` and `codebox init --replace`) may overwrite it with a fresh
// v3/v9 document.
var ErrLegacySchema = errors.New("version de schéma obsolète")

// ErrInvalidLanguage marks an unsupported or malformed explicit "language"
// value in ~/.config/codebox/settings.json so startup locale resolution fails
// closed instead of silently falling back to OS/default locales.
var ErrInvalidLanguage = errors.New("langue non prise en charge")

type legacySchemaError struct {
	msg string
}

func (e legacySchemaError) Error() string { return e.msg }
func (e legacySchemaError) Unwrap() error { return ErrLegacySchema }

func checkExactSchemaVersion(label string, got, want int, regenerateHint string) error {
	if got < 1 {
		return fmt.Errorf("%s : schemaVersion manquant ou invalide (%d)", label, got)
	}
	if got < want {
		return legacySchemaError{
			msg: fmt.Sprintf("%s : schemaVersion %d n'est plus pris en charge (version attendue : %d) ; relancez '%s' pour regénérer la configuration", label, got, want, regenerateHint),
		}
	}
	if got > want {
		return fmt.Errorf("%s : schemaVersion %d est plus récent que ce que cette version prend en charge (%d) ; mettez à jour codebox pour le lire", label, got, want)
	}
	return nil
}

func decodeStrictObject(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("contenu JSON supplémentaire après l'objet principal")
	}
	return nil
}

func validateJSONObjectNoSecrets(label string, raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("%s : JSON invalide : %w", label, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%s : contenu JSON supplémentaire inattendu", label)
	}
	obj, ok := parsed.(map[string]any)
	if !ok || obj == nil {
		return nil, fmt.Errorf("%s : un objet JSON est attendu", label)
	}
	if err := CheckNoSecretFields(label, obj, false); err != nil {
		return nil, err
	}
	return obj, nil
}

// ValidatePluginRef checks plugin ID syntax and verifies that Config, when
// present, is a secret-free JSON object.
func ValidatePluginRef(label string, ref *PluginRef) error {
	if ref == nil {
		return nil
	}
	if err := plugins.ValidatePluginID(ref.ID); err != nil {
		return fmt.Errorf("%s : %w", label, err)
	}
	if _, err := validateJSONObjectNoSecrets(label+".config", ref.Config); err != nil {
		return err
	}
	return nil
}

func validateModelRef(label, ref string) error {
	if ref == "" || strings.TrimSpace(ref) != ref {
		return fmt.Errorf("%s : référence de modèle invalide %q (format attendu <fournisseur>/<modèle>)", label, ref)
	}
	inst, modelID, ok := strings.Cut(ref, "/")
	if !ok || inst == "" || strings.TrimSpace(modelID) == "" {
		return fmt.Errorf("%s : référence de modèle invalide %q (format attendu <fournisseur>/<modèle>)", label, ref)
	}
	if err := plugins.ValidatePluginID(inst); err != nil {
		return fmt.Errorf("%s : fournisseur invalide dans %q : %w", label, ref, err)
	}
	return nil
}

func validateProviderList(label string, providers []plugins.ProviderInstanceConfig) error {
	seen := make(map[string]bool, len(providers))
	for idx, p := range providers {
		itemLabel := fmt.Sprintf("%s.providers[%d]", label, idx)
		id := p.ID
		if id == "" {
			id = p.Kind
		}
		if err := plugins.ValidatePluginID(id); err != nil {
			return fmt.Errorf("%s : identifiant d'instance invalide : %w", itemLabel, err)
		}
		if seen[id] {
			return fmt.Errorf("%s : identifiant de fournisseur %q en double", label, id)
		}
		seen[id] = true
		if err := plugins.ValidatePluginID(p.Kind); err != nil {
			return fmt.Errorf("%s : type de fournisseur invalide : %w", itemLabel, err)
		}
		if _, err := validateJSONObjectNoSecrets(itemLabel+".config", p.Config); err != nil {
			return err
		}
	}
	return nil
}

func validateUniqueIDList(label string, items []string) error {
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if item == "" || strings.TrimSpace(item) != item {
			return fmt.Errorf("%s : entrée invalide %q", label, item)
		}
		if seen[item] {
			return fmt.Errorf("%s : entrée %q en double", label, item)
		}
		seen[item] = true
	}
	return nil
}

// ValidateUserSettings validates structural and security invariants of a v3
// UserSettings document without requiring a live plugin registry.
func ValidateUserSettings(us UserSettings) error {
	if err := checkExactSchemaVersion("paramètres utilisateur", us.SchemaVersion, UserSettingsSchemaVersion, "codebox setup"); err != nil {
		return err
	}
	if err := ValidatePluginRef("credentialStore", us.CredentialStore); err != nil {
		return fmt.Errorf("paramètres utilisateur : %w", err)
	}
	if err := ValidatePluginRef("defaults.runtime", us.Defaults.Runtime); err != nil {
		return fmt.Errorf("paramètres utilisateur : %w", err)
	}
	if err := ValidatePluginRef("defaults.agent", us.Defaults.Agent); err != nil {
		return fmt.Errorf("paramètres utilisateur : %w", err)
	}
	if us.Defaults.Isolation != "" && !us.Defaults.Isolation.Valid() {
		return fmt.Errorf("paramètres utilisateur : niveau d'isolation invalide %q (attendu : full ou backend)", us.Defaults.Isolation)
	}
	if us.Defaults.Model != "" {
		if err := validateModelRef("paramètres utilisateur.defaults.model", us.Defaults.Model); err != nil {
			return err
		}
	}
	if err := validateProviderList("paramètres utilisateur", us.Providers); err != nil {
		return err
	}
	seenModels := make(map[string]bool, len(us.Models))
	for _, m := range us.Models {
		if err := validateModelRef("paramètres utilisateur.models", m); err != nil {
			return err
		}
		if seenModels[m] {
			return fmt.Errorf("paramètres utilisateur.models : modèle %q en double", m)
		}
		seenModels[m] = true
	}
	for ref, apiID := range us.ProviderModelIDs {
		if err := validateModelRef("paramètres utilisateur.providerModelIDs", ref); err != nil {
			return err
		}
		if strings.TrimSpace(apiID) == "" {
			return fmt.Errorf("paramètres utilisateur.providerModelIDs : identifiant API vide pour %q", ref)
		}
	}
	if strings.TrimSpace(us.Language) != "" {
		if _, _, err := i18n.ParseSupported(us.Language); err != nil {
			return fmt.Errorf("paramètres utilisateur.language : %w %q (attendu : en ou fr)", ErrInvalidLanguage, strings.TrimSpace(us.Language))
		}
	}
	return nil
}

// ValidateProjectSecretsConfig validates the secret-free secrets block of a v9
// project manifest.
func ValidateProjectSecretsConfig(s *ProjectSecretsConfig) error {
	if s == nil {
		return nil
	}
	if err := plugins.ValidatePluginID(s.Source); err != nil {
		return fmt.Errorf("secrets de projet : source invalide : %w", err)
	}
	if _, err := validateJSONObjectNoSecrets("secrets.config", s.Config); err != nil {
		return fmt.Errorf("secrets de projet : %w", err)
	}
	seen := make(map[string]bool, len(s.Bindings))
	for _, hint := range s.Bindings {
		if err := ValidateComponentPath(hint.Component); err != nil {
			return fmt.Errorf("liaison de secrets de projet : %w", err)
		}
		if !validEnvIdentifier(hint.Name) {
			return fmt.Errorf("liaison de secrets de projet : nom de variable invalide %q", hint.Name)
		}
		key := hint.Component + "\x00" + hint.Name
		if seen[key] {
			return fmt.Errorf("liaison de secrets de projet : %s en double dans %s", hint.Name, hint.Component)
		}
		seen[key] = true
		switch hint.Delivery {
		case "", "proxy":
			if hint.GuestEnv != "" && !validEnvIdentifier(hint.GuestEnv) {
				return fmt.Errorf("liaison de secrets de projet %s (%s) : guestEnv invalide %q", hint.Name, hint.Component, hint.GuestEnv)
			}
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

// ValidateComponentPath checks a canonical relative dotenv component path.
func ValidateComponentPath(p string) error {
	if p == "" || len(p) > 256 || p == "." || path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, "\\:") {
		return fmt.Errorf("chemin de composant dotenv invalide %q", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("chemin de composant dotenv invalide %q", p)
		}
	}
	for _, r := range p {
		if r < 32 || r == 127 {
			return fmt.Errorf("caractère de contrôle invalide dans le chemin du composant")
		}
	}
	return nil
}

func validEnvIdentifier(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

// ValidateProjectManifest validates structural and security invariants of a v9
// ProjectManifest document without requiring a live plugin registry.
func ValidateProjectManifest(pm ProjectManifest) error {
	if err := checkExactSchemaVersion("manifeste de projet", pm.SchemaVersion, ProjectManifestSchemaVersion, "codebox init --replace"); err != nil {
		return err
	}
	if err := ValidatePluginRef("runtime", pm.Runtime); err != nil {
		return fmt.Errorf("manifeste de projet : %w", err)
	}
	if err := ValidatePluginRef("agent", pm.Agent); err != nil {
		return fmt.Errorf("manifeste de projet : %w", err)
	}
	if pm.Isolation != "" && !pm.Isolation.Valid() {
		return fmt.Errorf("manifeste de projet : niveau d'isolation invalide %q (attendu : full ou backend)", pm.Isolation)
	}
	if pm.Model != "" {
		if err := validateModelRef("manifeste de projet.model", pm.Model); err != nil {
			return err
		}
	}
	if err := validateProviderList("manifeste de projet", pm.Providers); err != nil {
		return err
	}
	seenModels := make(map[string]bool, len(pm.Models))
	for _, m := range pm.Models {
		if err := validateModelRef("manifeste de projet.models", m); err != nil {
			return err
		}
		if seenModels[m] {
			return fmt.Errorf("manifeste de projet.models : modèle %q en double", m)
		}
		seenModels[m] = true
	}
	if err := validateUniqueIDList("manifeste de projet.mcp", pm.MCP); err != nil {
		return err
	}
	if err := validateUniqueIDList("manifeste de projet.skills", pm.Skills); err != nil {
		return err
	}
	if err := ValidateProjectSecretsConfig(pm.Secrets); err != nil {
		return fmt.Errorf("manifeste de projet : %w", err)
	}
	return nil
}

// ReadUserSettings reads and validates a clean-break v3 settings.json file.
// A missing file yields an empty v3 UserSettings; legacy v1-v2, future versions,
// unknown top-level keys, and secret-suggestive fields fail closed.
func ReadUserSettings(path string) (UserSettings, error) {
	data, err := readBoundedConfigFile(path, false)
	if err != nil {
		if os.IsNotExist(err) {
			return UserSettings{SchemaVersion: UserSettingsSchemaVersion}, nil
		}
		return UserSettings{}, fmt.Errorf("lecture des paramètres utilisateur : %w", err)
	}
	var raw any
	if err := decodeStrictRaw(data, &raw); err != nil {
		return UserSettings{}, fmt.Errorf("paramètres utilisateur %s : JSON invalide : %w", path, err)
	}
	if _, ok := raw.(map[string]any); !ok {
		return UserSettings{}, fmt.Errorf("paramètres utilisateur %s : un objet JSON est attendu", path)
	}
	if err := CheckNoSecretFields("paramètres utilisateur", raw, false); err != nil {
		return UserSettings{}, err
	}
	var header struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return UserSettings{}, fmt.Errorf("paramètres utilisateur %s : %w", path, err)
	}
	if err := checkExactSchemaVersion("paramètres utilisateur", header.SchemaVersion, UserSettingsSchemaVersion, "codebox setup"); err != nil {
		return UserSettings{}, err
	}
	var us UserSettings
	if err := decodeStrictObject(data, &us); err != nil {
		return UserSettings{}, fmt.Errorf("paramètres utilisateur %s : %w", path, err)
	}
	if err := ValidateUserSettings(us); err != nil {
		return UserSettings{}, err
	}
	return us, nil
}

// ReadProjectManifest reads and validates a clean-break v9 .codebox/project.json.
// A missing file returns os.ErrNotExist so callers can distinguish an
// unconfigured project. Symlinks, legacy v1-v8, future versions, unknown keys,
// and secret-suggestive fields fail closed.
func ReadProjectManifest(path string) (ProjectManifest, error) {
	data, err := readBoundedConfigFile(path, true)
	if err != nil {
		return ProjectManifest{}, err
	}
	var raw any
	if err := decodeStrictRaw(data, &raw); err != nil {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : JSON invalide : %w", path, err)
	}
	if _, ok := raw.(map[string]any); !ok {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : un objet JSON est attendu", path)
	}
	if err := CheckNoSecretFields("manifeste de projet", raw, true); err != nil {
		return ProjectManifest{}, err
	}
	var header struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : %w", path, err)
	}
	if err := checkExactSchemaVersion("manifeste de projet", header.SchemaVersion, ProjectManifestSchemaVersion, "codebox init --replace"); err != nil {
		return ProjectManifest{}, err
	}
	var pm ProjectManifest
	if err := decodeStrictObject(data, &pm); err != nil {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : %w", path, err)
	}
	if err := ValidateProjectManifest(pm); err != nil {
		return ProjectManifest{}, err
	}
	return pm, nil
}

func decodeStrictRaw(data []byte, dst *any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("contenu JSON supplémentaire après l'objet principal")
	}
	return nil
}

// WriteUserSettings validates and atomically writes a v3 settings.json file.
func WriteUserSettings(path string, us UserSettings) error {
	us.SchemaVersion = UserSettingsSchemaVersion
	if strings.TrimSpace(us.Language) != "" {
		_, code, err := i18n.ParseSupported(us.Language)
		if err != nil {
			return fmt.Errorf("paramètres utilisateur.language : %w %q (attendu : en ou fr)", ErrInvalidLanguage, strings.TrimSpace(us.Language))
		}
		us.Language = code
	} else {
		us.Language = ""
	}
	if err := ValidateUserSettings(us); err != nil {
		return err
	}
	data, err := json.MarshalIndent(us, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteConfigFile(path, append(data, '\n'), 0o644)
}

// WriteProjectManifest validates and atomically writes a v9 project.json file.
func WriteProjectManifest(path string, pm ProjectManifest) error {
	pm.SchemaVersion = ProjectManifestSchemaVersion
	if err := ValidateProjectManifest(pm); err != nil {
		return err
	}
	data, err := json.MarshalIndent(pm, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteConfigFile(path, append(data, '\n'), 0o644)
}

func atomicWriteConfigFile(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("création de %s : %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(target)+".tmp-*")
	if err != nil {
		return fmt.Errorf("écriture de %s : %w", target, err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("écriture de %s : %w", target, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("écriture de %s : %w", target, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("écriture de %s : %w", target, err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		cleanup()
		return fmt.Errorf("écriture de %s : %w", target, err)
	}
	return nil
}

// HasCompletedSetup reports whether host setup completed cleanly under the v3
// schema (no pending setup-journal.json and at least one durable non-stats setting).
func HasCompletedSetup(stateDir, settingsPath string) (bool, error) {
	journalPath := filepath.Join(stateDir, "setup-journal.json")
	if _, err := os.Stat(journalPath); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	us, err := ReadUserSettings(settingsPath)
	if err != nil {
		return false, err
	}
	return len(us.Providers) > 0 ||
		us.CredentialStore != nil ||
		us.Defaults.Runtime != nil ||
		us.Defaults.Agent != nil ||
		us.Defaults.Isolation != "" ||
		strings.TrimSpace(us.Defaults.Model) != "" ||
		len(us.Models) > 0 ||
		strings.TrimSpace(us.Git.Name) != "" ||
		strings.TrimSpace(us.Git.Email) != "", nil
}

// FlagOverrides holds CLI flag overrides passed into ConfigResolver.Resolve.
type FlagOverrides struct {
	Runtime         string
	Agent           string
	CredentialStore string
	SecretSource    string
	Isolation       string
	NetworkMode     string
	Model           string
	Lang            string
}

// ResolveInput supplies all non-secret sources for ConfigResolver.Resolve.
type ResolveInput struct {
	Flags   FlagOverrides
	Env     EnvLookup
	User    *UserSettings
	Project *ProjectManifest
}

// ResolvedField is one scalar setting with its winning provenance.
type ResolvedField struct {
	Value  string
	Set    bool
	Source ConfigSource
}

// ResolvedRuntime holds the selected RuntimePlugin, its merged config JSON,
// and provenance.
type ResolvedRuntime struct {
	Plugin plugins.RuntimePlugin
	Ref    PluginRef
	Source ConfigSource
}

// ResolvedAgent holds the selected AgentPlugin, its merged config JSON,
// and provenance.
type ResolvedAgent struct {
	Plugin plugins.AgentPlugin
	Ref    PluginRef
	Source ConfigSource
}

// ResolvedCredentialStore holds the selected CredentialStorePlugin (nil when
// none is compiled for this OS and none was requested), its config JSON, and
// provenance.
type ResolvedCredentialStore struct {
	Plugin plugins.CredentialStorePlugin
	Ref    PluginRef
	Source ConfigSource
}

// ResolvedSecretSource holds the selected ProjectSecretSourcePlugin (nil when
// none is compiled and none was requested), its config JSON, and provenance.
type ResolvedSecretSource struct {
	Plugin plugins.ProjectSecretSourcePlugin
	Ref    PluginRef
	Source ConfigSource
}

// ExplainEntry is one secret-free row of `codebox config explain`.
type ExplainEntry struct {
	Field  string
	Value  string
	Set    bool
	Source ConfigSource
}

// ResolvedConfig is the fully resolved, validated, plugin-driven configuration
// produced by ConfigResolver.Resolve. It contains zero secret values.
type ResolvedConfig struct {
	Runtime         ResolvedRuntime
	Agent           ResolvedAgent
	CredentialStore ResolvedCredentialStore
	SecretSource    ResolvedSecretSource
	Isolation       plugins.Isolation
	IsolationSource ConfigSource
	NetworkMode     plugins.NetworkMode
	NetworkSource   ConfigSource
	Model           string
	ModelSource     ConfigSource
	Language        string
	LanguageSource  ConfigSource
	Providers       []plugins.ProviderInstanceConfig
	ProvidersSource ConfigSource
	Models          []string
	ModelsSource    ConfigSource
	MCP             []string
	Skills          []string
	SkillsLocalOnly bool
	Git             GitIdentity
	Stats           StatsSettings
	Explain         []ExplainEntry
}

// ConfigResolver resolves plugin selections, plugin-owned configs, scalar
// settings, and provenance strictly against a compiled-in *plugin.Registry.
// It never hardcodes any plugin ID.
type ConfigResolver struct {
	reg *plugins.Registry
}

// NewConfigResolver constructs a ConfigResolver bound to reg.
func NewConfigResolver(reg *plugins.Registry) (*ConfigResolver, error) {
	if reg == nil {
		return nil, errors.New("registre de plugins requis pour résoudre la configuration")
	}
	return &ConfigResolver{reg: reg}, nil
}

// Resolve evaluates precedence (flags > CODEBOX_* env > project > user >
// registry defaults), merges plugin-owned configs only across matching plugin
// IDs, applies plugin-declared FieldSpec.EnvVar overrides, and validates every
// explicit plugin ID fail-closed against the registry.
func (r *ConfigResolver) Resolve(input ResolveInput) (*ResolvedConfig, error) {
	if input.User != nil {
		if err := ValidateUserSettings(*input.User); err != nil {
			return nil, err
		}
	}
	if input.Project != nil {
		if err := ValidateProjectManifest(*input.Project); err != nil {
			return nil, err
		}
	}
	lookup := input.Env
	if lookup == nil {
		lookup = os.LookupEnv
	}

	out := &ResolvedConfig{}
	if input.User != nil {
		out.Git = input.User.Git
		out.Stats = input.User.Stats
	}
	if input.Project != nil {
		out.MCP = append([]string(nil), input.Project.MCP...)
		out.Skills = append([]string(nil), input.Project.Skills...)
		out.SkillsLocalOnly = input.Project.SkillsLocalOnly
	}

	var explain []ExplainEntry

	// 1. Runtime plugin resolution + plugin-scoped config merge.
	var userRT, projRT *PluginRef
	if input.User != nil {
		userRT = input.User.Defaults.Runtime
	}
	if input.Project != nil {
		projRT = input.Project.Runtime
	}
	rtID, rtSource := resolveAxisID(input.Flags.Runtime, envNonEmpty(lookup, EnvRuntime), projRT, userRT)
	rtPlugin, err := r.reg.ResolveRuntime(rtID)
	if err != nil {
		return nil, err
	}
	rtWinningID := rtPlugin.Meta().ID
	rtCfg, rtFieldRows, rtRawMap, err := mergePluginConfig("runtime", rtWinningID, rtPlugin.ConfigFields(), userRT, projRT, lookup, true)
	if err != nil {
		return nil, err
	}
	out.Runtime = ResolvedRuntime{
		Plugin: rtPlugin,
		Ref:    PluginRef{ID: rtWinningID, Config: rtCfg},
		Source: rtSource,
	}
	explain = append(explain, ExplainEntry{
		Field:  "runtime",
		Value:  rtWinningID,
		Set:    rtSource != SourceDefault,
		Source: rtSource,
	})

	// 2. Agent plugin resolution + plugin-scoped config merge.
	var userAg, projAg *PluginRef
	if input.User != nil {
		userAg = input.User.Defaults.Agent
	}
	if input.Project != nil {
		projAg = input.Project.Agent
	}
	agID, agSource := resolveAxisID(input.Flags.Agent, envNonEmpty(lookup, EnvAgent), projAg, userAg)
	agPlugin, err := r.reg.ResolveAgent(agID)
	if err != nil {
		return nil, err
	}
	agWinningID := agPlugin.Meta().ID
	agCfg, agFieldRows, _, err := mergePluginConfig("agent", agWinningID, agPlugin.ConfigFields(), userAg, projAg, lookup, true)
	if err != nil {
		return nil, err
	}
	out.Agent = ResolvedAgent{
		Plugin: agPlugin,
		Ref:    PluginRef{ID: agWinningID, Config: agCfg},
		Source: agSource,
	}
	explain = append(explain, ExplainEntry{
		Field:  "agent",
		Value:  agWinningID,
		Set:    agSource != SourceDefault,
		Source: agSource,
	})

	// 3. CredentialStore plugin resolution (user-level; fails closed when an
	// explicit ID is missing/unsupported; optional when registry has none).
	var userStore *PluginRef
	if input.User != nil {
		userStore = input.User.CredentialStore
	}
	storeID, storeSource := resolveAxisID(input.Flags.CredentialStore, envNonEmpty(lookup, EnvCredentialStore), nil, userStore)
	var storePlugin plugins.CredentialStorePlugin
	var storeFieldRows []ExplainEntry
	if storeID != "" {
		storePlugin, err = r.reg.CredentialStore(storeID)
		if err != nil {
			return nil, err
		}
	} else if r.reg.Defaults().CredentialStore != "" {
		storePlugin, _ = r.reg.DefaultCredentialStore()
	} else if ordered := OrderedCredentialStores(r.reg); len(ordered) > 0 {
		storePlugin = ordered[0]
	}
	if storePlugin != nil {
		winID := storePlugin.Meta().ID
		storeCfg, rows, _, err := mergePluginConfig("credential_store", winID, storePlugin.ConfigFields(), userStore, nil, lookup, true)
		if err != nil {
			return nil, err
		}
		storeFieldRows = rows
		out.CredentialStore = ResolvedCredentialStore{
			Plugin: storePlugin,
			Ref:    PluginRef{ID: winID, Config: storeCfg},
			Source: storeSource,
		}
		explain = append(explain, ExplainEntry{
			Field:  "credential_store",
			Value:  winID,
			Set:    storeSource != SourceDefault,
			Source: storeSource,
		})
	}

	// 4. ProjectSecretSource plugin resolution (project-level; fails closed
	// when explicitly requested by flag, env, or project manifest).
	var projSec *PluginRef
	if input.Project != nil && input.Project.Secrets != nil {
		projSec = &PluginRef{
			ID:     input.Project.Secrets.Source,
			Config: input.Project.Secrets.Config,
		}
	}
	secID, secSource := resolveAxisID(input.Flags.SecretSource, envNonEmpty(lookup, EnvSecretSource), projSec, nil)
	var secPlugin plugins.ProjectSecretSourcePlugin
	var secFieldRows []ExplainEntry
	if secID != "" {
		secPlugin, err = r.reg.SecretSource(secID)
		if err != nil {
			return nil, err
		}
	} else {
		secPlugin, _ = r.reg.DefaultSecretSource()
	}
	if secPlugin != nil {
		winID := secPlugin.Meta().ID
		enforceRequired := secSource != SourceDefault
		secCfg, rows, _, err := mergePluginConfig("secret_source", winID, secPlugin.ConfigFields(), nil, projSec, lookup, enforceRequired)
		if err != nil {
			return nil, err
		}
		secFieldRows = rows
		out.SecretSource = ResolvedSecretSource{
			Plugin: secPlugin,
			Ref:    PluginRef{ID: winID, Config: secCfg},
			Source: secSource,
		}
		explain = append(explain, ExplainEntry{
			Field:  "secret_source",
			Value:  winID,
			Set:    secSource != SourceDefault,
			Source: secSource,
		})
	}

	// 5. Isolation level.
	var userIso, projIso string
	if input.User != nil {
		userIso = string(input.User.Defaults.Isolation)
	}
	if input.Project != nil {
		projIso = string(input.Project.Isolation)
	}
	isoVal, isoSource := resolveScalar(input.Flags.Isolation, envNonEmpty(lookup, EnvIsolation), projIso, userIso, string(plugins.IsolationFull))
	iso := plugins.Isolation(strings.TrimSpace(isoVal))
	if !iso.Valid() {
		return nil, fmt.Errorf("niveau d'isolation invalide %q (attendu : full ou backend)", isoVal)
	}
	out.Isolation = iso
	out.IsolationSource = isoSource
	explain = append(explain, ExplainEntry{
		Field:  "isolation",
		Value:  string(iso),
		Set:    isoSource != SourceDefault,
		Source: isoSource,
	})

	// 6. Network egress mode.
	var projNet, userNet string
	if rawVal, hasNet := rtRawMap["networkMode"]; hasNet && rawVal != nil {
		rawNet, ok := rawVal.(string)
		if !ok {
			return nil, fmt.Errorf("runtime.%s.networkMode : chaîne de caractères attendue", rtWinningID)
		}
		if strings.TrimSpace(rawNet) != "" {
			if projRT != nil && strings.TrimSpace(projRT.ID) == rtWinningID && jsonHasKey(projRT.Config, "networkMode") {
				projNet = strings.TrimSpace(rawNet)
			} else if userRT != nil && strings.TrimSpace(userRT.ID) == rtWinningID && jsonHasKey(userRT.Config, "networkMode") {
				userNet = strings.TrimSpace(rawNet)
			}
		}
	}
	netVal, netSource := resolveScalar(input.Flags.NetworkMode, envNonEmpty(lookup, EnvNetwork), projNet, userNet, string(plugins.NetworkModeStrict))
	netMode := plugins.NetworkMode(strings.TrimSpace(netVal))
	if !netMode.Valid() {
		return nil, fmt.Errorf("mode réseau invalide %q (attendu : strict, registries ou open)", netVal)
	}
	out.NetworkMode = netMode
	out.NetworkSource = netSource
	explain = append(explain, ExplainEntry{
		Field:  "network",
		Value:  string(netMode),
		Set:    netSource != SourceDefault,
		Source: netSource,
	})

	// 7. Model selection.
	var userModel, projModel string
	if input.User != nil {
		userModel = strings.TrimSpace(input.User.Defaults.Model)
	}
	if input.Project != nil {
		projModel = strings.TrimSpace(input.Project.Model)
	}
	modelVal, modelSource := resolveScalar(input.Flags.Model, envNonEmpty(lookup, EnvModel), projModel, userModel, "")
	if modelVal != "" {
		if err := validateModelRef("model", modelVal); err != nil {
			return nil, err
		}
	}
	out.Model = modelVal
	out.ModelSource = modelSource
	explain = append(explain, ExplainEntry{
		Field:  "model",
		Value:  modelVal,
		Set:    modelSource != SourceDefault,
		Source: modelSource,
	})

	// 8. Providers (fail closed on unknown/uncompiled kinds and project-contract violations).
	var userProviders []plugins.ProviderInstanceConfig
	if input.User != nil {
		userProviders = input.User.Providers
	}
	if input.Project != nil && len(input.Project.Providers) > 0 {
		for _, p := range input.Project.Providers {
			if _, err := r.reg.Provider(p.Kind); err != nil {
				return nil, fmt.Errorf("manifeste de projet : %w", err)
			}
		}
		if err := ValidateProjectProviders(r.reg, input.Project.Providers, userProviders); err != nil {
			return nil, err
		}
		out.Providers = cloneProviderConfigs(input.Project.Providers)
		out.ProvidersSource = SourceProject
	} else if len(userProviders) > 0 {
		for _, p := range userProviders {
			if _, err := r.reg.Provider(p.Kind); err != nil {
				return nil, fmt.Errorf("paramètres utilisateur : %w", err)
			}
		}
		out.Providers = cloneProviderConfigs(userProviders)
		out.ProvidersSource = SourceUser
	} else {
		out.ProvidersSource = SourceDefault
	}
	providerSummary := make([]string, 0, len(out.Providers))
	for _, p := range out.Providers {
		id := strings.TrimSpace(p.ID)
		if id == "" {
			id = p.Kind
		}
		providerSummary = append(providerSummary, fmt.Sprintf("%s (%s)", id, p.Kind))
	}
	explain = append(explain, ExplainEntry{
		Field:  "providers",
		Value:  strings.Join(providerSummary, ", "),
		Set:    out.ProvidersSource != SourceDefault,
		Source: out.ProvidersSource,
	})

	// 9. Enabled models list.
	if input.Project != nil && len(input.Project.Models) > 0 {
		out.Models = append([]string(nil), input.Project.Models...)
		out.ModelsSource = SourceProject
	} else if input.User != nil && len(input.User.Models) > 0 {
		out.Models = append([]string(nil), input.User.Models...)
		out.ModelsSource = SourceUser
	} else {
		out.ModelsSource = SourceDefault
	}

	// 10. UI language (user-scoped: --lang > CODEBOX_LANG > user settings > OS locale > en).
	var userLang string
	if input.User != nil {
		userLang = input.User.Language
	}
	resolvedLang, err := i18n.ResolveLocale(i18n.ResolveInput{
		Flag: input.Flags.Lang,
		User: userLang,
		Env:  lookup,
	})
	if err != nil {
		return nil, formatLanguageResolveError(input.Flags.Lang, envNonEmpty(lookup, EnvLang), userLang)
	}
	langSource := mapI18nSource(resolvedLang.Source)
	out.Language = resolvedLang.Code
	out.LanguageSource = langSource
	explain = append(explain, ExplainEntry{
		Field:  "language",
		Value:  resolvedLang.Code,
		Set:    langSource != SourceDefault,
		Source: langSource,
	})

	// Append plugin-specific non-secret field provenance rows.
	explain = append(explain, rtFieldRows...)
	explain = append(explain, agFieldRows...)
	explain = append(explain, storeFieldRows...)
	explain = append(explain, secFieldRows...)
	out.Explain = explain

	return out, nil
}

func formatLanguageResolveError(flagVal, envVal, userVal string) error {
	if v := strings.TrimSpace(flagVal); v != "" {
		return fmt.Errorf("--lang : langue non prise en charge %q (attendu : en ou fr)", v)
	}
	if v := strings.TrimSpace(envVal); v != "" {
		return fmt.Errorf("%s : langue non prise en charge %q (attendu : en ou fr)", EnvLang, v)
	}
	if v := strings.TrimSpace(userVal); v != "" {
		return fmt.Errorf("paramètres utilisateur.language : langue non prise en charge %q (attendu : en ou fr)", v)
	}
	return fmt.Errorf("langue non prise en charge (attendu : en ou fr)")
}

func mapI18nSource(s i18n.Source) ConfigSource {
	switch s {
	case i18n.SourceFlag:
		return SourceFlag
	case i18n.SourceEnv:
		return SourceEnv
	case i18n.SourceUser:
		return SourceUser
	case i18n.SourceOS:
		return SourceOS
	default:
		return SourceDefault
	}
}

// FormatExplain renders secret-free provenance rows as stable aligned text.
func FormatExplain(entries []ExplainEntry) string {
	var b strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&b, "%-26s %-8s %s\n", e.Field, e.Source, e.Value)
	}
	return b.String()
}

func envNonEmpty(lookup EnvLookup, key string) string {
	v, ok := lookup(key)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

func resolveAxisID(flagVal, envVal string, projRef, userRef *PluginRef) (string, ConfigSource) {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v, SourceFlag
	}
	if v := strings.TrimSpace(envVal); v != "" {
		return v, SourceEnv
	}
	if projRef != nil && strings.TrimSpace(projRef.ID) != "" {
		return strings.TrimSpace(projRef.ID), SourceProject
	}
	if userRef != nil && strings.TrimSpace(userRef.ID) != "" {
		return strings.TrimSpace(userRef.ID), SourceUser
	}
	return "", SourceDefault
}

func resolveScalar(flagVal, envVal, projVal, userVal, defVal string) (string, ConfigSource) {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v, SourceFlag
	}
	if v := strings.TrimSpace(envVal); v != "" {
		return v, SourceEnv
	}
	if v := strings.TrimSpace(projVal); v != "" {
		return v, SourceProject
	}
	if v := strings.TrimSpace(userVal); v != "" {
		return v, SourceUser
	}
	return defVal, SourceDefault
}

func jsonHasKey(raw json.RawMessage, key string) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return false
	}
	_, ok := m[key]
	return ok
}

func mergePluginConfig(
	axis string,
	winningID string,
	fields []plugins.FieldSpec,
	userRef, projRef *PluginRef,
	lookup EnvLookup,
	enforceRequired bool,
) (json.RawMessage, []ExplainEntry, map[string]any, error) {
	merged := map[string]any{}
	sources := map[string]ConfigSource{}

	applyLayer := func(ref *PluginRef, src ConfigSource) error {
		if ref == nil || strings.TrimSpace(ref.ID) != winningID {
			return nil
		}
		obj, err := validateJSONObjectNoSecrets(axis+"."+winningID+".config", ref.Config)
		if err != nil {
			return err
		}
		for k, v := range obj {
			merged[k] = v
			sources[k] = src
		}
		return nil
	}
	if err := applyLayer(userRef, SourceUser); err != nil {
		return nil, nil, nil, err
	}
	if err := applyLayer(projRef, SourceProject); err != nil {
		return nil, nil, nil, err
	}

	var rows []ExplainEntry
	for _, f := range fields {
		if f.Kind == plugins.FieldSecret {
			if _, leaked := merged[f.Key]; leaked {
				return nil, nil, nil, fmt.Errorf("%s.%s : le champ secret %q ne doit pas figurer dans la configuration JSON", axis, winningID, f.Key)
			}
			continue
		}
		if f.EnvVar != "" {
			if rawEnv, ok := lookup(f.EnvVar); ok && strings.TrimSpace(rawEnv) != "" {
				parsed, err := parseFieldEnvValue(f, rawEnv)
				if err != nil {
					return nil, nil, nil, fmt.Errorf("%s (%s.%s) : %w", f.EnvVar, axis, winningID, err)
				}
				merged[f.Key] = parsed
				sources[f.Key] = SourceEnv
			}
		}

		val, exists := merged[f.Key]
		if !exists {
			if enforceRequired && f.Required && f.Default == nil {
				return nil, nil, nil, fmt.Errorf("%s.%s : champ requis manquant %q", axis, winningID, f.Key)
			}
			if f.Default != nil {
				rows = append(rows, ExplainEntry{
					Field:  axis + "." + f.Key,
					Value:  fmt.Sprint(f.Default),
					Set:    false,
					Source: SourceDefault,
				})
			}
			continue
		}

		normalized, err := normalizeAndValidateFieldValue(f, val)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%s.%s.%s : %w", axis, winningID, f.Key, err)
		}
		merged[f.Key] = normalized
		rows = append(rows, ExplainEntry{
			Field:  axis + "." + f.Key,
			Value:  fmt.Sprint(normalized),
			Set:    true,
			Source: sources[f.Key],
		})
	}

	if len(merged) == 0 {
		return nil, rows, merged, nil
	}
	if err := CheckNoSecretFields(axis+"."+winningID+".config", merged, false); err != nil {
		return nil, nil, nil, err
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return nil, nil, nil, err
	}
	return encoded, rows, merged, nil
}

func parseFieldEnvValue(f plugins.FieldSpec, raw string) (any, error) {
	trimmed := strings.TrimSpace(raw)
	switch f.Kind {
	case plugins.FieldInt:
		n, err := strconv.Atoi(trimmed)
		if err != nil {
			return nil, fmt.Errorf("entier attendu pour %q, reçu %q", f.Key, raw)
		}
		return n, nil
	case plugins.FieldBool:
		switch strings.ToLower(trimmed) {
		case "1", "true", "oui", "o", "yes":
			return true, nil
		case "0", "false", "non", "n", "no":
			return false, nil
		default:
			return nil, fmt.Errorf("booléen attendu pour %q, reçu %q", f.Key, raw)
		}
	default:
		return trimmed, nil
	}
}

func normalizeAndValidateFieldValue(f plugins.FieldSpec, val any) (any, error) {
	var normalized any
	switch f.Kind {
	case plugins.FieldInt:
		switch n := val.(type) {
		case int:
			normalized = n
		case int64:
			normalized = int(n)
		case float64:
			if math.Trunc(n) != n || math.IsNaN(n) || math.IsInf(n, 0) || n < float64(math.MinInt32) || n > float64(math.MaxInt32) {
				return nil, fmt.Errorf("nombre entier valide attendu, reçu %v", n)
			}
			normalized = int(n)
		default:
			return nil, fmt.Errorf("nombre entier attendu")
		}
	case plugins.FieldBool:
		b, ok := val.(bool)
		if !ok {
			return nil, fmt.Errorf("booléen attendu")
		}
		normalized = b
	case plugins.FieldString, plugins.FieldURL, plugins.FieldSelect:
		s, ok := val.(string)
		if !ok {
			return nil, fmt.Errorf("chaîne de caractères attendue")
		}
		if f.Required && strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("champ requis vide")
		}
		if f.Kind == plugins.FieldSelect && len(f.Options) > 0 && f.Discover == nil && strings.TrimSpace(s) != "" {
			matched := false
			allowed := make([]string, 0, len(f.Options))
			for _, opt := range f.Options {
				allowed = append(allowed, opt.Value)
				if opt.Value == s {
					matched = true
				}
			}
			if !matched {
				return nil, fmt.Errorf("option non prise en charge %q (autorisées : %s)", s, strings.Join(allowed, ", "))
			}
		}
		normalized = s
	default:
		return nil, fmt.Errorf("type de champ non pris en charge %q", f.Kind)
	}
	if f.Validate != nil {
		if err := f.Validate(normalized); err != nil {
			return nil, err
		}
	}
	return normalized, nil
}

func cloneProviderConfigs(in []plugins.ProviderInstanceConfig) []plugins.ProviderInstanceConfig {
	if len(in) == 0 {
		return nil
	}
	out := make([]plugins.ProviderInstanceConfig, len(in))
	for i, p := range in {
		cp := p
		if len(p.Config) > 0 {
			cp.Config = append(json.RawMessage(nil), p.Config...)
		}
		out[i] = cp
	}
	return out
}
