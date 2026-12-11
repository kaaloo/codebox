package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// ExecResult is the outcome of a guest or host command execution. A nonzero
// ExitCode is a normal result; a non-nil error indicates the command failed to
// start or the transport failed.
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// WorkspaceMode describes how a sandbox runtime isolates the project workspace.
type WorkspaceMode string

const (
	// WorkspaceSealed copies filtered files into a guest-owned volume and
	// requires reviewed export back to the host.
	WorkspaceSealed WorkspaceMode = "sealed"
	// WorkspaceMounted bind-mounts the host project directory and enforces a
	// blocking startup secret scan gate.
	WorkspaceMounted WorkspaceMode = "mounted"
)

// SecretTransportMode describes how a sandbox runtime transports bound secrets
// into the guest boundary.
type SecretTransportMode string

const (
	// SecretTransportProxy exposes only inert placeholders in the guest and
	// substitutes real values at the host network boundary for AllowHosts only.
	SecretTransportProxy SecretTransportMode = "proxy"
	// SecretTransportPlaintext delivers raw credentials into the guest,
	// requiring explicit user acknowledgement and blocking live revocation.
	SecretTransportPlaintext SecretTransportMode = "plaintext"
)

// NetworkMode selects outbound guest egress policy on runtimes that support it.
type NetworkMode string

const (
	NetworkModeStrict     NetworkMode = "strict"
	NetworkModeRegistries NetworkMode = "registries"
	NetworkModeOpen       NetworkMode = "open"
)

// Valid reports whether m is a recognized network egress mode.
func (m NetworkMode) Valid() bool {
	switch m {
	case NetworkModeStrict, NetworkModeRegistries, NetworkModeOpen:
		return true
	default:
		return false
	}
}

// Effective normalizes an empty NetworkMode to NetworkModeStrict.
func (m NetworkMode) Effective() NetworkMode {
	if m == "" {
		return NetworkModeStrict
	}
	return m
}

// AllowsWebTools reports whether web fetch/search agent tools should be
// enabled under this egress mode.
func (m NetworkMode) AllowsWebTools() bool {
	return m.Effective() == NetworkModeOpen
}

// PortMapping maps one host TCP port to a guest TCP port.
type PortMapping struct {
	Host  uint16 `json:"host"`
	Guest uint16 `json:"guest"`
}

// EgressDestination identifies one host (exact domain or ".suffix") and TCP
// port permitted for outbound traffic under strict/registries network modes.
type EgressDestination struct {
	Host string `json:"host"`
	Port string `json:"port"`
}

// SecretBinding describes non-secret metadata for one credential bound into a
// sandbox guest. It never carries raw secret values.
type SecretBinding struct {
	Kind     CredentialKind
	GuestEnv string
	// HostEnv optionally overrides the runtime's default transient host
	// transport variable name (for example project-secret bindings or recovery
	// of persisted secret references).
	HostEnv             string
	Placeholder         string
	AllowHosts          []string
	AllowPlaceholderFor []string
	Optional            bool
	Provider            bool
}

// PersistedSecretRef describes one env-reference secret registration read back
// from a stopped sandbox's persisted configuration so recovery can validate
// destination/placeholder compatibility and republish the exact host transport
// variables required to boot the sandbox without rewriting its configuration.
type PersistedSecretRef struct {
	HostEnv      string
	AllowedHosts []string
	Placeholder  *string
}

// ResolvedSecretBinding pairs binding metadata with a transiently resolved
// secret value passed only at the runtime execution boundary.
type ResolvedSecretBinding struct {
	Binding   SecretBinding
	Value     string
	Source    string
	Store     string
	Reference string
}

// String redacts the secret value so accidental formatting never exposes raw
// credentials in logs or diagnostics.
func (b ResolvedSecretBinding) String() string {
	return "ResolvedSecretBinding{GuestEnv:" + b.Binding.GuestEnv + ", Source:" + b.Source + ", Value:[REDACTED]}"
}

// GoString redacts the secret value for %#v formatting as well.
func (b ResolvedSecretBinding) GoString() string {
	return b.String()
}

// RuntimeCapabilities declares the isolation, secret-transport, and transport
// primitives supported by a Sandbox Runtime plugin.
type RuntimeCapabilities struct {
	WorkspaceMode        WorkspaceMode
	SecretTransport      SecretTransportMode
	SupportsBackendMode  bool
	SupportsNonTTYStream bool
	SupportsHostLoopback bool
	SupportsPortForward  bool
	SupportsEgressPolicy bool
	SupportsBrowserImage bool
	SupportsReconcile    bool
}

// GuestSession is the runtime-provided primitive interface through which core
// and coding agent plugins execute commands and transfer files inside a running
// sandbox without depending on any specific runtime implementation.
type GuestSession interface {
	WorkspacePath() string
	Exec(ctx context.Context, cmd string, args ...string) (ExecResult, error)
	ExecShell(ctx context.Context, script string) (ExecResult, error)
	ExecInteractive(ctx context.Context, cwd string, env map[string]string, cmd string, args ...string) error
	CopyFile(ctx context.Context, hostPath, guestPath string, mode os.FileMode) error
	WriteBytes(ctx context.Context, data []byte, guestPath string, mode os.FileMode) error
}

// StdinExecutor is optionally implemented by a GuestSession when its runtime
// supports piping bytes to a guest shell command's standard input without
// placing sensitive data (such as secret-derived digests) into argv.
type StdinExecutor interface {
	ExecShellStdin(ctx context.Context, script string, stdin []byte) (ExecResult, error)
}

// BidirectionalStream represents a non-TTY bidirectional guest process channel
// used by protocol brokers such as ACP.
type BidirectionalStream interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Stderr() io.Reader
	Wait(ctx context.Context) (exitCode int, err error)
	Kill(ctx context.Context) error
	Close() error
}

// StreamExecutor is optionally implemented by a GuestSession when its runtime
// advertises RuntimeCapabilities.SupportsNonTTYStream.
type StreamExecutor interface {
	ExecStream(ctx context.Context, cwd, cmd string, args ...string) (BidirectionalStream, error)
}

// RuntimeOpenSpec supplies the project-scoped launch inputs needed to open a
// RuntimeInstance without passing a giant runtime-coupled Config struct.
type RuntimeOpenSpec struct {
	InstanceName     string
	ProjectName      string
	ProjectRoot      string
	StateDir         string
	Isolation        Isolation
	NetworkMode      NetworkMode
	AgentID          string
	AgentSpec        AgentGuestSpec
	RuntimeConfig    json.RawMessage
	ResolvedBindings []ResolvedSecretBinding
	// BindingsUnresolvedError, when non-nil, carries a transient host
	// credential-store fault observed before Reconcile. Runtimes that support
	// Reconcile may tolerate it only on an existing up-to-date running instance
	// without mutating bindings or weakening revocation tracking; any create,
	// refresh, or start requiring credentials must fail closed with this error.
	BindingsUnresolvedError      error
	Ports                        []PortMapping
	PortsConfigured              bool
	BackendPort                  int
	BackendUsername              string
	BackendPassword              string
	LocalModelPort               int
	LocalModelPorts              []int
	AllowedEgressDestinations    []EgressDestination
	GitName                      string
	GitEmail                     string
	GitHubOrigin                 string
	CredentialRevision           string
	CredentialGeneration         string
	BoundCredentialEntries       []string
	StartTimeout                 time.Duration
	GuestCredentialsAcknowledged bool
	// BeforeCreate optionally gates creating a brand-new sandbox instance
	// (such as project-secret approval prompts). Existing instances bypass
	// BeforeCreate so revocation reconciliation can run first.
	BeforeCreate func(ctx context.Context) error
	// BeforeBackendLaunch optionally runs inside an existing sandbox before
	// launching the backend server process (such as reconciling pinned skills
	// so removed skills are never served).
	BeforeBackendLaunch func(ctx context.Context, sess GuestSession) error
	// ResolveRecoveryBindings optionally resolves host secret transport
	// bindings for a stopped sandbox's persisted secret references during
	// Recover.
	ResolveRecoveryBindings func(ctx context.Context, refs []PersistedSecretRef) ([]ResolvedSecretBinding, error)
	// OnFirstStart is optionally invoked when creating a brand-new sandbox so
	// callers can report cold-start progress and record timing.
	OnFirstStart func()
}

// RuntimeInstance is the project-scoped lifecycle handle for one sandbox.
type RuntimeInstance interface {
	PluginID() string
	// InstanceName returns the runtime-native identifier used by host-level
	// sweeps (RunningInstances, StopInstance, InstancePortMappings).
	InstanceName() string
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Restart(ctx context.Context) error
	Recreate(ctx context.Context) error
	Clean(ctx context.Context) error
	Doctor(ctx context.Context) error
	Logs(ctx context.Context, follow bool) error
	Shell(ctx context.Context) error
	IsRunning(ctx context.Context) (bool, error)
	Endpoint(ctx context.Context) (string, error)
	Status(ctx context.Context) (string, error)
	WaitReady(ctx context.Context) error
	Session(ctx context.Context) (GuestSession, error)
}

// Reconciler is optionally implemented by a RuntimeInstance when its runtime
// supports non-destructive state reconciliation without recreating the guest.
type Reconciler interface {
	Reconcile(ctx context.Context) error
}

// SealedWorkspaceChecker is optionally implemented by a RuntimeInstance whose
// runtime advertises WorkspaceSealed to verify fail-closed that /workspace is
// guest-owned (never a host bind mount) before host-to-guest transfers.
type SealedWorkspaceChecker interface {
	VerifySealedWorkspace(ctx context.Context) error
}

// RecoverableInstance is optionally implemented by a RuntimeInstance to boot a
// stopped sandbox with its persisted start script and persisted secret
// references (without applying new configuration) solely for workspace
// recovery.
type RecoverableInstance interface {
	Recover(ctx context.Context) error
}

// PortInspector is optionally implemented by a RuntimeInstance whose runtime
// manages host-to-guest port forwards.
type PortInspector interface {
	PortMappings(ctx context.Context) ([]PortMapping, error)
}

// DesiredPortReporter is optionally implemented by a RuntimeInstance to report
// the host-to-guest TCP port mappings its configuration will bind on creation
// or recreation.
type DesiredPortReporter interface {
	DesiredPorts() []PortMapping
}

// InstancePortInspector is optionally implemented by a RuntimePlugin whose
// host-level running instances can report their active host-to-guest port
// mappings by runtime-native instance name (used for cross-project host port
// collision checks).
type InstancePortInspector interface {
	InstancePortMappings(ctx context.Context, name string) ([]PortMapping, error)
}

// ErrRevocationBlocked refuses a credential removal that cannot take effect
// because one or more running plaintext-transport instances already hold the
// raw credential inside the guest.
type ErrRevocationBlocked struct {
	RuntimeID      string
	Kind           CredentialKind
	Instances      []string
	BoundInstances []string
}

func (e *ErrRevocationBlocked) Error() string {
	return fmt.Sprintf("l'identifiant %q est détenu en clair par des instances en cours d'exécution %v ; "+
		"arrêtez-les d'abord (codebox stop) — supprimer l'identifiant stocké ne peut pas révoquer la copie que la sandbox détient déjà",
		e.Kind, e.Instances)
}

// ErrRecreateNeeded is the typed refusal returned when a creation-fixed
// sandbox attribute changed and cannot be applied non-destructively in place.
type ErrRecreateNeeded struct {
	RuntimeID string
	Instance  string
	Reason    string
	Reasons   []string
}

func (e *ErrRecreateNeeded) Error() string {
	cmd := "codebox recreate"
	if e.RuntimeID != "" {
		cmd = fmt.Sprintf("codebox recreate --runtime %s", e.RuntimeID)
	}
	return fmt.Sprintf("%s ne peut pas appliquer ce changement sur place : %s. "+
		"La recréation est destructive et fait perdre les sessions de la sandbox, les outils installés dans la sandbox et les fichiers propres à la sandbox. "+
		"Pour récupérer d'abord le travail de l'agent : 'codebox workspace recover' puis 'codebox workspace apply'. "+
		"Lancez ensuite '%s' si cela est acceptable",
		e.Instance, e.Reason, cmd)
}

// ErrRuntimeLookupFailed marks a single-instance lookup failure when a runtime
// control plane cannot verify whether the target instance exists.
var ErrRuntimeLookupFailed = errors.New("échec de la recherche de l'instance du runtime")

// RevokeRequest describes a host credential removal that every registered
// runtime must evaluate against its active and stopped instances (or against a
// single named instance when Instance is non-empty).
type RevokeRequest struct {
	// Instance optionally restricts revocation to one project-scoped sandbox
	// instance (for example `codebox bindings revoke`). Empty sweeps all
	// managed instances.
	Instance string
	// Entry names the credential-store entry being deleted (usually a
	// CredentialKind or a host-bound credentialRef). Falls back to string(Kind)
	// when empty.
	Entry            string
	Kind             CredentialKind
	Store            string
	StateDir         string
	GuestEnvs        []string
	AffectsInference bool
	// DryRun instructs the runtime to evaluate and report what would be revoked
	// or blocked without mutating any instance state.
	DryRun bool
}

// EffectiveEntry returns Entry when set, or string(Kind) otherwise.
func (r RevokeRequest) EffectiveEntry() string {
	if r.Entry != "" {
		return r.Entry
	}
	return string(r.Kind)
}

// RevokeResult reports what a runtime did (or refused to do) when revoking a
// stored credential.
type RevokeResult struct {
	LiveRevoked        []string
	StoppedCleared     []string
	SkippedEnv         []string
	RevokedEnvs        []string
	Pending            []string
	PlaceholderDangles bool
	// BlockedInstances lists running instances holding the credential in
	// plaintext where live revocation cannot take effect.
	BlockedInstances []string
}

// RuntimePlugin integrates one sandbox backend (such as microsandbox or
// agent-vm) into codebox.
type RuntimePlugin interface {
	Meta() PluginMeta
	Capabilities() RuntimeCapabilities
	ConfigFields() []FieldSpec

	// CheckInstalled performs a read-only check for host prerequisites and
	// returns an optional installation hint when missing.
	CheckInstalled(ctx context.Context) (installed bool, hint string)

	// GuestLoopbackURL maps a host loopback TCP port to a guest-reachable base
	// URL when Capabilities().SupportsHostLoopback is true.
	GuestLoopbackURL(port int) (string, error)

	// Open creates a project-scoped instance handle from spec.
	Open(spec RuntimeOpenSpec) (RuntimeInstance, error)

	// Global host-level sweeps across all managed instances of this runtime:
	RunningInstances(ctx context.Context) ([]string, error)
	StopInstance(ctx context.Context, name string) error
	RevokeCredential(ctx context.Context, req RevokeRequest) (RevokeResult, error)
}
