package microsandbox_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/microsandbox"
	"github.com/etalab-ia/codebox/packages/plugins"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// P02/P09/P22 SDK contract fixtures: pin the Microsandbox SDK secret,
// workspace mount, port forwarding, and sizing surfaces that codebox relies on
// for credential transport and sealed-workspace isolation (see
// docs/decisions/2026-09-24-microsandbox-credential-transport.md).

// TestP02SecretEntryDefaultsPinsTheTransportContract pins the SDK option
// shape: headers-only substitution, TLS identity required, auto placeholder.
func TestP02SecretEntryDefaultsPinsTheTransportContract(t *testing.T) {
	entry := msb.Secret.Env("OPENAI_COMPATIBLE_API_KEY", "secret-value", msb.SecretEnvOptions{
		Allow: []string{"api.openai.com"},
	})
	if entry.EnvVar != "OPENAI_COMPATIBLE_API_KEY" || entry.Value != "secret-value" {
		t.Fatalf("entry = %+v", entry)
	}
	if !reflect.DeepEqual(entry.Allow, []string{"api.openai.com"}) {
		t.Fatalf("allow = %v", entry.Allow)
	}
	if entry.Placeholder != "" {
		t.Fatalf("custom placeholder set unexpectedly: %q", entry.Placeholder)
	}
	if entry.RequireTLSIdentity != nil {
		t.Fatalf("require TLS identity = %+v, want nil (defaults to true server-side)", entry.RequireTLSIdentity)
	}
	if entry.Substitution.Headers != nil || entry.Substitution.Query || entry.Substitution.Body {
		t.Fatalf("substitution = %+v, want zero value (headers-only server default)", entry.Substitution)
	}
	if entry.ViolationAction != "" {
		t.Fatalf("violation action = %q, want empty (sandbox default block-and-log)", entry.ViolationAction)
	}
}

// TestP09CreateOptionsNeverPersistRawValueOnHost pins the P09 create-path
// contract: the SDK create surface is Value-only, so codebox registers the
// inert bootstrap sentinel (never a credential) and rotates to the host env
// reference immediately after creation.
func TestP09CreateOptionsNeverPersistRawValueOnHost(t *testing.T) {
	resolved := []plugins.ResolvedSecretBinding{{
		Binding: plugins.SecretBinding{
			Kind:       plugins.CredentialKind("openai-compatible"),
			GuestEnv:   "OPENAI_COMPATIBLE_API_KEY",
			AllowHosts: []string{"api.openai.com"},
			Provider:   true,
		},
		Source: "env",
		Value:  "raw-secret-value",
	}}
	spec := microsandbox.SandboxSpec{
		Image:           microsandbox.DefaultGuestImage,
		SealedWorkspace: true,
		Bindings:        microsandbox.SecretBindingSpecs(resolved),
	}
	var cfg msb.SandboxConfig
	for _, option := range microsandbox.BuildCreateOptions(spec) {
		option(&cfg)
	}
	if len(cfg.Secrets) != 1 {
		t.Fatalf("secrets = %+v", cfg.Secrets)
	}
	if cfg.Secrets[0].Value != microsandbox.SecretBootstrapSentinel {
		t.Fatalf("create path must register the bootstrap sentinel, never a value: %+v", cfg.Secrets[0])
	}
	if cfg.Secrets[0].Value == "raw-secret-value" {
		t.Fatal("the create path persisted the raw credential on the host")
	}
}

// TestP09NextStartOptionsUseEnvReference is the modify-path twin: the refresh
// is a host env reference ({"kind":"env","var":...}), which persists only the
// variable name — never the value.
func TestP09NextStartOptionsUseEnvReference(t *testing.T) {
	bindings := microsandbox.SecretBindingSpecs([]plugins.ResolvedSecretBinding{{
		Binding: plugins.SecretBinding{
			Kind:       plugins.CredentialKind("openai-compatible"),
			GuestEnv:   "OPENAI_COMPATIBLE_API_KEY",
			AllowHosts: []string{"api.openai.com"},
			Provider:   true,
		},
		Source: "store",
		Value:  "raw-secret-value",
	}})
	options := microsandbox.BuildNextStartOptions(nil, nil, bindings, nil)
	spec, ok := options.Secrets["OPENAI_COMPATIBLE_API_KEY"]
	if !ok {
		t.Fatalf("secrets = %+v", options.Secrets)
	}
	if spec.Value != "" {
		t.Fatalf("refresh path must not inline a value: %+v", spec)
	}
	if spec.Env != "CODEBOX_HOST_OPENAI_COMPATIBLE_API_KEY" || spec.Store != "" {
		t.Fatalf("refresh path must be an env reference, exclusively: %+v", spec)
	}
	if !reflect.DeepEqual(spec.AllowedHosts, []string{"api.openai.com"}) {
		t.Fatalf("allowed hosts = %+v", spec)
	}
}

func TestCustomPlaceholderAndAllowPlaceholderForSurviveCreateAndModifyOptions(t *testing.T) {
	binding := microsandbox.SecretBindingSpec{
		Kind:                plugins.CredentialKind("github"),
		GuestEnv:            "GITHUB_TOKEN",
		HostEnv:             "CODEBOX_HOST_GITHUB_TOKEN",
		Placeholder:         "$MSB_PROJECT_API_KEY_8b88b278",
		AllowHosts:          []string{"github.com", "api.github.com"},
		AllowPlaceholderFor: []string{"api.mistral.ai", "api.openai.com"},
		Optional:            true,
	}

	var cfg msb.SandboxConfig
	for _, option := range microsandbox.BuildCreateOptions(microsandbox.SandboxSpec{
		Image:           microsandbox.DefaultGuestImage,
		SealedWorkspace: true,
		Bindings:        []microsandbox.SecretBindingSpec{binding},
	}) {
		option(&cfg)
	}
	if len(cfg.Secrets) != 1 || cfg.Secrets[0].Placeholder != binding.Placeholder {
		t.Fatalf("create secret placeholder = %+v, want %q", cfg.Secrets, binding.Placeholder)
	}
	if !reflect.DeepEqual(cfg.Secrets[0].Passthrough, binding.AllowPlaceholderFor) {
		t.Fatalf("create Passthrough = %v, want %v", cfg.Secrets[0].Passthrough, binding.AllowPlaceholderFor)
	}
	if cfg.Secrets[0].Value != microsandbox.SecretBootstrapSentinel {
		t.Fatalf("create secret value = %q, want inert bootstrap sentinel", cfg.Secrets[0].Value)
	}

	for name, opts := range map[string]msb.ModifyOptions{
		"next-start": microsandbox.BuildNextStartOptions(nil, nil, []microsandbox.SecretBindingSpec{binding}, nil),
		"live":       microsandbox.BuildRotateLiveOptions([]microsandbox.SecretBindingSpec{binding}),
	} {
		got, ok := opts.Secrets[binding.GuestEnv]
		if !ok || got.Placeholder != binding.Placeholder || got.Env != binding.HostEnv {
			t.Errorf("%s secret spec = %+v, want placeholder %q and env reference %q", name, got, binding.Placeholder, binding.HostEnv)
		}
		if !reflect.DeepEqual(got.AllowPlaceholderFor, binding.AllowPlaceholderFor) {
			t.Errorf("%s AllowPlaceholderFor = %v, want %v", name, got.AllowPlaceholderFor, binding.AllowPlaceholderFor)
		}
	}
}

// TestP02SecretModifySpecSourceKinds pins the three mutually exclusive
// secret sources on the modify surface.
func TestP02SecretModifySpecSourceKinds(t *testing.T) {
	specType := reflect.TypeOf(msb.SecretModifySpec{})
	for _, want := range []string{"Env", "Value", "Store", "Placeholder"} {
		if field, ok := specType.FieldByName(want); !ok || field.Type.Kind() != reflect.String {
			t.Fatalf("SecretModifySpec.%s missing or not a string: %+v", want, field)
		}
	}
	if field, ok := specType.FieldByName("AllowedHosts"); !ok || field.Type.Kind() != reflect.Slice {
		t.Fatalf("SecretModifySpec.AllowedHosts missing or not a slice: %+v", field)
	}
	byEnv := msb.SecretModifySpec{Env: "HOST_VAR", AllowedHosts: []string{"h.example"}}
	byStore := msb.SecretModifySpec{Store: "vault://prod/db", AllowedHosts: []string{"h.example"}}
	if byEnv.Value != "" || byEnv.Store != "" {
		t.Fatalf("env source must not carry value/store: %+v", byEnv)
	}
	if byStore.Value != "" || byStore.Env != "" {
		t.Fatalf("store source must not carry value/env: %+v", byStore)
	}
}

// TestMSBCreateOptionsNeverBindMountAWorkspace pins the P22 boundary at the
// SDK option level: whatever the spec says, the mount table must never carry
// a host path for /workspace.
func TestMSBCreateOptionsNeverBindMountAWorkspace(t *testing.T) {
	for _, sealed := range []bool{true, false} {
		spec := microsandbox.SandboxSpec{
			Image:           microsandbox.DefaultGuestImage,
			SealedWorkspace: sealed,
			StartScript:     "exec sleep infinity",
		}
		var cfg msb.SandboxConfig
		for _, option := range microsandbox.BuildCreateOptions(spec) {
			option(&cfg)
		}
		ws, present := cfg.Volumes["/workspace"]
		if sealed {
			if !present {
				t.Fatalf("a sealed spec must still provide /workspace storage")
			}
			if ws.Bind != "" || ws.Kind() != msb.MountKindOwned {
				t.Fatalf("sealed /workspace mount = %+v (kind %v); want owned storage with no host source", ws, ws.Kind())
			}
			continue
		}
		if present && ws.Bind != "" {
			t.Fatalf("an unsealed spec produced a host bind mount: %+v", ws)
		}
	}
}

// TestParseOwnedWorkspaceDistinguishesProvenance pins the persisted-config
// provenance corpus so host binds, legacy spellings, and unrecognized mount
// kinds are never misclassified as guest-owned storage.
func TestParseOwnedWorkspaceDistinguishesProvenance(t *testing.T) {
	cases := []struct {
		name    string
		doc     string
		owned   bool
		wantErr bool
	}{
		{
			name:  "owned type",
			doc:   `{"mounts":[{"type":"Owned","guest":"/workspace"}]}`,
			owned: true,
		},
		{
			name:  "owned selector without a type, as the create path emits",
			doc:   `{"mounts":[{"owned":"dir","guest":"/workspace","quota_mib":null}]}`,
			owned: true,
		},
		{
			name: "missing type and source is ambiguous, not owned",
			doc:  `{"mounts":[{"guest":"/workspace"}]}`,
		},
		{
			name: "unknown owned selector is not positive evidence",
			doc:  `{"mounts":[{"owned":"unknown","guest":"/workspace"}]}`,
		},
		{
			name: "owned selector with a host source remains host-backed",
			doc:  `{"mounts":[{"owned":"dir","bind":"/host/workspace","guest":"/workspace"}]}`,
		},
		{
			name: "owned selector conflicts with bind type",
			doc:  `{"mounts":[{"type":"Bind","owned":"dir","guest":"/workspace"}]}`,
		},
		{
			name: "owned selector conflicts with unknown type",
			doc:  `{"mounts":[{"type":"Virtiofs","owned":"dir","guest":"/workspace"}]}`,
		},
		{
			name:  "owned with the options blob a persisted entry carries",
			doc:   `{"mounts":[{"type":"Owned","guest":"/workspace","options":{"readonly":false,"noexec":false,"nosuid":false,"nodev":false},"stat_virtualization":"strict","host_permissions":"private","follow_root_symlinks":false,"quota_mib":null}]}`,
			owned: true,
		},
		{
			name: "legacy host bind",
			doc:  `{"mounts":[{"type":"Bind","host":"/Users/luis/project","guest":"/workspace"}]}`,
		},
		{
			name: "bind with implicit type",
			doc:  `{"mounts":[{"host":"/home/u/p","guest":"/workspace"}]}`,
		},
		{
			name: "bind type with no host recorded is still host-backed",
			doc:  `{"mounts":[{"type":"Bind","guest":"/workspace"}]}`,
		},
		{
			name: "lowercase bind spelling",
			doc:  `{"mounts":[{"type":"bind","host":"/host/p","guest":"/workspace"}]}`,
		},
		{
			name: "named volume is not a host path",
			doc:  `{"mounts":[{"type":"Named","name":"vol","guest":"/workspace"}]}`,
		},
		{
			name: "no workspace mount at all",
			doc:  `{"mounts":[{"type":"Tmpfs","guest":"/tmp"}]}`,
		},
		{
			name: "bind source under the wire key, no type",
			doc:  `{"mounts":[{"bind":"/Users/luis/project","guest":"/workspace"}]}`,
		},
		{
			name: "named source under the wire key, no type",
			doc:  `{"mounts":[{"named":"vol","guest":"/workspace"}]}`,
		},
		{
			name: "generic source key",
			doc:  `{"mounts":[{"source":"/host/dir","guest":"/workspace"}]}`,
		},
		{
			name: "path key",
			doc:  `{"mounts":[{"path":"/host/dir","guest":"/workspace"}]}`,
		},
		{
			name: "unrecognized mount kind",
			doc:  `{"mounts":[{"type":"Virtiofs","guest":"/workspace"}]}`,
		},
		{
			name: "tmpfs is not owned storage",
			doc:  `{"mounts":[{"type":"Tmpfs","guest":"/workspace"}]}`,
		},
		{
			name:    "invalid json",
			doc:     `{not json`,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owned, err := microsandbox.ParseOwnedWorkspace(tc.doc, "/workspace")
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if owned != tc.owned {
				t.Fatalf("owned = %v, want %v", owned, tc.owned)
			}
			host, herr := microsandbox.ParseWorkspaceMount(tc.doc, "/workspace")
			if herr != nil {
				return
			}
			if owned && host != "" {
				t.Fatalf("the parsers disagree: a host path %q was reported as owned storage", host)
			}
			if owned && strings.Contains(tc.doc, "/") {
				if !strings.Contains(tc.doc, `"owned"`) && !strings.Contains(tc.doc, `"type":"Owned"`) {
					t.Fatalf("a document naming a path was accepted as owned: %s", tc.doc)
				}
			}
		})
	}
}

func TestNoDocumentIsBothUnmountedAndOwned(t *testing.T) {
	hostBacked := []string{
		`{"mounts":[{"type":"Bind","host":"/h","guest":"/workspace"}]}`,
		`{"mounts":[{"bind":"/h","guest":"/workspace"}]}`,
		`{"mounts":[{"host":"/h","guest":"/workspace"}]}`,
		`{"mounts":[{"source":"/h","guest":"/workspace"}]}`,
		`{"mounts":[{"path":"/h","guest":"/workspace"}]}`,
		`{"mounts":[{"type":"bind","bind":"/h","guest":"/workspace"}]}`,
		`{"mounts":[{"type":"Bind","guest":"/workspace"}]}`,
		`{"mounts":[{"type":"Named","named":"vol","guest":"/workspace"}]}`,
		`{"mounts":[{"type":"Disk","disk":"/d.img","guest":"/workspace"}]}`,
	}
	for _, doc := range hostBacked {
		owned, err := microsandbox.ParseOwnedWorkspace(doc, "/workspace")
		if err != nil {
			t.Fatalf("%s: %v", doc, err)
		}
		if owned {
			t.Fatalf("%s was reported as guest-owned storage", doc)
		}
	}
}

func TestParseWorkspaceMountStillDetectsLegacyBinds(t *testing.T) {
	mounted, err := microsandbox.ParseWorkspaceMount(`{"mounts":[{"type":"Bind","host":"/host/path","guest":"/workspace"}]}`, "/workspace")
	if err != nil {
		t.Fatal(err)
	}
	if mounted != "/host/path" {
		t.Fatalf("mounted = %q", mounted)
	}
	mounted, err = microsandbox.ParseWorkspaceMount(`{"mounts":[{"type":"Owned","guest":"/workspace"}]}`, "/workspace")
	if err != nil {
		t.Fatal(err)
	}
	if mounted != "" {
		t.Fatalf("an owned workspace has no host path, got %q", mounted)
	}
}

func TestParseServerPortForwardedReadsPersistedNetworkConfig(t *testing.T) {
	for _, tc := range []struct {
		name      string
		doc       string
		forwarded bool
		wantErr   bool
	}{
		{
			name:      "backend server mapping",
			doc:       `{"network":{"ports":[{"host_port":4096,"guest_port":4096,"protocol":"tcp","host_bind":"127.0.0.1"}]}}`,
			forwarded: true,
		},
		{
			name:      "server reachable through a different host port",
			doc:       `{"network":{"ports":[{"host_port":49152,"guest_port":4096}]}}`,
			forwarded: true,
		},
		{
			name: "preview-only full mode",
			doc:  `{"network":{"ports":[{"host_port":3000,"guest_port":3000},{"host_port":3010,"guest_port":3010}]}}`,
		},
		{
			name:    "missing network data",
			doc:     `{"name":"cb-project"}`,
			wantErr: true,
		},
		{
			name:    "invalid json",
			doc:     `{not json`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := microsandbox.ParseServerPortForwarded(tc.doc, 4096)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected persisted port inspection error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.forwarded {
				t.Fatalf("forwarded = %v, want %v", got, tc.forwarded)
			}
		})
	}
}

func TestParseAppliedPortMappingsReadsPersistedNetworkConfig(t *testing.T) {
	for _, tc := range []struct {
		name    string
		doc     string
		want    []plugins.PortMapping
		wantErr bool
	}{
		{
			name: "server forward and preview mappings",
			doc:  `{"network":{"ports":[{"host_port":4096,"guest_port":4096,"protocol":"tcp","host_bind":"127.0.0.1"},{"host_port":8080,"guest_port":80}]}}`,
			want: []plugins.PortMapping{{Host: 4096, Guest: 4096}, {Host: 8080, Guest: 80}},
		},
		{
			name: "empty port list",
			doc:  `{"network":{"ports":[]}}`,
			want: []plugins.PortMapping{},
		},
		{
			name:    "missing network data",
			doc:     `{"name":"cb-project"}`,
			wantErr: true,
		},
		{
			name:    "invalid json",
			doc:     `{not json`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := microsandbox.ParseAppliedPortMappings(tc.doc)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected persisted port inspection error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("applied mappings = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBuildCreateOptionsCarriesGuestSizingAndDefaults(t *testing.T) {
	var sized msb.SandboxConfig
	for _, option := range microsandbox.BuildCreateOptions(microsandbox.SandboxSpec{
		Image:           microsandbox.DefaultGuestImage,
		SealedWorkspace: true,
		CPUs:            6,
		MemoryMB:        12288,
	}) {
		option(&sized)
	}
	if sized.CPUs != 6 || sized.MemoryMiB != 12288 {
		t.Fatalf("sandbox options = %d cpus / %d MB, want 6 / 12288", sized.CPUs, sized.MemoryMiB)
	}

	var zero msb.SandboxConfig
	for _, option := range microsandbox.BuildCreateOptions(microsandbox.SandboxSpec{
		Image:           microsandbox.DefaultGuestImage,
		SealedWorkspace: true,
	}) {
		option(&zero)
	}
	if zero.CPUs != microsandbox.DefaultCPUs || zero.MemoryMiB != microsandbox.DefaultMemoryMB {
		t.Fatalf("unset sizing = %d cpus / %d MB, want defaults %d / %d", zero.CPUs, zero.MemoryMiB, microsandbox.DefaultCPUs, microsandbox.DefaultMemoryMB)
	}
}

func TestCredentialGenerationMovesDesiredConfigRevision(t *testing.T) {
	base := microsandbox.DesiredState{
		Instance:        "i",
		Isolation:       plugins.IsolationBackend,
		Image:           microsandbox.DefaultGuestImage,
		BackendUsername: "u",
	}
	rotated := base
	rotated.CredentialGeneration = "3"
	if base.ConfigRevision() == rotated.ConfigRevision() {
		t.Fatal("a credential generation change must move the desired config revision")
	}
}

func TestRevokeCredentialSingleInstanceTargeting(t *testing.T) {
	ctx := context.Background()

	t.Run("running instance revokes live without listing all sandboxes", func(t *testing.T) {
		client := newFakeMSBClient()
		client.sandboxes["cb-proj"] = microsandbox.SandboxInfo{Name: "cb-proj", Status: "running"}
		client.listErr = errors.New("List must not be called when req.Instance is set")
		p := microsandbox.New(microsandbox.WithClient(client))
		res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Instance:  "cb-proj",
			Kind:      plugins.CredentialKind("github"),
			GuestEnvs: []string{"GITHUB_TOKEN"},
		})
		if err != nil {
			t.Fatalf("RevokeCredential(running): %v", err)
		}
		if !reflect.DeepEqual(res.LiveRevoked, []string{"cb-proj"}) || len(res.StoppedCleared) != 0 || !res.PlaceholderDangles {
			t.Fatalf("unexpected live revoke result = %+v", res)
		}
		if len(client.removedSecrets) != 1 || client.removedSecrets[0].name != "cb-proj" || !client.removedSecrets[0].live {
			t.Fatalf("unexpected removedSecrets = %+v", client.removedSecrets)
		}
	})

	t.Run("stopped instance revokes next-start", func(t *testing.T) {
		client := newFakeMSBClient()
		client.sandboxes["cb-stopped"] = microsandbox.SandboxInfo{Name: "cb-stopped", Status: "stopped"}
		p := microsandbox.New(microsandbox.WithClient(client))
		res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Instance:  "cb-stopped",
			Kind:      plugins.CredentialKind("github"),
			GuestEnvs: []string{"GITHUB_TOKEN"},
		})
		if err != nil {
			t.Fatalf("RevokeCredential(stopped): %v", err)
		}
		if !reflect.DeepEqual(res.StoppedCleared, []string{"cb-stopped"}) || len(res.LiveRevoked) != 0 || res.PlaceholderDangles {
			t.Fatalf("unexpected stopped revoke result = %+v", res)
		}
		if len(client.removedSecrets) != 1 || client.removedSecrets[0].live {
			t.Fatalf("unexpected removedSecrets = %+v", client.removedSecrets)
		}
	})

	t.Run("absent instance is a clean no-op", func(t *testing.T) {
		client := newFakeMSBClient()
		p := microsandbox.New(microsandbox.WithClient(client))
		res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Instance:  "cb-missing",
			Kind:      plugins.CredentialKind("github"),
			GuestEnvs: []string{"GITHUB_TOKEN"},
		})
		if err != nil {
			t.Fatalf("RevokeCredential(absent): %v", err)
		}
		if len(res.LiveRevoked) != 0 || len(res.StoppedCleared) != 0 || len(client.removedSecrets) != 0 {
			t.Fatalf("absent instance must not touch proxy: res=%+v removed=%+v", res, client.removedSecrets)
		}
	})

	t.Run("lookup error wraps ErrRuntimeLookupFailed", func(t *testing.T) {
		client := newFakeMSBClient()
		client.lookupErr = errors.New("daemon offline")
		p := microsandbox.New(microsandbox.WithClient(client))
		_, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Instance:  "cb-proj",
			Kind:      plugins.CredentialKind("github"),
			GuestEnvs: []string{"GITHUB_TOKEN"},
		})
		if !errors.Is(err, plugins.ErrRuntimeLookupFailed) {
			t.Fatalf("RevokeCredential(lookupErr) = %v, want wrapping ErrRuntimeLookupFailed", err)
		}
	})

	t.Run("dry-run reports without calling RemoveSecrets", func(t *testing.T) {
		client := newFakeMSBClient()
		client.sandboxes["cb-proj"] = microsandbox.SandboxInfo{Name: "cb-proj", Status: "running"}
		p := microsandbox.New(microsandbox.WithClient(client))
		res, err := p.RevokeCredential(ctx, plugins.RevokeRequest{
			Instance:  "cb-proj",
			Kind:      plugins.CredentialKind("github"),
			GuestEnvs: []string{"GITHUB_TOKEN"},
			DryRun:    true,
		})
		if err != nil {
			t.Fatalf("RevokeCredential(dry-run): %v", err)
		}
		if !reflect.DeepEqual(res.LiveRevoked, []string{"cb-proj"}) || !reflect.DeepEqual(res.RevokedEnvs, []string{"GITHUB_TOKEN"}) {
			t.Fatalf("unexpected dry-run result = %+v", res)
		}
		if len(client.removedSecrets) != 0 {
			t.Fatalf("dry-run must not call RemoveSecrets: %+v", client.removedSecrets)
		}
	})
}
