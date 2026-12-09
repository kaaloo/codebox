package codebox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

func projectSecretTestRuntime(t *testing.T, inst plugin.RuntimeInstance) *SealedGuestHost {
	t.Helper()
	var rt *fakeGuestRuntime
	if fg, ok := inst.(*fakeGuestRuntime); ok {
		rt = fg
	} else {
		rt = &fakeGuestRuntime{}
	}
	m := newTestSealedGuestHost(t, rt)
	if inst != nil {
		m.BindInstance(inst)
	}
	store := newProjectSecretFakeStore()
	s := projectSecretFixture(t, m.cfg.WorkspaceDir, m.StateDir, store)
	m.ProjectSecrets = s
	return m
}

func approveForTest(t *testing.T, m *SealedGuestHost, name, guestEnv string) {
	t.Helper()
	if err := SetProjectSecretActiveProfile(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace(), "development"); err != nil {
		t.Fatal(err)
	}
	if err := ApproveProjectSecretBinding(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace(), ProjectSecretBinding{
		Profile: "development", Component: ".env", Name: name,
		GuestEnv: guestEnv, Destinations: []string{"api.example.com"},
	}); err != nil {
		t.Fatal(err)
	}
}

func revokeForTest(t *testing.T, m *SealedGuestHost, name string) {
	t.Helper()
	removed, err := RevokeProjectSecretBinding(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace(), "development", ".env", name)
	if err != nil || !removed {
		t.Fatalf("revoke: %v, %v", removed, err)
	}
}

func TestAppliedInventoryIsRecordedAndRevokedOnSync(t *testing.T) {
	m, client := newGuestFSRuntimeWithStore(t)
	importProjectSecrets(t, m.ProjectSecrets, "development", ".env", map[string]string{"API_KEY": "project-value"})
	approveForTest(t, m, "API_KEY", "JC_API_KEY")

	if err := m.syncProjectSecretDelivery(context.Background(), mustResolveProjectBindings(t, m)); err != nil {
		t.Fatal(err)
	}
	applied, err := ReadProjectSecretApplied(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace())
	if err != nil || len(applied.Envs) != 1 || applied.Envs[0] != "JC_API_KEY" {
		t.Fatalf("syncProjectSecretDelivery must record the applied guest variable, got %+v (%v)", applied, err)
	}

	revokeForTest(t, m, "API_KEY")
	bindings := mustResolveProjectBindings(t, m)
	if len(bindings) != 1 {
		t.Fatalf("the revoked binding must leave the desired set: %+v", bindings)
	}
	if err := m.syncProjectSecretDelivery(context.Background(), bindings); err != nil {
		t.Fatal(err)
	}
	if _, ok := client.files[msbGuestWorkspace+"/.env"]; ok {
		t.Fatal("the revoked approval's guest file must be removed")
	}
	after, err := ReadProjectSecretApplied(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace())
	if err != nil || len(after.Envs) != 0 || len(after.Files) != 0 {
		t.Fatalf("inventory after revocation must be empty, got %+v (%v)", after, err)
	}
}

func TestInstanceStateWriteDoesNotClobberTheAppliedInventory(t *testing.T) {
	m, _ := newGuestFSRuntimeWithStore(t)
	importProjectSecrets(t, m.ProjectSecrets, "development", ".env", map[string]string{"API_KEY": "project-value"})
	approveForTest(t, m, "API_KEY", "JC_API_KEY")
	bindings := mustResolveProjectBindings(t, m)
	if err := m.syncProjectSecretDelivery(context.Background(), bindings); err != nil {
		t.Fatal(err)
	}
	applied, err := ReadProjectSecretApplied(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace())
	if err != nil || len(applied.Files) != 1 || len(applied.Envs) != 1 {
		t.Fatalf("inventory after the first apply: %+v, %v", applied, err)
	}

	writeStoredInstanceMetadataForTest(t, m.StateDir, m.InstanceName(), storedInstanceMetadata{})
	after, err := ReadProjectSecretApplied(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace())
	if err != nil || len(after.Files) != len(applied.Files) || len(after.Envs) != len(applied.Envs) {
		t.Fatalf("the inventory must be independent of the instance state: %+v, %v", after, err)
	}
}

func TestUnresolvableProjectScopeDoesNotSilentlyDropBindings(t *testing.T) {
	m, _ := newGuestFSRuntimeWithStore(t)
	importProjectSecrets(t, m.ProjectSecrets, "development", ".env", map[string]string{"API_KEY": "project-value"})
	approveForTest(t, m, "API_KEY", "JC_API_KEY")
	if err := m.syncProjectSecretDelivery(context.Background(), mustResolveProjectBindings(t, m)); err != nil {
		t.Fatal(err)
	}
	m.ProjectSecrets = nil
	m.cfg.WorkspaceDir = m.cfg.WorkspaceDir + "/gone"
	if err := m.syncProjectSecretDelivery(context.Background(), nil); err == nil {
		t.Fatal("an unresolvable configured project must be an error, not an empty apply")
	}
}

func TestAppliedInventoryMatchesTheGuest(t *testing.T) {
	m, client := newGuestFSRuntimeWithStore(t)
	importProjectSecrets(t, m.ProjectSecrets, "development", ".env", map[string]string{"KEY_A": "a"})
	importProjectSecrets(t, m.ProjectSecrets, "development", "apps/api/.env", map[string]string{"KEY_B": "b"})
	approveForTest(t, m, "KEY_A", "JC_KEY_A")
	if err := SetProjectSecretActiveProfile(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace(), "development"); err != nil {
		t.Fatal(err)
	}
	if err := ApproveProjectSecretBinding(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace(), ProjectSecretBinding{
		Profile: "development", Component: "apps/api/.env", Name: "KEY_B",
		GuestEnv: "JC_APPS_API_KEY_B", Destinations: []string{"api.example.com"},
	}); err != nil {
		t.Fatal(err)
	}
	bindings := mustResolveProjectBindings(t, m)
	if err := m.syncProjectSecretDelivery(context.Background(), bindings); err != nil {
		t.Fatal(err)
	}
	applied, err := ReadProjectSecretApplied(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace())
	if err != nil {
		t.Fatal(err)
	}
	if len(applied.Files) != 2 || len(applied.Envs) != 2 {
		t.Fatalf("inventory: %+v", applied)
	}
	for _, guestPath := range applied.Files {
		if _, ok := client.files[guestPath]; !ok {
			t.Fatalf("recorded file %s is not in the guest", guestPath)
		}
	}
	if err := m.syncProjectSecretDelivery(context.Background(), bindings); err != nil {
		t.Fatal(err)
	}
	again, err := ReadProjectSecretApplied(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace())
	if err != nil || len(again.Files) != len(applied.Files) || strings.Join(again.Files, ",") != strings.Join(applied.Files, ",") {
		t.Fatalf("inventory changed on a no-op apply: %+v, %v", again, err)
	}
}

func TestAppliedInventoryRecordValidation(t *testing.T) {
	state := t.TempDir()
	if err := WriteProjectSecretApplied(DefaultFS, state, "ns", ProjectSecretApplied{
		Envs:  []string{"JC_API_KEY"},
		Files: []string{msbGuestWorkspace + "/.env"},
	}); err != nil {
		t.Fatal(err)
	}
	copied, err := ReadProjectSecretApplied(DefaultFS, state, "ns")
	if err != nil {
		t.Fatal(err)
	}
	if len(copied.Files) != 1 {
		t.Fatalf("fixture: %+v", copied)
	}
	if err := os.MkdirAll(filepath.Dir(ProjectSecretAppliedPath(state, "other-ns")), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ProjectSecretAppliedPath(state, "ns"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ProjectSecretAppliedPath(state, "other-ns"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProjectSecretApplied(DefaultFS, state, "other-ns"); err == nil {
		t.Fatal("a foreign inventory must be refused")
	}
	if err := WriteProjectSecretApplied(DefaultFS, state, "ns", ProjectSecretApplied{Files: []string{"/etc/passwd"}}); err == nil {
		t.Fatal("a path outside the guest workspace must be refused")
	}
	if err := WriteProjectSecretApplied(DefaultFS, state, "ns", ProjectSecretApplied{Envs: []string{OpenAICompatibleAPIKeyEnv}}); err == nil {
		t.Fatal("a reserved guest variable must be refused")
	}
}

func newGuestFSRuntimeWithStore(t *testing.T) (*SealedGuestHost, *guestFSClient) {
	t.Helper()
	m, client := newGuestFSRuntime(t, nil)
	store := newProjectSecretFakeStore()
	s := projectSecretFixture(t, m.cfg.WorkspaceDir, m.StateDir, store)
	m.ProjectSecrets = s
	return m, client
}

func mustResolveProjectBindings(t *testing.T, m *SealedGuestHost) []resolvedBinding {
	t.Helper()
	m.cfg.APIKey = ""
	m.credentialRead = stubReader("stored")
	bindings, err := m.resolveBindings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return bindings
}
