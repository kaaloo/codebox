package codebox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/i18n"
)

// Readers and writers for the three managed file formats (settings.json v3,
// project.json v9, lock.json v3). All writes are atomic: the new content lands
// in a temp file next to the target, then is renamed over it, so an
// interrupted write can never leave a half-written managed file behind.

// FS is the filesystem surface the readers/writers use, so tests can inject
// an in-memory FS without touching the real one.
type FS interface {
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, perm os.FileMode) error
	MkdirAll(path string, perm os.FileMode) error
	Remove(path string) error
	RenameTmp(oldPath, newPath string) error
	// WriteTemp writes data to a fresh temporary file in dir (named with
	// base as a prefix) and returns its path. It exists so atomic writes
	// stay inside the injected FS instead of touching the real disk.
	WriteTemp(dir, base string, data []byte, perm os.FileMode) (string, error)
	// CreateExclusive creates path with its content, failing with
	// os.ErrExist when it already exists. It is the exclusive-create
	// primitive used by per-project locks: the OS, not a check-then-write
	// sequence, guarantees exclusivity.
	CreateExclusive(path string, data []byte, perm os.FileMode) error
}

type realFS struct{}

func (realFS) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }
func (realFS) WriteFile(path string, data []byte, perm os.FileMode) error {
	return os.WriteFile(path, data, perm)
}
func (realFS) MkdirAll(path string, perm os.FileMode) error { return os.MkdirAll(path, perm) }
func (realFS) Remove(path string) error                     { return os.Remove(path) }
func (realFS) RenameTmp(oldPath, newPath string) error      { return os.Rename(oldPath, newPath) }
func (realFS) WriteTemp(dir, base string, data []byte, perm os.FileMode) (string, error) {
	tmp, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return "", err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		os.Remove(name)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

func (realFS) CreateExclusive(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	return f.Close()
}

// DefaultFS is the real filesystem.
var DefaultFS FS = realFS{}

func decodeStrictJSONValue(data []byte, dst any, disallowUnknown bool) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if disallowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("contenu JSON supplémentaire après l'objet principal")
	}
	return nil
}

// ReadUserSettings reads and validates a clean-break v3 global settings file.
// A missing file is not an error: it yields empty v3 settings. Legacy v1-v2,
// future versions, unknown keys, and secret-suggestive fields fail closed.
func ReadUserSettings(fs FS, path string) (UserSettings, error) {
	data, err := fs.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return UserSettings{SchemaVersion: userSettingsSchemaVersion}, nil
		}
		return UserSettings{}, fmt.Errorf("lecture des paramètres utilisateur : %w", err)
	}
	var raw any
	if err := decodeStrictJSONValue(data, &raw, false); err != nil {
		return UserSettings{}, fmt.Errorf("paramètres utilisateur %s : JSON invalide : %w", path, err)
	}
	if _, ok := raw.(map[string]any); !ok {
		return UserSettings{}, fmt.Errorf("paramètres utilisateur %s : un objet JSON est attendu", path)
	}
	if err := core.CheckNoSecretFields("paramètres utilisateur", raw, false); err != nil {
		return UserSettings{}, err
	}
	var header struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return UserSettings{}, fmt.Errorf("paramètres utilisateur %s : %w", path, err)
	}
	if err := checkExactSchemaVersion("paramètres utilisateur", header.SchemaVersion, userSettingsSchemaVersion, "codebox setup"); err != nil {
		return UserSettings{}, err
	}
	var c core.UserSettings
	if err := decodeStrictJSONValue(data, &c, true); err != nil {
		return UserSettings{}, fmt.Errorf("paramètres utilisateur %s : %w", path, err)
	}
	if err := core.ValidateUserSettings(c); err != nil {
		return UserSettings{}, err
	}
	return FromCoreUserSettings(c), nil
}

func parseProjectManifestBytes(path string, data []byte) (ProjectManifest, error) {
	var raw any
	if err := decodeStrictJSONValue(data, &raw, false); err != nil {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : JSON invalide : %w", path, err)
	}
	if _, ok := raw.(map[string]any); !ok {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : un objet JSON est attendu", path)
	}
	if err := core.CheckNoSecretFields("manifeste de projet", raw, true); err != nil {
		return ProjectManifest{}, err
	}
	var header struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : %w", path, err)
	}
	if err := checkExactSchemaVersion("manifeste de projet", header.SchemaVersion, projectManifestSchemaVersion, "codebox init --replace"); err != nil {
		return ProjectManifest{}, err
	}
	var c core.ProjectManifest
	if err := decodeStrictJSONValue(data, &c, true); err != nil {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : %w", path, err)
	}
	if err := core.ValidateProjectManifest(c); err != nil {
		return ProjectManifest{}, err
	}
	pm, err := FromCoreProjectManifest(c)
	if err != nil {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : %w", path, err)
	}
	if err := ValidateProjectSecretsManifest(pm.Secrets); err != nil {
		return ProjectManifest{}, fmt.Errorf("manifeste de projet %s : %w", path, err)
	}
	return pm, nil
}

// ReadProjectManifest reads and validates a clean-break v9 project manifest.
// A missing file returns os.ErrNotExist. Symlinks (on realFS), legacy v1-v8,
// future versions, unknown keys, and secret-suggestive fields fail closed.
func ReadProjectManifest(fs FS, path string) (ProjectManifest, error) {
	if _, isReal := fs.(realFS); isReal {
		info, err := os.Lstat(path)
		if err != nil {
			return ProjectManifest{}, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return ProjectManifest{}, fmt.Errorf("%s est un lien symbolique ou un fichier non régulier ; refus de lecture", path)
		}
	}
	data, err := fs.ReadFile(path)
	if err != nil {
		return ProjectManifest{}, err
	}
	return parseProjectManifestBytes(path, data)
}

// ReadLockfile reads and validates a project lockfile. A missing lockfile is
// not an error: a project may not have resolved anything yet.
func ReadLockfile(fs FS, path string) (Lockfile, error) {
	data, err := fs.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Lockfile{SchemaVersion: lockfileSchemaVersion}, nil
		}
		return Lockfile{}, err
	}
	var lf Lockfile
	if err := json.Unmarshal(data, &lf); err != nil {
		return Lockfile{}, fmt.Errorf("fichier de verrouillage %s : %w", path, err)
	}
	var raw any
	if err := decodeStrictJSONValue(data, &raw, false); err != nil {
		return Lockfile{}, fmt.Errorf("fichier de verrouillage %s : JSON invalide : %w", path, err)
	}
	if err := core.CheckNoSecretFields("fichier de verrouillage du projet", raw, false); err != nil {
		return Lockfile{}, err
	}
	if err := checkSchemaVersion("fichier de verrouillage", lf.SchemaVersion, maxSupportedLockfileSchema); err != nil {
		return Lockfile{}, err
	}
	return lf, nil
}

// ValidateDependencySet rejects a manifest/lock pair split by an interrupted
// update. Legacy pairs with no generation remain readable.
func ValidateDependencySet(pm ProjectManifest, lf Lockfile) error {
	if pm.DependencySetID == "" && lf.DependencySetID == "" {
		return nil
	}
	if !isUpdateID(pm.DependencySetID) || pm.DependencySetID != lf.DependencySetID {
		return fmt.Errorf("le manifeste de projet et le fichier de verrouillage appartiennent à des ensembles de dépendances différents ; réparez la paire avant le lancement")
	}
	return nil
}

// atomicWrite writes data to path via a temp file + rename, creating parent
// directories first. The temp file lives in the same directory so rename
// stays on one filesystem. All filesystem access goes through fs, so an
// injected FS sees the temp file and the rename.
func atomicWrite(fs FS, path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := fs.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("création de %s : %w", dir, err)
	}
	name, err := fs.WriteTemp(dir, filepath.Base(path), data, perm)
	if err != nil {
		return fmt.Errorf("écriture de %s : %w", path, err)
	}
	if err := fs.RenameTmp(name, path); err != nil {
		_ = fs.Remove(name)
		return fmt.Errorf("écriture de %s : %w", path, err)
	}
	return nil
}

// WriteUserSettings validates and atomically writes the v3 global settings file.
func WriteUserSettings(fs FS, path string, us UserSettings) error {
	c := us.ToCoreUserSettings()
	if c.Language != "" {
		_, code, err := i18n.ParseSupported(c.Language)
		if err != nil {
			return fmt.Errorf("paramètres utilisateur.language : langue non prise en charge %q (attendu : en ou fr)", c.Language)
		}
		c.Language = code
	}
	if err := core.ValidateUserSettings(c); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(fs, path, append(data, '\n'), 0o644)
}

// WriteProjectManifest validates and atomically writes the v9 project manifest.
func WriteProjectManifest(fs FS, path string, pm ProjectManifest) error {
	if pm.Secrets != nil {
		if err := ValidateProjectSecretsManifest(pm.Secrets); err != nil {
			return err
		}
	}
	c, err := pm.ToCoreProjectManifest()
	if err != nil {
		return err
	}
	if err := core.ValidateProjectManifest(c); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(fs, path, append(data, '\n'), 0o644)
}

// WriteProjectPorts updates only the runtime port mappings inside a v9 project
// manifest while preserving the runtime ID and all sibling config fields.
func WriteProjectPorts(fs FS, path string, ports []PortMapping) error {
	pm, err := ReadProjectManifest(fs, path)
	if err != nil {
		return err
	}
	if len(ports) == 0 {
		pm.Ports = []PortMapping{}
	} else {
		pm.Ports = append([]PortMapping(nil), ports...)
	}
	pm.PortsConfigured = true
	return WriteProjectManifest(fs, path, pm)
}

// WriteLockfile atomically writes the project lockfile.
func WriteLockfile(fs FS, path string, lf Lockfile) error {
	lf.SchemaVersion = lockfileSchemaVersion
	data, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(fs, path, append(data, '\n'), 0o644)
}
