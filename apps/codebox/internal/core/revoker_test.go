package core

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/etalab-ia/codebox/packages/plugins"
)

type stubRevokeRuntime struct {
	id        string
	transport plugins.SecretTransportMode
	calls     []plugins.RevokeRequest
	result    plugins.RevokeResult
	err       error
}

func (s *stubRevokeRuntime) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: s.id, DisplayName: s.id}
}

func (s *stubRevokeRuntime) Capabilities() plugins.RuntimeCapabilities {
	return plugins.RuntimeCapabilities{
		SecretTransport: s.transport,
		WorkspaceMode:   plugins.WorkspaceSealed,
	}
}

func (s *stubRevokeRuntime) ConfigFields() []plugins.FieldSpec             { return nil }
func (s *stubRevokeRuntime) CheckInstalled(context.Context) (bool, string) { return true, "" }
func (s *stubRevokeRuntime) GuestLoopbackURL(int) (string, error)          { return "", nil }
func (s *stubRevokeRuntime) Open(plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	return nil, errors.New("not implemented")
}
func (s *stubRevokeRuntime) RunningInstances(context.Context) ([]string, error) { return nil, nil }
func (s *stubRevokeRuntime) StopInstance(context.Context, string) error         { return nil }

func (s *stubRevokeRuntime) RevokeCredential(_ context.Context, req plugins.RevokeRequest) (plugins.RevokeResult, error) {
	s.calls = append(s.calls, req)
	if s.err != nil {
		return plugins.RevokeResult{}, s.err
	}
	return s.result, nil
}

func TestRevokeInstanceBindingRoutesToProxyRuntimes(t *testing.T) {
	reg := plugins.NewRegistry()
	proxyRT := &stubRevokeRuntime{
		id:        "proxy-rt",
		transport: plugins.SecretTransportProxy,
		result:    plugins.RevokeResult{LiveRevoked: []string{"cb-demo"}, RevokedEnvs: []string{"GITHUB_TOKEN"}},
	}
	otherRT := &stubRevokeRuntime{
		id:        "other-rt",
		transport: plugins.SecretTransportProxy,
	}
	if err := reg.RegisterRuntime(proxyRT); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterRuntime(otherRT); err != nil {
		t.Fatal(err)
	}

	revoked, live, err := RevokeInstanceBinding(context.Background(), reg, "cb-demo", plugins.CredentialKind("github"), "GITHUB_TOKEN")
	if err != nil {
		t.Fatalf("RevokeInstanceBinding: %v", err)
	}
	if !revoked || !live {
		t.Fatalf("got (revoked=%v, live=%v), want (true, true)", revoked, live)
	}
	if len(proxyRT.calls) != 1 || len(otherRT.calls) != 1 {
		t.Fatalf("runtime calls = (proxy:%d, other:%d), want (1, 1)", len(proxyRT.calls), len(otherRT.calls))
	}
	got := proxyRT.calls[0]
	if got.Instance != "cb-demo" || got.Kind != plugins.CredentialKind("github") || !reflect.DeepEqual(got.GuestEnvs, []string{"GITHUB_TOKEN"}) || got.DryRun {
		t.Fatalf("unexpected revoke request = %+v", got)
	}
}

func TestRevokerRevokesLiveRunningProxyInstanceWithoutBlocking(t *testing.T) {
	reg := plugins.NewRegistry()
	proxyRT := &stubRevokeRuntime{
		id:        "microsandbox",
		transport: plugins.SecretTransportProxy,
		result: plugins.RevokeResult{
			LiveRevoked:        []string{"cb-running"},
			RevokedEnvs:        []string{"GITHUB_TOKEN"},
			PlaceholderDangles: true,
		},
	}
	if err := reg.RegisterRuntime(proxyRT); err != nil {
		t.Fatal(err)
	}

	revoker := Revoker{Registry: reg, StateDir: t.TempDir()}
	rep, err := revoker.Revoke(context.Background(), plugins.RevokeRequest{
		Entry: "github",
		Store: "keychain",
	})
	if err != nil {
		t.Fatalf("Revoke() on running proxy runtime must not block or fail, got: %v", err)
	}
	if len(proxyRT.calls) != 2 || !proxyRT.calls[0].DryRun || proxyRT.calls[1].DryRun {
		t.Fatalf("expected [dry-run, live] calls, got %+v", proxyRT.calls)
	}
	if !reflect.DeepEqual(rep.LiveRevoked, []string{"cb-running"}) || !rep.PlaceholderDangles {
		t.Fatalf("unexpected revoke report: %+v", rep)
	}
}

func TestRevokeInstanceBindingPropagatesLookupErrorAndValidatesArgs(t *testing.T) {
	ctx := context.Background()
	if _, _, err := RevokeInstanceBinding(ctx, nil, "cb-demo", plugins.CredentialKind("github"), "GITHUB_TOKEN"); err == nil {
		t.Fatal("nil registry must fail")
	}
	reg := plugins.NewRegistry()
	if _, _, err := RevokeInstanceBinding(ctx, reg, "", plugins.CredentialKind("github"), "GITHUB_TOKEN"); err == nil {
		t.Fatal("empty instance must fail")
	}
	if _, _, err := RevokeInstanceBinding(ctx, reg, "cb-demo", plugins.CredentialKind("github"), ""); err == nil {
		t.Fatal("empty guestEnv must fail")
	}

	failing := &stubRevokeRuntime{
		id:        "proxy-fail",
		transport: plugins.SecretTransportProxy,
		err:       plugins.ErrRuntimeLookupFailed,
	}
	if err := reg.RegisterRuntime(failing); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RevokeInstanceBinding(ctx, reg, "cb-demo", plugins.CredentialKind("github"), "GITHUB_TOKEN"); !errors.Is(err, plugins.ErrRuntimeLookupFailed) {
		t.Fatalf("got err %v, want ErrRuntimeLookupFailed", err)
	}
}
