package codebox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/assets"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// Guest assets are read directly from the binary, without writing host files.
var (
	guestPrepScript            = mustAsset("guest-prep.sh")
	piGuestPrepScript          = mustAsset("pi-guest-prep.sh")
	browserGuestPrepScript     = mustAsset("browser-guest-prep.sh")
	browserGuestNSSTrustScript = mustAsset("browser-guest-nss-trust.sh")
	opencodeConfigContent      = mustAsset("opencode-config.json")
)

// msbStartScript composes the guest start script: the shared prep (toolchain,
// git identity) followed by a mode-specific tail. In backend mode the tail
// execs `opencode serve`; in full mode the sandbox is only kept alive — the
// TUI is launched interactively by RunAgent, not by the entrypoint.
func msbStartScript(iso Isolation) string {
	return msbStartScriptFor(iso, nil, HarnessOpenCode)
}

func msbStartScriptFor(iso Isolation, mcpIDs []string, harness Harness) string {
	tail := "exec opencode serve --hostname 0.0.0.0 --port " + strconv.Itoa(DefaultPort)
	if iso == IsolationFull {
		tail = "exec sleep infinity"
	}
	// Pi has no server mode (ValidateHarnessIsolation refuses the pair), so its
	// guest is always kept alive and its managed configuration replaces the
	// OpenCode prep entirely. The browser MCP profile is OpenCode-only: a
	// connector codebox cannot apply must not drag in a heavier image.
	if harness == HarnessPi {
		return piGuestPrepScript + tail + "\n"
	}
	prep := guestPrepScript
	if len(browserMCPIDs(mcpIDs)) > 0 {
		prep = browserGuestPrepScript + githubCLIInstallScript() + browserDevToolsStartScript()
	}
	return prep + tail + "\n"
}

func msbImageForMCPs(mcpIDs []string) string {
	if len(browserMCPIDs(mcpIDs)) > 0 {
		return msbBrowserImage
	}
	return msbImage
}

func msbImageForConfig(cfg Config, mcpIDs []string) string {
	if len(browserMCPIDs(mcpIDs)) > 0 {
		if cfg.BrowserImage != "" {
			return cfg.BrowserImage
		}
		return msbBrowserImage
	}
	if cfg.GuestImage != "" {
		return cfg.GuestImage
	}
	return msbImage
}

// ValidatePinnedImageRef verifies that an OCI image reference is pinned by a
// lowercase sha256 digest and contains no whitespace or floating :latest tag.
func ValidatePinnedImageRef(ref string) error {
	if strings.ContainsAny(ref, " \t\r\n") {
		return fmt.Errorf("ne doit pas contenir d'espaces")
	}
	idx := strings.LastIndex(ref, "@sha256:")
	if idx <= 0 {
		return fmt.Errorf("doit référencer une image épinglée par empreinte @sha256:... (reçu %q)", ref)
	}
	name := ref[:idx]
	if strings.HasSuffix(name, ":latest") {
		return fmt.Errorf("ne doit pas utiliser le tag flottant :latest (reçu %q)", ref)
	}
	digest := ref[idx+len("@sha256:"):]
	if len(digest) != 64 {
		return fmt.Errorf("doit contenir une empreinte sha256 de 64 caractères hexadécimaux (reçu %q)", ref)
	}
	for _, r := range digest {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return fmt.Errorf("doit contenir une empreinte sha256 hexadécimale en minuscules (reçu %q)", ref)
		}
	}
	return nil
}

func browserGuestProfileRevision() string {
	parts := []string{
		msbBrowserImage,
		browserGuestPrepScript,
		githubCLIInstallScript(),
		browserDevToolsStartScript(),
		msbBrowserAptSnapshot,
		msbBrowserChromiumPackageVersionAMD64,
		msbBrowserChromiumPackageVersionARM64,
		msbBrowserFontsLiberationVersion,
		msbBrowserNodeVersion,
		msbBrowserNodeNPMVersion,
		msbBrowserNodeSHA256AMD64,
		msbBrowserNodeSHA256ARM64,
		msbBrowserOpenCodeVersion,
	}
	for _, browser := range BrowserMCPs() {
		parts = append(parts, browser.ID, browser.Package+"@"+browser.Version, browser.Command)
	}
	revision := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(revision[:])
}

func browserMCPFingerprint(ids []string) string {
	browserIDs := browserMCPIDs(ids)
	if len(browserIDs) == 0 {
		return ""
	}
	parts := []string{
		browserGuestProfileRevision(),
		strings.Join(browserIDs, ","),
		strings.Join(browserMCPInstallPackages(browserIDs), "\x00"),
		strings.Join(browserMCPBinaries(browserIDs), "\x00"),
	}
	fingerprint := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(fingerprint[:])
}

func browserGuestEnv(ids []string) map[string]string {
	browserIDs := browserMCPIDs(ids)
	if len(browserIDs) == 0 {
		return nil
	}
	return map[string]string{
		"CODEBOX_APT_SNAPSHOT":                   msbBrowserAptSnapshot,
		"CODEBOX_CHROMIUM_PACKAGE_VERSION_AMD64": msbBrowserChromiumPackageVersionAMD64,
		"CODEBOX_CHROMIUM_PACKAGE_VERSION_ARM64": msbBrowserChromiumPackageVersionARM64,
		"CODEBOX_CHROMIUM_VERSION_AMD64":         msbBrowserChromiumVersionAMD64,
		"CODEBOX_CHROMIUM_VERSION_ARM64":         msbBrowserChromiumVersionARM64,
		"CODEBOX_FONTS_LIBERATION_VERSION":       msbBrowserFontsLiberationVersion,
		"CODEBOX_NODE_VERSION":                   msbBrowserNodeVersion,
		"CODEBOX_NODE_NPM_VERSION":               msbBrowserNodeNPMVersion,
		"CODEBOX_NODE_SHA256_AMD64":              msbBrowserNodeSHA256AMD64,
		"CODEBOX_NODE_SHA256_ARM64":              msbBrowserNodeSHA256ARM64,
		"CODEBOX_OPENCODE_VERSION":               msbBrowserOpenCodeVersion,
		"CODEBOX_BROWSER_PROFILE":                browserGuestProfileRevision(),
		msbBrowserMCPIDsEnv:                      strings.Join(browserIDs, ","),
		msbBrowserMCPPackagesEnv:                 strings.Join(browserMCPInstallPackages(browserIDs), " "),
		msbBrowserMCPBinariesEnv:                 strings.Join(browserMCPBinaries(browserIDs), " "),
		msbBrowserMCPFingerprintEnv:              browserMCPFingerprint(browserIDs),
		// The MCP package is version-pinned, so an update notice can only
		// invite an unpinned upgrade. The check is also an outbound request
		// to the npm registry on every server start (#370).
		msbBrowserMCPNoUpdateChecksEnv: "1",
	}
}

func browserDevToolsStartScript() string {
	// The start script is persisted at creation, so inspect the current guest
	// env at every boot rather than baking in the initial connector selection.
	// P03 requires --no-sandbox when Chromium runs as guest root; the microVM
	// remains the isolation boundary and CDP is guest-loopback only.
	//
	// Chromium on Linux reads locally trusted CAs from NSS ($HOME/.pki/nssdb)
	// rather than /etc/ssl/certs/ca-certificates.crt (#440). Import the
	// Microsandbox interception CA (and optional host CA bundle) into NSS
	// before starting Chromium so HTTPS works without bypassing certificate
	// verification. The shared helper is exercised with real Chromium and
	// synthetic CAs by the guest-capability integration harness.
	return "case \",${" + msbBrowserMCPIDsEnv + ":-},\" in\n" +
		"  *,chrome-devtools,*)\n" +
		"    mkdir -p /var/log/codebox\n" +
		browserGuestNSSTrustScript +
		"    codebox_import_browser_cas /.msb/tls/ca.pem /.msb/tls/host-cas.pem \"${HOME:-/root}/.pki/nssdb\"\n" +
		"    if ! curl -fsS http://127.0.0.1:9222/json/version >/dev/null 2>&1; then\n" +
		"      chromium --headless --no-sandbox --disable-gpu --disable-dev-shm-usage --no-first-run --no-default-browser-check --remote-debugging-address=127.0.0.1 --remote-debugging-port=9222 --user-data-dir=/var/lib/codebox/chromium-profile >/var/log/codebox/chromium.log 2>&1 &\n" +
		"    fi\n" +
		"    attempt=0\n" +
		"    until curl -fsS http://127.0.0.1:9222/json/version >/dev/null 2>&1; do\n" +
		"      attempt=$((attempt + 1))\n" +
		"      if [ \"$attempt\" -ge 30 ]; then echo \"l'endpoint DevTools de Chromium dans la sandbox n'est pas devenu disponible\" >&2; exit 1; fi\n" +
		"      sleep 1\n" +
		"    done\n" +
		"    ;;\n" +
		"esac\n"
}

func mustAsset(name string) string {
	data, err := assets.Read(name)
	if err != nil {
		panic(fmt.Sprintf("codebox : ressource embarquée %s manquante : %v", name, err))
	}
	return string(data)
}

func msbPortMappings(isolation Isolation) map[uint16]uint16 {
	ports := make(map[uint16]uint16, 1)
	// Full mode runs the TUI in the guest and has no OpenCode HTTP server.
	// Keep the server port only for backend mode, where the host TUI attaches.
	// Preview ports are published on demand via `codebox ports add` (#562).
	if isolation == IsolationBackend {
		ports[DefaultPort] = DefaultPort
	}
	return ports
}

func msbProjectPortBindings(configured []PortMapping, portsConfigured bool, isolation Isolation) []msb.PortBinding {
	bindings := make([]msb.PortBinding, 0, len(configured)+1)
	if isolation == IsolationBackend {
		bindings = append(bindings, msb.PortBinding{Bind: "127.0.0.1", HostPort: uint16(DefaultPort), GuestPort: uint16(DefaultPort)})
	}
	if portsConfigured {
		for _, port := range configured {
			bindings = append(bindings, msb.PortBinding{Bind: "127.0.0.1", HostPort: port.Host, GuestPort: port.Guest})
		}
	}
	return bindings
}

// msbManagedLabel is the ownership label attached to every sandbox codebox
// creates (P06). The lifecycle sweeps enumerate managed sandboxes by this
// label; the legacy singleton (created before labels) is recognized by name.
const msbManagedLabel = "codebox.managed"

type sdkMSBClient struct{}

var _ msbClient = sdkMSBClient{}

func (sdkMSBClient) EnsureInstalled(ctx context.Context) error {
	return ensureMSBRuntime(ctx, nil)
}

func (sdkMSBClient) Doctor(ctx context.Context) (string, error) {
	if err := validateInstalledMSBRuntime(ctx); err != nil {
		return "", err
	}
	path, err := msbRuntimeBinary()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("le runtime Microsandbox n'est pas installé ; lancez 'codebox start --runtime microsandbox' pour l'installer")
		}
		return "", fmt.Errorf("inspection du runtime Microsandbox : %w", err)
	}
	output, err := exec.CommandContext(ctx, path, "doctor").CombinedOutput()
	if err == nil {
		return string(output), nil
	}
	if ctx.Err() != nil {
		return string(output), ctx.Err()
	}
	detail := strings.TrimSpace(string(output))
	if detail == "" {
		return "", fmt.Errorf("microsandbox doctor : %w", err)
	}
	return string(output), fmt.Errorf("microsandbox doctor : %w : %s", err, detail)
}

// Managed installs use the SDK's documented MSB_HOME layout; manual installs
// keep the SDK's MSB_PATH override. The CLI is invoked by absolute path solely
// because the SDK does not expose the host diagnostics API.
func msbRuntimeBinary() (string, error) {
	if path := os.Getenv("MSB_PATH"); path != "" {
		return path, nil
	}
	home, err := msbRuntimeHome()
	if err != nil {
		return "", err
	}
	name := "msb"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(home, "bin", name), nil
}

func (sdkMSBClient) Lookup(ctx context.Context, name string) (msbSandboxInfo, bool, error) {
	h, err := msb.GetSandbox(ctx, name)
	if msb.IsKind(err, msb.ErrSandboxNotFound) {
		return msbSandboxInfo{}, false, nil
	}
	if err != nil {
		return msbSandboxInfo{}, false, err
	}
	defer func() { _ = h.Close() }()
	status, err := h.Status(ctx)
	if err != nil {
		return msbSandboxInfo{}, false, err
	}
	return msbSandboxInfo{Name: h.Name(), Status: string(status)}, true, nil
}

// List enumerates managed sandboxes by the ownership label, following the
// SDK's cursor pagination.
func (sdkMSBClient) List(ctx context.Context) ([]msbSandboxInfo, error) {
	var out []msbSandboxInfo
	cursor := ""
	for {
		opts := []msb.SandboxListOption{msb.WithListLabels(map[string]string{msbManagedLabel: "true"})}
		if cursor != "" {
			opts = append(opts, msb.WithListCursor(cursor))
		}
		page, err := msb.ListSandboxesWith(ctx, opts...)
		if err != nil {
			return nil, err
		}
		for i, h := range page.Sandboxes {
			status, err := h.Status(ctx)
			if err != nil {
				for _, rem := range page.Sandboxes[i:] {
					_ = rem.Close()
				}
				return nil, err
			}
			_ = h.Close()
			out = append(out, msbSandboxInfo{Name: h.Name(), Status: string(status)})
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return out, nil
		}
		cursor = *page.NextCursor
	}
}

// Kept separate from Create so tests can verify the actual SDK options without
// loading native code or creating a VM.
//
// Secret handling (P09): the SDK's create surface only accepts inline values,
// so each binding is registered with the inert bootstrap sentinel and rotated
// to its host env reference immediately after creation (RotateSecretsLive),
// before the start script runs. The raw value never reaches the persisted
// sandbox config.
// msbGuestResources resolves the guest sizing from a spec, falling back to the
// built-in defaults so a zero value never asks the runtime for a zero-CPU or
// zero-memory VM.
func msbGuestResources(spec msbSandboxSpec) (cpus, memoryMB int) {
	cpus, memoryMB = spec.CPUs, spec.MemoryMB
	if cpus <= 0 {
		cpus = DefaultSandboxCPUs
	}
	if memoryMB <= 0 {
		memoryMB = DefaultSandboxMemoryMB
	}
	return cpus, memoryMB
}

func msbCreateOptions(spec msbSandboxSpec) []msb.SandboxOption {
	secrets := make([]msb.SecretEntry, 0, len(spec.Bindings))
	for _, b := range spec.Bindings {
		secrets = append(secrets, msb.Secret.Env(b.GuestEnv, msbSecretBootstrapValue, msb.SecretEnvOptions{
			Allow:               b.AllowHosts,
			AllowPlaceholderFor: b.AllowPlaceholderFor,
			Placeholder:         b.Placeholder,
		}))
	}
	cpus, memoryMB := msbGuestResources(spec)
	return []msb.SandboxOption{
		msb.WithImage(spec.Image),
		msb.WithCPUs(uint8(cpus)),
		msb.WithMemory(uint32(memoryMB)),
		msb.WithWorkdir(msbGuestWorkspace),
		msb.WithShell("/bin/sh"),
		msb.WithEntrypoint("/bin/sh", "-c"),
		msb.WithCmd("exec " + msbGuestEntrypoint),
		msb.WithDetached(),
		msb.WithRootDisk(msb.RootDisk.Managed(8 * 1024)),
		msb.WithEnv(spec.Env),
		msb.WithMounts(msbWorkspaceMounts(spec)),
		msb.WithNetwork(msbNetworkConfigForPorts(spec.NetworkMode, spec.AllowedDestinations, effectiveLocalModelPorts(spec.LocalModelPort, spec.LocalModelPorts), spec.DNSNameservers)),
		msb.WithPortBindings(msbProjectPortBindings(spec.Ports, spec.PortsConfigured, spec.Isolation)...),
		msb.WithSecrets(secrets...),
		msb.WithScripts(map[string]string{"start": spec.StartScript}),
		// Ownership label (P06): the lifecycle sweeps list managed sandboxes
		// by this label rather than by name guessing, and the legacy singleton
		// is recognized separately.
		msb.WithLabel(msbManagedLabel, "true"),
	}
}

// msbNetworkConfig builds the default strict Microsandbox network policy
// without extra destinations (used by tests exercising DNS and local-model
// rules). Production sandbox creation calls msbNetworkConfigForPorts with the
// resolved NetworkMode, allowlist destinations, and all configured local ports.
func msbNetworkConfig(localModelPort int, dnsNameservers []string) *msb.NetworkConfig {
	return msbNetworkConfigFor(NetworkModeStrict, nil, localModelPort, dnsNameservers)
}

// msbNetworkConfigFor returns the Microsandbox network policy for a single
// optional local model port.
func msbNetworkConfigFor(mode NetworkMode, destinations []msbAllowedDestination, localModelPort int, dnsNameservers []string) *msb.NetworkConfig {
	return msbNetworkConfigForPorts(mode, destinations, effectiveLocalModelPorts(localModelPort, nil), dnsNameservers)
}

// msbNetworkConfigForPorts returns the Microsandbox network policy (#552):
//   - NetworkModeStrict (default): deny-by-default egress permitting only
//     gateway DNS, the explicitly allowed destinations (LLM provider, approved
//     bindings, enabled curated remote MCPs), and narrow TCP rules for every
//     configured host.microsandbox.internal:<localModelPort> (#447).
//   - NetworkModeRegistries: strict allowlist plus curated package registries
//     over TCP/443 for temporary dependency installation.
//   - NetworkModeOpen: public Internet profile (still blocking RFC1918,
//     loopback, link-local, and cloud metadata) plus configured localModelPorts.
func msbNetworkConfigForPorts(mode NetworkMode, destinations []msbAllowedDestination, localModelPorts []int, dnsNameservers []string) *msb.NetworkConfig {
	var cfg *msb.NetworkConfig
	switch mode.Effective() {
	case NetworkModeOpen:
		cfg = msb.NetworkPolicy.FromProfiles(msb.NetworkProfilePublic)
	default:
		cfg = &msb.NetworkConfig{
			DefaultEgress:  msb.PolicyActionDeny,
			DefaultIngress: msb.PolicyActionAllow,
			Rules:          []msb.PolicyRule{msb.Rule.AllowDNS()},
		}
		combined := destinations
		if mode.Effective() == NetworkModeRegistries {
			seen := make(map[msbAllowedDestination]struct{}, len(destinations)+len(curatedRegistryDestinations))
			merged := make([]msbAllowedDestination, 0, len(destinations)+len(curatedRegistryDestinations))
			for _, d := range destinations {
				if _, dup := seen[d]; !dup {
					seen[d] = struct{}{}
					merged = append(merged, d)
				}
			}
			for _, d := range curatedRegistryDestinations {
				if _, dup := seen[d]; !dup {
					seen[d] = struct{}{}
					merged = append(merged, d)
				}
			}
			sort.Slice(merged, func(i, j int) bool {
				if merged[i].Host != merged[j].Host {
					return merged[i].Host < merged[j].Host
				}
				return merged[i].Port < merged[j].Port
			})
			combined = merged
		}
		for _, dest := range combined {
			host, ok := normalizeAllowedDestinationHost(dest.Host)
			if !ok {
				continue
			}
			port := strings.TrimSpace(dest.Port)
			if port == "" {
				port = "443"
			}
			cfg.Rules = append(cfg.Rules, msb.PolicyRule{
				Action:      msb.PolicyActionAllow,
				Direction:   msb.PolicyDirectionEgress,
				Destination: host,
				Protocols:   []msb.PolicyProtocol{msb.PolicyProtocolTCP},
				Port:        port,
			})
		}
		if len(cfg.Rules) > 1 {
			// Microsandbox enables strict hostname enforcement by default and
			// requires transparent TLS interception for hostname-only HTTPS
			// allow rules. Setting TLS explicitly keeps HTTPS allowlisted hosts
			// reachable even when no WithSecrets proxy entries are configured
			// (for example, local-model-only sessions or hardware qualification).
			cfg.TLS = &msb.TLSConfig{}
		}
	}
	for _, port := range effectiveLocalModelPorts(0, localModelPorts) {
		cfg.Rules = append(cfg.Rules, msb.PolicyRule{
			Action:      msb.PolicyActionAllow,
			Direction:   msb.PolicyDirectionEgress,
			Destination: string(msb.NetworkProfileHost),
			Protocols:   []msb.PolicyProtocol{msb.PolicyProtocolTCP},
			Port:        strconv.Itoa(port),
		})
	}
	if len(dnsNameservers) > 0 {
		cfg.DNS = &msb.DNSConfig{
			Nameservers: append([]string(nil), dnsNameservers...),
		}
	}
	return cfg
}

// msbGuestWorkspace is the guest path of the project working tree.
const msbGuestWorkspace = "/workspace"

// msbWorkspaceMounts returns the /workspace mount for a spec. The sealed
// model (P22) is the only supported one: an owned volume lives inside the
// sandbox, so no host file — a developer .env, an untracked secret, anything
// ignored — is reachable from the guest. Project content arrives only through
// the filtered transfer (transfer.go), never through a bind mount.
//
// A spec without Sealed set is rejected rather than silently bind-mounted:
// the sealed boundary is all-or-nothing per project, and a fallback bind
// mount would be the leak this design removes.
func msbWorkspaceMounts(spec msbSandboxSpec) map[string]msb.MountConfig {
	if !spec.SealedWorkspace {
		// The runtime refuses such a spec before reaching here; this guard
		// keeps the mount table from ever carrying a host bind.
		return map[string]msb.MountConfig{}
	}
	// The owned volume lives on the sandbox's managed root disk (8 GiB, see
	// msbCreateOptions), so guest workspace growth is bounded by it and is
	// accounted for in that sizing rather than through a separate quota.
	return map[string]msb.MountConfig{
		msbGuestWorkspace: msb.Mount.Owned(msb.OwnedVolumeOptions{Kind: msb.VolumeKindDir}),
	}
}

func (sdkMSBClient) Create(ctx context.Context, spec msbSandboxSpec) error {
	sb, err := msb.CreateSandbox(ctx, spec.Name, msbCreateOptions(spec)...)
	if err != nil {
		return err
	}
	return detachMSBSandbox(sb)
}

// Detach disarms automatic shutdown without releasing the native handle in
// v0.8+, so detachMSBSandbox follows Detach with Close to avoid leaking the
// native registration. A fresh bounded context prevents caller cancellation
// from skipping cleanup.
type msbDetachable interface {
	Detach(context.Context) error
	Close() error
}

func detachMSBSandbox(sb msbDetachable) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sb.Detach(ctx); err != nil {
		return err
	}
	return sb.Close()
}

func (sdkMSBClient) Start(ctx context.Context, name string) error {
	sb, err := msb.StartSandboxDetached(ctx, name)
	if err != nil {
		return err
	}
	return detachMSBSandbox(sb)
}

// msbNextStartOptions builds the next-boot refresh for an existing sandbox.
// Every binding is re-registered as a host env reference ({"kind":"env",
// "var":...}): the raw value is never persisted, and the reference is
// re-resolved from the codebox process environment at apply/boot time, so a
// rotated credential is picked up on the next boot without any value crossing
// the persisted config.
//
// EnvRemove names every managed guest variable: it scrubs a raw value an
// earlier version may have persisted in the guest environment (the secret
// registration for the same name coexists with it, as it always has).
// SecretsRemove names the managed variables absent from the desired set: the
// SDK modification is a patch, so a registration persisted by an earlier
// apply survives unless it is named explicitly.
func msbNextStartOptions(env map[string]string, bindings []msbSecretBinding, previouslyApplied []string) msb.ModifyOptions {
	opts := msb.ModifyOptions{
		Env:           env,
		EnvRemove:     allBindingGuestEnvs(),
		Secrets:       make(map[string]msb.SecretModifySpec, len(bindings)),
		SecretsRemove: staleBindingGuestEnvs(bindings, previouslyApplied),
		Policy:        msb.ModificationPolicyNextStart,
	}
	for _, b := range bindings {
		opts.Secrets[b.GuestEnv] = msb.SecretModifySpec{
			Env:                 b.HostEnv,
			Placeholder:         b.Placeholder,
			AllowedHosts:        b.AllowHosts,
			AllowPlaceholderFor: b.AllowPlaceholderFor,
		}
	}
	return opts
}

func (sdkMSBClient) ModifyNextStart(ctx context.Context, name string, env map[string]string, bindings []msbSecretBinding, previouslyApplied []string) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	_, err = h.Modify(ctx, msbNextStartOptions(env, bindings, previouslyApplied))
	return err
}

// msbRotateLiveOptions re-registers each binding as a host env reference with
// the NoRestart policy: the only secret change the runtime applies to a
// running sandbox. The create path uses it to replace the bootstrap sentinel
// before the start script runs.
func msbRotateLiveOptions(bindings []msbSecretBinding) msb.ModifyOptions {
	opts := msb.ModifyOptions{
		Secrets: make(map[string]msb.SecretModifySpec, len(bindings)),
		Policy:  msb.ModificationPolicyNoRestart,
	}
	for _, b := range bindings {
		opts.Secrets[b.GuestEnv] = msb.SecretModifySpec{
			Env:                 b.HostEnv,
			Placeholder:         b.Placeholder,
			AllowedHosts:        b.AllowHosts,
			AllowPlaceholderFor: b.AllowPlaceholderFor,
		}
	}
	return opts
}

// staleBindingGuestEnvs lists the guest variables whose proxy registration
// must be dropped: the registered built-ins absent from the desired set, plus
// the project-secret variables that were applied on an earlier run and are not
// in the desired set now. The SDK modification is a patch: omitting a name
// never removes it, so a registration persisted by an earlier apply survives
// every later refresh unless it is named explicitly. Without this, an optional
// binding whose approval is lifted (bindings.json deleted, unreadable, or
// revoked) would keep its proxy registration — and therefore its credential —
// through the next refresh and restart, which is exactly the state the
// per-project approval exists to prevent.
//
// previouslyApplied carries the project-secret guest variables recorded as
// applied on the last run. They cannot be derived from the registry because
// they are project data, so the caller supplies the persisted record.
func staleBindingGuestEnvs(bindings []msbSecretBinding, previouslyApplied []string) []string {
	desired := make(map[string]bool, len(bindings))
	for _, b := range bindings {
		desired[b.GuestEnv] = true
	}
	seen := map[string]bool{}
	var stale []string
	add := func(env string) {
		if env == "" || desired[env] || seen[env] {
			return
		}
		seen[env] = true
		stale = append(stale, env)
	}
	for _, env := range AllProviderAPIKeyEnvs() {
		add(env)
	}
	// Scrub any legacy proxy registration left over from before the provider
	// rename so upgraded sandboxes drop it on next start.
	add(legacyPreProxyAPIKeyEnv)
	for _, b := range msbSecretBindings() {
		add(b.GuestEnv)
	}
	for _, env := range previouslyApplied {
		add(env)
	}
	sort.Strings(stale)
	return stale
}

// allBindingGuestEnvs lists every managed guest variable name, in registry
// order, including legacy pre-rename env markers that must still be scrubbed
// on next start.
func allBindingGuestEnvs() []string {
	registered := msbSecretBindings()
	out := make([]string, 0, len(registered)+len(AllProviderAPIKeyEnvs())+1)
	seen := map[string]bool{}
	for _, env := range AllProviderAPIKeyEnvs() {
		if !seen[env] {
			seen[env] = true
			out = append(out, env)
		}
	}
	if !seen[legacyPreProxyAPIKeyEnv] {
		seen[legacyPreProxyAPIKeyEnv] = true
		out = append(out, legacyPreProxyAPIKeyEnv)
	}
	for _, b := range registered {
		if !seen[b.GuestEnv] {
			seen[b.GuestEnv] = true
			out = append(out, b.GuestEnv)
		}
	}
	return out
}

func (sdkMSBClient) RotateSecretsLive(ctx context.Context, name string, bindings []msbSecretBinding) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	_, err = h.Modify(ctx, msbRotateLiveOptions(bindings))
	return err
}

// msbRemoveSecretsOptions drops the proxy registrations for guestEnvs. Live
// (running sandbox, NoRestart) the registration goes away immediately but the
// guest process keeps its environment — the placeholder variable dangles
// until restart, which the caller must warn about. On a stopped sandbox the
// removal is persisted for the next boot and the placeholder's variable is
// scrubbed too.
func msbRemoveSecretsOptions(guestEnvs []string, live bool) msb.ModifyOptions {
	opts := msb.ModifyOptions{SecretsRemove: guestEnvs}
	if live {
		opts.Policy = msb.ModificationPolicyNoRestart
	} else {
		opts.Policy = msb.ModificationPolicyNextStart
		opts.EnvRemove = guestEnvs
	}
	return opts
}

func (sdkMSBClient) RemoveSecrets(ctx context.Context, name string, guestEnvs []string, live bool) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	_, err = h.Modify(ctx, msbRemoveSecretsOptions(guestEnvs, live))
	return err
}

type msbConnectable interface {
	Status(context.Context) (msb.SandboxStatus, error)
	Close() error
}

// verifyConnectedMSBSandbox enforces that a retrieved handle targets an
// already-running sandbox before returning it for exec/fs/attach. In SDK v0.8+,
// calling guest operations directly on a stopped Sandbox auto-starts it without
// codebox's secret transport setup and would make Close() stop the VM on return.
func verifyConnectedMSBSandbox(ctx context.Context, name string, sb msbConnectable) error {
	status, err := sb.Status(ctx)
	if err != nil {
		_ = sb.Close()
		return err
	}
	if status != msb.SandboxStatusRunning && status != msb.SandboxStatusDraining {
		_ = sb.Close()
		return &msb.Error{
			Kind:    msb.ErrSandboxNotRunning,
			Message: fmt.Sprintf("la sandbox %q n'est pas en cours d'exécution (état : %s)", name, status),
		}
	}
	return nil
}

func connectMSBSandbox(ctx context.Context, name string) (*msb.Sandbox, error) {
	sb, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := verifyConnectedMSBSandbox(ctx, name, sb); err != nil {
		return nil, err
	}
	return sb, nil
}

func (sdkMSBClient) Exec(ctx context.Context, name, command string) (code int, stderr string, err error) {
	sb, err := connectMSBSandbox(ctx, name)
	if err != nil {
		return 0, "", err
	}
	// Connecting to an already-running sandbox acquires no shutdown ownership,
	// so Close only releases the native handle and does not stop the VM.
	defer func() { err = errors.Join(err, sb.Close()) }()
	out, err := sb.Shell(ctx, command)
	if err != nil {
		return 0, "", err
	}
	return out.ExitCode(), out.Stderr(), nil
}

func (sdkMSBClient) ExecCapture(ctx context.Context, name, command string) (stdout, stderr string, code int, err error) {
	sb, err := connectMSBSandbox(ctx, name)
	if err != nil {
		return "", "", 0, err
	}
	defer func() { err = errors.Join(err, sb.Close()) }()
	out, err := sb.Shell(ctx, command)
	if err != nil {
		return "", "", 0, err
	}
	return out.Stdout(), out.Stderr(), out.ExitCode(), nil
}

// ExecCaptureStdin runs a shell command with stdin supplied from the host and
// returns its stdout, stderr and exit code.
//
// The data is written to the exec session's stdin pipe, never interpolated into
// the command: the runtime records exec argv in its own log, so a
// secret-derived value has to travel out of band. The sink is closed before
// draining so a guest command that reads to end-of-input sees the end.
func (sdkMSBClient) ExecCaptureStdin(ctx context.Context, name, command string, stdin []byte) (stdout, stderr string, code int, err error) {
	sb, err := connectMSBSandbox(ctx, name)
	if err != nil {
		return "", "", 0, err
	}
	defer func() { err = errors.Join(err, sb.Close()) }()
	h, err := sb.ShellStream(ctx, command, msb.WithExecStdinPipe(), msb.WithExecTimeout(execStdinTimeout))
	if err != nil {
		return "", "", 0, err
	}
	defer func() { err = errors.Join(err, h.Close()) }()
	sink := h.TakeStdin()
	if sink == nil {
		return "", "", 0, errors.New("la session d'exécution n'a pas fourni de tube stdin")
	}
	if _, err := sink.Write(stdin); err != nil {
		_ = sink.Close()
		return "", "", 0, fmt.Errorf("écriture sur l'entrée standard de la commande dans la sandbox : %w", err)
	}
	if err := sink.Close(); err != nil {
		return "", "", 0, fmt.Errorf("fermeture de l'entrée standard de la commande dans la sandbox : %w", err)
	}
	out, err := h.Collect(ctx)
	if err != nil {
		return "", "", 0, err
	}
	return out.Stdout(), out.Stderr(), out.ExitCode(), nil
}

// execStdinTimeout bounds a stdin-fed exec so a guest command that never reads
// its input cannot hang a start forever.
const execStdinTimeout = 60 * time.Second

func (sdkMSBClient) Stop(ctx context.Context, name string) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	return h.Stop(ctx, msb.WithStopTimeout(3*time.Second))
}

func (sdkMSBClient) Remove(ctx context.Context, name string) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	// Destroy handles running and stopped sandboxes and binds removal to the
	// identity just retrieved, refusing to remove a same-name replacement.
	return h.Destroy(ctx, msb.WithDestroyForce())
}

// persistedMounts mirrors how the runtime stores a sandbox's mounts in the
// persisted config document. The SDK's typed SandboxConfig cannot see them:
// its Volumes map decodes as nil for a sandbox created with spec mounts
// (verified against a live handle — same blind spot as the spec env, see
// persistedGuestEnv), so the raw document is the only readable source.
type persistedMounts struct {
	Mounts []persistedMount `json:"mounts"`
}

// persistedMount is one entry of the persisted mounts section.
type persistedMount struct {
	Type  string `json:"type"`
	Host  string `json:"host"`
	Guest string `json:"guest"`
	// Every remaining field that can carry a host source, in any spelling
	// the runtime's two serializers are known to use: the persisted
	// document writes host/name/disk, while the FFI create-and-restore
	// wire shape writes bind/named (internal/ffi MountSpec). A source
	// key that is not parsed is a host path the provenance check cannot
	// see, which is the one failure this model must not have.
	Name   string `json:"name"`
	Disk   string `json:"disk"`
	Bind   string `json:"bind"`
	Named  string `json:"named"`
	Source string `json:"source"`
	Path   string `json:"path"`
	// Owned is the selector the create path emits for owned storage
	// ("dir"/"disk"), as opposed to the persisted document's
	// {"type":"Owned"}.
	Owned string `json:"owned"`
}

// hasHostSource reports whether the entry names a host-backed source, in any
// spelling the runtime is known to write. Named volumes and disks count: they
// are not owned storage, and treating them as sealed would be a silent
// widening of what the guard accepts.
func (m persistedMount) hasHostSource() bool {
	return m.bindSource() != "" || m.Name != "" || m.Disk != "" || m.Named != ""
}

// bindSource returns the host directory this entry binds, whichever spelling
// carries it, so a refusal can name the path instead of describing it
// abstractly.
func (m persistedMount) bindSource() string {
	for _, s := range []string{m.Host, m.Bind, m.Source, m.Path} {
		if s != "" {
			return s
		}
	}
	return ""
}

// unwrapPersistedConfigSpec extracts the local persisted SandboxSpec JSON from
// ConfigJSON. Microsandbox v0.8+ wraps the persisted spec in a
// SandboxConfigInspection envelope ({"kind":"local","name":...,"spec":{...},
// "unavailable":[...],"redacted":[...]}), while older snapshots and create-path
// wire shapes carry the spec fields at the top level.
//
// Non-local inspection envelopes (such as "remote", which redacts mount sources
// and secret sources) and malformed/missing spec payloads fail closed so
// callers never mistake a redacted view for a sealed workspace or an empty
// secret list.
func unwrapPersistedConfigSpec(configJSON string) (json.RawMessage, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(configJSON), &envelope); err != nil {
		return nil, err
	}
	if envelope == nil {
		return nil, errors.New("document JSON vide")
	}
	kindRaw, hasKind := envelope["kind"]
	specRaw, hasSpec := envelope["spec"]
	if !hasKind && !hasSpec {
		return json.RawMessage(configJSON), nil
	}
	if !hasKind || !hasSpec {
		return nil, errors.New("enveloppe d'inspection de configuration incomplète")
	}
	var kind string
	if err := json.Unmarshal(kindRaw, &kind); err != nil {
		return nil, fmt.Errorf("type d'inspection de configuration invalide : %w", err)
	}
	if kind != "local" {
		return nil, fmt.Errorf("type d'inspection de configuration non pris en charge : %q", kind)
	}
	var specObj map[string]json.RawMessage
	if err := json.Unmarshal(specRaw, &specObj); err != nil || specObj == nil {
		return nil, errors.New("spécification d'inspection de configuration invalide")
	}
	return specRaw, nil
}

// parseWorkspaceMount returns the host path bound at the guest path, or ""
// when the document carries no such mount.
//
// The type comparison is case-insensitive for the same reason the owned side
// is: the serializer has emitted different spellings across versions, and a
// missed bind mount here would read as "no host workspace" — the one answer
// that must never be produced by accident.
func parseWorkspaceMount(configJSON, guestPath string) (string, error) {
	specJSON, err := unwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return "", fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	var raw persistedMounts
	if err := json.Unmarshal(specJSON, &raw); err != nil {
		return "", fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	for _, m := range raw.Mounts {
		if m.Guest == guestPath && (m.Type == "" || strings.EqualFold(m.Type, "Bind")) {
			return m.bindSource(), nil
		}
	}
	return "", nil
}

// parseOwnedWorkspace reports whether the document mounts guestPath as owned
// storage (no host source). A bind mount and an owned volume are mutually
// exclusive at the same guest path, so this answers the provenance question
// the sealed model needs: "does this guest have a host-mounted workspace?".
//
// Owned storage is recognized only by positive evidence, in either spelling
// the runtime uses: {"type":"Owned"} in the persisted document, or
// {"owned":"dir"} on the create path (pinned by the SDK's
// TestOwnedMountWireShape). An entry with no type and no source is ambiguous
// and must be refused; the live persisted config confirms that an owned mount
// carries type:"Owned".
//
// Everything else is refused, which is the direction that matters. A host
// source is refused in every spelling known to either serializer, including
// the FFI wire shape {"bind":"/host/dir"} that carries no "type" at all; a
// host-backed kind (bind, named, disk) is refused even when its source field
// is empty; and an unrecognized non-empty type is refused rather than assumed
// owned, because a future host-backed kind must not be read as sealed.
//
// The asymmetry is deliberate: reading an unrecognized shape as "not owned"
// costs an actionable refusal (recreate the instance), while reading a
// host-backed shape as owned costs the host checkout — every untracked
// secret in it included. Confidentiality wins over convenience here.
func parseOwnedWorkspace(configJSON, guestPath string) (bool, error) {
	specJSON, err := unwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return false, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	var raw persistedMounts
	if err := json.Unmarshal(specJSON, &raw); err != nil {
		return false, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	for _, m := range raw.Mounts {
		if m.Guest != guestPath {
			continue
		}
		if m.hasHostSource() {
			return false, nil
		}
		switch {
		case strings.EqualFold(m.Type, "Owned"):
			return true, nil
		case m.Type == "" && (m.Owned == "dir" || m.Owned == "disk"):
			// The create-path wire form uses an explicit owned selector
			// instead of a type field. These are the SDK's only valid owned
			// kinds; an unknown selector or conflicting non-owned type is
			// refused below.
			return true, nil
		default:
			// A known host-backed kind (bind/named/disk), or a kind this
			// build does not recognize. Both are refused.
			return false, nil
		}
	}
	return false, nil
}

// parseServerPortForwarded checks the persisted network port map rather than
// the requested spec: an existing sandbox keeps the mapping it was created
// with. Either side of a mapping to DefaultPort is enough to expose the
// OpenCode server to the host.
//
// ConfigJSON normalizes the request-side port map into an array of
// {host_port, guest_port} entries; parse this persisted shape, not the SDK
// option shape.
func parseServerPortForwarded(configJSON string) (bool, error) {
	specJSON, err := unwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return false, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	var raw struct {
		Network *struct {
			Ports *[]struct {
				HostPort  uint16 `json:"host_port"`
				GuestPort uint16 `json:"guest_port"`
			} `json:"ports"`
		} `json:"network"`
	}
	if err := json.Unmarshal(specJSON, &raw); err != nil {
		return false, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	if raw.Network == nil || raw.Network.Ports == nil {
		return false, fmt.Errorf("la configuration persistée de la sandbox n'a pas de liste de ports réseau lisible")
	}
	for _, port := range *raw.Network.Ports {
		if port.HostPort == DefaultPort || port.GuestPort == DefaultPort {
			return true, nil
		}
	}
	return false, nil
}

// parseAppliedPortMappings returns the port mappings the sandbox was created
// with, from the same persisted network port list parseServerPortForwarded
// reads. Mappings changed in the project manifest only apply on recreate, so
// this list is the authority for which host forwards exist right now.
func parseAppliedPortMappings(configJSON string) ([]PortMapping, error) {
	specJSON, err := unwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return nil, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	var raw struct {
		Network *struct {
			Ports *[]struct {
				HostPort  uint16 `json:"host_port"`
				GuestPort uint16 `json:"guest_port"`
			} `json:"ports"`
		} `json:"network"`
	}
	if err := json.Unmarshal(specJSON, &raw); err != nil {
		return nil, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	if raw.Network == nil || raw.Network.Ports == nil {
		return nil, fmt.Errorf("la configuration persistée de la sandbox n'a pas de liste de ports réseau lisible")
	}
	mappings := make([]PortMapping, 0, len(*raw.Network.Ports))
	for _, port := range *raw.Network.Ports {
		mappings = append(mappings, PortMapping{Host: port.HostPort, Guest: port.GuestPort})
	}
	return mappings, nil
}

// AppliedPortMappings reports the port mappings the running sandbox was
// created with, read from its persisted configuration.
func (sdkMSBClient) AppliedPortMappings(ctx context.Context, name string) ([]PortMapping, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = h.Close() }()
	raw, err := h.ConfigJSON(ctx)
	if err != nil {
		return nil, err
	}
	return parseAppliedPortMappings(raw)
}

func (sdkMSBClient) WorkspaceMount(ctx context.Context, name string) (string, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return "", err
	}
	defer func() { _ = h.Close() }()
	raw, err := h.ConfigJSON(ctx)
	if err != nil {
		return "", err
	}
	return parseWorkspaceMount(raw, msbGuestWorkspace)
}

// WorkspaceOwned reports whether the sandbox's /workspace is an owned volume
// (the sealed model) rather than a host bind mount. It reads the persisted
// sandbox configuration, which is the authority for what the guest can
// actually reach — not codebox's own spec.
func (sdkMSBClient) WorkspaceOwned(ctx context.Context, name string) (bool, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return false, err
	}
	defer func() { _ = h.Close() }()
	raw, err := h.ConfigJSON(ctx)
	if err != nil {
		return false, err
	}
	return parseOwnedWorkspace(raw, msbGuestWorkspace)
}

// ServerPortForwarded reports whether the persisted sandbox config exposes
// OpenCode's backend server port to the host.
func (sdkMSBClient) ServerPortForwarded(ctx context.Context, name string) (bool, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return false, err
	}
	defer func() { _ = h.Close() }()
	raw, err := h.ConfigJSON(ctx)
	if err != nil {
		return false, err
	}
	return parseServerPortForwarded(raw)
}

// WriteFile writes data to a file inside the running sandbox, creating it.
//
// This is the host->guest transfer channel (P22). It is deliberately the only
// way bytes cross into the guest: the caller writes files resolved by the
// transfer filter, one payload at a time, instead of handing the runtime a
// host directory to copy. CopyFromHost exists in the SDK and is NOT used
// here, because it would move a tree without the filter seeing each file.
func (sdkMSBClient) WriteFile(ctx context.Context, name, guestPath string, data []byte) error {
	sb, err := connectMSBSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = sb.Close() }()
	return sb.FS().Write(ctx, guestPath, data)
}

func startScriptFromConfig(cfg *msb.SandboxConfigInspection) (string, error) {
	if cfg == nil {
		return "", errors.New("configuration d'inspection de la sandbox absente")
	}
	if cfg.Kind != "local" {
		return "", fmt.Errorf("type d'inspection de configuration non pris en charge : %q", cfg.Kind)
	}
	return cfg.Spec.Runtime.Scripts["start"], nil
}

func (sdkMSBClient) StartScript(ctx context.Context, name string) (string, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return "", err
	}
	defer func() { _ = h.Close() }()
	cfg, err := h.Config(ctx)
	if err != nil {
		return "", err
	}
	return startScriptFromConfig(cfg)
}

// persistedGuestEnv mirrors how the runtime stores a sandbox's guest
// environment. In v0.8+, ConfigJSON wraps the persisted SandboxSpec under
// {"kind":"local","spec":{...}} and the spec's env field is a list of
// {key, value} entries.
//
// The representation is stable across releases: the runtime's catalog encoder
// lists config.env among the collections that "have the same representation in
// every supported release" (sdk/rust/lib/db/encoding.rs), so this holds for
// sandboxes written by older builds as well. A document whose env is shaped
// differently does not decode into the slice below and surfaces as an error,
// which the caller treats as a refusal.
type persistedGuestEnv struct {
	Env []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"env"`
}

func parseGuestEnv(configJSON string) (map[string]string, error) {
	specJSON, err := unwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return nil, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	var raw persistedGuestEnv
	if err := json.Unmarshal(specJSON, &raw); err != nil {
		return nil, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	env := make(map[string]string, len(raw.Env))
	for _, entry := range raw.Env {
		env[entry.Key] = entry.Value
	}
	return env, nil
}

// persistedSecretSource is the part of a persisted secret registration the
// recovery path needs: the host transport variable an env-reference secret
// resolves from. The typed SandboxConfig does not decode secret registrations
// (its Secrets field stays empty; see SecretEntry), so recovery reads the raw
// persisted document instead, exactly as it does for the guest env.
type persistedSecretSource struct {
	Kind string `json:"kind"`
	Var  string `json:"var"`
}

// persistedSecretRef is one env-reference secret registration read back from the
// persisted sandbox document. Recovery needs the host transport variable plus the
// destination allowlist and placeholder that were fixed at creation, so it can
// prove the registration is still compatible with the current approval before
// republishing a credential. The typed SandboxConfig does not decode secret
// registrations (its Secrets field stays empty; see SecretEntry), so these are
// read from the raw persisted document, exactly as for the guest env.
type persistedSecretRef struct {
	// HostEnv is the host transport variable (CODEBOX_HOST_*) the env
	// reference resolves from.
	HostEnv string
	// AllowedHosts is the destination allowlist fixed at creation. A project
	// secret always persists a non-empty list; a nil/empty list on a registration
	// that must have one is missing metadata and is treated conservatively.
	AllowedHosts []string
	// Placeholder is the guest-visible marker fixed at creation. A nil pointer
	// distinguishes "no placeholder persisted" from an empty string, so recovery
	// can fail closed when a registration that must carry one does not.
	Placeholder *string
}

// parsePersistedEnvRefSecrets extracts the unique env-reference secret
// registrations (source kind "env") from the sandbox's persisted document,
// preserving the destination allowlist and placeholder that were fixed at
// creation. These are the bindings the sandbox was created with, which is why
// recovery republishes them even when the current provider configuration selects
// different platforms. A document with no secrets, or none of kind "env", yields
// an empty result (no error).
//
// Three shape details follow the runtime's own persisted format and are easy to
// get wrong; all three are pinned by
// TestParsePersistedEnvRefSecretsReadsTheRuntimeDocumentShape:
//
//   - Secret policy lives under network.secrets.secrets, not at the top level.
//   - An allowlist entry is a tagged host pattern ({"exact":"api.example.com"},
//     {"wildcard":"*.openai.com"}, or the bare string "any"), not a plain
//     hostname. Reading them into []string fails the whole decode, which would
//     turn every sandbox with a secret into a recovery refusal.
//   - The placeholder is a required string in the persisted record, so its
//     absence is missing metadata rather than an empty placeholder. It is read
//     through a pointer to keep "absent" distinguishable from "".
func parsePersistedEnvRefSecrets(configJSON string) ([]persistedSecretRef, error) {
	specJSON, err := unwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return nil, fmt.Errorf("décodage des secrets persistés de la sandbox : %w", err)
	}
	var raw struct {
		Network struct {
			Secrets struct {
				Secrets []struct {
					EnvVar       string                 `json:"env_var"`
					Source       persistedSecretSource  `json:"source"`
					Placeholder  *string                `json:"placeholder"`
					AllowedHosts []persistedHostPattern `json:"allowed_hosts"`
				} `json:"secrets"`
			} `json:"secrets"`
		} `json:"network"`
	}
	if err := json.Unmarshal(specJSON, &raw); err != nil {
		return nil, fmt.Errorf("décodage des secrets persistés de la sandbox : %w", err)
	}
	seen := make(map[string]struct{}, len(raw.Network.Secrets.Secrets))
	var out []persistedSecretRef
	for _, s := range raw.Network.Secrets.Secrets {
		if s.Source.Kind != "env" || s.Source.Var == "" {
			continue
		}
		if _, ok := seen[s.Source.Var]; ok {
			continue
		}
		seen[s.Source.Var] = struct{}{}
		allowed := make([]string, 0, len(s.AllowedHosts))
		for _, p := range s.AllowedHosts {
			if host := p.host(); host != "" {
				allowed = append(allowed, host)
			}
		}
		out = append(out, persistedSecretRef{
			HostEnv:      s.Source.Var,
			AllowedHosts: allowed,
			Placeholder:  s.Placeholder,
		})
	}
	return out, nil
}

// persistedHostPattern is one entry of a persisted destination allowlist. The
// runtime serializes HostPattern as an externally tagged enum: an exact hostname
// is {"exact":"api.example.com"}, a wildcard is {"wildcard":"*.openai.com"}, and
// the catch-all unit variant is the bare string "any". All three must decode or
// the whole registration is unreadable, so this accepts both the object and the
// string spelling.
//
// The catch-all is reported as hostAny rather than dropped: it cannot be proven
// compatible with a concrete approval, and silently discarding it would make an
// unrestricted allowlist look like a narrow one.
type persistedHostPattern struct {
	Exact    string `json:"exact"`
	Wildcard string `json:"wildcard"`
}

// hostAny is the sentinel reported for the runtime's catch-all host variant. It
// never equals a concrete hostname, so a subset check against real destinations
// refuses it instead of treating it as a match.
const hostAny = "*"

func (p *persistedHostPattern) UnmarshalJSON(data []byte) error {
	var obj struct {
		Exact    string `json:"exact"`
		Wildcard string `json:"wildcard"`
	}
	if err := json.Unmarshal(data, &obj); err == nil {
		p.Exact, p.Wildcard = obj.Exact, obj.Wildcard
		return nil
	}
	var unit string
	if err := json.Unmarshal(data, &unit); err != nil {
		return fmt.Errorf("décodage du motif d'hôte persisté : %w", err)
	}
	if unit == "any" {
		p.Exact = hostAny
		return nil
	}
	return fmt.Errorf("décodage du motif d'hôte persisté : variante non reconnue %q", unit)
}

func (p persistedHostPattern) host() string {
	if p.Exact != "" {
		return p.Exact
	}
	return p.Wildcard
}

// persistedConfigReader is the part of an SDK sandbox handle the guest-env
// reader needs. Naming it keeps the reader verifiable without a live sandbox:
// the real handle's ConfigJSON carries the persisted SandboxConfigInspection
// document.
type persistedConfigReader interface {
	ConfigJSON(context.Context) (string, error)
}

func guestEnvFromHandle(ctx context.Context, h persistedConfigReader) (map[string]string, error) {
	raw, err := h.ConfigJSON(ctx)
	if err != nil {
		return nil, err
	}
	return parseGuestEnv(raw)
}

func persistedSecretRefsFromHandle(ctx context.Context, h persistedConfigReader) ([]persistedSecretRef, error) {
	raw, err := h.ConfigJSON(ctx)
	if err != nil {
		return nil, err
	}
	return parsePersistedEnvRefSecrets(raw)
}

// Env returns the persisted guest environment. Earlier versions stored the
// real provider API key here in isolation full, so it is read back to detect
// sandboxes that must be recreated rather than booted with a plaintext key.
func (sdkMSBClient) Env(ctx context.Context, name string) (map[string]string, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = h.Close() }()
	return guestEnvFromHandle(ctx, h)
}

// PersistedSecretRefs returns the env-reference secret registrations the
// sandbox's persisted document carries, with the destination allowlist and
// placeholder fixed at creation. They are the bindings the sandbox was created
// with, which recovery must republish at boot even when the current
// configuration selects different providers. An error means the persisted
// document could not be inspected, which the caller treats as a refusal rather
// than as an empty reference list.
func (sdkMSBClient) PersistedSecretRefs(ctx context.Context, name string) ([]persistedSecretRef, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = h.Close() }()
	return persistedSecretRefsFromHandle(ctx, h)
}

func (sdkMSBClient) Shell(name string) (err error) {
	ctx := context.Background()
	sb, err := connectMSBSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, sb.Close()) }()
	code, err := sb.Attach(ctx, "/bin/bash")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("le shell de la sandbox s'est terminé avec le code %d", code)
	}
	return nil
}

// AttachInteractive runs cmd with args interactively in the sandbox with cwd
// as the working directory, blocking until it exits. It is the isolation-full
// TUI channel; the host terminal is passed through by the SDK attach stream.
func (sdkMSBClient) AttachInteractive(ctx context.Context, name, cmd string, args []string, cwd string) (int, error) {
	sb, err := connectMSBSandbox(ctx, name)
	if err != nil {
		return 0, err
	}
	defer func() { _ = sb.Close() }()
	return sb.AttachWith(ctx, cmd, args, msb.WithAttachCwd(cwd))
}

// ExecStream starts a non-TTY process with piped stdin for ACP. The returned
// wrapper owns both the exec handle and its sandbox connection until Close.
func (sdkMSBClient) ExecStream(ctx context.Context, name, command string, args []string, cwd string) (msbACPStream, error) {
	sb, err := connectMSBSandbox(ctx, name)
	if err != nil {
		return nil, err
	}
	handle, err := sb.ExecStream(
		ctx,
		command,
		args,
		msb.WithExecCwd(cwd),
		msb.WithExecStdinPipe(),
		msb.WithExecTTY(false),
	)
	if err != nil {
		return nil, errors.Join(err, sb.Close())
	}
	return &sdkMSBACPStream{sandbox: sb, handle: handle}, nil
}

type sdkMSBACPStream struct {
	sandbox *msb.Sandbox
	handle  *msb.ExecHandle
}

func (s *sdkMSBACPStream) TakeStdin() io.WriteCloser {
	sink := s.handle.TakeStdin()
	if sink == nil {
		return nil
	}
	return sink
}

func (s *sdkMSBACPStream) Recv(ctx context.Context) (*msb.ExecEvent, error) {
	return s.handle.Recv(ctx)
}

func (s *sdkMSBACPStream) Kill(ctx context.Context) error {
	return s.handle.Kill(ctx)
}

func (s *sdkMSBACPStream) Close() error {
	return errors.Join(s.handle.Close(), s.sandbox.Close())
}
