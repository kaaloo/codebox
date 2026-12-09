package codebox

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestRegisteredBindingsAreValid(t *testing.T) {
	if err := validateSecretBindings(msbSecretBindings()); err != nil {
		t.Fatalf("the built-in registry must be valid: %v", err)
	}
}

func TestBindingForKindResolvesPlatformKinds(t *testing.T) {
	for kind, wantEnv := range map[CredentialKind]string{
		CredentialOpenAICompatible: OpenAICompatibleAPIKeyEnv,
		CredentialMistral:          MistralAPIKeyEnv,
	} {
		b, ok := bindingForKind(kind)
		if !ok || !b.Provider || b.GuestEnv != wantEnv {
			t.Fatalf("binding for %s = %+v (ok=%v)", kind, b, ok)
		}
	}
}

func TestValidateSecretBindingsRejectsCrossedDestinations(t *testing.T) {
	base := func() []msbSecretBinding {
		return []msbSecretBinding{
			{Kind: CredentialOpenAICompatible, GuestEnv: "OPENAI_COMPATIBLE_API_KEY", HostEnv: "H1", AllowHosts: []string{"provider.example.test"}},
			{Kind: CredentialGithub, GuestEnv: "GITHUB_TOKEN", HostEnv: "H2", AllowHosts: []string{"github.com"}, Optional: true},
		}
	}
	// A host allowed by two bindings could receive either credential: the
	// "no crossed destinations" invariant (issue #74) forbids it.
	crossed := base()
	crossed[1].AllowHosts = []string{"provider.example.test"}
	if err := validateSecretBindings(crossed); err == nil || !strings.Contains(err.Error(), "provider.example.test") {
		t.Fatalf("shared allowed host must be rejected: %v", err)
	}
	// Two bindings exposing the same guest variable would fight over it.
	dup := base()
	dup[1].GuestEnv = "OPENAI_COMPATIBLE_API_KEY"
	if err := validateSecretBindings(dup); err == nil || !strings.Contains(err.Error(), "OPENAI_COMPATIBLE_API_KEY") {
		t.Fatalf("duplicate guest variable must be rejected: %v", err)
	}
	// A non-DNS allow host (wildcard, scheme, bare word) is a config error.
	for _, host := range []string{"*.example.fr", "https://example.fr", "localhost", "example"} {
		bad := base()
		bad[1].AllowHosts = []string{host}
		if err := validateSecretBindings(bad); err == nil {
			t.Fatalf("allow host %q must be rejected", host)
		}
	}
	if err := validateSecretBindings(base()); err != nil {
		t.Fatalf("valid set rejected: %v", err)
	}
}

func TestBindingsRevisionIgnoresValues(t *testing.T) {
	a := testBindings("first-value")
	b := testBindings("rotated-value")
	if bindingsRevision(a) != bindingsRevision(b) {
		t.Fatal("a value rotation within an unchanged set must not move the revision")
	}
	// The source participates: an env-sourced and a store-sourced openai-compatible
	// binding are different states (revocation can only reach the latter).
	c := testBindings("first-value")
	c[0].source = bindingSourceStore
	if bindingsRevision(a) == bindingsRevision(c) {
		t.Fatal("the credential source must participate in the revision")
	}
	// Changing the guest-visible placeholder must refresh the proxy binding,
	// even when the stored value and all other binding metadata are unchanged.
	e := testBindings("first-value")
	e[0].Placeholder = "$MSB_PROJECT_API_KEY_rotated"
	if bindingsRevision(a) == bindingsRevision(e) {
		t.Fatal("the guest placeholder must participate in the revision")
	}
	// Adding an optional binding moves the revision.
	d := append(testBindings("first-value"), resolvedBinding{
		msbSecretBinding: msbSecretBindings()[1], source: bindingSourceStore, value: "tok",
	})
	if bindingsRevision(a) == bindingsRevision(d) {
		t.Fatal("adding a binding must move the revision")
	}
}

func TestStoreBoundEntries(t *testing.T) {
	// github, store-sourced from the native store; its entry is its own kind.
	bindings := append(testBindings("k"), resolvedBinding{
		msbSecretBinding: msbSecretBindings()[1], source: bindingSourceStore, value: "tok", store: "native",
	})
	if got := storeBoundEntries(bindings); !reflect.DeepEqual(got, []string{"github@native#github"}) {
		t.Fatalf("storeBoundEntries = %v", got)
	}
	// An OpenAI-compatible binding fed by a differently-named credentialRef records the
	// entry it was read from *and* the guest binding it fed: revocation
	// addresses entries, and "github" here must drop OPENAI_COMPATIBLE_API_KEY, not
	// GITHUB_TOKEN.
	ref := []resolvedBinding{{
		msbSecretBinding: msbSecretBindings()[0], source: bindingSourceStore,
		value: "k", store: "file", entry: "github",
	}}
	if got := storeBoundEntries(ref); !reflect.DeepEqual(got, []string{"github@file#openai-compatible"}) {
		t.Fatalf("credentialRef entry must be recorded with its guest binding: %v", got)
	}
	envOnly := testBindings("k")
	if got := storeBoundEntries(envOnly); got != nil {
		t.Fatalf("env-sourced set must yield no store-bound records: %v", got)
	}
}

func TestParseBoundStoreEntryFormats(t *testing.T) {
	cases := []struct {
		record  string
		form    boundRecordForm
		entry   string
		store   string
		binding CredentialKind
	}{
		{"github@native#openai-compatible", boundRecordFull, "github", "native", CredentialOpenAICompatible},
		{"openai-compatible@file#openai-compatible", boundRecordFull, "openai-compatible", "file", CredentialOpenAICompatible},
		{"openai-compatible@native", boundRecordInterim, "openai-compatible", "native", CredentialOpenAICompatible},
		{"openai-compatible", boundRecordLegacy, "openai-compatible", "", CredentialOpenAICompatible},
		{pendingBoundEntry, boundRecordPending, "", "", ""},
	}
	for _, c := range cases {
		got, form := parseBoundStoreEntry(c.record)
		if form != c.form {
			t.Fatalf("%q: form = %v, want %v", c.record, form, c.form)
		}
		if form == boundRecordPending {
			continue
		}
		if got.Entry != c.entry || got.Store != c.store || got.Binding != c.binding {
			t.Fatalf("%q: %+v", c.record, got)
		}
	}
}

// TestCredentialGenerationBumpsOnWrite pins the rotation detection the third
// review asked for: `auth add` bumps a non-secret per-kind counter, so
// reconcile can see a value change without hashing or deriving anything from
// the value itself.
func TestCredentialGenerationBumpsOnWrite(t *testing.T) {
	dir := t.TempDir()
	if n, err := credentialGenerationIn(DefaultFS, dir, CredentialOpenAICompatible); err != nil || n != 0 {
		t.Fatalf("initial generation = %d, %v", n, err)
	}
	if err := writeCredentialGeneration(DefaultFS, dir, CredentialOpenAICompatible); err != nil {
		t.Fatal(err)
	}
	if err := writeCredentialGeneration(DefaultFS, dir, CredentialOpenAICompatible); err != nil {
		t.Fatal(err)
	}
	if n, err := credentialGenerationIn(DefaultFS, dir, CredentialOpenAICompatible); err != nil || n != 2 {
		t.Fatalf("generation after two writes = %d, %v", n, err)
	}
	// Kinds are independent.
	if n, err := credentialGenerationIn(DefaultFS, dir, CredentialGithub); err != nil || n != 0 {
		t.Fatalf("github generation = %d, %v", n, err)
	}
}

// TestBindingsRevisionIncludesStore pins the second review's P2: when both
// stores hold the same entry, losing the native one changes only which store
// answers, so the revision must move or a healthy instance takes the no-op
// path and never rebinds from the fallback.
func TestBindingsRevisionIncludesStore(t *testing.T) {
	fromNative := []resolvedBinding{{
		msbSecretBinding: msbSecretBindings()[0], source: bindingSourceStore, value: "k", store: "native", entry: "openai-compatible",
	}}
	fromFile := []resolvedBinding{{
		msbSecretBinding: msbSecretBindings()[0], source: bindingSourceStore, value: "k", store: "file", entry: "openai-compatible",
	}}
	if bindingsRevision(fromNative) == bindingsRevision(fromFile) {
		t.Fatal("a native-to-fallback transition must move the revision")
	}
	// A different entry feeding the same binding is also a different state.
	otherEntry := []resolvedBinding{{
		msbSecretBinding: msbSecretBindings()[0], source: bindingSourceStore, value: "k", store: "native", entry: "github",
	}}
	if bindingsRevision(fromNative) == bindingsRevision(otherEntry) {
		t.Fatal("a different credentialRef entry must move the revision")
	}
}

func TestWithHostSecretsPublishesAndRestores(t *testing.T) {
	bindings := testBindings("secret-value")
	hostEnv := bindings[0].HostEnv
	os.Unsetenv(hostEnv)
	// A pre-existing variable is restored, not lost.
	t.Setenv("CODEBOX_HOST_PREEXISTING", "original")
	pre := resolvedBinding{msbSecretBinding: msbSecretBinding{
		Kind: CredentialGithub, GuestEnv: "G", HostEnv: "CODEBOX_HOST_PREEXISTING", AllowHosts: []string{"example.fr"},
	}, source: bindingSourceStore, value: "override"}
	all := append(bindings, pre)

	var seen, seenPre string
	err := withHostSecrets(all, func() error {
		seen = os.Getenv(hostEnv)
		seenPre = os.Getenv("CODEBOX_HOST_PREEXISTING")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen != "secret-value" || seenPre != "override" {
		t.Fatalf("transport variables not published: %q, %q", seen, seenPre)
	}
	if _, ok := os.LookupEnv(hostEnv); ok {
		t.Fatalf("transport variable %s was not removed afterwards", hostEnv)
	}
	if got := os.Getenv("CODEBOX_HOST_PREEXISTING"); got != "original" {
		t.Fatalf("pre-existing variable clobbered: %q", got)
	}
}

func TestResolveOpenAICompatiblePrecedence(t *testing.T) {
	// The legacy environment wins over the default stored credential and
	// loses to an explicit credentialRef.
	v, src, _, entry, err := resolveOpenAICompatible(context.Background(), Config{APIKey: "env-key"}, "")
	if err != nil || v != "env-key" || src != bindingSourceEnv {
		t.Fatalf("env source: %q, %q, %v", v, src, err)
	}
	if entry != "" {
		t.Fatalf("an env-sourced value has no store entry: %q", entry)
	}
	// A credentialRef records the entry it named, so revocation can address
	// it even when it differs from the binding's own kind.
	ref := Config{CredentialRef: "my-provider"}
	v, src, _, entry, err = resolveOpenAICompatibleWith(func(context.Context, CredentialKind, string) (string, string, error) {
		return "ref-value", "file", nil
	}, context.Background(), ref, "")
	if err != nil || v != "ref-value" || src != bindingSourceStore || entry != "my-provider" {
		t.Fatalf("credentialRef resolution: %q, %q, %q, %v", v, src, entry, err)
	}
	// An explicit credentialRef that names nothing stored is a hard error
	// naming the reference, never a silent fallback to another source.
	_, _, _, _, err = resolveOpenAICompatible(context.Background(), Config{
		APIKey:        "env-key",
		CredentialRef: "definitely-not-stored-anywhere",
	}, "")
	if err == nil || !strings.Contains(err.Error(), "definitely-not-stored-anywhere") {
		t.Fatalf("unknown credentialRef must fail by name: %v", err)
	}
}

func TestResolveOpenAICompatibleTrimsEnvironment(t *testing.T) {
	value, source, _, _, err := resolveOpenAICompatibleWith(func(context.Context, CredentialKind, string) (string, string, error) {
		t.Fatal("a non-empty trimmed environment value must win without a store read")
		return "", "", nil
	}, context.Background(), Config{APIKey: "  environment-secret \n"}, "")
	if err != nil || value != "environment-secret" || source != bindingSourceEnv {
		t.Fatalf("trimmed environment = %q from %q, err %v", value, source, err)
	}
	value, source, _, _, err = resolveOpenAICompatibleWith(func(context.Context, CredentialKind, string) (string, string, error) {
		return "stored-secret", "file", nil
	}, context.Background(), Config{APIKey: " \n\t "}, "")
	if err != nil || value != "stored-secret" || source != bindingSourceStore {
		t.Fatalf("whitespace-only environment must fall back to the store: %q from %q, err %v", value, source, err)
	}
}

func TestResolveBindingsSkipsUnapprovedOptionals(t *testing.T) {
	m := newTestSealedGuestHost(t, &fakeGuestRuntime{})
	bindings, err := m.resolveBindings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings[0].Kind != CredentialOpenAICompatible {
		t.Fatalf("only the required binding may resolve without approval: %+v", bindings)
	}
}

func TestResolveBindingsApprovedOptionalIsBound(t *testing.T) {
	m := newTestSealedGuestHost(t, &fakeGuestRuntime{})
	m.cfg.APIKey = ""
	m.credentialRead = stubReader("stored")
	path := bindingApprovalsPath(m.StateDir, m.InstanceName())
	if err := ApproveBinding(DefaultFS, path, CredentialGithub); err != nil {
		t.Fatal(err)
	}
	bindings, err := m.resolveBindings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 2 || bindings[1].Kind != CredentialGithub || bindings[1].value != "stored-github" {
		t.Fatalf("approved optional binding must resolve from the store: %+v", bindings)
	}
	if bindings[1].source != bindingSourceStore {
		t.Fatalf("optional bindings are store-sourced: %q", bindings[1].source)
	}
}

func TestResolveBindingsApprovedButUnstoredIsSkipped(t *testing.T) {
	m := newTestSealedGuestHost(t, &fakeGuestRuntime{})
	m.credentialRead = func(context.Context, CredentialKind, string) (string, string, error) {
		return "", "", ErrCredentialNotFound
	}
	path := bindingApprovalsPath(m.StateDir, m.InstanceName())
	if err := ApproveBinding(DefaultFS, path, CredentialContext7); err != nil {
		t.Fatal(err)
	}
	bindings, err := m.resolveBindings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 {
		t.Fatalf("an approved-but-unstored optional must be skipped, not fatal: %+v", bindings)
	}
}

func TestApproveBindingRejectsUnknownAndRequired(t *testing.T) {
	path := bindingApprovalsPath(t.TempDir(), "inst")
	if err := ApproveBinding(DefaultFS, path, CredentialKind("gitlab")); err == nil {
		t.Fatal("unknown kind approved")
	}
	if err := ApproveBinding(DefaultFS, path, CredentialOpenAICompatible); err == nil {
		t.Fatal("the required openai-compatible binding needs no approval and must be rejected")
	}
	if err := ApproveBinding(DefaultFS, path, CredentialGithub); err != nil {
		t.Fatal(err)
	}
	a, err := ReadBindingApprovals(DefaultFS, path)
	if err != nil || !a.Approves(CredentialGithub) {
		t.Fatalf("approval round trip: %+v, %v", a, err)
	}
	if err := RevokeBindingApproval(DefaultFS, path, CredentialGithub); err != nil {
		t.Fatal(err)
	}
	a, err = ReadBindingApprovals(DefaultFS, path)
	if err != nil || a.Approves(CredentialGithub) {
		t.Fatalf("revocation round trip: %+v, %v", a, err)
	}
}

var errTest = errorString("test failure")

type errorString string

func (e errorString) Error() string { return string(e) }

// stubReader returns a credentialReader that answers every kind from one
// store, so resolution and revocation paths can be driven without a keychain.
func stubReader(value string) credentialReader {
	return func(_ context.Context, kind CredentialKind, from string) (string, string, error) {
		if value == "" {
			return "", "", ErrCredentialNotFound
		}
		store := from
		if store == "" {
			store = "native"
		}
		return value + "-" + string(kind), store, nil
	}
}

// TestReadStoredWithNoSilentFallback pins the third review's P1: a pinned
// native store that answers "unavailable" must surface that error even when a
// consented file store holds the kind. Only a genuine not-found continues to
// the fallback; anything else is a state the runtime must not paper over.
func TestReadStoredWithNoSilentFallback(t *testing.T) {
	unavailable := storeErrorf("get", "secret-service", "unavailable", "daemon down")
	// Pinned native + fallback answering: the native error must surface.
	_, _, err := readStoredWithNative(context.Background(), CredentialOpenAICompatible,
		func(context.Context, CredentialKind) (string, error) { return "", unavailable },
		func(context.Context, CredentialKind) (string, error) { return "fallback-value", nil })
	if err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("the native store's unavailable state must surface: %v", err)
	}
	// Native not-found + fallback holding the entry: the fallback is the
	// documented continuation.
	v, store, err := readStoredWithNative(context.Background(), CredentialOpenAICompatible,
		func(context.Context, CredentialKind) (string, error) { return "", ErrCredentialNotFound },
		func(context.Context, CredentialKind) (string, error) { return "fallback-value", nil })
	if err != nil || v != "fallback-value" || store != "file" {
		t.Fatalf("not-found must continue to the fallback: %q, %q, %v", v, store, err)
	}
	// Native locked: hard error, the same no-silent-downgrade contract.
	locked := storeErrorf("get", "secret-service", "locked", "collection locked")
	_, _, err = readStoredWithNative(context.Background(), CredentialOpenAICompatible,
		func(context.Context, CredentialKind) (string, error) { return "", locked },
		func(context.Context, CredentialKind) (string, error) { return "fallback-value", nil })
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("a locked native store must surface: %v", err)
	}
}

// TestResolveBindingsApprovedOptionalHardError pins the fourth review's P2:
// a locked/denied/unavailable/corrupt store on an APPROVED optional binding
// aborts the resolution. Skipping it would make the omission the desired
// set, and the refresh would strip the persisted registration.
func TestResolveBindingsApprovedOptionalHardError(t *testing.T) {
	m := newTestSealedGuestHost(t, &fakeGuestRuntime{})
	m.credentialRead = func(_ context.Context, kind CredentialKind, from string) (string, string, error) {
		if kind == CredentialGithub {
			return "", "", storeErrorf("get", "secret-service", "locked", "collection locked")
		}
		return "value", "native", nil
	}
	path := bindingApprovalsPath(m.StateDir, m.InstanceName())
	if err := ApproveBinding(DefaultFS, path, CredentialGithub); err != nil {
		t.Fatal(err)
	}
	_, err := m.resolveBindings(context.Background())
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("a locked store on an approved binding must abort, not skip: %v", err)
	}
}

// TestStoreGenerationComposite pins the fourth review's P1: the rotation
// marker must cover EVERY store-sourced binding, so rotating an approved
// optional credential moves the composite even though OpenAI-compatible resolves first.
func TestStoreGenerationComposite(t *testing.T) {
	fs, stateDir := DefaultFS, t.TempDir()
	// OpenAI-compatible store-sourced (generation 1) + github approved (generation 5).
	openAI := []resolvedBinding{{
		msbSecretBinding: msbSecretBindings()[0], source: bindingSourceStore,
		value: "k", store: "native", entry: "openai-compatible",
	}}
	github := []resolvedBinding{{
		msbSecretBinding: msbSecretBindings()[1], source: bindingSourceStore,
		value: "tok", store: "native", entry: "github",
	}}
	both := append(append([]resolvedBinding{}, openAI...), github...)

	base := storeGenerationOf(fs, stateDir, both)
	if base == "" || !strings.Contains(base, "openai-compatible@native") || !strings.Contains(base, "github@native") {
		t.Fatalf("the composite must cover every store-sourced binding: %q", base)
	}
	// Bumping only the github generation must move the composite.
	if err := writeCredentialGeneration(fs, stateDir, CredentialGithub); err != nil {
		t.Fatal(err)
	}
	rotated := storeGenerationOf(fs, stateDir, both)
	if base == rotated {
		t.Fatal("rotating a non-first binding must move the composite marker")
	}
	// Removing the github binding changes the composite too.
	if storeGenerationOf(fs, stateDir, openAI) == base {
		t.Fatal("dropping a binding must change the composite marker")
	}
}

// TestStoreGenerationFollowsTheResolvedStore pins the fifth review's P1: the
// generation source must be the store the binding resolved from. A stale
// fallback generation (entries survive Remove in the file store) must not
// mask a native rotation.
func TestStoreGenerationFollowsTheResolvedStore(t *testing.T) {
	fs, stateDir := DefaultFS, t.TempDir()
	native := []resolvedBinding{{
		msbSecretBinding: msbSecretBindings()[0], source: bindingSourceStore,
		value: "k", store: "native", entry: "openai-compatible",
	}}
	// Host-side counter (what a native-sourced binding reads) at N.
	if err := writeCredentialGeneration(fs, stateDir, CredentialOpenAICompatible); err != nil {
		t.Fatal(err)
	}
	base := storeGenerationOf(fs, stateDir, native)
	if !strings.Contains(base, "openai-compatible@native:1") {
		t.Fatalf("a native-sourced binding reads the host-side counter: %q", base)
	}
	// A native rotation moves the composite even though the file store
	// exists and would answer a generation for the same entry.
	if err := writeCredentialGeneration(fs, stateDir, CredentialOpenAICompatible); err != nil {
		t.Fatal(err)
	}
	rotated := storeGenerationOf(fs, stateDir, native)
	if base == rotated {
		t.Fatal("a native rotation must move the composite marker")
	}
	// The file store's own counter participates only for file-sourced
	// bindings.
	fromFile := []resolvedBinding{{
		msbSecretBinding: msbSecretBindings()[0], source: bindingSourceStore,
		value: "k", store: "file", entry: "openai-compatible",
	}}
	if got := storeGenerationOf(fs, stateDir, fromFile); !strings.Contains(got, "openai-compatible@file:") {
		t.Fatalf("a file-sourced binding must use the file store's counter: %q", got)
	}
}

func TestProjectSecretsCannotShadowAProviderVariable(t *testing.T) {
	reserved := reservedGuestEnvs()
	for _, env := range []string{MistralAPIKeyEnv, OpenAICompatibleAPIKeyEnv, "GITHUB_TOKEN", "CONTEXT7_API_KEY"} {
		if !reserved[env] {
			t.Fatalf("%s must be reserved against project-secret shadowing", env)
		}
	}
}

func TestGitHubBindingAllowsPlaceholderForInferenceHosts(t *testing.T) {
	providers, err := ResolveProviders([]ProviderSettings{
		DefaultProviderSettings()[0],
		{Kind: ProviderMistral},
		{Kind: ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bindings := msbSecretBindingsFor(providers)
	if err := validateSecretBindings(bindings); err != nil {
		t.Fatalf("validateSecretBindings: %v", err)
	}
	var gh *msbSecretBinding
	for i := range bindings {
		if bindings[i].Kind == CredentialGithub {
			gh = &bindings[i]
			break
		}
	}
	if gh == nil {
		t.Fatal("missing github binding")
	}
	wantAllow := []string{"github.com", "api.github.com", "raw.githubusercontent.com"}
	if strings.Join(gh.AllowHosts, ",") != strings.Join(wantAllow, ",") {
		t.Fatalf("github AllowHosts = %v, want %v", gh.AllowHosts, wantAllow)
	}
	wantPlaceholder := []string{"api.mistral.ai", "api.openai.com"}
	if strings.Join(gh.AllowPlaceholderFor, ",") != strings.Join(wantPlaceholder, ",") {
		t.Fatalf("github AllowPlaceholderFor = %v, want %v", gh.AllowPlaceholderFor, wantPlaceholder)
	}

	// bindingsRevision must change when AllowPlaceholderFor changes so existing
	// sandboxes refresh their proxy policy on next start.
	without := []resolvedBinding{{msbSecretBinding: msbSecretBinding{Kind: CredentialGithub, GuestEnv: "GITHUB_TOKEN", HostEnv: "CODEBOX_HOST_GITHUB_TOKEN", AllowHosts: wantAllow}, source: bindingSourceStore, store: "native"}}
	with := []resolvedBinding{{msbSecretBinding: *gh, source: bindingSourceStore, store: "native"}}
	if bindingsRevision(without) == bindingsRevision(with) {
		t.Fatal("bindingsRevision must reflect AllowPlaceholderFor changes")
	}

	// Validation must reject non-DNS placeholder hosts and overlap with AllowHosts.
	badDNS := *gh
	badDNS.AllowPlaceholderFor = []string{"*.example.com"}
	if err := validateSecretBindings([]msbSecretBinding{badDNS}); err == nil {
		t.Fatal("wildcard AllowPlaceholderFor must be rejected")
	}
	overlap := *gh
	overlap.AllowPlaceholderFor = []string{"github.com"}
	if err := validateSecretBindings([]msbSecretBinding{overlap}); err == nil {
		t.Fatal("overlapping AllowHosts and AllowPlaceholderFor must be rejected")
	}
}

func TestExplicitCredentialStoreBypassesRecordedFilePin(t *testing.T) {
	stateDir := t.TempDir()
	if err := RecordCredentialStore(stateDir, CredentialOpenAICompatible, "file"); err != nil {
		t.Fatalf("RecordCredentialStore: %v", err)
	}

	prevDir, prevReaders := credentialStateDirFn, credentialStoreReadersFn
	credentialStateDirFn = func() string { return stateDir }
	nativeValue := "native-key"
	var nativeErr error
	credentialStoreReadersFn = func() credentialStoreReaders {
		return credentialStoreReaders{
			native: func(context.Context, CredentialKind) (string, error) {
				if nativeErr != nil {
					return "", nativeErr
				}
				return nativeValue, nil
			},
			file: func(context.Context, CredentialKind) (string, error) {
				return "file-key", nil
			},
		}
	}
	t.Cleanup(func() {
		credentialStateDirFn, credentialStoreReadersFn = prevDir, prevReaders
	})

	ctx := context.Background()
	// Default (empty store scope) honors the recorded file pin.
	v, store, err := readStoredWith(ctx, CredentialOpenAICompatible, "")
	if err != nil || v != "file-key" || store != "file" {
		t.Fatalf("readStoredWith(default) = (%q, %q, %v), want (file-key, file, nil)", v, store, err)
	}

	// Explicit native store IDs bypass the recorded file pin and read native only.
	for _, storeID := range []string{"native", "secret-service", "keychain", "credential-manager", "wincred"} {
		v, store, err = readStoredWith(ctx, CredentialOpenAICompatible, storeID)
		if err != nil || v != "native-key" || store != "native" {
			t.Fatalf("readStoredWith(%q) = (%q, %q, %v), want (native-key, native, nil)", storeID, v, store, err)
		}
	}

	// Explicit native selection must never fall back to the file store when absent.
	nativeErr = ErrCredentialNotFound
	if _, _, err := readStoredWith(ctx, CredentialOpenAICompatible, "secret-service"); !errors.Is(err, ErrCredentialNotFound) {
		t.Fatalf("readStoredWith(secret-service missing) = %v, want ErrCredentialNotFound", err)
	}

	// Explicit file selection ignores native errors.
	nativeErr = errors.New("dbus unavailable")
	v, store, err = readStoredWith(ctx, CredentialOpenAICompatible, "file")
	if err != nil || v != "file-key" || store != "file" {
		t.Fatalf("readStoredWith(file) = (%q, %q, %v), want (file-key, file, nil)", v, store, err)
	}

	// NewSealedGuestHost propagates cfg.CredentialStore and CheckLaunchProviderKey forwards it.
	nativeErr = nil
	cfg := Config{CredentialStore: "native"}
	host := NewSealedGuestHost(cfg, "cb-test", ManagedOverlay{}, nil, true)
	if host.CredentialStore != "native" {
		t.Fatalf("NewSealedGuestHost().CredentialStore = %q, want native", host.CredentialStore)
	}
	var seenFrom string
	err = checkLaunchProviderKeyWith(ctx, cfg, "openai-compatible/gpt-4.1",
		func(_ context.Context, _ CredentialKind, from string) (string, string, error) {
			seenFrom = from
			return "native-key", "native", nil
		},
		func(context.Context, InferenceProvider, string) CredentialProbe { return CredentialProbe{} },
	)
	if err != nil {
		t.Fatalf("checkLaunchProviderKeyWith: %v", err)
	}
	if seenFrom != "native" {
		t.Fatalf("checkLaunchProviderKeyWith forwarded from=%q, want native", seenFrom)
	}
}
