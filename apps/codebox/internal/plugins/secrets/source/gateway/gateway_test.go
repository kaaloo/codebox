package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/secrets"
)

const testProjectID = "550e8400-e29b-41d4-a716-446655440000"

type stubStore struct {
	token string
	err   error
}

func (s *stubStore) Kind() string                                              { return "test-store" }
func (s *stubStore) Put(context.Context, plugins.CredentialKind, string) error { return nil }
func (s *stubStore) Get(_ context.Context, kind plugins.CredentialKind) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	if kind != CredentialGatewaySession || s.token == "" {
		return "", plugins.ErrCredentialNotFound
	}
	return s.token, nil
}
func (s *stubStore) Remove(context.Context, plugins.CredentialKind) error { return nil }
func (s *stubStore) Verify(context.Context) error                         { return nil }
func (s *stubStore) Generation(context.Context, plugins.CredentialKind) (string, error) {
	return "", nil
}

func TestGatewayPluginRegistrationAndValidation(t *testing.T) {
	t.Parallel()

	p := New("")
	p.EnvLookup = func(string) string { return "" }
	reg := plugins.NewRegistry()
	if err := reg.RegisterSecretSource(p); err != nil {
		t.Fatalf("RegisterSecretSource: %v", err)
	}
	if !p.Capabilities().Remote {
		t.Fatal("gateway plugin reported Remote=false")
	}

	ctx := context.Background()
	store := &stubStore{token: "session-jwt"}

	// Unconfigured URL fails closed with ErrSecretSourceUnconfigured.
	cfgNoURL, _ := json.Marshal(Config{ProjectID: testProjectID})
	if _, err := p.Open(ctx, cfgNoURL, store, nil); !errors.Is(err, plugins.ErrSecretSourceUnconfigured) {
		t.Fatalf("missing URL err = %v, want ErrSecretSourceUnconfigured", err)
	}

	// Plain HTTP, userinfo, query, fragment, and invalid UUIDv4 must all be refused.
	for _, bad := range []Config{
		{ProjectID: "not-a-uuid", ServerURL: "https://secrets.example.gouv.fr"},
		{ProjectID: testProjectID, ServerURL: "http://secrets.example.gouv.fr"},
		{ProjectID: testProjectID, ServerURL: "https://user:pass@secrets.example.gouv.fr"},
		{ProjectID: testProjectID, ServerURL: "https://secrets.example.gouv.fr?a=1"},
		{ProjectID: testProjectID, ServerURL: "https://secrets.example.gouv.fr#frag"},
		{ProjectID: testProjectID, ServerURL: "https://:443"},
	} {
		raw, _ := json.Marshal(bad)
		if _, err := p.Open(ctx, raw, store, nil); err == nil {
			t.Errorf("Open(%+v) = nil, want error", bad)
		}
	}

	// Missing session token fails closed and preserves StoreError when locked.
	lockedStore := &stubStore{err: &plugins.StoreError{Op: "get", Kind: "secret-service", State: plugins.StoreStateLocked}}
	cfgOK, _ := json.Marshal(Config{ProjectID: testProjectID, ServerURL: "https://secrets.example.gouv.fr"})
	_, err := p.Open(ctx, cfgOK, lockedStore, nil)
	var se *plugins.StoreError
	if !errors.As(err, &se) || se.State != plugins.StoreStateLocked {
		t.Fatalf("locked store error = %v, want wrapped locked StoreError", err)
	}
}

func TestGatewaySingleBatchResolveAndRevisionReferences(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/"+testProjectID+"/resolve" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if gotAuth := r.Header.Get("Authorization"); gotAuth != "Bearer gw-session-token" {
			t.Errorf("Authorization = %q, want Bearer gw-session-token", gotAuth)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req secrets.ResolveRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.Scope != "development" || len(req.Components) != 2 {
			t.Errorf("ResolveRequest = %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(secrets.ResolveResponse{
			ProjectID: testProjectID,
			Revision:  7,
			Components: map[string]map[string]string{
				".env":     {"DB_URL": "postgres://secret", "API_KEY": "sk-remote"},
				"web/.env": {"PUBLIC_TOKEN": "tok-web"},
			},
		})
	}))
	defer srv.Close()

	p := New("")
	p.EnvLookup = func(k string) string {
		if k == serverURLEnvVar {
			return srv.URL
		}
		return ""
	}
	rawCfg, _ := json.Marshal(Config{ProjectID: testProjectID, Scope: "development"})
	src, err := p.Open(context.Background(), rawCfg, &stubStore{token: "gw-session-token"}, srv.Client())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	id1 := plugins.ProjectSecretIdentity{Profile: "development", Component: ".env", Name: "DB_URL"}
	id2 := plugins.ProjectSecretIdentity{Profile: "development", Component: ".env", Name: "API_KEY"}
	id3 := plugins.ProjectSecretIdentity{Profile: "development", Component: "web/.env", Name: "PUBLIC_TOKEN"}
	got, err := src.ResolveProjectSecretValues(context.Background(), []plugins.ProjectSecretValueRequest{
		{Identity: id1, Reference: "ref-1"},
		{Identity: id2, Reference: "ref-2"},
		{Identity: id3, Reference: "ref-3"},
	})
	if err != nil {
		t.Fatalf("ResolveProjectSecretValues: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("HTTP calls = %d, want 1 single batch call", calls.Load())
	}
	if got[id1].Value != "postgres://secret" || got[id1].Source != PluginID || got[id1].Reference != "gateway-"+testProjectID+"-rev-7/ref-1" {
		t.Fatalf("got[id1] = %+v", got[id1])
	}
	if got[id2].Value != "sk-remote" || got[id3].Value != "tok-web" {
		t.Fatalf("got[id2/id3] mismatch: %+v %+v", got[id2], got[id3])
	}
}

func TestGatewayRefusesCrossOriginRedirectAndMissingSecretAndMismatchedProject(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// 1. Cross-origin redirect must be rejected before forwarding the bearer token.
	attackerCalled := false
	attacker := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, attacker.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	rawCfg, _ := json.Marshal(Config{ProjectID: testProjectID, ServerURL: redirector.URL})
	src, err := New("").Open(ctx, rawCfg, &stubStore{token: "sensitive-bearer-token"}, redirector.Client())
	if err != nil {
		t.Fatalf("Open redirector: %v", err)
	}
	id := plugins.ProjectSecretIdentity{Profile: "development", Component: ".env", Name: "KEY"}
	_, err = src.ResolveProjectSecretValues(ctx, []plugins.ProjectSecretValueRequest{{Identity: id}})
	if err == nil {
		t.Fatal("cross-origin redirect succeeded")
	}
	if attackerCalled {
		t.Fatal("cross-origin redirect reached attacker origin")
	}
	if strings.Contains(err.Error(), "sensitive-bearer-token") {
		t.Fatalf("error leaked bearer token: %v", err)
	}

	// 2. Missing variable in bundle fails closed.
	partial := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(secrets.ResolveResponse{
			ProjectID:  testProjectID,
			Revision:   3,
			Components: map[string]map[string]string{".env": {"OTHER": "val"}},
		})
	}))
	defer partial.Close()
	rawPartial, _ := json.Marshal(Config{ProjectID: testProjectID, ServerURL: partial.URL})
	srcPartial, err := New("").Open(ctx, rawPartial, &stubStore{token: "tok"}, partial.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcPartial.ResolveProjectSecretValues(ctx, []plugins.ProjectSecretValueRequest{{Identity: id}}); err == nil {
		t.Fatal("missing variable in gateway bundle did not fail closed")
	}

	// 3. Mismatched projectId in response fails closed.
	wrongProj := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(secrets.ResolveResponse{
			ProjectID:  "11111111-1111-4111-8111-111111111111",
			Revision:   3,
			Components: map[string]map[string]string{".env": {"KEY": "wrong-project-secret"}},
		})
	}))
	defer wrongProj.Close()
	rawWrong, _ := json.Marshal(Config{ProjectID: testProjectID, ServerURL: wrongProj.URL})
	srcWrong, err := New("").Open(ctx, rawWrong, &stubStore{token: "tok"}, wrongProj.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcWrong.ResolveProjectSecretValues(ctx, []plugins.ProjectSecretValueRequest{{Identity: id}}); err == nil {
		t.Fatal("mismatched projectId response did not fail closed")
	}
}
