package codebox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// msbBaseImage and msbBrowserBaseImage are the digest-pinned upstream base
	// images built on by deploy/guest-images/{standard,browser}/Dockerfile.
	msbBaseImage        = "ghcr.io/anomalyco/opencode@sha256:b34342987ca889fc2cc19cbc046eefc2418e5980a3d696e209fbb401a288f631"
	msbBrowserBaseImage = "debian:bookworm-slim@sha256:3783cc01769c7b2b1b83a5c5ad96c815348e28ed7da68e2e3687004faa906251"

	// msbImage and msbBrowserImage are the prebaked multi-arch Codebox guest
	// images published by .github/workflows/build-guest-images.yml (#549).
	// They bake in the pinned toolchain, OpenCode, Pi (standard), Chromium and
	// chrome-devtools-mcp (browser), and gh so cold boots require zero runtime
	// package-manager network calls under strict egress (#552).
	msbImage        = "ghcr.io/etalab-ia/codebox-guest@sha256:1b79b6170187c21f5fa7120a7b53beeb00bc4544ef87b60b81fd237132a88cdb"
	msbBrowserImage = "ghcr.io/etalab-ia/codebox-guest-browser@sha256:8b44b094ff05135c4078fa1ca862135c084d6c076404a3e416ea1c3a7556ca35"

	msbBrowserAptSnapshot = "20261002T000000Z"
	// Chromium point releases differ between architectures in the pinned
	// snapshot (bookworm-security carries .92 for amd64 and .57 for arm64),
	// so the package pin is per-architecture like the Node SHA-256 below.
	msbBrowserChromiumPackageVersionAMD64 = "154.0.8037.92-1~deb12u1"
	msbBrowserChromiumPackageVersionARM64 = "154.0.8037.57-1~deb12u1"
	msbBrowserChromiumVersionAMD64        = "154.0.8037.92"
	msbBrowserChromiumVersionARM64        = "154.0.8037.57"
	msbBrowserFontsLiberationVersion      = "1:1.07.4-11"
	msbBrowserNodeVersion                 = "22.14.0"
	msbBrowserNodeNPMVersion              = "10.9.2"
	msbBrowserNodeSHA256AMD64             = "69b09dba5c8dcb05c4e4273a4340db1005abeafe3927efda2bc5b249e80437ec"
	msbBrowserNodeSHA256ARM64             = "08bfbf538bad0e8cbb0269f0173cca28d705874a67a22f60b57d99dc99e30050"
	msbBrowserOpenCodeVersion             = OpenCodeVersion

	// msbSandbox is the default singleton instance name used when no project
	// identity is available.
	msbSandbox = "codebox-sandbox"

	// msbGuestEntrypoint is the container entrypoint inside the microVM. It is
	// what launches `opencode serve`.
	msbGuestEntrypoint = "/.msb/scripts/start"

	// msbGuestLog collects the OpenCode start script's output inside the guest;
	// Pi uses msbPiGuestLog so diagnostics name the harness actually in use.
	msbGuestLog   = "/var/log/opencode.log"
	msbPiGuestLog = "/var/log/pi.log"

	// msbToolchainMarker is written by guest-prep.sh once the toolchain
	// install completes. It doubles as the readiness signal for full mode,
	// which has no health endpoint.
	msbToolchainMarker  = "/var/lib/codebox/toolchain-ready"
	msbBrowserMCPMarker = "/var/lib/codebox/browser-mcps-ready"
	// msbPiConfigMarker is written by pi-guest-prep.sh once Pi's models.json and
	// settings.json are on disk. Its content is the fingerprint of the
	// configuration that was written, so a marker left by an earlier
	// configuration cannot report the guest ready for the current one.
	msbPiConfigMarker = "/var/lib/codebox/pi-config-ready"

	// msbProjectSecretHostEnvPrefix namespaces the host-side transport
	// variable of an approved project-secret binding. It is distinct from the
	// built-in CODEBOX_HOST_<var> prefix so the recovery path can tell a
	// project-secret registration (which resolves back through the approved
	// project-secret metadata) from a built-in one (which resolves from the
	// binding registry).
	msbProjectSecretHostEnvPrefix = "CODEBOX_HOST_PROJECT_"

	msbBrowserMCPIDsEnv         = "CODEBOX_BROWSER_MCP_IDS"
	msbBrowserMCPPackagesEnv    = "CODEBOX_BROWSER_MCP_PACKAGES"
	msbBrowserMCPBinariesEnv    = "CODEBOX_BROWSER_MCP_BINARIES"
	msbBrowserMCPFingerprintEnv = "CODEBOX_BROWSER_MCP_FINGERPRINT"

	// Upstream's own variable name, not a CODEBOX_ one: the MCP server reads
	// it directly to skip its npm registry update check (#370).
	msbBrowserMCPNoUpdateChecksEnv = "CHROME_DEVTOOLS_MCP_NO_UPDATE_CHECKS"

	// The probe's exit codes: ready, preparing, or idle with nothing running.
	msbPrepareReady    = 0
	msbPrepareProgress = 2
	msbPrepareIdle     = 3

	// msbToolchainRelaunchLimit bounds how often the wait relaunches a guest
	// where nothing is preparing, so a start script that dies repeatedly
	// cannot spin.
	msbToolchainRelaunchLimit = 3
	// msbToolchainHardCap bounds the total readiness wait even when the guest
	// log keeps advancing. StartTimeout remains the inactivity limit.
	msbToolchainHardCap = 30 * time.Minute
	// msbLaunchAttempts bounds the retry while the guest agent catches up with
	// a freshly started VM.
	msbLaunchAttempts   = 10
	msbLaunchRetryDelay = 2 * time.Second
	msbDoctorTimeout    = 5 * time.Minute

	// msbAllowHost restricts where the default OpenAI-compatible secret may be
	// substituted when no custom endpoint is configured.
	msbAllowHost = DefaultOpenAICompatibleHost

	// msbAPISecretEnv is the guest environment variable OpenCode reads for the
	// OpenAI-compatible provider. Microsandbox exposes the secret *placeholder*
	// under this name; the real key stays on the host and is swapped in at the
	// network boundary for the provider's allowlisted host only.
	//
	// Earlier versions instead persisted the real key under this same name in
	// isolation full, so the name doubles as the marker for a sandbox that must
	// be recreated rather than booted (see rejectLegacyRawKey). Naming it is
	// safe now: the guest only ever holds the placeholder.
	msbAPISecretEnv = OpenAICompatibleAPIKeyEnv

	// msbAPISecretPlaceholder is the exact value the runtime substitutes for
	// the secret in the guest. It mirrors the runtime's own
	// default_placeholder(env_var) = "$MSB_" + env_var. Only this exact value
	// is treated as protected: matching the "$MSB_" prefix instead would let a
	// real credential that happens to start that way pass as a placeholder.
	msbAPISecretPlaceholder = "$MSB_" + msbAPISecretEnv

	// legacyPreProxyAPIKeyEnv is the deprecated guest env var name written in
	// plaintext by earlier versions before proxy secret injection and the
	// provider rename. Current builds never emit it; it is retained solely so
	// rejectLegacyRawKey refuses pre-proxy sandboxes and next-start scrubs any
	// persisted legacy entry.
	legacyPreProxyAPIKeyEnv         = "ALBERT_API_KEY"
	legacyPreProxyAPIKeyPlaceholder = "$MSB_" + legacyPreProxyAPIKeyEnv
)

func msbGuestLogFor(harness Harness) string {
	if harness == HarnessPi {
		return msbPiGuestLog
	}
	return msbGuestLog
}

// msbRelaunchCommandFor restarts the entrypoint from inside a live VM.
// Microsandbox keeps a VM across restarts but runs the entrypoint only at
// creation, so a restarted VM reports `running` with no prepared harness.
// Invoke through `sh`: the SDK stores old scripts without a shebang. The
// background launcher is checked after one second so an immediate death is
// visible rather than hidden by the trailing sleep's zero status.
func msbRelaunchCommandFor(harness Harness) string {
	return "nohup sh " + msbGuestEntrypoint + " >" + msbGuestLogFor(harness) + " 2>&1 & pid=$!; sleep 1; kill -0 \"$pid\" 2>/dev/null"
}

var msbRelaunchCommand = msbRelaunchCommandFor(HarnessOpenCode)

// toolchainClock isolates the readiness wait's time source for deterministic
// progress, inactivity, and hard-cap tests.
type toolchainClock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

type wallToolchainClock struct{}

func (wallToolchainClock) Now() time.Time                             { return time.Now() }
func (wallToolchainClock) After(delay time.Duration) <-chan time.Time { return time.After(delay) }

// MicrosandboxRuntime runs the agent backend in a named Microsandbox microVM
// through the embedded Microsandbox Go SDK. No `msb` CLI install is required:
// the runtime downloads to ~/.microsandbox/ on first use. Real provider API
// keys stay on the host; only the secret-proxy substitution enters the
// microVM, and only for each provider's approved host.
type MicrosandboxRuntime struct {
	cfg Config
	// instance is the sandbox name this backend operates on. It is the
	// project-derived instance name (P05); when Instance is empty the
	// backend stays on the legacy singleton name for compatibility.
	instance string
	// Client is the Microsandbox seam. Tests inject a fake; production uses the
	// SDK adapter (see microsandbox_sdk.go).
	Client msbClient
	// Probe overrides the health probe. It exists so tests can decide the
	// outcome of the "VM running, is the backend alive?" check without binding
	// a real port.
	Probe func(ctx context.Context, endpoint, username, password string) HealthProbe
	// launchRetryDelay is configurable for tests; production uses two seconds.
	launchRetryDelay time.Duration
	// toolchainPollDelay paces the full-mode readiness wait; configurable for tests.
	toolchainPollDelay time.Duration
	// toolchainClock and toolchainHardCap make the readiness wait deterministic
	// in tests. Nil or zero values select the wall clock and production cap.
	toolchainClock   toolchainClock
	toolchainHardCap time.Duration
	// StateDir is the host state dir the binding approvals are read from;
	// empty means the default (~/.local/state/codebox).
	StateDir string
	// CredentialStore names the store the credential must resolve from:
	// "" selects the normal order (native, then file fallback), "native" or
	// "file" pin one store (revocation uses this).
	CredentialStore string
	// OpenCodeOverlay is the managed OpenCode configuration layer (P10):
	// the model selection resolved from the project/user config. The
	// composed OPENCODE_CONFIG_CONTENT replaces the raw embedded asset at
	// every launch, so a model change is effective at the next restart
	// without recreating the sandbox.
	OpenCodeOverlay ManagedOverlay
	// credentialRead reads a stored credential; production uses
	// readStoredWith. It is a seam so tests can drive the store paths
	// without a real keychain.
	credentialRead credentialReader
	// ProjectSecrets is the project-scoped secret store (Phase 2). Nil means
	// the runtime derives it from the workspace root and the host credential
	// store; a caller that already resolved one (the CLI, or tests) injects it
	// so the index's recorded store matches the store actually used.
	ProjectSecrets *ProjectSecretStore
	// ProjectSecretValues is the value-resolution seam for approved project
	// secrets. Nil preserves the local OS credential store behavior. A remote
	// source injected here resolves all approved values once per call site,
	// which is shared by start, guest-readable file delivery and recovery.
	ProjectSecretValues ProjectSecretValueSource
	// ProjectSecretsManifest carries the schema-7 non-secret remote hints when
	// a project declares shared development secrets. It is host state derived
	// from the manifest, never a grant of access. When present, runtime
	// deliveries come from host-local approvals intersected with these hints
	// instead of the local import index.
	ProjectSecretsManifest *ProjectSecretsManifest
	// ProjectSecretsDeclared is set when the project manifest declares the
	// optional `secrets` block. A declared remote source without an injected
	// resolver must fail closed instead of silently using stale local OS-store
	// values. The flag is host state derived from the manifest, never a grant
	// of access.
	ProjectSecretsDeclared bool
	// ProjectSecretsSourceOverride records an explicit launch-time secret
	// source override (e.g. CODEBOX_SECRET_SOURCE=local or gateway) that takes
	// precedence over the repository manifest's secrets.source declaration.
	ProjectSecretsSourceOverride string
	// ProjectSecretApprovalGate is checked only before creating a new
	// instance. It is host state, never a grant of access. Existing
	// instances must reconcile first so revoked bindings can be unregistered
	// even when a manifest still declares them.
	ProjectSecretApprovalGate func() error
	// currentProjectSecretValues is the resolved value set for one Start call.
	// resolveBindings sets it; syncProjectSecretDelivery consumes and clears it
	// so proxy bindings and guest-readable files cannot observe two different
	// remote bundle revisions. Direct calls from tests keep resolving on their
	// own when this is nil.
	currentProjectSecretValues *resolvedSecretSet
	// Launch is the first-launch report (issue #172). When set on a terminal,
	// the runtime records what each phase did into it and stops printing its
	// own verbose lines, because the CLI renders one French checklist from
	// that state. A nil Launch keeps the legacy verbose behaviour.
	Launch *LaunchUX
	// hostDNSLookup, hostDNSInspect, and goos are seams for CheckGuestDNS so
	// tests never touch the real host resolver or OS DNS configuration (#508).
	hostDNSLookup  func(ctx context.Context, host string) bool
	hostDNSInspect func(ctx context.Context) HostDNSInfo
	goos           string
}

// verbose reports whether this runtime should keep printing its own per-phase
// lines. It is true unless a launch report is taking over on a terminal, so
// scripts, CI and logs lose nothing.
func (m *MicrosandboxRuntime) verbose() bool {
	return m.Launch == nil || !m.Launch.Terminal
}

func (m *MicrosandboxRuntime) say(format string, args ...any) {
	if m.verbose() {
		fmt.Printf(format+"\n", args...)
	}
}

func (m *MicrosandboxRuntime) warn(summary, format string, args ...any) {
	if m.Launch != nil && m.Launch.Terminal {
		m.Launch.AddWarning("%s", summary)
		return
	}
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// An existing VM can still need installation after an interrupted first start.
// Check before relaunching: a fast install could finish before the health wait.
func (m *MicrosandboxRuntime) announceExistingStart(ctx context.Context) {
	if m.Launch == nil {
		return
	}
	code, _, err := m.Client.Exec(ctx, m.InstanceName(), msbGuestPrepareProbeFor(m.cfg.EffectiveHarness()))
	switch {
	case err == nil && code == msbPrepareReady:
		m.Launch.AnnounceWarmStart()
	case err == nil && (code == msbPrepareProgress || code == msbPrepareIdle):
		m.Launch.AnnounceFirstStart()
	default:
		// A failed probe must not turn an unknown state into a warm sample.
		m.Launch.timingUnavailable = true
		m.Launch.AddWarning("durée non enregistrée : état de préparation des outils non vérifié")
	}
}

// NewMicrosandboxRuntime builds a Microsandbox backend with production
// defaults. Without a project context it operates on the legacy singleton
// instance name, so existing behavior is unchanged until callers pass an
// instance (P06 wires the CLI).
func NewMicrosandboxRuntime(cfg Config) *MicrosandboxRuntime {
	return &MicrosandboxRuntime{
		cfg:                cfg,
		instance:           msbSandbox,
		CredentialStore:    cfg.CredentialStore,
		Client:             sdkMSBClient{},
		launchRetryDelay:   msbLaunchRetryDelay,
		toolchainPollDelay: msbLaunchRetryDelay,
	}
}

// NewMicrosandboxRuntimeForInstance builds a backend bound to a
// project-derived instance name (P05).
func NewMicrosandboxRuntimeForInstance(cfg Config, instance string) *MicrosandboxRuntime {
	m := NewMicrosandboxRuntime(cfg)
	if instance != "" {
		m.instance = instance
	}
	return m
}

// InstanceName returns the sandbox name this backend operates on.
func (m *MicrosandboxRuntime) InstanceName() string {
	if m.instance != "" {
		return m.instance
	}
	return msbSandbox
}

// AppliedPortMappings reports the port mappings the running sandbox instance
// was created with. Mappings changed in the project manifest only apply on
// recreate, so this is the authority for which host forwards exist right now.
func (m *MicrosandboxRuntime) AppliedPortMappings(ctx context.Context) ([]PortMapping, error) {
	return m.Client.AppliedPortMappings(ctx, m.InstanceName())
}

// InstancePortMappings reports the persisted port mappings for any named
// Microsandbox instance, used by Dispatcher.Prepare to detect host port
// collisions across concurrent projects (#519).
func (m *MicrosandboxRuntime) InstancePortMappings(ctx context.Context, name string) ([]PortMapping, error) {
	return m.Client.AppliedPortMappings(ctx, name)
}

func (m *MicrosandboxRuntime) ID() Runtime { return RuntimeMicrosandbox }

// msbClient is the Microsandbox surface codebox uses, narrowed from the SDK
// so tests can fake it without a real microVM runtime.
type msbClient interface {
	// EnsureInstalled downloads the microsandbox runtime if missing.
	EnsureInstalled(ctx context.Context) error
	// Doctor runs the diagnostic command from the SDK-managed runtime.
	Doctor(ctx context.Context) (string, error)
	// Lookup returns the managed sandbox's status, or false if it does not exist.
	Lookup(ctx context.Context, name string) (msbSandboxInfo, bool, error)
	// Create creates and boots the sandbox with the given spec.
	Create(ctx context.Context, spec msbSandboxSpec) error
	// Start boots a stopped sandbox.
	Start(ctx context.Context, name string) error
	// ModifyNextStart persists env and secret-reference changes for the next
	// boot. Bindings carry metadata only (guest variable, host transport
	// variable, allowed hosts) — never a value. previouslyApplied lists the
	// project-secret guest variables recorded as applied on the last run, so
	// a lifted approval is actually unregistered instead of surviving as a
	// stale patch entry.
	ModifyNextStart(ctx context.Context, name string, env map[string]string, bindings []msbSecretBinding, previouslyApplied []string) error
	// RotateSecretsLive re-registers each binding as a host env reference on
	// a running sandbox (NoRestart). It is the create path's second step:
	// creation registers an inert sentinel, and this rotates it to the
	// reference before the start script runs.
	RotateSecretsLive(ctx context.Context, name string, bindings []msbSecretBinding) error
	// RemoveSecrets drops the proxy registrations for guestEnvs: live when
	// the sandbox is running (the placeholder dangles in the guest
	// environment until restart), persisted for the next boot when stopped.
	RemoveSecrets(ctx context.Context, name string, guestEnvs []string, live bool) error
	// AppliedPortMappings reports the port mappings the sandbox was created
	// with, from its persisted configuration. Mappings changed in the
	// project manifest only apply on recreate, so this list is the
	// authority for which host forwards exist right now.
	AppliedPortMappings(ctx context.Context, name string) ([]PortMapping, error)
	// Exec runs a shell command in the sandbox, returning its exit code and stderr.
	Exec(ctx context.Context, name, command string) (int, string, error)
	// ExecCapture is Exec with stdout captured too. Change delivery (P22)
	// needs the guest's diff text, which Exec discards.
	ExecCapture(ctx context.Context, name, command string) (stdout, stderr string, code int, err error)
	// ExecCaptureStdin is ExecCapture with data supplied on the command's
	// standard input. It exists because the runtime persists exec argv in its
	// own log, so a secret-derived argument — the digest of a managed file —
	// would be recorded there. Standard input is not part of argv.
	ExecCaptureStdin(ctx context.Context, name, command string, stdin []byte) (stdout, stderr string, code int, err error)
	// Stop gracefully stops a running sandbox.
	Stop(ctx context.Context, name string) error
	// Remove deletes the sandbox and its local state.
	Remove(ctx context.Context, name string) error
	// WorkspaceMount returns the host path mounted at the guest /workspace.
	// An owned (sealed) workspace has no host path, so this returns "".
	WorkspaceMount(ctx context.Context, name string) (string, error)
	// WorkspaceOwned reports whether the sandbox's /workspace is owned
	// storage inside the sandbox rather than a host bind mount (P22). It is
	// the provenance check that replaces mount-staleness detection.
	WorkspaceOwned(ctx context.Context, name string) (bool, error)
	// ServerPortForwarded reports whether the persisted configuration forwards
	// OpenCode's HTTP server port from the guest to the host.
	ServerPortForwarded(ctx context.Context, name string) (bool, error)
	// WriteFile writes one payload to a path inside the running sandbox. It
	// is the host->guest transfer channel; the caller passes files already
	// resolved by the transfer filter.
	WriteFile(ctx context.Context, name, guestPath string, data []byte) error
	// StartScript returns the persisted start script of an existing sandbox,
	// or "" when it cannot be read. The script is fixed at creation, so it is
	// how the sandbox's original isolation mode is detected.
	StartScript(ctx context.Context, name string) (string, error)
	// Env returns the persisted guest environment of an existing sandbox. An
	// error means the environment could not be inspected, which the caller
	// treats as a refusal rather than as an empty environment. The values are
	// used only to detect a plaintext credential persisted by an earlier
	// version; they are never copied into a new sandbox.
	Env(ctx context.Context, name string) (map[string]string, error)
	// PersistedSecretRefs returns the env-reference secret registrations the
	// sandbox's persisted document carries (host transport variable plus the
	// destination allowlist and placeholder fixed at creation). These are the
	// bindings the sandbox was created with, which recovery republishes at boot
	// even when the current provider configuration selects different platforms.
	// An error means the persisted document could not be inspected, treated as a
	// refusal rather than as an empty reference list.
	PersistedSecretRefs(ctx context.Context, name string) ([]persistedSecretRef, error)
	// Shell opens an interactive shell in the sandbox.
	Shell(name string) error
	// AttachInteractive runs a command with args interactively in the sandbox
	// with a working directory, blocking until it exits. It is the TUI channel
	// used by isolation full; Shell() is the /bin/bash special case of it.
	AttachInteractive(ctx context.Context, name, cmd string, args []string, cwd string) (int, error)
	// List returns every managed sandbox known to the runtime, in
	// deterministic order. Managed means carrying the ownership label; the
	// legacy singleton is reported separately by the runtime (it predates
	// labels).
	List(ctx context.Context) ([]msbSandboxInfo, error)
}

// msbSandboxInfo is the status snapshot of the managed sandbox.
type msbSandboxInfo struct {
	Name   string
	Status string
}

// msbSandboxSpec is the full sandbox configuration passed to the SDK. It
// carries binding *metadata* only: no secret value may appear here, so a spec
// can never leak a credential into a persisted config or an SDK error dump.
type msbSandboxSpec struct {
	Name      string // instance name (P05); empty means the legacy singleton
	Image     string
	Isolation Isolation
	Env       map[string]string
	// CPUs and MemoryMB size the guest. Zero means "unset": the create
	// options then fall back to the built-in defaults, so a spec built by a
	// path that does not resolve resources still boots.
	CPUs            int
	MemoryMB        int
	Ports           []PortMapping
	PortsConfigured bool
	// LocalModelPort is the first configured host loopback port of a local model
	// server (ProviderLocal, #447); LocalModelPorts carries every configured
	// local-provider port so each gets a narrow host.microsandbox.internal:<port>
	// egress rule.
	LocalModelPort  int
	LocalModelPorts []int
	// DNSNameservers carries explicit opt-in DNS resolvers from
	// CODEBOX_DNS_NAMESERVERS (#508).
	DNSNameservers []string
	// NetworkMode and AllowedDestinations configure the Microsandbox egress
	// policy (#552): strict allowlist by default, with temporary registries/open
	// DX overrides.
	NetworkMode         NetworkMode
	AllowedDestinations []msbAllowedDestination
	// SealedWorkspace selects the P22 sealed model: /workspace is an owned
	// volume inside the sandbox and the host checkout is NOT mounted. The
	// zero value is refused rather than falling back to a bind mount.
	SealedWorkspace bool
	Bindings        []msbSecretBinding // secret-proxy bindings (metadata only)
	StartScript     string             // guest start script body
}

// validateConfig checks the deterministic start-time configuration (the
// full-mode start timeout). Credential resolution is NOT checked here: it
// involves the credential store and runs in resolveBindings at operation
// time. Restart calls validateConfig before the destructive Clean so a
// configuration error cannot destroy a sandbox that Start would then refuse
// to recreate.
func (m *MicrosandboxRuntime) validateConfig() error {
	// A typo in CODEBOX_START_TIMEOUT must be reported rather than silently
	// replaced by the default. Full mode waits on the guest without ever
	// reaching the validation the backend path performs before its health
	// wait, so validate before doing any runtime work.
	if m.cfg.Isolation == IsolationFull && m.cfg.StartTimeoutErr != nil {
		return m.cfg.StartTimeoutErr
	}
	// A typo in CODEBOX_CPUS or CODEBOX_MEMORY_MB is the same contract:
	// every sibling deferred error is surfaced where the value is consumed,
	// and a recorded-but-unreported error would mean an invalid sizing
	// behaves exactly like an unset one — the "configured but ignored"
	// defect this sizing work exists to remove.
	if m.cfg.SandboxResourcesErr != nil {
		return m.cfg.SandboxResourcesErr
	}
	if m.cfg.DNSNameserversErr != nil {
		return m.cfg.DNSNameserversErr
	}
	if m.cfg.GuestImageErr != nil {
		return m.cfg.GuestImageErr
	}
	if m.cfg.NetworkModeErr != nil {
		return m.cfg.NetworkModeErr
	}
	return nil
}

// stateDirOrDefault returns the host state directory the binding approvals
// live under.
func (m *MicrosandboxRuntime) stateDirOrDefault() string {
	if m.StateDir != "" {
		return m.StateDir
	}
	return DefaultStateDir()
}

// appliedProjectBindings reads the guest variables the host-local inventory
// says this project's sandbox holds. They are the memory the runtime's
// patch-style secret modification needs to unregister a binding whose approval
// was lifted: the record is written by the apply path itself, so it is current
// on the direct Start that `restart` uses as well as on the reconcile path.
//
// An unreadable record is reported as empty, which only means a stale
// registration may survive one more refresh — never that a live one is dropped.
func (m *MicrosandboxRuntime) appliedProjectBindings() []string {
	store, err := m.projectSecretInventoryStore()
	if err != nil {
		return nil
	}
	applied, err := ReadProjectSecretApplied(DefaultFS, m.stateDirOrDefault(), store.Namespace())
	if err != nil {
		return nil
	}
	return append([]string(nil), applied.Envs...)
}

// appliedCustomProviderBindings reads custom inference provider guest variables
// (CODEBOX_PROVIDER_<ID>_API_KEY) recorded in the persisted instance state so
// ModifyNextStart can explicitly drop obsolete custom-provider proxy
// registrations when a custom provider is removed from the configuration.
func (m *MicrosandboxRuntime) appliedCustomProviderBindings() []string {
	stateDir := m.stateDirOrDefault()
	st, err := ReadInstanceState(DefaultFS, instanceStatePath(stateDir, m.InstanceName()))
	if (err != nil || st == nil) && m.StateDir != "" {
		defaultDir := DefaultStateDir()
		if defaultDir != stateDir {
			st, _ = ReadInstanceState(DefaultFS, instanceStatePath(defaultDir, m.InstanceName()))
		}
	}
	return appliedCustomProviderEnvsFromState(st)
}

// appliedRefreshBindings combines applied project-secret guest variables and
// previously applied custom-provider guest variables for stale proxy-secret
// cleanup during ModifyNextStart.
func (m *MicrosandboxRuntime) appliedRefreshBindings() []string {
	return unionSortedStrings(m.appliedProjectBindings(), m.appliedCustomProviderBindings())
}

// resolveBindings computes the binding set in effect for this instance right
// now: the required provider bindings (credentialRef > env > stored entry)
// plus every optional binding that is both approved for this instance
// (host-local bindings.json) and stored. An approved-but-unstored optional
// binding is skipped with a warning rather than blocking the start. Values
// are resolved here, immediately before the runtime operation, and travel
// only through withHostSecrets.
func (m *MicrosandboxRuntime) resolveBindings(ctx context.Context) ([]resolvedBinding, error) {
	read := m.credentialRead
	if read == nil {
		read = readStoredWith
	}
	registered := msbSecretBindingsFor(m.cfg.Providers)
	if err := validateSecretBindings(registered); err != nil {
		return nil, err
	}
	var out []resolvedBinding
	for _, b := range registered {
		if b.Provider {
			provider, ok := providerForBinding(b, m.cfg.Providers)
			if !ok {
				return nil, fmt.Errorf("association de plateforme introuvable pour %s", b.GuestEnv)
			}
			v, src, store, entry, err := resolveProviderWith(read, ctx, m.cfg, provider, m.CredentialStore)
			if err != nil {
				return nil, err
			}
			out = append(out, resolvedBinding{msbSecretBinding: b, source: src, value: v, store: store, entry: entry})
			continue
		}
		approvals, err := ReadBindingApprovals(DefaultFS, bindingApprovalsPath(m.stateDirOrDefault(), m.InstanceName()))
		if err != nil {
			m.warn("approbations illisibles : accès facultatifs ignorés ; détail : codebox bindings list", "Avertissement : impossible de lire les approbations d'association pour %s (%v) ; les associations facultatives sont ignorées", m.InstanceName(), err)
			continue
		}
		if !approvals.Approves(b.Kind) {
			continue
		}
		v, store, err := read(ctx, b.Kind, m.CredentialStore)
		if err != nil {
			if isNotFound(err) {
				m.warn("identifiant facultatif absent ; détail : codebox bindings list", "Avertissement : l'association %s est approuvée pour %s mais aucun identifiant %q n'est enregistré ; elle est ignorée (codebox auth add %s)",
					b.Kind, m.InstanceName(), b.Kind, b.Kind)
				continue
			}
			// A locked, denied, unavailable or corrupt store on an APPROVED
			// binding is a hard error: dropping the binding here would make
			// the omission the desired set, and the refresh would strip the
			// persisted registration (the patch semantics make absence
			// authoritative). A transient store failure must not become the
			// loss of a live binding. A store *fault* is the one failure the
			// no-op start path still tolerates, because the store may come
			// back and an instance that only needs a restart must not become
			// unusable meanwhile (#204). Storage faults are recognised by
			// their typed store error, not by an allow-list of the cases we
			// happened to think of, so anything unrecognised fails closed.
			return nil, fmt.Errorf("impossible de lire l'identifiant %s approuvé pour %s : %w", b.Kind, m.InstanceName(), err)
		}
		out = append(out, resolvedBinding{msbSecretBinding: b, source: bindingSourceStore, value: v, store: store, entry: string(b.Kind)})
	}
	// Phase 2: approved project-secret bindings, after the built-ins. They are
	// resolved last so a system binding always wins a name collision — which
	// validation already refuses — and so the built-in behavior is unchanged
	// for every project that has no project-secret bindings.
	project, err := m.resolveProjectSecretBindings(ctx)
	if err != nil {
		return nil, err
	}
	out = append(out, project...)
	return out, nil
}

// resolveProjectSecretBindings turns the host-local approvals of this project
// into resolved bindings. A project with no binding record resolves to nothing
// and never touches a credential store, so the built-in path is unaffected.
//
// Fail-closed rules, all of which block the start rather than degrade it:
//   - an approved binding whose imported entry is missing, whose profile is
//     not the active one, or which exists with no active profile selected is
//     an error (ProjectSecretStore.Deliveries);
//   - an unreadable or locked credential store is an error, never a silent
//     omission — an omitted binding becomes the desired set, and the runtime
//     patch semantics would then remove a live registration.
func (m *MicrosandboxRuntime) resolveProjectSecretBindings(ctx context.Context) ([]resolvedBinding, error) {
	record, err := m.projectSecretDeliveries(ctx)
	if err != nil {
		return nil, err
	}
	if len(record.deliveries) == 0 {
		for _, undelivered := range record.undelivered {
			m.warn("secrets importés non transmis faute d'approbation ; détail : codebox secrets bindings list", "Remarque : le secret de projet importé %s n'est pas approuvé pour la transmission à la sandbox ; lancez 'codebox secrets bindings approve' pour l'exposer.", undelivered)
		}
		return nil, nil
	}
	store, err := m.projectSecretStore()
	if err != nil {
		return nil, err
	}
	values, err := m.resolveProjectSecretValueSet(ctx, store, record.deliveries)
	if err != nil {
		return nil, err
	}
	// A real Start resolves bindings before delivering files; stash this one
	// set so syncProjectSecretDelivery cannot resolve a second remote bundle.
	m.currentProjectSecretValues = &values
	var out []resolvedBinding
	seen := map[string]bool{}
	for _, d := range record.deliveries {
		// A guest-readable binding is not a proxy binding: the value is
		// written into the guest for local consumption, so registering a
		// placeholder with the proxy would be pointless and would widen the
		// value's exposure beyond what the user approved.
		if d.GuestReadable() {
			continue
		}
		if seen[d.GuestEnv] {
			return nil, fmt.Errorf("deux associations de secrets de projet partagent la variable de la sandbox %s", d.GuestEnv)
		}
		seen[d.GuestEnv] = true
		resolved, err := values.get(ProjectSecretIdentity{Profile: d.Profile, Component: d.Component, Name: d.Name})
		if err != nil {
			return nil, fmt.Errorf("impossible de lire le secret de projet approuvé %s (%s) : %w", d.Name, d.Component, err)
		}
		ref := d.Reference
		if resolved.Reference != "" {
			ref = resolved.Reference
		}
		source := resolved.Source
		if source == "" {
			source = store.Kind()
		}
		out = append(out, resolvedBinding{
			msbSecretBinding: msbSecretBinding{
				Kind:        CredentialKind(d.GuestEnv),
				GuestEnv:    d.GuestEnv,
				Placeholder: d.Marker,
				HostEnv:     msbProjectSecretHostEnvPrefix + d.GuestEnv,
				AllowHosts:  append([]string(nil), d.Destinations...),
				// Required once approved: the approval is the opt-in, and an
				// approved-but-unreadable value must be an error, not a skip.
				Optional: false,
				Project: &ProjectBindingRef{
					Profile: d.Profile, Component: d.Component, Name: d.Name, Reference: ref,
				},
			},
			source: bindingSourceStore,
			value:  resolved.Value,
			store:  source,
			entry:  ref,
		})
	}
	return out, nil
}

func (m *MicrosandboxRuntime) Start(ctx context.Context) error {
	if err := m.validateConfig(); err != nil {
		return err
	}
	bindings, err := m.resolveBindings(ctx)
	if err != nil {
		return err
	}
	if err := m.validateStoredGitHubOrigin(bindings); err != nil {
		return err
	}
	// The host transport variables exist only for the duration of the start:
	// the SDK's env references resolve from this process's environment at
	// apply/boot time, and are restored afterwards.
	return withHostSecrets(bindings, func() error {
		return m.start(ctx, bindings)
	})
}

// start brings the instance up, then guarantees its sealed workspace exists.
// The two steps are separate because provisioning needs a running guest: the
// transfer is written into the sandbox, so it can only happen after boot.
func (m *MicrosandboxRuntime) start(ctx context.Context, bindings []resolvedBinding) error {
	// A Pi guest whose managed configuration this run cannot compose is
	// refused here, before the sandbox is created or refreshed: the composed
	// documents travel in the guest environment, and a start that omits them
	// comes back as a preparation timeout rather than as the reason.
	if err := m.piManagedConfigError(); err != nil {
		return err
	}
	skillsReconciledBeforeLaunch := false
	preflightSkills := func() error {
		if err := m.installProjectSkills(ctx); err != nil {
			return err
		}
		skillsReconciledBeforeLaunch = true
		return nil
	}
	if err := m.startInstanceWithBackendPreflight(ctx, bindings, preflightSkills); err != nil {
		return err
	}
	if err := m.validateExistingGitHubPublicationPolicy(ctx); err != nil {
		return err
	}
	// Idempotent: a guest that already carries its repository is left
	// untouched. Refreshing an existing workspace is explicit
	// (SyncGuestWorkspace / 'codebox workspace sync'), never a side effect
	// of a plain start.
	if err := m.ProvisionGuestWorkspace(ctx, SyncOptions{}); err != nil {
		return err
	}
	if !skillsReconciledBeforeLaunch {
		if err := m.installProjectSkills(ctx); err != nil {
			return err
		}
	}
	if m.cfg.Isolation == IsolationFull {
		if err := m.installManagedStatusBar(ctx); err != nil {
			return err
		}
	}
	// Phase 3: publish the approved project secrets as managed guest dotenv
	// files, after the workspace exists so the files are not overwritten by
	// the transfer, and before the GitHub preparation so a failure stops the
	// start rather than leaving a half-delivered project.
	if err := m.syncProjectSecretDelivery(ctx, bindings); err != nil {
		return err
	}
	return m.configureGitHubWorkspace(ctx, bindings)
}

// syncProjectSecretDelivery applies the approved project secrets to the guest
// — guest variables through the secret proxy, and managed dotenv files — and
// records what was applied in the host-local inventory.
//
// It runs on every start, including the direct Start that `restart` uses, so
// the inventory is never stale on the path a revocation tells the user to
// take. Recording both halves together is what makes a later removal possible:
// the runtime's secret modification is a patch, so a binding that is no longer
// approved is only unregistered when its guest variable is named explicitly.
func (m *MicrosandboxRuntime) syncProjectSecretDelivery(ctx context.Context, bindings []resolvedBinding) error {
	store, err := m.projectSecretInventoryStore()
	if err != nil {
		// An empty workspace root means this runtime has no project scope at
		// all (the legacy singleton, tests): the built-in path is unaffected.
		// A configured root that cannot be resolved is a different matter —
		// returning nothing there would make the empty set authoritative and
		// unregister live bindings — so it is an error.
		if m.cfg.WorkspaceDir == "" && len(m.projectSecretDeliveriesOf(bindings)) == 0 {
			return nil
		}
		return err
	}
	applied, err := ReadProjectSecretApplied(DefaultFS, m.stateDirOrDefault(), store.Namespace())
	if err != nil {
		return err
	}
	record, err := m.projectSecretDeliveries(ctx)
	if err != nil {
		return err
	}
	// A Start path already resolved this set in resolveProjectSecretBindings.
	// Reuse and clear it so guest-readable delivery cannot fetch a second
	// remote bundle revision after the sandbox has already started.
	var reusedValues *resolvedSecretSet
	if m.currentProjectSecretValues != nil {
		reusedValues = m.currentProjectSecretValues
		m.currentProjectSecretValues = nil
	}
	deliveries, err := m.projectSecretFileDeliveriesWithValues(ctx, store, record.deliveries, reusedValues)
	if err != nil {
		return err
	}
	desiredEnvs := projectBindingGuestEnvs(bindings)
	if len(deliveries) == 0 && len(applied.Envs) == 0 && len(applied.Files) == 0 {
		return nil
	}
	// The file set is published first: if it fails, the inventory still
	// describes what the guest holds, so the next run retries the removal or
	// the write instead of forgetting it.
	managed, err := m.syncGuestSecretFiles(ctx, deliveries, applied.Files)
	if err != nil {
		return err
	}
	if err := WriteProjectSecretApplied(DefaultFS, m.stateDirOrDefault(), store.Namespace(), ProjectSecretApplied{Envs: desiredEnvs, Files: managed}); err != nil {
		// The record is what makes a later revocation able to find the file.
		// Without it the guest holds a plaintext value that no later run
		// knows about, so remove what was just written and report: the next
		// run re-delivers from the approvals, which are the durable record.
		_, _ = m.syncGuestSecretFiles(ctx, nil, managed)
		return fmt.Errorf("enregistrement de l'inventaire des secrets de projet appliqués : %w", err)
	}
	if len(managed) > 0 {
		m.say("Publication de %s de secrets de projet gérés dans le workspace de la sandbox.", pluralFrench(len(managed), "fichier", "fichiers"))
	}
	return nil
}

// projectSecretFileDeliveries renders the approved bindings into the set the
// guest receives as files. A guest-readable value is resolved here, at the
// last moment before the SDK call that writes it; a proxy-protected one keeps
// its marker, because the placeholder is all the guest may hold.
func (m *MicrosandboxRuntime) projectSecretFileDeliveries(ctx context.Context, store *ProjectSecretStore, approved []ProjectSecretDelivery) ([]ProjectSecretDelivery, error) {
	return m.projectSecretFileDeliveriesWithValues(ctx, store, approved, nil)
}

// projectSecretFileDeliveriesWithValues renders approved bindings into the set
// the guest receives as files. A Start call passes the value set it already
// resolved; a direct call resolves one lazily and only when a guest-readable
// delivery actually needs a value. Proxy-only deliveries never read values.
func (m *MicrosandboxRuntime) projectSecretFileDeliveriesWithValues(ctx context.Context, store *ProjectSecretStore, approved []ProjectSecretDelivery, reused *resolvedSecretSet) ([]ProjectSecretDelivery, error) {
	needValues := false
	for _, d := range approved {
		if d.GuestReadable() {
			needValues = true
			break
		}
	}
	values := resolvedSecretSet{values: map[ProjectSecretIdentity]ProjectSecretValue{}}
	switch {
	case reused != nil:
		values = *reused
	case needValues:
		resolved, err := m.resolveProjectSecretValueSet(ctx, store, approved)
		if err != nil {
			return nil, err
		}
		values = resolved
	}
	out := make([]ProjectSecretDelivery, 0, len(approved))
	guestReadable := 0
	for _, d := range approved {
		if d.GuestReadable() {
			resolved, err := values.get(ProjectSecretIdentity{Profile: d.Profile, Component: d.Component, Name: d.Name})
			if err != nil {
				return nil, fmt.Errorf("impossible de lire le secret de projet lisible par la sandbox %s (%s) : %w", d.Name, d.Component, err)
			}
			value := resolved.Value
			d.Value = &value
			guestReadable++
		}
		out = append(out, d)
	}
	if guestReadable > 0 {
		// The warning is the point of the separate approval: it is repeated at
		// every start because the exposure lasts as long as the sandbox does.
		m.warn(fmt.Sprintf("%d secret(s) lisible(s) par l'agent et conservé(s) dans les snapshots ; détail : codebox secrets bindings list", guestReadable), "Avertissement : %d secret(s) de projet sont transmis en clair à l'intérieur de %s. "+
			"Tout ce qui s'exécute dans cette sandbox, y compris l'agent, peut les lire ; ils restent lisibles tant que la sandbox les conserve, "+
			"et un instantané pris maintenant les capture. Lancez 'codebox secrets bindings list' pour les examiner.",
			guestReadable, m.InstanceName())
	}
	return out, nil
}

// projectSecretDeliveriesOf renders the project-scoped bindings of a resolved
// set as deliveries, carrying the marker the proxy already exposes.
func (m *MicrosandboxRuntime) projectSecretDeliveriesOf(bindings []resolvedBinding) []ProjectSecretDelivery {
	var deliveries []ProjectSecretDelivery
	for _, b := range bindings {
		if b.Project == nil {
			continue
		}
		deliveries = append(deliveries, ProjectSecretDelivery{
			ProjectSecretBinding: ProjectSecretBinding{
				Profile: b.Project.Profile, Component: b.Project.Component, Name: b.Project.Name,
				GuestEnv: b.GuestEnv, Destinations: append([]string(nil), b.AllowHosts...),
			},
			Reference: b.Project.Reference,
			Marker:    b.Placeholder,
		})
	}
	return deliveries
}

func (m *MicrosandboxRuntime) startInstance(ctx context.Context, bindings []resolvedBinding) error {
	return m.startInstanceWithBackendPreflight(ctx, bindings, nil)
}

func (m *MicrosandboxRuntime) startInstanceWithBackendPreflight(ctx context.Context, bindings []resolvedBinding, beforeBackendLaunch func() error) error {
	if beforeBackendLaunch == nil {
		beforeBackendLaunch = func() error { return m.installProjectSkills(ctx) }
	}
	if err := os.MkdirAll(m.cfg.WorkspaceDir, 0o755); err != nil {
		return err
	}
	// No workspace gate: with the sealed model (P22) the host checkout is not
	// mounted, so a secret in it is not reachable from the guest. The scan's
	// detection logic now runs at the transfer boundary
	// (ResolveTransferSet), where refusing a file actually protects
	// something. What remains here is hygiene advice, never a block.
	m.noteWorkspaceHygiene(ctx)
	if err := m.Client.EnsureInstalled(ctx); err != nil {
		return err
	}

	sandbox, exists, err := m.Client.Lookup(ctx, m.InstanceName())
	if err != nil {
		return err
	}
	// Shared-secret approvals are a create-time gate at the common creation
	// boundary. Reconcile, Restart and Recreate all pass through here before
	// creating; an existing instance is allowed through so revoked bindings
	// can be unregistered first.
	if !exists && m.ProjectSecretApprovalGate != nil {
		if err := m.ProjectSecretApprovalGate(); err != nil {
			return err
		}
	}
	if exists {
		// A sandbox whose /workspace is not guest-owned was created by a
		// pre-P22 version: it exposes the checkout to the guest, which the
		// sealed model forbids. Such an instance is never adopted in place.
		if err := m.requireSealedWorkspace(ctx); err != nil {
			return err
		}
		// The mode-specific start script is persisted at creation and the SDK
		// cannot rewrite it, so switching isolation on an existing sandbox
		// would boot the wrong process (a full-mode sandbox would start
		// `opencode serve`; a backend-mode one would only sleep). Fail with
		// guidance instead of booting into the wrong mode.
		if err := m.rejectIsolationMismatch(ctx, sandbox); err != nil {
			return err
		}
		// Port mappings are fixed in the persisted sandbox config. A full-mode
		// instance created by an older build may still expose the unused
		// OpenCode server port; do not silently adopt it after an upgrade.
		if err := m.rejectFullServerPortForwarding(ctx); err != nil {
			return err
		}
		// A sandbox created by an earlier version may still persist the real
		// provider API key in its guest environment. Refuse to boot it: the key
		// would stay readable inside the guest.
		if err := m.rejectLegacyRawKey(ctx); err != nil {
			return err
		}
	}

	if exists && sandbox.Status == "running" {
		if m.cfg.Isolation == IsolationFull {
			// "Running" only means the VM is up: a previous creation may have
			// timed out waiting for the toolchain while the background
			// installer kept going. Gate on the readiness marker here too,
			// or a retry would attach the TUI to an unprepared guest.
			if err := m.waitForToolchain(ctx); err != nil {
				return err
			}
			m.say("%s est en cours d'exécution (isolation complète ; le TUI s'exécute dans la microVM).", m.InstanceName())
			return nil
		}
		if m.backendHealthy(ctx) {
			m.say("%s est en cours d'exécution avec un backend OpenCode sain.", m.InstanceName())
			return nil
		}
		m.announceExistingStart(ctx)
		if err := beforeBackendLaunch(); err != nil {
			return err
		}
		m.say("%s est en cours d'exécution mais le backend OpenCode ne répond pas ; redémarrage dans la microVM...", m.InstanceName())
		return m.launchBackend(ctx)
	}

	if exists {
		m.say("Démarrage de %s...", m.InstanceName())
		// Both isolation modes use the same secret-proxy configuration: the
		// guest environment carries the placeholder, never the real key. The
		// reference re-resolves from this process's environment at boot, so a
		// rotated credential is picked up here without any value being
		// persisted.
		// The composed OPENCODE_CONFIG_CONTENT (managed model selection over
		// the base asset) rides the same modification, so a model change is
		// effective on the next boot of a stopped sandbox.
		if err := m.Client.ModifyNextStart(ctx, m.InstanceName(), m.nextStartEnv(), bindingsMetadata(bindings), m.appliedRefreshBindings()); err != nil {
			return err
		}
		if err := m.Client.Start(ctx, m.InstanceName()); err != nil {
			return err
		}
		if m.cfg.Isolation == IsolationFull {
			// Booting a stopped VM does not re-run the entrypoint: classify
			// whether preparation already finished before relaunching the
			// (idempotent) start script and gating on readiness.
			m.announceExistingStart(ctx)
			if err := m.launchBackend(ctx); err != nil {
				return err
			}
			if err := m.waitForToolchain(ctx); err != nil {
				return err
			}
			m.say("%s démarrée (isolation complète ; le TUI s'exécute dans la microVM).", m.InstanceName())
			return nil
		}
		// Booting a stopped VM does not re-run the container entrypoint, so the
		// backend has to be launched explicitly. Reconcile managed skills first
		// so an orphaned skill can never be served by the restarted backend.
		m.announceExistingStart(ctx)
		if err := beforeBackendLaunch(); err != nil {
			return err
		}
		m.say("Lancement de %s dans %s...", m.cfg.EffectiveHarness().DisplayName(), m.InstanceName())
		return m.launchBackend(ctx)
	}

	// Creating the sandbox is the first start: the guest has no toolchain yet
	// and the installer has to run before anything can be said about readiness.
	m.Launch.AnnounceFirstStart()
	m.say("Création de la microVM %s...", m.InstanceName())
	m.say("Le premier démarrage installe la chaîne d'outils dans la microVM (build-base, node, python) ; cela peut prendre plusieurs minutes.")
	if err := m.Client.Create(ctx, m.sandboxSpec(bindings)); err != nil {
		return err
	}
	// The SDK create surface only accepts inline values, so each binding was
	// registered with an inert sentinel (msbSecretBootstrapValue). Rotate
	// every binding to its host env reference now, before the start script
	// runs: the raw value must never be what the persisted config holds. A
	// failed rotation removes the incomplete sandbox rather than leaving a
	// sentinel-bound or value-bound instance behind.
	if len(bindings) > 0 {
		if err := m.Client.RotateSecretsLive(ctx, m.InstanceName(), bindingsMetadata(bindings)); err != nil {
			_ = m.Client.Remove(ctx, m.InstanceName())
			return fmt.Errorf("la rotation des identifiants de %s vers le proxy de secrets a échoué (%w) ; la sandbox incomplète a été supprimée, relancez le démarrage", m.InstanceName(), err)
		}
	}
	// `msb create` boots an idle VM: the Go SDK has no equivalent of the Rust
	// SDK's transient LaunchIntent::Background, so the persisted start script
	// (which installs the toolchain and then execs `opencode serve`, or keeps
	// the VM alive in full mode) is never run by creation itself. Launch it
	// explicitly, the same way a restarted VM would.
	m.say("Lancement du script de démarrage dans %s...", m.InstanceName())
	if err := m.launchBackend(ctx); err != nil {
		return err
	}
	if m.cfg.Isolation == IsolationFull {
		// Full mode has no health endpoint and attach runs the TUI
		// immediately after Start returns, so creation must not report
		// success while the guest is still preparing — or after the start
		// script died, in which case the marker never appears.
		return m.waitForToolchain(ctx)
	}
	return nil
}

// waitForToolchain blocks until the guest prep script signals completion by
// writing its marker. Log activity resets the configured inactivity limit,
// while a separate hard cap bounds the total wait. A guest where nothing is
// preparing is relaunched rather than polled: an idle VM left by the pre-#61
// creation path, or a start script whose launch retries were exhausted, would
// otherwise wait out the whole timeout on every attempt and only be recoverable
// by destructive recreation.
func (m *MicrosandboxRuntime) waitForToolchain(ctx context.Context) error {
	inactivity := m.cfg.StartTimeout
	if inactivity <= 0 {
		inactivity = DefaultStartTimeout
	}
	hardCap := m.toolchainHardCap
	if hardCap <= 0 {
		hardCap = msbToolchainHardCap
	}
	delay := m.toolchainPollDelay
	if delay <= 0 {
		delay = msbLaunchRetryDelay
	}
	clock := m.toolchainClock
	if clock == nil {
		clock = wallToolchainClock{}
	}
	logPath := msbGuestLogFor(m.cfg.EffectiveHarness())

	started := clock.Now()
	hardDeadline := started.Add(hardCap)
	lastProgress := started
	lastActivity := ""
	waitCtx, cancel := context.WithTimeout(ctx, hardCap)
	defer cancel()

	inactivityError := func() error {
		return fmt.Errorf("la chaîne d'outils de la sandbox est sans nouvelle activité depuis %s ; "+
			"l'installation peut continuer en arrière-plan ; relancez 'codebox' pour reprendre l'attente sans recréer la sandbox ; "+
			"lancez 'codebox logs --runtime microsandbox' ou vérifiez %s dans la sandbox : %w",
			inactivity, logPath, context.DeadlineExceeded)
	}
	hardCapError := func(cause error) error {
		return fmt.Errorf("la chaîne d'outils de la sandbox n'a pas été prête dans le délai maximal de %s ; "+
			"l'installation peut continuer en arrière-plan ; relancez 'codebox' pour reprendre l'attente sans recréer la sandbox ; "+
			"lancez 'codebox logs --runtime microsandbox' ou vérifiez %s dans la sandbox : %w",
			hardCap, logPath, cause)
	}
	withRemainingTime := func() (context.Context, context.CancelFunc) {
		now := clock.Now()
		remaining := inactivity - now.Sub(lastProgress)
		if hardRemaining := hardDeadline.Sub(now); hardRemaining < remaining {
			remaining = hardRemaining
		}
		return context.WithTimeout(waitCtx, remaining)
	}

	relaunches := 0
	for first := true; ; first = false {
		now := clock.Now()
		if !now.Before(hardDeadline) {
			return hardCapError(context.DeadlineExceeded)
		}
		if now.Sub(lastProgress) >= inactivity {
			return inactivityError()
		}

		probeCtx, probeCancel := withRemainingTime()
		code, activity, err := m.Client.Exec(probeCtx, m.InstanceName(), msbGuestPrepareProbeFor(m.cfg.EffectiveHarness()))
		probeCancel()
		if err == nil {
			switch {
			case code == msbPrepareReady:
				return nil
			case code == msbPrepareProgress:
				// The process scan proves that the installer is alive; a changed
				// log fingerprint proves that it is still making progress.
				if !m.Launch.IsFirstStart() {
					m.Launch.AnnounceFirstStart()
				}
				activity = strings.TrimSpace(activity)
				if activity != "" && activity != lastActivity {
					lastActivity = activity
					lastProgress = clock.Now()
				}
			case code == msbPrepareIdle && relaunches < msbToolchainRelaunchLimit:
				if !m.Launch.IsFirstStart() {
					m.Launch.AnnounceFirstStart()
				}
				relaunches++
				m.say("Rien ne prépare la sandbox dans %s ; lancement du script de démarrage...", m.InstanceName())
				// Relaunching the idempotent installer is itself new activity;
				// its log may also have been truncated by the redirection.
				// Bound the launch by the fresh inactivity interval too.
				lastActivity = ""
				lastProgress = clock.Now()
				launchCtx, launchCancel := withRemainingTime()
				err := m.launchBackend(launchCtx)
				launchCancel()
				if err != nil {
					return err
				}
			}
		}
		if first {
			// Quiet in the common case (sandbox already prepared); the wait
			// message only makes sense when there is something to wait for.
			m.say("En attente de la fin de l'installation de la chaîne d'outils dans la sandbox...")
		}

		now = clock.Now()
		wait := delay
		if remaining := inactivity - now.Sub(lastProgress); remaining < wait {
			wait = remaining
		}
		if remaining := hardDeadline.Sub(now); remaining < wait {
			wait = remaining
		}
		if wait <= 0 {
			continue
		}
		select {
		case <-clock.After(wait):
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return fmt.Errorf("l'attente de la préparation de la sandbox a été interrompue ; l'installation peut continuer en arrière-plan ; relancez 'codebox' pour reprendre sans recréer la sandbox : %w", ctx.Err())
			}
			return hardCapError(waitCtx.Err())
		}
	}
}

// msbGuestPrepareProbe is the preparation probe for the OpenCode harness, the
// default. A Pi guest is probed for Pi instead: the two harnesses have
// different prep scripts and different binaries to wait for.
var msbGuestPrepareProbe = msbGuestPrepareProbeFor(HarnessOpenCode)

// msbGuestPrepareProbeFor reports the guest's preparation state through its
// exit code (Exec surfaces stderr only): ready, preparing, or idle with
// nothing running. While preparing, stderr carries an opaque fingerprint of
// the prep log's size and modification time; the host uses a change in that
// fingerprint as progress. The process scan reads /proc rather than using
// pgrep, which guest-prep only installs partway through — during a first
// install pgrep is absent exactly when "is something preparing?" matters.
// The probe skips its own PID: its command line necessarily contains the
// entrypoint path it greps for.
//
// Readiness means the guest provides the harness's own CLI at the pinned
// version: the prep script installs a different toolchain for Pi than for
// OpenCode, so "the toolchain is ready" is not a harness-independent fact.
//
// The browser-profile clause is OpenCode-only for the same reason: only the
// OpenCode prep installs the browser MCPs and writes their marker, so requiring
// that marker from a Pi guest would wait for something no Pi preparation ever
// produces.
//
// Pi's readiness additionally requires its configuration marker. Pi always has
// a managed configuration and the prep writes it after the binary, so probing
// only the binary would report a cold guest ready before the configuration
// exists, and a restarted guest ready on the previous configuration while the
// prep rewrites it. The marker carries the fingerprint of what was written, so
// the comparison is against the configuration this launch is sending.
func msbGuestPrepareProbeFor(harness Harness) string {
	fingerprintEnv := msbBrowserMCPFingerprintEnv
	toolchain := "[ \"$(opencode --version 2>/dev/null)\" = \"opencode v" + OpenCodeVersion + "\" ]"
	profile := "if [ -z \"$fingerprint\" ] || [ \"$(cat " + msbBrowserMCPMarker + " 2>/dev/null)\" = \"$fingerprint\" ]; then exit " + strconv.Itoa(msbPrepareReady) + "; fi; fi; "
	if harness == HarnessPi {
		fingerprintEnv = PiConfigFingerprintEnv
		toolchain = "[ \"$(pi --version 2>&1)\" = \"" + PiVersion + "\" ]"
		profile = "if [ -f " + msbPiConfigMarker + " ] && [ \"$(cat " + msbPiConfigMarker + " 2>/dev/null)\" = \"$fingerprint\" ]; then exit " + strconv.Itoa(msbPrepareReady) + "; fi; fi; "
	}
	logPath := msbGuestLogFor(harness)
	activityProbe := "activity=$(stat -c '%s:%Y' " + logPath + " 2>/dev/null || printf 'missing'); "
	if harness == HarnessPi {
		// Pi guests created before the harness-specific log path still write
		// opencode.log. Include both fingerprints until that preparation finishes.
		activityProbe = "activity=$(for candidate in " + msbPiGuestLog + " " + msbGuestLog + "; do " +
			"[ ! -f \"$candidate\" ] || stat -c '%n:%s:%Y' \"$candidate\" 2>/dev/null; done); "
	}
	return "fingerprint=\"${" + fingerprintEnv + ":-}\"; " +
		"if [ -f " + msbToolchainMarker + " ] && " + toolchain + "; then " +
		profile +
		activityProbe +
		"self=$$; " +
		"for p in /proc/[0-9]*/cmdline; do " +
		"[ \"$p\" = \"/proc/$self/cmdline\" ] && continue; " +
		"tr '\\0' ' ' < \"$p\" 2>/dev/null | grep -q '" + msbGuestEntrypoint + "' && { printf '%s\\n' \"$activity\" >&2; exit " + strconv.Itoa(msbPrepareProgress) + "; }; " +
		"done; exit " + strconv.Itoa(msbPrepareIdle)
}

// sandboxSpec builds the full sandbox configuration from the config, the
// resolved bindings, and the embedded OpenCode config and start script. The
// secret proxy is configured identically for both isolation modes: where the
// TUI happens to run must not change whether credentials are protected. The
// spec carries binding metadata only — values transit exclusively through
// withHostSecrets.
// msbApplicableMCPs is the connector selection that actually applies to this
// guest. Pi applies curated remote servers through its native mcp.json; its
// existing OpenCode-only browser exclusion stays unchanged. Keeping the image,
// guest profile, prep script, environment and readiness probe on this one
// decision prevents a Pi guest from waiting for a browser profile it never installs.
func (m *MicrosandboxRuntime) msbApplicableMCPs() []string {
	if m.cfg.EffectiveHarness() == HarnessPi {
		var remote []string
		for _, id := range m.OpenCodeOverlay.MCPConnectors {
			if _, ok := mcpCatalogue[id]; ok {
				remote = append(remote, id)
			}
		}
		return remote
	}
	return m.OpenCodeOverlay.MCPConnectors
}

func (m *MicrosandboxRuntime) sandboxSpec(bindings []resolvedBinding) msbSandboxSpec {
	mcpIDs := m.msbApplicableMCPs()
	harness := m.cfg.EffectiveHarness()
	image := msbImageForConfig(m.cfg, mcpIDs)
	bindingMeta := bindingsMetadata(bindings)
	localPorts := localModelPortsFor(m.cfg.Providers)
	return msbSandboxSpec{
		Name:                m.InstanceName(),
		Image:               image,
		Isolation:           m.cfg.Isolation,
		Env:                 m.sandboxEnv(),
		SealedWorkspace:     true,
		CPUs:                m.cfg.CPUs,
		MemoryMB:            m.cfg.MemoryMB,
		Ports:               append([]PortMapping(nil), m.cfg.Ports...),
		PortsConfigured:     m.cfg.PortsConfigured,
		LocalModelPort:      localModelPortFor(m.cfg.Providers),
		LocalModelPorts:     localPorts,
		DNSNameservers:      append([]string(nil), m.cfg.DNSNameservers...),
		NetworkMode:         m.cfg.NetworkMode.Effective(),
		AllowedDestinations: msbStrictAllowedDestinations(image, m.cfg.Providers, bindingMeta, mcpIDs),
		Bindings:            bindingMeta,
		StartScript:         msbStartScriptFor(m.cfg.Isolation, mcpIDs, harness),
	}
}

func localModelPortFor(providers []InferenceProvider) int {
	for _, p := range providers {
		if p.Kind == ProviderLocal && p.LocalPort > 0 {
			return p.LocalPort
		}
	}
	return 0
}

func localModelPortsFor(providers []InferenceProvider) []int {
	var raw []int
	for _, p := range providers {
		if p.Kind == ProviderLocal && p.LocalPort > 0 && p.LocalPort <= 65535 {
			raw = append(raw, p.LocalPort)
		}
	}
	return effectiveLocalModelPorts(0, raw)
}

func effectiveLocalModelPorts(single int, list []int) []int {
	seen := make(map[int]bool, len(list)+1)
	var out []int
	add := func(port int) {
		if port < 1 || port > 65535 || seen[port] {
			return
		}
		seen[port] = true
		out = append(out, port)
	}
	add(single)
	for _, p := range list {
		add(p)
	}
	sort.Ints(out)
	return out
}

// nextStartEnv builds the guest env persisted for the next boot of an
// existing stopped sandbox. Real provider API keys are deliberately absent:
// they travel as proxy secrets passed to ModifyNextStart, and the guest
// reads the placeholder Microsandbox exposes under the same variable name.
// ModifyNextStart merges, so only the fields that change need refreshing
// here: the server credentials, and the composed OpenCode config (a managed
// model selection is effective at the next boot).
func (m *MicrosandboxRuntime) effectiveOpenCodeOverlay() ManagedOverlay {
	o := m.OpenCodeOverlay
	o.AllowWebTools = m.cfg.NetworkMode.Effective().AllowsWebTools()
	return o
}

func (m *MicrosandboxRuntime) nextStartEnv() map[string]string {
	content, err := ComposeConfigContent(m.effectiveOpenCodeOverlay())
	if err != nil {
		content = opencodeConfigContent
	}
	name, email := guestGitIdentity(hostGitIdentity())
	env := map[string]string{
		"CODEBOX_OPENCODE_VERSION": OpenCodeVersion,
		OpenCodeDisableUpdateEnv:   "1",
		"OPENCODE_PASSWORD":        m.cfg.Password,
		"OPENCODE_SERVER_PASSWORD": m.cfg.Password,
		"OPENCODE_SERVER_USERNAME": m.cfg.Username,
		"OPENCODE_CONFIG_CONTENT":  content,
		msbGitNameEnv:              name,
		msbGitEmailEnv:             email,
	}
	for key, value := range piSandboxEnv(m.cfg.EffectiveHarness(), m.OpenCodeOverlay) {
		env[key] = value
	}
	for key, value := range browserGuestEnv(m.msbApplicableMCPs()) {
		env[key] = value
	}
	return env
}

// sandboxEnv builds the guest environment for the sandbox. As with
// nextStartEnv, provider API keys are provided by the secret proxy rather than
// the environment.
func (m *MicrosandboxRuntime) sandboxEnv() map[string]string {
	content, err := ComposeConfigContent(m.effectiveOpenCodeOverlay())
	if err != nil {
		// The embedded asset parses at init (mustAsset panics otherwise);
		// a failure here means the overlay itself was malformed, which the
		// composed document cannot represent. Fall back to the base asset
		// rather than losing the provider block entirely.
		content = opencodeConfigContent
	}
	// The commit identity for guest work (P11 settings, documented defaults
	// otherwise). It is configuration, not a secret.
	name, email := guestGitIdentity(hostGitIdentity())
	env := map[string]string{
		"CODEBOX_OPENCODE_VERSION": OpenCodeVersion,
		OpenCodeDisableUpdateEnv:   "1",
		"OPENCODE_PASSWORD":        m.cfg.Password,
		"OPENCODE_SERVER_PASSWORD": m.cfg.Password,
		"OPENCODE_SERVER_USERNAME": m.cfg.Username,
		"OPENCODE_CONFIG_CONTENT":  content,
		msbGitNameEnv:              name,
		msbGitEmailEnv:             email,
	}
	for key, value := range piSandboxEnv(m.cfg.EffectiveHarness(), m.OpenCodeOverlay) {
		env[key] = value
	}
	for key, value := range browserGuestEnv(m.msbApplicableMCPs()) {
		env[key] = value
	}
	return env
}

// piManagedConfigError reports why the managed Pi configuration cannot be
// composed, or nil when it can and for every other harness. A Pi guest is
// prepared from that configuration once, and the launch then asks the guest
// for the selected model, so a project whose provider block cannot be composed
// must fail before the guest is touched.
func (m *MicrosandboxRuntime) piManagedConfigError() error {
	if m.cfg.EffectiveHarness() != HarnessPi {
		return nil
	}
	if _, err := ComposePiModelsConfig(m.OpenCodeOverlay); err != nil {
		return fmt.Errorf("impossible de composer la configuration de provider Pi gérée : %w", err)
	}
	if _, err := ComposePiSettingsConfig(); err != nil {
		return fmt.Errorf("impossible de composer les paramètres Pi gérés : %w", err)
	}
	if _, err := ComposePiMCPConfig(m.OpenCodeOverlay.MCPConnectors); err != nil {
		return fmt.Errorf("impossible de composer la configuration MCP de Pi : %w", err)
	}
	return nil
}

// piSandboxEnv returns the Pi-specific guest environment: the pinned release
// and the managed configuration. It is empty for another harness, so the
// OpenCode guest environment is unchanged.
//
// A composition failure omits the configuration variables, and that omission
// is only a backstop for a guest that never had them: ModifyNextStart merges,
// so a guest already holding them keeps preparing itself against a
// configuration this project no longer selects. The paths that boot, refresh
// or attach to a Pi guest therefore refuse the operation through
// piManagedConfigError before the environment is applied, and the prep
// script's refusal to announce readiness without the variables covers only the
// guest that has none.
func piSandboxEnv(harness Harness, overlay ManagedOverlay) map[string]string {
	if harness != HarnessPi {
		return nil
	}
	env := map[string]string{
		PiVersionEnv:          PiVersion,
		PiSkipVersionCheckEnv: "1",
	}
	models, err := ComposePiModelsConfig(overlay)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Avertissement : impossible de composer la configuration de provider Pi : %v\n", err)
		return env
	}
	settings, err := ComposePiSettingsConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Avertissement : impossible de composer les paramètres Pi : %v\n", err)
		return env
	}
	env[PiModelsEnv] = models
	env[PiSettingsEnv] = settings
	mcp, err := ComposePiMCPConfig(overlay.MCPConnectors)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Avertissement : impossible de composer la configuration MCP de Pi : %v\n", err)
		return env
	}
	env[PiMCPEnv] = mcp
	env[PiConfigFingerprintEnv] = PiConfigFingerprint(models, settings, mcp)
	return env
}

// piConfigFingerprint is the digest of the composed Pi configuration for an
// effective harness, or "" when there is none. The guest is prepared from that
// configuration once, out of the sandbox environment, and the launch then
// passes the selected model on the command line. Carrying the digest in the
// desired state is what makes a guest still running the previous catalogue
// restart before it is asked for a model it does not have.
//
// This recomposes the documents rather than reading the environment builder's
// value, the same way the desired state recomputes the image and the guest
// profile: a read-only reconcile must not print a warning about a
// configuration it is not applying. A composition failure reports "" here,
// and the apply refuses the operation through piManagedConfigError instead of
// relying on omitted variables to invalidate an existing guest. The agreement
// between this value and the one the
// guest is prepared with is pinned by
// TestDesiredStateCarriesTheComposedPiConfiguration.
func piConfigFingerprint(harness Harness, overlay ManagedOverlay) string {
	if harness != HarnessPi {
		return ""
	}
	models, err := ComposePiModelsConfig(overlay)
	if err != nil {
		return ""
	}
	settings, err := ComposePiSettingsConfig()
	if err != nil {
		return ""
	}
	mcp, err := ComposePiMCPConfig(overlay.MCPConnectors)
	if err != nil {
		return ""
	}
	return PiConfigFingerprint(models, settings, mcp)
}

// msbGitNameEnv and msbGitEmailEnv carry the guest commit identity into the
// sandbox environment, where the prep script reads them.
const (
	msbGitNameEnv  = "CODEBOX_GIT_NAME"
	msbGitEmailEnv = "CODEBOX_GIT_EMAIL"
)

// rejectLegacyRawKey refuses to boot a sandbox that persists a plaintext
// provider API key in its guest environment. Versions before proxy secret
// injection wrote the real API key there in isolation full. The SDK cannot edit a
// persisted secret value, and booting such a sandbox would keep serving the
// plaintext key to the guest, so the only safe recovery is to recreate it.
//
// The inspection fails closed. Scrub-on-next-start (EnvRemove in
// msbNextStartOptions) only runs on the stopped path, and even there it cannot
// repair a guest that is already up: a running sandbox is returned early by
// Start and never reconfigured. So when the guest environment cannot be read
// there is no way to tell a protected sandbox from a leaking one, and treating
// the unreadable case as safe would let exactly the case this guard exists for
// slip through.
func (m *MicrosandboxRuntime) rejectLegacyRawKey(ctx context.Context) error {
	env, err := m.Client.Env(ctx, m.InstanceName())
	if err != nil {
		return fmt.Errorf("impossible de lire l'environnement de la sandbox %s pour vérifier s'il contient un %s en clair ; "+
			"refus de démarrer une sandbox dont les identifiants ne peuvent pas être vérifiés. "+
			"Lancez 'codebox restart --runtime microsandbox' pour la recréer avec la clé derrière le proxy de secrets : %w",
			m.InstanceName(), msbAPISecretEnv, err)
	}
	// Check both the current variable name and the pre-rename legacy variable
	// name so sandboxes created before proxy injection or before the rename
	// cannot retain a guest-readable plaintext API key.
	for _, marker := range []struct {
		name        string
		placeholder string
	}{
		{name: msbAPISecretEnv, placeholder: msbAPISecretPlaceholder},
		{name: legacyPreProxyAPIKeyEnv, placeholder: legacyPreProxyAPIKeyPlaceholder},
	} {
		value, ok := env[marker.name]
		if !ok {
			continue
		}
		// Only the exact documented placeholder is the protected configuration
		// and safe to reuse. Anything else is a value the guest can read,
		// including a credential that merely looks like a runtime placeholder.
		if value == marker.placeholder {
			continue
		}
		return fmt.Errorf("%s a été créée avant l'injection des secrets par proxy et stocke un %s en clair dans l'environnement de la sandbox ; "+
			"la valeur ne peut pas être remplacée sur place. "+
			"Lancez 'codebox restart --runtime microsandbox' pour recréer la sandbox avec la clé derrière le proxy de secrets : %w",
			m.InstanceName(), marker.name, errLegacyRawKeySandbox)
	}
	return nil
}

// warnUnprotectedRuntime tells the user that a runtime without a secret proxy
// hands the real credential to the guest. Switching to isolation backend does
// not avoid this: agent-vm exposes the key in backend mode too, so the
// warning is about the runtime, not the isolation level.
func warnUnprotectedRuntime(runtimeName string) {
	fmt.Fprintf(os.Stderr, "Avertissement : %s n'a pas d'injection de secrets ; les vrais identifiants d'inférence sont donc lisibles dans la sandbox "+
		"(isolation backend comme complète). Tout processus dans la sandbox, y compris l'agent lui-même, peut les lire et les exfiltrer. "+
		"Préférez --runtime microsandbox pour du code non fiable et considérez la sandbox comme détenant un identifiant actif.\n", runtimeName)
}

// errLegacyRawKeySandbox marks the refusal to boot a sandbox that stores a
// plaintext credential.
var errLegacyRawKeySandbox = errors.New("legacy sandbox stores a plaintext API key")

// launchBackend runs the container entrypoint inside a live VM. Recreating the
// sandbox runs it automatically; booting an existing one does not. The guest
// agent can lag the VM by a moment after start, hence the bounded retry.
//
// The command backgrounds the entrypoint and then sleeps one second, so a
// launcher that dies immediately (missing toolchain, ENOEXEC on an old
// shebang-less script) surfaces as a nonzero exit here instead of a silent
// success that only the downstream health wait would catch, minutes later.
func (m *MicrosandboxRuntime) launchBackend(ctx context.Context) error {
	delay := m.launchRetryDelay
	if delay == 0 {
		delay = msbLaunchRetryDelay
	}
	var last error
	for attempt := 1; attempt <= msbLaunchAttempts; attempt++ {
		code, stderr, err := m.Client.Exec(ctx, m.InstanceName(), msbRelaunchCommandFor(m.cfg.EffectiveHarness()))
		if err == nil && code == 0 {
			return nil
		}
		if err != nil {
			last = err
		} else {
			last = fmt.Errorf("l'exécution dans la sandbox s'est terminée avec le code %d : %s", code, strings.TrimSpace(stderr))
		}
		if attempt == msbLaunchAttempts {
			break
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("échec du lancement d'OpenCode dans %s : %w", m.InstanceName(), last)
}

// backendHealthy probes the backend that should be listening in the VM.
func (m *MicrosandboxRuntime) backendHealthy(ctx context.Context) bool {
	endpoint, err := m.Endpoint(ctx)
	if err != nil {
		return false
	}
	probe := m.Probe
	if probe == nil {
		probe = func(ctx context.Context, endpoint, username, password string) HealthProbe {
			return ProbeHealth(ctx, nil, endpoint, username, password)
		}
	}
	return probe(ctx, endpoint, m.cfg.Username, m.cfg.Password).Healthy
}

// requireSealedWorkspace proves that the instance's /workspace is guest-owned
// storage before anything reads or writes it. Every operation that touches the
// guest workspace calls this first: with a pre-P22 bind mount, /workspace
// inside the guest IS the host checkout, so a transfer would extract over the
// user's files and `git add -A` would stage and commit them.
//
// The check is positive and fail-closed. Asking "is there a bind mount?" and
// defaulting to safe when the answer is unclear would let an unrecognized
// mount shape through; the question that matters is "is this storage owned by
// the guest?", and anything less than a proven yes is refused.
//
// The reading comes from the persisted sandbox configuration, not from
// codebox's own spec, so a spec the runtime ignored cannot satisfy it.
func (m *MicrosandboxRuntime) requireSealedWorkspace(ctx context.Context) error {
	if _, exists, err := m.Client.Lookup(ctx, m.InstanceName()); err != nil {
		return fmt.Errorf("impossible de rechercher %s pour vérifier l'isolation de son workspace : %w", m.InstanceName(), err)
	} else if !exists {
		return fmt.Errorf("%s n'existe pas encore ; lancez d'abord 'codebox start'", m.InstanceName())
	}
	// A recognized bind source is reported by path: naming it is the clearest
	// way to explain the refusal.
	mounted, err := m.Client.WorkspaceMount(ctx, m.InstanceName())
	if err != nil {
		return fmt.Errorf("impossible de lire la provenance de /workspace de %s ; refus d'utiliser une instance dont l'isolation du workspace ne peut pas être vérifiée. "+
			"Recréez-la avec 'codebox clean --runtime microsandbox' puis 'codebox start --runtime microsandbox' : %w", m.InstanceName(), err)
	}
	if mounted != "" {
		return fmt.Errorf("%s a été créée avec %s monté depuis le poste sur /workspace, ce qui expose la copie du poste à la sandbox. "+
			"Le workspace isolé n'a pas de montage depuis le poste, et une instance existante n'est jamais convertie sur place : "+
			"lancez 'codebox clean --runtime microsandbox' puis 'codebox start --runtime microsandbox' pour la recréer, ou utilisez un runtime alternatif explicite (--runtime agent-vm) pour ce projet",
			m.InstanceName(), mounted)
	}
	// No recognized bind source is not proof either: confirm owned storage.
	owned, err := m.Client.WorkspaceOwned(ctx, m.InstanceName())
	if err != nil {
		return fmt.Errorf("impossible de confirmer que /workspace de %s est un stockage propre à la sandbox ; refus d'utiliser une instance dont l'isolation du workspace ne peut pas être vérifiée. "+
			"Recréez-la avec 'codebox clean --runtime microsandbox' puis 'codebox start --runtime microsandbox' : %w", m.InstanceName(), err)
	}
	if !owned {
		return fmt.Errorf("/workspace de %s n'est pas un stockage propre à la sandbox : la configuration enregistrée indique un workspace que ce runtime ne reconnaît pas comme isolé, "+
			"la copie du poste peut donc être montée dans la sandbox. Le workspace isolé n'a pas de montage depuis le poste, et une instance existante n'est jamais convertie sur place : "+
			"lancez 'codebox clean --runtime microsandbox' puis 'codebox start --runtime microsandbox' pour la recréer", m.InstanceName())
	}
	return nil
}

// rejectFullServerPortForwarding refuses an existing full-mode sandbox whose
// persisted network config still exposes the backend-only OpenCode server
// port. Port maps are creation-time state and cannot be removed in place;
// migration therefore requires the explicit destructive recreate command.
func (m *MicrosandboxRuntime) rejectFullServerPortForwarding(ctx context.Context) error {
	if m.cfg.Isolation != IsolationFull {
		return nil
	}
	forwarded, err := m.Client.ServerPortForwarded(ctx, m.InstanceName())
	if err != nil {
		return &ErrRecreateNeeded{
			Instance: m.InstanceName(),
			Reason:   fmt.Sprintf("impossible de vérifier si la configuration réseau enregistrée transmet toujours le port du serveur OpenCode : %v", err),
		}
	}
	if forwarded {
		return &ErrRecreateNeeded{
			Instance: m.InstanceName(),
			Reason:   fmt.Sprintf("la sandbox en mode complet transmet encore le port %d du serveur OpenCode réservé au backend ; les mappages de ports enregistrés ne peuvent pas être modifiés sur place", DefaultPort),
		}
	}
	return nil
}

// workspaceHygieneCounts reports how many files in the host checkout look like
// secrets. It is a measurement only: it never blocks, because under the sealed
// model the checkout is not mounted and the transfer filter refuses these
// files at the guest boundary. How the number is presented is the caller's
// decision — the plain path prints the detail block, the first-launch
// checklist (issue #172) folds it into a single line.
func workspaceHygieneCounts(ctx context.Context, dir string) (dotenv, secrets int) {
	res, err := ScanWorkspace(ctx, dir)
	if err != nil {
		return 0, 0
	}
	return len(res.DotenvFiles), len(res.GitleaksFindings)
}

// warnWorkspaceHygiene prints host-side advice about secrets sitting in the
// checkout, in full. A block here would be advice pretending to be a security
// boundary, so this is guidance, never a gate.
func warnWorkspaceHygiene(ctx context.Context, dir string) {
	res, err := ScanWorkspace(ctx, dir)
	if err != nil {
		return
	}
	if len(res.DotenvFiles) == 0 && len(res.GitleaksFindings) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "Remarque : %s contient des fichiers qui ressemblent à des secrets dans la copie du poste. Ils ne sont PAS montés dans la sandbox et le filtre de transfert les exclut"+
		" (réintégrez un fichier précis avec 'codebox workspace allow <path>' si la sandbox en a réellement besoin).\n", dir)
	for _, f := range res.DotenvFiles {
		fmt.Fprintf(os.Stderr, "  fichier .env (exclu du transfert) : %s\n", f)
	}
	for _, f := range res.GitleaksFindings {
		fmt.Fprintf(os.Stderr, "  secret trouvé dans la copie (exclu du transfert) : %s\n", f)
	}
}

// noteWorkspaceHygiene is the launch-aware form of the host-checkout advice.
// During a first launch (issue #172) the copy line of the checklist already
// says how many files stayed behind, so the English block would state the same
// fact twice; it is dropped and `codebox doctor` keeps the detail. Anywhere
// else the block prints as before, so scripts, CI and plain starts lose nothing.
func (m *MicrosandboxRuntime) noteWorkspaceHygiene(ctx context.Context) {
	if m.Launch != nil && m.Launch.Terminal {
		return
	}
	warnWorkspaceHygiene(ctx, m.cfg.WorkspaceDir)
}

// rejectIsolationMismatch compares the isolation mode the sandbox was
// created in (inferred from its persisted start script) with the requested
// mode. The script cannot be rewritten in place, so a mismatch is an error:
// booting would run the wrong process for the requested mode.
func (m *MicrosandboxRuntime) rejectIsolationMismatch(ctx context.Context, sandbox msbSandboxInfo) error {
	script, err := m.Client.StartScript(ctx, sandbox.Name)
	if err != nil || script == "" {
		// Undetectable (older runtime, unreadable config): proceed as before
		// rather than blocking every start on a best-effort check.
		return nil
	}
	createdFull := strings.Contains(script, "sleep infinity")
	if createdFull == (m.cfg.Isolation == IsolationFull) {
		if m.cfg.EffectiveHarness() == HarnessPi {
			if !strings.Contains(script, "pi-coding-agent") {
				return fmt.Errorf("%s a un script de démarrage incompatible avec Pi fixé à la création ; Pi nécessite 'codebox recreate --runtime microsandbox'. Exportez d'abord les sessions et modifications de la sandbox : la recréation supprime l'état propre à la sandbox", sandbox.Name)
			}
			return nil
		}
		if !strings.Contains(script, "@opencode/cli@") {
			return fmt.Errorf("%s a un script de démarrage OpenCode historique fixé à la création ; OpenCode v%s nécessite 'codebox recreate --runtime microsandbox'. Exportez d'abord les sessions et modifications de la sandbox : la recréation supprime l'état propre à la sandbox", sandbox.Name, OpenCodeVersion)
		}
		return nil
	}
	createdMode := IsolationBackend
	requestedMode := m.cfg.Isolation
	if createdFull {
		createdMode = IsolationFull
	}
	if requestedMode == "" {
		requestedMode = IsolationBackend
	}
	return fmt.Errorf("%s a été créée en mode d'isolation %s et ne peut pas être basculée sur le mode %s sur place : "+
		"le script de démarrage est fixé à la création de la sandbox. "+
		"Lancez 'codebox recreate --runtime microsandbox' pour la reconstruire en mode %s",
		sandbox.Name, createdMode, requestedMode, requestedMode)
}

func (m *MicrosandboxRuntime) Stop(ctx context.Context) error {
	running, err := m.IsRunning(ctx)
	if err != nil {
		return err
	}
	if !running {
		fmt.Printf("%s n'est pas en cours d'exécution.\n", m.InstanceName())
		return nil
	}
	fmt.Printf("Arrêt de %s...\n", m.InstanceName())
	return m.Client.Stop(ctx, m.InstanceName())
}

// Restart is non-destructive (P07): it stops and starts the existing
// sandbox, preserving disk and guest state. The preflights run first so a
// rejected workspace or a bad config aborts before anything is touched.
// The destructive rebuild is Recreate.
func (m *MicrosandboxRuntime) Restart(ctx context.Context) error {
	if err := m.validateConfig(); err != nil {
		return err
	}
	// Resolve credentials before stopping: a resolution failure must not
	// leave a previously usable sandbox stopped.
	bindings, err := m.resolveBindings(ctx)
	if err != nil {
		return err
	}
	if err := m.validateStoredGitHubOrigin(bindings); err != nil {
		return err
	}
	if err := os.MkdirAll(m.cfg.WorkspaceDir, 0o755); err != nil {
		return err
	}
	m.noteWorkspaceHygiene(ctx)
	// Re-run the credential preflight now that the directory exists. A
	// workspace deleted while its sandbox and project-secret state survived is
	// not "no project scope": recreating the same path yields the same
	// namespace, and the store recorded for it must still resolve. The earlier
	// resolution saw a missing root and skipped that check, so without this
	// Stop would take a usable sandbox down before Start reported the same
	// failure.
	bindings, err = m.resolveBindings(ctx)
	if err != nil {
		return err
	}
	if err := m.validateStoredGitHubOrigin(bindings); err != nil {
		return err
	}
	// Detect recreation-only states before stopping: a creation-fixed
	// isolation or network-policy mismatch cannot be fixed by restart, and
	// stopping first would leave a previously usable sandbox down with a
	// looping error.
	existed, err := m.rejectRecreationOnlyStates(ctx, bindings)
	if err != nil {
		return err
	}
	if !existed {
		// Creating a missing sandbox via `codebox restart` must go through
		// reconciliation so creation-fixed attributes (network mode, allowed
		// destinations, sizing, isolation) are persisted before creation (#552);
		// otherwise a subsequent strict start/restart would treat an open
		// sandbox as untracked and silently keep unrestricted egress.
		return m.Reconcile(ctx)
	}
	if err := m.Stop(ctx); err != nil {
		return err
	}
	return m.Start(ctx)
}

// rejectRecreationOnlyStates inspects an existing sandbox for conditions
// restart cannot fix, and reports whether the sandbox currently exists.
// It is a no-op returning (false, nil) when the sandbox does not exist.
func (m *MicrosandboxRuntime) rejectRecreationOnlyStates(ctx context.Context, bindings []resolvedBinding) (bool, error) {
	sandbox, exists, err := m.Client.Lookup(ctx, m.InstanceName())
	if err != nil || !exists {
		return false, err
	}
	// Workspace provenance is a recreation-only state too: Restart runs Stop
	// before Start's own check, so without this a legacy bind-mounted
	// instance would be stopped and then refused, leaving a previously
	// usable sandbox down.
	if err := m.requireSealedWorkspace(ctx); err != nil {
		return true, err
	}
	// A recorded sizing change is recreation-only as well: Restart boots the
	// existing guest with the sizing it was created with, so proceeding would
	// keep the old allocation while appearing to apply the new one. Isolation
	// is refused on this same path; sizing must not be the one attribute that
	// is silently kept.
	if err := m.rejectResourceSizingChange(); err != nil {
		return true, err
	}
	// Network mode and added egress destinations are also creation-fixed (#552):
	// refuse before Stop so a sandbox created with --network open cannot
	// silently survive a standard `codebox restart` without recreating.
	if err := m.rejectNetworkPolicyChange(ctx, sandbox, bindings); err != nil {
		return true, err
	}
	if err := m.rejectIsolationMismatch(ctx, sandbox); err != nil {
		return true, err
	}
	// Port mappings are also creation-fixed: refuse before Stop so a stale
	// full-mode instance remains available until the user approves recreation.
	if err := m.rejectFullServerPortForwarding(ctx); err != nil {
		return true, err
	}
	if sandbox.Status == "running" {
		if _, _, err := m.preflightProjectSkills(ctx); err != nil {
			return true, err
		}
	}
	return true, nil
}

// Recover boots a stopped, guest-owned sandbox that normal Start refuses
// after a version upgrade, without weakening Start's own guards. An upgraded
// sandbox can trip the creation-fixed refusals (a legacy start script lacking
// the current harness, an isolation/port change the persisted config does not
// carry) that end in ErrRecreateNeeded. Recreation is destructive, so this
// path exists to bring such a sandbox back up long enough to deliver its
// guest changes through 'codebox workspace apply' / 'workspace export'
// first.
//
// It boots the instance with the start script persisted at creation, never
// rewriting it and never applying the current configuration through
// ModifyNextStart. It waits only until a guest shell is reachable, not for
// the OpenCode backend, so the user can run a workspace command before any
// destructive recreate.
func (m *MicrosandboxRuntime) Recover(ctx context.Context) error {
	sandbox, exists, err := m.Client.Lookup(ctx, m.InstanceName())
	if err != nil {
		return fmt.Errorf("impossible de rechercher %s pour la récupérer : %w", m.InstanceName(), err)
	}
	if !exists {
		return fmt.Errorf("%s n'existe pas ; il n'y a rien à récupérer. Lancez 'codebox start --runtime microsandbox' pour la créer", m.InstanceName())
	}
	// The sealed-workspace and legacy-plaintext-key guards stay fail-closed:
	// recovery exists to reach guest changes, never to weaken the boundary
	// between the guest and the host checkout.
	if err := m.requireSealedWorkspace(ctx); err != nil {
		return err
	}
	if err := m.rejectLegacyRawKey(ctx); err != nil {
		return err
	}
	if sandbox.Status != "running" {
		m.say("Démarrage de %s avec son script de démarrage enregistré...", m.InstanceName())
		// Booting a stopped sandbox re-runs its persisted start script, whose
		// env-reference secret registrations resolve from this process's
		// environment at boot. Publish the resolved transport variables for
		// the boot - the same contract as Start - so a credential-backed
		// sandbox can actually be recovered. Unlike Start, no current guest
		// configuration is applied (no ModifyNextStart): recovery exists only
		// to reach the guest's persisted state for workspace delivery.
		bindings, err := m.resolveRecoveryBindings(ctx)
		if err != nil {
			return fmt.Errorf("impossible de résoudre les identifiants pour démarrer %s en récupération : %w", m.InstanceName(), err)
		}
		if err := withHostSecrets(bindings, func() error {
			if err := m.Client.Start(ctx, m.InstanceName()); err != nil {
				return fmt.Errorf("le démarrage de %s en récupération a échoué : %w", m.InstanceName(), err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	m.say("En attente d'un shell utilisable dans la sandbox %s...", m.InstanceName())
	if err := m.waitForGuestShell(ctx); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "État de la sandbox récupéré. Lancez 'codebox workspace apply' ou 'codebox workspace export' pour transmettre les modifications de la sandbox à la copie du poste avant 'codebox recreate --runtime microsandbox' (qui supprime l'état propre à la sandbox).")
	return nil
}

// resolveRecoveryBindings resolves the credentials the recovery boot will
// publish. The persisted secret registrations on the stopped sandbox are the
// authority: the sandbox's start script reads the host transport variables
// that were fixed at creation, and the current provider configuration may now
// select different platforms. When the sandbox persists no env-reference
// secrets (for example an isolated plaintext sandbox with nothing to bind),
// the current configuration is used as before.
func (m *MicrosandboxRuntime) resolveRecoveryBindings(ctx context.Context) ([]resolvedBinding, error) {
	refs, err := m.Client.PersistedSecretRefs(ctx, m.InstanceName())
	if err != nil {
		return nil, fmt.Errorf("impossible d'inspecter les identifiants enregistrés de %s pour la récupérer : %w", m.InstanceName(), err)
	}
	if len(refs) == 0 {
		return m.resolveBindings(ctx)
	}
	bindings, err := m.resolvePersistedBindings(ctx, refs)
	if err != nil {
		return nil, err
	}
	if len(bindings) != 0 {
		return bindings, nil
	}
	// Unreachable while every persisted reference yields a binding, which it now
	// does: a reference that cannot be resolved is satisfied with the inert
	// sentinel rather than dropped, because the runtime resolves it at boot and
	// an absent variable refuses the start. Kept as a guard so a future
	// resolution path that can drop references still cannot boot with nothing
	// published.
	return m.resolveBindings(ctx)
}

// resolvePersistedBindings resolves the bindings whose host transport
// variables the stopped sandbox's secret registrations actually reference,
// mapped back through the binding registry to the platform each was created
// for. Unlike resolveBindings it never consults the current provider
// configuration, so a sandbox created with OpenAI-compatible is recovered with its
// transport variable even when the configuration now selects Mistral. A
// provider binding that cannot resolve is a hard error, matching the start
// path's contract; an optional binding (GitHub, Context7) whose credential is
// gone is skipped with a warning rather than blocking recovery.
func (m *MicrosandboxRuntime) resolvePersistedBindings(ctx context.Context, refs []persistedSecretRef) ([]resolvedBinding, error) {
	read := m.credentialRead
	if read == nil {
		read = readStoredWith
	}
	// A project may persist several env-reference secrets. The value set is
	// lazy: compatibility with the persisted allowlist and placeholder is
	// proven per reference BEFORE any value is read, so a stale or ambiguous
	// registration cannot trigger a credential-store or gateway read. Once a
	// first compatible reference needs a value, resolve the approved set once
	// and share it with every remaining compatible reference.
	// Precompute which approved deliveries are actually referenced by a
	// compatible persisted proxy registration. Recovery must not read values
	// for unrelated approvals (guest-readable files, later approvals, or
	// revoked registrations), because recovery only republishes env-reference
	// registrations and those extra failures would block workspace export.
	// If the sandbox persisted no project-secret ref at all, skip the project
	// metadata entirely: a bad or stale project approval must not block
	// recovery of built-in credentials or workspace export.
	hasProjectRef := false
	for _, ref := range refs {
		if strings.HasPrefix(ref.HostEnv, msbProjectSecretHostEnvPrefix) {
			hasProjectRef = true
			break
		}
	}
	compatibleDeliveries := make([]ProjectSecretDelivery, 0, len(refs))
	if hasProjectRef {
		record, err := m.projectSecretDeliveries(ctx)
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if !strings.HasPrefix(ref.HostEnv, msbProjectSecretHostEnvPrefix) {
				continue
			}
			for i := range record.deliveries {
				d := &record.deliveries[i]
				if d.GuestReadable() || msbProjectSecretHostEnvPrefix+d.GuestEnv != ref.HostEnv {
					continue
				}
				if validatePersistedProjectSecretCompatibility(ref, d) == nil {
					compatibleDeliveries = append(compatibleDeliveries, *d)
				}
				break
			}
		}
	}
	projectValues := resolvedSecretSet{values: map[ProjectSecretIdentity]ProjectSecretValue{}}
	projectValuesResolved := false
	var resolveProjectValues func() (resolvedSecretSet, error)
	resolveProjectValues = func() (resolvedSecretSet, error) {
		if projectValuesResolved {
			return projectValues, nil
		}
		store, err := m.projectSecretStore()
		if err != nil {
			return resolvedSecretSet{}, err
		}
		projectValues, err = m.resolveProjectSecretValueSet(ctx, store, compatibleDeliveries)
		if err != nil {
			return resolvedSecretSet{}, err
		}
		projectValuesResolved = true
		return projectValues, nil
	}
	out := make([]resolvedBinding, 0, len(refs))
	for _, ref := range refs {
		hostEnv := ref.HostEnv
		// A project-secret registration persists the transport variable
		// CODEBOX_HOST_PROJECT_<GuestEnv>. It is not part of the static
		// binding registry: the binding shape is fixed at creation by the
		// approved project-secret metadata, so map it back through that
		// metadata rather than the current provider or binding configuration.
		if strings.HasPrefix(hostEnv, msbProjectSecretHostEnvPrefix) {
			b, ok, err := m.resolvePersistedProjectBinding(ctx, ref, resolveProjectValues)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, b)
			}
			continue
		}
		b, ok := bindingForHostEnv(hostEnv)
		if !ok {
			// Unknown persisted variable: do not guess a credential shape, but
			// do not leave it unset either. The registration is still in the
			// sandbox and the runtime resolves it at boot, so an absent host
			// variable refuses the start. Satisfy it with the inert sentinel:
			// nothing is granted, and recovery can still reach the workspace.
			m.warn("référence de secret persisté inconnue ; valeur inerte publiée pour le démarrage", "Avertissement : %s a enregistré une référence de secret du poste non reconnue %q ; démarrage avec une valeur inerte pour permettre la récupération", m.InstanceName(), hostEnv)
			out = append(out, resolvedBinding{
				msbSecretBinding: msbSecretBinding{HostEnv: hostEnv, Optional: true},
				source:           bindingSourceInert,
				value:            msbSecretBootstrapValue,
			})
			continue
		}
		if b.Provider {
			// A configurable platform's credential kind is shared across
			// platforms: every OpenAI-compatible endpoint stores its key under
			// the same credential kind and guest variable. Recovery resolves
			// the *current* configuration's value, while the persisted
			// registration keeps the endpoint and allowlist it was created
			// with, and recovery does not call ModifyNextStart to reconcile
			// them. Publishing after the user re-pointed that variable at a
			// different platform would therefore hand the new platform's key
			// to the old, still-allowed host. Require the persisted allowlist
			// to still be a destination of the currently configured platform
			// before resolving its credential.
			if err := validatePersistedProviderCompatibility(ref, b, m.cfg.Providers); err != nil {
				return nil, fmt.Errorf("impossible de récupérer %s : %w : l'enregistrement %s persisté %q ne correspond plus à la plateforme configurée ; recréez la sandbox pour appliquer l'endpoint de la nouvelle plateforme", m.InstanceName(), err, b.Kind, hostEnv)
			}
			provider, ok := providerForBinding(b, m.cfg.Providers)
			if !ok {
				// Recovery still owns the persisted binding when that provider is
				// no longer configured. Restore its recorded store entry when one
				// exists; otherwise retain the legacy fixed-entry contract.
				provider = InferenceProvider{ID: b.ProviderID, Kind: ProviderKind(b.Kind), CredentialKind: b.Kind, APIKeyEnv: b.GuestEnv}
				if len(ref.AllowedHosts) == 1 {
					provider.Host = ref.AllowedHosts[0]
				}
				if applied, readErr := ReadInstanceState(DefaultFS, instanceStatePath(DefaultStateDir(), m.InstanceName())); readErr == nil && applied != nil {
					entry := persistedEntryForBinding(applied.BoundCredentials, b.bindingID())
					if entry == "" && b.bindingID() == b.Kind {
						entry = persistedEntryForBinding(applied.BoundCredentials, b.Kind)
					}
					if entry != "" && entry != string(b.Kind) {
						provider.CredentialRef = entry
					}
				}
			}
			v, src, store, entry, err := resolveProviderWith(read, ctx, m.cfg, provider, m.CredentialStore)
			if err != nil {
				return nil, fmt.Errorf("impossible de résoudre l'identifiant %s persisté de %s : %w (enregistrez-en un avec 'codebox auth add %s', ou recréez la sandbox)", b.Kind, m.InstanceName(), err, b.Kind)
			}
			out = append(out, resolvedBinding{msbSecretBinding: b, source: src, value: v, store: store, entry: entry})
			continue
		}
		v, store, err := read(ctx, b.Kind, m.CredentialStore)
		if err != nil {
			// The persisted registration is still there, and the runtime
			// resolves an env-reference secret at boot: if its host variable is
			// absent the sandbox refuses to start. Omitting the binding
			// therefore does not disable it, it blocks recovery — including for
			// a sandbox whose real credentials are all available. Publish the
			// inert sentinel instead, which lets the boot succeed while
			// granting nothing: the guest keeps an unusable value, which is
			// exactly what an absent optional credential means. The user is
			// still told, because the binding is genuinely missing.
			//
			// Start does not need this: it calls ModifyNextStart, whose patch
			// semantics drop a registration that is absent from the desired
			// set. Recovery deliberately does not touch the guest's persisted
			// state, so the registration survives and must be satisfied.
			if isNotFound(err) {
				m.warn("identifiant facultatif absent ; valeur inerte publiée pour le démarrage ; détail : codebox bindings list", "Avertissement : l'association %s persistée sur %s n'a aucun identifiant %q enregistré ; démarrage avec une valeur inerte pour permettre la récupération (codebox auth add %s pour la restaurer)", b.Kind, m.InstanceName(), b.Kind, b.Kind)
			} else {
				m.warn("identifiant facultatif illisible ; valeur inerte publiée pour le démarrage", "Avertissement : impossible de lire l'association %s persistée sur %s (%v) ; démarrage avec une valeur inerte pour permettre la récupération", b.Kind, m.InstanceName(), err)
			}
			out = append(out, resolvedBinding{
				msbSecretBinding: b,
				source:           bindingSourceInert,
				value:            msbSecretBootstrapValue,
				entry:            string(b.Kind),
			})
			continue
		}
		out = append(out, resolvedBinding{msbSecretBinding: b, source: bindingSourceStore, value: v, store: store, entry: string(b.Kind)})
	}
	return out, nil
}

// resolvePersistedProjectBinding resolves a persisted project-secret transport
// variable back to the approved project-secret delivery that created it. The
// guest variable, placeholder and destinations were fixed when the binding was
// approved, so the value is resolved from the imported credential the delivery
// names — never from the current provider configuration. Before publishing the
// value it proves the persisted registration is still compatible with the
// current approval (destinations a subset, placeholder matching); recovery does
// not call ModifyNextStart, so incompatibility or missing metadata fails closed
// with guidance to recreate, rather than republishing against a stale allowlist.
// A persisted registration whose approval has since been lifted or re-targeted
// is stale and is skipped with a warning rather than blocking recovery; an
// approved delivery whose backing value cannot be read fails closed, matching
// the resolveProjectSecretBindings contract.
func (m *MicrosandboxRuntime) resolvePersistedProjectBinding(ctx context.Context, ref persistedSecretRef, resolveValues func() (resolvedSecretSet, error)) (resolvedBinding, bool, error) {
	hostEnv := ref.HostEnv
	record, err := m.projectSecretDeliveries(ctx)
	if err != nil {
		return resolvedBinding{}, false, err
	}
	var delivery *ProjectSecretDelivery
	for i := range record.deliveries {
		d := &record.deliveries[i]
		// A guest-readable delivery has no env transport variable (its value
		// is written into the guest as a file), so it cannot be what the
		// persisted registration references.
		if d.GuestReadable() {
			continue
		}
		if msbProjectSecretHostEnvPrefix+d.GuestEnv == hostEnv {
			delivery = d
			break
		}
	}
	if delivery == nil {
		// No current delivery matches: the approval that created the
		// registration was lifted or re-targeted since the sandbox was
		// persisted. Its registration is still in the sandbox and the runtime
		// resolves it at boot, so leaving the variable unset would refuse the
		// start. Satisfy it with the inert sentinel instead: the guest keeps an
		// unusable value, which is what "this approval is gone" means, and
		// recovery can still reach the workspace.
		m.warn("référence de secret de projet persisté sans approbation ; valeur inerte publiée pour le démarrage", "Avertissement : %s a enregistré une référence de secret de projet %q dont l'approbation n'existe plus ; démarrage avec une valeur inerte pour permettre la récupération", m.InstanceName(), hostEnv)
		return resolvedBinding{
			msbSecretBinding: msbSecretBinding{HostEnv: hostEnv, Optional: true},
			source:           bindingSourceInert,
			value:            msbSecretBootstrapValue,
		}, true, nil
	}
	// Recovery does not re-authorize destinations: it boots the guest start
	// script unchanged, so the proxy retains the destination allowlist persisted
	// at creation. Publishing a freshly rotated value against that allowlist is
	// only safe when the persisted destinations are a subset of the currently
	// approved destinations — otherwise a destination that was removed from the
	// approval could still receive the new credential. The persisted placeholder
	// must also still match the current marker, or the guest-facing reference
	// would not resolve. Missing or ambiguous metadata (no allowlist, no
	// placeholder) cannot prove compatibility, so recovery fails closed with
	// guidance instead of guessing.
	if err := validatePersistedProjectSecretCompatibility(ref, delivery); err != nil {
		return resolvedBinding{}, false, fmt.Errorf("impossible de récupérer %s : %w : l'enregistrement de secret de projet persisté %q est incompatible avec l'approbation actuelle pour %s/%s/%s ; recréez la sandbox pour appliquer les métadonnées de secret modifiées", m.InstanceName(), err, hostEnv, delivery.Profile, delivery.Component, delivery.Name)
	}
	// Only now that the persisted registration is proven compatible with the
	// current approval may the runtime read a value. The lazy resolver shares
	// one fetch across every compatible persisted project reference.
	values, err := resolveValues()
	if err != nil {
		return resolvedBinding{}, false, err
	}
	resolved, err := values.get(ProjectSecretIdentity{Profile: delivery.Profile, Component: delivery.Component, Name: delivery.Name})
	if err != nil {
		return resolvedBinding{}, false, fmt.Errorf("impossible de lire le secret de projet approuvé %s (%s) : %w", delivery.Name, delivery.Component, err)
	}
	refValue := delivery.Reference
	if resolved.Reference != "" {
		refValue = resolved.Reference
	}
	source := resolved.Source
	if source == "" {
		source = "store"
	}
	return resolvedBinding{
		msbSecretBinding: msbSecretBinding{
			Kind:        CredentialKind(delivery.GuestEnv),
			GuestEnv:    delivery.GuestEnv,
			Placeholder: delivery.Marker,
			HostEnv:     hostEnv,
			AllowHosts:  append([]string(nil), delivery.Destinations...),
			Optional:    false,
			Project: &ProjectBindingRef{
				Profile: delivery.Profile, Component: delivery.Component, Name: delivery.Name, Reference: refValue,
			},
		},
		source: bindingSourceStore,
		value:  resolved.Value,
		store:  source,
		entry:  refValue,
	}, true, nil
}

// validatePersistedProjectSecretCompatibility checks that a persisted
// env-reference project-secret registration can be safely republished against
// the current approval. Both the persisted destination allowlist and the
// persisted placeholder must be present and still match the approval: recovery
// does not call ModifyNextStart, so an allowlist that outruns the approval would
// let a removed destination receive the credential, and a placeholder mismatch
// would break the guest reference. An empty allowlist or a missing placeholder
// is ambiguous metadata and cannot be proven compatible.
func validatePersistedProjectSecretCompatibility(ref persistedSecretRef, delivery *ProjectSecretDelivery) error {
	if len(ref.AllowedHosts) == 0 {
		return errors.New("l'enregistrement persisté ne porte aucune liste d'hôtes de destination autorisés ; la compatibilité ne peut donc pas être prouvée")
	}
	if ref.Placeholder == nil {
		return errors.New("l'enregistrement persisté ne porte aucun espace réservé ; la compatibilité ne peut donc pas être prouvée")
	}
	if !stringSetIsSubset(ref.AllowedHosts, delivery.Destinations) {
		return errors.New("les destinations persistées ne sont pas toutes encore approuvées : la récupération ne réautorise pas les destinations retirées de l'approbation")
	}
	if *ref.Placeholder != delivery.Marker {
		return errors.New("l'espace réservé persisté ne correspond plus au marqueur d'approbation actuel")
	}
	return nil
}

// stringSetIsSubset reports whether every element of subset is present in set,
// ignoring order and duplicates.
func stringSetIsSubset(subset, set []string) bool {
	have := make(map[string]struct{}, len(set))
	for _, s := range set {
		have[s] = struct{}{}
	}
	for _, s := range subset {
		if _, ok := have[s]; !ok {
			return false
		}
	}
	return true
}

// validatePersistedProviderCompatibility rejects republishing a persisted
// built-in provider credential when the current configuration has re-pointed its
// credential kind at a different endpoint.
//
// A configurable platform shares one credential kind and one guest variable
// across endpoints: every OpenAI-compatible platform stores its key under
// CredentialOpenAICompatible and exposes it as OPENAI_COMPATIBLE_API_KEY.
// Recovery resolves the *current* configuration's value for that kind, while the
// persisted registration keeps the endpoint it was created with, and recovery
// never calls ModifyNextStart, so the old destination allowlist stays in force.
// Re-pointing that variable from platform A to platform B and then recovering
// would publish B's key to A's still-allowed host.
//
// The check is deliberately narrow. It needs positive evidence of where the
// registration pointed, which is the persisted allowlist, so a registration that
// persisted none is left alone rather than guessed at. And it only applies when a
// platform of that kind is currently configured: when the kind is not configured
// at all, no value for it can be misrouted, and OpenAI-compatible-to-Mistral recovery — a
// sandbox created with one platform recovered under another — must keep working,
// since those kinds map to fixed endpoints one-to-one and each resolves from its
// own store entry.
func validatePersistedProviderCompatibility(ref persistedSecretRef, b msbSecretBinding, configured []InferenceProvider) error {
	if len(ref.AllowedHosts) == 0 {
		return nil
	}
	provider, ok := providerForBinding(b, configured)
	if !ok {
		// No platform of this kind is configured now. The credential still
		// resolves from the same kind's store entry, which is the platform the
		// registration was created for, so there is nothing to misroute.
		return nil
	}
	if !stringSetIsSubset([]string{provider.Host}, ref.AllowedHosts) {
		return fmt.Errorf("les destinations persistées %v n'incluent plus l'hôte %s de la plateforme configurée", ref.AllowedHosts, provider.Host)
	}
	return nil
}

// providerForBinding returns the configured platform that owns a provider
// binding, matching by instance ID or guest env variable first so multiple
// instances of the same kind (e.g. two openai-compatible endpoints) resolve
// independently without colliding.
func providerForBinding(b msbSecretBinding, configured []InferenceProvider) (InferenceProvider, bool) {
	providers := configured
	if len(providers) == 0 {
		resolved, err := ResolveProviders(nil)
		if err != nil {
			return InferenceProvider{}, false
		}
		providers = resolved
	}
	if b.ProviderID != "" {
		for _, p := range providers {
			if p.InstanceID() == b.ProviderID {
				return p, true
			}
		}
	}
	if b.GuestEnv != "" {
		for _, p := range providers {
			if p.APIKeyEnv == b.GuestEnv {
				return p, true
			}
		}
	}
	if b.ProviderID == "" && (b.GuestEnv == "" || b.GuestEnv == OpenAICompatibleAPIKeyEnv || b.GuestEnv == MistralAPIKeyEnv) {
		return providerForKind(b.Kind, providers)
	}
	return InferenceProvider{}, false
}

// providerForKind returns the configured platform that owns a credential kind.
// It resolves the runtime's own provider set, so recovery compares against the
// same endpoints the start path would use, including a configurable platform's
// current base URL. An empty set falls back to the resolved defaults, exactly as
// the binding registry does, so the comparison cannot disagree with the start
// path about which platforms exist.
func providerForKind(kind CredentialKind, configured []InferenceProvider) (InferenceProvider, bool) {
	providers := configured
	if len(providers) == 0 {
		resolved, err := ResolveProviders(nil)
		if err != nil {
			return InferenceProvider{}, false
		}
		providers = resolved
	}
	for _, p := range providers {
		if p.CredentialKind == kind {
			return p, true
		}
	}
	return InferenceProvider{}, false
}

// waitForGuestShell blocks until the guest answers an exec probe, bounded by
// the same timeout as a normal start. It only asks for a shell, not for the
// OpenCode backend: the workspace commands need execution, not a healthy
// backend, and recovery must not relaunch OpenCode unnecessarily.
func (m *MicrosandboxRuntime) waitForGuestShell(ctx context.Context) error {
	timeout := m.cfg.StartTimeout
	if timeout <= 0 {
		timeout = DefaultStartTimeout
	}
	delay := m.toolchainPollDelay
	if delay <= 0 {
		delay = msbLaunchRetryDelay
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		code, stderr, err := m.Client.Exec(ctx, m.InstanceName(), "echo ok")
		if err == nil && code == 0 {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("la sonde de la sandbox s'est terminée avec le code %d : %s", code, strings.TrimSpace(stderr))
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return fmt.Errorf("un shell dans la sandbox %s n'a pas été joignable dans %s (dernière sonde : %v) ; le script de démarrage a peut-être échoué. Lancez 'codebox logs --runtime microsandbox' ou vérifiez %s dans la sandbox, puis recréez-la : %w",
				m.InstanceName(), timeout, err, msbGuestLogFor(m.cfg.EffectiveHarness()), ctx.Err())
		}
	}
}

// rejectResourceSizingChange refuses a restart when the applied state records
// a sizing different from the configured one. An unrecorded state (0) is not
// a mismatch: it cannot be compared, and the sizing is not what the user
// asked to change.
func (m *MicrosandboxRuntime) rejectResourceSizingChange() error {
	// The reconcile journal's location, not the binding-approval directory:
	// this reads the record Reconcile writes, so the two must agree even when
	// a caller overrides StateDir.
	applied, err := ReadInstanceState(DefaultFS, instanceStatePath(DefaultStateDir(), m.InstanceName()))
	if err != nil {
		// An unreadable record cannot answer the question. Fail closed, as the
		// reconcile path does with the same file: booting on a guess would be
		// the silent case this guard exists to prevent.
		return fmt.Errorf("impossible de lire l'état enregistré de %s pour vérifier la taille de la sandbox ; refus de redémarrer sur un enregistrement non vérifiable. "+
			"Recréez-la avec 'codebox recreate --runtime microsandbox' si l'enregistrement ne peut pas être récupéré : %w", m.InstanceName(), err)
	}
	if applied == nil {
		return nil
	}
	changed := (applied.CPUs != 0 && applied.CPUs != m.cfg.CPUs) ||
		(applied.MemoryMB != 0 && applied.MemoryMB != m.cfg.MemoryMB)
	if !changed {
		return nil
	}
	return fmt.Errorf("%s a été créée avec %d CPU et %d Mio, et une microVM ne peut pas être redimensionnée après création (actuellement %d CPU et %d Mio). "+
		"Lancez 'codebox recreate --runtime microsandbox' pour appliquer la nouvelle taille, ou rétablissez la valeur précédente",
		m.InstanceName(), applied.CPUs, applied.MemoryMB, m.cfg.CPUs, m.cfg.MemoryMB)
}

func (m *MicrosandboxRuntime) rejectNetworkPolicyChange(ctx context.Context, sandbox msbSandboxInfo, bindings []resolvedBinding) error {
	statePath := instanceStatePath(DefaultStateDir(), m.InstanceName())
	applied, err := ReadInstanceState(DefaultFS, statePath)
	if err != nil {
		return fmt.Errorf("impossible de lire l'état enregistré de %s pour vérifier la politique réseau ; refus de redémarrer sur un enregistrement non vérifiable. "+
			"Recréez-la avec 'codebox recreate --runtime microsandbox' si l'enregistrement ne peut pas être récupéré : %w", m.InstanceName(), err)
	}
	if applied == nil {
		return nil
	}
	desired := m.desiredState(true, bindings, applied)
	reasons := networkPolicyCreationFixedReasons(applied, desired)
	if len(reasons) == 0 {
		return nil
	}
	if err := m.reconcileRevocationsBeforeRecreate(ctx, bindings, applied, desired, statePath, sandbox.Status == "running"); err != nil {
		return err
	}
	return &ErrRecreateNeeded{
		Instance: m.InstanceName(),
		Reason:   formatCreationFixedReasons(reasons),
		Reasons:  reasons,
	}
}

func (m *MicrosandboxRuntime) Clean(ctx context.Context) error {
	_, exists, err := m.Client.Lookup(ctx, m.InstanceName())
	if err != nil {
		return err
	}
	if !exists {
		fmt.Printf("%s n'existe pas.\n", m.InstanceName())
		return nil
	}
	// Disposing is destructive: say so before and after, so a silent success
	// can never be mistaken for "nothing happened".
	fmt.Printf("Suppression de %s (sandbox et état local)...\n", m.InstanceName())
	if err := m.Client.Remove(ctx, m.InstanceName()); err != nil {
		return err
	}
	fmt.Printf("%s supprimée.\n", m.InstanceName())
	return nil
}

// Doctor verifies the installed runtime without installing or mutating it.
// Unlike lifecycle commands, its output must reach the user even on success —
// a doctor that prints nothing is indistinguishable from one that did not run.
func (m *MicrosandboxRuntime) Doctor(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, msbDoctorTimeout)
	defer cancel()
	output, err := m.Client.Doctor(dctx)
	if err != nil {
		return err
	}
	fmt.Print(output)
	if !strings.HasSuffix(output, "\n") {
		fmt.Println()
	}
	fmt.Println("Le runtime Microsandbox est prêt.")
	return nil
}

// Logs reads the actual guest prep log. Finite mode works through a pipe and
// returns at EOF; follow mode attaches tail -f until the user interrupts it.
func (m *MicrosandboxRuntime) Logs(ctx context.Context, follow bool) error {
	logPath := msbGuestLogFor(m.cfg.EffectiveHarness())
	if follow {
		command := "tail"
		args := []string{"-f", logPath}
		if m.cfg.EffectiveHarness() == HarnessPi {
			command = "sh"
			args = []string{"-c", "if [ -f " + msbPiGuestLog + " ]; then exec tail -f " + msbPiGuestLog + "; else exec tail -f " + msbGuestLog + "; fi"}
		}
		code, err := m.Client.AttachInteractive(ctx, m.InstanceName(), command, args, "/")
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
		if code != 0 && code != -1 && code != 130 {
			return fmt.Errorf("le suivi de %s dans la sandbox s'est terminé avec le code %d", logPath, code)
		}
		return nil
	}
	readCommand := "cat " + logPath
	if m.cfg.EffectiveHarness() == HarnessPi {
		readCommand = "if [ -f " + msbPiGuestLog + " ]; then cat " + msbPiGuestLog + "; else cat " + msbGuestLog + "; fi"
	}
	stdout, stderr, code, err := m.Client.ExecCapture(ctx, m.InstanceName(), readCommand)
	if stdout != "" {
		if _, writeErr := fmt.Fprint(os.Stdout, stdout); writeErr != nil {
			return writeErr
		}
	}
	if stderr != "" {
		if _, writeErr := fmt.Fprint(os.Stderr, stderr); writeErr != nil {
			return writeErr
		}
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("la lecture de %s dans la sandbox s'est terminée avec le code %d", logPath, code)
	}
	return nil
}

func (m *MicrosandboxRuntime) Shell() error {
	return m.Client.Shell(m.InstanceName())
}

// RunAgent launches the OpenCode TUI in the foreground inside the microVM,
// resuming its latest session (the TUI's /new command starts a fresh one),
// with /workspace as its working directory (isolation full). The SDK attach
// channel passes the host terminal through.
func (m *MicrosandboxRuntime) RunAgent(ctx context.Context) error {
	if m.cfg.EffectiveHarness() == HarnessPi {
		return m.runPiAgent(ctx)
	}
	sessions, _, listCode, listErr := m.Client.ExecCapture(ctx, m.InstanceName(), "cd /workspace && opencode session list --standalone --format json")
	if listErr == nil && listCode != 0 {
		listErr = fmt.Errorf("la liste des sessions OpenCode s'est terminée avec le code %d", listCode)
	}
	hasSessions := false
	if listErr == nil {
		hasSessions, listErr = OpenCodeHasSessions(sessions)
	}
	var help, stderr string
	var probeErr error
	if listErr == nil && hasSessions {
		var code int
		help, stderr, code, probeErr = m.Client.ExecCapture(ctx, m.InstanceName(), "opencode --help")
		if probeErr == nil && code != 0 {
			probeErr = fmt.Errorf("l'aide OpenCode s'est terminée avec le code %d", code)
		}
	}
	resumeArgs, warn := OpenCodeResumeArgs(hasSessions, listErr, help+"\n"+stderr, probeErr)
	if warn {
		if m.Launch != nil && m.Launch.Terminal {
			m.Launch.AddWarning("reprise automatique indisponible ; les sessions restent accessibles dans OpenCode")
		} else {
			WarnOpenCodeResumeUnavailable("dans la sandbox Microsandbox")
		}
	}
	if m.Launch != nil && m.Launch.Terminal {
		for _, line := range m.Launch.Checklist() {
			fmt.Fprintln(os.Stderr, line)
		}
	}
	code, err := m.Client.AttachInteractive(ctx, m.InstanceName(), "opencode", append([]string{"--standalone"}, resumeArgs...), "/workspace")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("le TUI OpenCode s'est terminé avec le code %d dans %s", code, m.InstanceName())
	}
	return nil
}

// runPiAgent attaches Pi's TUI inside the guest. Pi has no server mode, so
// this is the only shape it has in full isolation: the agent, its
// configuration and its sessions stay in the guest, and the host is only a
// terminal passthrough. There is no session listing CLI to probe, so the
// resume decision reads the session store the same way Pi does.
func (m *MicrosandboxRuntime) runPiAgent(ctx context.Context) error {
	// The launch passes the selected model on the command line, so a
	// configuration this run cannot compose must not reach a guest that is
	// still prepared from the previous one.
	if err := m.piManagedConfigError(); err != nil {
		return err
	}
	if m.Launch != nil && m.Launch.Terminal {
		for _, line := range m.Launch.Checklist() {
			fmt.Fprintln(os.Stderr, line)
		}
	}
	launchArgs := append(piModelArgs(m.OpenCodeOverlay), piResumeArgs(m.piGuestHasSessions(ctx))...)
	code, err := m.Client.AttachInteractive(ctx, m.InstanceName(), "pi", launchArgs, "/workspace")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("le TUI Pi s'est terminé avec le code %d dans %s", code, m.InstanceName())
	}
	return nil
}

// piGuestHasSessions reports whether the guest holds a saved Pi session. A
// probe that cannot run reports "no session": starting a fresh session is
// always a valid launch, unlike attaching to a guest that is not there.
func (m *MicrosandboxRuntime) piGuestHasSessions(ctx context.Context) bool {
	out, _, _, err := m.Client.ExecCapture(ctx, m.InstanceName(), piGuestSessionProbe())
	if err != nil {
		return false
	}
	return strings.TrimSpace(out) != ""
}

// Status describes the sandbox's current state, for `check` in isolation
// full where there is no health endpoint to probe.
func (m *MicrosandboxRuntime) Status(ctx context.Context) (string, error) {
	sandbox, exists, err := m.Client.Lookup(ctx, m.InstanceName())
	if err != nil {
		return "", err
	}
	if !exists {
		return fmt.Sprintf("%s n'existe pas", m.InstanceName()), nil
	}
	return fmt.Sprintf("%s : %s", m.InstanceName(), sandbox.Status), nil
}

func (m *MicrosandboxRuntime) IsRunning(ctx context.Context) (bool, error) {
	sandbox, exists, err := m.Client.Lookup(ctx, m.InstanceName())
	if err != nil {
		return false, err
	}
	return exists && sandbox.Status == "running", nil
}

// RunningInstances returns the names of all managed Microsandbox sandboxes
// that are up, plus the legacy singleton when it is up (it predates the
// ownership label, so it is invisible to List). The order is deterministic.
func (m *MicrosandboxRuntime) RunningInstances(ctx context.Context) ([]string, error) {
	var names []string
	sandboxes, err := m.Client.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, sb := range sandboxes {
		if sb.Status == "running" {
			names = append(names, sb.Name)
		}
	}
	// The legacy singleton is enumerated by name: it was created before the
	// ownership label existed.
	if m.InstanceName() == msbSandbox || m.instance != "" {
		if legacy, exists, err := m.Client.Lookup(ctx, msbSandbox); err == nil && exists && legacy.Status == "running" {
			names = append(names, msbSandbox)
		} else if err != nil {
			return nil, err
		}
	}
	sort.Strings(names)
	return names, nil
}

// StopInstance stops a named managed instance. It is the per-project form of
// Stop: stopping project A's instance never touches project B's.
func (m *MicrosandboxRuntime) StopInstance(ctx context.Context, name string) error {
	sandbox, exists, err := m.Client.Lookup(ctx, name)
	if err != nil {
		return err
	}
	if !exists {
		fmt.Printf("%s n'existe pas.\n", name)
		return nil
	}
	if sandbox.Status != "running" {
		fmt.Printf("%s n'est pas en cours d'exécution.\n", name)
		return nil
	}
	fmt.Printf("Arrêt de %s...\n", name)
	return m.Client.Stop(ctx, name)
}

func (m *MicrosandboxRuntime) Endpoint(context.Context) (string, error) {
	return "http://localhost:" + strconv.Itoa(DefaultPort), nil
}
