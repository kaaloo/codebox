// Package local implements the host-local ProjectSecretSourcePlugin backed by
// a per-project SHA-256-scoped metadata index and the active host
// CredentialStore.
//
// It preserves every security invariant of local project secrets:
//   - Scope is derived from the canonical (symlink-resolved) project root.
//   - Symlinks anywhere along the state directory, index, journal, or lockfile
//     are refused.
//   - Values are stored as opaque per-project references encoded with the
//     cb-env-v1: envelope; missing approved entries fail closed with
//     plugin.ErrProjectSecretImportMissing.
//   - Store stderr is never propagated verbatim in errors (preventing leaks of
//     rejected secret material) while preserving typed StoreError states.
package local

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/internal/storeutil"
)

const (
	// PluginID is the stable machine identifier for the local project secret source.
	PluginID = "local"

	indexSchemaVersion = 1
	valueEnvelope      = "cb-env-v1:"
)

var (
	_ plugin.ProjectSecretSourcePlugin = (*Plugin)(nil)
	_ plugin.ProjectSecretValueSource  = (*Source)(nil)
)

// Config holds the JSON configuration accepted by Plugin.Open.
type Config struct {
	ProjectRoot string `json:"projectRoot"`
	StateDir    string `json:"stateDir,omitempty"`
}

// Plugin registers the host-local project secret source.
type Plugin struct{}

// New returns a new local ProjectSecretSourcePlugin.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          PluginID,
		DisplayName: "Secrets de projet locaux",
		Description: "Résout les secrets de projet importés localement dans le trousseau du poste pour la racine du projet.",
	}
}

func (p *Plugin) Capabilities() plugin.ProjectSecretSourceCapabilities {
	return plugin.ProjectSecretSourceCapabilities{
		Remote: false,
	}
}

func (p *Plugin) ConfigFields() []plugin.FieldSpec {
	return []plugin.FieldSpec{
		{
			Key:         "projectRoot",
			Label:       "Racine du projet",
			Description: "Dossier racine canonique du projet pour dériver son périmètre d'isolation.",
			Kind:        plugin.FieldString,
			Required:    true,
		},
		{
			Key:         "stateDir",
			Label:       "Dossier d'état hôte",
			Description: "Dossier contenant l'index des secrets de projet sur le poste hôte.",
			Kind:        plugin.FieldString,
			Advanced:    true,
		},
	}
}

// Open constructs a local project secret value source bound to hostStore and
// the canonical project scope without creating directories or files on disk.
func (p *Plugin) Open(ctx context.Context, rawCfg json.RawMessage, hostStore plugin.CredentialStore, _ *http.Client) (plugin.ProjectSecretValueSource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if hostStore == nil {
		return nil, errors.New("un trousseau d'identifiants hôte est requis pour la source de secrets locale")
	}
	var cfg Config
	if err := storeutil.DecodeStrictJSON(rawCfg, &cfg); err != nil {
		return nil, fmt.Errorf("configuration de la source de secrets locale invalide : %w", err)
	}
	projectRoot := strings.TrimSpace(cfg.ProjectRoot)
	if projectRoot == "" {
		return nil, errors.New("la source de secrets locale exige une racine de projet")
	}
	stateDir := strings.TrimSpace(cfg.StateDir)
	if stateDir == "" {
		stateDir = storeutil.DefaultStateDir()
	}
	canonical, namespace, err := ProjectScope(projectRoot)
	if err != nil {
		return nil, err
	}
	return &Source{
		root:      canonical,
		namespace: namespace,
		stateDir:  stateDir,
		dir:       filepath.Join(stateDir, "project-secrets", namespace),
		store:     hostStore,
	}, nil
}

// ProjectScope canonicalizes projectRoot (resolving symlinks) and computes the
// SHA-256 hex namespace isolating its host-local project secret index.
func ProjectScope(projectRoot string) (canonical, namespace string, err error) {
	abs, err := filepath.Abs(projectRoot)
	if err != nil {
		return "", "", err
	}
	canonical, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", fmt.Errorf("résolution du périmètre des secrets de projet : %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return "", "", errors.New("la racine des secrets de projet doit être un dossier existant")
	}
	digest := sha256.Sum256([]byte(filepath.ToSlash(canonical)))
	return canonical, hex.EncodeToString(digest[:]), nil
}

// EncodeValue encodes a project secret value into the cb-env-v1: store envelope.
func EncodeValue(value string) string {
	return valueEnvelope + base64.StdEncoding.EncodeToString([]byte(value))
}

// DecodeValue decodes a stored cb-env-v1: project secret envelope.
func DecodeValue(encoded string) (string, error) {
	if !strings.HasPrefix(encoded, valueEnvelope) {
		return "", errors.New("encodage invalide du secret de projet stocké")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, valueEnvelope))
	if err != nil {
		return "", errors.New("encodage invalide du secret de projet stocké")
	}
	decoded := string(raw)
	if !utf8.ValidString(decoded) || strings.IndexByte(decoded, 0) >= 0 {
		return "", errors.New("le secret de projet stocké n'est pas du texte UTF-8 valide")
	}
	return decoded, nil
}

// Source reads approved project secrets from the project-scoped local index
// and backing host CredentialStore.
type Source struct {
	root      string
	namespace string
	stateDir  string
	dir       string
	store     plugin.CredentialStore
}

// Namespace returns the SHA-256 scope identifier derived from the canonical root.
func (s *Source) Namespace() string { return s.namespace }

// Root returns the canonical project root.
func (s *Source) Root() string { return s.root }

type indexEntry struct {
	Profile   string `json:"profile"`
	Component string `json:"component"`
	Name      string `json:"name"`
	Reference string `json:"reference"`
}

type secretIndex struct {
	SchemaVersion int          `json:"schemaVersion"`
	Namespace     string       `json:"namespace"`
	Store         string       `json:"store"`
	Generation    string       `json:"generation,omitempty"`
	Entries       []indexEntry `json:"entries"`
}

func (s *Source) indexPath() string       { return filepath.Join(s.dir, "index.json") }
func (s *Source) journalPath() string     { return filepath.Join(s.dir, "pending.json") }
func (s *Source) lockPath() string        { return filepath.Join(s.dir, "import.lock") }
func (s *Source) referencePrefix() string { return "project-env-" + s.namespace + "-" }

// ResolveProjectSecretValues resolves all requested identities from the local
// index and backing host CredentialStore in a single locked index read.
func (s *Source) ResolveProjectSecretValues(ctx context.Context, requests []plugin.ProjectSecretValueRequest) (map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make(map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue, len(requests))
	if len(requests) == 0 {
		return out, nil
	}
	for _, req := range requests {
		if !validProfile(req.Identity.Profile) || !validComponent(req.Identity.Component) || !validIdentifier(req.Identity.Name) {
			return nil, fmt.Errorf("identité de secret de projet invalide : %s", req.Identity.String())
		}
	}
	if err := s.checkPaths(); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(s.indexPath()); err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w (%s)", plugin.ErrProjectSecretImportMissing, requests[0].Identity.String())
		}
		return nil, err
	}

	release, err := (&storeutil.FileLock{Path: s.lockPath()}).Acquire()
	if err != nil {
		return nil, err
	}
	defer release()

	idx, err := s.readIndex()
	if err != nil {
		return nil, err
	}
	byIdentity := make(map[plugin.ProjectSecretIdentity]string, len(idx.Entries))
	for _, e := range idx.Entries {
		id := plugin.ProjectSecretIdentity{Profile: e.Profile, Component: e.Component, Name: e.Name}
		byIdentity[id] = e.Reference
	}

	for _, req := range requests {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ref, ok := byIdentity[req.Identity]
		if !ok {
			return nil, fmt.Errorf("%w (%s)", plugin.ErrProjectSecretImportMissing, req.Identity.String())
		}
		stored, err := s.store.Get(ctx, plugin.CredentialKind(ref))
		if err != nil {
			if errors.Is(err, plugin.ErrCredentialNotFound) {
				return nil, fmt.Errorf("%w (%s)", plugin.ErrProjectSecretImportMissing, req.Identity.String())
			}
			return nil, s.sanitizeStoreError("get", err)
		}
		decoded, err := DecodeValue(stored)
		if err != nil {
			return nil, fmt.Errorf("secret de projet %s : %w", req.Identity.String(), err)
		}
		out[req.Identity] = plugin.ProjectSecretValue{
			Value:     decoded,
			Source:    s.store.Kind(),
			Reference: ref,
		}
	}
	return out, nil
}

func (s *Source) checkPaths() error {
	for _, p := range []string{s.stateDir, filepath.Dir(s.dir), s.dir, s.indexPath(), s.journalPath(), s.lockPath()} {
		info, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("l'état des secrets de projet ne doit pas utiliser de liens symboliques")
		}
		if (p == s.stateDir || p == filepath.Dir(s.dir) || p == s.dir) && !info.IsDir() {
			return errors.New("le dossier d'état des secrets de projet n'est pas un dossier")
		}
	}
	return nil
}

func (s *Source) readIndex() (secretIndex, error) {
	var idx secretIndex
	if err := s.checkPaths(); err != nil {
		return idx, err
	}
	raw, err := os.ReadFile(s.indexPath())
	if err != nil {
		if os.IsNotExist(err) {
			return idx, plugin.ErrProjectSecretImportMissing
		}
		return idx, err
	}
	if err := json.Unmarshal(raw, &idx); err != nil {
		return idx, fmt.Errorf("l'index des secrets de projet %s est corrompu (%w) : supprimez-le et réimportez le composant", s.indexPath(), err)
	}
	if idx.SchemaVersion != indexSchemaVersion {
		return idx, fmt.Errorf("l'index des secrets de projet %s a la version de schéma %d, cette version du binaire comprend la version %d", s.indexPath(), idx.SchemaVersion, indexSchemaVersion)
	}
	if idx.Namespace != s.namespace {
		return idx, fmt.Errorf("l'index des secrets de projet %s appartient à un autre périmètre de projet", s.indexPath())
	}
	if idx.Store != s.store.Kind() {
		return idx, fmt.Errorf("les secrets de projet ont été importés dans le trousseau %q, mais cette commande a ouvert le magasin %q", idx.Store, s.store.Kind())
	}
	if !validSecretID(idx.Generation) {
		return idx, fmt.Errorf("l'index des secrets de projet %s a un marqueur de génération invalide", s.indexPath())
	}
	seenIDs := make(map[plugin.ProjectSecretIdentity]bool, len(idx.Entries))
	seenRefs := make(map[string]bool, len(idx.Entries))
	for _, e := range idx.Entries {
		id := plugin.ProjectSecretIdentity{Profile: e.Profile, Component: e.Component, Name: e.Name}
		if !validProfile(e.Profile) || !validComponent(e.Component) || !validIdentifier(e.Name) || !s.validReference(e.Reference) || seenIDs[id] || seenRefs[e.Reference] {
			return idx, errors.New("l'index des secrets de projet contient des entrées invalides ou en double")
		}
		seenIDs[id] = true
		seenRefs[e.Reference] = true
	}
	return idx, nil
}

// sanitizeStoreError retains actionable StoreError state without leaking raw
// OS-store stderr that could contain rejected secret material.
func (s *Source) sanitizeStoreError(op string, err error) error {
	state := plugin.StoreStateUnavailable
	var se *plugin.StoreError
	if errors.As(err, &se) && se.State != "" {
		state = se.State
	}
	return &plugin.StoreError{
		Op:    op,
		Kind:  s.store.Kind(),
		State: state,
		Err:   errors.New("l'opération sur les secrets de projet a échoué ; vérifiez le trousseau"),
	}
}

func (s *Source) validReference(ref string) bool {
	return strings.HasPrefix(ref, s.referencePrefix()) && validSecretID(strings.TrimPrefix(ref, s.referencePrefix()))
}

func validSecretID(v string) bool {
	if len(v) != 32 {
		return false
	}
	decoded, err := hex.DecodeString(v)
	return err == nil && len(decoded) == 16 && v == strings.ToLower(v)
}

func validIdentifier(v string) bool {
	if v == "" || len(v) > 128 {
		return false
	}
	for i, r := range v {
		if r != '_' && !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func validProfile(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}
	for _, r := range v {
		if r != '_' && r != '-' && !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func validComponent(v string) bool {
	if v == "" || v == "." || path.IsAbs(v) || path.Clean(v) != v || strings.ContainsAny(v, "\\:") {
		return false
	}
	for _, part := range strings.Split(v, "/") {
		if part == ".." {
			return false
		}
	}
	for _, r := range v {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}
