package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

type stubStorePlugin struct {
	id       string
	priority int
	caps     plugin.CredentialStoreCapabilities
	plats    []string
	openFn   func(json.RawMessage) (plugin.CredentialStore, error)
}

func (s *stubStorePlugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{ID: s.id, DisplayName: s.id, Platforms: s.plats}
}
func (s *stubStorePlugin) Capabilities() plugin.CredentialStoreCapabilities { return s.caps }
func (s *stubStorePlugin) Priority() int                                    { return s.priority }
func (s *stubStorePlugin) ConfigFields() []plugin.FieldSpec                 { return nil }
func (s *stubStorePlugin) Open(raw json.RawMessage) (plugin.CredentialStore, error) {
	return s.openFn(raw)
}

type stubStore struct {
	kind     string
	getFn    func(context.Context, plugin.CredentialKind) (string, error)
	getCalls int
}

func (s *stubStore) Kind() string                                             { return s.kind }
func (s *stubStore) Put(context.Context, plugin.CredentialKind, string) error { return nil }
func (s *stubStore) Get(ctx context.Context, kind plugin.CredentialKind) (string, error) {
	s.getCalls++
	return s.getFn(ctx, kind)
}
func (s *stubStore) Remove(context.Context, plugin.CredentialKind) error { return nil }
func (s *stubStore) Verify(context.Context) error                        { return nil }
func (s *stubStore) Generation(context.Context, plugin.CredentialKind) (string, error) {
	return "", nil
}

type stubSourcePlugin struct {
	id     string
	remote bool
	plats  []string
	openFn func(context.Context, json.RawMessage, plugin.CredentialStore, *http.Client) (plugin.ProjectSecretValueSource, error)
}

func (s *stubSourcePlugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{ID: s.id, DisplayName: s.id, Platforms: s.plats}
}
func (s *stubSourcePlugin) Capabilities() plugin.ProjectSecretSourceCapabilities {
	return plugin.ProjectSecretSourceCapabilities{Remote: s.remote}
}
func (s *stubSourcePlugin) ConfigFields() []plugin.FieldSpec { return nil }
func (s *stubSourcePlugin) Open(ctx context.Context, raw json.RawMessage, hostStore plugin.CredentialStore, client *http.Client) (plugin.ProjectSecretValueSource, error) {
	return s.openFn(ctx, raw, hostStore, client)
}

type stubValueSource struct {
	calls int
	last  []plugin.ProjectSecretValueRequest
	fn    func(context.Context, []plugin.ProjectSecretValueRequest) (map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue, error)
}

func (s *stubValueSource) ResolveProjectSecretValues(ctx context.Context, reqs []plugin.ProjectSecretValueRequest) (map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue, error) {
	s.calls++
	s.last = append([]plugin.ProjectSecretValueRequest(nil), reqs...)
	return s.fn(ctx, reqs)
}

func TestReadCredentialNeverDowngradesPastFailedNativeStore(t *testing.T) {
	t.Parallel()

	for _, state := range []string{
		plugin.StoreStateLocked,
		plugin.StoreStateDenied,
		plugin.StoreStateUnavailable,
		plugin.StoreStateCorrupt,
	} {
		state := state
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			nativeStore := &stubStore{
				kind: "native",
				getFn: func(context.Context, plugin.CredentialKind) (string, error) {
					return "", &plugin.StoreError{Op: "get", Kind: "native", State: state}
				},
			}
			fallbackStore := &stubStore{
				kind: "fallback",
				getFn: func(context.Context, plugin.CredentialKind) (string, error) {
					return "plaintext-fallback-secret", nil
				},
			}

			reg := plugin.NewRegistry(plugin.WithGOOS("linux"))
			// Register fallback FIRST to prove Priority() ordering overrides registration order.
			if err := reg.RegisterCredentialStore(&stubStorePlugin{
				id:       "fallback",
				priority: plugin.StorePriorityFallback,
				caps:     plugin.CredentialStoreCapabilities{Native: false, RequiresConsent: true},
				openFn:   func(json.RawMessage) (plugin.CredentialStore, error) { return fallbackStore, nil },
			}); err != nil {
				t.Fatal(err)
			}
			if err := reg.RegisterCredentialStore(&stubStorePlugin{
				id:       "native",
				priority: plugin.StorePriorityNative,
				caps:     plugin.CredentialStoreCapabilities{Native: true},
				plats:    []string{"linux"},
				openFn:   func(json.RawMessage) (plugin.CredentialStore, error) { return nativeStore, nil },
			}); err != nil {
				t.Fatal(err)
			}

			_, gotStore, err := core.ReadCredentialFromRegistry(context.Background(), reg, "openai-compatible", core.CredentialReadOptions{})
			var se *plugin.StoreError
			if !errors.As(err, &se) || se.State != state {
				t.Fatalf("err = %v, want StoreError with state %q", err, state)
			}
			if gotStore != "native" {
				t.Fatalf("failing storeID = %q, want native", gotStore)
			}
			if fallbackStore.getCalls != 0 {
				t.Fatalf("fallback store was consulted %d times after native %s failure", fallbackStore.getCalls, state)
			}
		})
	}
}

func TestReadCredentialFallbackOnNotFoundAndPinnedStoreIsolation(t *testing.T) {
	t.Parallel()

	nativeStore := &stubStore{
		kind: "native",
		getFn: func(context.Context, plugin.CredentialKind) (string, error) {
			return "", plugin.ErrCredentialNotFound
		},
	}
	fallbackStore := &stubStore{
		kind: "fallback",
		getFn: func(context.Context, plugin.CredentialKind) (string, error) {
			return "from-consented-file", nil
		},
	}

	reg := plugin.NewRegistry(plugin.WithGOOS("linux"))
	_ = reg.RegisterCredentialStore(&stubStorePlugin{
		id:       "native",
		priority: plugin.StorePriorityNative,
		caps:     plugin.CredentialStoreCapabilities{Native: true},
		openFn:   func(json.RawMessage) (plugin.CredentialStore, error) { return nativeStore, nil },
	})
	_ = reg.RegisterCredentialStore(&stubStorePlugin{
		id:       "fallback",
		priority: plugin.StorePriorityFallback,
		caps:     plugin.CredentialStoreCapabilities{RequiresConsent: true},
		openFn:   func(json.RawMessage) (plugin.CredentialStore, error) { return fallbackStore, nil },
	})

	// 1. Native returns not-found -> chain reads consented fallback.
	val, storeID, err := core.ReadCredentialFromRegistry(context.Background(), reg, "openai-compatible", core.CredentialReadOptions{})
	if err != nil || val != "from-consented-file" || storeID != "fallback" {
		t.Fatalf("unpinned chain = (%q, %q, %v), want (from-consented-file, fallback, nil)", val, storeID, err)
	}

	// 2. Pinned store reads ONLY the pinned store even if native is broken/unavailable.
	nativeStore.getCalls = 0
	nativeStore.getFn = func(context.Context, plugin.CredentialKind) (string, error) {
		return "", &plugin.StoreError{Op: "get", Kind: "native", State: plugin.StoreStateUnavailable}
	}
	val, storeID, err = core.ReadCredentialFromRegistry(context.Background(), reg, "openai-compatible", core.CredentialReadOptions{
		PinnedStoreID: "fallback",
	})
	if err != nil || val != "from-consented-file" || storeID != "fallback" {
		t.Fatalf("pinned read = (%q, %q, %v)", val, storeID, err)
	}
	if nativeStore.getCalls != 0 {
		t.Fatalf("pinned read consulted native store %d times", nativeStore.getCalls)
	}

	// 3. Pinned consent store that was deleted reports ErrCredentialNotFound.
	fallbackStore.getFn = func(context.Context, plugin.CredentialKind) (string, error) {
		return "", plugin.ErrFileStoreNotConsented
	}
	if _, _, err := core.ReadCredentialFromRegistry(context.Background(), reg, "openai-compatible", core.CredentialReadOptions{
		PinnedStoreID: "fallback",
	}); !errors.Is(err, plugin.ErrCredentialNotFound) {
		t.Fatalf("pinned absent fallback = %v, want ErrCredentialNotFound", err)
	}

	// 4. Unpinned chain when native is not-found and consent fallback is unconsented -> ErrCredentialNotFound.
	nativeStore.getFn = func(context.Context, plugin.CredentialKind) (string, error) {
		return "", plugin.ErrCredentialNotFound
	}
	if _, _, err := core.ReadCredentialFromRegistry(context.Background(), reg, "openai-compatible", core.CredentialReadOptions{}); !errors.Is(err, plugin.ErrCredentialNotFound) {
		t.Fatalf("unpinned absent fallback = %v, want ErrCredentialNotFound", err)
	}
}

func TestOpenProjectSecretSourceFailsClosedWhenDeclaredSourceMissing(t *testing.T) {
	t.Parallel()

	localCalled := false
	reg := plugin.NewRegistry(plugin.WithDefaults(plugin.BuildDefaults{SecretSource: "local"}))
	if err := reg.RegisterSecretSource(&stubSourcePlugin{
		id:     "local",
		remote: false,
		openFn: func(context.Context, json.RawMessage, plugin.CredentialStore, *http.Client) (plugin.ProjectSecretValueSource, error) {
			localCalled = true
			return &stubValueSource{}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Declared "gateway" is not compiled into reg -> MUST fail closed with ErrSecretSourceUnconfigured.
	_, _, err := core.OpenProjectSecretSource(context.Background(), reg, core.ProjectSecretSourceOptions{
		DeclaredSourceID: "gateway",
	})
	if !errors.Is(err, plugin.ErrSecretSourceUnconfigured) {
		t.Fatalf("missing declared source err = %v, want ErrSecretSourceUnconfigured", err)
	}
	if localCalled {
		t.Fatal("missing declared remote source fell back to local source")
	}

	// Empty DeclaredSourceID opens default local source.
	src, p, err := core.OpenProjectSecretSource(context.Background(), reg, core.ProjectSecretSourceOptions{})
	if err != nil || src == nil || p.Meta().ID != "local" {
		t.Fatalf("default source = (%v, %v, %v)", src, p, err)
	}
}

func TestResolveProjectSecretValuesDeduplicatesEnforcesCompletenessAndStripsExtras(t *testing.T) {
	t.Parallel()

	id1 := plugin.ProjectSecretIdentity{Profile: "development", Component: ".env", Name: "DB_URL"}
	id2 := plugin.ProjectSecretIdentity{Profile: "development", Component: ".env", Name: "API_KEY"}
	extra := plugin.ProjectSecretIdentity{Profile: "development", Component: ".env", Name: "UNAPPROVED_SECRET"}

	src := &stubValueSource{
		fn: func(_ context.Context, reqs []plugin.ProjectSecretValueRequest) (map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue, error) {
			return map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue{
				id1:   {Value: "db-val", Source: "gateway"}, // empty Reference should inherit req.Reference
				id2:   {Value: "api-val", Source: "gateway", Reference: "gateway-rev-9/ref2"},
				extra: {Value: "unapproved-smuggled", Source: "gateway"},
			}, nil
		},
	}

	got, err := core.ResolveProjectSecretValues(context.Background(), src, "gateway", []plugin.ProjectSecretValueRequest{
		{Identity: id1, Reference: "ref1"},
		{Identity: id1, Reference: "ref1"}, // duplicate delivery
		{Identity: id2, Reference: "ref2"},
	})
	if err != nil {
		t.Fatalf("ResolveProjectSecretValues: %v", err)
	}
	if src.calls != 1 || len(src.last) != 2 {
		t.Fatalf("expected 1 deduplicated batch of 2, got calls=%d len=%d", src.calls, len(src.last))
	}
	if got[id1].Reference != "ref1" || got[id2].Reference != "gateway-rev-9/ref2" {
		t.Fatalf("references = %+v", got)
	}
	if _, leaked := got[extra]; leaked {
		t.Fatal("unrequested extra secret was not stripped by Core")
	}

	// Missing requested identity fails closed.
	incomplete := &stubValueSource{
		fn: func(context.Context, []plugin.ProjectSecretValueRequest) (map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue, error) {
			return map[plugin.ProjectSecretIdentity]plugin.ProjectSecretValue{
				id1: {Value: "db-val", Source: "gateway"},
			}, nil
		},
	}
	_, err = core.ResolveProjectSecretValues(context.Background(), incomplete, "gateway", []plugin.ProjectSecretValueRequest{
		{Identity: id1},
		{Identity: id2},
	})
	if err == nil || !strings.Contains(err.Error(), id2.String()) {
		t.Fatalf("missing identity err = %v, want error naming %s", err, id2)
	}

	// Nil source with declared remote source fails closed with ErrSecretSourceUnconfigured.
	if _, err := core.ResolveProjectSecretValues(context.Background(), nil, "gateway", []plugin.ProjectSecretValueRequest{{Identity: id1}}); !errors.Is(err, plugin.ErrSecretSourceUnconfigured) {
		t.Fatalf("nil declared source err = %v, want ErrSecretSourceUnconfigured", err)
	}
}
