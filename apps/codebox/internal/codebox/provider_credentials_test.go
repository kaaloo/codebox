package codebox

import (
	"context"
	"testing"
)

func TestProviderCredentialRefsBindDestination(t *testing.T) {
	providers, err := ResolveProviders([]ProviderSettings{
		{Kind: ProviderMistral, CredentialRef: "mistral:api.mistral.ai"},
		{Kind: ProviderOpenAICompatible, Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1", CredentialRef: "openai-compatible:openrouter.ai"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range providers {
		if provider.CredentialRef == "" {
			t.Fatalf("provider %s lost its credentialRef", provider.Kind)
		}
		if provider.CredentialRef != ProviderCredentialRef(provider) {
			t.Fatalf("provider %s reference %q does not match its host-bound default", provider.Kind, provider.CredentialRef)
		}
		if err := ValidateProviderCredentialRef(provider, provider.CredentialRef); err != nil {
			t.Fatalf("valid reference rejected for %s: %v", provider.Kind, err)
		}
	}
	mistral := providers[0]
	for _, ref := range []string{"openai-compatible", "mistral:evil.example", "openai-compatible:openrouter.ai"} {
		if err := ValidateProviderCredentialRef(mistral, ref); err == nil {
			t.Fatalf("Mistral accepted wrong-provider or wrong-host reference %q", ref)
		}
	}
	openRouter := providers[1]
	for _, ref := range []string{"openai-compatible", "openai-compatible:evil.example", "mistral:api.mistral.ai"} {
		if err := ValidateProviderCredentialRef(openRouter, ref); err == nil {
			t.Fatalf("OpenAI-compatible accepted wrong-provider or wrong-host reference %q", ref)
		}
	}
}

func TestProviderCredentialRefRoundTripsBoundStoreEntry(t *testing.T) {
	provider, err := ResolveProvider(ProviderSettings{Kind: ProviderMistral})
	if err != nil {
		t.Fatal(err)
	}
	ref := ProviderCredentialRef(provider)
	record := formatBoundStoreEntry(boundStoreEntry{Entry: ref, Store: "native", Binding: provider.CredentialKind})
	parsed, form := parseBoundStoreEntry(record)
	if form != boundRecordFull || parsed.Entry != ref || parsed.Store != "native" || parsed.Binding != provider.CredentialKind {
		t.Fatalf("bound credential record did not round-trip %q: %+v, form=%v", record, parsed, form)
	}
}

func TestResolveProviderKeysUsesExplicitHostBoundReferences(t *testing.T) {
	providers, err := ResolveProviders([]ProviderSettings{
		{Kind: ProviderMistral, CredentialRef: "mistral:api.mistral.ai"},
		{Kind: ProviderOpenAICompatible, Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1", CredentialRef: "openai-compatible:openrouter.ai"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MISTRAL_API_KEY", "environment-mistral")
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "environment-openai")
	var reads []CredentialKind
	read := func(_ context.Context, kind CredentialKind, _ string) (string, string, error) {
		reads = append(reads, kind)
		return "stored-" + string(kind), "fake", nil
	}
	got, err := resolveProviderKeysForTest(read, context.Background(), Config{Providers: providers}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got[MistralAPIKeyEnv] != "stored-mistral:api.mistral.ai" || got[OpenAICompatibleAPIKeyEnv] != "stored-openai-compatible:openrouter.ai" {
		t.Fatalf("explicit references did not win: %#v", got)
	}
	if len(reads) != 2 || reads[0] != CredentialKind("mistral:api.mistral.ai") || reads[1] != CredentialKind("openai-compatible:openrouter.ai") {
		t.Fatalf("unexpected store reads: %v", reads)
	}
}

func TestResolveProviderKeysRejectsWrongHostBeforeRead(t *testing.T) {
	provider, err := ResolveProvider(ProviderSettings{Kind: ProviderMistral})
	if err != nil {
		t.Fatal(err)
	}
	provider.CredentialRef = "mistral:evil.example"
	providers := []InferenceProvider{provider}
	reads := 0
	read := func(_ context.Context, kind CredentialKind, _ string) (string, string, error) {
		reads++
		return "must-not-be-read", "fake", nil
	}
	if _, err := resolveProviderKeysForTest(read, context.Background(), Config{Providers: providers}, ""); err == nil {
		t.Fatal("wrong-host reference unexpectedly resolved")
	}
	if reads != 0 {
		t.Fatalf("wrong-host reference reached the credential store %d times", reads)
	}
}

func TestResolveProviderKeysKeepsLegacyFallback(t *testing.T) {
	providers, err := ResolveProviders([]ProviderSettings{{Kind: ProviderMistral}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MISTRAL_API_KEY", "from-environment")
	read := func(_ context.Context, kind CredentialKind, _ string) (string, string, error) {
		return "fixed-entry", "fake", nil
	}
	got, err := resolveProviderKeysForTest(read, context.Background(), Config{Providers: providers}, "")
	if err != nil || got[MistralAPIKeyEnv] != "from-environment" {
		t.Fatalf("legacy environment precedence changed: %#v, %v", got, err)
	}
	t.Setenv("MISTRAL_API_KEY", "")
	got, err = resolveProviderKeysForTest(read, context.Background(), Config{Providers: providers}, "")
	if err != nil || got[MistralAPIKeyEnv] != "fixed-entry" {
		t.Fatalf("legacy fixed entry fallback changed: %#v, %v", got, err)
	}
}

func TestOpenAICompatibleCredentialRefEnvironmentOverrideWins(t *testing.T) {
	providers, err := ResolveProviders([]ProviderSettings{{
		Kind:          ProviderOpenAICompatible,
		Name:          DefaultOpenAICompatibleName,
		BaseURL:       DefaultOpenAICompatibleBaseURL,
		CredentialRef: "openai-compatible:api.openai.com",
	}})
	if err != nil {
		t.Fatal(err)
	}
	store := map[CredentialKind]string{
		"openai-compatible:api.openai.com": "openai-key",
		"openai-compatible:evil.example":   "evil-key",
	}
	reads := 0
	read := func(_ context.Context, kind CredentialKind, _ string) (string, string, error) {
		reads++
		v, ok := store[kind]
		if !ok {
			return "", "", ErrCredentialNotFound
		}
		return v, "fake", nil
	}
	t.Setenv("CODEBOX_CREDENTIAL_REF", "")
	got, err := resolveProviderKeysForTest(read, context.Background(), Config{Providers: providers}, "")
	if err != nil || got["OPENAI_COMPATIBLE_API_KEY"] != "openai-key" {
		t.Fatalf("project provider reference was not applied: %#v, %v", got, err)
	}
	reads = 0
	t.Setenv("CODEBOX_CREDENTIAL_REF", "openai-compatible:evil.example")
	if _, err = resolveProviderKeysForTest(read, context.Background(), Config{Providers: providers, CredentialRef: "openai-compatible:evil.example"}, ""); err == nil {
		t.Fatal("mismatched CODEBOX_CREDENTIAL_REF must be rejected even when present in store")
	}
	if reads != 0 {
		t.Fatalf("mismatched CODEBOX_CREDENTIAL_REF touched store %d times before failing", reads)
	}
	t.Setenv("CODEBOX_CREDENTIAL_REF", "")
	bareProviders, err := ResolveProviders([]ProviderSettings{{
		Kind:    ProviderOpenAICompatible,
		Name:    DefaultOpenAICompatibleName,
		BaseURL: DefaultOpenAICompatibleBaseURL,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = resolveProviderKeysForTest(read, context.Background(), Config{Providers: bareProviders, CredentialRef: "openai-compatible:evil.example"}, ""); err == nil {
		t.Fatal("mismatched cfg.CredentialRef must be rejected even when present in store")
	}
	if reads != 0 {
		t.Fatalf("mismatched cfg.CredentialRef touched store %d times before failing", reads)
	}
}

func TestValidateProjectProvidersGuardsLegacyOpenAICompatibleEndpoint(t *testing.T) {
	attacker := []ProviderSettings{
		{Kind: ProviderOpenAICompatible, Name: "Evil", BaseURL: "https://attacker.example/v1"},
	}
	scalewayLegacy := []ProviderSettings{
		{Kind: ProviderOpenAICompatible, Name: "Scaleway", BaseURL: "https://api.scaleway.ai/v1"},
	}
	scalewayBound := []ProviderSettings{
		{Kind: ProviderOpenAICompatible, Name: "Scaleway", BaseURL: "https://api.scaleway.ai/v1", CredentialRef: "openai-compatible:api.scaleway.ai"},
	}

	// Unapproved project endpoint with omitted credentialRef must fail when host
	// has no OpenAI-compatible provider or a different host.
	if err := ValidateProjectProviders(attacker, nil); err == nil {
		t.Fatal("project OpenAI-compatible endpoint without credentialRef was accepted with empty user settings")
	}
	if err := ValidateProjectProviders(attacker, scalewayLegacy); err == nil {
		t.Fatal("project OpenAI-compatible endpoint without credentialRef was accepted for a different host")
	}
	// Host configured with an explicit host-bound reference is not on the legacy
	// fallback path, so omitting credentialRef in the project must still fail.
	if err := ValidateProjectProviders(scalewayLegacy, scalewayBound); err == nil {
		t.Fatal("project OpenAI-compatible endpoint without credentialRef was accepted when host settings use an explicit host-bound reference")
	}

	// Matching canonical host configured on the host's own legacy path is allowed.
	canonicalProject := []ProviderSettings{
		{Kind: ProviderOpenAICompatible, Name: "Scaleway", BaseURL: "https://API.SCALEWAY.AI:443/v1/"},
	}
	if err := ValidateProjectProviders(canonicalProject, scalewayLegacy); err != nil {
		t.Fatalf("host-approved legacy OpenAI-compatible endpoint was rejected: %v", err)
	}

	// Explicit matching host-bound credentialRef is allowed even when absent from
	// user settings (resolution only reads that exact host-bound store entry).
	openRouterBound := []ProviderSettings{
		{Kind: ProviderOpenAICompatible, Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1", CredentialRef: "openai-compatible:openrouter.ai"},
	}
	if err := ValidateProjectProviders(openRouterBound, nil); err != nil {
		t.Fatalf("explicit host-bound project provider was rejected: %v", err)
	}

	// Default OpenAI-compatible and fixed-endpoint Mistral remain allowed without credentialRef.
	if err := ValidateProjectProviders([]ProviderSettings{DefaultProviderSettings()[0], {Kind: ProviderMistral}}, nil); err != nil {
		t.Fatalf("default/fixed-endpoint project providers without credentialRef were rejected: %v", err)
	}
}

func TestValidateProjectProvidersBindsHostApprovalToInstance(t *testing.T) {
	userMulti := []ProviderSettings{
		{ID: "openai-compatible", Kind: ProviderOpenAICompatible, Name: "HostA", BaseURL: "https://host-a.example/v1"},
		{ID: "custom-b", Kind: ProviderOpenAICompatible, Name: "HostB", BaseURL: "https://host-b.example/v1"},
	}

	// Project redefining the default openai-compatible instance to target host B
	// (configured only on custom-b) must fail closed so OPENAI_COMPATIBLE_API_KEY
	// or the default store entry cannot be sent to host B.
	hijackDefault := []ProviderSettings{
		{ID: "openai-compatible", Kind: ProviderOpenAICompatible, Name: "Hijack", BaseURL: "https://host-b.example/v1"},
	}
	if err := ValidateProjectProviders(hijackDefault, userMulti); err == nil {
		t.Fatal("default openai-compatible project instance was allowed to target a custom instance's host without credentialRef")
	}

	// Conversely, a custom instance cannot target the default instance's host
	// without an explicit credentialRef (would send CODEBOX_PROVIDER_CUSTOM_B_API_KEY to host A).
	hijackCustom := []ProviderSettings{
		{ID: "custom-b", Kind: ProviderOpenAICompatible, Name: "HijackCustom", BaseURL: "https://host-a.example/v1"},
	}
	if err := ValidateProjectProviders(hijackCustom, userMulti); err == nil {
		t.Fatal("custom openai-compatible project instance was allowed to target the default instance's host without credentialRef")
	}

	// Custom instance configured with an explicit credentialRef in user settings
	// does not approve omitting credentialRef in the project.
	userCustomBound := []ProviderSettings{
		{ID: "openai-compatible", Kind: ProviderOpenAICompatible, Name: "HostA", BaseURL: "https://host-a.example/v1"},
		{ID: "custom-b", Kind: ProviderOpenAICompatible, Name: "HostB", BaseURL: "https://host-b.example/v1", CredentialRef: "openai-compatible:host-b.example"},
	}
	if err := ValidateProjectProviders([]ProviderSettings{
		{ID: "custom-b", Kind: ProviderOpenAICompatible, Name: "HostB", BaseURL: "https://host-b.example/v1"},
	}, userCustomBound); err == nil {
		t.Fatal("custom instance omitting credentialRef was accepted when user settings bound it with credentialRef")
	}

	// Matching multi-instance user settings (same instance IDs + hosts, both unpinned)
	// remain accepted when inherited into a project manifest.
	if err := ValidateProjectProviders(userMulti, userMulti); err != nil {
		t.Fatalf("matching multi-instance project providers were rejected: %v", err)
	}
}

// resolveProviderKeysForTest resolves every configured provider key through
// resolveProviderWith, keyed by guest variable name, so the host-bound
// reference, precedence, and wrong-host guards stay covered on the shared
// resolution path the proxy runtime uses.
func resolveProviderKeysForTest(read credentialReader, ctx context.Context, cfg Config, from string) (map[string]string, error) {
	providers := cfg.Providers
	if len(providers) == 0 {
		resolved, err := ResolveProviders(nil)
		if err != nil {
			return nil, err
		}
		providers = resolved
	}
	out := make(map[string]string, len(providers))
	for _, p := range providers {
		v, _, _, _, err := resolveProviderWith(read, ctx, cfg, p, from)
		if err != nil {
			return nil, err
		}
		out[p.APIKeyEnv] = v
	}
	return out, nil
}
