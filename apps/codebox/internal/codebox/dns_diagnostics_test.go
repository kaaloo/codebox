package codebox

import (
	"context"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
)

func TestParseDNSNameservers(t *testing.T) {
	got, err := ParseDNSNameservers("9.9.9.9, 2620:fe::fe 1.1.1.1:53 9.9.9.9")
	if err != nil {
		t.Fatalf("ParseDNSNameservers: %v", err)
	}
	want := []string{"9.9.9.9", "2620:fe::fe", "1.1.1.1:53"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ParseDNSNameservers = %v, want %v", got, want)
	}

	for _, bad := range []string{
		"",
		"   ",
		"not-an-ip",
		"fe80::1",
		"fe80::1%en0",
		"[fe80::1]:53",
		"9.9.9.9:0",
	} {
		if _, err := ParseDNSNameservers(bad); err == nil {
			t.Errorf("ParseDNSNameservers(%q) succeeded, want rejection", bad)
		}
	}
}

func TestLoadConfigDNSNameserversDeferredError(t *testing.T) {
	cfg := LoadConfig(func(k string) (string, bool) {
		if k == "CODEBOX_DNS_NAMESERVERS" {
			return "9.9.9.9,2620:fe::fe", true
		}
		return "", false
	})
	if cfg.DNSNameserversErr != nil {
		t.Fatalf("unexpected error: %v", cfg.DNSNameserversErr)
	}
	if strings.Join(cfg.DNSNameservers, ",") != "9.9.9.9,2620:fe::fe" {
		t.Fatalf("DNSNameservers = %v", cfg.DNSNameservers)
	}

	badCfg := LoadConfig(func(k string) (string, bool) {
		if k == "CODEBOX_DNS_NAMESERVERS" {
			return "fe80::1%en0", true
		}
		return "", false
	})
	if badCfg.DNSNameserversErr == nil {
		t.Fatal("expected deferred error for link-local IPv6 DNS")
	}
	if !strings.Contains(badCfg.DNSNameserversErr.Error(), "CODEBOX_DNS_NAMESERVERS") {
		t.Fatalf("DNSNameserversErr must mention CODEBOX_DNS_NAMESERVERS: %v", badCfg.DNSNameserversErr)
	}
}

func TestInspectHostDNSDetectsHotspotLinkLocalIPv6(t *testing.T) {
	t.Run("macOS scutil link-local-only IPv6 hotspot", func(t *testing.T) {
		scutil := `DNS configuration

resolver #1
  nameserver[0] : fe80::1234:5678:9abc:def0%en0
  if_index : 14 (en0)
  flags    : Request A records, Request AAAA records
  reach    : 0x00020002 (Reachable,Directly Reachable Address)

resolver #2
  domain   : local
  options  : mdns
  timeout  : 5
  flags    : Request A records, Request AAAA records
  order    : 300000

DNS configuration (for scoped queries)

resolver #1
  nameserver[0] : 9.9.9.9
`
		info := InspectHostDNS(context.Background(), "darwin", func(context.Context, string, ...string) (ExecResult, error) {
			return ExecResult{Stdout: scutil}, nil
		}, newMapFS())
		if !info.LinkLocalIPv6Only {
			t.Fatalf("expected LinkLocalIPv6Only=true, got %+v", info)
		}
		if strings.Join(info.Nameservers, ",") != "fe80::1234:5678:9abc:def0%en0" {
			t.Fatalf("Nameservers = %v", info.Nameservers)
		}
	})

	t.Run("macOS scutil mixed routable and link-local is not link-local-only", func(t *testing.T) {
		scutil := `DNS configuration

resolver #1
  nameserver[0] : fe80::1%en0
  nameserver[1] : 9.9.9.9
`
		info := InspectHostDNS(context.Background(), "darwin", func(context.Context, string, ...string) (ExecResult, error) {
			return ExecResult{Stdout: scutil}, nil
		}, newMapFS())
		if info.LinkLocalIPv6Only {
			t.Fatalf("expected LinkLocalIPv6Only=false when routable DNS exists: %+v", info)
		}
	})

	t.Run("linux resolv.conf link-local-only", func(t *testing.T) {
		fs := newMapFS()
		fs.files["/etc/resolv.conf"] = []byte("# hotspot\nnameserver fe80::1%wlan0\n")
		info := InspectHostDNS(context.Background(), "linux", nil, fs)
		if !info.LinkLocalIPv6Only {
			t.Fatalf("expected LinkLocalIPv6Only=true, got %+v", info)
		}
	})
}

func TestCheckGuestDNS(t *testing.T) {
	t.Run("healthy guest returns nil", func(t *testing.T) {
		client := &fakeGuestRuntime{
			name:               "cb-dns-ok",
			execCaptureResults: []fakeMSBExecCaptureResult{{code: 0}},
		}
		m := NewSealedGuestHost(Config{}, "cb-dns-ok", ManagedOverlay{}, client, true)
		m.hostDNSLookup = func(context.Context, string) bool {
			t.Fatal("host lookup should not run when guest DNS succeeds")
			return false
		}
		if diag := m.CheckGuestDNS(context.Background(), client); diag != nil {
			t.Fatalf("expected nil diagnostic when guest DNS works, got: %v", diag)
		}
	})

	t.Run("offline host does not produce false DNS error", func(t *testing.T) {
		client := &fakeGuestRuntime{
			name:               "cb-dns-offline",
			execCaptureResults: []fakeMSBExecCaptureResult{{code: 2}},
		}
		m := NewSealedGuestHost(Config{}, "cb-dns-offline", ManagedOverlay{}, client, true)
		m.hostDNSLookup = func(context.Context, string) bool { return false }
		if diag := m.CheckGuestDNS(context.Background(), client); diag != nil {
			t.Fatalf("expected nil diagnostic when offline, got: %v", diag)
		}
	})

	t.Run("guest fails while host succeeds with link-local IPv6 DNS", func(t *testing.T) {
		client := &fakeGuestRuntime{
			name:               "cb-dns-hotspot",
			execCaptureResults: []fakeMSBExecCaptureResult{{code: 2}},
		}
		m := NewSealedGuestHost(Config{}, "cb-dns-hotspot", ManagedOverlay{}, client, true)
		m.goos = "darwin"
		m.hostDNSLookup = func(context.Context, string) bool { return true }
		m.hostDNSInspect = func(context.Context) HostDNSInfo {
			return HostDNSInfo{
				Nameservers:       []string{"fe80::1%en0"},
				LinkLocalIPv6Only: true,
			}
		}
		diag := m.CheckGuestDNS(context.Background(), client)
		if diag == nil {
			t.Fatal("expected diagnostic when guest DNS fails while host resolves")
		}
		msg := diag.Error()
		for _, want := range []string{DefaultOpenAICompatibleHost, "link-local IPv6", "fe80::1%en0", "networksetup -setdnsservers", "codebox restart", "CODEBOX_DNS_NAMESERVERS"} {
			if !strings.Contains(msg, want) {
				t.Errorf("diagnostic missing %q:\n%s", want, msg)
			}
		}
		t.Run("french locale", func(t *testing.T) {
			i18ntest.UseLocale(t, i18n.LocaleFrench)
			frMsg := diag.Error()
			for _, want := range []string{DefaultOpenAICompatibleHost, "IPv6 lien-local", "fe80::1%en0", "Contournement"} {
				if !strings.Contains(frMsg, want) {
					t.Errorf("French diagnostic missing %q:\n%s", want, frMsg)
				}
			}
		})
	})

	t.Run("guest fails while host has routable DNS points to restart", func(t *testing.T) {
		client := &fakeGuestRuntime{
			name:               "cb-dns-stale",
			execCaptureResults: []fakeMSBExecCaptureResult{{code: 2}},
		}
		m := NewSealedGuestHost(Config{}, "cb-dns-stale", ManagedOverlay{}, client, true)
		m.goos = "darwin"
		m.hostDNSLookup = func(context.Context, string) bool { return true }
		m.hostDNSInspect = func(context.Context) HostDNSInfo {
			return HostDNSInfo{
				Nameservers:       []string{"9.9.9.9"},
				LinkLocalIPv6Only: false,
			}
		}
		diag := m.CheckGuestDNS(context.Background(), client)
		if diag == nil {
			t.Fatal("expected diagnostic when guest DNS is stale")
		}
		msg := diag.Error()
		for _, want := range []string{DefaultOpenAICompatibleHost, "startup", "codebox restart"} {
			if !strings.Contains(msg, want) {
				t.Errorf("diagnostic missing %q:\n%s", want, msg)
			}
		}
	})

	t.Run("guest probe deadline exceeded triggers host confirmation and diagnostic", func(t *testing.T) {
		client := &fakeGuestRuntime{
			name:               "cb-dns-timeout",
			execCaptureResults: []fakeMSBExecCaptureResult{{err: context.DeadlineExceeded}},
		}
		m := NewSealedGuestHost(Config{}, "cb-dns-timeout", ManagedOverlay{}, client, true)
		m.goos = "darwin"
		m.hostDNSLookup = func(context.Context, string) bool { return true }
		m.hostDNSInspect = func(context.Context) HostDNSInfo {
			return HostDNSInfo{
				Nameservers:       []string{"fe80::1%en0"},
				LinkLocalIPv6Only: true,
			}
		}
		diag := m.CheckGuestDNS(context.Background(), client)
		if diag == nil {
			t.Fatal("expected diagnostic when guest DNS probe times out while host resolves")
		}
		if !strings.Contains(diag.Error(), "link-local IPv6") {
			t.Fatalf("unexpected diagnostic: %s", diag.Error())
		}
	})

	t.Run("unrelated exec error does not emit false DNS diagnostic", func(t *testing.T) {
		client := &fakeGuestRuntime{
			name:               "cb-dns-exec-err",
			execCaptureResults: []fakeMSBExecCaptureResult{{err: context.Canceled}},
		}
		m := NewSealedGuestHost(Config{}, "cb-dns-exec-err", ManagedOverlay{}, client, true)
		m.hostDNSLookup = func(context.Context, string) bool {
			t.Fatal("host lookup should not run on unrelated exec error")
			return true
		}
		if diag := m.CheckGuestDNS(context.Background(), client); diag != nil {
			t.Fatalf("expected nil diagnostic on unrelated exec error, got: %v", diag)
		}
	})

	t.Run("probes provider selected by active model rather than first configured provider", func(t *testing.T) {
		corp, err := ResolveProvider(ProviderSettings{
			Kind:    ProviderOpenAICompatible,
			Name:    "Corp",
			BaseURL: "https://llm.corp.example/v1",
		})
		if err != nil {
			t.Fatalf("ResolveProvider corp: %v", err)
		}
		mistral, err := ProviderForKind(ProviderMistral)
		if err != nil {
			t.Fatalf("ProviderForKind mistral: %v", err)
		}
		defaultOpenAI, err := ProviderForKind(ProviderOpenAICompatible)
		if err != nil {
			t.Fatalf("ProviderForKind openai-compatible: %v", err)
		}

		t.Run("explicit mistral model skips unused first provider", func(t *testing.T) {
			client := &fakeGuestRuntime{
				name:               "cb-dns-active-mistral",
				execCaptureResults: []fakeMSBExecCaptureResult{{code: 2}},
			}
			m := NewSealedGuestHost(Config{
				Providers: []InferenceProvider{corp, mistral},
			}, "cb-dns-active-mistral", ManagedOverlay{Model: "mistral/mistral-large-latest"}, client, true)
			var lookedUp string
			m.hostDNSLookup = func(_ context.Context, host string) bool {
				lookedUp = host
				return true
			}
			m.hostDNSInspect = func(context.Context) HostDNSInfo { return HostDNSInfo{} }

			diag := m.CheckGuestDNS(context.Background(), client)
			if diag == nil {
				t.Fatal("expected diagnostic for selected mistral provider")
			}
			if diag.Host != mistral.Host || lookedUp != mistral.Host {
				t.Fatalf("probed host = %q (host lookup %q), want %q", diag.Host, lookedUp, mistral.Host)
			}
			if len(client.calls) != 1 || !strings.Contains(client.calls[0], mistral.Host) || strings.Contains(client.calls[0], corp.Host) {
				t.Fatalf("unexpected guest probe command: %v", client.calls)
			}
		})

		t.Run("explicit openai-compatible model probes corp host", func(t *testing.T) {
			client := &fakeGuestRuntime{
				name:               "cb-dns-active-corp",
				execCaptureResults: []fakeMSBExecCaptureResult{{code: 0}},
			}
			m := NewSealedGuestHost(Config{
				Providers: []InferenceProvider{corp, mistral},
			}, "cb-dns-active-corp", ManagedOverlay{Model: "openai-compatible/corp-model"}, client, true)

			if diag := m.CheckGuestDNS(context.Background(), client); diag != nil {
				t.Fatalf("expected nil diagnostic when active corp provider resolves, got: %v", diag)
			}
			if len(client.calls) != 1 || !strings.Contains(client.calls[0], corp.Host) {
				t.Fatalf("unexpected guest probe command: %v", client.calls)
			}
		})

		t.Run("effective default model from overlay providers selects mistral", func(t *testing.T) {
			client := &fakeGuestRuntime{
				name:               "cb-dns-effective-mistral",
				execCaptureResults: []fakeMSBExecCaptureResult{{code: 0}},
			}
			m := NewSealedGuestHost(Config{
				Providers: []InferenceProvider{corp, mistral},
			}, "cb-dns-effective-mistral", ManagedOverlay{
				Providers: []ProviderOverlay{{
					Kind:   string(ProviderMistral),
					Models: []ProviderModelConfig{{ID: "mistral-large-latest", Name: "Mistral Large"}},
				}},
			}, client, true)

			if diag := m.CheckGuestDNS(context.Background(), client); diag != nil {
				t.Fatalf("expected nil diagnostic, got: %v", diag)
			}
			if len(client.calls) != 1 || !strings.Contains(client.calls[0], mistral.Host) {
				t.Fatalf("unexpected guest probe command: %v", client.calls)
			}
		})

		t.Run("empty overlay with default embedded openai-compatible model probes default host", func(t *testing.T) {
			client := &fakeGuestRuntime{
				name:               "cb-dns-default-openai",
				execCaptureResults: []fakeMSBExecCaptureResult{{code: 0}},
			}
			m := NewSealedGuestHost(Config{
				Providers: []InferenceProvider{mistral, defaultOpenAI},
			}, "cb-dns-default-openai", ManagedOverlay{}, client, true)

			if diag := m.CheckGuestDNS(context.Background(), client); diag != nil {
				t.Fatalf("expected nil diagnostic, got: %v", diag)
			}
			if len(client.calls) != 1 || !strings.Contains(client.calls[0], defaultOpenAI.Host) {
				t.Fatalf("unexpected guest probe command: %v", client.calls)
			}
		})

		t.Run("local active model skips remote DNS probe", func(t *testing.T) {
			client := &fakeGuestRuntime{name: "cb-dns-local-model"}
			m := NewSealedGuestHost(Config{
				Providers: []InferenceProvider{corp, mistral},
			}, "cb-dns-local-model", ManagedOverlay{Model: "local/qwen2.5:3b"}, client, true)

			if diag := m.CheckGuestDNS(context.Background(), client); diag != nil {
				t.Fatalf("expected nil diagnostic for local model, got: %v", diag)
			}
			if len(client.calls) != 0 {
				t.Fatalf("expected no guest probe for local model, got: %v", client.calls)
			}
		})
	})
}

func TestDiagnosticsReportsLinkLocalIPv6HostDNS(t *testing.T) {
	setupDiagnosticsEnv(t)
	preflight := SetupPreflight{
		Platform:         "darwin/arm64",
		VirtualizationOK: true,
		DiskFreeBytes:    2 << 30,
		DiskOK:           true,
	}
	report := Diagnostics{
		Preflight:             &preflight,
		StateDir:              t.TempDir(),
		ProjectDir:            t.TempDir(),
		LookPath:              func(string) (string, error) { return "", nil },
		Run:                   func(context.Context, string, ...string) (ExecResult, error) { return ExecResult{}, nil },
		ProbeOpenAICompatible: func(context.Context, string) CredentialProbe { return CredentialProbe{Unreachable: true} },
		VerifyStore:           func(context.Context) (string, error) { return "keychain", nil },
		ReadCredential:        noStoredCredentials(),
		InspectHostDNS: func(context.Context) HostDNSInfo {
			return HostDNSInfo{
				Nameservers:       []string{"fe80::1%en0"},
				LinkLocalIPv6Only: true,
			}
		},
	}.Collect(context.Background())
	var found bool
	for _, sec := range report.Sections {
		if sec.Title != "Host capability" {
			continue
		}
		for _, item := range sec.Items {
			if item.Name == "Host DNS" {
				found = true
				if item.Status != DiagnosticWarn {
					t.Fatalf("host DNS status = %v, want warn", item.Status)
				}
				if !strings.Contains(item.Detail, "link-local IPv6") || !strings.Contains(item.Detail, "networksetup") {
					t.Fatalf("unexpected host DNS detail: %q", item.Detail)
				}
			}
		}
	}
	if !found {
		t.Fatal("missing Host DNS item in diagnostics report")
	}
}

func TestMicrosandboxDNSProbeHostResolvesCustomInstance(t *testing.T) {
	providers, err := ResolveProviders([]ProviderSettings{
		{
			ID:      "openai-compatible",
			Kind:    ProviderOpenAICompatible,
			Name:    DefaultOpenAICompatibleName,
			BaseURL: DefaultOpenAICompatibleBaseURL,
		},
		{
			ID:      "openrouter",
			Kind:    ProviderOpenAICompatible,
			Name:    "OpenRouter",
			BaseURL: "https://openrouter.ai/api/v1",
		},
		{
			ID:      "ollama",
			Kind:    ProviderLocal,
			Name:    "Ollama",
			BaseURL: "http://127.0.0.1:11434/v1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		model string
		want  string
	}{
		{model: "openrouter/gpt-4.1", want: "openrouter.ai"},
		{model: "openai-compatible/gpt-4.1", want: DefaultOpenAICompatibleHost},
		{model: "ollama/qwen2.5:3b", want: ""},
	} {
		rt := &SealedGuestHost{
			cfg:             Config{Providers: providers},
			OpenCodeOverlay: ManagedOverlay{Model: tc.model},
		}
		if got := rt.dnsProbeHost(); got != tc.want {
			t.Errorf("dnsProbeHost(%q) = %q, want %q", tc.model, got, tc.want)
		}
	}
}
