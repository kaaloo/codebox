package codebox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A binding approved for another profile than the active one is a STRUCTURAL
// mismatch: no amount of waiting or retrying repairs it, because the approval
// names a profile the project is no longer using. ResolveProxyBindings must
// classify it as fatalErr (never transientErr), while keeping a missing/locked
// host credential store classified as transientErr (#204).

func crossProfileHost(t *testing.T) (*SealedGuestHost, *fakeGuestRuntime) {
	t.Helper()
	isolateHostState(t)
	client := &fakeGuestRuntime{exists: true, status: "running"}
	m := projectSecretTestRuntime(t, client)
	importProjectSecrets(t, m.ProjectSecrets, "development", ".env", map[string]string{"DUPE_KEY": "dev-value"})
	approveForTest(t, m, "DUPE_KEY", "JC_DUPE_KEY")
	if err := SetProjectSecretActiveProfile(DefaultFS, m.StateDir, m.ProjectSecrets.Namespace(), "staging"); err != nil {
		t.Fatal(err)
	}
	m.cfg.Isolation = IsolationFull
	return m, client
}

func TestStaleProfileStartFailsInsteadOfServingTheOldProfile(t *testing.T) {
	m, _ := crossProfileHost(t)

	_, _, transientErr, fatalErr := m.ResolveProxyBindings(context.Background())
	if fatalErr == nil {
		t.Fatalf("a binding approved for another profile must return fatalErr (got transientErr=%v)", transientErr)
	}
	if transientErr != nil {
		t.Fatalf("structural mismatch must not return transientErr: %v", transientErr)
	}
	if !strings.Contains(fatalErr.Error(), "development") || !strings.Contains(fatalErr.Error(), "staging") {
		t.Fatalf("the refusal must name both the binding's profile and the active one: %v", fatalErr)
	}
}

func TestTransientResolutionFailureIsClassifiedTransient(t *testing.T) {
	isolateHostState(t)
	client := &fakeGuestRuntime{exists: true, status: "running"}
	m := newTestSealedGuestHost(t, client)
	m.cfg.APIKey = ""
	m.cfg.CredentialRef = ""
	m.credentialRead = func(context.Context, CredentialKind, string) (string, string, error) {
		return "", "", ErrCredentialNotFound
	}
	m.cfg.Isolation = IsolationFull

	_, _, transientErr, fatalErr := m.ResolveProxyBindings(context.Background())
	if fatalErr != nil {
		t.Fatalf("a transient resolution failure must not return fatalErr: %v", fatalErr)
	}
	if transientErr == nil || !errors.Is(transientErr, ErrCredentialNotFound) {
		t.Fatalf("transientErr = %v, want ErrCredentialNotFound", transientErr)
	}
}

func TestApprovedProjectSecretWithMissingValueFailsStructurally(t *testing.T) {
	isolateHostState(t)
	client := &fakeGuestRuntime{exists: true, status: "running"}
	m := newTestSealedGuestHost(t, client)
	store := newProjectSecretFakeStore()
	m.ProjectSecrets = projectSecretFixture(t, m.cfg.WorkspaceDir, m.StateDir, store)
	importProjectSecrets(t, m.ProjectSecrets, "development", ".env", map[string]string{"DUPE_KEY": "value"})
	approveForTest(t, m, "DUPE_KEY", "JC_DUPE_KEY")

	idx, err := m.ProjectSecrets.readIndex()
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Entries) == 0 {
		t.Fatal("the fixture must have indexed the imported value, or this test proves nothing")
	}
	for _, e := range idx.Entries {
		delete(store.values, CredentialKind(e.Reference))
	}
	if _, _, err := m.ProjectSecrets.Deliveries(context.Background()); err != nil {
		t.Fatalf("the binding must still resolve from the index for this test to reach the value read: %v", err)
	}

	_, _, transientErr, fatalErr := m.ResolveProxyBindings(context.Background())
	if fatalErr == nil || transientErr != nil {
		t.Fatalf("an approved project secret with no imported value must fail structurally, got transient=%v fatal=%v", transientErr, fatalErr)
	}
	if !errors.Is(fatalErr, ErrProjectSecretImportMissing) {
		t.Fatalf("the refusal must wrap ErrProjectSecretImportMissing, got: %v", fatalErr)
	}
}

func TestCorruptBindingMetadataFailsStructurally(t *testing.T) {
	isolateHostState(t)
	client := &fakeGuestRuntime{exists: true, status: "running"}
	m := projectSecretTestRuntime(t, client)
	path := ProjectSecretBindingsPath(m.StateDir, m.ProjectSecrets.Namespace())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schemaVersion":999,"bindings":[{"profile":"development"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProjectSecretBindings(DefaultFS, path, m.ProjectSecrets.Namespace()); err == nil {
		t.Fatal("the fixture must be rejected by ReadProjectSecretBindings for this test to mean anything")
	}

	_, _, transientErr, fatalErr := m.ResolveProxyBindings(context.Background())
	if fatalErr == nil || transientErr != nil {
		t.Fatalf("unreadable binding metadata is permanent and must fail structurally, got transient=%v fatal=%v", transientErr, fatalErr)
	}
}
