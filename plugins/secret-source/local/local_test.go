package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/plugins"
)

type memStore struct {
	kind   string
	values map[plugins.CredentialKind]string
	getErr error
}

func (m *memStore) Kind() string { return m.kind }
func (m *memStore) Put(_ context.Context, kind plugins.CredentialKind, val string) error {
	if m.values == nil {
		m.values = map[plugins.CredentialKind]string{}
	}
	m.values[kind] = val
	return nil
}
func (m *memStore) Get(_ context.Context, kind plugins.CredentialKind) (string, error) {
	if m.getErr != nil {
		return "", m.getErr
	}
	v, ok := m.values[kind]
	if !ok {
		return "", plugins.ErrCredentialNotFound
	}
	return v, nil
}
func (m *memStore) Remove(_ context.Context, kind plugins.CredentialKind) error {
	delete(m.values, kind)
	return nil
}
func (m *memStore) Verify(context.Context) error { return nil }
func (m *memStore) Generation(context.Context, plugins.CredentialKind) (string, error) {
	return "", nil
}

func writeTestIndex(t *testing.T, stateDir, namespace string, idx secretIndex) string {
	t.Helper()
	dir := filepath.Join(stateDir, "project-secrets", namespace)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(dir, "index.json")
	if err := os.WriteFile(indexPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return indexPath
}

func TestLocalSourcePluginRegistrationAndResolveHappyPath(t *testing.T) {
	t.Parallel()

	p := New()
	reg := plugins.NewRegistry()
	if err := reg.RegisterSecretSource(p); err != nil {
		t.Fatalf("RegisterSecretSource: %v", err)
	}
	if p.Capabilities().Remote {
		t.Fatal("local source reported Remote=true")
	}

	root := t.TempDir()
	stateDir := t.TempDir()
	_, ns, err := ProjectScope(root)
	if err != nil {
		t.Fatalf("ProjectScope: %v", err)
	}
	ref := "project-env-" + ns + "-0123456789abcdef0123456789abcdef"
	store := &memStore{
		kind: "file",
		values: map[plugins.CredentialKind]string{
			plugins.CredentialKind(ref): EncodeValue("line1\nline2-secret"),
		},
	}
	writeTestIndex(t, stateDir, ns, secretIndex{
		SchemaVersion: 1,
		Namespace:     ns,
		Store:         "file",
		Generation:    "fedcba9876543210fedcba9876543210",
		Entries: []indexEntry{
			{Profile: "development", Component: ".env", Name: "DB_PASS", Reference: ref},
		},
	})

	rawCfg, err := json.Marshal(Config{ProjectRoot: root, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	src, err := p.Open(context.Background(), rawCfg, store, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	id := plugins.ProjectSecretIdentity{Profile: "development", Component: ".env", Name: "DB_PASS"}
	got, err := src.ResolveProjectSecretValues(context.Background(), []plugins.ProjectSecretValueRequest{{Identity: id}})
	if err != nil {
		t.Fatalf("ResolveProjectSecretValues: %v", err)
	}
	v, ok := got[id]
	if !ok {
		t.Fatalf("missing resolved value for %s", id)
	}
	if v.Value != "line1\nline2-secret" || v.Source != "file" || v.Reference != ref {
		t.Fatalf("got = %+v", v)
	}
}

func TestLocalSourceFailsClosedOnMissingEntryWrongStoreSymlinkAndSanitizesErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	stateDir := t.TempDir()
	_, ns, err := ProjectScope(root)
	if err != nil {
		t.Fatal(err)
	}
	rawCfg, _ := json.Marshal(Config{ProjectRoot: root, StateDir: stateDir})
	id := plugins.ProjectSecretIdentity{Profile: "development", Component: ".env", Name: "API_TOKEN"}

	// 1. Missing index -> ErrProjectSecretImportMissing without creating directory.
	store := &memStore{kind: "file"}
	src, err := New().Open(ctx, rawCfg, store, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := src.ResolveProjectSecretValues(ctx, []plugins.ProjectSecretValueRequest{{Identity: id}}); !errors.Is(err, plugins.ErrProjectSecretImportMissing) {
		t.Fatalf("missing index err = %v, want ErrProjectSecretImportMissing", err)
	}
	if _, statErr := os.Lstat(filepath.Join(stateDir, "project-secrets", ns)); !os.IsNotExist(statErr) {
		t.Fatalf("resolve created state directory when index was absent: %v", statErr)
	}

	// 2. Entry in index but absent from host store -> ErrProjectSecretImportMissing (NOT ErrCredentialNotFound).
	ref := "project-env-" + ns + "-0123456789abcdef0123456789abcdef"
	writeTestIndex(t, stateDir, ns, secretIndex{
		SchemaVersion: 1,
		Namespace:     ns,
		Store:         "file",
		Generation:    "fedcba9876543210fedcba9876543210",
		Entries:       []indexEntry{{Profile: "development", Component: ".env", Name: "API_TOKEN", Reference: ref}},
	})
	_, err = src.ResolveProjectSecretValues(ctx, []plugins.ProjectSecretValueRequest{{Identity: id}})
	if !errors.Is(err, plugins.ErrProjectSecretImportMissing) {
		t.Fatalf("missing store entry err = %v, want ErrProjectSecretImportMissing", err)
	}
	if errors.Is(err, plugins.ErrCredentialNotFound) {
		t.Fatalf("missing store entry must not match ErrCredentialNotFound: %v", err)
	}

	// 3. Store backend mismatch fails closed.
	wrongStore := &memStore{kind: "keychain"}
	srcWrong, err := New().Open(ctx, rawCfg, wrongStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcWrong.ResolveProjectSecretValues(ctx, []plugins.ProjectSecretValueRequest{{Identity: id}}); err == nil {
		t.Fatal("store kind mismatch was not rejected")
	}

	// 4. Store error preserves locked state while redacting sensitive stderr.
	const leaked = "raw-rejected-secret-bytes"
	store.getErr = &plugins.StoreError{
		Op:    "get",
		Kind:  "file",
		State: plugins.StoreStateLocked,
		Err:   errors.New("stderr containing " + leaked),
	}
	_, err = src.ResolveProjectSecretValues(ctx, []plugins.ProjectSecretValueRequest{{Identity: id}})
	var se *plugins.StoreError
	if !errors.As(err, &se) || se.State != plugins.StoreStateLocked {
		t.Fatalf("locked store error = %v, want locked StoreError", err)
	}
	if strings.Contains(err.Error(), leaked) {
		t.Fatalf("sanitized store error leaked sensitive stderr: %v", err)
	}

	// 5. Symlinked index.json is refused.
	indexPath := filepath.Join(stateDir, "project-secrets", ns, "index.json")
	victim := filepath.Join(t.TempDir(), "other.json")
	if err := os.WriteFile(victim, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(indexPath)
	if err := os.Symlink(victim, indexPath); err == nil {
		store.getErr = nil
		if _, err := src.ResolveProjectSecretValues(ctx, []plugins.ProjectSecretValueRequest{{Identity: id}}); err == nil {
			t.Fatal("symlinked index.json was followed")
		}
	}
}
