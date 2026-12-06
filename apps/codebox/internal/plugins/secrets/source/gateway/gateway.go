// Package gateway implements the remote ProjectSecretSourcePlugin talking to
// the stateless codebox-server development-secrets gateway over HTTPS.
//
// Security invariants enforced here:
//   - Requires a valid canonical UUIDv4 projectId (packages/secrets.ValidateProjectID).
//   - Requires an absolute HTTPS server URL without userinfo, query, or fragment.
//   - Reads the bearer session token exclusively from the host CredentialStore
//     ("codebox-server"), never from project files or argv.
//   - Enforces same-origin redirects (max 10 hops) so bearer tokens cannot leak
//     to untrusted origins.
//   - Performs exactly one batch POST /v1/projects/<id>/resolve per invocation
//     and fails closed if any approved component or variable is absent.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/internal/storeutil"
	"github.com/etalab-ia/codebox/packages/secrets"
)

const (
	// PluginID is the stable machine identifier for the remote gateway secret source.
	PluginID = "gateway"

	// CredentialGatewaySession is the host CredentialStore key holding the
	// authenticated codebox-server bearer session token.
	CredentialGatewaySession plugin.CredentialKind = "codebox-server"

	serverURLEnvVar  = "CODEBOX_SERVER_URL"
	maxResponseBytes = 4 << 20 // 4 MiB
)

var (
	_ plugin.ProjectSecretSourcePlugin = (*Plugin)(nil)
	_ plugin.ProjectSecretValueSource  = (*Source)(nil)
)

// Config holds the JSON configuration accepted by Plugin.Open.
type Config struct {
	ProjectID string `json:"projectId"`
	ServerURL string `json:"serverUrl,omitempty"`
	Scope     string `json:"scope,omitempty"`
}

// Plugin registers the stateless codebox-server gateway secret source.
type Plugin struct {
	// DefaultServerURL is the optional build-time gateway HTTPS endpoint.
	DefaultServerURL string
	// EnvLookup optionally overrides os.Getenv in tests.
	EnvLookup func(string) string
}

// New returns a new gateway ProjectSecretSourcePlugin with an optional
// build-time default server URL.
func New(defaultServerURL string) *Plugin {
	return &Plugin{DefaultServerURL: strings.TrimSpace(defaultServerURL)}
}

func (p *Plugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          PluginID,
		DisplayName: "Passerelle codebox-server",
		Description: "Résout les secrets de développement en mémoire depuis une passerelle HTTPS codebox-server.",
		TrustNotice: "Les valeurs de secrets sont récupérées en mémoire via HTTPS auprès de la passerelle configurée à l'aide de votre session hôte.",
	}
}

func (p *Plugin) Capabilities() plugin.ProjectSecretSourceCapabilities {
	return plugin.ProjectSecretSourceCapabilities{
		Remote: true,
	}
}

func (p *Plugin) ConfigFields() []plugin.FieldSpec {
	return []plugin.FieldSpec{
		{
			Key:         "projectId",
			Label:       "Identifiant de projet (UUIDv4)",
			Description: "Identifiant canonique du projet déclaré auprès de la passerelle.",
			Kind:        plugin.FieldString,
			Required:    true,
		},
		{
			Key:         "serverUrl",
			Label:       "URL HTTPS de la passerelle",
			Description: "Adresse HTTPS absolue de codebox-server (remplace CODEBOX_SERVER_URL).",
			Kind:        plugin.FieldURL,
			EnvVar:      serverURLEnvVar,
		},
		{
			Key:         "scope",
			Label:       "Portée de résolution",
			Description: "Portée optionnelle transmise à l'API de résolution de la passerelle.",
			Kind:        plugin.FieldString,
			Advanced:    true,
		},
	}
}

// Open validates the project ID, HTTPS server URL, and host session token,
// returning a batch resolver bound to the trusted gateway origin.
func (p *Plugin) Open(ctx context.Context, rawCfg json.RawMessage, hostStore plugin.CredentialStore, httpClient *http.Client) (plugin.ProjectSecretValueSource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var cfg Config
	if err := storeutil.DecodeStrictJSON(rawCfg, &cfg); err != nil {
		return nil, fmt.Errorf("configuration de la passerelle de secrets invalide : %w", err)
	}
	if err := secrets.ValidateProjectID(cfg.ProjectID); err != nil {
		return nil, err
	}
	baseURL, parsedURL, err := p.resolveServerURL(cfg.ServerURL)
	if err != nil {
		return nil, err
	}
	if hostStore == nil {
		return nil, errors.New("un trousseau d'identifiants hôte est requis pour lire la session de passerelle")
	}
	token, err := hostStore.Get(ctx, CredentialGatewaySession)
	if err != nil {
		return nil, fmt.Errorf("session de passerelle absente ; lancez 'codebox secrets login' : %w", err)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errors.New("aucune session de passerelle ; lancez 'codebox secrets login'")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Source{
		baseURL:    baseURL,
		projectID:  cfg.ProjectID,
		scope:      strings.TrimSpace(cfg.Scope),
		token:      token,
		httpClient: trustedOriginHTTPClient(parsedURL, httpClient),
	}, nil
}

func (p *Plugin) resolveServerURL(explicit string) (string, *url.URL, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		lookup := p.EnvLookup
		if lookup == nil {
			lookup = os.Getenv
		}
		raw = strings.TrimSpace(lookup(serverURLEnvVar))
	}
	if raw == "" {
		raw = strings.TrimSpace(p.DefaultServerURL)
	}
	if raw == "" {
		return "", nil, fmt.Errorf("%w : URL de la passerelle absente (définissez CODEBOX_SERVER_URL)", plugin.ErrSecretSourceUnconfigured)
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", nil, errors.New("l'URL de la passerelle doit être une URL https absolue sans identifiants, paramètres de requête ni fragment")
	}
	u.Scheme = "https"
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u.String(), u, nil
}

// Source resolves approved project secrets from codebox-server in a single
// HTTPS batch request.
type Source struct {
	baseURL    string
	projectID  string
	scope      string
	token      string
	httpClient *http.Client
}

// ResolveProjectSecretValues fetches all requested components in a single
// POST /v1/projects/<projectId>/resolve call and fails closed if any requested
// component or variable is missing from the returned bundle.
func (s *Source) ResolveProjectSecretValues(ctx context.Context, requests []plugin.ProjectSecretValueRequest) (map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make(map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue, len(requests))
	if len(requests) == 0 {
		return out, nil
	}

	components := make([]string, 0, len(requests))
	seenComponent := make(map[string]bool, len(requests))
	for _, req := range requests {
		if strings.TrimSpace(req.Identity.Component) == "" || strings.TrimSpace(req.Identity.Name) == "" {
			return nil, fmt.Errorf("identité de secret de projet invalide : %s", req.Identity.String())
		}
		if !seenComponent[req.Identity.Component] {
			seenComponent[req.Identity.Component] = true
			components = append(components, req.Identity.Component)
		}
	}

	resolved, err := s.resolveBundle(ctx, components)
	if err != nil {
		return nil, err
	}
	if resolved.ProjectID != "" && resolved.ProjectID != s.projectID {
		return nil, fmt.Errorf("la passerelle a renvoyé un lot pour le projet inattendu %q", resolved.ProjectID)
	}

	for _, req := range requests {
		vars, ok := resolved.Components[req.Identity.Component]
		if !ok {
			return nil, fmt.Errorf("le lot de secrets de la passerelle ne contient pas le composant %s (révision %d)", req.Identity.Component, resolved.Revision)
		}
		value, ok := vars[req.Identity.Name]
		if !ok {
			return nil, fmt.Errorf("le lot de secrets de la passerelle ne contient pas la variable %s dans %s (révision %d)", req.Identity.Name, req.Identity.Component, resolved.Revision)
		}
		out[req.Identity] = plugin.ProjectSecretValue{
			Value:     value,
			Source:    PluginID,
			Reference: fmt.Sprintf("gateway-%s-rev-%d/%s", s.projectID, resolved.Revision, req.Reference),
		}
	}
	return out, nil
}

func (s *Source) resolveBundle(ctx context.Context, components []string) (secrets.ResolveResponse, error) {
	var out secrets.ResolveResponse
	payload, err := json.Marshal(secrets.ResolveRequest{
		Scope:      s.scope,
		Components: components,
	})
	if err != nil {
		return out, fmt.Errorf("échec de l'encodage de la requête vers la passerelle : %w", err)
	}
	endpoint := s.baseURL + "/v1/projects/" + url.PathEscape(s.projectID) + "/resolve"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return out, fmt.Errorf("passerelle injoignable : %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return out, fmt.Errorf("réponse de la passerelle illisible : %w", err)
	}
	if len(raw) > maxResponseBytes {
		return out, errors.New("la réponse de la passerelle dépasse la taille maximale autorisée")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, decodeAPIError(resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("la réponse de la passerelle n'est pas du JSON valide : %w", err)
	}
	return out, nil
}

func decodeAPIError(status int, raw []byte) error {
	var apiErr secrets.APIError
	if err := json.Unmarshal(raw, &apiErr); err == nil && apiErr.Code != "" {
		return fmt.Errorf("passerelle %d : %w", status, apiErr)
	}
	return fmt.Errorf("la passerelle a renvoyé HTTP %d", status)
}

func trustedOriginHTTPClient(trusted *url.URL, client *http.Client) *http.Client {
	cloned := *client
	previous := cloned.CheckRedirect
	cloned.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("arrêt après 10 redirections de la passerelle")
		}
		if !sameOrigin(trusted, req.URL) {
			return errors.New("redirection refusée hors de l'origine de confiance de la passerelle")
		}
		if previous != nil {
			return previous(req, via)
		}
		return nil
	}
	return &cloned
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil || a.User != nil || b.User != nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && originHostPort(a) == originHostPort(b)
}

func originHostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}
