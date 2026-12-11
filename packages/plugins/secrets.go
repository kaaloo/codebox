package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// CredentialKind identifies one logical credential entry inside a host
// CredentialStore (for example "openai-compatible", "mistral", "github", or a
// host-bound reference like "openai-compatible:api.example.com").
type CredentialKind string

const (
	// StorePriorityNative is the default selection priority for OS-managed
	// encrypted credential stores (Keychain, Credential Manager, Secret Service).
	StorePriorityNative = 100
	// StorePriorityFallback is the default selection priority for opt-in
	// owner-only fallback stores.
	StorePriorityFallback = 10
)

// Store error states classify host credential store failures so callers surface
// distinct recovery instructions rather than collapsing them.
const (
	StoreStateUnavailable = "unavailable"
	StoreStateLocked      = "locked"
	StoreStateDenied      = "denied"
	StoreStateCorrupt     = "corrupt"
)

// StoreError distinguishes host credential store failure modes (unavailable,
// locked, denied, corrupt). Implementations must never include raw secret
// material in Err.
type StoreError struct {
	Op    string
	Kind  string
	State string
	Err   error
}

func (e *StoreError) Error() string {
	msg := fmt.Sprintf("trousseau (%s) %s : %s", e.Kind, e.Op, e.State)
	if e.Err != nil {
		msg += " : " + e.Err.Error()
	}
	return msg
}

func (e *StoreError) Unwrap() error { return e.Err }

var (
	// ErrCredentialNotFound is returned by CredentialStore.Get and Remove when
	// no credential is stored under the requested kind.
	ErrCredentialNotFound = errors.New("identifiant introuvable")

	// ErrFileStoreNotConsented is returned when an opt-in file store does not
	// exist and explicit consent to create it was not granted.
	ErrFileStoreNotConsented = errors.New("fichier d'identifiants non créé : lancez une fois 'codebox auth add --fallback' pour accepter un stockage en clair réservé à votre utilisateur")

	// ErrFileStoreAbsent is the read-side twin of ErrFileStoreNotConsented:
	// the fallback file has never been created, which Verify treats as absent
	// rather than corrupt.
	ErrFileStoreAbsent = errors.New("fichier d'identifiants absent : aucun fichier de secours n'a jamais été créé")

	// ErrProjectSecretImportMissing signals that an approved project secret's
	// backing store entry is gone. It is deliberately distinct from
	// ErrCredentialNotFound so launch fails closed instead of tolerating an
	// inconsistent approval state.
	ErrProjectSecretImportMissing = errors.New("le secret de projet approuvé n'a pas de valeur importée")

	// ErrSecretSourceUnconfigured signals that a project declares a remote
	// project-secret source that is missing or unconfigured in this build. Core
	// fails closed instead of falling back to local store entries.
	ErrSecretSourceUnconfigured = errors.New("le projet déclare une source de secrets non configurée ou absente de ce binaire")
)

// ValidateCredentialKind rejects empty, overly long, or unsafe credential kind
// names (whitespace, control characters, quotes, shell metacharacters) so store
// backends using OS CLIs or lockfiles cannot be injected via a crafted kind.
func ValidateCredentialKind(kind CredentialKind) error {
	s := string(kind)
	if s == "" || len(s) > 256 {
		return fmt.Errorf("type d'identifiant invalide %q", s)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		isPunct := c == '.' || c == '_' || c == ':' || c == '/' || c == '-'
		if !isLower && !isUpper && !isDigit && !isPunct {
			return fmt.Errorf("type d'identifiant invalide %q : caractère non autorisé", s)
		}
	}
	return nil
}

// CredentialStore is the host-side credential persistence contract.
// Implementations must never log or echo secret values in error messages.
type CredentialStore interface {
	Kind() string
	Put(ctx context.Context, kind CredentialKind, value string) error
	Get(ctx context.Context, kind CredentialKind) (string, error)
	Remove(ctx context.Context, kind CredentialKind) error
	Verify(ctx context.Context) error
	Generation(ctx context.Context, kind CredentialKind) (string, error)
}

// CredentialStoreCapabilities describes the security and consent properties of
// a CredentialStorePlugin so Core never hardcodes concrete store IDs.
type CredentialStoreCapabilities struct {
	// Native is true for OS-managed encrypted stores (Keychain, Credential
	// Manager, Secret Service).
	Native bool
	// RequiresConsent is true for fallback stores that must never be created
	// implicitly without explicit user consent.
	RequiresConsent bool
}

// CredentialStorePlugin registers one host credential store backend (such as
// macOS Keychain, Windows Credential Manager, Linux Secret Service, or the
// opt-in owner-only file fallback).
type CredentialStorePlugin interface {
	Meta() PluginMeta
	Capabilities() CredentialStoreCapabilities
	// Priority determines default selection order among OS-compatible stores
	// when no explicit store is configured (higher value wins; ties break by
	// registration order).
	Priority() int
	ConfigFields() []FieldSpec
	Open(cfg json.RawMessage) (CredentialStore, error)
}

// ProjectSecretIdentity uniquely identifies one imported or remote project
// secret variable.
type ProjectSecretIdentity struct {
	Profile   string
	Component string
	Name      string
}

func (i ProjectSecretIdentity) String() string {
	return i.Profile + "/" + i.Component + "/" + i.Name
}

// ProjectSecretValue holds one resolved project secret value alongside its
// non-secret source label and opaque revision/store reference.
type ProjectSecretValue struct {
	Value     string
	Source    string
	Reference string
}

// String redacts the secret value so formatting a ProjectSecretValue never
// leaks raw credential material into logs or errors.
func (v ProjectSecretValue) String() string {
	return "ProjectSecretValue{Source:" + v.Source + ", Reference:" + v.Reference + ", Value:[REDACTED]}"
}

// GoString redacts the secret value for %#v formatting as well.
func (v ProjectSecretValue) GoString() string {
	return v.String()
}

// ProjectSecretValueRequest names one approved delivery whose value the runtime
// needs at start or recovery time.
type ProjectSecretValueRequest struct {
	Identity  ProjectSecretIdentity
	Reference string
}

// ProjectSecretValueSource resolves approved project secret identities in a
// single batch so remote sources fetch once per launch/recovery.
type ProjectSecretValueSource interface {
	ResolveProjectSecretValues(ctx context.Context, requests []ProjectSecretValueRequest) (map[ProjectSecretIdentity]ProjectSecretValue, error)
}

// ProjectSecretSourceCapabilities describes whether a secret source fetches
// values locally or from a remote service.
type ProjectSecretSourceCapabilities struct {
	Remote bool
}

// ProjectSecretSourcePlugin integrates a project-secret value source (such as
// the local OS-backed store or the stateless codebox-server gateway). Core
// remains solely responsible for approval records, delivery modes, allowed
// destinations, and fail-closed enforcement.
type ProjectSecretSourcePlugin interface {
	Meta() PluginMeta
	Capabilities() ProjectSecretSourceCapabilities
	ConfigFields() []FieldSpec
	Open(ctx context.Context, rawCfg json.RawMessage, hostStore CredentialStore, httpClient *http.Client) (ProjectSecretValueSource, error)
}
