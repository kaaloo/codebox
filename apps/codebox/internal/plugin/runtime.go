package plugin

import (
	"context"
	"encoding/json"
	"io"
	"os"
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

// PortMapping maps one host TCP port to a guest TCP port.
type PortMapping struct {
	Host  uint16 `json:"host"`
	Guest uint16 `json:"guest"`
}

// SecretBinding describes non-secret metadata for one credential bound into a
// sandbox guest. It never carries raw secret values.
type SecretBinding struct {
	Kind                CredentialKind
	GuestEnv            string
	Placeholder         string
	AllowHosts          []string
	AllowPlaceholderFor []string
	Optional            bool
	Provider            bool
}

// ResolvedSecretBinding pairs binding metadata with a transiently resolved
// secret value passed only at the runtime execution boundary.
type ResolvedSecretBinding struct {
	Binding   SecretBinding
	Value     string
	Source    string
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
	InstanceName                 string
	ProjectRoot                  string
	StateDir                     string
	Isolation                    Isolation
	NetworkMode                  NetworkMode
	AgentSpec                    AgentGuestSpec
	RuntimeConfig                json.RawMessage
	GuestCredentialsAcknowledged bool
}

// RuntimeInstance is the project-scoped lifecycle handle for one sandbox.
type RuntimeInstance interface {
	PluginID() string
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

// PortInspector is optionally implemented by a RuntimeInstance whose runtime
// manages host-to-guest port forwards.
type PortInspector interface {
	PortMappings(ctx context.Context) ([]PortMapping, error)
}

// RevokeRequest describes a host credential removal that every registered
// runtime must evaluate against its active and stopped instances.
type RevokeRequest struct {
	Kind     CredentialKind
	Store    string
	StateDir string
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
