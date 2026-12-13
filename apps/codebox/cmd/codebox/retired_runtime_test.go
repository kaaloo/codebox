package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

func setupRetiredRuntimeProject(t *testing.T, manifestJSON string) (string, string, string) {
	t.Helper()
	stateDir, settingsPath := setupTestEnv(t)
	projectDir := t.TempDir()
	manifestPath := codebox.ProjectManifestPath(projectDir)
	if manifestJSON != "" {
		if err := os.MkdirAll(filepath.Dir(manifestPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manifestPath, []byte(manifestJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := codebox.WriteProjectManifest(codebox.DefaultFS, manifestPath, codebox.ProjectManifest{
			SchemaVersion: 9,
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(projectDir)
	return projectDir, stateDir, settingsPath
}

func TestRetiredRuntimeCLIFlagFailsClosed(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	projectDir, _, _ := setupRetiredRuntimeProject(t, "")
	t.Setenv("CODEBOX_RUNTIME", "")

	msbRT := newSyntheticRuntimePlugin(string(codebox.RuntimeMicrosandbox), plugins.SecretTransportProxy)
	inv := InvocationContext{Registry: buildSyntheticRegistry(t, msbRT)}

	cases := []struct {
		name string
		args []string
	}{
		{name: "start --runtime agent-vm", args: []string{"start", "--runtime", "agent-vm"}},
		{name: "leading --runtime=agent-vm", args: []string{"--runtime=agent-vm"}},
		{name: "logs --runtime agent-vm", args: []string{"logs", "--runtime", "agent-vm"}},
		{name: "init --runtime agent-vm", args: []string{"init", "--runtime", "agent-vm", "--yes", "--root", projectDir}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msbRT.started = nil
			code, err := runWithInvocation(inv, tc.args)
			if code != 2 || err == nil {
				t.Fatalf("runWithInvocation(%v) = (%d, %v), want exit code 2 and error", tc.args, code, err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), "microsandbox") {
				t.Fatalf("error %q must name microsandbox", err.Error())
			}
			if len(msbRT.started) != 0 {
				t.Fatalf("runtime must not start on retired runtime flag: started=%v", msbRT.started)
			}
		})
	}
}

func TestRetiredRuntimeEnvVarFailsClosed(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	setupRetiredRuntimeProject(t, "")
	t.Setenv("CODEBOX_RUNTIME", "agent-vm")

	msbRT := newSyntheticRuntimePlugin(string(codebox.RuntimeMicrosandbox), plugins.SecretTransportProxy)
	inv := InvocationContext{Registry: buildSyntheticRegistry(t, msbRT)}

	code, err := runWithInvocation(inv, []string{"start"})
	if code != 2 || err == nil {
		t.Fatalf("CODEBOX_RUNTIME=agent-vm start = (%d, %v), want exit code 2 and error", code, err)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "microsandbox") {
		t.Fatalf("error %q must name microsandbox", err.Error())
	}
	if len(msbRT.started) != 0 {
		t.Fatalf("no sandbox may start when CODEBOX_RUNTIME=agent-vm: started=%v", msbRT.started)
	}
}

func TestRetiredRuntimeManifestAndUserSettingsFailClosedWithoutMigration(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)

	t.Run("manifest runtime.id agent-vm", func(t *testing.T) {
		rawManifest := "{\n  \"schemaVersion\": 9,\n  \"runtime\": {\n    \"id\": \"agent-vm\"\n  }\n}\n"
		projectDir, _, _ := setupRetiredRuntimeProject(t, rawManifest)
		t.Setenv("CODEBOX_RUNTIME", "")

		msbRT := newSyntheticRuntimePlugin(string(codebox.RuntimeMicrosandbox), plugins.SecretTransportProxy)
		inv := InvocationContext{Registry: buildSyntheticRegistry(t, msbRT)}

		code, err := runWithInvocation(inv, []string{"start"})
		if code != 2 || err == nil {
			t.Fatalf("manifest runtime.id=agent-vm start = (%d, %v), want exit code 2 and error", code, err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "microsandbox") {
			t.Fatalf("error %q must name microsandbox", err.Error())
		}
		if len(msbRT.started) != 0 {
			t.Fatalf("no sandbox may start for retired manifest runtime: started=%v", msbRT.started)
		}
		after, readErr := os.ReadFile(codebox.ProjectManifestPath(projectDir))
		if readErr != nil {
			t.Fatalf("ReadFile(manifest): %v", readErr)
		}
		if !bytes.Equal(after, []byte(rawManifest)) {
			t.Fatalf("manifest was mutated (silent migration forbidden):\nbefore:\n%s\nafter:\n%s", rawManifest, string(after))
		}
	})

	t.Run("user settings defaultRuntime agent-vm", func(t *testing.T) {
		_, _, settingsPath := setupRetiredRuntimeProject(t, "")
		t.Setenv("CODEBOX_RUNTIME", "")

		if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
			DefaultRuntime: "agent-vm",
		}); err != nil {
			t.Fatalf("WriteUserSettings: %v", err)
		}
		before, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatalf("ReadFile(settings): %v", err)
		}

		msbRT := newSyntheticRuntimePlugin(string(codebox.RuntimeMicrosandbox), plugins.SecretTransportProxy)
		inv := InvocationContext{Registry: buildSyntheticRegistry(t, msbRT)}

		code, err := runWithInvocation(inv, []string{"start"})
		if code != 2 || err == nil {
			t.Fatalf("defaultRuntime=agent-vm start = (%d, %v), want exit code 2 and error", code, err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "microsandbox") {
			t.Fatalf("error %q must name microsandbox", err.Error())
		}
		if len(msbRT.started) != 0 {
			t.Fatalf("no sandbox may start for retired user defaultRuntime: started=%v", msbRT.started)
		}
		after, readErr := os.ReadFile(settingsPath)
		if readErr != nil {
			t.Fatalf("ReadFile(settings): %v", readErr)
		}
		if !bytes.Equal(after, before) {
			t.Fatalf("user settings were mutated (silent migration forbidden):\nbefore:\n%s\nafter:\n%s", string(before), string(after))
		}
	})
}

func TestPluginsJSONListsOnlyMicrosandboxRuntime(t *testing.T) {
	setupTestEnv(t)
	var code int
	var err error
	out := captureStdout(t, func() {
		code, err = run([]string{"plugins", "--json"})
	})
	if code != 0 || err != nil {
		t.Fatalf("run(plugins --json) = (%d, %v)", code, err)
	}
	var report PluginsReport
	if uerr := json.Unmarshal([]byte(out), &report); uerr != nil {
		t.Fatalf("unmarshal plugins --json output: %v\noutput:\n%s", uerr, out)
	}
	if len(report.Runtimes) != 1 || report.Runtimes[0].ID != string(codebox.RuntimeMicrosandbox) {
		t.Fatalf("plugins --json runtimes = %+v, want only microsandbox", report.Runtimes)
	}
}

type spyOpenRuntimePlugin struct {
	*syntheticRuntimePlugin
	openCalls int
}

func (p *spyOpenRuntimePlugin) Open(spec plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	p.openCalls++
	return p.syntheticRuntimePlugin.Open(spec)
}

func TestDispatcherFailsClosedOnNonProxySecretTransport(t *testing.T) {
	projectDir, _, _ := setupRetiredRuntimeProject(t, "")
	t.Setenv("OPENAI_COMPATIBLE_API_KEY", "test-secret-must-not-be-resolved")

	// 1. Registry itself rejects non-proxy runtimes at registration time.
	regReject := plugins.NewRegistry()
	if err := regReject.RegisterRuntime(newSyntheticRuntimePlugin("non-proxy-rt", plugins.SecretTransportMode("direct"))); err == nil ||
		!strings.Contains(err.Error(), "unsupported secret transport") || !strings.Contains(err.Error(), string(plugins.SecretTransportProxy)) {
		t.Fatalf("RegisterRuntime(non-proxy) = %v, want fail-closed error naming proxy", err)
	}

	// 2. Defense-in-depth: even if a runtime declares non-proxy transport after
	// registration, the dispatcher fails closed before resolving bindings or
	// opening the runtime.
	nonProxy := &spyOpenRuntimePlugin{
		syntheticRuntimePlugin: newSyntheticRuntimePlugin("non-proxy-rt", plugins.SecretTransportProxy),
	}
	reg := buildSyntheticRegistry(t, nonProxy)
	nonProxy.transport = plugins.SecretTransportMode("direct")
	inv := InvocationContext{Registry: reg}

	cfg := codebox.Config{
		WorkspaceDir: projectDir,
		Isolation:    codebox.IsolationFull,
		NetworkMode:  codebox.NetworkModeStrict,
	}
	disp, host, err := buildCoreLaunchDispatcher(
		context.Background(),
		inv,
		cfg,
		"non-proxy-rt",
		"start",
		"cb-test",
		"test",
		projectDir,
		true,
		codebox.ManagedOverlay{},
		nil,
		false,
	)
	if err == nil || disp != nil || host != nil {
		t.Fatalf("buildCoreLaunchDispatcher(non-proxy) = (%v, %v, %v), want fail-closed error", disp, host, err)
	}
	if !strings.Contains(err.Error(), "unsupported secret transport") || !strings.Contains(err.Error(), string(plugins.SecretTransportProxy)) {
		t.Fatalf("error %q must reject unsupported secret transport and name proxy", err.Error())
	}
	if nonProxy.openCalls != 0 || len(nonProxy.started) != 0 {
		t.Fatalf("non-proxy runtime must never be opened or started: openCalls=%d started=%v", nonProxy.openCalls, nonProxy.started)
	}
}

func TestAuthRemoveRevokesLiveWithoutBlocking(t *testing.T) {
	setupTestEnv(t)
	fsStore, err := codebox.ConsentFileStoreAt("")
	if err != nil {
		t.Fatal(err)
	}
	if err := fsStore.Put(context.Background(), codebox.CredentialOpenAICompatible, "secret-value"); err != nil {
		t.Fatal(err)
	}

	msbRT := newSyntheticRuntimePlugin(string(codebox.RuntimeMicrosandbox), plugins.SecretTransportProxy)
	msbRT.running = map[string]bool{"cb-running-proj": true}
	msbRT.revokeResult = plugins.RevokeResult{
		LiveRevoked: []string{"cb-running-proj"},
		RevokedEnvs: []string{"OPENAI_COMPATIBLE_API_KEY"},
	}

	inv := InvocationContext{
		Registry:      buildSyntheticRegistry(t, msbRT),
		ExplicitStore: "file",
		Fallback:      true,
	}
	var code int
	out := captureStdout(t, func() {
		code, err = authRemoveCmdWithInvocation(inv, []string{"openai-compatible"})
	})
	if code != 0 || err != nil {
		t.Fatalf("authRemove with running sandbox = (%d, %v), want (0, nil)", code, err)
	}
	if len(msbRT.revokeLiveCalls) != 1 {
		t.Fatalf("expected 1 live revoke call on running sandbox, got %d", len(msbRT.revokeLiveCalls))
	}
	if !strings.Contains(out, "cb-running-proj") || !strings.Contains(out, "OPENAI_COMPATIBLE_API_KEY") {
		t.Fatalf("authRemove output missing live revocation report: %q", out)
	}
	if _, gerr := fsStore.Get(context.Background(), codebox.CredentialOpenAICompatible); !codebox.IsCredentialNotFound(gerr) {
		t.Fatalf("credential must be removed from host store, got err=%v", gerr)
	}
}

func TestRetiredRuntimeFlagsRejectedAsUnknown(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	setupTestEnv(t)

	cases := [][]string{
		{"--agent-vm"},
		{"start", "--agent-vm"},
		{"--acknowledge-guest-credentials"},
		{"start", "--runtime", "microsandbox", "--acknowledge-guest-credentials"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, err := run(args)
			if code != 2 || err == nil {
				t.Fatalf("run(%v) = (%d, %v), want exit code 2 and error", args, code, err)
			}
			if !strings.Contains(err.Error(), "Unknown argument:") {
				t.Fatalf("run(%v) error = %q, want unknown argument error", args, err.Error())
			}
		})
	}
}
