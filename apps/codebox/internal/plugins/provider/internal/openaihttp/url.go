// Package openaihttp provides shared HTTPS/loopback URL validation,
// redirect-safe credential probing, and OpenAI-compatible /models catalog
// parsing exclusively for provider plugins under internal/plugins/provider.
package openaihttp

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// NormalizeBaseURL trims whitespace and trailing slashes from an API base URL.
func NormalizeBaseURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// NormalizeHTTPSBaseURL validates a user-supplied HTTPS provider base URL and
// returns its canonical form alongside the canonical lowercase DNS hostname
// that becomes the sole proxy destination for this provider's credential.
func NormalizeHTTPSBaseURL(raw string) (baseURL, host string, err error) {
	base := NormalizeBaseURL(raw)
	if base == "" {
		return "", "", fmt.Errorf("une URL de base HTTPS est requise")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", "", fmt.Errorf("URL de base invalide : %w", err)
	}
	if u.Scheme != "https" {
		return "", "", fmt.Errorf("l'URL de base doit utiliser https")
	}
	if u.User != nil {
		return "", "", fmt.Errorf("l'URL de base ne doit pas contenir d'identifiants")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", "", fmt.Errorf("l'URL de base ne doit pas contenir de chaîne de requête ni de fragment")
	}
	if port := u.Port(); port != "" && port != "443" {
		return "", "", fmt.Errorf("l'URL de base doit utiliser le port https par défaut")
	}
	host = strings.ToLower(u.Hostname())
	if host == "" {
		return "", "", fmt.Errorf("l'URL de base n'a pas d'hôte")
	}
	if net.ParseIP(host) != nil {
		return "", "", fmt.Errorf("l'URL de base doit nommer un hôte DNS, pas une adresse IP")
	}
	if !plugin.IsDNSName(host) {
		return "", "", fmt.Errorf("%q n'est pas un nom DNS que le proxy de secrets peut autoriser", host)
	}
	// Strip explicit :443 and lowercase the host while preserving percent-encoded
	// path segments so reserved characters (%23, %2F, %3F) are not decoded.
	canonical := strings.TrimRight("https://"+host+u.EscapedPath(), "/")
	return canonical, host, nil
}

// NormalizeLocalBaseURL validates a host-local OpenAI-compatible server URL
// (http://localhost:<port>/v1 or http://127.0.0.1:<port>/v1) and returns its
// canonical form and TCP port.
func NormalizeLocalBaseURL(raw string) (baseURL string, port int, err error) {
	base := NormalizeBaseURL(raw)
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
	port, err = strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("port local invalide %q", portStr)
	}
	if u.Path != "/v1" {
		return "", 0, fmt.Errorf("l'URL de base locale doit se terminer par /v1")
	}
	return fmt.Sprintf("http://localhost:%d/v1", port), port, nil
}

// CatalogCacheKey derives a filesystem-safe cache key scoped to both the
// instance ID and the normalized endpoint URL, so changing an instance's base
// URL or local port never falls back to another endpoint's cached models.
func CatalogCacheKey(instanceID, endpointURL string) string {
	sum := sha256.Sum256([]byte(instanceID + "\x00" + NormalizeBaseURL(endpointURL)))
	return "provider-" + instanceID + "-" + hex.EncodeToString(sum[:8])
}

// GuestEnvForInstance derives the guest environment variable name holding a
// provider instance's API key (or placeholder under proxy transport).
//
// Well-known single/default instance IDs keep readable names
// (OPENAI_COMPATIBLE_API_KEY, MISTRAL_API_KEY); additional multi-instance IDs
// derive a collision-free CODEBOX_PROVIDER_<UPPER_SNAKE>_API_KEY variable.
func GuestEnvForInstance(kind, instanceID string) string {
	switch {
	case kind == "mistral" && instanceID == "mistral":
		return "MISTRAL_API_KEY"
	case kind == "openai-compatible" && instanceID == "openai-compatible":
		return "OPENAI_COMPATIBLE_API_KEY"
	default:
		var b strings.Builder
		b.WriteString("CODEBOX_PROVIDER_")
		for i := 0; i < len(instanceID); i++ {
			c := instanceID[i]
			switch {
			case c >= 'a' && c <= 'z':
				b.WriteByte(c - ('a' - 'A'))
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
