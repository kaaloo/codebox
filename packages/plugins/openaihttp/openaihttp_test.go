package openaihttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type memoryCache struct {
	data map[string][]byte
}

func (m *memoryCache) Read(_ context.Context, key string) ([]byte, bool, error) {
	v, ok := m.data[key]
	return v, ok, nil
}

func (m *memoryCache) Write(_ context.Context, key string, data []byte) error {
	if m.data == nil {
		m.data = make(map[string][]byte)
	}
	m.data[key] = append([]byte(nil), data...)
	return nil
}

func TestNormalizeHTTPSBaseURL(t *testing.T) {
	t.Parallel()

	base, host, err := NormalizeHTTPSBaseURL("  https://OpenRouter.AI:443/api/v1/ ")
	if err != nil {
		t.Fatalf("NormalizeHTTPSBaseURL valid: %v", err)
	}
	if base != "https://openrouter.ai/api/v1" || host != "openrouter.ai" {
		t.Fatalf("got (%q, %q), want (https://openrouter.ai/api/v1, openrouter.ai)", base, host)
	}

	for _, tc := range []struct {
		raw      string
		wantBase string
		wantHost string
	}{
		{"https://api.example.org/tenant%23name/v1/", "https://api.example.org/tenant%23name/v1", "api.example.org"},
		{"https://api.example.org/a%2Fb/v1", "https://api.example.org/a%2Fb/v1", "api.example.org"},
		{"https://api.example.org/a%3Fb/v1", "https://api.example.org/a%3Fb/v1", "api.example.org"},
	} {
		gotBase, gotHost, err := NormalizeHTTPSBaseURL(tc.raw)
		if err != nil {
			t.Fatalf("NormalizeHTTPSBaseURL(%q): %v", tc.raw, err)
		}
		if gotBase != tc.wantBase || gotHost != tc.wantHost {
			t.Errorf("NormalizeHTTPSBaseURL(%q) = (%q, %q), want (%q, %q)", tc.raw, gotBase, gotHost, tc.wantBase, tc.wantHost)
		}
	}

	for _, bad := range []string{
		"",
		"http://api.example.com/v1",
		"https://user:pass@api.example.com/v1",
		"https://api.example.com/v1?foo=bar",
		"https://api.example.com/v1#frag",
		"https://api.example.com:8443/v1",
		"https://127.0.0.1/v1",
		"https://localhost/v1",
	} {
		if _, _, err := NormalizeHTTPSBaseURL(bad); err == nil {
			t.Errorf("NormalizeHTTPSBaseURL(%q) expected error, got nil", bad)
		}
	}
}

func TestNormalizeLocalBaseURL(t *testing.T) {
	t.Parallel()

	base, port, err := NormalizeLocalBaseURL("http://127.0.0.1:11434/v1/")
	if err != nil {
		t.Fatalf("NormalizeLocalBaseURL valid: %v", err)
	}
	if base != "http://localhost:11434/v1" || port != 11434 {
		t.Fatalf("got (%q, %d), want (http://localhost:11434/v1, 11434)", base, port)
	}

	for _, bad := range []string{
		"",
		"https://localhost:11434/v1",
		"http://user:pass@localhost:11434/v1",
		"http://localhost:11434/v1?x=1",
		"http://example.com:11434/v1",
		"http://localhost/v1",
		"http://localhost:70000/v1",
		"http://localhost:11434/api",
	} {
		if _, _, err := NormalizeLocalBaseURL(bad); err == nil {
			t.Errorf("NormalizeLocalBaseURL(%q) expected error, got nil", bad)
		}
	}
}

func TestGuestEnvForInstance(t *testing.T) {
	t.Parallel()

	cases := []struct {
		kind, id, want string
	}{
		{"mistral", "mistral", "MISTRAL_API_KEY"},
		{"openai-compatible", "openai-compatible", "OPENAI_COMPATIBLE_API_KEY"},
		{"openai-compatible", "openrouter", "CODEBOX_PROVIDER_OPENROUTER_API_KEY"},
		{"openai-compatible", "corp-vllm-2", "CODEBOX_PROVIDER_CORP_VLLM_2_API_KEY"},
	}
	for _, tc := range cases {
		if got := GuestEnvForInstance(tc.kind, tc.id); got != tc.want {
			t.Errorf("GuestEnvForInstance(%q, %q) = %q, want %q", tc.kind, tc.id, got, tc.want)
		}
	}
}

func TestVerifyModelsEndpointNoRedirectAndClassification(t *testing.T) {
	t.Parallel()

	redirectTargetHit := false
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	canaryKey := "synthetic-probe-key-never-echo"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			if r.Header.Get("Authorization") != "Bearer "+canaryKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
		case "/redirect":
			http.Redirect(w, r, targetSrv.URL, http.StatusFound)
		case "/auth-fail":
			w.WriteHeader(http.StatusUnauthorized)
		case "/not-found":
			w.WriteHeader(http.StatusNotFound)
		case "/bad-json":
			_, _ = w.Write([]byte(`{"models":[]}`))
		case "/rate-limit":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/server-err":
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	if err := VerifyModelsEndpoint(context.Background(), srv.Client(), srv.URL+"/ok", canaryKey, false); err != nil {
		t.Fatalf("VerifyModelsEndpoint(/ok): %v", err)
	}

	// Redirect must NEVER be followed and Authorization must NEVER hit targetSrv.
	err := VerifyModelsEndpoint(context.Background(), srv.Client(), srv.URL+"/redirect", canaryKey, false)
	if redirectTargetHit {
		t.Fatal("redirect target was contacted; Authorization header could have been replayed")
	}
	assertProbeKind(t, err, ProbeIncompatible, canaryKey)

	// Fixed-endpoint providers classify 3xx/404/bad-json as Unreachable rather than Incompatible.
	assertProbeKind(t, VerifyModelsEndpoint(context.Background(), srv.Client(), srv.URL+"/redirect", canaryKey, true), ProbeUnreachable, canaryKey)
	assertProbeKind(t, VerifyModelsEndpoint(context.Background(), srv.Client(), srv.URL+"/not-found", canaryKey, false), ProbeIncompatible, canaryKey)
	assertProbeKind(t, VerifyModelsEndpoint(context.Background(), srv.Client(), srv.URL+"/not-found", canaryKey, true), ProbeUnreachable, canaryKey)
	assertProbeKind(t, VerifyModelsEndpoint(context.Background(), srv.Client(), srv.URL+"/bad-json", canaryKey, false), ProbeIncompatible, canaryKey)
	assertProbeKind(t, VerifyModelsEndpoint(context.Background(), srv.Client(), srv.URL+"/auth-fail", canaryKey, false), ProbeRejected, canaryKey)
	assertProbeKind(t, VerifyModelsEndpoint(context.Background(), srv.Client(), srv.URL+"/rate-limit", canaryKey, false), ProbeUnreachable, canaryKey)
	assertProbeKind(t, VerifyModelsEndpoint(context.Background(), srv.Client(), srv.URL+"/server-err", canaryKey, false), ProbeUnreachable, canaryKey)
}

func TestFetchModelsDeduplicatesSortsAndFallsBackToCache(t *testing.T) {
	t.Parallel()

	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"data":[
			{"id":"z-model","context_length":65536},
			{"id":"a-model","name":"Model A","max_context_length":131072},
			{"id":"a-model"},
			{"id":""}
		]}`))
	}))
	defer srv.Close()

	cache := &memoryCache{}
	models, err := FetchModels(context.Background(), srv.Client(), srv.URL, "synthetic-key", cache, "provider-test")
	if err != nil {
		t.Fatalf("FetchModels live: %v", err)
	}
	if len(models) != 2 || models[0].APIModelID != "a-model" || models[0].Context != 131072 || models[1].APIModelID != "z-model" || models[1].Context != 65536 {
		t.Fatalf("unexpected models: %+v", models)
	}

	// Outage falls back to cached response.
	fail = true
	cachedModels, err := FetchModels(context.Background(), srv.Client(), srv.URL, "synthetic-key", cache, "provider-test")
	if err != nil {
		t.Fatalf("FetchModels cache fallback: %v", err)
	}
	if len(cachedModels) != 2 || cachedModels[0].APIModelID != "a-model" {
		t.Fatalf("unexpected cached models: %+v", cachedModels)
	}
}

func assertProbeKind(t *testing.T, err error, want ProbeErrorKind, secretCanary string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected ProbeError(%s), got nil", want)
	}
	if strings.Contains(err.Error(), secretCanary) {
		t.Fatalf("ProbeError leaked secret canary in %q", err.Error())
	}
	var pe *ProbeError
	if !errors.As(err, &pe) {
		t.Fatalf("error %T is not *ProbeError: %v", err, err)
	}
	if pe.Kind != want {
		t.Fatalf("ProbeError.Kind = %q, want %q (%v)", pe.Kind, want, pe)
	}
}
