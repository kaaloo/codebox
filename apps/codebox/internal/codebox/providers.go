package codebox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
)

// This file implements the inference-platform model introduced by issue #180:
// a setup run can connect an OpenAI-compatible platform, Mistral AI, and a
// host-local server, each with its own credential and model list.
//
// A platform's base URL is security-relevant: it decides the only host that
// may ever receive the platform's credential through the secret proxy. The
// rules live here, next to the type, so the wizard, the settings validator
// and the binding registry cannot drift apart.

// ProviderKind identifies one inference platform kind.
type ProviderKind string

const (
	// ProviderOpenAICompatible is an OpenAI-compatible platform (e.g. OpenAI,
	// Scaleway, OpenRouter, or any custom HTTPS OpenAI-compatible endpoint).
	ProviderOpenAICompatible ProviderKind = "openai-compatible"
	// ProviderMistral is Mistral AI's hosted API.
	ProviderMistral ProviderKind = "mistral"
	// ProviderLocal is a host-local OpenAI-compatible model server (Ollama,
	// LM Studio, llama.cpp) used on Microsandbox only (#447).
	ProviderLocal ProviderKind = "local"
)

const (
	// DefaultOpenAICompatibleName is the display name for the default
	// OpenAI-compatible platform when no custom name is configured.
	DefaultOpenAICompatibleName = "OpenAI Compatible"
	// DefaultOpenAICompatibleBaseURL is the fallback base URL when no provider
	// settings have been configured yet.
	DefaultOpenAICompatibleBaseURL = "https://api.openai.com/v1"
	// DefaultOpenAICompatibleHost is the canonical host of
	// DefaultOpenAICompatibleBaseURL.
	DefaultOpenAICompatibleHost = "api.openai.com"
	// mistralBaseURL is Mistral AI's API base URL, fixed so a typo cannot send
	// the Mistral key to another host.
	mistralBaseURL = "https://api.mistral.ai/v1"
	// LocalModelHost is the guest-side hostname Microsandbox routes to the
	// host loopback interface (#447).
	LocalModelHost = "host.microsandbox.internal"
)

// LocalServerCandidate describes a detected host-local OpenAI-compatible server.
type LocalServerCandidate struct {
	Name    string
	Port    int
	BaseURL string
	Models  []string
}

// DefaultLocalServerPorts lists the standard local model server ports probed
// during discovery (#447).
var DefaultLocalServerPorts = []struct {
	Port int
	Name string
}{
	{Port: 11434, Name: "Ollama"},
	{Port: 1234, Name: "LM Studio"},
	{Port: 8080, Name: "llama.cpp"},
}

const (
	// MistralAPIKeyEnv is the guest variable holding the Mistral key.
	MistralAPIKeyEnv = "MISTRAL_API_KEY"
	// OpenAICompatibleAPIKeyEnv is the guest variable holding the
	// OpenAI-compatible platform key.
	OpenAICompatibleAPIKeyEnv = "OPENAI_COMPATIBLE_API_KEY"
)

// AllProviderAPIKeyEnvs lists every default managed platform credential
// variable, for stale-registration cleanup and reserved-name protection.
func AllProviderAPIKeyEnvs() []string {
	return []string{OpenAICompatibleAPIKeyEnv, MistralAPIKeyEnv}
}

// ProviderGuestAPIKeyEnv returns the deterministic guest environment variable
// holding the API key for a provider instance. Default singletons keep their
// standard names; custom instances derive CODEBOX_PROVIDER_<ID>_API_KEY
// matching internal/plugins/provider/internal/openaihttp.GuestEnvForInstance.
func ProviderGuestAPIKeyEnv(kind ProviderKind, instanceID string) string {
	id := strings.TrimSpace(instanceID)
	if id == "" {
		id = string(kind)
	}
	switch {
	case kind == ProviderMistral && id == string(ProviderMistral):
		return MistralAPIKeyEnv
	case kind == ProviderOpenAICompatible && id == string(ProviderOpenAICompatible):
		return OpenAICompatibleAPIKeyEnv
	case kind == ProviderLocal:
		return ""
	default:
		var b strings.Builder
		b.WriteString("CODEBOX_PROVIDER_")
		for i := 0; i < len(id); i++ {
			c := id[i]
			switch {
			case c >= 'a' && c <= 'z':
				b.WriteByte(c - ('a' - 'A'))
			case c >= 'A' && c <= 'Z':
				b.WriteByte(c)
			case c >= '0' && c <= '9':
				b.WriteByte(c)
			default:
				b.WriteByte('_')
			}
		}
		b.WriteString("_API_KEY")
		return b.String()
	}
}

// IsProviderAPIKeyEnv reports whether env is a reserved managed inference
// provider credential variable (default or multi-instance).
func IsProviderAPIKeyEnv(env string) bool {
	for _, fixed := range AllProviderAPIKeyEnvs() {
		if env == fixed {
			return true
		}
	}
	return strings.HasPrefix(env, "CODEBOX_PROVIDER_") && strings.HasSuffix(env, "_API_KEY") && len(env) > len("CODEBOX_PROVIDER__API_KEY")
}

// ProviderSettings is the persisted, non-secret description of one connected
// platform. Credentials live in the credential store, never here.
type ProviderSettings struct {
	// ID is the unique provider instance identifier (e.g. "openai-compatible",
	// "openrouter"). Empty defaults to string(Kind).
	ID   string       `json:"id,omitempty"`
	Kind ProviderKind `json:"kind"`
	// Name is the display name. Required for an OpenAI-compatible platform
	// (the user names it); the built-in names apply to the other kinds.
	Name string `json:"name,omitempty"`
	// BaseURL is the OpenAI-compatible or local platform's base URL. Empty for
	// Mistral, whose endpoint is fixed.
	BaseURL string `json:"baseURL,omitempty"`
	// CredentialRef names a machine-store entry, never a credential value.
	// Provider references are bound to the resolved provider host.
	CredentialRef string `json:"credentialRef,omitempty"`
	// Config holds optional plugin-owned non-secret JSON configuration.
	Config json.RawMessage `json:"config,omitempty"`
}

// InferenceProvider is a resolved platform: its instance identity, its
// endpoint, its credential binding and the only host that may receive that
// credential.
type InferenceProvider struct {
	// ID is the unique instance identifier (e.g. "openai-compatible",
	// "openrouter"). Empty defaults to string(Kind) via InstanceID().
	ID      string
	Kind    ProviderKind
	Name    string
	BaseURL string
	// CatalogueURL is the models listing endpoint.
	CatalogueURL string
	// CredentialKind is the legacy store entry holding the platform key.
	CredentialKind CredentialKind
	// CredentialRef is the explicit machine-store reference for this project.
	// Empty preserves the legacy environment/fixed-entry resolution chain.
	CredentialRef string
	// APIKeyEnv is the guest variable the key is exposed under.
	APIKeyEnv string
	// Host is the DNS name the secret proxy may send the key to (or
	// LocalModelHost for ProviderLocal).
	Host string
	// LocalPort is the host loopback TCP port for ProviderLocal (0 for remote
	// providers).
	LocalPort int
	// NoKey is true for providers that require no API key (ProviderLocal).
	NoKey bool
	// Config preserves optional plugin-owned non-secret JSON configuration
	// (e.g. {"protocol":"openai-responses"}) for plugin resolution and
	// capability validation.
	Config json.RawMessage
}

// InstanceID returns the canonical instance identifier for p, falling back to
// string(p.Kind) when ID is empty.
func (p InferenceProvider) InstanceID() string {
	if id := strings.TrimSpace(p.ID); id != "" {
		return id
	}
	return string(p.Kind)
}

// DefaultProviderSettings is the default single-platform configuration used
// when settings.Providers is empty.
func DefaultProviderSettings() []ProviderSettings {
	return []ProviderSettings{{
		ID:      string(ProviderOpenAICompatible),
		Kind:    ProviderOpenAICompatible,
		Name:    DefaultOpenAICompatibleName,
		BaseURL: DefaultOpenAICompatibleBaseURL,
	}}
}

// ResolveProviders validates the configured platforms and applies their
// built-in defaults. Multiple instances of the same provider kind (for example
// two openai-compatible endpoints) are supported when they carry distinct
// instance IDs, distinct guest env variables, and disjoint endpoint hosts.
func ResolveProviders(settings []ProviderSettings) ([]InferenceProvider, error) {
	if len(settings) == 0 {
		settings = DefaultProviderSettings()
	}
	seenIDs := map[string]bool{}
	hosts := map[string]string{}
	guestEnvs := map[string]string{}
	out := make([]InferenceProvider, 0, len(settings))
	for _, s := range settings {
		p, err := ResolveProvider(s)
		if err != nil {
			return nil, err
		}
		id := p.InstanceID()
		if seenIDs[id] {
			return nil, fmt.Errorf("la plateforme %s est configurée plusieurs fois", id)
		}
		seenIDs[id] = true
		if err := ValidateProviderCredentialRef(p, p.CredentialRef); err != nil {
			return nil, err
		}
		if !p.NoKey {
			if prev, dup := hosts[p.Host]; dup {
				return nil, fmt.Errorf("les plateformes %s et %s partagent l'hôte %s : un identifiant ne doit avoir qu'une seule destination", prev, id, p.Host)
			}
			hosts[p.Host] = id
			if prev, dup := guestEnvs[p.APIKeyEnv]; dup {
				return nil, fmt.Errorf("les plateformes %s et %s partagent la variable d'environnement %s", prev, id, p.APIKeyEnv)
			}
			guestEnvs[p.APIKeyEnv] = id
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("au moins une plateforme d'inférence est requise")
	}
	return out, nil
}

// ResolveProvider validates one platform definition.
func ResolveProvider(s ProviderSettings) (InferenceProvider, error) {
	id := strings.TrimSpace(s.ID)
	if id == "" {
		id = string(s.Kind)
	}
	switch s.Kind {
	case ProviderMistral:
		if strings.TrimSpace(s.BaseURL) != "" && normalizeBaseURL(s.BaseURL) != mistralBaseURL {
			return InferenceProvider{}, fmt.Errorf("Mistral AI utilise un endpoint fixe ; supprimez l'URL de base personnalisée")
		}
		host, err := providerHost(mistralBaseURL)
		if err != nil {
			return InferenceProvider{}, err
		}
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = "Mistral AI"
		}
		return InferenceProvider{
			ID: id, Kind: ProviderMistral, Name: name, BaseURL: mistralBaseURL,
			CatalogueURL: mistralBaseURL + "/models", CredentialKind: CredentialMistral, CredentialRef: s.CredentialRef,
			APIKeyEnv: ProviderGuestAPIKeyEnv(ProviderMistral, id), Host: host, Config: cloneRawJSON(s.Config),
		}, nil
	case ProviderOpenAICompatible:
		name := strings.TrimSpace(s.Name)
		if name == "" {
			return InferenceProvider{}, fmt.Errorf("une plateforme compatible OpenAI a besoin d'un nom")
		}
		base, err := normalizeProviderBaseURL(s.BaseURL)
		if err != nil {
			return InferenceProvider{}, err
		}
		host, err := providerHost(base)
		if err != nil {
			return InferenceProvider{}, err
		}
		return InferenceProvider{
			ID: id, Kind: ProviderOpenAICompatible, Name: name, BaseURL: base,
			CatalogueURL: base + "/models", CredentialKind: CredentialOpenAICompatible, CredentialRef: s.CredentialRef,
			APIKeyEnv: ProviderGuestAPIKeyEnv(ProviderOpenAICompatible, id), Host: host, Config: cloneRawJSON(s.Config),
		}, nil
	case ProviderLocal:
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = "Serveur local"
		}
		base, port, err := normalizeLocalBaseURL(s.BaseURL)
		if err != nil {
			return InferenceProvider{}, err
		}
		return InferenceProvider{
			ID: id, Kind: ProviderLocal, Name: name, BaseURL: base,
			CatalogueURL: base + "/models", CredentialRef: s.CredentialRef,
			Host: LocalModelHost, LocalPort: port, NoKey: true, Config: cloneRawJSON(s.Config),
		}, nil
	default:
		return InferenceProvider{}, fmt.Errorf("type de plateforme d'inférence inconnu %q", s.Kind)
	}
}

// LocalGuestBaseURL returns the guest-side base URL used inside Microsandbox
// to reach a host-local OpenAI-compatible server on port (#447).
func LocalGuestBaseURL(port int) string {
	return fmt.Sprintf("http://%s:%d/v1", LocalModelHost, port)
}

// normalizeLocalBaseURL validates a host-local OpenAI-compatible server URL
// (http://localhost:<port>/v1 or http://127.0.0.1:<port>/v1) and returns its
// canonical form and port.
func normalizeLocalBaseURL(raw string) (string, int, error) {
	base := normalizeBaseURL(raw)
	if base == "" {
		return "", 0, fmt.Errorf("une URL de base locale (http://localhost:<port>/v1) est requise pour un serveur local")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", 0, fmt.Errorf("URL de base locale invalide : %w", err)
	}
	if u.Scheme != "http" {
		return "", 0, fmt.Errorf("un serveur local doit utiliser http://localhost:<port>/v1")
	}
	if u.User != nil {
		return "", 0, fmt.Errorf("l'URL de base locale ne doit pas contenir d'identifiants")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", 0, fmt.Errorf("l'URL de base locale ne doit pas contenir de chaîne de requête ni de fragment")
	}
	host := strings.ToLower(u.Hostname())
	if host != "localhost" && host != "127.0.0.1" {
		return "", 0, fmt.Errorf("un serveur local doit cibler localhost ou 127.0.0.1, pas %q", host)
	}
	portStr := u.Port()
	if portStr == "" {
		return "", 0, fmt.Errorf("l'URL de base locale doit préciser un port (par exemple http://localhost:11434/v1)")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("port local invalide %q", portStr)
	}
	if u.Path != "/v1" {
		return "", 0, fmt.Errorf("l'URL de base locale doit se terminer par /v1")
	}
	return fmt.Sprintf("http://localhost:%d/v1", port), port, nil
}

// normalizeBaseURL trims a trailing slash so comparisons and catalogue URLs
// are stable.
func normalizeBaseURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// normalizeProviderBaseURL validates a user-supplied base URL and returns its
// canonical form. The proxy can only allow a DNS name, so insecure schemes,
// credentials in the URL, query strings, fragments and non-default ports are
// refused rather than silently reduced to a host that would still receive the
// key.
func normalizeProviderBaseURL(raw string) (string, error) {
	base := normalizeBaseURL(raw)
	if base == "" {
		return "", fmt.Errorf("une URL de base est requise pour une plateforme compatible OpenAI")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("URL de base invalide : %w", err)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("l'URL de base doit utiliser https")
	}
	if u.User != nil {
		return "", fmt.Errorf("l'URL de base ne doit pas contenir d'identifiants")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("l'URL de base ne doit pas contenir de chaîne de requête ni de fragment")
	}
	if port := u.Port(); port != "" && port != "443" {
		return "", fmt.Errorf("l'URL de base doit utiliser le port https par défaut")
	}
	base = strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/")
	if _, err := providerHost(base); err != nil {
		return "", err
	}
	return base, nil
}

// providerHost extracts and validates the credential destination of a base
// URL. This is the rule for an arbitrary host: the entered base URL defines
// exactly one destination, and that destination must be a DNS name the proxy
// can enforce.
func providerHost(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("URL de base invalide : %w", err)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("l'URL de base doit utiliser https")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("l'URL de base n'a pas d'hôte")
	}
	if net.ParseIP(host) != nil {
		return "", fmt.Errorf("l'URL de base doit nommer un hôte DNS, pas une adresse IP")
	}
	if !isDNSName(host) {
		return "", fmt.Errorf("%q n'est pas un nom DNS que le proxy de secrets peut autoriser", host)
	}
	return host, nil
}

// ProviderCredentialRef returns the default machine-store reference for a
// resolved provider: a host-bound <kind>:<host> reference so the same key can
// be reused by projects without making it eligible for a different destination.
func ProviderCredentialRef(provider InferenceProvider) string {
	return string(provider.CredentialKind) + ":" + provider.Host
}

// ValidateProviderCredentialRef rejects a reference whose provider or host
// does not match the destination being configured.
func ValidateProviderCredentialRef(provider InferenceProvider, ref string) error {
	ref = strings.TrimSpace(ref)
	if provider.Kind == ProviderLocal {
		if ref != "" {
			return fmt.Errorf("un serveur local n'utilise pas de clé d'API ; supprimez credentialRef %q", ref)
		}
		return nil
	}
	if ref == "" {
		return nil
	}
	expected := ProviderCredentialRef(provider)
	if ref != expected {
		return fmt.Errorf("credentialRef %q n'appartient pas à la plateforme %s et à l'hôte %s ; référence attendue : %s", ref, provider.Kind, provider.Host, expected)
	}
	return nil
}

// ValidateProjectProviders ensures a repository-controlled project manifest
// cannot redirect a host-owned OpenAI-compatible credential (either the
// default OPENAI_COMPATIBLE_API_KEY / fixed "openai-compatible" store entry or
// a custom instance's CODEBOX_PROVIDER_<ID>_API_KEY) to an endpoint the host
// never configured for that instance.
//
// Mistral has a fixed, code-owned host. A project OpenAI-compatible provider
// with an explicit host-bound credentialRef resolves only the store entry
// bound to that exact host. Without a credentialRef, a project-defined
// OpenAI-compatible provider is accepted only when the host's own user
// settings already configure that same credential-bearing instance (same
// instance ID and API-key env) without a credentialRef for the same canonical
// host.
func ValidateProjectProviders(projectProviders, userProviders []ProviderSettings) error {
	if len(projectProviders) == 0 {
		return nil
	}
	resolvedProject, err := ResolveProviders(projectProviders)
	if err != nil {
		return err
	}
	effectiveUserProviders := userProviders
	if len(effectiveUserProviders) == 0 {
		effectiveUserProviders = DefaultProviderSettings()
	}
	type instanceHostKey struct {
		instanceID string
		apiKeyEnv  string
		host       string
	}
	approvedUserInstances := map[instanceHostKey]bool{}
	approvedLocalPorts := map[int]bool{}
	for _, us := range effectiveUserProviders {
		if us.Kind == ProviderLocal {
			if p, rerr := ResolveProvider(us); rerr == nil && p.LocalPort > 0 {
				approvedLocalPorts[p.LocalPort] = true
			}
			continue
		}
		if us.Kind != ProviderOpenAICompatible || strings.TrimSpace(us.CredentialRef) != "" {
			continue
		}
		if p, rerr := ResolveProvider(us); rerr == nil {
			approvedUserInstances[instanceHostKey{
				instanceID: p.InstanceID(),
				apiKeyEnv:  p.APIKeyEnv,
				host:       p.Host,
			}] = true
		}
	}
	for _, p := range resolvedProject {
		if p.Kind == ProviderLocal {
			if !approvedLocalPorts[p.LocalPort] {
				return fmt.Errorf(
					"le serveur local du projet (port %d) n'est pas approuvé dans vos réglages locaux ; un repo ne peut pas ouvrir un port loopback du poste sans approbation sur le poste",
					p.LocalPort,
				)
			}
			continue
		}
		if p.Kind != ProviderOpenAICompatible || strings.TrimSpace(p.CredentialRef) != "" {
			continue
		}
		key := instanceHostKey{
			instanceID: p.InstanceID(),
			apiKeyEnv:  p.APIKeyEnv,
			host:       p.Host,
		}
		if !approvedUserInstances[key] {
			ref := ProviderCredentialRef(p)
			return fmt.Errorf(
				"la plateforme compatible OpenAI du projet (%s) n'indique pas de credentialRef et son hôte n'est pas approuvé dans vos réglages locaux pour un identifiant hérité ; ajoutez credentialRef %q dans le manifeste du projet et enregistrez la clé avec 'codebox auth add %s'",
				p.Host, ref, ref,
			)
		}
	}
	return nil
}

// IsProviderCredentialRef reports whether ref is the canonical <kind>:<host>
// form accepted by auth add/remove for rotation and revocation. It validates
// syntax only; runtime delivery still validates the destination against the
// resolved provider.
func IsProviderCredentialRef(ref string) bool {
	kind, host, found := strings.Cut(strings.TrimSpace(ref), ":")
	if !found || (kind != string(ProviderMistral) && kind != string(ProviderOpenAICompatible)) {
		return false
	}
	if host == "" || host != strings.ToLower(host) || strings.ContainsAny(host, "/:@#?") {
		return false
	}
	canonical, err := providerHost("https://" + host)
	return err == nil && canonical == host
}

// ProviderForKind resolves a single platform kind with built-in defaults.
func ProviderForKind(kind ProviderKind) (InferenceProvider, error) {
	if kind == ProviderOpenAICompatible {
		return ResolveProvider(ProviderSettings{
			Kind:    ProviderOpenAICompatible,
			Name:    DefaultOpenAICompatibleName,
			BaseURL: DefaultOpenAICompatibleBaseURL,
		})
	}
	return ResolveProvider(ProviderSettings{Kind: kind})
}

// ProviderModelRef is the settings/OpenCode reference for a model on a
// platform ("mistral/mistral-large-latest").
func ProviderModelRef(kind ProviderKind, id string) string {
	return string(kind) + "/" + strings.TrimPrefix(id, string(kind)+"/")
}

// SplitModelRef splits "provider/model". A value without a slash is treated
// as an OpenAI-compatible model.
func SplitModelRef(ref string) (ProviderKind, string) {
	if i := strings.Index(ref, "/"); i > 0 {
		return ProviderKind(ref[:i]), ref[i+1:]
	}
	return ProviderOpenAICompatible, ref
}

// ModelRefProvider returns the platform a settings reference belongs to. Only
// the known provider prefixes denote another platform; a bare value belongs to
// the OpenAI-compatible provider, even when its API ID contains a slash
// (openai/gpt-oss-120b, Qwen/Qwen3-Coder-…).
func ModelRefProvider(ref string) ProviderKind {
	kind, _ := SplitModelRef(ref)
	switch kind {
	case ProviderOpenAICompatible, ProviderMistral, ProviderLocal:
		return kind
	}
	return ProviderOpenAICompatible
}

// ProviderModelIDs returns the checked model IDs of one platform from a
// mixed settings list. Bare IDs belong to the OpenAI-compatible provider.
func ProviderModelIDs(refs []string, kind ProviderKind) []string {
	var out []string
	for _, ref := range refs {
		if ModelRefProvider(ref) != kind {
			continue
		}
		id := ref
		if hasKnownProviderPrefix(ref) {
			_, id = SplitModelRef(ref)
		}
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// ProviderTargets builds core.ProviderTarget descriptors from resolved
// InferenceProvider entries so model references resolve through core.ModelRef.
func ProviderTargets(providers []InferenceProvider) []core.ProviderTarget {
	out := make([]core.ProviderTarget, 0, len(providers))
	for _, p := range providers {
		inst := p.InstanceID()
		out = append(out, core.ProviderTarget{
			InstanceID:  inst,
			Kind:        string(p.Kind),
			AcceptsBare: p.Kind == ProviderOpenAICompatible && inst == string(ProviderOpenAICompatible),
		})
	}
	return out
}

// ProviderInstanceModelIDs returns the checked model IDs belonging to one
// specific provider instance from a canonical v3/v9 model reference list
// ("<instanceID>/<modelID>"). It matches strictly by "<instanceID>/" prefix
// (including for the default "openai-compatible" instance) so models belonging
// to sibling instances such as "openrouter" never leak into the default
// instance.
func ProviderInstanceModelIDs(refs []string, instanceID string, kind ProviderKind) []string {
	id := strings.TrimSpace(instanceID)
	if id == "" {
		id = string(kind)
	}
	return core.FilterModelIDsForInstance(refs, id)
}

// hasKnownProviderPrefix reports whether ref starts with a managed platform
// prefix. It is what separates "mistral/mistral-large" from an API model ID
// such as "Qwen/Qwen3-Coder-30B-A3B-Instruct".
func hasKnownProviderPrefix(ref string) bool {
	i := strings.Index(ref, "/")
	if i <= 0 {
		return false
	}
	switch ProviderKind(ref[:i]) {
	case ProviderOpenAICompatible, ProviderMistral, ProviderLocal:
		return true
	}
	return false
}

// ProviderModelID splits a settings reference into its platform and model ID.
// A bare value without a managed prefix is kept verbatim under the
// OpenAI-compatible provider, so slash-containing API IDs survive.
func ProviderModelID(ref string) (ProviderKind, string) {
	if hasKnownProviderPrefix(ref) {
		return SplitModelRef(ref)
	}
	return ProviderOpenAICompatible, ref
}

// ValidateProviderKey probes a platform's models endpoint with a candidate
// key. It never performs inference and never follows a redirect, so the
// Authorization header cannot be replayed to another host.
func ValidateProviderKey(ctx context.Context, client *http.Client, p InferenceProvider, key string) CredentialProbe {
	probe := validateModelsEndpointKey(ctx, client, key, p.CatalogueURL)
	if p.Kind != ProviderOpenAICompatible && probe.Incompatible {
		// A fixed-endpoint provider cannot correct its URL in the wizard. Keep
		// these responses on the retry/continue-unverified path instead (#309).
		probe.Incompatible = false
		probe.Unreachable = true
	}
	return probe
}

// validateModelsEndpointKey is the generic OpenAI-compatible probe. It
// distinguishes the outcomes the wizard must report separately (#309): a
// rejected key, an endpoint whose URL does not serve a models listing
// (incompatible: a missing /models route, a redirect, or a non-catalogue
// body), and a TEMPORARY unavailability (transport failure, 429, 5xx),
// which must never read as an URL compatibility problem.
func validateModelsEndpointKey(ctx context.Context, client *http.Client, key, endpoint string) CredentialProbe {
	client = noRedirectClient(client)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return CredentialProbe{Unreachable: true, Detail: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
			return CredentialProbe{Unreachable: true, Detail: "délai dépassé : l'endpoint n'a pas répondu à temps"}
		}
		return CredentialProbe{Unreachable: true, Detail: err.Error()}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
		var raw struct {
			Data []json.RawMessage `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&raw); err != nil {
			return CredentialProbe{Incompatible: true, Detail: "HTTP 200 avec un corps qui n'est pas une liste de modèles"}
		}
		if raw.Data == nil {
			return CredentialProbe{Incompatible: true, Detail: "HTTP 200 sans tableau de données de modèles"}
		}
		return CredentialProbe{}
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		// A redirect almost always means a wrong base URL (moved API root,
		// missing path segment). It is never followed, so the Authorization
		// header cannot be replayed to another host.
		return CredentialProbe{Incompatible: true, Detail: fmt.Sprintf("HTTP %d (redirection non suivie : l'en-tête Authorization n'est jamais renvoyé vers un autre hôte)", resp.StatusCode)}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return CredentialProbe{Rejected: true, Detail: fmt.Sprintf("HTTP %d : la clé n'a pas été acceptée", resp.StatusCode)}
	case resp.StatusCode == http.StatusNotFound:
		return CredentialProbe{Incompatible: true, Detail: "HTTP 404 : aucune route de modèles à cette URL de base (vérifiez la racine de l'API, par exemple https://host/v1)"}
	case resp.StatusCode == http.StatusTooManyRequests:
		return CredentialProbe{Unreachable: true, Detail: "HTTP 429 : débit limité (temporaire ; réessayez plus tard)"}
	case resp.StatusCode >= 500:
		return CredentialProbe{Unreachable: true, Detail: fmt.Sprintf("HTTP %d : erreur serveur (temporaire ; réessayez plus tard)", resp.StatusCode)}
	default:
		return CredentialProbe{Unreachable: true, Detail: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
}

// FetchProviderModels reads a platform's raw model listing, returning unique
// models sorted by ID.
func FetchProviderModels(ctx context.Context, client *http.Client, p InferenceProvider, key string) ([]CatalogueModel, error) {
	catalogue, err := FetchCatalogue(ctx, client, key, p.CatalogueURL)
	if err != nil {
		return nil, err
	}
	models := make([]CatalogueModel, 0, len(catalogue.Models))
	seen := map[string]bool{}
	for _, m := range catalogue.Models {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		models = append(models, m)
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}

// ProbeLocalModelServer queries a host-local OpenAI-compatible server's
// /v1/models endpoint without credentials and returns its sorted model IDs.
func ProbeLocalModelServer(ctx context.Context, client *http.Client, baseURL string) ([]string, error) {
	base, _, err := normalizeLocalBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	catalogue, err := FetchCatalogue(probeCtx, client, "", base+"/models")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(catalogue.Models))
	for _, m := range catalogue.Models {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	return ids, nil
}

// DetectLocalModelServers probes the standard local model server ports
// (11434 Ollama, 1234 LM Studio, 8080 llama.cpp) concurrently and returns each
// reachable server with its exposed model IDs in canonical port order.
func DetectLocalModelServers(ctx context.Context, client *http.Client) []LocalServerCandidate {
	results := make([]*LocalServerCandidate, len(DefaultLocalServerPorts))
	var wg sync.WaitGroup
	for i, entry := range DefaultLocalServerPorts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			baseURL := fmt.Sprintf("http://localhost:%d/v1", entry.Port)
			models, err := ProbeLocalModelServer(ctx, client, baseURL)
			if err != nil {
				return
			}
			results[i] = &LocalServerCandidate{
				Name:    entry.Name,
				Port:    entry.Port,
				BaseURL: baseURL,
				Models:  models,
			}
		}()
	}
	wg.Wait()
	var found []LocalServerCandidate
	for _, cand := range results {
		if cand != nil {
			found = append(found, *cand)
		}
	}
	return found
}
