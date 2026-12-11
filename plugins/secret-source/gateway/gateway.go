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

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/storeutil"
	"github.com/etalab-ia/codebox/packages/secrets"
)

const (
	// PluginID is the stable machine identifier for the remote gateway secret source.
	PluginID = "gateway"

	// CredentialGatewaySession is the host CredentialStore key holding the
	// authenticated codebox-server bearer session token.
	CredentialGatewaySession plugins.CredentialKind = "codebox-server"

	serverURLEnvVar  = "CODEBOX_SERVER_URL"
	maxResponseBytes = 4 << 20 // 4 MiB
)

var (
	_ plugins.ProjectSecretSourcePlugin = (*Plugin)(nil)
	_ plugins.ProjectSecretValueSource  = (*Source)(nil)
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

func (p *Plugin) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{
		ID:          PluginID,
		DisplayName: catalog.T("meta.display_name"),
		Description: catalog.T("meta.description"),
		TrustNotice: catalog.T("meta.trust_notice"),
	}
}

func (p *Plugin) Capabilities() plugins.ProjectSecretSourceCapabilities {
	return plugins.ProjectSecretSourceCapabilities{
		Remote: true,
	}
}

func (p *Plugin) ConfigFields() []plugins.FieldSpec {
	return []plugins.FieldSpec{
		{
			Key:         "projectId",
			Label:       catalog.T("field.projectId.label"),
			Description: catalog.T("field.projectId.description"),
			Kind:        plugins.FieldString,
			Required:    true,
		},
		{
			Key:         "serverUrl",
			Label:       catalog.T("field.serverUrl.label"),
			Description: catalog.T("field.serverUrl.description"),
			Kind:        plugins.FieldURL,
			EnvVar:      serverURLEnvVar,
		},
		{
			Key:         "scope",
			Label:       catalog.T("field.scope.label"),
			Description: catalog.T("field.scope.description"),
			Kind:        plugins.FieldString,
			Advanced:    true,
		},
	}
}

// Open validates the project ID, HTTPS server URL, and host session token,
// returning a batch resolver bound to the trusted gateway origin.
func (p *Plugin) Open(ctx context.Context, rawCfg json.RawMessage, hostStore plugins.CredentialStore, httpClient *http.Client) (plugins.ProjectSecretValueSource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var cfg Config
	if err := storeutil.DecodeStrictJSON(rawCfg, &cfg); err != nil {
		return nil, fmt.Errorf("invalid secret gateway configuration: %w", err)
	}
	if err := secrets.ValidateProjectID(cfg.ProjectID); err != nil {
		return nil, err
	}
	baseURL, parsedURL, err := p.resolveServerURL(cfg.ServerURL)
	if err != nil {
		return nil, err
	}
	if hostStore == nil {
		return nil, errors.New("host credential store is required to read the gateway session")
	}
	token, err := hostStore.Get(ctx, CredentialGatewaySession)
	if err != nil {
		return nil, fmt.Errorf("missing gateway session; run 'codebox secrets login': %w", err)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errors.New("no gateway session; run 'codebox secrets login'")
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
		return "", nil, fmt.Errorf("%w: missing gateway URL (set CODEBOX_SERVER_URL)", plugins.ErrSecretSourceUnconfigured)
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", nil, errors.New("gateway URL must be an absolute https URL without userinfo, query parameters, or fragment")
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
func (s *Source) ResolveProjectSecretValues(ctx context.Context, requests []plugins.ProjectSecretValueRequest) (map[plugins.ProjectSecretIdentity]plugins.ProjectSecretValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make(map[plugins.ProjectSecretIdentity]plugins.ProjectSecretValue, len(requests))
	if len(requests) == 0 {
		return out, nil
	}

	components := make([]string, 0, len(requests))
	seenComponent := make(map[string]bool, len(requests))
	for _, req := range requests {
		if strings.TrimSpace(req.Identity.Component) == "" || strings.TrimSpace(req.Identity.Name) == "" {
			return nil, fmt.Errorf("invalid project secret identity: %s", req.Identity.String())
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
		return nil, fmt.Errorf("gateway returned a bundle for unexpected project %q", resolved.ProjectID)
	}

	for _, req := range requests {
		vars, ok := resolved.Components[req.Identity.Component]
		if !ok {
			return nil, fmt.Errorf("gateway secret bundle is missing component %s (revision %d)", req.Identity.Component, resolved.Revision)
		}
		value, ok := vars[req.Identity.Name]
		if !ok {
			return nil, fmt.Errorf("gateway secret bundle is missing variable %s in %s (revision %d)", req.Identity.Name, req.Identity.Component, resolved.Revision)
		}
		out[req.Identity] = plugins.ProjectSecretValue{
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
		return out, fmt.Errorf("failed to encode gateway request: %w", err)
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
		return out, fmt.Errorf("gateway unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return out, fmt.Errorf("could not read gateway response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return out, errors.New("gateway response exceeds maximum allowed size")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, decodeAPIError(resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("gateway response is not valid JSON: %w", err)
	}
	return out, nil
}

func decodeAPIError(status int, raw []byte) error {
	var apiErr secrets.APIError
	if err := json.Unmarshal(raw, &apiErr); err == nil && apiErr.Code != "" {
		return fmt.Errorf("gateway %d: %w", status, apiErr)
	}
	return fmt.Errorf("gateway returned HTTP %d", status)
}

func trustedOriginHTTPClient(trusted *url.URL, client *http.Client) *http.Client {
	cloned := *client
	previous := cloned.CheckRedirect
	cloned.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 gateway redirects")
		}
		if !sameOrigin(trusted, req.URL) {
			return errors.New("refused redirect outside trusted gateway origin")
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
