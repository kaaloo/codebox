// Package file implements the opt-in owner-only JSON file fallback
// CredentialStorePlugin for headless hosts without an OS-managed encrypted
// keyring.
//
// The file store is NEVER created implicitly: CreateOnConsent defaults to
// false, making Put on a missing file fail with plugin.ErrFileStoreNotConsented.
// All mutations serialize through a cross-process lockfile and atomic 0600
// rename, refusing symlinked directories, files, and lockfiles.
package file

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/storeutil"
)

const (
	// PluginID is the stable machine identifier for the owner-only file store.
	PluginID = "file"

	fileStoreSchemaVersion = 1
)

var (
	_ plugins.CredentialStorePlugin = (*Plugin)(nil)
	_ plugins.CredentialStore       = (*Store)(nil)
)

// Config holds the optional JSON configuration accepted by Plugin.Open.
type Config struct {
	Path            string `json:"path,omitempty"`
	CreateOnConsent bool   `json:"createOnConsent,omitempty"`
}

// Plugin registers the owner-only fallback file store.
type Plugin struct{}

// New returns a new file CredentialStorePlugin.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{
		ID:          PluginID,
		DisplayName: "Fichier d'identifiants (secours)",
		Description: "Stockage local dans un fichier JSON réservé à votre utilisateur (permissions 0600), créé uniquement sur consentement explicite.",
		TrustNotice: "Ce trousseau de secours stocke les identifiants en clair dans un fichier réservé à votre utilisateur (0600) ; il n'est jamais créé sans consentement explicite.",
	}
}

func (p *Plugin) Capabilities() plugins.CredentialStoreCapabilities {
	return plugins.CredentialStoreCapabilities{
		Native:          false,
		RequiresConsent: true,
	}
}

func (p *Plugin) Priority() int {
	return plugins.StorePriorityFallback
}

func (p *Plugin) ConfigFields() []plugins.FieldSpec {
	return []plugins.FieldSpec{
		{
			Key:         "path",
			Label:       "Chemin du fichier d'identifiants",
			Description: "Emplacement personnalisé du fichier JSON réservé à votre utilisateur.",
			Kind:        plugins.FieldString,
			Advanced:    true,
		},
		{
			Key:         "createOnConsent",
			Label:       "Autoriser la création sur consentement",
			Description: "Permet de créer le fichier lors d'une écriture après consentement explicite.",
			Kind:        plugins.FieldBool,
			Advanced:    true,
			Default:     false,
		},
	}
}

// Open opens a file-backed CredentialStore without touching the filesystem.
func (p *Plugin) Open(rawCfg json.RawMessage) (plugins.CredentialStore, error) {
	var cfg Config
	if err := storeutil.DecodeStrictJSON(rawCfg, &cfg); err != nil {
		return nil, fmt.Errorf("configuration du trousseau fichier invalide : %w", err)
	}
	path := strings.TrimSpace(cfg.Path)
	if path == "" {
		dir, err := storeutil.DefaultUserConfigDir()
		if err != nil {
			return nil, fmt.Errorf("dossier de configuration utilisateur introuvable : %w", err)
		}
		path = filepath.Join(dir, "credentials.json")
	}
	return &Store{
		Path:            path,
		CreateOnConsent: cfg.CreateOnConsent,
	}, nil
}

// Store is the owner-only JSON file CredentialStore.
type Store struct {
	Path            string
	CreateOnConsent bool
}

type fileStoreData struct {
	SchemaVersion int               `json:"schemaVersion"`
	Credentials   map[string]string `json:"credentials"`
	Generations   map[string]int    `json:"generations,omitempty"`
}

func (s *Store) Kind() string { return PluginID }

func (s *Store) Put(ctx context.Context, kind plugins.CredentialKind, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := plugins.ValidateCredentialKind(kind); err != nil {
		return err
	}
	if value == "" {
		return errors.New("la valeur de l'identifiant ne peut pas être vide")
	}

	release, err := s.mutationLock(s.CreateOnConsent)
	if err != nil {
		return err
	}
	defer release()

	data, err := s.read()
	if err != nil {
		if !errors.Is(err, plugins.ErrFileStoreNotConsented) {
			return err
		}
		if !s.CreateOnConsent {
			return plugins.ErrFileStoreNotConsented
		}
		data = fileStoreData{
			SchemaVersion: fileStoreSchemaVersion,
			Credentials:   map[string]string{},
		}
	}
	data.SchemaVersion = fileStoreSchemaVersion
	data.Credentials[string(kind)] = value
	if data.Generations == nil {
		data.Generations = map[string]int{}
	}
	data.Generations[string(kind)]++
	return s.write(data)
}

func (s *Store) Get(ctx context.Context, kind plugins.CredentialKind) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := plugins.ValidateCredentialKind(kind); err != nil {
		return "", err
	}
	data, err := s.read()
	if err != nil {
		return "", err
	}
	v, ok := data.Credentials[string(kind)]
	if !ok || v == "" {
		return "", plugins.ErrCredentialNotFound
	}
	return v, nil
}

func (s *Store) Remove(ctx context.Context, kind plugins.CredentialKind) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := plugins.ValidateCredentialKind(kind); err != nil {
		return err
	}
	release, err := s.mutationLock(false)
	if err != nil {
		if errors.Is(err, plugins.ErrFileStoreNotConsented) {
			return plugins.ErrCredentialNotFound
		}
		return err
	}
	defer release()

	data, err := s.read()
	if err != nil {
		if errors.Is(err, plugins.ErrFileStoreNotConsented) {
			return plugins.ErrCredentialNotFound
		}
		return err
	}
	if _, ok := data.Credentials[string(kind)]; !ok {
		return plugins.ErrCredentialNotFound
	}
	delete(data.Credentials, string(kind))
	return s.write(data)
}

func (s *Store) Verify(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := s.read()
	if errors.Is(err, plugins.ErrFileStoreNotConsented) {
		return plugins.ErrFileStoreAbsent
	}
	return err
}

func (s *Store) Generation(ctx context.Context, kind plugins.CredentialKind) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := plugins.ValidateCredentialKind(kind); err != nil {
		return "", err
	}
	data, err := s.read()
	if err != nil {
		if errors.Is(err, plugins.ErrFileStoreNotConsented) {
			return "", nil
		}
		return "", err
	}
	n, ok := data.Generations[string(kind)]
	if !ok {
		return "", nil
	}
	return strconv.Itoa(n), nil
}

func (s *Store) read() (fileStoreData, error) {
	var data fileStoreData
	err := storeutil.RetryFilesystemOperation(func() error {
		var rerr error
		data, rerr = s.readOnce()
		return rerr
	}, storeutil.IsTransientFilesystemError)
	return data, err
}

func (s *Store) readOnce() (fileStoreData, error) {
	data := fileStoreData{
		SchemaVersion: fileStoreSchemaVersion,
		Credentials:   map[string]string{},
	}
	dir := filepath.Dir(s.Path)
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return data, plugins.ErrFileStoreNotConsented
		}
		return data, &plugins.StoreError{Op: "get", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return data, &plugins.StoreError{
			Op:    "get",
			Kind:  PluginID,
			State: plugins.StoreStateCorrupt,
			Err:   fmt.Errorf("%s est un lien symbolique ou n'est pas un dossier ; refus de l'utiliser", dir),
		}
	}
	fi, err := os.Lstat(s.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return data, plugins.ErrFileStoreNotConsented
		}
		return data, &plugins.StoreError{Op: "get", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return data, &plugins.StoreError{
			Op:    "get",
			Kind:  PluginID,
			State: plugins.StoreStateCorrupt,
			Err:   fmt.Errorf("%s est un lien symbolique ; refus de l'utiliser", s.Path),
		}
	}
	if !fi.Mode().IsRegular() {
		return data, &plugins.StoreError{
			Op:    "get",
			Kind:  PluginID,
			State: plugins.StoreStateCorrupt,
			Err:   fmt.Errorf("%s n'est pas un fichier régulier ; refus de l'utiliser", s.Path),
		}
	}
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		return data, &plugins.StoreError{Op: "get", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return data, &plugins.StoreError{
			Op:    "get",
			Kind:  PluginID,
			State: plugins.StoreStateCorrupt,
			Err:   fmt.Errorf("JSON invalide dans %s : %w", s.Path, err),
		}
	}
	if data.SchemaVersion < 1 || data.SchemaVersion > fileStoreSchemaVersion {
		return data, &plugins.StoreError{
			Op:    "get",
			Kind:  PluginID,
			State: plugins.StoreStateCorrupt,
			Err:   fmt.Errorf("version de schéma du magasin %d non prise en charge (attendue : %d) ; mettez codebox à jour", data.SchemaVersion, fileStoreSchemaVersion),
		}
	}
	if data.Credentials == nil {
		data.Credentials = map[string]string{}
	}
	return data, nil
}

func (s *Store) write(data fileStoreData) error {
	dir := filepath.Dir(s.Path)
	dirFi, err := os.Lstat(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			return &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
		}
		if !s.CreateOnConsent {
			return plugins.ErrFileStoreNotConsented
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
		}
	} else if dirFi.Mode()&os.ModeSymlink != 0 || !dirFi.IsDir() {
		return &plugins.StoreError{
			Op:    "add",
			Kind:  PluginID,
			State: plugins.StoreStateCorrupt,
			Err:   fmt.Errorf("%s est un lien symbolique ou n'est pas un dossier ; refus d'écrire à travers", dir),
		}
	}

	if fi, err := os.Lstat(s.Path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return &plugins.StoreError{
				Op:    "add",
				Kind:  PluginID,
				State: plugins.StoreStateCorrupt,
				Err:   fmt.Errorf("%s est un lien symbolique ; refus d'écrire à travers", s.Path),
			}
		}
		if !fi.Mode().IsRegular() {
			return &plugins.StoreError{
				Op:    "add",
				Kind:  PluginID,
				State: plugins.StoreStateCorrupt,
				Err:   fmt.Errorf("%s n'est pas un fichier régulier ; refus d'écrire dessus", s.Path),
			}
		}
		if fi.Mode().Perm() != 0o600 {
			if err := os.Chmod(s.Path, 0o600); err != nil {
				return &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateDenied, Err: err}
			}
		}
	} else if !os.IsNotExist(err) {
		return &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
	}

	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateCorrupt, Err: err}
	}
	if err := storeutil.AtomicWriteOwnerOnly(s.Path, ".credentials.json.tmp-*", raw); err != nil {
		return &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
	}
	return nil
}

func (s *Store) mutationLock(create bool) (func(), error) {
	dir := filepath.Dir(s.Path)
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		if !create {
			return nil, plugins.ErrFileStoreNotConsented
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
		}
	} else if err != nil {
		return nil, &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, &plugins.StoreError{
			Op:    "add",
			Kind:  PluginID,
			State: plugins.StoreStateCorrupt,
			Err:   errors.New("le dossier du fichier d'identifiants doit être un vrai dossier, sans lien symbolique"),
		}
	}

	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
	}
	lockPath := filepath.Join(canonical, filepath.Base(s.Path)+".lock")
	var lockInfo os.FileInfo
	err = storeutil.RetryFilesystemOperation(func() error {
		var lerr error
		lockInfo, lerr = os.Lstat(lockPath)
		return lerr
	}, storeutil.IsTransientFilesystemError)
	if err == nil && lockInfo.Mode()&os.ModeSymlink != 0 {
		return nil, &plugins.StoreError{
			Op:    "add",
			Kind:  PluginID,
			State: plugins.StoreStateCorrupt,
			Err:   errors.New("le verrou du fichier d'identifiants ne doit pas être un lien symbolique"),
		}
	} else if err != nil && !os.IsNotExist(err) {
		return nil, &plugins.StoreError{Op: "add", Kind: PluginID, State: plugins.StoreStateUnavailable, Err: err}
	}

	return (&storeutil.FileLock{Path: lockPath}).Acquire()
}
