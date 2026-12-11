package rtutil

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// ProbeHTTPHealth checks whether a backend-mode HTTP server responds 200 OK
// on /api/health or /global/health without following external redirects.
func ProbeHTTPHealth(ctx context.Context, client *http.Client, endpoint, username, password string) bool {
	base := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if base == "" {
		return false
	}
	if client == nil {
		client = &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	for _, path := range []string{"/api/health", "/global/health"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			continue
		}
		if username != "" || password != "" {
			req.SetBasicAuth(username, password)
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return true
		}
	}
	return false
}
