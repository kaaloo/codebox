// Package agentvm implements the Lima-based agent-vm Sandbox Runtime plugin
// (plugin.RuntimePlugin, plugin.InstancePortInspector, plugin.RuntimeInstance,
// plugin.PortInspector, plugin.DesiredPortReporter, and plugin.GuestSession).
//
// It depends exclusively on internal/plugin, rtutil, and the Go standard
// library — never on internal/core, internal/codebox, or any coding agent or
// inference provider plugin.
package agentvm

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/rtutil"
)

//go:embed assets/agentvm-base-prep.sh
var embeddedAssets embed.FS

const (
	// PluginID is the stable machine identifier for the Lima agent-vm runtime.
	PluginID = "agent-vm"
	// ManagedVMPrefix identifies Lima instances owned by codebox so global
	// sweeps never touch user-managed Lima VMs or the base template.
	ManagedVMPrefix = "opencode-"

	DefaultTemplate = "agent-vm-base"
	DefaultImage    = "template://debian-12"
	DefaultDiskGB   = 20
	DefaultMemoryGB = 4
	DefaultCPUs     = 2

	guestSecretsEnvPath    = "/tmp/codebox-guest.env"
	defaultAgentReadyPolls = 120
	defaultKillMaxPolls    = 10
	defaultStartTimeout    = 300 * time.Second
)

var (
	_ plugins.RuntimePlugin         = (*Plugin)(nil)
	_ plugins.InstancePortInspector = (*Plugin)(nil)
	_ plugins.RuntimeInstance       = (*Instance)(nil)
	_ plugins.PortInspector         = (*Instance)(nil)
	_ plugins.DesiredPortReporter   = (*Instance)(nil)
	_ plugins.GuestSession          = (*limaSession)(nil)
	_ plugins.StdinExecutor         = (*limaSession)(nil)

	basePrepScript = mustAsset("assets/agentvm-base-prep.sh")
)

func mustAsset(name string) string {
	data, err := embeddedAssets.ReadFile(name)
	if err != nil {
		panic(fmt.Sprintf("plugin agent-vm : ressource embarquée %s manquante : %v", name, err))
	}
	return string(data)
}

// BasePrepScript returns the embedded provisioning script used to build the
// codebox-owned Lima base template.
func BasePrepScript() string { return basePrepScript }

// ManagedVMName returns the Lima instance name for a project instance ID.
func ManagedVMName(instance string) string {
	if strings.HasPrefix(instance, ManagedVMPrefix) {
		return instance
	}
	return ManagedVMPrefix + instance
}

// IsManagedVM reports whether name carries codebox's managed VM prefix.
func IsManagedVM(name string) bool {
	return strings.HasPrefix(name, ManagedVMPrefix)
}

// Config holds the runtime-specific JSON configuration for agent-vm.
type Config struct {
	Template string `json:"template,omitempty"`
	Image    string `json:"image,omitempty"`
	DiskGB   int    `json:"diskGB,omitempty"`
	MemoryGB int    `json:"memoryGB,omitempty"`
	CPUs     int    `json:"cpus,omitempty"`
	VMName   string `json:"vmName,omitempty"`
}

func decodeConfig(raw json.RawMessage) (Config, error) {
	cfg := Config{
		Template: DefaultTemplate,
		Image:    DefaultImage,
		DiskGB:   DefaultDiskGB,
		MemoryGB: DefaultMemoryGB,
		CPUs:     DefaultCPUs,
	}
	if err := rtutil.DecodeStrictJSON(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("configuration agent-vm invalide : %w", err)
	}
	if strings.TrimSpace(cfg.Template) == "" {
		return Config{}, errors.New("configuration agent-vm invalide : le nom du template de base ne peut pas être vide")
	}
	if strings.TrimSpace(cfg.Image) == "" {
		return Config{}, errors.New("configuration agent-vm invalide : l'image Lima ne peut pas être vide")
	}
	if cfg.CPUs < 1 {
		return Config{}, fmt.Errorf("configuration agent-vm invalide : cpus doit être au moins 1 (reçu %d)", cfg.CPUs)
	}
	if cfg.MemoryGB < 1 {
		return Config{}, fmt.Errorf("configuration agent-vm invalide : memoryGB doit être au moins 1 (reçu %d)", cfg.MemoryGB)
	}
	if cfg.DiskGB < 1 {
		return Config{}, fmt.Errorf("configuration agent-vm invalide : diskGB doit être au moins 1 (reçu %d)", cfg.DiskGB)
	}
	cfg.VMName = strings.TrimSpace(cfg.VMName)
	if cfg.VMName != "" {
		if err := validateManagedVMName(cfg.VMName); err != nil {
			return Config{}, fmt.Errorf("configuration agent-vm invalide (vmName) : %w", err)
		}
	}
	return cfg, nil
}

func validateManagedVMName(vmName string) error {
	if !IsManagedVM(vmName) {
		return fmt.Errorf("le nom de VM %q doit commencer par le préfixe géré %q afin de rester détectable lors de la révocation", vmName, ManagedVMPrefix)
	}
	suffix := strings.TrimPrefix(vmName, ManagedVMPrefix)
	if suffix == "" || suffix == "." || suffix == ".." || strings.ContainsAny(suffix, "/\\ \t\r\n") {
		return fmt.Errorf("nom de VM géré invalide %q", vmName)
	}
	return nil
}

// Option customizes a Plugin instance (primarily for testing).
type Option func(*Plugin)

// WithRunner overrides the host command runner.
func WithRunner(r rtutil.CommandRunner) Option {
	return func(p *Plugin) {
		if r != nil {
			p.runner = r
		}
	}
}

// WithStarter overrides the detached process starter.
func WithStarter(s rtutil.CommandStarter) Option {
	return func(p *Plugin) {
		if s != nil {
			p.starter = s
		}
	}
}

// WithInteractive overrides foreground terminal command execution.
func WithInteractive(fn rtutil.InteractiveRunner) Option {
	return func(p *Plugin) {
		if fn != nil {
			p.interactive = fn
		}
	}
}

// WithLookPath overrides executable lookup for CheckInstalled.
func WithLookPath(fn func(string) (string, error)) Option {
	return func(p *Plugin) {
		if fn != nil {
			p.lookPath = fn
		}
	}
}

// WithWorkspaceGate injects a host startup secret-scan gate executed before
// booting or recreating mounted-workspace instances.
func WithWorkspaceGate(fn func(ctx context.Context, projectRoot string) error) Option {
	return func(p *Plugin) {
		p.workspaceGate = fn
	}
}

// WithHealthProbe overrides the backend HTTP health check.
func WithHealthProbe(fn func(ctx context.Context, endpoint, username, password string) bool) Option {
	return func(p *Plugin) {
		p.healthProbe = fn
	}
}

// WithOutput redirects informational and warning output streams.
func WithOutput(stdout, stderr io.Writer) Option {
	return func(p *Plugin) {
		if stdout != nil {
			p.stdout = stdout
		}
		if stderr != nil {
			p.stderr = stderr
		}
	}
}

// WithTimings customizes polling intervals for fast deterministic tests.
func WithTimings(agentReadyInterval time.Duration, agentReadyPolls int, killInterval time.Duration, killPolls int) Option {
	return func(p *Plugin) {
		if agentReadyInterval >= 0 {
			p.agentReadyInterval = agentReadyInterval
		}
		if agentReadyPolls > 0 {
			p.agentReadyPolls = agentReadyPolls
		}
		if killInterval >= 0 {
			p.killPollInterval = killInterval
		}
		if killPolls > 0 {
			p.killMaxPolls = killPolls
		}
	}
}

// Plugin registers the Lima-backed agent-vm sandbox runtime.
type Plugin struct {
	runner             rtutil.CommandRunner
	starter            rtutil.CommandStarter
	interactive        rtutil.InteractiveRunner
	lookPath           func(string) (string, error)
	workspaceGate      func(ctx context.Context, projectRoot string) error
	healthProbe        func(ctx context.Context, endpoint, username, password string) bool
	stdout             io.Writer
	stderr             io.Writer
	agentReadyInterval time.Duration
	agentReadyPolls    int
	killPollInterval   time.Duration
	killMaxPolls       int
}

// New constructs an agent-vm RuntimePlugin configured with opts.
func New(opts ...Option) *Plugin {
	p := &Plugin{
		runner:      rtutil.OSCommandRunner{},
		starter:     rtutil.OSCommandStarter{},
		interactive: rtutil.OSInteractiveRunner,
		lookPath:    exec.LookPath,
		healthProbe: func(ctx context.Context, endpoint, user, pass string) bool {
			return rtutil.ProbeHTTPHealth(ctx, nil, endpoint, user, pass)
		},
		stdout:             os.Stdout,
		stderr:             os.Stderr,
		agentReadyInterval: time.Second,
		agentReadyPolls:    defaultAgentReadyPolls,
		killPollInterval:   time.Second,
		killMaxPolls:       defaultKillMaxPolls,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

func (p *Plugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{
		ID:          PluginID,
		DisplayName: "agent-vm (Lima)",
		Description: "Machine virtuelle Linux via Lima avec montage direct du workspace (macOS et Linux).",
		TrustNotice: "agent-vm transmet les identifiants en clair à la sandbox et monte le dossier du projet directement.",
		Platforms:   []string{"darwin", "linux"},
	}
}

func (p *Plugin) Capabilities() plugins.RuntimeCapabilities {
	return plugins.RuntimeCapabilities{
		WorkspaceMode:        plugins.WorkspaceMounted,
		SecretTransport:      plugins.SecretTransportPlaintext,
		SupportsBackendMode:  true,
		SupportsNonTTYStream: false,
		SupportsHostLoopback: false,
		SupportsPortForward:  false,
		SupportsEgressPolicy: false,
		SupportsBrowserImage: false,
		SupportsReconcile:    false,
	}
}

func (p *Plugin) ConfigFields() []plugins.FieldSpec {
	return []plugins.FieldSpec{
		{
			Key:         "template",
			Label:       "Template de base Lima",
			Description: "Nom du template Lima cloné pour chaque projet.",
			Kind:        plugins.FieldString,
			Advanced:    true,
			Default:     DefaultTemplate,
			EnvVar:      "AGENT_VM_TEMPLATE",
		},
		{
			Key:         "image",
			Label:       "Image Lima de base",
			Description: "Référence d'image Lima utilisée pour construire le template géré.",
			Kind:        plugins.FieldString,
			Advanced:    true,
			Default:     DefaultImage,
			EnvVar:      "AGENT_VM_IMAGE",
		},
		{
			Key:         "cpus",
			Label:       "CPU alloués",
			Description: "Nombre de vCPU du template de base Lima.",
			Kind:        plugins.FieldInt,
			Advanced:    true,
			Default:     DefaultCPUs,
			EnvVar:      "AGENT_VM_CPUS",
		},
		{
			Key:         "memoryGB",
			Label:       "Mémoire (Gio)",
			Description: "Mémoire vive en Gio allouée au template de base Lima.",
			Kind:        plugins.FieldInt,
			Advanced:    true,
			Default:     DefaultMemoryGB,
			EnvVar:      "AGENT_VM_MEMORY_GB",
		},
		{
			Key:         "diskGB",
			Label:       "Disque (Gio)",
			Description: "Taille du disque en Gio du template de base Lima.",
			Kind:        plugins.FieldInt,
			Advanced:    true,
			Default:     DefaultDiskGB,
			EnvVar:      "AGENT_VM_DISK_GB",
		},
	}
}

// CheckInstalled checks read-only whether `limactl` is present on PATH.
func (p *Plugin) CheckInstalled(_ context.Context) (bool, string) {
	_, err := p.lookPath("limactl")
	return err == nil, "brew install lima"
}

// GuestLoopbackURL always fails closed because agent-vm does not expose a host
// loopback alias to guests.
func (p *Plugin) GuestLoopbackURL(_ int) (string, error) {
	return "", errors.New("le runtime agent-vm ne prend pas en charge l'accès loopback hôte")
}

// ParseLimaList parses `limactl list --format '{{.Name}}|{{.Status}}'` output.
func ParseLimaList(output string) map[string]bool {
	vms := map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) != 2 {
			continue
		}
		name := strings.TrimSpace(fields[0])
		if name == "" {
			continue
		}
		vms[name] = strings.TrimSpace(fields[1]) == "Running"
	}
	return vms
}

func (p *Plugin) limaList(ctx context.Context) (map[string]bool, error) {
	res, err := p.runner.Run(ctx, "limactl", "list", "--format", "{{.Name}}|{{.Status}}")
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("échec de limactl list (code de sortie %d) : %s", res.ExitCode, res.Stderr)
	}
	return ParseLimaList(res.Stdout), nil
}

// RunningInstances returns all running codebox-managed Lima instances in
// deterministic order. Missing `limactl` yields an empty slice without error.
func (p *Plugin) RunningInstances(ctx context.Context) ([]string, error) {
	vms, err := p.limaList(ctx)
	if err != nil {
		if rtutil.CommandNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for name, running := range vms {
		if running && IsManagedVM(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// StopInstance stops one named managed Lima instance.
func (p *Plugin) StopInstance(ctx context.Context, name string) error {
	vms, err := p.limaList(ctx)
	if err != nil {
		return err
	}
	if !vms[name] {
		_, _ = fmt.Fprintf(p.stdout, "%s n'est pas en cours d'exécution.\n", name)
		return nil
	}
	_, _ = fmt.Fprintf(p.stdout, "Arrêt de %s...\n", name)
	res, err := p.runner.Run(ctx, "limactl", "stop", name)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("échec de limactl stop (code de sortie %d) : %s", res.ExitCode, res.Stderr)
	}
	return nil
}

// InstancePortMappings inspects listening TCP sockets inside the named Lima VM
// (excluding SSH port 22) because Lima dynamically forwards guest listeners.
func (p *Plugin) InstancePortMappings(ctx context.Context, name string) ([]plugins.PortMapping, error) {
	const probe = `if [ ! -r /proc/net/tcp ]; then exit 1; fi; awk '$4=="0A" {print $2}' /proc/net/tcp; if [ -r /proc/net/tcp6 ]; then awk '$4=="0A" {print $2}' /proc/net/tcp6; fi`
	res, err := p.runner.Run(ctx, "limactl", "shell", name, "sh", "-c", probe)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("limactl shell %s : code %d", name, res.ExitCode)
	}
	seen := make(map[uint16]bool)
	var ports []plugins.PortMapping
	for _, field := range strings.Fields(res.Stdout) {
		idx := strings.LastIndexByte(field, ':')
		if idx < 0 || idx+1 >= len(field) {
			continue
		}
		port, err := strconv.ParseUint(field[idx+1:], 16, 16)
		if err != nil || port == 0 || port == 22 || seen[uint16(port)] {
			continue
		}
		seen[uint16(port)] = true
		ports = append(ports, plugins.PortMapping{Host: uint16(port), Guest: uint16(port)})
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Host < ports[j].Host })
	return ports, nil
}

// RevokeCredential enforces the plaintext fail-closed revocation invariant:
// because agent-vm delivers raw credentials into the guest, removal while a
// bound (or inference-holding) Lima VM is running refuses outright with
// *plugin.ErrRevocationBlocked rather than falsely claiming revocation.
func (p *Plugin) RevokeCredential(ctx context.Context, req plugins.RevokeRequest) (plugins.RevokeResult, error) {
	running, err := p.RunningInstances(ctx)
	if err != nil {
		return plugins.RevokeResult{}, err
	}
	if target := strings.TrimSpace(req.Instance); target != "" {
		var matched []string
		for _, vm := range running {
			if vm == target || strings.TrimPrefix(vm, ManagedVMPrefix) == target {
				matched = append(matched, vm)
			}
		}
		running = matched
	}
	if len(running) == 0 {
		return plugins.RevokeResult{}, nil
	}

	entry := req.EffectiveEntry()
	stateDir := req.StateDir
	if strings.TrimSpace(stateDir) == "" {
		stateDir = rtutil.DefaultStateDir()
	}

	var boundVMs []string
	var unknownVMs []string
	for _, vm := range running {
		instance := strings.TrimPrefix(vm, ManagedVMPrefix)
		st, readErr := rtutil.ReadRuntimeInstanceState(stateDir, PluginID, instance)
		if readErr != nil || st == nil {
			unknownVMs = append(unknownVMs, vm)
			continue
		}
		verdict, _, _ := rtutil.EvaluateBoundEntry(st, entry, req.Store, req.GuestEnvs)
		switch verdict {
		case rtutil.VerdictThisStore:
			boundVMs = append(boundVMs, vm)
		case rtutil.VerdictPending:
			unknownVMs = append(unknownVMs, vm)
		}
	}

	if len(boundVMs) > 0 || len(unknownVMs) > 0 || req.AffectsInference {
		sort.Strings(running)
		sort.Strings(boundVMs)
		sort.Strings(unknownVMs)
		res := plugins.RevokeResult{
			BlockedInstances: append([]string(nil), running...),
			Pending:          append([]string(nil), unknownVMs...),
		}
		return res, &plugins.ErrRevocationBlocked{
			RuntimeID:      PluginID,
			Kind:           plugins.CredentialKind(entry),
			Instances:      running,
			BoundInstances: boundVMs,
		}
	}
	return plugins.RevokeResult{}, nil
}

// Open validates spec and returns a project-scoped agent-vm RuntimeInstance.
func (p *Plugin) Open(spec plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	cfg, err := decodeConfig(spec.RuntimeConfig)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(spec.InstanceName) == "" && strings.TrimSpace(cfg.VMName) == "" {
		return nil, errors.New("agent-vm : le nom d'instance du projet est requis")
	}
	if strings.TrimSpace(spec.ProjectRoot) == "" {
		return nil, errors.New("agent-vm : le dossier racine du projet est requis")
	}
	iso := spec.Isolation
	if iso == "" {
		iso = plugins.IsolationFull
	}
	if !iso.Valid() {
		return nil, fmt.Errorf("agent-vm : niveau d'isolation invalide %q", iso)
	}
	spec.Isolation = iso
	if strings.TrimSpace(spec.StateDir) == "" {
		spec.StateDir = rtutil.DefaultStateDir()
	}
	vmName := cfg.VMName
	if vmName == "" {
		vmName = ManagedVMName(strings.TrimSpace(spec.InstanceName))
	}
	if err := validateManagedVMName(vmName); err != nil {
		return nil, fmt.Errorf("agent-vm : %w", err)
	}
	return &Instance{
		plugin: p,
		spec:   spec,
		cfg:    cfg,
		vmName: vmName,
	}, nil
}

// Instance is a project-scoped Lima VM lifecycle handle.
type Instance struct {
	plugin *Plugin
	spec   plugins.RuntimeOpenSpec
	cfg    Config
	vmName string
}

func (i *Instance) PluginID() string     { return PluginID }
func (i *Instance) InstanceName() string { return i.vmName }

func (i *Instance) instanceKey() string {
	return strings.TrimPrefix(i.vmName, ManagedVMPrefix)
}

func (i *Instance) stateDir() string {
	return rtutil.InstanceStateDir(i.spec.StateDir, i.instanceKey())
}

func (i *Instance) logPath() string {
	return filepath.Join(i.stateDir(), "agent-vm.log")
}

func (i *Instance) stageDir() string {
	return filepath.Join(i.stateDir(), "agent-vm")
}

func (i *Instance) templateMarkerPath() string {
	return filepath.Join(i.spec.StateDir, "agent-vm-template-"+i.cfg.Template+".ready")
}

func (i *Instance) ownsBaseTemplate() bool {
	return i.cfg.Template == DefaultTemplate
}

func (i *Instance) ownedTemplateUsable() bool {
	if !i.ownsBaseTemplate() {
		return true
	}
	_, err := os.Stat(i.templateMarkerPath())
	return err == nil
}

func (i *Instance) backendPort() uint16 {
	return rtutil.EffectiveBackendPort(i.spec.BackendPort)
}

// DesiredPorts reports the host port bound by agent-vm in backend mode.
func (i *Instance) DesiredPorts() []plugins.PortMapping {
	if i.spec.Isolation != plugins.IsolationBackend {
		return nil
	}
	port := i.backendPort()
	return []plugins.PortMapping{{Host: port, Guest: port}}
}

// PortMappings inspects active TCP listeners forwarded by Lima for this VM.
func (i *Instance) PortMappings(ctx context.Context) ([]plugins.PortMapping, error) {
	return i.plugin.InstancePortMappings(ctx, i.vmName)
}

func (i *Instance) validateStartConfig() error {
	if len(i.spec.ResolvedBindings) > 0 && !i.spec.GuestCredentialsAcknowledged {
		return errors.New("agent-vm transmet les identifiants à la sandbox en clair, où n'importe quel processus (l'agent compris) peut les lire ; " +
			"passez --acknowledge-guest-credentials pour l'accepter, ou utilisez --runtime microsandbox, qui garde les identifiants derrière le proxy de secrets")
	}
	if len(i.spec.ResolvedBindings) > 0 {
		_, _ = fmt.Fprintln(i.plugin.stderr,
			"Avertissement : agent-vm n'a pas de proxy de secrets ; les vrais identifiants sont lisibles dans la sandbox. "+
				"Préférez --runtime microsandbox pour du code non fiable.")
	}
	return nil
}

func (i *Instance) runPreflights(ctx context.Context) error {
	if i.spec.BindingsUnresolvedError != nil {
		return i.spec.BindingsUnresolvedError
	}
	if err := i.validateStartConfig(); err != nil {
		return err
	}
	if err := os.MkdirAll(i.spec.ProjectRoot, 0o755); err != nil {
		return err
	}
	if i.plugin.workspaceGate == nil {
		return errors.New("agent-vm : aucune barrière d'analyse de secrets du workspace n'est configurée ; démarrage refusé pour un workspace monté")
	}
	if err := i.plugin.workspaceGate(ctx, i.spec.ProjectRoot); err != nil {
		return err
	}
	return nil
}

func (i *Instance) vmStatus(ctx context.Context) (exists, running bool, err error) {
	vms, err := i.plugin.limaList(ctx)
	if err != nil {
		return false, false, err
	}
	r, ok := vms[i.vmName]
	return ok, r, nil
}

func (i *Instance) ensureBaseTemplate(ctx context.Context) error {
	if !i.ownsBaseTemplate() {
		return fmt.Errorf("template de base %s introuvable ; construisez-le avec 'agent-vm setup' ou pointez AGENT_VM_TEMPLATE vers un template existant", i.cfg.Template)
	}
	if err := ValidateBaseTemplateImage(ctx, i.plugin.runner, i.cfg.Image); err != nil {
		return err
	}
	spec := BaseTemplateSpec{
		Name:     i.cfg.Template,
		Image:    i.cfg.Image,
		DiskGB:   i.cfg.DiskGB,
		MemoryGB: i.cfg.MemoryGB,
		CPUs:     i.cfg.CPUs,
	}
	return BuildBaseTemplate(ctx, i.plugin.runner, spec, i.templateMarkerPath(), basePrepScript, i.plugin.stdout)
}

func mountsJSON(workspaceDir string) string {
	mounts := []map[string]any{{
		"location": workspaceDir,
		"writable": true,
	}}
	b, _ := json.Marshal(mounts)
	return string(b)
}

func (i *Instance) createVM(ctx context.Context) error {
	_, _ = fmt.Fprintf(i.plugin.stdout, "Clonage de %s vers %s...\n", i.cfg.Template, i.vmName)
	res, err := i.plugin.runner.Run(ctx, "limactl", "clone", i.cfg.Template, i.vmName, "--tty=false")
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("échec de limactl clone (code de sortie %d) : %s", res.ExitCode, res.Stderr)
	}
	res, err = i.plugin.runner.Run(ctx, "limactl", "edit", i.vmName, "--tty=false",
		"--set", ".mounts = "+mountsJSON(i.spec.ProjectRoot))
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		_, _ = fmt.Fprintf(i.plugin.stdout, "Suppression du clone incomplet %s...\n", i.vmName)
		if _, delErr := i.plugin.runner.Run(ctx, "limactl", "delete", i.vmName, "--force"); delErr != nil {
			return fmt.Errorf("échec de limactl edit (montages) (code de sortie %d) : %s ; le nettoyage a aussi échoué : %v (lancez 'limactl delete %s --force' manuellement)",
				res.ExitCode, res.Stderr, delErr, i.vmName)
		}
		return fmt.Errorf("échec de limactl edit (montages) (code de sortie %d) : %s (le clone incomplet a été supprimé ; relancez le démarrage)",
			res.ExitCode, res.Stderr)
	}
	return nil
}

func (i *Instance) waitForAgent(ctx context.Context) error {
	maxPolls := i.plugin.agentReadyPolls
	if maxPolls <= 0 {
		maxPolls = defaultAgentReadyPolls
	}
	for poll := 0; poll < maxPolls; poll++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := i.plugin.runner.Run(ctx, "limactl", "shell", i.vmName, "true")
		if err == nil && res.ExitCode == 0 {
			return nil
		}
		if poll+1 < maxPolls && i.plugin.agentReadyInterval > 0 {
			select {
			case <-time.After(i.plugin.agentReadyInterval):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return fmt.Errorf("délai dépassé en attendant l'agent de la sandbox de %s", i.vmName)
}

// writeGuestEnv stages a 0600 POSIX shell env file containing AgentSpec.BootEnv,
// git identity, optional backend HTTP credentials, and resolved secret values
// (single-quoted so values never reach argv or shell interpolation), then
// copies it into the guest with 0600 permissions.
func (i *Instance) pushGuestEnv(ctx context.Context) error {
	if err := os.MkdirAll(i.stageDir(), 0o700); err != nil {
		return err
	}
	envMap := make(map[string]string, len(i.spec.AgentSpec.BootEnv)+len(i.spec.ResolvedBindings)+5)
	for k, v := range i.spec.AgentSpec.BootEnv {
		envMap[k] = v
	}
	if i.spec.GitName != "" {
		envMap["CODEBOX_GIT_NAME"] = i.spec.GitName
	}
	if i.spec.GitEmail != "" {
		envMap["CODEBOX_GIT_EMAIL"] = i.spec.GitEmail
	}
	if i.spec.Isolation == plugins.IsolationBackend {
		if i.spec.BackendUsername != "" {
			envMap["OPENCODE_SERVER_USERNAME"] = i.spec.BackendUsername
		}
		if i.spec.BackendPassword != "" {
			envMap["OPENCODE_SERVER_PASSWORD"] = i.spec.BackendPassword
			envMap["OPENCODE_PASSWORD"] = i.spec.BackendPassword
		}
	}
	for _, b := range i.spec.ResolvedBindings {
		if b.Binding.GuestEnv != "" {
			envMap[b.Binding.GuestEnv] = b.Value
		}
	}

	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var content strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&content, "%s=%s\n", k, rtutil.ShellQuote(envMap[k]))
	}

	hostPath := filepath.Join(i.stageDir(), "guest.env")
	if err := rtutil.AtomicWriteFile(hostPath, []byte(content.String()), 0o600); err != nil {
		return err
	}
	if err := rtutil.RunOK(i.plugin.runner, ctx, "limactl", "copy", hostPath, i.vmName+":"+guestSecretsEnvPath); err != nil {
		return err
	}
	return rtutil.RunOK(i.plugin.runner, ctx, "limactl", "shell", i.vmName, "chmod", "600", guestSecretsEnvPath)
}

func (i *Instance) persistState(retainPrior, markMissingPending bool) (bool, error) {
	records, legacy := rtutil.BoundRecordsFromResolved(i.spec.ResolvedBindings)
	if len(legacy) == 0 && len(i.spec.BoundCredentialEntries) > 0 {
		legacy = append([]string(nil), i.spec.BoundCredentialEntries...)
	}
	appliedEnvs := rtutil.AppliedGuestEnvsFromResolved(i.spec.ResolvedBindings)
	hadPrior := false
	if retainPrior {
		// Retain the union of all previously persisted bindings and the
		// bindings about to be delivered: on a running VM existing sessions
		// may still hold earlier plaintext credentials, and before pushGuestEnv
		// runs this ensures a failed or partial delivery never leaves untracked
		// plaintext secrets behind.
		prev, err := rtutil.ReadRuntimeInstanceState(i.spec.StateDir, PluginID, i.instanceKey())
		if err != nil {
			return false, err
		}
		if prev != nil {
			hadPrior = true
			records = unionBoundRecords(prev.BoundRecords, records)
			legacy = unionStrings(prev.BoundCredentials, legacy)
			appliedEnvs = unionStrings(prev.AppliedGuestEnvs, appliedEnvs)
		} else if markMissingPending {
			// An existing VM with no prior host state file may still hold
			// plaintext credentials delivered earlier (in running sessions or a
			// persisted /tmp env file); mark prior provenance pending until a
			// cold-boot pushGuestEnv replaces the guest env file.
			hadPrior = true
			legacy = unionStrings(legacy, []string{rtutil.PendingBoundEntry})
		}
	}
	st := rtutil.InstanceState{
		Instance:         i.instanceKey(),
		RuntimeID:        PluginID,
		AgentID:          i.spec.AgentID,
		Isolation:        string(i.spec.Isolation),
		Image:            i.cfg.Image,
		CPUs:             i.cfg.CPUs,
		MemoryMB:         i.cfg.MemoryGB * 1024,
		ConfigRevision:   i.spec.AgentSpec.ConfigDigest,
		CredentialRev:    i.spec.CredentialRevision,
		CredentialGen:    rtutil.CredentialGenJSON(i.spec.CredentialGeneration),
		BoundCredentials: legacy,
		BoundRecords:     records,
		AppliedGuestEnvs: appliedEnvs,
	}
	if err := rtutil.WriteInstanceState(rtutil.RuntimeInstanceStatePath(i.spec.StateDir, PluginID, i.instanceKey()), st); err != nil {
		return false, err
	}
	return hadPrior, nil
}

func unionStrings(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	var out []string
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			s = strings.TrimSpace(s)
			if s == "" || seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func unionBoundRecords(a, b []rtutil.BoundCredentialRecord) []rtutil.BoundCredentialRecord {
	type key struct {
		entry    string
		store    string
		kind     string
		guestEnv string
	}
	seen := make(map[key]bool, len(a)+len(b))
	var out []rtutil.BoundCredentialRecord
	for _, list := range [][]rtutil.BoundCredentialRecord{a, b} {
		for _, rec := range list {
			k := key{entry: rec.Entry, store: rec.Store, kind: rec.Kind, guestEnv: rec.GuestEnv}
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, rec)
		}
	}
	return out
}

// limaGuestPrepScript wraps an agent's runtime-agnostic PrepScript so it runs
// cleanly as the non-root Lima user inside a Debian guest (where apk is absent,
// /var/lib/codebox and /opt/codebox need user ownership, and symlinks into
// /usr/local/bin require sudo -n) while keeping $HOME user-owned for per-user
// agent config and git settings.
func limaGuestPrepScript(prepScript string) string {
	preamble := fmt.Sprintf(`set -eu
set -a; . %s; set +a
_cb_ln_bin="$(command -v ln)"
if [ "$(id -u)" -ne 0 ] && command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; then
  sudo -n mkdir -p /var/lib/codebox /opt/codebox
  sudo -n chown -R "$(id -u):$(id -g)" /var/lib/codebox /opt/codebox
  ln() {
    for _cb_arg do
      case "$_cb_arg" in
        /usr/local/bin|/usr/local/bin/*)
          sudo -n "$_cb_ln_bin" "$@"
          _cb_rc=$?
          hash -r 2>/dev/null || true
          return "$_cb_rc"
          ;;
      esac
    done
    "$_cb_ln_bin" "$@"
  }
else
  mkdir -p /var/lib/codebox /opt/codebox
fi
if [ ! -f /var/lib/codebox/toolchain-ready ] && ! command -v apk >/dev/null 2>&1; then
  touch /var/lib/codebox/toolchain-ready
fi
`, guestSecretsEnvPath)
	return preamble + prepScript
}

func (i *Instance) ensureGuestPrepared(ctx context.Context) error {
	if strings.TrimSpace(i.spec.AgentSpec.PrepScript) == "" {
		return nil
	}
	if probe := strings.TrimSpace(i.spec.AgentSpec.ReadinessProbe); probe != "" {
		res, err := i.plugin.runner.Run(ctx, "limactl", "shell", i.vmName, "sh", "-c", sourcedCommand(probe))
		if err == nil && res.ExitCode == 0 {
			return nil
		}
	}
	script := limaGuestPrepScript(i.spec.AgentSpec.PrepScript)
	return rtutil.RunStdinOK(i.plugin.runner, ctx, strings.NewReader(script), "limactl", "shell", i.vmName, "sh", "-s")
}

func (i *Instance) stopBackendProcess(ctx context.Context) error {
	if len(i.spec.AgentSpec.ServerEntrypoint) == 0 {
		return nil
	}
	procName := filepath.Base(i.spec.AgentSpec.ServerEntrypoint[0])
	if procName == "" || procName == "." || procName == "/" {
		return nil
	}
	_, _ = i.plugin.runner.Run(ctx, "limactl", "shell", i.vmName, "pkill", "-x", procName)
	maxPolls := i.plugin.killMaxPolls
	if maxPolls <= 0 {
		maxPolls = defaultKillMaxPolls
	}
	for poll := 0; ; poll++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := i.plugin.runner.Run(ctx, "limactl", "shell", i.vmName, "pgrep", "-x", procName)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			break
		}
		if poll+1 >= maxPolls {
			_, _ = fmt.Fprintf(i.plugin.stderr, "%s a ignoré SIGTERM ; arrêt forcé...\n", procName)
			_, _ = i.plugin.runner.Run(ctx, "limactl", "shell", i.vmName, "pkill", "-9", "-x", procName)
			break
		}
		if i.plugin.killPollInterval > 0 {
			select {
			case <-time.After(i.plugin.killPollInterval):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	res, err := i.plugin.runner.Run(ctx, "limactl", "shell", i.vmName, "pgrep", "-x", procName)
	if err != nil {
		return err
	}
	if res.ExitCode == 0 {
		return fmt.Errorf("impossible d'arrêter le processus %s précédent ; relance refusée", procName)
	}
	return nil
}

func (i *Instance) launchBackend(ctx context.Context) error {
	if len(i.spec.AgentSpec.ServerEntrypoint) == 0 {
		return errors.New("agent-vm : aucun point d'entrée serveur déclaré pour le mode backend")
	}
	_, _ = fmt.Fprintf(i.plugin.stdout, "Lancement du serveur dans %s...\n", i.vmName)
	launch := fmt.Sprintf("set -a; . %s; set +a; cd %s; exec %s",
		guestSecretsEnvPath,
		rtutil.ShellQuote(i.spec.ProjectRoot),
		rtutil.ShellJoin(i.spec.AgentSpec.ServerEntrypoint),
	)
	return i.plugin.starter.Start(nil, i.logPath(), "limactl", "shell", i.vmName, "sh", "-c", launch)
}

func (i *Instance) acquireInstanceLock(ctx context.Context) (func(), error) {
	lock := &rtutil.InstanceLock{
		Path: rtutil.InstanceLockPath(i.spec.StateDir, i.instanceKey()),
	}
	release, err := lock.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("une autre opération codebox est en cours pour %s : %w", i.vmName, err)
	}
	return release, nil
}

// Start brings the managed Lima VM up, pushes the 0600 guest environment, runs
// any agent preparation script, and starts the backend server in backend mode.
func (i *Instance) Start(ctx context.Context) error {
	if err := i.runPreflights(ctx); err != nil {
		return err
	}
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return i.startLocked(ctx)
}

func (i *Instance) startLocked(ctx context.Context) error {
	if err := os.MkdirAll(i.stateDir(), 0o755); err != nil {
		return err
	}

	exists, running, err := i.vmStatus(ctx)
	if err != nil {
		return err
	}

	if !running {
		if !exists {
			vms, err := i.plugin.limaList(ctx)
			if err != nil {
				return err
			}
			_, templateOK := vms[i.cfg.Template]
			if !templateOK || !i.ownedTemplateUsable() {
				if err := i.ensureBaseTemplate(ctx); err != nil {
					return err
				}
			}
			if err := i.createVM(ctx); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(i.plugin.stdout, "Démarrage de %s avec Lima...\n", i.vmName)
		if err := i.plugin.starter.Start(nil, i.logPath(), "limactl", "start", i.vmName); err != nil {
			return err
		}
	}

	if err := i.waitForAgent(ctx); err != nil {
		return err
	}
	prevRetained, err := i.persistState(true, exists)
	if err != nil {
		return err
	}
	if err := i.pushGuestEnv(ctx); err != nil {
		return err
	}
	if !running && prevRetained {
		if _, err := i.persistState(false, false); err != nil {
			return err
		}
	}
	if err := i.ensureGuestPrepared(ctx); err != nil {
		return err
	}

	if i.spec.Isolation == plugins.IsolationFull {
		_, _ = fmt.Fprintf(i.plugin.stdout, "%s est en cours d'exécution (isolation full ; le TUI tourne dans la VM).\n", i.vmName)
		return nil
	}

	endpoint, err := i.Endpoint(ctx)
	if err != nil {
		return err
	}
	if running && i.plugin.healthProbe(ctx, endpoint, i.spec.BackendUsername, i.spec.BackendPassword) {
		_, _ = fmt.Fprintf(i.plugin.stdout, "%s est en cours d'exécution avec un backend sain.\n", i.vmName)
		return nil
	}
	if running {
		if err := i.stopBackendProcess(ctx); err != nil {
			return err
		}
	}
	return i.launchBackend(ctx)
}

func (i *Instance) Stop(ctx context.Context) error {
	return i.plugin.StopInstance(ctx, i.vmName)
}

func (i *Instance) Restart(ctx context.Context) error {
	if err := i.runPreflights(ctx); err != nil {
		return err
	}
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := i.Stop(ctx); err != nil {
		return err
	}
	return i.startLocked(ctx)
}

func (i *Instance) Recreate(ctx context.Context) error {
	_, _ = fmt.Fprintf(i.plugin.stdout, "Recréation de %s. Cela DÉTRUIT : les sessions de la sandbox, les outils installés dans la sandbox et les fichiers propres à la sandbox.\n", i.vmName)
	if err := i.runPreflights(ctx); err != nil {
		return err
	}
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := i.cleanLocked(ctx); err != nil {
		return err
	}
	if err := i.startLocked(ctx); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(i.plugin.stdout, "%s recréé.\n", i.vmName)
	return nil
}

func (i *Instance) Clean(ctx context.Context) error {
	release, err := i.acquireInstanceLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return i.cleanLocked(ctx)
}

func (i *Instance) cleanLocked(ctx context.Context) error {
	exists, running, err := i.vmStatus(ctx)
	if err != nil {
		return err
	}
	if running {
		if _, err := i.plugin.runner.Run(ctx, "limactl", "stop", i.vmName); err != nil {
			return err
		}
	}
	if !exists {
		_, _ = fmt.Fprintf(i.plugin.stdout, "%s n'existe pas.\n", i.vmName)
		i.cleanupLocalState()
		return nil
	}
	_, _ = fmt.Fprintf(i.plugin.stdout, "Suppression de %s (VM et état local)...\n", i.vmName)
	res, err := i.plugin.runner.Run(ctx, "limactl", "delete", i.vmName, "--force")
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("échec de limactl delete (code de sortie %d) : %s", res.ExitCode, res.Stderr)
	}
	i.cleanupLocalState()
	_, _ = fmt.Fprintf(i.plugin.stdout, "%s supprimé.\n", i.vmName)
	return nil
}

func (i *Instance) cleanupLocalState() {
	_ = os.RemoveAll(i.stageDir())
	rtutil.RemoveRuntimeInstanceState(i.spec.StateDir, PluginID, i.instanceKey())
	// Outside a discoverable project, legacy agent-vm launches staged host
	// secrets and instance state under instances/<vmName>/ rather than
	// stripping the opencode- prefix. Clean both so staged secrets never linger.
	if i.vmName != "" && i.vmName != i.instanceKey() {
		legacyDir := rtutil.InstanceStateDir(i.spec.StateDir, i.vmName)
		_ = os.RemoveAll(filepath.Join(legacyDir, "agent-vm"))
		rtutil.RemoveRuntimeInstanceState(i.spec.StateDir, PluginID, i.vmName)
	}
}

func (i *Instance) Doctor(ctx context.Context) error {
	res, err := i.plugin.runner.Run(ctx, "limactl", "--version")
	if err != nil {
		if rtutil.CommandNotFound(err) {
			return errors.New("limactl n'est pas installé ; installez Lima depuis https://lima-vm.io et construisez le template de base avec 'agent-vm setup'")
		}
		return err
	}
	if res.ExitCode != 0 {
		return errors.New("limactl n'est pas installé")
	}
	_, _ = fmt.Fprint(i.plugin.stdout, res.Stdout)
	vms, err := i.plugin.limaList(ctx)
	if err != nil {
		return err
	}
	_, templateOK := vms[i.cfg.Template]
	if !templateOK || !i.ownedTemplateUsable() {
		if i.ownsBaseTemplate() {
			if err := ValidateBaseTemplateImage(ctx, i.plugin.runner, i.cfg.Image); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(i.plugin.stdout, "le template de base %s n'est pas prêt ; il sera construit au prochain démarrage à partir de %s.\n", i.cfg.Template, i.cfg.Image)
			return nil
		}
		return fmt.Errorf("template de base %s introuvable ; construisez-le avec 'agent-vm setup' ou pointez AGENT_VM_TEMPLATE vers un template existant", i.cfg.Template)
	}
	_, _ = fmt.Fprintf(i.plugin.stdout, "Runtime agent-vm prêt (template %s).\n", i.cfg.Template)
	return nil
}

func (i *Instance) effectiveLogPath() string {
	primary := i.logPath()
	primaryInfo, primaryErr := os.Stat(primary)
	// Outside a discoverable project, legacy agent-vm launches wrote logs
	// under instances/<vmName>/agent-vm.log (e.g. instances/opencode-agent-vm/)
	// rather than stripping the opencode- prefix. Fall back to the legacy path
	// when the primary log is missing or older than the legacy log.
	if i.vmName != "" && i.vmName != i.instanceKey() {
		legacy := filepath.Join(rtutil.InstanceStateDir(i.spec.StateDir, i.vmName), "agent-vm.log")
		if legacyInfo, legacyErr := os.Stat(legacy); legacyErr == nil {
			if primaryErr != nil || legacyInfo.ModTime().After(primaryInfo.ModTime()) {
				return legacy
			}
		}
	}
	return primary
}

func (i *Instance) Logs(ctx context.Context, follow bool) error {
	logPath := i.effectiveLogPath()
	args := []string{logPath}
	if follow {
		args = []string{"-f", logPath}
	}
	return i.plugin.interactive(ctx, nil, "tail", args...)
}

func (i *Instance) Shell(ctx context.Context) error {
	return i.plugin.interactive(ctx, nil, "limactl", "shell", i.vmName)
}

func (i *Instance) IsRunning(ctx context.Context) (bool, error) {
	_, running, err := i.vmStatus(ctx)
	if err != nil {
		if rtutil.CommandNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return running, nil
}

func (i *Instance) Endpoint(_ context.Context) (string, error) {
	return "http://127.0.0.1:" + strconv.Itoa(int(i.backendPort())), nil
}

func (i *Instance) Status(ctx context.Context) (string, error) {
	exists, running, err := i.vmStatus(ctx)
	if err != nil {
		return "", err
	}
	if running {
		return fmt.Sprintf("%s est en cours d'exécution", i.vmName), nil
	}
	if exists {
		return fmt.Sprintf("%s est arrêté", i.vmName), nil
	}
	return fmt.Sprintf("%s n'existe pas", i.vmName), nil
}

func (i *Instance) WaitReady(ctx context.Context) error {
	timeout := i.spec.StartTimeout
	if timeout <= 0 {
		timeout = defaultStartTimeout
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if err := i.waitForAgent(wctx); err != nil {
		return err
	}
	if i.spec.Isolation == plugins.IsolationFull {
		probe := strings.TrimSpace(i.spec.AgentSpec.ReadinessProbe)
		if probe == "" {
			return nil
		}
		res, err := i.plugin.runner.Run(wctx, "limactl", "shell", i.vmName, "sh", "-c", sourcedCommand(probe))
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("la préparation de l'agent dans %s n'est pas prête (code %d) : %s", i.vmName, res.ExitCode, rtutil.CommandDiagnostic(res))
		}
		return nil
	}

	endpoint, err := i.Endpoint(wctx)
	if err != nil {
		return err
	}
	for {
		if i.plugin.healthProbe(wctx, endpoint, i.spec.BackendUsername, i.spec.BackendPassword) {
			return nil
		}
		if wctx.Err() != nil {
			return fmt.Errorf("le backend dans %s n'est pas devenu sain dans le délai imparti (%s) : %w", i.vmName, timeout, wctx.Err())
		}
		delay := i.plugin.agentReadyInterval
		if delay <= 0 {
			delay = 10 * time.Millisecond
		}
		select {
		case <-time.After(delay):
		case <-wctx.Done():
			return fmt.Errorf("le backend dans %s n'est pas devenu sain dans le délai imparti (%s) : %w", i.vmName, timeout, wctx.Err())
		}
	}
}

// Session returns a GuestSession bound to this running Lima VM. It deliberately
// does not implement plugin.StreamExecutor (agent-vm lacks non-TTY streams).
func (i *Instance) Session(ctx context.Context) (plugins.GuestSession, error) {
	running, err := i.IsRunning(ctx)
	if err != nil {
		return nil, err
	}
	if !running {
		return nil, fmt.Errorf("la sandbox %s n'est pas en cours d'exécution", i.vmName)
	}
	return &limaSession{inst: i}, nil
}

func sourcedCommand(cmd string) string {
	return fmt.Sprintf("set -a; [ -f %s ] && . %s; set +a; %s", guestSecretsEnvPath, guestSecretsEnvPath, cmd)
}

type limaSession struct {
	inst *Instance
}

func (s *limaSession) WorkspacePath() string {
	return s.inst.spec.ProjectRoot
}

func (s *limaSession) Exec(ctx context.Context, cmd string, args ...string) (plugins.ExecResult, error) {
	full := append([]string{cmd}, args...)
	shellCmd := sourcedCommand("exec " + rtutil.ShellJoin(full))
	return s.inst.plugin.runner.Run(ctx, "limactl", "shell", s.inst.vmName, "sh", "-c", shellCmd)
}

func (s *limaSession) ExecShell(ctx context.Context, script string) (plugins.ExecResult, error) {
	fullScript := fmt.Sprintf("set -a; [ -f %s ] && . %s; set +a\n%s", guestSecretsEnvPath, guestSecretsEnvPath, script)
	return s.inst.plugin.runner.RunStdin(ctx, strings.NewReader(fullScript), "limactl", "shell", s.inst.vmName, "sh", "-s")
}

func (s *limaSession) ExecShellStdin(ctx context.Context, script string, stdin []byte) (plugins.ExecResult, error) {
	return s.inst.plugin.runner.RunStdin(ctx, bytes.NewReader(stdin), "limactl", "shell", s.inst.vmName, "sh", "-c", sourcedCommand(script))
}

func (s *limaSession) ExecInteractive(ctx context.Context, cwd string, env map[string]string, cmd string, args ...string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "set -a; [ -f %s ] && . %s; set +a; ", guestSecretsEnvPath, guestSecretsEnvPath)
	if len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "export %s=%s; ", k, rtutil.ShellQuote(env[k]))
		}
	}
	if strings.TrimSpace(cwd) != "" {
		fmt.Fprintf(&b, "cd %s && ", rtutil.ShellQuote(cwd))
	}
	fmt.Fprintf(&b, "exec %s", rtutil.ShellJoin(append([]string{cmd}, args...)))
	return s.inst.plugin.interactive(ctx, nil, "limactl", "shell", s.inst.vmName, "sh", "-c", b.String())
}

func (s *limaSession) CopyFile(ctx context.Context, hostPath, guestPath string, mode os.FileMode) error {
	if err := rtutil.RunOK(s.inst.plugin.runner, ctx, "limactl", "copy", hostPath, s.inst.vmName+":"+guestPath); err != nil {
		return err
	}
	if mode != 0 {
		perm := fmt.Sprintf("%04o", mode.Perm())
		return rtutil.RunOK(s.inst.plugin.runner, ctx, "limactl", "shell", s.inst.vmName, "chmod", perm, guestPath)
	}
	return nil
}

func (s *limaSession) WriteBytes(ctx context.Context, data []byte, guestPath string, mode os.FileMode) error {
	if err := os.MkdirAll(s.inst.stageDir(), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.inst.stageDir(), ".upload-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return s.CopyFile(ctx, tmpPath, guestPath, mode)
}
