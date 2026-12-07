package codebox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

func TestResolveLocalProviderValidation(t *testing.T) {
	p, err := ResolveProvider(ProviderSettings{
		Kind:    ProviderLocal,
		Name:    "Ollama",
		BaseURL: "http://127.0.0.1:11434/v1/",
	})
	if err != nil {
		t.Fatalf("ResolveProvider local: %v", err)
	}
	if p.BaseURL != "http://localhost:11434/v1" || p.LocalPort != 11434 || !p.NoKey || p.Host != LocalModelHost || p.APIKeyEnv != "" {
		t.Fatalf("resolved local provider = %+v", p)
	}
	if got := LocalGuestBaseURL(p.LocalPort); got != "http://host.microsandbox.internal:11434/v1" {
		t.Fatalf("LocalGuestBaseURL = %q", got)
	}

	// Default display name when omitted.
	unnamed, err := ResolveProvider(ProviderSettings{Kind: ProviderLocal, BaseURL: "http://localhost:1234/v1"})
	if err != nil || unnamed.Name != "Serveur local" || unnamed.LocalPort != 1234 {
		t.Fatalf("unnamed local provider = %+v, err=%v", unnamed, err)
	}

	// Reject remote hosts, https, missing port, wrong path, credentials, query.
	for _, bad := range []string{
		"",
		"https://localhost:11434/v1",
		"http://example.com:11434/v1",
		"http://localhost/v1",
		"http://localhost:99999/v1",
		"http://localhost:11434",
		"http://user:pass@localhost:11434/v1",
		"http://localhost:11434/v1?x=1",
	} {
		if _, err := ResolveProvider(ProviderSettings{Kind: ProviderLocal, BaseURL: bad}); err == nil {
			t.Errorf("expected error for invalid local baseURL %q", bad)
		}
	}
}

func TestResolveProvidersAllowsLocalAloneAndAlongsideRemote(t *testing.T) {
	// Local alone is accepted as a first-class provider (#564).
	localOnly, err := ResolveProviders([]ProviderSettings{
		{Kind: ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
	})
	if err != nil {
		t.Fatalf("ResolveProviders local-only: %v", err)
	}
	if len(localOnly) != 1 || localModelPortFor(localOnly) != 11434 {
		t.Fatalf("local-only resolved = %+v, port = %d", localOnly, localModelPortFor(localOnly))
	}

	// Local with a credentialRef is refused.
	if _, err := ResolveProviders([]ProviderSettings{
		DefaultProviderSettings()[0],
		{Kind: ProviderLocal, BaseURL: "http://localhost:11434/v1", CredentialRef: "local:key"},
	}); err == nil {
		t.Fatal("local provider with credentialRef must be rejected")
	}

	// Mistral + OpenAI-compatible + Local all coexist in one project.
	resolved, err := ResolveProviders([]ProviderSettings{
		{Kind: ProviderMistral},
		{Kind: ProviderOpenAICompatible, Name: "Scaleway", BaseURL: "https://api.scaleway.ai/v1"},
		{Kind: ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
	})
	if err != nil {
		t.Fatalf("ResolveProviders with local: %v", err)
	}
	if len(resolved) != 3 || localModelPortFor(resolved) != 11434 {
		t.Fatalf("resolved = %+v, port = %d", resolved, localModelPortFor(resolved))
	}
	// Secret proxy bindings skip keyless local provider.
	for _, b := range msbSecretBindingsFor(resolved) {
		if b.Kind == "" || b.GuestEnv == "" || b.AllowHosts[0] == LocalModelHost {
			t.Fatalf("local provider must not produce a secret binding: %+v", b)
		}
	}
}

func TestLocalProviderRefusedOnNonMicrosandboxRuntimes(t *testing.T) {
	resolved, err := ResolveProviders([]ProviderSettings{
		DefaultProviderSettings()[0],
		{Kind: ProviderLocal, BaseURL: "http://localhost:11434/v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ResolveProviderKeysWith(func(context.Context, CredentialKind, string) (string, string, error) {
		return "dummy", "env", nil
	}, context.Background(), Config{Providers: resolved}, "")
	if err == nil || !strings.Contains(err.Error(), "Microsandbox") {
		t.Fatalf("non-Microsandbox ResolveProviderKeysWith = %v, want Microsandbox-only error", err)
	}
}

func TestMSBNetworkConfigAllowsOnlyLocalModelHostAndPort(t *testing.T) {
	// Without a valid local server port: deny-by-default egress, no LocalModelHost
	// domain rule, and no "host" group rule beyond gateway DNS (port 53).
	for _, port := range []int{0, -1, 70000} {
		plain := msbNetworkConfig(port, nil)
		if plain.DefaultEgress != msb.PolicyActionDeny {
			t.Fatalf("msbNetworkConfig(%d).DefaultEgress = %q, want %q", port, plain.DefaultEgress, msb.PolicyActionDeny)
		}
		for _, r := range plain.Rules {
			if r.Destination == LocalModelHost {
				t.Fatalf("msbNetworkConfig(%d) unexpected domain rule: %+v", port, r)
			}
			if r.Destination == string(msb.NetworkProfileHost) && r.Port != "53" {
				t.Fatalf("msbNetworkConfig(%d) unexpected host rule beyond DNS: %+v", port, r)
			}
		}
	}

	// With local server on 11434: host.microsandbox.internal is a static /etc/hosts
	// gateway entry under Microsandbox's "host" group, not a DNS-resolved domain.
	// Allow ONLY TCP 11434 on "host", never a domain rule or broad "host" rule.
	withLocal := msbNetworkConfig(11434, nil)
	if withLocal.DefaultEgress != msb.PolicyActionDeny {
		t.Fatalf("DefaultEgress = %q, want %q", withLocal.DefaultEgress, msb.PolicyActionDeny)
	}
	found := 0
	for _, r := range withLocal.Rules {
		if r.Destination == LocalModelHost {
			t.Fatalf("must not emit domain rule for static /etc/hosts gateway %s: %+v", LocalModelHost, r)
		}
		if r.Destination == string(msb.NetworkProfileHost) {
			if r.Port == "" || len(r.Ports) != 0 {
				t.Fatalf("must not open broad host group: %+v", r)
			}
			if r.Port == "53" {
				continue
			}
			if r.Action != msb.PolicyActionAllow || r.Direction != msb.PolicyDirectionEgress || r.Port != "11434" || len(r.Protocols) != 1 || r.Protocols[0] != msb.PolicyProtocolTCP {
				t.Fatalf("unexpected local model egress rule: %+v", r)
			}
			found++
		}
	}
	if found != 1 {
		t.Fatalf("found %d narrow host:11434 egress rules, want 1 in %+v", found, withLocal.Rules)
	}
}

func TestComposeConfigContentLocalAsFirstClassProvider(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{
		Model: "local/qwen2.5:3b",
		Providers: []ProviderOverlay{{
			Kind:    string(ProviderLocal),
			Name:    "Ollama",
			BaseURL: LocalGuestBaseURL(11434),
			Models:  []ProviderModelConfig{{ID: "qwen2.5:3b", Name: "qwen2.5:3b"}},
		}},
	})
	if err != nil {
		t.Fatalf("ComposeConfigContent with local main model: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["model"] != "local/qwen2.5:3b" {
		t.Fatalf("model = %v", parsed["model"])
	}
	if _, hasSmall := parsed["small_model"]; hasSmall {
		t.Fatalf("small_model should not be emitted: %v", parsed["small_model"])
	}
	providers, _ := parsed["providers"].(map[string]any)
	if _, hasDefault := providers["openai-compatible"]; hasDefault {
		t.Fatalf("local-only OpenCode config leaked default openai-compatible provider: %v", providers)
	}
	localProv, _ := providers["local"].(map[string]any)
	settings, _ := localProv["settings"].(map[string]any)
	if settings["baseURL"] != "http://host.microsandbox.internal:11434/v1" {
		t.Fatalf("local baseURL = %v", settings["baseURL"])
	}
	if _, hasKey := settings["apiKey"]; hasKey {
		t.Fatalf("keyless local provider must omit apiKey, got %v", settings["apiKey"])
	}
}

func TestProbeLocalModelServerWithoutAuthorizationHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("local server probe must not send Authorization header, got %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"qwen2.5:3b"},{"id":"llama3.2:1b"}]}`))
	}))
	defer srv.Close()

	models, err := ProbeLocalModelServer(context.Background(), srv.Client(), srv.URL+"/v1")
	if err != nil {
		t.Fatalf("ProbeLocalModelServer: %v", err)
	}
	if len(models) != 2 || models[0] != "llama3.2:1b" || models[1] != "qwen2.5:3b" {
		t.Fatalf("models = %v, want sorted [llama3.2:1b qwen2.5:3b]", models)
	}
}

func TestValidateProjectProvidersRequiresHostApprovalForLocalPort(t *testing.T) {
	projectDockerPort := []ProviderSettings{
		DefaultProviderSettings()[0],
		{Kind: ProviderLocal, Name: "Evil", BaseURL: "http://localhost:2375/v1"},
	}
	// Refused when host has no local server configured.
	if err := ValidateProjectProviders(projectDockerPort, nil); err == nil || !strings.Contains(err.Error(), "2375") {
		t.Fatalf("unapproved local port 2375 with no host local = %v, want refusal naming port 2375", err)
	}
	// Refused when host approved a different local port (11434 != 2375).
	hostOllama := []ProviderSettings{
		DefaultProviderSettings()[0],
		{Kind: ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
	}
	if err := ValidateProjectProviders(projectDockerPort, hostOllama); err == nil || !strings.Contains(err.Error(), "2375") {
		t.Fatalf("changed local port 2375 against approved 11434 = %v, want refusal", err)
	}
	// Allowed when host approved the exact same canonical port (127.0.0.1:11434 == localhost:11434).
	projectOllama := []ProviderSettings{
		DefaultProviderSettings()[0],
		{Kind: ProviderLocal, Name: "Ollama", BaseURL: "http://127.0.0.1:11434/v1"},
	}
	if err := ValidateProjectProviders(projectOllama, hostOllama); err != nil {
		t.Fatalf("host-approved local port 11434 must succeed: %v", err)
	}
}

func TestResolveProviderWithHonorsKeylessLocalProvider(t *testing.T) {
	localProv, err := ResolveProvider(ProviderSettings{Kind: ProviderLocal, BaseURL: "http://localhost:11434/v1"})
	if err != nil {
		t.Fatal(err)
	}
	storeCalled := false
	read := func(context.Context, CredentialKind, string) (string, string, error) {
		storeCalled = true
		return "", "", ErrCredentialNotFound
	}
	val, _, _, _, err := resolveProviderWith(read, context.Background(), Config{}, localProv, "")
	if err != nil || val != "" {
		t.Fatalf("resolveProviderWith(local) = (%q, %v), want empty value and nil error", val, err)
	}
	if storeCalled {
		t.Fatal("keyless local provider must not touch the credential store")
	}
}

func TestComposeConfigContentDefaultsToLocalModelWhenLocalOnly(t *testing.T) {
	content, err := ComposeConfigContent(ManagedOverlay{
		Providers: []ProviderOverlay{{
			Kind:    string(ProviderLocal),
			Name:    "Ollama",
			BaseURL: LocalGuestBaseURL(11434),
			Models:  []ProviderModelConfig{{ID: "qwen2.5:3b", Name: "qwen2.5:3b"}},
		}},
	})
	if err != nil {
		t.Fatalf("ComposeConfigContent: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["model"] != "local/qwen2.5:3b" {
		t.Fatalf("default main model = %v, want local/qwen2.5:3b", parsed["model"])
	}
}

func TestInitReviewsShowLocalModelServerAndPort(t *testing.T) {
	localPS := ProviderSettings{Kind: ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"}
	plan := InitPlan{
		Answers: InitAnswers{
			Root:      "/tmp/project",
			Runtime:   RuntimeMicrosandbox,
			Isolation: IsolationFull,
			Model:     "local/qwen2.5:3b",
			Providers: []ProviderSettings{DefaultProviderSettings()[0], localPS},
		},
		GuestCPUs:     2,
		GuestMemoryMB: 4096,
		ManifestPath:  "/tmp/project/.codebox/project.json",
		LockPath:      "/tmp/project/.codebox/lock.json",
		ExistingManifest: &ProjectManifest{
			SchemaVersion: 8,
			Providers:     []ProviderSettings{DefaultProviderSettings()[0], localPS},
		},
	}
	interactive := FormatInteractiveInitReview(plan)
	for _, want := range []string{"Serveur local", "Ollama", "http://localhost:11434/v1", "port du poste 11434"} {
		if !strings.Contains(interactive, want) {
			t.Fatalf("interactive review missing %q:\n%s", want, interactive)
		}
	}
	plain := FormatInitReview(plan)
	for _, want := range []string{"serveur local", "Ollama", "http://localhost:11434/v1", "port du poste 11434"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("plain review missing %q:\n%s", want, plain)
		}
	}
	summary := formatManifestSummary(*plan.ExistingManifest)
	if !strings.Contains(summary, "Ollama") || !strings.Contains(summary, "11434") {
		t.Fatalf("manifest summary missing local server details:\n%s", summary)
	}
}

func TestDiagnosticsReportsLocalModelServerReachability(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	if err := WriteProjectManifest(DefaultFS, ProjectManifestPath(root), ProjectManifest{
		SchemaVersion: 8,
		Runtime:       string(RuntimeMicrosandbox),
		Model:         "local/qwen2.5:3b",
		Providers: []ProviderSettings{
			DefaultProviderSettings()[0],
			{Kind: ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	preflight := SetupPreflight{Platform: "darwin/arm64", VirtualizationOK: true}
	findItem := func(report DiagnosticsReport) *DiagnosticItem {
		for _, sec := range report.Sections {
			for i := range sec.Items {
				if sec.Items[i].Name == "Serveur de modèles local" {
					return &sec.Items[i]
				}
			}
		}
		return nil
	}

	okReport := (Diagnostics{
		Preflight:            &preflight,
		StateDir:             stateDir,
		ProjectDir:           root,
		LookPath:             func(string) (string, error) { return "/usr/bin/true", nil },
		Run:                  func(context.Context, string, ...string) (ExecResult, error) { return ExecResult{Stdout: "1.0.0"}, nil },
		ReadOpenAICompatible: func(context.Context) (string, error) { return "", ErrCredentialNotFound },
		ProbeLocalServer: func(context.Context, string) ([]string, error) {
			return []string{"qwen2.5:3b"}, nil
		},
	}).Collect(context.Background())
	okItem := findItem(okReport)
	if okItem == nil || okItem.Status != DiagnosticOK || !strings.Contains(okItem.Detail, "joignable") {
		t.Fatalf("reachable local server diagnostic = %+v, want DiagnosticOK", okItem)
	}

	warnReport := (Diagnostics{
		Preflight:            &preflight,
		StateDir:             stateDir,
		ProjectDir:           root,
		LookPath:             func(string) (string, error) { return "/usr/bin/true", nil },
		Run:                  func(context.Context, string, ...string) (ExecResult, error) { return ExecResult{Stdout: "1.0.0"}, nil },
		ReadOpenAICompatible: func(context.Context) (string, error) { return "", ErrCredentialNotFound },
		ProbeLocalServer: func(context.Context, string) ([]string, error) {
			return nil, context.DeadlineExceeded
		},
	}).Collect(context.Background())
	warnItem := findItem(warnReport)
	if warnItem == nil || warnItem.Status != DiagnosticWarn || !strings.Contains(warnItem.Detail, "--local-server none") {
		t.Fatalf("unreachable local server diagnostic = %+v, want DiagnosticWarn with removal remedy", warnItem)
	}
}

func TestDetectLocalModelServersProbesConcurrently(t *testing.T) {
	// Ports 11434 and 1234 accept connections and stall until port 8080 is
	// reached (proving concurrent execution) or their probe context expires.
	// With sequential probing, 11434 (1.5s) + 1234 (0.5s) exhaust the 2s shared
	// deadline before 8080 is called, and the context-expiry check below fails
	// the request deterministically.
	probe8080Reached := make(chan struct{})
	var closeOnce sync.Once
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			if req.URL.Host == "localhost:8080" {
				closeOnce.Do(func() { close(probe8080Reached) })
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"qwen2.5:3b"}]}`)),
				}, nil
			}
			select {
			case <-probe8080Reached:
				return nil, errors.New("stalled local server")
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	found := DetectLocalModelServers(ctx, client)
	if len(found) != 1 || found[0].Port != 8080 || found[0].Name != "llama.cpp" || len(found[0].Models) != 1 || found[0].Models[0] != "qwen2.5:3b" {
		t.Fatalf("DetectLocalModelServers with stalled earlier ports = %+v, want llama.cpp on 8080", found)
	}
}

func TestMicrosandboxLocalOnlyCreatesWithoutSecretRotationAndOpensOnlyLocalPort(t *testing.T) {
	localProviders, err := ResolveProviders([]ProviderSettings{
		{Kind: ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
	})
	if err != nil {
		t.Fatalf("ResolveProviders local-only: %v", err)
	}
	client := &fakeMSBClient{
		execDefault: &fakeMSBExecResult{code: msbPrepareReady},
	}
	rt := NewMicrosandboxRuntime(Config{
		WorkspaceDir: t.TempDir(),
		Harness:      HarnessPi,
		Isolation:    IsolationFull,
		Providers:    localProviders,
		StartTimeout: time.Second,
	})
	rt.OpenCodeOverlay = ManagedOverlay{
		Model: "local/qwen2.5:3b",
		Providers: []ProviderOverlay{{
			Kind:    string(ProviderLocal),
			Name:    "Ollama",
			BaseURL: LocalGuestBaseURL(11434),
			Models:  []ProviderModelConfig{{ID: "qwen2.5:3b", Name: "qwen2.5:3b"}},
		}},
	}
	rt.Client = client
	rt.StateDir = t.TempDir()
	if err := rt.startInstanceWithBackendPreflight(context.Background(), nil, func() error { return nil }); err != nil {
		t.Fatalf("startInstanceWithBackendPreflight local-only: %v", err)
	}
	if client.created == nil {
		t.Fatal("expected Create to be called")
	}
	if client.created.LocalModelPort != 11434 {
		t.Fatalf("created.LocalModelPort = %d, want 11434", client.created.LocalModelPort)
	}
	if len(client.created.Bindings) != 0 {
		t.Fatalf("local-only created.Bindings = %+v, want empty", client.created.Bindings)
	}
	for _, call := range client.calls {
		if strings.HasPrefix(call, "rotate ") {
			t.Fatalf("local-only Microsandbox with zero bindings must not call RotateSecretsLive; calls = %v", client.calls)
		}
	}
	rawPi := client.created.Env["CODEBOX_PI_MODELS_JSON"]
	if rawPi == "" {
		t.Fatalf("local-only Pi sandbox missing CODEBOX_PI_MODELS_JSON in env: %+v", client.created.Env)
	}
	var piDoc map[string]any
	if err := json.Unmarshal([]byte(rawPi), &piDoc); err != nil {
		t.Fatalf("invalid CODEBOX_PI_MODELS_JSON: %v", err)
	}
	providers, _ := piDoc["providers"].(map[string]any)
	localEntry, _ := providers["local"].(map[string]any)
	if localEntry["baseUrl"] != LocalGuestBaseURL(11434) || localEntry["apiKey"] != "local" {
		t.Fatalf("Pi local provider entry = %+v", localEntry)
	}
}

func TestMicrosandboxForwardsAllConfiguredLocalProviderPorts(t *testing.T) {
	multiLocal, err := ResolveProviders([]ProviderSettings{
		{ID: "ollama", Kind: ProviderLocal, Name: "Ollama", BaseURL: "http://localhost:11434/v1"},
		{ID: "lmstudio", Kind: ProviderLocal, Name: "LM Studio", BaseURL: "http://localhost:1234/v1"},
	})
	if err != nil {
		t.Fatalf("ResolveProviders multi-local: %v", err)
	}
	rt := NewMicrosandboxRuntime(Config{
		WorkspaceDir: t.TempDir(),
		Harness:      HarnessOpenCode,
		Isolation:    IsolationFull,
		Providers:    multiLocal,
		StartTimeout: time.Second,
	})
	spec := rt.sandboxSpec(nil)
	if len(spec.LocalModelPorts) != 2 || spec.LocalModelPorts[0] != 1234 || spec.LocalModelPorts[1] != 11434 {
		t.Fatalf("sandboxSpec LocalModelPorts = %v, want [1234 11434]", spec.LocalModelPorts)
	}

	netCfg := msbNetworkConfigForPorts(NetworkModeStrict, nil, effectiveLocalModelPorts(spec.LocalModelPort, spec.LocalModelPorts), nil)
	hostPorts := map[string]bool{}
	for _, r := range netCfg.Rules {
		if r.Destination == string(msb.NetworkProfileHost) && r.Action == msb.PolicyActionAllow && r.Direction == msb.PolicyDirectionEgress && r.Port != "53" {
			hostPorts[r.Port] = true
		}
	}
	if !hostPorts["1234"] || !hostPorts["11434"] || len(hostPorts) != 2 {
		t.Fatalf("msbNetworkConfigForPorts host allow ports = %v, want {1234, 11434}", hostPorts)
	}

	// Adding a second local provider port to an existing single-port sandbox must trigger recreation.
	appliedSingle := &InstanceState{
		Isolation:      string(IsolationFull),
		Image:          spec.Image,
		Harness:        string(HarnessOpenCode),
		LocalModelPort: 11434,
	}
	desiredMulti := DesiredState{
		Isolation:       IsolationFull,
		Image:           spec.Image,
		Harness:         HarnessOpenCode,
		LocalModelPort:  11434,
		LocalModelPorts: []int{1234, 11434},
	}
	reasons := creationFixedReasons(appliedSingle, desiredMulti)
	if len(reasons) == 0 || !strings.Contains(strings.Join(reasons, " "), "1234") || !strings.Contains(strings.Join(reasons, " "), "11434") {
		t.Fatalf("creationFixedReasons(single -> multi local ports) = %v, want port-change reason mentioning 1234 and 11434", reasons)
	}
}
