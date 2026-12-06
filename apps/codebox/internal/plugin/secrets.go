package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// CredentialKind identifies one logical credential entry inside a host
// CredentialStore (for example "openai-compatible", "mistral", "github", or a
// host-bound reference like "openai-compatible:api.example.com").
type CredentialKind string

var (
	// ErrCredentialNotFound is returned by CredentialStore.Get and Remove when
	// no credential is stored under the requested kind.
	ErrCredentialNotFound = errors.New("identifiant introuvable")

	// ErrSecretSourceUnconfigured signals that a project declares a remote
	// project-secret source that is missing or unconfigured in this build. Core
	// fails closed instead of falling back to local store entries.
	ErrSecretSourceUnconfigured = errors.New("le projet déclare une source de secrets non configurée ou absente de ce binaire")
)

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

// CredentialStorePlugin registers one host credential store backend (such as
// macOS Keychain, Windows Credential Manager, Linux Secret Service, or the
// opt-in owner-only file fallback).
type CredentialStorePlugin interface {
	Meta() PluginMeta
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

// ProjectSecretSourcePlugin integrates a project-secret value source (such as
// the local OS-backed store or the stateless codebox-server gateway). Core
// remains solely responsible for approval records, delivery modes, allowed
// destinations, and fail-closed enforcement.
type ProjectSecretSourcePlugin interface {
	Meta() PluginMeta
	ConfigFields() []FieldSpec
	Open(ctx context.Context, rawCfg json.RawMessage, hostStore CredentialStore, httpClient *http.Client) (ProjectSecretValueSource, error)
}
