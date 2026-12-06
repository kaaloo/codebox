package codebox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

func TestParseNetworkMode(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw  string
		want NetworkMode
	}{
		{"", NetworkModeStrict},
		{"strict", NetworkModeStrict},
		{"  STRICT ", NetworkModeStrict},
		{"registries", NetworkModeRegistries},
		{"open", NetworkModeOpen},
	}
	for _, tc := range cases {
		got, err := ParseNetworkMode(tc.raw)
		if err != nil {
			t.Fatalf("ParseNetworkMode(%q) error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("ParseNetworkMode(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	if _, err := ParseNetworkMode("public"); err == nil {
		t.Fatal("ParseNetworkMode(\"public\") should fail closed")
	}
}

func TestMSBNetworkConfigStrictIsDefaultDenyAllowlist(t *testing.T) {
	t.Parallel()

	prebakedImage := "ghcr.io/etalab-ia/codebox-guest@sha256:" + strings.Repeat("a", 64)
	dests := msbStrictAllowedDestinations(
		prebakedImage,
		[]InferenceProvider{
			{Kind: ProviderOpenAICompatible, BaseURL: "https://api.openai.com/v1"},
			{Kind: ProviderOpenAICompatible, BaseURL: "https://llm.example.gouv.fr:8443/v1"},
			{Kind: ProviderLocal, LocalPort: 11434},
		},
		[]msbSecretBinding{
			{
				GuestEnv:            "GITHUB_TOKEN",
				AllowHosts:          []string{"github.com", "api.github.com", "*.internal.example.gouv.fr"},
				AllowPlaceholderFor: []string{"uploads.github.com"},
			},
			// Unsafe/broad patterns must be rejected and never open public/private/host groups.
			{
				GuestEnv:   "BAD",
				AllowHosts: []string{"*", "public", "private", "metadata", "169.254.169.254", "127.0.0.1", "10.0.0.1", "*.com"},
			},
		},
		[]string{"data-gouv"},
	)

	cfg := msbNetworkConfigFor(NetworkModeStrict, dests, 11434, nil)
	if cfg.DefaultEgress != msb.PolicyActionDeny {
		t.Fatalf("DefaultEgress = %q, want %q", cfg.DefaultEgress, msb.PolicyActionDeny)
	}
	if cfg.DisableStrict {
		t.Fatal("strict hostname enforcement must remain enabled")
	}

	gotRules := make(map[string]string)
	for _, r := range cfg.Rules {
		switch r.Destination {
		case string(msb.NetworkProfilePublic), string(msb.NetworkProfilePrivate), "*", "loopback", "link-local", "metadata", "169.254.169.254", "127.0.0.1", "10.0.0.1", ".com":
			t.Fatalf("strict policy emitted forbidden broad/non-public rule: %+v", r)
		}
		gotRules[r.Destination] = r.Port
	}

	want := map[string]string{
		"api.openai.com":               "443",
		"llm.example.gouv.fr":          "8443",
		"github.com":                   "443",
		"api.github.com":               "443",
		"uploads.github.com":           "443",
		".internal.example.gouv.fr":    "443",
		"mcp.data.gouv.fr":             "443",
		string(msb.NetworkProfileHost): "11434",
	}
	for host, port := range want {
		if gotRules[host] != port {
			t.Fatalf("strict policy rule[%q] = %q, want %q (all rules: %+v)", host, gotRules[host], port, cfg.Rules)
		}
	}
	// On a prebaked image, package registries and bootstrap hosts must NOT be present in strict mode.
	for _, forbidden := range []string{"registry.npmjs.org", "dl-cdn.alpinelinux.org", "proxy.golang.org", "pypi.org", "objects.githubusercontent.com"} {
		if _, present := gotRules[forbidden]; present {
			t.Fatalf("strict policy on prebaked image unexpectedly allowed %q", forbidden)
		}
	}
}

func TestMSBStrictBootstrapDestinationsUnbakedVsPrebaked(t *testing.T) {
	t.Parallel()

	toSet := func(dests []msbAllowedDestination) map[string]bool {
		out := make(map[string]bool, len(dests))
		for _, d := range dests {
			out[d.Host+":"+d.Port] = true
		}
		return out
	}

	// Default prebaked standard and browser images admit zero bootstrap hosts,
	// even when GitHub binding is approved (gh is prebaked in both images).
	prebakedStdSet := toSet(msbStrictAllowedDestinations(msbImage, nil, []msbSecretBinding{
		{GuestEnv: "GITHUB_TOKEN", AllowHosts: []string{"github.com", "api.github.com"}},
	}, nil))
	for _, want := range []string{"api.openai.com:443", "github.com:443", "api.github.com:443"} {
		if !prebakedStdSet[want] {
			t.Fatalf("prebaked default standard strict allowlist missing %q: %v", want, prebakedStdSet)
		}
	}
	for _, forbidden := range []string{
		"dl-cdn.alpinelinux.org:80",
		"dl-cdn.alpinelinux.org:443",
		"registry.npmjs.org:443",
		"snapshot.debian.org:443",
		"nodejs.org:443",
		"objects.githubusercontent.com:443",
		"release-assets.githubusercontent.com:443",
	} {
		if prebakedStdSet[forbidden] {
			t.Fatalf("prebaked default standard strict allowlist must not include bootstrap host %q", forbidden)
		}
	}

	prebakedBrowserSet := toSet(msbStrictAllowedDestinations(msbBrowserImage, nil, nil, []string{"chrome-devtools"}))
	if !prebakedBrowserSet["api.openai.com:443"] {
		t.Fatalf("prebaked default browser strict allowlist missing default provider: %v", prebakedBrowserSet)
	}
	for _, forbidden := range []string{
		"dl-cdn.alpinelinux.org:80",
		"dl-cdn.alpinelinux.org:443",
		"registry.npmjs.org:443",
		"snapshot.debian.org:443",
		"nodejs.org:443",
		"github.com:443",
		"objects.githubusercontent.com:443",
		"release-assets.githubusercontent.com:443",
	} {
		if prebakedBrowserSet[forbidden] {
			t.Fatalf("prebaked default browser strict allowlist must not include bootstrap host %q", forbidden)
		}
	}

	// Explicit unbaked base-image overrides retain their minimal bootstrap hosts.
	stdSet := toSet(msbStrictAllowedDestinations(msbBaseImage, nil, nil, nil))
	for _, want := range []string{"api.openai.com:443", "dl-cdn.alpinelinux.org:80", "dl-cdn.alpinelinux.org:443", "registry.npmjs.org:443"} {
		if !stdSet[want] {
			t.Fatalf("unbaked standard strict allowlist missing bootstrap host %q: %v", want, stdSet)
		}
	}
	for _, forbidden := range []string{"pypi.org:443", "proxy.golang.org:443", "objects.githubusercontent.com:443"} {
		if stdSet[forbidden] {
			t.Fatalf("unbaked standard strict allowlist unexpectedly allowed %q", forbidden)
		}
	}

	// Approving GitHub on an unbaked standard override also admits gh release asset redirect hosts.
	stdGHSet := toSet(msbStrictAllowedDestinations(msbBaseImage, nil, []msbSecretBinding{
		{GuestEnv: "GITHUB_TOKEN", AllowHosts: []string{"github.com", "api.github.com"}},
	}, nil))
	for _, want := range []string{"github.com:443", "api.github.com:443", "objects.githubusercontent.com:443", "release-assets.githubusercontent.com:443"} {
		if !stdGHSet[want] {
			t.Fatalf("unbaked standard+github strict allowlist missing %q: %v", want, stdGHSet)
		}
	}

	// Unbaked browser base override admits its exact first-boot hosts.
	browserSet := toSet(msbStrictAllowedDestinations(msbBrowserBaseImage, nil, nil, []string{"chrome-devtools"}))
	for _, want := range []string{
		"api.openai.com:443",
		"github.com:443",
		"nodejs.org:443",
		"objects.githubusercontent.com:443",
		"registry.npmjs.org:443",
		"release-assets.githubusercontent.com:443",
		"snapshot.debian.org:443",
	} {
		if !browserSet[want] {
			t.Fatalf("unbaked browser strict allowlist missing %q: %v", want, browserSet)
		}
	}
}

func TestMSBNetworkConfigRegistriesAndOpenModes(t *testing.T) {
	t.Parallel()

	prebakedImage := "ghcr.io/etalab-ia/codebox-guest@sha256:" + strings.Repeat("a", 64)
	dests := msbStrictAllowedDestinations(prebakedImage, nil, nil, nil)
	regCfg := msbNetworkConfigFor(NetworkModeRegistries, dests, 0, nil)
	if regCfg.DefaultEgress != msb.PolicyActionDeny {
		t.Fatalf("registries DefaultEgress = %q, want deny", regCfg.DefaultEgress)
	}
	seen := make(map[string]bool)
	for _, r := range regCfg.Rules {
		if r.Destination == string(msb.NetworkProfilePublic) || r.Destination == "*" {
			t.Fatalf("registries mode must not open broad public profile: %+v", r)
		}
		seen[r.Destination] = true
	}
	for _, expected := range []string{"api.openai.com", "registry.npmjs.org", "proxy.golang.org", "pypi.org", "dl-cdn.alpinelinux.org"} {
		if !seen[expected] {
			t.Fatalf("registries mode missing %q", expected)
		}
	}

	openCfg := msbNetworkConfigFor(NetworkModeOpen, dests, 0, nil)
	if openCfg.DefaultEgress != msb.PolicyActionDeny {
		t.Fatalf("open mode must still deny-by-default non-public destinations (private/metadata), got %q", openCfg.DefaultEgress)
	}
	hasPublic := false
	for _, r := range openCfg.Rules {
		if r.Destination == string(msb.NetworkProfilePublic) && r.Action == msb.PolicyActionAllow {
			hasPublic = true
		}
		if r.Destination == string(msb.NetworkProfilePrivate) || r.Destination == "metadata" {
			t.Fatalf("open mode must never allow private/metadata: %+v", r)
		}
	}
	if !hasPublic {
		t.Fatalf("open mode missing public profile rule: %+v", openCfg.Rules)
	}
}

func TestOpenCodeWebToolsDeniedByDefaultAndAllowedOnlyInOpenMode(t *testing.T) {
	t.Parallel()

	checkPermissions := func(raw string, wantEffect string) {
		t.Helper()
		var doc struct {
			Permissions []struct {
				Action string `json:"action"`
				Effect string `json:"effect"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("unmarshal composed config: %v", err)
		}
		found := map[string]string{}
		for _, p := range doc.Permissions {
			if p.Action == "webfetch" || p.Action == "websearch" {
				found[p.Action] = p.Effect
			}
		}
		for _, action := range []string{"webfetch", "websearch"} {
			if found[action] != wantEffect {
				t.Fatalf("permission %q effect = %q, want %q", action, found[action], wantEffect)
			}
		}
	}

	// Default strict mode denies webfetch & websearch.
	strictContent, err := ComposeConfigContent(ManagedOverlay{})
	if err != nil {
		t.Fatalf("ComposeConfigContent(strict): %v", err)
	}
	checkPermissions(strictContent, "deny")

	// Open mode allows webfetch & websearch.
	openContent, err := ComposeConfigContent(ManagedOverlay{AllowWebTools: true})
	if err != nil {
		t.Fatalf("ComposeConfigContent(open): %v", err)
	}
	checkPermissions(openContent, "allow")
}

func TestLoadConfigNetworkModeAndReconcileDrift(t *testing.T) {
	t.Parallel()

	cfg := LoadConfig(func(k string) (string, bool) {
		if k == "CODEBOX_NETWORK_MODE" {
			return "registries", true
		}
		return "", false
	})
	if cfg.NetworkModeErr != nil || cfg.NetworkMode != NetworkModeRegistries {
		t.Fatalf("got mode=%q err=%v, want registries/nil", cfg.NetworkMode, cfg.NetworkModeErr)
	}

	badCfg := LoadConfig(func(k string) (string, bool) {
		if k == "CODEBOX_NETWORK_MODE" {
			return "invalid", true
		}
		return "", false
	})
	if badCfg.NetworkModeErr == nil {
		t.Fatal("expected NetworkModeErr for invalid CODEBOX_NETWORK_MODE")
	}
	if err := NewMicrosandboxRuntime(badCfg).validateConfig(); err == nil {
		t.Fatal("validateConfig must surface NetworkModeErr")
	}

	applied := &InstanceState{
		SchemaVersion:              instanceStateSchemaVersion,
		Instance:                   "p",
		Isolation:                  string(IsolationFull),
		Image:                      msbImage,
		NetworkMode:                string(NetworkModeStrict),
		NetworkAllowedDestinations: []string{msbAllowHost + ":443"},
	}
	desiredOpen := DesiredState{
		Instance:    "p",
		Isolation:   IsolationFull,
		Image:       msbImage,
		Harness:     DefaultHarness,
		NetworkMode: NetworkModeOpen,
	}
	reasons := creationFixedReasons(applied, desiredOpen)
	if len(reasons) != 1 || !strings.Contains(reasons[0], "strict -> open") {
		t.Fatalf("creationFixedReasons(strict->open) = %v, want mode-change reason", reasons)
	}

	// Adding a new destination requires recreation.
	desiredNewHost := DesiredState{
		Instance:                   "p",
		Isolation:                  IsolationFull,
		Image:                      msbImage,
		Harness:                    DefaultHarness,
		NetworkMode:                NetworkModeStrict,
		NetworkAllowedDestinations: []string{msbAllowHost + ":443", "api.github.com:443"},
	}
	hostReasons := creationFixedReasons(applied, desiredNewHost)
	if len(hostReasons) != 1 || !strings.Contains(hostReasons[0], "nouvelle destination réseau") {
		t.Fatalf("creationFixedReasons(new allowed host) = %v, want added-destination reason", hostReasons)
	}

	// Removing a destination (e.g. revoking a binding) must NOT require recreation.
	appliedWithGitHub := &InstanceState{
		SchemaVersion:              instanceStateSchemaVersion,
		Instance:                   "p",
		Isolation:                  string(IsolationFull),
		Image:                      msbImage,
		NetworkMode:                string(NetworkModeStrict),
		NetworkAllowedDestinations: []string{msbAllowHost + ":443", "api.github.com:443"},
	}
	desiredAfterRevoke := DesiredState{
		Instance:                   "p",
		Isolation:                  IsolationFull,
		Image:                      msbImage,
		Harness:                    DefaultHarness,
		NetworkMode:                NetworkModeStrict,
		NetworkAllowedDestinations: []string{msbAllowHost + ":443"},
	}
	if revokeReasons := creationFixedReasons(appliedWithGitHub, desiredAfterRevoke); len(revokeReasons) != 0 {
		t.Fatalf("revoking a destination must not trigger OpRecreate, got %v", revokeReasons)
	}

	// Unresolved credentials on an unchanged mode must carry over the applied
	// NetworkAllowedDestinations instead of falsely triggering recreation.
	rt := NewMicrosandboxRuntime(Config{Isolation: IsolationFull, NetworkMode: NetworkModeStrict})
	appliedWithGitHub.Instance = rt.InstanceName()
	carried := rt.desiredState(false, nil, appliedWithGitHub)
	if !reflect.DeepEqual(carried.NetworkAllowedDestinations, appliedWithGitHub.NetworkAllowedDestinations) {
		t.Fatalf("unresolved desiredState dropped NetworkAllowedDestinations: got %v, want %v", carried.NetworkAllowedDestinations, appliedWithGitHub.NetworkAllowedDestinations)
	}
}

func TestReconcileRevokingBindingRunsInPlaceAndPreservesCreationAllowlist(t *testing.T) {
	isolateHostState(t)

	client := sealedFakeMSB()
	client.status = "running"
	m := newTestMicrosandbox(t, client)
	m.cfg.NetworkMode = NetworkModeStrict
	m.Probe = func(context.Context, string, string, string) HealthProbe {
		return HealthProbe{Healthy: true}
	}

	initialBindings := append(testBindings(m.cfg.APIKey), resolvedBinding{
		msbSecretBinding: msbSecretBinding{
			GuestEnv:   "API_TOKEN",
			HostEnv:    "CODEBOX_SECRET_API_TOKEN",
			AllowHosts: []string{"api.example.gouv.fr"},
		},
		value: "secret-value",
	})
	applied := m.desiredState(true, initialBindings, nil).toState()
	path := instanceStatePath(DefaultStateDir(), m.InstanceName())
	if err := WriteInstanceState(DefaultFS, path, applied); err != nil {
		t.Fatal(err)
	}

	// Now only the default API key binding remains (API_TOKEN was revoked).
	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatalf("revoking a binding in strict mode must reconcile in place without ErrRecreateNeeded, got: %v", err)
	}
	sawModify := false
	for _, call := range client.calls {
		if strings.HasPrefix(call, "modify ") {
			sawModify = true
		}
		if strings.HasPrefix(call, "remove") {
			t.Fatalf("revoking a binding must not remove the sandbox: %v", client.calls)
		}
	}
	if !sawModify {
		t.Fatalf("expected modify to unregister revoked binding, calls=%v", client.calls)
	}
	for _, b := range client.modifiedBindings {
		if b.GuestEnv == "API_TOKEN" {
			t.Fatalf("modifiedBindings still contains revoked API_TOKEN: %+v", client.modifiedBindings)
		}
	}
	// Creation-time NetworkAllowedDestinations must be preserved on non-create apply.
	persisted, err := ReadInstanceState(DefaultFS, path)
	if err != nil || persisted == nil {
		t.Fatalf("ReadInstanceState: %v (%v)", persisted, err)
	}
	if !reflect.DeepEqual(persisted.NetworkAllowedDestinations, applied.NetworkAllowedDestinations) {
		t.Fatalf("persisted NetworkAllowedDestinations = %v, want creation-time %v", persisted.NetworkAllowedDestinations, applied.NetworkAllowedDestinations)
	}
	_ = os.RemoveAll(filepath.Dir(path))
}

func TestReconcileRefreshesRevokedCredentialsBeforeReturningErrRecreateNeeded(t *testing.T) {
	isolateHostState(t)

	client := sealedFakeMSB()
	client.status = "running"
	m := newTestMicrosandbox(t, client)
	m.cfg.NetworkMode = NetworkModeStrict
	m.Probe = func(context.Context, string, string, string) HealthProbe {
		return HealthProbe{Healthy: true}
	}

	// Existing sandbox was created in open mode with an extra approved secret binding.
	openRT := NewMicrosandboxRuntime(m.cfg)
	openRT.cfg.NetworkMode = NetworkModeOpen
	initialBindings := append(testBindings(m.cfg.APIKey), resolvedBinding{
		msbSecretBinding: msbSecretBinding{
			GuestEnv:   "EXTRA_TOKEN",
			HostEnv:    "CODEBOX_SECRET_EXTRA_TOKEN",
			AllowHosts: []string{"extra.example.gouv.fr"},
		},
		value: "secret-value",
	})
	applied := openRT.desiredState(true, initialBindings, nil).toState()
	path := instanceStatePath(DefaultStateDir(), m.InstanceName())
	if err := WriteInstanceState(DefaultFS, path, applied); err != nil {
		t.Fatal(err)
	}

	// Reconcile now sees BOTH a mode change (open -> strict) AND a revoked binding.
	err := m.Reconcile(context.Background())
	var need *ErrRecreateNeeded
	if !errors.As(err, &need) {
		t.Fatalf("expected ErrRecreateNeeded for open->strict change, got: %v", err)
	}
	sawModify := false
	for _, call := range client.calls {
		if strings.HasPrefix(call, "modify ") {
			sawModify = true
		}
		if strings.HasPrefix(call, "remove") || strings.HasPrefix(call, "stop") {
			t.Fatalf("refused reconcile must not stop or remove the instance: %v", client.calls)
		}
	}
	if !sawModify {
		t.Fatalf("Reconcile must refresh/revoke credentials before returning ErrRecreateNeeded; calls=%v", client.calls)
	}
	for _, b := range client.modifiedBindings {
		if b.GuestEnv == "EXTRA_TOKEN" {
			t.Fatalf("modifiedBindings still contains revoked EXTRA_TOKEN: %+v", client.modifiedBindings)
		}
	}
	persisted, rerr := ReadInstanceState(DefaultFS, path)
	if rerr != nil || persisted == nil {
		t.Fatalf("ReadInstanceState: %v (%v)", persisted, rerr)
	}
	if persisted.CredentialRev == applied.CredentialRev {
		t.Fatalf("persisted CredentialRev was not updated after pre-recreate revocation refresh")
	}
	if persisted.NetworkMode != string(NetworkModeOpen) {
		t.Fatalf("persisted NetworkMode must remain %q until recreate, got %q", NetworkModeOpen, persisted.NetworkMode)
	}
	_ = os.RemoveAll(filepath.Dir(path))
}

func TestMSBRestartRefusesNetworkModeChangeBeforeStop(t *testing.T) {
	isolateHostState(t)

	client := sealedFakeMSB()
	client.status = "running"
	m := newTestMicrosandbox(t, client)
	m.cfg.NetworkMode = NetworkModeStrict

	path := instanceStatePath(DefaultStateDir(), m.InstanceName())
	applied := DesiredState{
		Instance:    m.InstanceName(),
		Isolation:   m.cfg.Isolation,
		Image:       msbImage,
		Harness:     m.cfg.EffectiveHarness(),
		NetworkMode: NetworkModeOpen,
	}.toState()
	if err := WriteInstanceState(DefaultFS, path, applied); err != nil {
		t.Fatal(err)
	}

	err := m.Restart(context.Background())
	var need *ErrRecreateNeeded
	if !errors.As(err, &need) {
		t.Fatalf("Restart must refuse open->strict drift with ErrRecreateNeeded, got: %v", err)
	}
	if !strings.Contains(err.Error(), "open -> strict") {
		t.Fatalf("Restart error must name mode drift (open -> strict): %v", err)
	}
	for _, call := range client.calls {
		if strings.HasPrefix(call, "stop") || strings.HasPrefix(call, "start") || strings.HasPrefix(call, "remove") {
			t.Fatalf("Restart must refuse before Stop/Start: calls=%v", client.calls)
		}
	}
	_ = os.RemoveAll(filepath.Dir(path))
}

func TestMSBRestartMissingSandboxPersistsNetworkPolicyAndBlocksDowngrade(t *testing.T) {
	isolateHostState(t)

	client := sealedFakeMSB()
	client.exists = false
	client.status = ""

	// 1. Creating a missing sandbox via `codebox restart --network open` must
	// persist NetworkMode: "open" in InstanceState.
	openRT := newTestMicrosandbox(t, client)
	openRT.cfg.NetworkMode = NetworkModeOpen
	if err := openRT.Restart(context.Background()); err != nil {
		t.Fatalf("Restart on missing sandbox (--network open): %v", err)
	}
	path := instanceStatePath(DefaultStateDir(), openRT.InstanceName())
	persisted, err := ReadInstanceState(DefaultFS, path)
	if err != nil || persisted == nil {
		t.Fatalf("expected persisted InstanceState after restart-create, got %v (err=%v)", persisted, err)
	}
	if persisted.NetworkMode != string(NetworkModeOpen) {
		t.Fatalf("persisted NetworkMode = %q, want %q", persisted.NetworkMode, NetworkModeOpen)
	}

	// Simulate the newly created sandbox now existing and running.
	client.exists = true
	client.status = "running"
	client.calls = nil

	// 2. A subsequent standard `codebox restart` (default strict) must refuse
	// with ErrRecreateNeeded before stopping.
	strictRT := newTestMicrosandbox(t, client)
	strictRT.cfg.WorkspaceDir = openRT.cfg.WorkspaceDir
	strictRT.cfg.NetworkMode = NetworkModeStrict
	err = strictRT.Restart(context.Background())
	var need *ErrRecreateNeeded
	if !errors.As(err, &need) || !strings.Contains(err.Error(), "open -> strict") {
		t.Fatalf("subsequent strict Restart must refuse open->strict with ErrRecreateNeeded, got: %v", err)
	}
	for _, call := range client.calls {
		if strings.HasPrefix(call, "stop") || strings.HasPrefix(call, "start") {
			t.Fatalf("strict Restart must fail closed before Stop/Start: calls=%v", client.calls)
		}
	}

	// 3. A subsequent standard `codebox start` (Reconcile in default strict)
	// must ALSO refuse with ErrRecreateNeeded and must NOT overwrite the
	// recorded open mode with strict.
	err = strictRT.Reconcile(context.Background())
	if !errors.As(err, &need) || !strings.Contains(err.Error(), "open -> strict") {
		t.Fatalf("subsequent strict Reconcile must refuse open->strict with ErrRecreateNeeded, got: %v", err)
	}
	after, rerr := ReadInstanceState(DefaultFS, path)
	if rerr != nil || after == nil || after.NetworkMode != string(NetworkModeOpen) {
		t.Fatalf("refused Reconcile must keep persisted NetworkMode=%q, got %+v (err=%v)", NetworkModeOpen, after, rerr)
	}
	_ = os.RemoveAll(filepath.Dir(path))
}

func TestMSBNetworkConfigEnablesTLSInterceptionForHostnameAllowlists(t *testing.T) {
	strictWithHost := msbNetworkConfigFor(NetworkModeStrict, []msbAllowedDestination{{Host: "api.openai.com", Port: "443"}}, 0, nil)
	if strictWithHost.TLS == nil {
		t.Fatal("strict mode with hostname destinations must enable TLS interception for Microsandbox strict hostname checks")
	}

	registries := msbNetworkConfigFor(NetworkModeRegistries, nil, 0, nil)
	if registries.TLS == nil {
		t.Fatal("registries mode must enable TLS interception for curated HTTPS registry allowlist rules")
	}

	strictEmpty := msbNetworkConfigFor(NetworkModeStrict, nil, 0, nil)
	if strictEmpty.TLS != nil {
		t.Fatalf("strict mode with zero hostname destinations should not enable unnecessary TLS interception: %+v", strictEmpty.TLS)
	}

	open := msbNetworkConfigFor(NetworkModeOpen, nil, 0, nil)
	if open.TLS != nil {
		t.Fatalf("open mode uses public profile and should not force TLS interception: %+v", open.TLS)
	}
}

func TestNetworkPolicyDetectsAdditionToExplicitlyEmptyAllowlist(t *testing.T) {
	isolateHostState(t)

	// 1. Legacy unrecorded state (NetworkMode == "") stays conservative so
	// upgrading older state files does not falsely trigger destination drift.
	legacyApplied := &InstanceState{NetworkMode: "", NetworkAllowedDestinations: nil}
	withMCPDesired := DesiredState{
		NetworkMode:                NetworkModeStrict,
		NetworkAllowedDestinations: []string{"mcp.data.gouv.fr:443"},
	}
	if reasons := networkPolicyCreationFixedReasons(legacyApplied, withMCPDesired); len(reasons) != 0 {
		t.Fatalf("legacy state without recorded NetworkMode must not trigger destination-added recreate, got %v", reasons)
	}

	// 2. Recorded strict sandbox using a prebaked image + local model server
	// has a valid empty NetworkAllowedDestinations list. Enabling a remote MCP
	// afterwards must require recreation on both Reconcile and Restart.
	prebaked := "ghcr.io/etalab-ia/codebox-guest@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	localOnly := []InferenceProvider{{
		Kind:      ProviderLocal,
		Name:      "Ollama",
		BaseURL:   "http://localhost:11434/v1",
		Host:      LocalModelHost,
		LocalPort: 11434,
		NoKey:     true,
	}}
	client := sealedFakeMSB()
	client.status = "running"
	m := newTestMicrosandbox(t, client)
	m.cfg.GuestImage = prebaked
	m.cfg.Providers = localOnly
	m.cfg.APIKey = ""
	m.cfg.NetworkMode = NetworkModeStrict
	m.Probe = func(context.Context, string, string, string) HealthProbe {
		return HealthProbe{Healthy: true}
	}

	initialState := m.desiredState(true, nil, nil).toState()
	if initialState.NetworkMode != string(NetworkModeStrict) || len(initialState.NetworkAllowedDestinations) != 0 {
		t.Fatalf("prebaked local-only strict state = mode %q dests %v, want strict + empty", initialState.NetworkMode, initialState.NetworkAllowedDestinations)
	}
	path := instanceStatePath(DefaultStateDir(), m.InstanceName())
	if err := WriteInstanceState(DefaultFS, path, initialState); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(path)) }()

	// User enables the remote data-gouv MCP connector.
	m.OpenCodeOverlay.MCPConnectors = []string{"data-gouv"}

	var need *ErrRecreateNeeded
	if err := m.Reconcile(context.Background()); !errors.As(err, &need) {
		t.Fatalf("Reconcile must require recreate when adding MCP destination to empty strict allowlist, got: %v", err)
	}
	client.calls = nil
	if err := m.Restart(context.Background()); !errors.As(err, &need) {
		t.Fatalf("Restart must require recreate when adding MCP destination to empty strict allowlist, got: %v", err)
	}
	for _, call := range client.calls {
		if strings.HasPrefix(call, "stop") || strings.HasPrefix(call, "start") {
			t.Fatalf("Restart must refuse before Stop/Start: calls=%v", client.calls)
		}
	}
}

func TestReconcileRemovesRevokedGuestReadableSecretBeforeNetworkRecreateError(t *testing.T) {
	isolateHostState(t)

	m, client := newGuestFSRuntime(t, nil)
	client.fakeMSBClient.exists = true
	client.fakeMSBClient.status = "running"
	m.cfg.Isolation = IsolationFull
	m.cfg.NetworkMode = NetworkModeOpen
	m.Probe = func(context.Context, string, string, string) HealthProbe { return HealthProbe{Healthy: true} }

	store := newProjectSecretFakeStore()
	s := projectSecretFixture(t, m.cfg.WorkspaceDir, m.StateDir, store)
	m.ProjectSecrets = s
	importProjectSecrets(t, s, "development", ".env", map[string]string{"DB_PASSWORD": "local-secret"})
	if err := SetProjectSecretActiveProfile(DefaultFS, m.StateDir, s.Namespace(), "development"); err != nil {
		t.Fatal(err)
	}
	if err := ApproveProjectSecretBinding(DefaultFS, m.StateDir, s.Namespace(), ProjectSecretBinding{
		Profile: "development", Component: ".env", Name: "DB_PASSWORD", Delivery: ProjectSecretDeliveryGuest,
	}); err != nil {
		t.Fatal(err)
	}

	// Deliver the guest-readable secret while the sandbox is in open mode.
	bindings, err := m.resolveBindings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.syncProjectSecretDelivery(context.Background(), bindings); err != nil {
		t.Fatal(err)
	}
	guestPath := msbGuestWorkspace + "/.env"
	if _, ok := client.files[guestPath]; !ok {
		t.Fatalf("expected guest-readable secret file at %s before revocation", guestPath)
	}

	// Record open-mode state with the same proxy CredentialRev (guest-readable
	// deliveries do not enter proxy bindings).
	statePath := instanceStatePath(DefaultStateDir(), m.InstanceName())
	if err := WriteInstanceState(DefaultFS, statePath, m.desiredState(true, bindings, nil).toState()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(statePath)) }()

	// Revoke the guest-readable secret and invoke standard strict Reconcile.
	if _, err := RevokeProjectSecretBinding(DefaultFS, m.StateDir, s.Namespace(), "development", ".env", "DB_PASSWORD"); err != nil {
		t.Fatal(err)
	}
	m.cfg.NetworkMode = NetworkModeStrict
	client.calls = nil

	err = m.Reconcile(context.Background())
	var need *ErrRecreateNeeded
	if !errors.As(err, &need) {
		t.Fatalf("expected ErrRecreateNeeded for open->strict drift, got: %v", err)
	}
	if _, still := client.files[guestPath]; still {
		t.Fatalf("Reconcile must remove revoked guest-readable secret file before returning ErrRecreateNeeded; files=%v", client.files)
	}
	inv, err := ReadProjectSecretApplied(DefaultFS, m.StateDir, s.Namespace())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Files) != 0 {
		t.Fatalf("applied guest secret file inventory must be empty after revocation, got %v", inv.Files)
	}
	for _, call := range client.calls {
		if strings.HasPrefix(call, "stop") || strings.HasPrefix(call, "remove") {
			t.Fatalf("refused Reconcile must not stop or remove the instance: calls=%v", client.calls)
		}
	}
}

func TestMSBRestartAppliesProxyAndGuestReadableRevocationsBeforeNetworkRecreateError(t *testing.T) {
	isolateHostState(t)

	m, client := newGuestFSRuntime(t, nil)
	client.fakeMSBClient.exists = true
	client.fakeMSBClient.status = "running"
	m.cfg.Isolation = IsolationFull
	m.cfg.NetworkMode = NetworkModeOpen
	m.Probe = func(context.Context, string, string, string) HealthProbe { return HealthProbe{Healthy: true} }

	store := newProjectSecretFakeStore()
	s := projectSecretFixture(t, m.cfg.WorkspaceDir, m.StateDir, store)
	m.ProjectSecrets = s
	importProjectSecrets(t, s, "development", ".env", map[string]string{"DB_PASSWORD": "local-secret"})
	if err := SetProjectSecretActiveProfile(DefaultFS, m.StateDir, s.Namespace(), "development"); err != nil {
		t.Fatal(err)
	}
	if err := ApproveProjectSecretBinding(DefaultFS, m.StateDir, s.Namespace(), ProjectSecretBinding{
		Profile: "development", Component: ".env", Name: "DB_PASSWORD", Delivery: ProjectSecretDeliveryGuest,
	}); err != nil {
		t.Fatal(err)
	}

	bindings, err := m.resolveBindings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.syncProjectSecretDelivery(context.Background(), bindings); err != nil {
		t.Fatal(err)
	}
	guestPath := msbGuestWorkspace + "/.env"
	if _, ok := client.files[guestPath]; !ok {
		t.Fatalf("expected guest-readable secret file at %s before revocation", guestPath)
	}

	// Record open-mode state with an extra proxy binding that will also be revoked.
	initialBindings := append(append([]resolvedBinding(nil), bindings...), resolvedBinding{
		msbSecretBinding: msbSecretBinding{
			GuestEnv:   "EXTRA_TOKEN",
			HostEnv:    "CODEBOX_SECRET_EXTRA_TOKEN",
			AllowHosts: []string{"extra.example.gouv.fr"},
		},
		value: "secret-value",
	})
	applied := m.desiredState(true, initialBindings, nil).toState()
	statePath := instanceStatePath(DefaultStateDir(), m.InstanceName())
	if err := WriteInstanceState(DefaultFS, statePath, applied); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(statePath)) }()

	// Revoke guest-readable secret; EXTRA_TOKEN is no longer in resolved bindings.
	if _, err := RevokeProjectSecretBinding(DefaultFS, m.StateDir, s.Namespace(), "development", ".env", "DB_PASSWORD"); err != nil {
		t.Fatal(err)
	}
	m.cfg.NetworkMode = NetworkModeStrict
	client.calls = nil

	err = m.Restart(context.Background())
	var need *ErrRecreateNeeded
	if !errors.As(err, &need) {
		t.Fatalf("Restart must refuse open->strict drift with ErrRecreateNeeded, got: %v", err)
	}
	sawModify := false
	for _, call := range client.calls {
		if strings.HasPrefix(call, "modify ") {
			sawModify = true
		}
		if strings.HasPrefix(call, "stop") || strings.HasPrefix(call, "start") || strings.HasPrefix(call, "remove") {
			t.Fatalf("refused Restart must not stop, start, or remove the sandbox: calls=%v", client.calls)
		}
	}
	if !sawModify {
		t.Fatalf("Restart must refresh proxy credentials before returning ErrRecreateNeeded; calls=%v", client.calls)
	}
	for _, b := range client.modifiedBindings {
		if b.GuestEnv == "EXTRA_TOKEN" {
			t.Fatalf("modifiedBindings still contains revoked EXTRA_TOKEN: %+v", client.modifiedBindings)
		}
	}
	if _, still := client.files[guestPath]; still {
		t.Fatalf("Restart must remove revoked guest-readable secret file before returning ErrRecreateNeeded; files=%v", client.files)
	}
	persisted, rerr := ReadInstanceState(DefaultFS, statePath)
	if rerr != nil || persisted == nil {
		t.Fatalf("ReadInstanceState: %v (%v)", persisted, rerr)
	}
	if persisted.CredentialRev == applied.CredentialRev {
		t.Fatal("persisted CredentialRev was not updated after Restart pre-recreate revocation")
	}
	if persisted.NetworkMode != string(NetworkModeOpen) {
		t.Fatalf("persisted NetworkMode must remain %q until recreate, got %q", NetworkModeOpen, persisted.NetworkMode)
	}
}
