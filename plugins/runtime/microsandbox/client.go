package microsandbox

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/etalab-ia/codebox/packages/plugins"
)

const (
	// PluginID is the stable machine identifier for the Microsandbox runtime.
	PluginID = "microsandbox"

	// DefaultGuestImage and DefaultBrowserImage are the digest-pinned prebaked
	// Codebox guest OCI images.
	DefaultGuestImage        = "ghcr.io/etalab-ia/codebox-guest@sha256:1b79b6170187c21f5fa7120a7b53beeb00bc4544ef87b60b81fd237132a88cdb"
	DefaultBrowserImage      = "ghcr.io/etalab-ia/codebox-guest-browser@sha256:8b44b094ff05135c4078fa1ca862135c084d6c076404a3e416ea1c3a7556ca35"
	UpstreamBaseImage        = "ghcr.io/anomalyco/opencode@sha256:b34342987ca889fc2cc19cbc046eefc2418e5980a3d696e209fbb401a288f631"
	UpstreamBrowserBaseImage = "debian:bookworm-slim@sha256:3783cc01769c7b2b1b83a5c5ad96c815348e28ed7da68e2e3687004faa906251"

	// LocalModelHost is the guest-reachable alias Microsandbox routes to the
	// host loopback interface.
	LocalModelHost = "host.microsandbox.internal"

	// GuestWorkspacePath is the owned sealed workspace directory inside guests.
	GuestWorkspacePath = "/workspace"

	// GuestEntrypoint is the persisted start script path executed inside guests.
	GuestEntrypoint = "/.msb/scripts/start"

	// ManagedLabel marks sandboxes created and owned by codebox.
	ManagedLabel = "codebox.managed"

	// LegacySandboxName is the pre-multi-project singleton sandbox name that
	// predates ManagedLabel and must still be reached by revocation and stop-all.
	LegacySandboxName = "codebox-sandbox"

	// SecretBootstrapSentinel is the inert non-secret value registered during
	// Create before RotateSecretsLive switches bindings to host env references.
	SecretBootstrapSentinel = "$MSB_BOOTSTRAP_UNSET"

	// HostEnvPrefix namespaces transient host transport variables for proxy
	// env-reference secrets.
	HostEnvPrefix = "CODEBOX_HOST_"

	// DefaultCPUs and DefaultMemoryMB are the built-in guest sizing defaults.
	DefaultCPUs     = 2
	DefaultMemoryMB = 4096
	MaxCPUs         = 255
	MaxMemoryMB     = 1<<31 - 1

	legacyPreProxyAPIKeyEnv = "ALBERT_API_KEY"
)

// SandboxInfo is the status snapshot of one managed Microsandbox instance.
type SandboxInfo struct {
	Name   string
	Status string
}

// SecretBindingSpec carries strictly non-secret metadata for one proxy secret
// registration. Raw values never appear in this struct.
type SecretBindingSpec struct {
	Kind                plugins.CredentialKind
	GuestEnv            string
	Placeholder         string
	HostEnv             string
	AllowHosts          []string
	AllowPlaceholderFor []string
	Optional            bool
	Provider            bool
}

// PersistedSecretRef represents one env-reference secret registration read back
// from a sandbox's persisted configuration document.
type PersistedSecretRef = plugins.PersistedSecretRef

// SandboxSpec is the non-secret creation specification passed to Client.Create.
type SandboxSpec struct {
	Name                string
	Image               string
	Isolation           plugins.Isolation
	Env                 map[string]string
	CPUs                int
	MemoryMB            int
	BackendPort         uint16
	Ports               []plugins.PortMapping
	PortsConfigured     bool
	LocalModelPort      int
	LocalModelPorts     []int
	DNSNameservers      []string
	NetworkMode         plugins.NetworkMode
	AllowedDestinations []plugins.EgressDestination
	SealedWorkspace     bool
	Bindings            []SecretBindingSpec
	StartScript         string
}

func effectiveLocalModelPorts(single int, multi []int) []int {
	seen := make(map[int]bool, len(multi)+1)
	var out []int
	add := func(p int) {
		if p > 0 && p <= 65535 && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(single)
	for _, p := range multi {
		add(p)
	}
	// Simple insertion sort keeps client.go free of extra imports if small; use sort below.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// Client is the narrowed Microsandbox SDK surface, injectable for tests.
type Client interface {
	EnsureInstalled(ctx context.Context) error
	Doctor(ctx context.Context) (string, error)
	Lookup(ctx context.Context, name string) (SandboxInfo, bool, error)
	List(ctx context.Context) ([]SandboxInfo, error)
	Create(ctx context.Context, spec SandboxSpec) error
	Start(ctx context.Context, name string) error
	ModifyNextStart(ctx context.Context, name string, env map[string]string, envRemove []string, bindings []SecretBindingSpec, secretsRemove []string) error
	RotateSecretsLive(ctx context.Context, name string, bindings []SecretBindingSpec) error
	RemoveSecrets(ctx context.Context, name string, guestEnvs []string, live bool) error
	AppliedPortMappings(ctx context.Context, name string) ([]plugins.PortMapping, error)
	WorkspaceMount(ctx context.Context, name string) (string, error)
	WorkspaceOwned(ctx context.Context, name string) (bool, error)
	ServerPortForwarded(ctx context.Context, name string, backendPort uint16) (bool, error)
	StartScript(ctx context.Context, name string) (string, error)
	Env(ctx context.Context, name string) (map[string]string, error)
	PersistedSecretEnvs(ctx context.Context, name string) ([]string, error)
	PersistedSecretRefs(ctx context.Context, name string) ([]plugins.PersistedSecretRef, error)
	Exec(ctx context.Context, name, command string) (plugins.ExecResult, error)
	ExecStdin(ctx context.Context, name, command string, stdin []byte) (plugins.ExecResult, error)
	WriteFile(ctx context.Context, name, guestPath string, data []byte) error
	Shell(ctx context.Context, name string) error
	AttachInteractive(ctx context.Context, name, cmd string, args []string, cwd string) (int, error)
	ExecStream(ctx context.Context, name, cmd string, args []string, cwd string) (plugins.BidirectionalStream, error)
	Stop(ctx context.Context, name string) error
	Remove(ctx context.Context, name string) error
}

// HostEnvForBinding returns the namespaced transient host transport variable
// read by Microsandbox's env-reference secret proxy. Explicit HostEnv takes
// precedence even when GuestEnv is empty (for inert recovery bindings).
func HostEnvForBinding(b plugins.SecretBinding) string {
	if hostEnv := strings.TrimSpace(b.HostEnv); hostEnv != "" {
		return hostEnv
	}
	if guestEnv := strings.TrimSpace(b.GuestEnv); guestEnv != "" {
		return HostEnvPrefix + guestEnv
	}
	return ""
}

// PlaceholderFor returns the exact guest placeholder value exposed by
// Microsandbox for envVar when no custom placeholder is set.
func PlaceholderFor(envVar string) string {
	return "$MSB_" + envVar
}

// SecretBindingSpecs strips raw secret values from resolved bindings, producing
// metadata-only specs safe for SDK create/modify calls.
func SecretBindingSpecs(resolved []plugins.ResolvedSecretBinding) []SecretBindingSpec {
	if len(resolved) == 0 {
		return nil
	}
	out := make([]SecretBindingSpec, 0, len(resolved))
	for _, r := range resolved {
		if strings.TrimSpace(r.Binding.GuestEnv) == "" {
			continue
		}
		out = append(out, SecretBindingSpec{
			Kind:                r.Binding.Kind,
			GuestEnv:            r.Binding.GuestEnv,
			Placeholder:         r.Binding.Placeholder,
			HostEnv:             HostEnvForBinding(r.Binding),
			AllowHosts:          append([]string(nil), r.Binding.AllowHosts...),
			AllowPlaceholderFor: append([]string(nil), r.Binding.AllowPlaceholderFor...),
			Optional:            r.Binding.Optional,
			Provider:            r.Binding.Provider,
		})
	}
	return out
}

var hostSecretsMu sync.Mutex

// WithHostSecrets transiently exposes resolved secret values in dedicated
// host transport environment variables only for the duration of fn, restoring
// prior environment state on exit. Bindings carrying an explicit HostEnv are
// published even when GuestEnv is empty so workspace recovery can satisfy
// persisted env-reference registrations with inert values without restoring
// revoked credentials.
func WithHostSecrets(bindings []plugins.ResolvedSecretBinding, fn func() error) error {
	if len(bindings) == 0 {
		return fn()
	}
	hostSecretsMu.Lock()
	defer hostSecretsMu.Unlock()

	type savedEnv struct {
		key     string
		val     string
		existed bool
	}
	saved := make([]savedEnv, 0, len(bindings))
	for _, b := range bindings {
		key := HostEnvForBinding(b.Binding)
		if key == "" {
			continue
		}
		prev, existed := os.LookupEnv(key)
		saved = append(saved, savedEnv{key: key, val: prev, existed: existed})
		if err := os.Setenv(key, b.Value); err != nil {
			for i := len(saved) - 1; i >= 0; i-- {
				restoreEnv(saved[i].key, saved[i].val, saved[i].existed)
			}
			return err
		}
	}
	defer func() {
		for i := len(saved) - 1; i >= 0; i-- {
			restoreEnv(saved[i].key, saved[i].val, saved[i].existed)
		}
	}()
	return fn()
}

func restoreEnv(key, val string, existed bool) {
	if existed {
		_ = os.Setenv(key, val)
		return
	}
	_ = os.Unsetenv(key)
}

// ValidatePinnedImageRef verifies that ref is pinned by a lowercase 64-hex
// @sha256 digest and carries neither whitespace nor a floating :latest tag.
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
