package codebox

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveProvidersDefaultsToOpenAICompatible(t *testing.T) {
	providers, err := ResolveProviders(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(providers) != 1 || providers[0].Kind != ProviderOpenAICompatible {
		t.Fatalf("empty settings must mean default OpenAI-compatible, got %+v", providers)
	}
	if providers[0].Host != msbAllowHost || providers[0].CatalogueURL != defaultOpenAICompatibleCatalogueURL {
		t.Fatalf("default OpenAI-compatible endpoint drifted: %+v", providers[0])
	}
}

func TestResolveProvidersBuildsEachPlatform(t *testing.T) {
	providers, err := ResolveProviders([]ProviderSettings{
		{Kind: ProviderMistral},
		{Kind: ProviderOpenAICompatible, Name: "Scaleway", BaseURL: "https://api.scaleway.ai/v1/"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(providers) != 2 {
		t.Fatalf("providers = %+v", providers)
	}
	if providers[0].Host != "api.mistral.ai" || providers[0].APIKeyEnv != MistralAPIKeyEnv {
		t.Fatalf("Mistral platform = %+v", providers[0])
	}
	if providers[1].BaseURL != "https://api.scaleway.ai/v1" || providers[1].Host != "api.scaleway.ai" || providers[1].APIKeyEnv != OpenAICompatibleAPIKeyEnv {
		t.Fatalf("OpenAI-compatible platform = %+v", providers[1])
	}
	if providers[1].CatalogueURL != "https://api.scaleway.ai/v1/models" {
		t.Fatalf("catalogue URL = %q", providers[1].CatalogueURL)
	}
}

func TestResolveProviderRejectsUnsafeBaseURLs(t *testing.T) {
	cases := []string{
		"http://api.example.com/v1",
		"https://user:pass@api.example.com/v1",
		"https://api.example.com/v1?x=1",
		"https://api.example.com:8443/v1",
		"https://localhost/v1",
		"https://127.0.0.1/v1",
		"https://api.example.com/v1#frag",
	}
	for _, base := range cases {
		if _, err := ResolveProvider(ProviderSettings{Kind: ProviderOpenAICompatible, Name: "X", BaseURL: base}); err == nil {
			t.Fatalf("%q must be refused: the proxy cannot enforce that destination", base)
		}
	}
}

func TestResolveProviderKeepsFixedEndpoints(t *testing.T) {
	if _, err := ResolveProvider(ProviderSettings{Kind: ProviderOpenAICompatible, BaseURL: "https://evil.example/v1"}); err == nil {
		t.Fatal("an OpenAI-compatible provider without a name must be refused")
	}
	if _, err := ResolveProvider(ProviderSettings{Kind: ProviderMistral, BaseURL: "https://evil.example/v1"}); err == nil {
		t.Fatal("a custom Mistral base URL must be refused")
	}
}

func TestProviderModelIDsKeepsSlashContainingOpenAICompatibleIDs(t *testing.T) {
	refs := []string{"openai/gpt-oss-120b", "openai-compatible/qwen3-coder", "mistral/mistral-large-latest", "openai-compatible/llama-3.3-70b"}
	got := ProviderModelIDs(refs, ProviderOpenAICompatible)
	if !reflect.DeepEqual(got, []string{"openai/gpt-oss-120b", "qwen3-coder", "llama-3.3-70b"}) {
		t.Fatalf("OpenAI-compatible IDs = %v", got)
	}
	if got := ProviderModelIDs(refs, ProviderMistral); !reflect.DeepEqual(got, []string{"mistral-large-latest"}) {
		t.Fatalf("Mistral IDs = %v", got)
	}
}

func TestValidateProviderKeyDistinguishesOutcomes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" && r.Header.Get("Authorization") == "Bearer good" {
			_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
			return
		}
		if r.Header.Get("Authorization") == "Bearer html" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<html>captive portal</html>`))
			return
		}
		if r.Header.Get("Authorization") == "Bearer bad" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	provider := testProviderAt(server.URL)
	if probe := ValidateProviderKey(context.Background(), nil, provider, "good"); probe.Rejected || probe.Unreachable || probe.Incompatible {
		t.Fatalf("valid key probe = %+v", probe)
	}
	if probe := ValidateProviderKey(context.Background(), nil, provider, "bad"); !probe.Rejected {
		t.Fatalf("401 must be a rejection, got %+v", probe)
	}
	if probe := ValidateProviderKey(context.Background(), nil, provider, "html"); !probe.Incompatible {
		t.Fatalf("a non-catalogue 200 must be incompatible, got %+v", probe)
	}
	if probe := ValidateProviderKey(context.Background(), nil, provider, "boom"); !probe.Unreachable || probe.Rejected {
		t.Fatalf("500 must be unreachable, got %+v", probe)
	}
}

// TestValidateProviderKeyClassifiesHTTPFailures pins the #309 taxonomy: an
// absent models route or a redirect is an URL COMPATIBILITY problem, while
// 429/5xx and transport failures stay temporary unavailability, and 401/403
// stays a key rejection.
func TestValidateProviderKeyClassifiesHTTPFailures(t *testing.T) {
	cases := []struct {
		name           string
		status         int
		body           string
		wantRejected   bool
		wantUnreach    bool
		wantIncompat   bool
		wantDetailPart string
	}{
		{name: "404 is incompatible, not a connection problem", status: 404, wantIncompat: true, wantDetailPart: "404"},
		{name: "401 is a rejection", status: 401, wantRejected: true, wantDetailPart: "401"},
		{name: "403 is a rejection", status: 403, wantRejected: true, wantDetailPart: "403"},
		{name: "429 is temporary", status: 429, wantUnreach: true, wantDetailPart: "429"},
		{name: "500 is temporary", status: 500, wantUnreach: true, wantDetailPart: "500"},
		{name: "502 is temporary", status: 502, wantUnreach: true, wantDetailPart: "502"},
		{name: "200 without a data array is incompatible", status: 200, body: `{"models":[]}`, wantIncompat: true, wantDetailPart: "tableau de données"},
		{name: "200 with invalid JSON is incompatible", status: 200, body: `<html>portal</html>`, wantIncompat: true, wantDetailPart: "pas une liste de modèles"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			probe := ValidateProviderKey(context.Background(), nil, testProviderAt(server.URL), "key")
			if probe.Rejected != tc.wantRejected || probe.Unreachable != tc.wantUnreach || probe.Incompatible != tc.wantIncompat {
				t.Fatalf("probe = %+v, want rejected=%v unreachable=%v incompatible=%v", probe, tc.wantRejected, tc.wantUnreach, tc.wantIncompat)
			}
			if !strings.Contains(probe.Detail, tc.wantDetailPart) {
				t.Fatalf("detail = %q, want it to mention %q", probe.Detail, tc.wantDetailPart)
			}
		})
	}
}

// TestValidateProviderKeyMistralKeepsFailuresRetryable: a fixed-endpoint
// provider cannot correct its URL, so incompatibility-shaped responses retain
// the pre-#309 retry/continue-unverified path (#309).
func TestValidateProviderKeyMistralKeepsFailuresRetryable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "redirect", status: http.StatusFound},
		{name: "missing models route", status: http.StatusNotFound},
		{name: "invalid catalogue", status: http.StatusOK, body: `<html>portal</html>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			provider, err := ResolveProvider(ProviderSettings{Kind: ProviderMistral})
			if err != nil {
				t.Fatal(err)
			}
			provider.CatalogueURL = server.URL
			probe := ValidateProviderKey(context.Background(), server.Client(), provider, "key")
			if !probe.Unreachable || probe.Incompatible || probe.Rejected {
				t.Fatalf("fixed-endpoint failure must stay retryable: %+v", probe)
			}
		})
	}
}

// TestValidateProviderKeyRedirectIsIncompatibleAndNeverReplayed: a redirect
// means a wrong base URL (incompatible), and the credential never reaches
// the redirect target.
func TestValidateProviderKeyRedirectIsIncompatibleAndNeverReplayed(t *testing.T) {
	var reached int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reached, 1)
		_, _ = w.Write([]byte(`{"data":[{"id":"leaked"}]}`))
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()
	probe := ValidateProviderKey(context.Background(), nil, testProviderAt(redirect.URL), "secret")
	if !probe.Incompatible {
		t.Fatalf("a redirect must be an URL compatibility problem, got %+v", probe)
	}
	if atomic.LoadInt32(&reached) != 0 {
		t.Fatal("the redirect target received the credential")
	}
}

// TestValidateProviderKeyTransportFailuresStayUnreachable: DNS, TLS and
// timeout are temporary unavailability, never an URL compatibility verdict.
func TestValidateProviderKeyTransportFailuresStayUnreachable(t *testing.T) {
	t.Run("DNS failure", func(t *testing.T) {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.DNSError{Err: "simulated DNS failure", Name: "nonexistent.invalid"}
		}
		client := &http.Client{Transport: transport}
		probe := ValidateProviderKey(context.Background(), client, testProviderAt("http://nonexistent.invalid"), "key")
		if !probe.Unreachable || probe.Incompatible {
			t.Fatalf("a DNS failure must be unreachable, got %+v", probe)
		}
	})
	t.Run("TLS failure", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"data":[]}`))
		}))
		defer server.Close()
		// The default client does not trust the test CA: a TLS error.
		probe := ValidateProviderKey(context.Background(), nil, testProviderAt(server.URL), "key")
		if !probe.Unreachable || probe.Incompatible {
			t.Fatalf("a TLS failure must be unreachable, got %+v", probe)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(250 * time.Millisecond)
			_, _ = w.Write([]byte(`{"data":[]}`))
		}))
		defer server.Close()
		client := &http.Client{Timeout: 20 * time.Millisecond}
		probe := ValidateProviderKey(context.Background(), client, testProviderAt(server.URL), "key")
		if !probe.Unreachable || probe.Incompatible {
			t.Fatalf("a timeout must be unreachable, got %+v", probe)
		}
		if !strings.Contains(probe.Detail, "délai dépassé") {
			t.Fatalf("the timeout must be identifiable in the detail: %q", probe.Detail)
		}
	})
}

func TestFetchProviderModelsReturnsRawSortedIDs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"b-model"},{"id":"a-model"},{"id":"b-model"}]}`))
	}))
	defer server.Close()
	provider := testProviderAt(server.URL)
	models, err := FetchProviderModels(context.Background(), nil, provider, "key")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "a-model" || models[1].ID != "b-model" {
		t.Fatalf("models = %+v", models)
	}
}

func TestFetchCatalogueNeverFollowsRedirects(t *testing.T) {
	var reached int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&reached, 1)
		_, _ = w.Write([]byte(`{"data":[{"id":"leaked"}]}`))
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()
	if _, err := FetchCatalogue(context.Background(), nil, "secret", redirect.URL); err == nil {
		t.Fatal("a redirect must not be followed: the bearer key would be replayed")
	}
	if atomic.LoadInt32(&reached) != 0 {
		t.Fatal("the redirect target received the credential")
	}
}

// testProviderAt builds a platform pointing at an httptest server, which is
// HTTP; ResolveProvider intentionally requires HTTPS for production URLs.
func testProviderAt(base string) InferenceProvider {
	return InferenceProvider{
		Kind: ProviderOpenAICompatible, Name: "Test", BaseURL: base,
		CatalogueURL: base + "/models", CredentialKind: CredentialOpenAICompatible,
		APIKeyEnv: OpenAICompatibleAPIKeyEnv, Host: "api.example.com",
	}
}

func TestComposeConfigContentCarriesEveryConfiguredProvider(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{
		Model:                   "mistral/mistral-large-latest",
		OpenAICompatibleEnabled: true,
		Models:                  []OpenAICompatibleModelConfig{DefaultOpenAICompatibleModels()[0].ModelConfig()},
		Providers: []ProviderOverlay{
			{Kind: "mistral", Name: "Mistral AI", BaseURL: "https://api.mistral.ai/v1", APIKeyEnv: MistralAPIKeyEnv,
				Models: []ProviderModelConfig{{ID: "mistral-large-latest", Name: "mistral-large-latest"}}},
			{Kind: "openai-compatible", Name: "Scaleway", BaseURL: "https://api.scaleway.ai/v1", APIKeyEnv: OpenAICompatibleAPIKeyEnv,
				Models: []ProviderModelConfig{{ID: "llama-3.3-70b", Name: "llama-3.3-70b"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		t.Fatal(err)
	}
	providers, _ := config["providers"].(map[string]any)
	for _, kind := range []string{"mistral", "openai-compatible"} {
		if _, ok := providers[kind]; !ok {
			t.Fatalf("provider %s missing from composed config: %s", kind, content)
		}
	}
	mistral, _ := providers["mistral"].(map[string]any)
	options, _ := mistral["settings"].(map[string]any)
	if options["baseURL"] != "https://api.mistral.ai/v1" || options["apiKey"] != "{env:MISTRAL_API_KEY}" {
		t.Fatalf("Mistral provider options = %+v", options)
	}
	if !strings.Contains(content, `"model":"mistral/mistral-large-latest"`) {
		t.Fatalf("composed config lost the default model: %s", content)
	}
}

func TestComposeConfigContentDropsUnconnectedDefaultOpenAICompatible(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{
		Model: "mistral/mistral-large-latest",
		Providers: []ProviderOverlay{
			{Kind: "mistral", Name: "Mistral AI", BaseURL: "https://api.mistral.ai/v1", APIKeyEnv: MistralAPIKeyEnv,
				Models: []ProviderModelConfig{{ID: "mistral-large-latest", Name: "Mistral Large"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		t.Fatal(err)
	}
	providers, _ := config["providers"].(map[string]any)
	if _, ok := providers["openai-compatible"]; ok {
		t.Fatalf("an unconnected default openai-compatible block must be removed: %s", content)
	}
}

func TestSetupJournalSetPlatformsKeepsVerification(t *testing.T) {
	verified := true
	j := SetupJournal{Platforms: []SetupPlatform{{Kind: "openai-compatible", Name: DefaultOpenAICompatibleName, BaseURL: DefaultOpenAICompatibleBaseURL, Verified: &verified}}}
	providers, err := ResolveProviders(j.PlatformSettings())
	if err != nil {
		t.Fatal(err)
	}
	j.SetPlatforms(providers)
	entry, ok := j.Platform(ProviderOpenAICompatible)
	if !ok || entry.Verified == nil || !*entry.Verified {
		t.Fatalf("verification lost on an unchanged platform: %+v", j.Platforms)
	}
}

func TestCheckLaunchProviderKey(t *testing.T) {
	providerAt := func(base string) InferenceProvider {
		return InferenceProvider{
			Kind: ProviderOpenAICompatible, Name: DefaultOpenAICompatibleName, BaseURL: base,
			CatalogueURL: base + "/models", CredentialKind: CredentialOpenAICompatible,
			APIKeyEnv: "OPENAI_COMPATIBLE_API_KEY", Host: "api.openai.com",
		}
	}

	t.Run("revoked stored key fails fast with auth guidance and redacts secret", func(t *testing.T) {
		secret := "provider-revoked-secret-token"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()

		cfg := Config{Providers: []InferenceProvider{providerAt(server.URL)}}
		read := func(context.Context, CredentialKind, string) (string, string, error) {
			return secret, "keychain", nil
		}
		err := checkLaunchProviderKeyWith(context.Background(), cfg, "openai-compatible/deepseek-v4-flash", read, func(ctx context.Context, p InferenceProvider, key string) CredentialProbe {
			return ValidateProviderKey(ctx, server.Client(), p, key)
		})
		if err == nil {
			t.Fatal("expected error for revoked provider key")
		}
		if !strings.Contains(err.Error(), "refusée ou révoquée") || !strings.Contains(err.Error(), "codebox auth add openai-compatible") {
			t.Fatalf("unexpected revoked key error: %v", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error must never leak the secret value: %v", err)
		}
	})

	t.Run("revoked env key mentions OPENAI_COMPATIBLE_API_KEY", func(t *testing.T) {
		secret := "provider-env-revoked-secret"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer server.Close()

		cfg := Config{APIKey: secret, Providers: []InferenceProvider{providerAt(server.URL)}}
		read := func(context.Context, CredentialKind, string) (string, string, error) {
			return "", "", ErrCredentialNotFound
		}
		err := checkLaunchProviderKeyWith(context.Background(), cfg, "", read, func(ctx context.Context, p InferenceProvider, key string) CredentialProbe {
			return ValidateProviderKey(ctx, server.Client(), p, key)
		})
		if err == nil || !strings.Contains(err.Error(), "OPENAI_COMPATIBLE_API_KEY") || strings.Contains(err.Error(), secret) {
			t.Fatalf("unexpected revoked env key error: %v", err)
		}
	})

	t.Run("valid key succeeds", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-v4-flash"}]}`))
		}))
		defer server.Close()

		cfg := Config{APIKey: "good-key", Providers: []InferenceProvider{providerAt(server.URL)}}
		read := func(context.Context, CredentialKind, string) (string, string, error) {
			return "", "", ErrCredentialNotFound
		}
		if err := checkLaunchProviderKeyWith(context.Background(), cfg, "openai-compatible/deepseek-v4-flash", read, func(ctx context.Context, p InferenceProvider, key string) CredentialProbe {
			return ValidateProviderKey(ctx, server.Client(), p, key)
		}); err != nil {
			t.Fatalf("valid key = %v, want nil", err)
		}
	})

	t.Run("5xx or unreachable endpoint stays non-blocking", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()

		cfg := Config{APIKey: "some-key", Providers: []InferenceProvider{providerAt(server.URL)}}
		read := func(context.Context, CredentialKind, string) (string, string, error) {
			return "", "", ErrCredentialNotFound
		}
		if err := checkLaunchProviderKeyWith(context.Background(), cfg, "openai-compatible/deepseek-v4-flash", read, func(ctx context.Context, p InferenceProvider, key string) CredentialProbe {
			return ValidateProviderKey(ctx, server.Client(), p, key)
		}); err != nil {
			t.Fatalf("transient 503 must not block launch: %v", err)
		}
	})

	t.Run("local active model skips probe", func(t *testing.T) {
		probed := false
		cfg := Config{APIKey: "revoked-key", Providers: []InferenceProvider{providerAt("http://127.0.0.1:1")}}
		read := func(context.Context, CredentialKind, string) (string, string, error) {
			return "revoked-key", "keychain", nil
		}
		err := checkLaunchProviderKeyWith(context.Background(), cfg, "local/qwen2.5:3b", read, func(context.Context, InferenceProvider, string) CredentialProbe {
			probed = true
			return CredentialProbe{Rejected: true}
		})
		if err != nil || probed {
			t.Fatalf("local active model must skip remote probe: err=%v probed=%v", err, probed)
		}
	})

	t.Run("effective overlay fallback to Mistral probes Mistral instead of OpenAI-compatible", func(t *testing.T) {
		var probedKind ProviderKind
		overlay := ManagedOverlay{
			Model:                   "",
			OpenAICompatibleEnabled: false,
			Providers: []ProviderOverlay{{
				Kind:      string(ProviderMistral),
				Name:      "Mistral AI",
				BaseURL:   "https://api.mistral.ai/v1",
				APIKeyEnv: MistralAPIKeyEnv,
				Models:    []ProviderModelConfig{{ID: "mistral-large-latest", Name: "Mistral Large"}},
			}},
		}
		effectiveModel := overlay.EffectiveOverlay().Model
		if ModelRefProvider(effectiveModel) != ProviderMistral {
			t.Fatalf("effective fallback model = %q, want mistral provider", effectiveModel)
		}
		mistral, err := ProviderForKind(ProviderMistral)
		if err != nil {
			t.Fatal(err)
		}
		cfg := Config{
			APIKey: "revoked-openai-key",
			Providers: []InferenceProvider{
				providerAt("http://127.0.0.1:1"),
				mistral,
			},
		}
		read := func(_ context.Context, kind CredentialKind, _ string) (string, string, error) {
			if kind == CredentialMistral {
				return "good-mistral-key", "keychain", nil
			}
			return "revoked-openai-key", "keychain", nil
		}
		err = checkLaunchProviderKeyWith(context.Background(), cfg, effectiveModel, read, func(_ context.Context, p InferenceProvider, _ string) CredentialProbe {
			probedKind = p.Kind
			return CredentialProbe{}
		})
		if err != nil || probedKind != ProviderMistral {
			t.Fatalf("Mistral effective fallback should probe Mistral only: err=%v probedKind=%q", err, probedKind)
		}
	})
}

func TestResolveProvidersSupportsMultipleOpenAICompatibleInstances(t *testing.T) {
	settings := []ProviderSettings{
		{
			ID:            "openai-compatible",
			Kind:          ProviderOpenAICompatible,
			Name:          DefaultOpenAICompatibleName,
			BaseURL:       DefaultOpenAICompatibleBaseURL,
			CredentialRef: "openai-compatible:api.openai.com",
		},
		{
			ID:            "openrouter",
			Kind:          ProviderOpenAICompatible,
			Name:          "OpenRouter",
			BaseURL:       "https://openrouter.ai/api/v1",
			CredentialRef: "openai-compatible:openrouter.ai",
		},
	}
	providers, err := ResolveProviders(settings)
	if err != nil {
		t.Fatalf("ResolveProviders rejected two distinct openai-compatible instances: %v", err)
	}
	if len(providers) != 2 {
		t.Fatalf("got %d providers, want 2", len(providers))
	}
	if providers[0].InstanceID() != "openai-compatible" || providers[0].APIKeyEnv != OpenAICompatibleAPIKeyEnv {
		t.Fatalf("unexpected first instance: %+v", providers[0])
	}
	if providers[1].InstanceID() != "openrouter" || providers[1].APIKeyEnv != "CODEBOX_PROVIDER_OPENROUTER_API_KEY" {
		t.Fatalf("unexpected second instance: %+v", providers[1])
	}
	if !IsProviderAPIKeyEnv(providers[1].APIKeyEnv) || !isProviderGuestEnv(providers[1].APIKeyEnv) {
		t.Fatalf("custom instance env %q must be recognized as a reserved provider env", providers[1].APIKeyEnv)
	}

	// Duplicate instance IDs must still be rejected.
	dupIDs := []ProviderSettings{
		settings[0],
		{ID: "openai-compatible", Kind: ProviderOpenAICompatible, Name: "Other", BaseURL: "https://other.example/v1"},
	}
	if _, err := ResolveProviders(dupIDs); err == nil {
		t.Fatal("ResolveProviders must reject duplicate instance IDs")
	}
	// Distinct IDs sharing the same host must still be rejected.
	dupHosts := []ProviderSettings{
		settings[0],
		{ID: "openai-alt", Kind: ProviderOpenAICompatible, Name: "Alt", BaseURL: DefaultOpenAICompatibleBaseURL},
	}
	if _, err := ResolveProviders(dupHosts); err == nil || !strings.Contains(err.Error(), "partagent l'hôte") {
		t.Fatalf("ResolveProviders must reject shared host across instances, got %v", err)
	}

	// Proxy secret bindings must stay distinct and map back to the exact instance.
	bindings := msbSecretBindingsFor(providers)
	if err := validateSecretBindings(bindings); err != nil {
		t.Fatalf("validateSecretBindings failed for multi-instance providers: %v", err)
	}
	seenBindings := map[string]msbSecretBinding{}
	for _, b := range bindings {
		if b.Provider {
			seenBindings[b.ProviderID] = b
			matched, ok := providerForBinding(b, providers)
			if !ok || matched.InstanceID() != b.ProviderID {
				t.Fatalf("providerForBinding(%q) = (%+v, %v)", b.ProviderID, matched, ok)
			}
		}
	}
	if seenBindings["openrouter"].GuestEnv != "CODEBOX_PROVIDER_OPENROUTER_API_KEY" ||
		seenBindings["openrouter"].HostEnv != "CODEBOX_HOST_CODEBOX_PROVIDER_OPENROUTER_API_KEY" {
		t.Fatalf("unexpected openrouter binding: %+v", seenBindings["openrouter"])
	}
	if recovered, ok := bindingForHostEnv(seenBindings["openrouter"].HostEnv); !ok || recovered.GuestEnv != seenBindings["openrouter"].GuestEnv {
		t.Fatalf("bindingForHostEnv failed for custom instance: (%+v, %v)", recovered, ok)
	}

	// OpenCode and Pi overlays must keep both instances distinct.
	overlay := ManagedOverlay{
		Model:                   "openrouter/anthropic/claude-sonnet",
		OpenAICompatibleEnabled: true,
		Providers: []ProviderOverlay{
			{
				Kind:      "openrouter",
				Name:      "OpenRouter",
				BaseURL:   "https://openrouter.ai/api/v1",
				APIKeyEnv: "CODEBOX_PROVIDER_OPENROUTER_API_KEY",
				Models:    []ProviderModelConfig{{ID: "anthropic/claude-sonnet", Name: "Claude Sonnet"}},
			},
		},
	}
	ocJSON, err := ComposeConfigContent(overlay)
	if err != nil {
		t.Fatalf("ComposeConfigContent: %v", err)
	}
	if !strings.Contains(ocJSON, `"openrouter"`) || !strings.Contains(ocJSON, `{env:CODEBOX_PROVIDER_OPENROUTER_API_KEY}`) || !strings.Contains(ocJSON, `"openai-compatible"`) {
		t.Fatalf("OpenCode config missing expected multi-instance blocks:\n%s", ocJSON)
	}
	piJSON, err := ComposePiModelsConfig(overlay)
	if err != nil {
		t.Fatalf("ComposePiModelsConfig: %v", err)
	}
	if !strings.Contains(piJSON, `"openrouter"`) || !strings.Contains(piJSON, `$CODEBOX_PROVIDER_OPENROUTER_API_KEY`) || !strings.Contains(piJSON, `"openai-compatible"`) {
		t.Fatalf("Pi models.json missing expected multi-instance blocks:\n%s", piJSON)
	}
	names := statusBarProviderNames(providers)
	if names["openrouter"] != "OpenRouter" || names["openai-compatible"] != DefaultOpenAICompatibleName {
		t.Fatalf("statusBarProviderNames = %+v", names)
	}

	// Security boundary: default cfg.APIKey (OPENAI_COMPATIBLE_API_KEY),
	// cfg.CredentialRef, and the fixed "openai-compatible" store entry must
	// NEVER leak to a second openai-compatible instance ("openrouter").
	openRouterNoRef := providers[1]
	openRouterNoRef.CredentialRef = ""
	t.Setenv("CODEBOX_PROVIDER_OPENROUTER_API_KEY", "")
	t.Setenv("CODEBOX_CREDENTIAL_REF", "openai-compatible:api.openai.com")
	read := func(_ context.Context, kind CredentialKind, _ string) (string, string, error) {
		switch kind {
		case CredentialOpenAICompatible, CredentialKind("openai-compatible:api.openai.com"):
			return "default-openai-secret", "keychain", nil
		case CredentialKind("openai-compatible:openrouter.ai"):
			return "openrouter-own-secret", "keychain", nil
		default:
			return "", "", ErrCredentialNotFound
		}
	}
	val, _, _, entry, err := resolveProviderWith(read, context.Background(), Config{
		APIKey:        "default-openai-env-secret",
		CredentialRef: "openai-compatible:api.openai.com",
	}, openRouterNoRef, "")
	if err != nil {
		t.Fatalf("resolveProviderWith(openrouter) failed: %v", err)
	}
	if val != "openrouter-own-secret" || entry != "openai-compatible:openrouter.ai" {
		t.Fatalf("custom instance leaked wrong credential: val=%q entry=%q", val, entry)
	}
	// When openrouter's own host-bound store entry is missing, it must fail
	// closed instead of borrowing the default openai-compatible key.
	readMissing := func(_ context.Context, kind CredentialKind, _ string) (string, string, error) {
		if kind == CredentialOpenAICompatible || kind == CredentialKind("openai-compatible:api.openai.com") {
			return "default-openai-secret", "keychain", nil
		}
		return "", "", ErrCredentialNotFound
	}
	if leaked, _, _, _, err := resolveProviderWith(readMissing, context.Background(), Config{
		APIKey:        "default-openai-env-secret",
		CredentialRef: "openai-compatible:api.openai.com",
	}, openRouterNoRef, ""); err == nil {
		t.Fatalf("custom instance borrowed default credential %q instead of failing closed", leaked)
	}
}
