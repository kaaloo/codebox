package plugins

import (
	"fmt"
	"runtime"
	"strings"
)

// BuildDefaults declares optional preferred plugin IDs wired at compile time by
// cmd/codebox. When a preferred ID is not compiled into a build or is
// unsupported on the current OS, the registry falls back to the first
// OS-compatible registered plugin in deterministic registration order.
type BuildDefaults struct {
	Runtime         string
	Agent           string
	Provider        string
	CredentialStore string
	SecretSource    string
}

// RegistryOption customizes a newly constructed Registry (for example injecting
// a target GOOS in cross-platform tests or setting build-time defaults).
type RegistryOption func(*Registry)

// WithGOOS overrides the platform used to filter OS-specific plugins.
func WithGOOS(goos string) RegistryOption {
	return func(r *Registry) {
		if strings.TrimSpace(goos) != "" {
			r.goos = goos
		}
	}
}

// WithDefaults configures optional build-time preferred plugin IDs.
func WithDefaults(defaults BuildDefaults) RegistryOption {
	return func(r *Registry) {
		r.defaults = defaults
	}
}

type metaPlugin interface {
	Meta() PluginMeta
}

type axisStore[T metaPlugin] struct {
	noun  string
	items []T
	byID  map[string]T
}

func newAxisStore[T metaPlugin](noun string) axisStore[T] {
	return axisStore[T]{
		noun: noun,
		byID: make(map[string]T),
	}
}

func (s *axisStore[T]) add(p T) error {
	id := p.Meta().ID
	if _, exists := s.byID[id]; exists {
		return fmt.Errorf("%s plugin %q already registered", s.noun, id)
	}
	s.items = append(s.items, p)
	s.byID[id] = p
	return nil
}

func (s *axisStore[T]) available(goos string) []T {
	out := make([]T, 0, len(s.items))
	for _, p := range s.items {
		if p.Meta().SupportsPlatform(goos) {
			out = append(out, p)
		}
	}
	return out
}

func (s *axisStore[T]) all() []T {
	out := make([]T, len(s.items))
	copy(out, s.items)
	return out
}

func (s *axisStore[T]) ids(list []T) []string {
	out := make([]string, 0, len(list))
	for _, p := range list {
		out = append(out, p.Meta().ID)
	}
	return out
}

func (s *axisStore[T]) get(id, goos string) (T, error) {
	var zero T
	p, ok := s.byID[id]
	if !ok {
		avail := s.ids(s.available(goos))
		if len(avail) == 0 {
			return zero, fmt.Errorf("unknown %s %q (no plugin available in this binary)", s.noun, id)
		}
		return zero, fmt.Errorf("unknown %s %q (available: %s)", s.noun, id, strings.Join(avail, ", "))
	}
	if !p.Meta().SupportsPlatform(goos) {
		avail := s.ids(s.available(goos))
		if len(avail) == 0 {
			return zero, fmt.Errorf("%s %q is not supported on %s", s.noun, id, goos)
		}
		return zero, fmt.Errorf("%s %q is not supported on %s (available: %s)", s.noun, id, goos, strings.Join(avail, ", "))
	}
	return p, nil
}

func (s *axisStore[T]) defaultItem(preferred, goos string) (T, error) {
	var zero T
	if preferred != "" {
		if p, ok := s.byID[preferred]; ok && p.Meta().SupportsPlatform(goos) {
			return p, nil
		}
	}
	avail := s.available(goos)
	if len(avail) == 0 {
		return zero, fmt.Errorf("no %s plugin is available for platform %s", s.noun, goos)
	}
	return avail[0], nil
}

func (s *axisStore[T]) resolve(id, preferred, goos string) (T, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return s.defaultItem(preferred, goos)
	}
	return s.get(trimmed, goos)
}

// Registry holds the compiled-in plugins across all four axes without relying
// on global mutable state. Tests construct isolated registries freely.
type Registry struct {
	goos     string
	defaults BuildDefaults

	runtimes  axisStore[RuntimePlugin]
	agents    axisStore[AgentPlugin]
	providers axisStore[ProviderPlugin]
	stores    axisStore[CredentialStorePlugin]
	sources   axisStore[ProjectSecretSourcePlugin]
}

// NewRegistry builds an empty plugin registry configured with opts.
func NewRegistry(opts ...RegistryOption) *Registry {
	r := &Registry{
		goos:      runtime.GOOS,
		runtimes:  newAxisStore[RuntimePlugin]("runtime"),
		agents:    newAxisStore[AgentPlugin]("agent"),
		providers: newAxisStore[ProviderPlugin]("inference provider"),
		stores:    newAxisStore[CredentialStorePlugin]("credential store"),
		sources:   newAxisStore[ProjectSecretSourcePlugin]("secret source"),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r
}

// GOOS returns the effective target operating system for platform filtering.
func (r *Registry) GOOS() string { return r.goos }

// Defaults returns the configured build-time defaults.
func (r *Registry) Defaults() BuildDefaults { return r.defaults }

// Validate checks registry-level invariants such as build-default ID syntax.
// Missing build-default IDs are permitted so custom builds using opt-out build
// tags fall back cleanly to the first OS-compatible registered plugin.
func (r *Registry) Validate() error {
	defaults := []struct {
		label string
		id    string
	}{
		{"default runtime", r.defaults.Runtime},
		{"default agent", r.defaults.Agent},
		{"default provider", r.defaults.Provider},
		{"default credential store", r.defaults.CredentialStore},
		{"default secret source", r.defaults.SecretSource},
	}
	for _, entry := range defaults {
		if entry.id == "" {
			continue
		}
		if err := ValidatePluginID(entry.id); err != nil {
			return fmt.Errorf("%s: %w", entry.label, err)
		}
	}
	return nil
}

// RegisterRuntime registers a Sandbox Runtime plugin after validating its
// metadata, field specs, capabilities, and ID uniqueness.
func (r *Registry) RegisterRuntime(p RuntimePlugin) error {
	if p == nil {
		return fmt.Errorf("nil runtime plugin")
	}
	meta := p.Meta()
	if err := meta.Validate(); err != nil {
		return fmt.Errorf("runtime plugin: %w", err)
	}
	if err := ValidateFieldSpecs(p.ConfigFields()); err != nil {
		return fmt.Errorf("runtime plugin %q: %w", meta.ID, err)
	}
	caps := p.Capabilities()
	if caps.WorkspaceMode != WorkspaceSealed && caps.WorkspaceMode != WorkspaceMounted {
		return fmt.Errorf("runtime plugin %q: invalid workspace mode %q", meta.ID, caps.WorkspaceMode)
	}
	// Only the host-side proxy transport is accepted: no secret value may ever
	// enter a sandbox guest, so plaintext or unknown transports fail closed.
	if caps.SecretTransport != SecretTransportProxy {
		return fmt.Errorf("runtime plugin %q: unsupported secret transport %q (only %q is accepted)", meta.ID, caps.SecretTransport, SecretTransportProxy)
	}
	return r.runtimes.add(p)
}

// RegisterAgent registers a Coding Agent plugin after validating its metadata,
// field specs, supported wire protocols, and ID uniqueness.
func (r *Registry) RegisterAgent(p AgentPlugin) error {
	if p == nil {
		return fmt.Errorf("nil agent plugin")
	}
	meta := p.Meta()
	if err := meta.Validate(); err != nil {
		return fmt.Errorf("agent plugin: %w", err)
	}
	if err := ValidateFieldSpecs(p.ConfigFields()); err != nil {
		return fmt.Errorf("agent plugin %q: %w", meta.ID, err)
	}
	caps := p.Capabilities()
	if len(caps.SupportedProtocols) == 0 {
		return fmt.Errorf("agent plugin %q: at least one supported inference protocol is required", meta.ID)
	}
	for _, proto := range caps.SupportedProtocols {
		if !proto.Valid() {
			return fmt.Errorf("agent plugin %q: unknown inference protocol %q", meta.ID, proto)
		}
	}
	return r.agents.add(p)
}

// RegisterProvider registers an Inference Provider plugin after validating its
// metadata, field specs, and ID uniqueness.
func (r *Registry) RegisterProvider(p ProviderPlugin) error {
	if p == nil {
		return fmt.Errorf("nil inference provider plugin")
	}
	meta := p.Meta()
	if err := meta.Validate(); err != nil {
		return fmt.Errorf("inference provider plugin: %w", err)
	}
	if err := ValidateFieldSpecs(p.ConfigFields()); err != nil {
		return fmt.Errorf("inference provider plugin %q: %w", meta.ID, err)
	}
	return r.providers.add(p)
}

// RegisterCredentialStore registers a host CredentialStore plugin.
func (r *Registry) RegisterCredentialStore(p CredentialStorePlugin) error {
	if p == nil {
		return fmt.Errorf("nil credential store plugin")
	}
	meta := p.Meta()
	if err := meta.Validate(); err != nil {
		return fmt.Errorf("credential store plugin: %w", err)
	}
	if err := ValidateFieldSpecs(p.ConfigFields()); err != nil {
		return fmt.Errorf("credential store plugin %q: %w", meta.ID, err)
	}
	return r.stores.add(p)
}

// RegisterSecretSource registers a ProjectSecretSource plugin.
func (r *Registry) RegisterSecretSource(p ProjectSecretSourcePlugin) error {
	if p == nil {
		return fmt.Errorf("nil secret source plugin")
	}
	meta := p.Meta()
	if err := meta.Validate(); err != nil {
		return fmt.Errorf("secret source plugin: %w", err)
	}
	if err := ValidateFieldSpecs(p.ConfigFields()); err != nil {
		return fmt.Errorf("secret source plugin %q: %w", meta.ID, err)
	}
	return r.sources.add(p)
}

// Runtimes returns OS-compatible registered runtimes in registration order.
func (r *Registry) Runtimes() []RuntimePlugin { return r.runtimes.available(r.goos) }

// AllRuntimes returns every registered runtime regardless of platform.
func (r *Registry) AllRuntimes() []RuntimePlugin { return r.runtimes.all() }

// Runtime looks up a registered runtime by ID and checks OS compatibility.
func (r *Registry) Runtime(id string) (RuntimePlugin, error) { return r.runtimes.get(id, r.goos) }

// DefaultRuntime returns the configured default runtime when available on the
// current OS, falling back to the first OS-compatible registered runtime.
func (r *Registry) DefaultRuntime() (RuntimePlugin, error) {
	return r.runtimes.defaultItem(r.defaults.Runtime, r.goos)
}

// ResolveRuntime returns Runtime(id) when id is non-empty, or DefaultRuntime().
func (r *Registry) ResolveRuntime(id string) (RuntimePlugin, error) {
	return r.runtimes.resolve(id, r.defaults.Runtime, r.goos)
}

// Agents returns OS-compatible registered coding agents in registration order.
func (r *Registry) Agents() []AgentPlugin { return r.agents.available(r.goos) }

// AllAgents returns every registered coding agent regardless of platform.
func (r *Registry) AllAgents() []AgentPlugin { return r.agents.all() }

// Agent looks up a registered coding agent by ID and checks OS compatibility.
func (r *Registry) Agent(id string) (AgentPlugin, error) { return r.agents.get(id, r.goos) }

// DefaultAgent returns the configured default coding agent when available on
// the current OS, falling back to the first OS-compatible registered agent.
func (r *Registry) DefaultAgent() (AgentPlugin, error) {
	return r.agents.defaultItem(r.defaults.Agent, r.goos)
}

// ResolveAgent returns Agent(id) when id is non-empty, or DefaultAgent().
func (r *Registry) ResolveAgent(id string) (AgentPlugin, error) {
	return r.agents.resolve(id, r.defaults.Agent, r.goos)
}

// Providers returns OS-compatible registered inference providers in order.
func (r *Registry) Providers() []ProviderPlugin { return r.providers.available(r.goos) }

// AllProviders returns every registered inference provider regardless of OS.
func (r *Registry) AllProviders() []ProviderPlugin { return r.providers.all() }

// Provider looks up a registered inference provider plugin by kind ID.
func (r *Registry) Provider(id string) (ProviderPlugin, error) { return r.providers.get(id, r.goos) }

// DefaultProvider returns the configured default provider when available,
// falling back to the first OS-compatible registered provider.
func (r *Registry) DefaultProvider() (ProviderPlugin, error) {
	return r.providers.defaultItem(r.defaults.Provider, r.goos)
}

// CredentialStores returns OS-compatible registered credential stores in order.
func (r *Registry) CredentialStores() []CredentialStorePlugin { return r.stores.available(r.goos) }

// AllCredentialStores returns every registered credential store regardless of OS.
func (r *Registry) AllCredentialStores() []CredentialStorePlugin { return r.stores.all() }

// CredentialStore looks up a registered credential store by ID.
func (r *Registry) CredentialStore(id string) (CredentialStorePlugin, error) {
	return r.stores.get(id, r.goos)
}

// DefaultCredentialStore returns the configured default credential store when
// OS-available, otherwise the OS-compatible store with the highest Priority()
// (breaking ties by registration order).
func (r *Registry) DefaultCredentialStore() (CredentialStorePlugin, error) {
	if r.defaults.CredentialStore != "" {
		if p, ok := r.stores.byID[r.defaults.CredentialStore]; ok && p.Meta().SupportsPlatform(r.goos) {
			return p, nil
		}
	}
	avail := r.stores.available(r.goos)
	if len(avail) == 0 {
		return nil, fmt.Errorf("no credential store plugin is available for platform %s", r.goos)
	}
	best := avail[0]
	for _, candidate := range avail[1:] {
		if candidate.Priority() > best.Priority() {
			best = candidate
		}
	}
	return best, nil
}

// ResolveCredentialStore returns CredentialStore(id) when id is non-empty, or
// DefaultCredentialStore().
func (r *Registry) ResolveCredentialStore(id string) (CredentialStorePlugin, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return r.DefaultCredentialStore()
	}
	return r.CredentialStore(trimmed)
}

// SecretSources returns OS-compatible registered project secret sources.
func (r *Registry) SecretSources() []ProjectSecretSourcePlugin { return r.sources.available(r.goos) }

// AllSecretSources returns every registered project secret source regardless of OS.
func (r *Registry) AllSecretSources() []ProjectSecretSourcePlugin { return r.sources.all() }

// SecretSource looks up a registered project secret source by ID.
func (r *Registry) SecretSource(id string) (ProjectSecretSourcePlugin, error) {
	return r.sources.get(id, r.goos)
}

// DefaultSecretSource returns the configured default project secret source when
// OS-available, falling back to the first OS-compatible registered source.
func (r *Registry) DefaultSecretSource() (ProjectSecretSourcePlugin, error) {
	return r.sources.defaultItem(r.defaults.SecretSource, r.goos)
}

// ResolveSecretSource returns SecretSource(id) when id is non-empty, or
// DefaultSecretSource().
func (r *Registry) ResolveSecretSource(id string) (ProjectSecretSourcePlugin, error) {
	return r.sources.resolve(id, r.defaults.SecretSource, r.goos)
}
