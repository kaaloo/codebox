package plugins

import (
	"context"
	"encoding/json"
	"slices"
)

// Isolation selects whether the whole coding agent runs inside the sandbox
// (full) or only its headless server runs inside while the host attaches a UI
// (backend).
type Isolation string

const (
	IsolationFull    Isolation = "full"
	IsolationBackend Isolation = "backend"
)

// Valid reports whether iso is a recognized isolation level.
func (iso Isolation) Valid() bool {
	return iso == IsolationFull || iso == IsolationBackend
}

// MCPConnector describes a curated remote MCP integration passed to agents.
type MCPConnector struct {
	ID           string
	Name         string
	Description  string
	Endpoint     string
	Destination  string
	Transport    string
	HealthAction string
	Credential   string
}

// BrowserMCP describes a version-pinned guest-local browser MCP server.
type BrowserMCP struct {
	ID          string
	Name        string
	Description string
	Package     string
	Version     string
	Command     string
	Args        []string
}

// TrustInput identifies one project-relative executable configuration or
// extension file discovered by a Coding Agent plugin. Core resolves paths with
// symlink confinement, hashes regular file content (SHA-256), and enforces
// host-local approval records.
type TrustInput struct {
	RelPath string
	Kind    string
	Reason  string
}

// AgentCapabilities declares the operational and protocol requirements of a
// coding agent plugin.
type AgentCapabilities struct {
	SupportedProtocols         []WireProtocol
	RequiresFullIsolation      bool
	RequiresReliableToolStream bool
	SupportsACP                bool
	SupportsRemoteMCP          bool
	SupportsBrowserMCP         bool
	SupportsStatusBar          bool
}

// SupportsProtocol reports whether the agent can speak protocol.
func (c AgentCapabilities) SupportsProtocol(protocol WireProtocol) bool {
	return slices.Contains(c.SupportedProtocols, protocol)
}

// AgentRenderInput is the runtime-agnostic context passed from core to an
// AgentPlugin to validate selections and build guest artifacts. It carries no
// raw credential values.
type AgentRenderInput struct {
	Isolation     Isolation
	BackendPort   int
	Endpoints     []InferenceEndpoint
	SelectedModel string
	MCPConnectors []MCPConnector
	BrowserMCPs   []BrowserMCP
	AllowWebTools bool
	AgentConfig   json.RawMessage
}

// AgentGuestSpec is the declarative, runtime-agnostic boot and guest-layout
// specification produced by an AgentPlugin and consumed by any RuntimePlugin.
type AgentGuestSpec struct {
	// BootEnv carries non-secret guest environment variables (such as inline
	// configuration documents or version pins).
	BootEnv map[string]string
	// PrepScript is an idempotent POSIX shell provisioning script for the guest.
	PrepScript string
	// ReadinessProbe is a POSIX shell command returning exit code 0 once guest
	// preparation and managed configuration are ready.
	ReadinessProbe string
	// ServerEntrypoint is the guest server command used in backend isolation.
	ServerEntrypoint []string
	// GuestLogPath is the guest log path inspected by `codebox logs`.
	GuestLogPath string
	// NeedsBrowser requests a browser-capable guest image/profile when true.
	NeedsBrowser bool
	// ConfigDigest is a deterministic hex SHA-256 summarizing managed agent
	// config inputs for reconciliation drift detection.
	ConfigDigest string
	// SkillsDir is the guest directory where verified project skills are synced.
	SkillsDir string
	// StatusBarFiles maps relative filenames to agent-specific status bar
	// extension assets merged with core status-core files.
	StatusBarFiles map[string][]byte
	// StatusBarTarget is the guest path outside /workspace where status bar
	// assets are installed.
	StatusBarTarget string
}

// AgentPlugin integrates one coding agent harness (such as opencode or pi)
// independently of any sandbox runtime or inference provider implementation.
type AgentPlugin interface {
	Meta() PluginMeta
	Capabilities() AgentCapabilities
	ConfigFields() []FieldSpec

	// ValidateSelection verifies agent-specific constraints (model references,
	// capabilities, config fields) before init or launch.
	ValidateSelection(input AgentRenderInput) error

	// DefaultModel returns the preferred "<instanceID>/<modelID>" from
	// endpoints when no explicit model is selected, or "" if none is available.
	DefaultModel(endpoints []InferenceEndpoint) string

	// BuildGuestSpec renders the runtime-agnostic guest specification from the
	// InferenceEndpoint IR and selected options.
	BuildGuestSpec(input AgentRenderInput) (AgentGuestSpec, error)

	// DiscoverTrustInputs inspects projectRoot read-only and returns every
	// executable project file that must be pinned by content hash in core's
	// trust gate before launch.
	DiscoverTrustInputs(projectRoot string) ([]TrustInput, error)

	// LaunchInteractive runs post-boot session resume probing and starts the
	// interactive agent TUI inside the guest through the runtime's GuestSession.
	LaunchInteractive(ctx context.Context, sess GuestSession, input AgentRenderInput) error

	// ACPCommand returns the non-TTY command and arguments executed inside the
	// guest when Capabilities().SupportsACP is true.
	ACPCommand(input AgentRenderInput) (cmd string, args []string, err error)
}

// LogPathProvider may be implemented by an AgentPlugin so read-only `logs`
// inspection can resolve the agent's guest log path even when full
// BuildGuestSpec rendering cannot run (for example, broken model or provider
// configuration).
type LogPathProvider interface {
	GuestLogPath() string
}
