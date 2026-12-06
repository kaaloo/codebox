package openaihttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

const (
	maxCatalogBodyBytes = 4 << 20
	defaultHTTPTimeout  = 15 * time.Second
)

// ProbeErrorKind distinguishes credential rejection, URL incompatibility, and
// transient network/server unreachability so wizards offer the right recovery.
type ProbeErrorKind string

const (
	ProbeRejected     ProbeErrorKind = "rejected"
	ProbeIncompatible ProbeErrorKind = "incompatible"
	ProbeUnreachable  ProbeErrorKind = "unreachable"
)

// ProbeError is a typed verification error returned by VerifyModelsEndpoint.
// It never includes the candidate API key.
type ProbeError struct {
	Kind       ProbeErrorKind
	StatusCode int
	Detail     string
	Err        error
}

func (e *ProbeError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("échec de vérification du fournisseur (%s)", e.Kind)
}

func (e *ProbeError) Unwrap() error { return e.Err }

// NoRedirectClient returns a shallow copy of client that refuses to follow
// HTTP redirects, preventing an Authorization header from being replayed to a
// redirected host.
func NoRedirectClient(client *http.Client) *http.Client {
	if client == nil {
		return &http.Client{
			Timeout: defaultHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	cloned := *client
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &cloned
}

// VerifyModelsEndpoint probes an OpenAI-compatible GET /models endpoint without
// performing inference and without following redirects. When fixedEndpoint is
// true, incompatible HTTP responses (3xx/404/non-catalog body) are classified
// as ProbeUnreachable because the user cannot edit a fixed provider URL.
func VerifyModelsEndpoint(ctx context.Context, client *http.Client, endpoint, apiKey string, fixedEndpoint bool) error {
	c := NoRedirectClient(client)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return &ProbeError{Kind: ProbeUnreachable, Detail: err.Error(), Err: err}
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := c.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
			return &ProbeError{Kind: ProbeUnreachable, Detail: "délai dépassé : l'endpoint n'a pas répondu à temps", Err: err}
		}
		return &ProbeError{Kind: ProbeUnreachable, Detail: err.Error(), Err: err}
	}
	defer resp.Body.Close()

	incompatKind := ProbeIncompatible
	if fixedEndpoint {
		incompatKind = ProbeUnreachable
	}

	switch {
	case resp.StatusCode == http.StatusOK:
		var raw struct {
			Data []json.RawMessage `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxCatalogBodyBytes)).Decode(&raw); err != nil {
			return &ProbeError{Kind: incompatKind, StatusCode: resp.StatusCode, Detail: "HTTP 200 avec un corps qui n'est pas une liste de modèles", Err: err}
		}
		if raw.Data == nil {
			return &ProbeError{Kind: incompatKind, StatusCode: resp.StatusCode, Detail: "HTTP 200 sans tableau de données de modèles"}
		}
		return nil
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return &ProbeError{
			Kind:       incompatKind,
			StatusCode: resp.StatusCode,
			Detail:     fmt.Sprintf("HTTP %d (redirection non suivie : l'en-tête Authorization n'est jamais renvoyé vers un autre hôte)", resp.StatusCode),
		}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return &ProbeError{
			Kind:       ProbeRejected,
			StatusCode: resp.StatusCode,
			Detail:     fmt.Sprintf("HTTP %d : la clé n'a pas été acceptée", resp.StatusCode),
		}
	case resp.StatusCode == http.StatusNotFound:
		return &ProbeError{
			Kind:       incompatKind,
			StatusCode: resp.StatusCode,
			Detail:     "HTTP 404 : aucune route de modèles à cette URL de base (vérifiez la racine de l'API, par exemple https://host/v1)",
		}
	case resp.StatusCode == http.StatusTooManyRequests:
		return &ProbeError{
			Kind:       ProbeUnreachable,
			StatusCode: resp.StatusCode,
			Detail:     "HTTP 429 : débit limité (temporaire ; réessayez plus tard)",
		}
	case resp.StatusCode >= 500:
		return &ProbeError{
			Kind:       ProbeUnreachable,
			StatusCode: resp.StatusCode,
			Detail:     fmt.Sprintf("HTTP %d : erreur serveur (temporaire ; réessayez plus tard)", resp.StatusCode),
		}
	default:
		return &ProbeError{
			Kind:       ProbeUnreachable,
			StatusCode: resp.StatusCode,
			Detail:     fmt.Sprintf("HTTP %d", resp.StatusCode),
		}
	}
}

type wireModelEntry struct {
	ID               string `json:"id"`
	Name             string `json:"name,omitempty"`
	MaxContextLength int    `json:"max_context_length,omitempty"`
	ContextLength    int    `json:"context_length,omitempty"`
}

type wireModelsResponse struct {
	Data []wireModelEntry `json:"data"`
}

// FetchModels fetches an OpenAI-compatible GET /models listing without
// following redirects, deduplicating and sorting models by APIModelID. When
// cache is non-nil, successful fetches refresh the cache and network failures
// fall back to the last-known-good cached payload.
func FetchModels(ctx context.Context, client *http.Client, endpoint, apiKey string, cache plugin.CatalogCache, cacheKey string) ([]plugin.ModelSpec, error) {
	body, fetchErr := fetchModelsBody(ctx, client, endpoint, apiKey)
	if fetchErr == nil {
		models, parseErr := parseModelsBody(body)
		if parseErr != nil {
			fetchErr = parseErr
		} else {
			if cache != nil && cacheKey != "" {
				_ = cache.Write(ctx, cacheKey, body)
			}
			return models, nil
		}
	}

	if cache != nil && cacheKey != "" {
		if cached, ok, cerr := cache.Read(ctx, cacheKey); cerr == nil && ok {
			if models, perr := parseModelsBody(cached); perr == nil && len(models) > 0 {
				return models, nil
			}
		}
	}
	return nil, fetchErr
}

func fetchModelsBody(ctx context.Context, client *http.Client, endpoint, apiKey string) ([]byte, error) {
	c := NoRedirectClient(client)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("échec de la requête au catalogue de modèles : HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxCatalogBodyBytes))
}

func parseModelsBody(data []byte) ([]plugin.ModelSpec, error) {
	var raw wireModelsResponse
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("analyse du catalogue de modèles : %w", err)
	}
	if raw.Data == nil {
		return nil, fmt.Errorf("réponse du catalogue sans tableau de modèles")
	}
	seen := make(map[string]bool, len(raw.Data))
	out := make([]plugin.ModelSpec, 0, len(raw.Data))
	for _, entry := range raw.Data {
		id := strings.TrimSpace(entry.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ctxLen := entry.MaxContextLength
		if ctxLen <= 0 {
			ctxLen = entry.ContextLength
		}
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			name = id
		}
		out = append(out, plugin.ModelSpec{
			APIModelID: id,
			Name:       name,
			Context:    ctxLen,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].APIModelID < out[j].APIModelID })
	return out, nil
}
