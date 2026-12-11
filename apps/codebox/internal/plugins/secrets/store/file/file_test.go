package file

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/plugins"
)

func openStore(t *testing.T, cfg Config) plugins.CredentialStore {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New().Open(raw)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func TestPluginRegistrationMetadataAndCapabilities(t *testing.T) {
	t.Parallel()

	p := New()
	reg := plugins.NewRegistry()
	if err := reg.RegisterCredentialStore(p); err != nil {
		t.Fatalf("RegisterCredentialStore: %v", err)
	}
	if p.Priority() != plugins.StorePriorityFallback {
		t.Fatalf("Priority() = %d, want %d", p.Priority(), plugins.StorePriorityFallback)
	}
	caps := p.Capabilities()
	if caps.Native || !caps.RequiresConsent {
		t.Fatalf("Capabilities() = %+v, want Native=false RequiresConsent=true", caps)
	}
	if _, err := p.Open(json.RawMessage(`{"unknownField":true}`)); err == nil {
		t.Fatal("Open accepted unknown config field")
	}
}

func TestFileStoreConsentRequiredBeforeCreation(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "sub", "credentials.json")
	s := openStore(t, Config{Path: path, CreateOnConsent: false})

	if err := s.Put(context.Background(), "openai-compatible", "secret-1"); !errors.Is(err, plugins.ErrFileStoreNotConsented) {
		t.Fatalf("Put without consent = %v, want ErrFileStoreNotConsented", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("Put created store without consent: %v", err)
	}
	if _, err := os.Lstat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("Put created parent directory without consent: %v", err)
	}
	if err := s.Verify(context.Background()); !errors.Is(err, plugins.ErrFileStoreAbsent) {
		t.Fatalf("Verify on absent store = %v, want ErrFileStoreAbsent", err)
	}
	if err := s.Remove(context.Background(), "openai-compatible"); !errors.Is(err, plugins.ErrCredentialNotFound) {
		t.Fatalf("Remove on absent store = %v, want ErrCredentialNotFound", err)
	}
	if gen, err := s.Generation(context.Background(), "openai-compatible"); err != nil || gen != "" {
		t.Fatalf("Generation on absent store = (%q, %v), want (\"\", nil)", gen, err)
	}
}

func TestFileStoreConsentedLifecyclePermissionsAndGeneration(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sub", "credentials.json")
	s := openStore(t, Config{Path: path, CreateOnConsent: true})

	if err := s.Put(ctx, "openai-compatible", "v1"); err != nil {
		t.Fatalf("Put v1: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Lstat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("file mode = (%v, %v), want 0600", fi, err)
		}
		if fi, err := os.Lstat(filepath.Dir(path)); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("dir mode = (%v, %v), want 0700", fi, err)
		}
	}
	got, err := s.Get(ctx, "openai-compatible")
	if err != nil || got != "v1" {
		t.Fatalf("Get = (%q, %v), want v1", got, err)
	}
	if gen, err := s.Generation(ctx, "openai-compatible"); err != nil || gen != "1" {
		t.Fatalf("Generation after first Put = (%q, %v), want 1", gen, err)
	}

	// Rotate value and check monotonic generation bump.
	if err := s.Put(ctx, "openai-compatible", "v2"); err != nil {
		t.Fatalf("Put v2: %v", err)
	}
	got, err = s.Get(ctx, "openai-compatible")
	if err != nil || got != "v2" {
		t.Fatalf("Get after rotate = (%q, %v), want v2", got, err)
	}
	if gen, err := s.Generation(ctx, "openai-compatible"); err != nil || gen != "2" {
		t.Fatalf("Generation after second Put = (%q, %v), want 2", gen, err)
	}
	if err := s.Verify(ctx); err != nil {
		t.Fatalf("Verify healthy store: %v", err)
	}

	// Remove and confirm not-found.
	if err := s.Remove(ctx, "openai-compatible"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := s.Get(ctx, "openai-compatible"); !errors.Is(err, plugins.ErrCredentialNotFound) {
		t.Fatalf("Get after Remove = %v, want ErrCredentialNotFound", err)
	}
	if err := s.Remove(ctx, "openai-compatible"); !errors.Is(err, plugins.ErrCredentialNotFound) {
		t.Fatalf("second Remove = %v, want ErrCredentialNotFound", err)
	}
}

func TestFileStoreRefusesSymlinksAndTightensLoosePermissions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()

	// 1. Symlinked store file.
	target := filepath.Join(dir, "victim.json")
	if err := os.WriteFile(target, []byte(`{"schemaVersion":1,"credentials":{"openai-compatible":"keep"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(dir, "credentials.json")
	if err := os.Symlink(target, linkFile); err == nil {
		s := openStore(t, Config{Path: linkFile, CreateOnConsent: true})
		var se *plugins.StoreError
		if _, err := s.Get(ctx, "openai-compatible"); !errors.As(err, &se) || se.State != plugins.StoreStateCorrupt {
			t.Fatalf("Get through symlink = %v, want corrupt StoreError", err)
		}
		if err := s.Put(ctx, "openai-compatible", "overwrite"); !errors.As(err, &se) || se.State != plugins.StoreStateCorrupt {
			t.Fatalf("Put through symlink = %v, want corrupt StoreError", err)
		}
		raw, err := os.ReadFile(target)
		if err != nil || !strings.Contains(string(raw), "keep") {
			t.Fatalf("victim file was modified: %q, %v", raw, err)
		}
	}

	// 2. Symlinked parent directory.
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(dir, "linkdir")
	if err := os.Symlink(realDir, linkDir); err == nil {
		s := openStore(t, Config{Path: filepath.Join(linkDir, "credentials.json"), CreateOnConsent: true})
		if err := s.Put(ctx, "openai-compatible", "v1"); err == nil {
			t.Fatal("Put wrote through symlinked directory")
		}
		if _, err := s.Get(ctx, "openai-compatible"); err == nil {
			t.Fatal("Get read through symlinked directory")
		}
		if _, err := os.Lstat(filepath.Join(realDir, "credentials.json")); err == nil {
			t.Fatal("file created inside symlink target dir")
		}
	}

	// 3. Loose pre-existing permissions tightened to 0600 on write.
	loose := filepath.Join(dir, "loose.json")
	if err := os.WriteFile(loose, []byte(`{"schemaVersion":1,"credentials":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, Config{Path: loose, CreateOnConsent: true})
	if err := s.Put(ctx, "mistral", "v1"); err != nil {
		t.Fatalf("Put loose store: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Lstat(loose)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("loose store mode after Put = (%v, %v), want 0600", fi, err)
		}
	}
}

func TestFileStoreRejectsCorruptFutureSchemaAndInvalidKinds(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	corrupt := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, Config{Path: corrupt, CreateOnConsent: true})
	var se *plugins.StoreError
	if _, err := s.Get(ctx, "openai-compatible"); !errors.As(err, &se) || se.State != plugins.StoreStateCorrupt {
		t.Fatalf("Get corrupt = %v, want corrupt StoreError", err)
	}
	if err := s.Put(ctx, "openai-compatible", "v1"); !errors.As(err, &se) || se.State != plugins.StoreStateCorrupt {
		t.Fatalf("Put corrupt = %v, want corrupt StoreError", err)
	}

	future := filepath.Join(t.TempDir(), "future.json")
	if err := os.WriteFile(future, []byte(`{"schemaVersion":99,"credentials":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sf := openStore(t, Config{Path: future, CreateOnConsent: true})
	if _, err := sf.Get(ctx, "openai-compatible"); !errors.As(err, &se) || se.State != plugins.StoreStateCorrupt {
		t.Fatalf("Get future schema = %v, want corrupt StoreError", err)
	}

	valid := openStore(t, Config{Path: filepath.Join(t.TempDir(), "ok.json"), CreateOnConsent: true})
	if err := valid.Put(ctx, "bad kind", "v1"); err == nil {
		t.Fatal("Put accepted invalid credential kind")
	}
	if err := valid.Put(ctx, "openai-compatible", ""); err == nil {
		t.Fatal("Put accepted empty secret value")
	}
}
