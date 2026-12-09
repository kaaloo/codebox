package core

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

type stubRevokeRuntime struct {
	id        string
	transport plugin.SecretTransportMode
	calls     []plugin.RevokeRequest
	result    plugin.RevokeResult
	err       error
}

func (s *stubRevokeRuntime) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{ID: s.id, DisplayName: s.id}
}

func (s *stubRevokeRuntime) Capabilities() plugin.RuntimeCapabilities {
	return plugin.RuntimeCapabilities{
		SecretTransport: s.transport,
		WorkspaceMode:   plugin.WorkspaceSealed,
	}
}

func (s *stubRevokeRuntime) ConfigFields() []plugin.FieldSpec              { return nil }
func (s *stubRevokeRuntime) CheckInstalled(context.Context) (bool, string) { return true, "" }
func (s *stubRevokeRuntime) GuestLoopbackURL(int) (string, error)          { return "", nil }
func (s *stubRevokeRuntime) Open(plugin.RuntimeOpenSpec) (plugin.RuntimeInstance, error) {
	return nil, errors.New("not implemented")
}
func (s *stubRevokeRuntime) RunningInstances(context.Context) ([]string, error) { return nil, nil }
func (s *stubRevokeRuntime) StopInstance(context.Context, string) error         { return nil }

func (s *stubRevokeRuntime) RevokeCredential(_ context.Context, req plugin.RevokeRequest) (plugin.RevokeResult, error) {
	s.calls = append(s.calls, req)
	if s.err != nil {
		return plugin.RevokeResult{}, s.err
	}
	return s.result, nil
}

func TestRevokeInstanceBindingRoutesOnlyToProxyRuntimes(t *testing.T) {
	reg := plugin.NewRegistry()
	proxyRT := &stubRevokeRuntime{
		id:        "proxy-rt",
		transport: plugin.SecretTransportProxy,
		result:    plugin.RevokeResult{LiveRevoked: []string{"cb-demo"}, RevokedEnvs: []string{"GITHUB_TOKEN"}},
	}
	plainRT := &stubRevokeRuntime{
		id:        "plain-rt",
		transport: plugin.SecretTransportPlaintext,
		err:       errors.New("plaintext runtime must not be called"),
	}
	if err := reg.RegisterRuntime(proxyRT); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterRuntime(plainRT); err != nil {
		t.Fatal(err)
	}

	revoked, live, err := RevokeInstanceBinding(context.Background(), reg, "cb-demo", plugin.CredentialKind("github"), "GITHUB_TOKEN")
	if err != nil {
		t.Fatalf("RevokeInstanceBinding: %v", err)
	}
	if !revoked || !live {
		t.Fatalf("got (revoked=%v, live=%v), want (true, true)", revoked, live)
	}
	if len(plainRT.calls) != 0 {
		t.Fatalf("plaintext runtime should be skipped, got calls %+v", plainRT.calls)
	}
	if len(proxyRT.calls) != 1 {
		t.Fatalf("proxy runtime calls = %d, want 1", len(proxyRT.calls))
	}
	got := proxyRT.calls[0]
	if got.Instance != "cb-demo" || got.Kind != plugin.CredentialKind("github") || !reflect.DeepEqual(got.GuestEnvs, []string{"GITHUB_TOKEN"}) || got.DryRun {
		t.Fatalf("unexpected revoke request = %+v", got)
	}
}

func TestRevokeInstanceBindingPropagatesLookupErrorAndValidatesArgs(t *testing.T) {
	ctx := context.Background()
	if _, _, err := RevokeInstanceBinding(ctx, nil, "cb-demo", plugin.CredentialKind("github"), "GITHUB_TOKEN"); err == nil {
		t.Fatal("nil registry must fail")
	}
	reg := plugin.NewRegistry()
	if _, _, err := RevokeInstanceBinding(ctx, reg, "", plugin.CredentialKind("github"), "GITHUB_TOKEN"); err == nil {
		t.Fatal("empty instance must fail")
	}
	if _, _, err := RevokeInstanceBinding(ctx, reg, "cb-demo", plugin.CredentialKind("github"), ""); err == nil {
		t.Fatal("empty guestEnv must fail")
	}

	failing := &stubRevokeRuntime{
		id:        "proxy-fail",
		transport: plugin.SecretTransportProxy,
		err:       plugin.ErrRuntimeLookupFailed,
	}
	if err := reg.RegisterRuntime(failing); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RevokeInstanceBinding(ctx, reg, "cb-demo", plugin.CredentialKind("github"), "GITHUB_TOKEN"); !errors.Is(err, plugin.ErrRuntimeLookupFailed) {
		t.Fatalf("got err %v, want ErrRuntimeLookupFailed", err)
	}
}
