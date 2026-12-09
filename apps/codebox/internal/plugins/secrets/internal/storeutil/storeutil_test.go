package storeutil

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

func TestServiceNameValidatesKind(t *testing.T) {
	t.Parallel()

	got, err := ServiceName("openai-compatible:api.openai.com")
	if err != nil || got != "codebox/openai-compatible:api.openai.com" {
		t.Fatalf("ServiceName = (%q, %v), want codebox/openai-compatible:api.openai.com", got, err)
	}
	for _, bad := range []plugin.CredentialKind{"", "bad'quote", "bad space", "bad\nline", "bad$var"} {
		if _, err := ServiceName(bad); err == nil {
			t.Errorf("ServiceName(%q) = nil, want error", bad)
		}
	}
}

func TestSecretValidationNeverEchoesSecret(t *testing.T) {
	t.Parallel()

	const rawSingle = "my-secret\nwith-newline"
	err := ValidateSingleLineSecret(rawSingle)
	if err == nil {
		t.Fatal("ValidateSingleLineSecret accepted newline")
	}
	if strings.Contains(err.Error(), "my-secret") {
		t.Fatalf("ValidateSingleLineSecret leaked secret in error: %v", err)
	}
	if err := ValidateSingleLineSecret(""); err == nil {
		t.Fatal("ValidateSingleLineSecret accepted empty value")
	}

	const rawKeychain = "my-secret'with-quote"
	err = ValidateKeychainSecret(rawKeychain)
	if err == nil {
		t.Fatal("ValidateKeychainSecret accepted single quote")
	}
	if strings.Contains(err.Error(), "my-secret") {
		t.Fatalf("ValidateKeychainSecret leaked secret in error: %v", err)
	}
	if err := ValidateKeychainSecret("sk-valid_token.123+/=:"); err != nil {
		t.Fatalf("ValidateKeychainSecret rejected valid token: %v", err)
	}
}

func TestDecodeStrictJSON(t *testing.T) {
	t.Parallel()

	type cfg struct {
		Path string `json:"path"`
	}
	var c cfg
	if err := DecodeStrictJSON(nil, &c); err != nil {
		t.Fatalf("empty input failed: %v", err)
	}
	if err := DecodeStrictJSON([]byte(`{"path":"/tmp/x"}`), &c); err != nil || c.Path != "/tmp/x" {
		t.Fatalf("valid input = (%+v, %v)", c, err)
	}
	if err := DecodeStrictJSON([]byte(`{"unknown":1}`), &c); err == nil {
		t.Fatal("unknown field was not rejected")
	}
	if err := DecodeStrictJSON([]byte(`{"path":"a"} {"path":"b"}`), &c); err == nil {
		t.Fatal("trailing JSON token was not rejected")
	}
}

func TestFileLockAcquireReleaseAndStaleReclaim(t *testing.T) {
	t.Parallel()

	lockPath := filepath.Join(t.TempDir(), "store.lock")
	lock := &FileLock{Path: lockPath, WaitTimeout: 200 * time.Millisecond, PollInterval: 10 * time.Millisecond}

	release, err := lock.Acquire()
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	// Second acquire while live PID holds lock must time out.
	lock2 := &FileLock{Path: lockPath, WaitTimeout: 80 * time.Millisecond, PollInterval: 10 * time.Millisecond}
	if _, err := lock2.Acquire(); err == nil {
		t.Fatal("second Acquire succeeded while lock was held")
	}
	release()

	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("lock file left behind after release: %v", err)
	}

	if runtime.GOOS != "windows" {
		// Write a lockfile owned by a definitely-dead PID (999999999).
		if err := os.WriteFile(lockPath, []byte("999999999 0 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		release2, err := lock.Acquire()
		if err != nil {
			t.Fatalf("Acquire stale lock: %v", err)
		}
		release2()
	}
}

func TestFileLockRefusesSymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "store.lock")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	lock := &FileLock{Path: link, WaitTimeout: 100 * time.Millisecond, PollInterval: 10 * time.Millisecond}
	if _, err := lock.Acquire(); err == nil {
		t.Fatal("Acquire followed a symlinked lockfile")
	}
}

func TestAtomicWriteOwnerOnlyAndRetry(t *testing.T) {
	t.Parallel()

	target := filepath.Join(t.TempDir(), "credentials.json")
	if err := AtomicWriteOwnerOnly(target, ".credentials.json.tmp-*", []byte(`{"ok":true}`)); err != nil {
		t.Fatalf("AtomicWriteOwnerOnly: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != `{"ok":true}` {
		t.Fatalf("read back = (%q, %v)", got, err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Lstat(target)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %o, want 0600", fi.Mode().Perm())
		}
	}

	attempts := 0
	transientErr := errors.New("busy")
	err = RetryFilesystemOperation(func() error {
		attempts++
		if attempts < 3 {
			return transientErr
		}
		return nil
	}, func(e error) bool { return errors.Is(e, transientErr) })
	if err != nil || attempts != 3 {
		t.Fatalf("RetryFilesystemOperation = (%v, attempts=%d), want (nil, 3)", err, attempts)
	}
}
