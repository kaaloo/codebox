package microsandbox

import (
	"context"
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
	"sync"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/internal/rtutil"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

const (
	execStdinTimeout = 60 * time.Second
	detachTimeout    = 10 * time.Second
	stopTimeout      = 3 * time.Second
	rootDiskMiB      = 8 * 1024
)

// SDKClient implements Client directly over the embedded Microsandbox Go SDK.
type SDKClient struct {
	// EnsureInstalledFn optionally installs and verifies the managed
	// Microsandbox runtime before falling back to SDK runtime resolution.
	EnsureInstalledFn func(ctx context.Context) error
	// ValidateInstalledFn performs read-only provenance, pair, and version
	// validation before Doctor executes the host msb binary. Doctor fails
	// closed when unset or when validation fails.
	ValidateInstalledFn func(ctx context.Context) error
}

var _ Client = SDKClient{}

func (c SDKClient) EnsureInstalled(ctx context.Context) error {
	if c.EnsureInstalledFn != nil {
		return c.EnsureInstalledFn(ctx)
	}
	if _, err := msb.ResolveRuntime(msb.RuntimeConfig{}); err != nil {
		return fmt.Errorf("le runtime Microsandbox n'est pas installé ou résolvable : %w", err)
	}
	return nil
}

func (c SDKClient) Doctor(ctx context.Context) (string, error) {
	if c.ValidateInstalledFn == nil {
		return "", errors.New("le validateur d'intégrité du runtime Microsandbox n'est pas configuré ; exécution refusée par défaut")
	}
	if err := c.ValidateInstalledFn(ctx); err != nil {
		return "", err
	}
	path, err := msbRuntimeBinary()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return "", errors.New("le runtime Microsandbox n'est pas installé ; lancez 'codebox start --runtime microsandbox' pour l'installer")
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

func msbRuntimeBinary() (string, error) {
	if path := os.Getenv("MSB_PATH"); path != "" {
		return path, nil
	}
	home := os.Getenv("MSB_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("résolution du répertoire personnel : %w", err)
		}
		home = filepath.Join(userHome, ".microsandbox")
	}
	name := "msb"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(home, "bin", name), nil
}

func (SDKClient) Lookup(ctx context.Context, name string) (SandboxInfo, bool, error) {
	h, err := msb.GetSandbox(ctx, name)
	if msb.IsKind(err, msb.ErrSandboxNotFound) {
		return SandboxInfo{}, false, nil
	}
	if err != nil {
		return SandboxInfo{}, false, err
	}
	defer func() { _ = h.Close() }()
	status, err := h.Status(ctx)
	if err != nil {
		return SandboxInfo{}, false, err
	}
	return SandboxInfo{Name: h.Name(), Status: string(status)}, true, nil
}

func (SDKClient) List(ctx context.Context) ([]SandboxInfo, error) {
	var out []SandboxInfo
	cursor := ""
	for {
		opts := []msb.SandboxListOption{msb.WithListLabels(map[string]string{ManagedLabel: "true"})}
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
			out = append(out, SandboxInfo{Name: h.Name(), Status: string(status)})
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			return out, nil
		}
		cursor = *page.NextCursor
	}
}

// BuildCreateOptions converts a non-secret SandboxSpec into Microsandbox SDK
// SandboxOptions. Exported for pure unit testing without booting a microVM.
func BuildCreateOptions(spec SandboxSpec) []msb.SandboxOption {
	secrets := make([]msb.SecretEntry, 0, len(spec.Bindings))
	for _, b := range spec.Bindings {
		secrets = append(secrets, msb.Secret.Env(b.GuestEnv, SecretBootstrapSentinel, msb.SecretEnvOptions{
			Allow:               b.AllowHosts,
			AllowPlaceholderFor: b.AllowPlaceholderFor,
			Placeholder:         b.Placeholder,
		}))
	}
	cpus, memoryMB := spec.CPUs, spec.MemoryMB
	if cpus <= 0 {
		cpus = DefaultCPUs
	}
	if memoryMB <= 0 {
		memoryMB = DefaultMemoryMB
	}
	return []msb.SandboxOption{
		msb.WithImage(spec.Image),
		msb.WithCPUs(uint8(cpus)),
		msb.WithMemory(uint32(memoryMB)),
		msb.WithWorkdir(GuestWorkspacePath),
		msb.WithShell("/bin/sh"),
		msb.WithEntrypoint("/bin/sh", "-c"),
		msb.WithCmd("exec " + GuestEntrypoint),
		msb.WithDetached(),
		msb.WithRootDisk(msb.RootDisk.Managed(rootDiskMiB)),
		msb.WithEnv(spec.Env),
		msb.WithMounts(workspaceMounts(spec.SealedWorkspace)),
		msb.WithNetwork(BuildNetworkConfig(spec.NetworkMode, spec.AllowedDestinations, effectiveLocalModelPorts(spec.LocalModelPort, spec.LocalModelPorts), spec.DNSNameservers)),
		msb.WithPortBindings(buildPortBindings(spec.Ports, spec.PortsConfigured, spec.Isolation, spec.BackendPort)...),
		msb.WithSecrets(secrets...),
		msb.WithScripts(map[string]string{"start": spec.StartScript}),
		msb.WithLabel(ManagedLabel, "true"),
	}
}

func workspaceMounts(sealed bool) map[string]msb.MountConfig {
	if !sealed {
		return map[string]msb.MountConfig{}
	}
	return map[string]msb.MountConfig{
		GuestWorkspacePath: msb.Mount.Owned(msb.OwnedVolumeOptions{Kind: msb.VolumeKindDir}),
	}
}

func buildPortBindings(configured []plugin.PortMapping, portsConfigured bool, iso plugin.Isolation, backendPort uint16) []msb.PortBinding {
	bindings := make([]msb.PortBinding, 0, len(configured)+1)
	if iso == plugin.IsolationBackend {
		bp := rtutil.EffectiveBackendPort(int(backendPort))
		bindings = append(bindings, msb.PortBinding{Bind: "127.0.0.1", HostPort: bp, GuestPort: bp})
	}
	if portsConfigured {
		for _, port := range configured {
			bindings = append(bindings, msb.PortBinding{Bind: "127.0.0.1", HostPort: port.Host, GuestPort: port.Guest})
		}
	}
	return bindings
}

// BuildNetworkConfig renders the Microsandbox egress policy for mode,
// allowlisted destinations, optional host loopback ports, and DNS resolvers.
func BuildNetworkConfig(mode plugin.NetworkMode, destinations []plugin.EgressDestination, localModelPorts []int, dnsNameservers []string) *msb.NetworkConfig {
	var cfg *msb.NetworkConfig
	switch mode.Effective() {
	case plugin.NetworkModeOpen:
		cfg = msb.NetworkPolicy.FromProfiles(msb.NetworkProfilePublic)
	default:
		cfg = &msb.NetworkConfig{
			DefaultEgress:  msb.PolicyActionDeny,
			DefaultIngress: msb.PolicyActionAllow,
			Rules:          []msb.PolicyRule{msb.Rule.AllowDNS()},
		}
		combined := destinations
		if mode.Effective() == plugin.NetworkModeRegistries {
			seen := make(map[plugin.EgressDestination]struct{}, len(destinations)+len(curatedRegistryDestinations))
			merged := make([]plugin.EgressDestination, 0, len(destinations)+len(curatedRegistryDestinations))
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
			host, ok := NormalizeAllowedDestinationHost(dest.Host)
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

func detachSandbox(sb *msb.Sandbox) error {
	ctx, cancel := context.WithTimeout(context.Background(), detachTimeout)
	defer cancel()
	if err := sb.Detach(ctx); err != nil {
		return err
	}
	return sb.Close()
}

func (SDKClient) Create(ctx context.Context, spec SandboxSpec) error {
	sb, err := msb.CreateSandbox(ctx, spec.Name, BuildCreateOptions(spec)...)
	if err != nil {
		return err
	}
	return detachSandbox(sb)
}

func (SDKClient) Start(ctx context.Context, name string) error {
	sb, err := msb.StartSandboxDetached(ctx, name)
	if err != nil {
		return err
	}
	return detachSandbox(sb)
}

// BuildNextStartOptions builds a ModificationPolicyNextStart update using host
// env references for all bindings so raw secret values are never persisted.
func BuildNextStartOptions(env map[string]string, envRemove []string, bindings []SecretBindingSpec, secretsRemove []string) msb.ModifyOptions {
	opts := msb.ModifyOptions{
		Env:           env,
		EnvRemove:     envRemove,
		Secrets:       make(map[string]msb.SecretModifySpec, len(bindings)),
		SecretsRemove: secretsRemove,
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

func (SDKClient) ModifyNextStart(ctx context.Context, name string, env map[string]string, envRemove []string, bindings []SecretBindingSpec, secretsRemove []string) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	_, err = h.Modify(ctx, BuildNextStartOptions(env, envRemove, bindings, secretsRemove))
	return err
}

// BuildRotateLiveOptions builds a ModificationPolicyNoRestart update rotating
// bootstrap sentinels to host env references on a running sandbox.
func BuildRotateLiveOptions(bindings []SecretBindingSpec) msb.ModifyOptions {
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

func (SDKClient) RotateSecretsLive(ctx context.Context, name string, bindings []SecretBindingSpec) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	_, err = h.Modify(ctx, BuildRotateLiveOptions(bindings))
	return err
}

// BuildRemoveSecretsOptions builds secret-removal ModifyOptions for live
// (NoRestart) or stopped (NextStart + EnvRemove) sandboxes.
func BuildRemoveSecretsOptions(guestEnvs []string, live bool) msb.ModifyOptions {
	opts := msb.ModifyOptions{SecretsRemove: guestEnvs}
	if live {
		opts.Policy = msb.ModificationPolicyNoRestart
	} else {
		opts.Policy = msb.ModificationPolicyNextStart
		opts.EnvRemove = guestEnvs
	}
	return opts
}

func (SDKClient) RemoveSecrets(ctx context.Context, name string, guestEnvs []string, live bool) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	_, err = h.Modify(ctx, BuildRemoveSecretsOptions(guestEnvs, live))
	return err
}

func connectRunningSandbox(ctx context.Context, name string) (*msb.Sandbox, error) {
	sb, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return nil, err
	}
	status, err := sb.Status(ctx)
	if err != nil {
		_ = sb.Close()
		return nil, err
	}
	if status != msb.SandboxStatusRunning && status != msb.SandboxStatusDraining {
		_ = sb.Close()
		return nil, &msb.Error{
			Kind:    msb.ErrSandboxNotRunning,
			Message: fmt.Sprintf("la sandbox %q n'est pas en cours d'exécution (état : %s)", name, status),
		}
	}
	return sb, nil
}

func (SDKClient) Exec(ctx context.Context, name, command string) (res plugin.ExecResult, err error) {
	sb, err := connectRunningSandbox(ctx, name)
	if err != nil {
		return plugin.ExecResult{}, err
	}
	defer func() { err = errors.Join(err, sb.Close()) }()
	out, err := sb.Shell(ctx, command)
	if err != nil {
		return plugin.ExecResult{}, err
	}
	return plugin.ExecResult{
		ExitCode: out.ExitCode(),
		Stdout:   out.Stdout(),
		Stderr:   out.Stderr(),
	}, nil
}

func (SDKClient) ExecStdin(ctx context.Context, name, command string, stdin []byte) (res plugin.ExecResult, err error) {
	sb, err := connectRunningSandbox(ctx, name)
	if err != nil {
		return plugin.ExecResult{}, err
	}
	defer func() { err = errors.Join(err, sb.Close()) }()
	h, err := sb.ShellStream(ctx, command, msb.WithExecStdinPipe(), msb.WithExecTimeout(execStdinTimeout))
	if err != nil {
		return plugin.ExecResult{}, err
	}
	defer func() { err = errors.Join(err, h.Close()) }()
	sink := h.TakeStdin()
	if sink == nil {
		return plugin.ExecResult{}, errors.New("la session d'exécution n'a pas fourni de tube stdin")
	}
	if _, err := sink.Write(stdin); err != nil {
		_ = sink.Close()
		return plugin.ExecResult{}, fmt.Errorf("écriture sur l'entrée standard de la commande dans la sandbox : %w", err)
	}
	if err := sink.Close(); err != nil {
		return plugin.ExecResult{}, fmt.Errorf("fermeture de l'entrée standard de la commande dans la sandbox : %w", err)
	}
	out, err := h.Collect(ctx)
	if err != nil {
		return plugin.ExecResult{}, err
	}
	return plugin.ExecResult{
		ExitCode: out.ExitCode(),
		Stdout:   out.Stdout(),
		Stderr:   out.Stderr(),
	}, nil
}

func (SDKClient) WriteFile(ctx context.Context, name, guestPath string, data []byte) (err error) {
	sb, err := connectRunningSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, sb.Close()) }()
	return sb.FS().Write(ctx, guestPath, data)
}

func (SDKClient) Shell(ctx context.Context, name string) (err error) {
	sb, err := connectRunningSandbox(ctx, name)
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

func (SDKClient) AttachInteractive(ctx context.Context, name, cmd string, args []string, cwd string) (int, error) {
	sb, err := connectRunningSandbox(ctx, name)
	if err != nil {
		return 0, err
	}
	defer func() { _ = sb.Close() }()
	return sb.AttachWith(ctx, cmd, args, msb.WithAttachCwd(cwd))
}

func (SDKClient) ExecStream(ctx context.Context, name, cmd string, args []string, cwd string) (plugin.BidirectionalStream, error) {
	sb, err := connectRunningSandbox(ctx, name)
	if err != nil {
		return nil, err
	}
	handle, err := sb.ExecStream(
		ctx,
		cmd,
		args,
		msb.WithExecCwd(cwd),
		msb.WithExecStdinPipe(),
		msb.WithExecTTY(false),
	)
	if err != nil {
		return nil, errors.Join(err, sb.Close())
	}
	return newEventBidirectionalStream(&sdkExecEventSource{sandbox: sb, handle: handle}), nil
}

func (SDKClient) Stop(ctx context.Context, name string) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	return h.Stop(ctx, msb.WithStopTimeout(stopTimeout))
}

func (SDKClient) Remove(ctx context.Context, name string) error {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	return h.Destroy(ctx, msb.WithDestroyForce())
}

func (SDKClient) AppliedPortMappings(ctx context.Context, name string) ([]plugin.PortMapping, error) {
	raw, err := readConfigJSON(ctx, name)
	if err != nil {
		return nil, err
	}
	return ParseAppliedPortMappings(raw)
}

func (SDKClient) WorkspaceMount(ctx context.Context, name string) (string, error) {
	raw, err := readConfigJSON(ctx, name)
	if err != nil {
		return "", err
	}
	return ParseWorkspaceMount(raw, GuestWorkspacePath)
}

func (SDKClient) WorkspaceOwned(ctx context.Context, name string) (bool, error) {
	raw, err := readConfigJSON(ctx, name)
	if err != nil {
		return false, err
	}
	return ParseOwnedWorkspace(raw, GuestWorkspacePath)
}

func (SDKClient) ServerPortForwarded(ctx context.Context, name string, backendPort uint16) (bool, error) {
	raw, err := readConfigJSON(ctx, name)
	if err != nil {
		return false, err
	}
	return ParseServerPortForwarded(raw, backendPort)
}

func (SDKClient) StartScript(ctx context.Context, name string) (string, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return "", err
	}
	defer func() { _ = h.Close() }()
	cfg, err := h.Config(ctx)
	if err != nil {
		return "", err
	}
	if cfg == nil {
		return "", errors.New("configuration d'inspection de la sandbox absente")
	}
	if cfg.Kind != "local" {
		return "", fmt.Errorf("type d'inspection de configuration non pris en charge : %q", cfg.Kind)
	}
	return cfg.Spec.Runtime.Scripts["start"], nil
}

func (SDKClient) Env(ctx context.Context, name string) (map[string]string, error) {
	raw, err := readConfigJSON(ctx, name)
	if err != nil {
		return nil, err
	}
	return ParseGuestEnv(raw)
}

func (SDKClient) PersistedSecretEnvs(ctx context.Context, name string) ([]string, error) {
	raw, err := readConfigJSON(ctx, name)
	if err != nil {
		return nil, err
	}
	return ParsePersistedSecretEnvs(raw)
}

func (SDKClient) PersistedSecretRefs(ctx context.Context, name string) ([]plugin.PersistedSecretRef, error) {
	raw, err := readConfigJSON(ctx, name)
	if err != nil {
		return nil, err
	}
	return ParsePersistedSecretRefs(raw)
}

func readConfigJSON(ctx context.Context, name string) (string, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return "", err
	}
	defer func() { _ = h.Close() }()
	return h.ConfigJSON(ctx)
}

// --- Persisted ConfigJSON parsers (fail-closed) ---

// UnwrapPersistedConfigSpec extracts the local persisted spec JSON from a
// SandboxConfigInspection envelope or legacy top-level document, failing closed
// on non-local (redacted) envelopes or malformed payloads.
func UnwrapPersistedConfigSpec(configJSON string) (json.RawMessage, error) {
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

type persistedMount struct {
	Type   string `json:"type"`
	Host   string `json:"host"`
	Guest  string `json:"guest"`
	Name   string `json:"name"`
	Disk   string `json:"disk"`
	Bind   string `json:"bind"`
	Named  string `json:"named"`
	Source string `json:"source"`
	Path   string `json:"path"`
	Owned  string `json:"owned"`
}

func (m persistedMount) bindSource() string {
	for _, s := range []string{m.Host, m.Bind, m.Source, m.Path} {
		if s != "" {
			return s
		}
	}
	return ""
}

func (m persistedMount) hasHostSource() bool {
	return m.bindSource() != "" || m.Name != "" || m.Disk != "" || m.Named != ""
}

// ParseWorkspaceMount returns the host bind path mounted at guestPath, or "".
func ParseWorkspaceMount(configJSON, guestPath string) (string, error) {
	specJSON, err := UnwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return "", fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	var raw struct {
		Mounts []persistedMount `json:"mounts"`
	}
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

// ParseOwnedWorkspace proves positively that guestPath is guest-owned storage
// with no host source. Any unrecognized or host-backed shape returns false.
func ParseOwnedWorkspace(configJSON, guestPath string) (bool, error) {
	specJSON, err := UnwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return false, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	var raw struct {
		Mounts []persistedMount `json:"mounts"`
	}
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
			return true, nil
		default:
			return false, nil
		}
	}
	return false, nil
}

// ParseAppliedPortMappings returns the port mappings persisted in ConfigJSON.
func ParseAppliedPortMappings(configJSON string) ([]plugin.PortMapping, error) {
	specJSON, err := UnwrapPersistedConfigSpec(configJSON)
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
		return nil, errors.New("la configuration persistée de la sandbox n'a pas de liste de ports réseau lisible")
	}
	mappings := make([]plugin.PortMapping, 0, len(*raw.Network.Ports))
	for _, port := range *raw.Network.Ports {
		mappings = append(mappings, plugin.PortMapping{Host: port.HostPort, Guest: port.GuestPort})
	}
	return mappings, nil
}

// ParseServerPortForwarded reports whether backendPort is mapped in ConfigJSON.
func ParseServerPortForwarded(configJSON string, backendPort uint16) (bool, error) {
	bp := rtutil.EffectiveBackendPort(int(backendPort))
	mappings, err := ParseAppliedPortMappings(configJSON)
	if err != nil {
		return false, err
	}
	for _, pm := range mappings {
		if pm.Host == bp || pm.Guest == bp {
			return true, nil
		}
	}
	return false, nil
}

// ParseGuestEnv decodes the persisted guest environment key/value slice.
func ParseGuestEnv(configJSON string) (map[string]string, error) {
	specJSON, err := UnwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return nil, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	var raw struct {
		Env []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"env"`
	}
	if err := json.Unmarshal(specJSON, &raw); err != nil {
		return nil, fmt.Errorf("décodage de la configuration persistée de la sandbox : %w", err)
	}
	env := make(map[string]string, len(raw.Env))
	for _, entry := range raw.Env {
		env[entry.Key] = entry.Value
	}
	return env, nil
}

// ParsePersistedSecretEnvs extracts every proxy-registered secret guest env
// variable from a persisted local ConfigJSON document — reading both
// network.secrets.secrets[].env_var (Microsandbox v0.8+ policy layout) and any
// $MSB_* placeholder entries in spec.env. Fails closed on redacted/non-local
// envelopes or malformed JSON.
func ParsePersistedSecretEnvs(configJSON string) ([]string, error) {
	specJSON, err := UnwrapPersistedConfigSpec(configJSON)
	if err != nil {
		return nil, fmt.Errorf("décodage des secrets persistés de la sandbox : %w", err)
	}
	var raw struct {
		Env []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"env"`
		Network *struct {
			Secrets json.RawMessage `json:"secrets"`
		} `json:"network"`
	}
	if err := json.Unmarshal(specJSON, &raw); err != nil {
		return nil, fmt.Errorf("décodage des secrets persistés de la sandbox : %w", err)
	}
	var out []string
	for _, entry := range raw.Env {
		if k := strings.TrimSpace(entry.Key); k != "" && strings.HasPrefix(entry.Value, "$MSB_") {
			out = appendUnique(out, k)
		}
	}
	if raw.Network != nil && len(raw.Network.Secrets) > 0 && string(raw.Network.Secrets) != "null" {
		type secretRecord struct {
			EnvVar string `json:"env_var"`
		}
		var nested struct {
			Secrets []secretRecord `json:"secrets"`
		}
		var flat []secretRecord
		switch {
		case json.Unmarshal(raw.Network.Secrets, &nested) == nil:
			for _, rec := range nested.Secrets {
				if k := strings.TrimSpace(rec.EnvVar); k != "" {
					out = appendUnique(out, k)
				}
			}
		case json.Unmarshal(raw.Network.Secrets, &flat) == nil:
			for _, rec := range flat {
				if k := strings.TrimSpace(rec.EnvVar); k != "" {
					out = appendUnique(out, k)
				}
			}
		default:
			return nil, errors.New("décodage des secrets persistés de la sandbox : structure network.secrets non reconnue")
		}
	}
	sort.Strings(out)
	return out, nil
}

type persistedSecretSource struct {
	Kind string `json:"kind"`
	Var  string `json:"var"`
}

const persistedHostAny = "*"

type persistedHostPattern struct {
	Exact    string `json:"exact"`
	Wildcard string `json:"wildcard"`
}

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
		p.Exact = persistedHostAny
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

// ParsePersistedSecretRefs extracts env-reference secret registrations (source
// kind "env") from a persisted local ConfigJSON document, preserving the
// creation-fixed destination allowlist and placeholder so recovery can verify
// compatibility before republishing host transport variables.
func ParsePersistedSecretRefs(configJSON string) ([]plugin.PersistedSecretRef, error) {
	specJSON, err := UnwrapPersistedConfigSpec(configJSON)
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
	var out []plugin.PersistedSecretRef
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
		out = append(out, plugin.PersistedSecretRef{
			HostEnv:      s.Source.Var,
			AllowedHosts: allowed,
			Placeholder:  s.Placeholder,
		})
	}
	return out, nil
}

// --- BidirectionalStream adapter over msb.ExecEvent ---

type execEventSource interface {
	TakeStdin() io.WriteCloser
	Recv(ctx context.Context) (*msb.ExecEvent, error)
	Kill(ctx context.Context) error
	Close() error
}

type sdkExecEventSource struct {
	sandbox *msb.Sandbox
	handle  *msb.ExecHandle
}

func (s *sdkExecEventSource) TakeStdin() io.WriteCloser {
	sink := s.handle.TakeStdin()
	if sink == nil {
		return nil
	}
	return sink
}

func (s *sdkExecEventSource) Recv(ctx context.Context) (*msb.ExecEvent, error) {
	return s.handle.Recv(ctx)
}

func (s *sdkExecEventSource) Kill(ctx context.Context) error {
	return s.handle.Kill(ctx)
}

func (s *sdkExecEventSource) Close() error {
	return errors.Join(s.handle.Close(), s.sandbox.Close())
}

type eventBidirectionalStream struct {
	src     execEventSource
	stdin   io.WriteCloser
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter

	pumpCtx    context.Context
	cancelPump context.CancelFunc

	done     chan struct{}
	exitCode int
	waitErr  error

	closeOnce sync.Once
	closeErr  error
}

func newEventBidirectionalStream(src execEventSource) *eventBidirectionalStream {
	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()
	pumpCtx, cancelPump := context.WithCancel(context.Background())

	s := &eventBidirectionalStream{
		src:        src,
		stdin:      src.TakeStdin(),
		stdoutR:    stdoutR,
		stdoutW:    stdoutW,
		stderrR:    stderrR,
		stderrW:    stderrW,
		pumpCtx:    pumpCtx,
		cancelPump: cancelPump,
		done:       make(chan struct{}),
	}
	go s.pump()
	return s
}

func (s *eventBidirectionalStream) pump() {
	defer close(s.done)
	defer func() {
		_ = s.stdoutW.Close()
		_ = s.stderrW.Close()
	}()

	exited := false
	for {
		event, err := s.src.Recv(s.pumpCtx)
		if err != nil {
			if s.pumpCtx.Err() != nil {
				s.waitErr = s.pumpCtx.Err()
			} else {
				s.waitErr = fmt.Errorf("réception du flux de la sandbox : %w", err)
			}
			return
		}
		if event == nil {
			s.waitErr = errors.New("réception d'un événement de flux vide")
			return
		}
		switch event.Kind {
		case msb.ExecEventStarted:
			// Guest PID bookkeeping; not stream output.
		case msb.ExecEventStdout:
			if _, werr := s.stdoutW.Write(event.Data); werr != nil {
				if s.pumpCtx.Err() == nil {
					s.waitErr = fmt.Errorf("écriture de la sortie du flux : %w", werr)
				}
				return
			}
		case msb.ExecEventStderr:
			if _, werr := s.stderrW.Write(event.Data); werr != nil {
				if s.pumpCtx.Err() == nil {
					s.waitErr = fmt.Errorf("écriture des diagnostics du flux : %w", werr)
				}
				return
			}
		case msb.ExecEventFailed:
			s.waitErr = fmt.Errorf("échec du démarrage du processus dans la sandbox : %s", failureMessage(event.Failure))
			return
		case msb.ExecEventStdinError:
			s.waitErr = fmt.Errorf("erreur d'entrée du processus dans la sandbox : %s", failureMessage(event.Failure))
			return
		case msb.ExecEventExited:
			exited = true
			s.exitCode = event.ExitCode
		case msb.ExecEventDone:
			if !exited {
				s.waitErr = errors.New("le flux de la sandbox s'est terminé sans statut de sortie")
			}
			return
		default:
			s.waitErr = fmt.Errorf("événement de flux inconnu : %v", event.Kind)
			return
		}
	}
}

func failureMessage(f *msb.ExecFailure) string {
	if f == nil || f.Message == "" {
		return "erreur non détaillée"
	}
	return f.Message
}

func (s *eventBidirectionalStream) Stdin() io.WriteCloser { return s.stdin }
func (s *eventBidirectionalStream) Stdout() io.Reader     { return s.stdoutR }
func (s *eventBidirectionalStream) Stderr() io.Reader     { return s.stderrR }

func (s *eventBidirectionalStream) Wait(ctx context.Context) (int, error) {
	select {
	case <-s.done:
		return s.exitCode, s.waitErr
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (s *eventBidirectionalStream) Kill(ctx context.Context) error {
	return s.src.Kill(ctx)
}

func (s *eventBidirectionalStream) Close() error {
	s.closeOnce.Do(func() {
		s.cancelPump()
		_ = s.stdoutR.Close()
		_ = s.stderrR.Close()
		_ = s.stdoutW.Close()
		_ = s.stderrW.Close()
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		s.closeErr = s.src.Close()
		<-s.done
	})
	return s.closeErr
}
