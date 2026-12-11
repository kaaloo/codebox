package keychain

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/storeutil"
)

type fakeRunner struct {
	calls  []string
	stdins []string
	onRun  func(name string, args []string, stdin string) (storeutil.ExecResult, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (storeutil.ExecResult, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	return f.onRun(name, args, "")
}

func (f *fakeRunner) RunStdin(_ context.Context, stdin io.Reader, name string, args ...string) (storeutil.ExecResult, error) {
	raw, err := io.ReadAll(stdin)
	if err != nil {
		return storeutil.ExecResult{}, err
	}
	f.stdins = append(f.stdins, string(raw))
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	return f.onRun(name, args, string(raw))
}

func TestKeychainPluginRegistrationAndPlatformFiltering(t *testing.T) {
	t.Parallel()

	p := New()
	regDarwin := plugins.NewRegistry(plugins.WithGOOS("darwin"))
	if err := regDarwin.RegisterCredentialStore(p); err != nil {
		t.Fatalf("RegisterCredentialStore: %v", err)
	}
	if _, err := regDarwin.CredentialStore(PluginID); err != nil {
		t.Fatalf("CredentialStore on darwin: %v", err)
	}
	if p.Priority() != plugins.StorePriorityNative || !p.Capabilities().Native || p.Capabilities().RequiresConsent {
		t.Fatalf("unexpected priority/capabilities: %d %+v", p.Priority(), p.Capabilities())
	}

	regLinux := plugins.NewRegistry(plugins.WithGOOS("linux"))
	if err := regLinux.RegisterCredentialStore(p); err != nil {
		t.Fatalf("RegisterCredentialStore on linux: %v", err)
	}
	if _, err := regLinux.CredentialStore(PluginID); err == nil {
		t.Fatal("keychain plugin unexpectedly supported on linux")
	}
}

func TestKeychainPutTransportAndInjectionDefense(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{onRun: func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 0}, nil
	}}
	s, err := (&Plugin{Runner: f}).Open(nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if err := s.Put(context.Background(), "openai-compatible:api.openai.com", "sk-secret-123"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if len(f.calls) != 1 || f.calls[0] != "security -i" {
		t.Fatalf("calls = %v, want [security -i]", f.calls)
	}
	if strings.Contains(f.calls[0], "sk-secret-123") {
		t.Fatalf("secret leaked into argv: %s", f.calls[0])
	}
	wantStdin := "add-generic-password -U -s codebox/openai-compatible:api.openai.com -a codebox -w sk-secret-123\n"
	if len(f.stdins) != 1 || f.stdins[0] != wantStdin {
		t.Fatalf("stdin = %q, want %q", f.stdins, wantStdin)
	}

	// Crafted kind and crafted values must be rejected without invoking security and without echoing secrets.
	f.calls = nil
	if err := s.Put(context.Background(), "openai\ndelete-generic-password", "sk-ok"); err == nil {
		t.Fatal("Put accepted newline in kind")
	}
	const badSecret = "secret-with-space and-cmd"
	err = s.Put(context.Background(), "openai-compatible", badSecret)
	if err == nil {
		t.Fatal("Put accepted whitespace in keychain secret")
	}
	if strings.Contains(err.Error(), "secret-with-space") {
		t.Fatalf("error leaked rejected secret: %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("rejected inputs still executed runner: %v", f.calls)
	}
}

func TestKeychainGetRemoveVerifyAndErrorMapping(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Get happy path.
	f := &fakeRunner{onRun: func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{Stdout: "sk-live\n"}, nil
	}}
	s := &Store{Runner: f}
	v, err := s.Get(ctx, "openai-compatible")
	if err != nil || v != "sk-live" {
		t.Fatalf("Get = (%q, %v), want sk-live", v, err)
	}

	// Get not found.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 44, Stderr: "security: The specified item could not be found in the keychain."}, nil
	}
	if _, err := s.Get(ctx, "openai-compatible"); !errors.Is(err, plugins.ErrCredentialNotFound) {
		t.Fatalf("Get not found = %v, want ErrCredentialNotFound", err)
	}

	// Get denied.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 51, Stderr: "user refused"}, nil
	}
	var se *plugins.StoreError
	if _, err := s.Get(ctx, "openai-compatible"); !errors.As(err, &se) || se.State != plugins.StoreStateDenied {
		t.Fatalf("Get denied = %v, want denied StoreError", err)
	}

	// Get locked keychain (headless SSH / locked login keychain) -> locked.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 36, Stderr: "security: SecKeychainSearchCopyNext: User interaction is not allowed."}, nil
	}
	if _, err := s.Get(ctx, "openai-compatible"); !errors.As(err, &se) || se.State != plugins.StoreStateLocked {
		t.Fatalf("Get locked = %v, want locked StoreError", err)
	}

	// Get empty value -> corrupt.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{Stdout: "\n"}, nil
	}
	if _, err := s.Get(ctx, "openai-compatible"); !errors.As(err, &se) || se.State != plugins.StoreStateCorrupt {
		t.Fatalf("Get empty = %v, want corrupt StoreError", err)
	}

	// Remove uses stdin.
	f.calls, f.stdins = nil, nil
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{}, nil
	}
	if err := s.Remove(ctx, "openai-compatible"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if len(f.stdins) != 1 || f.stdins[0] != "delete-generic-password -s codebox/openai-compatible\n" {
		t.Fatalf("Remove stdin = %q", f.stdins)
	}

	// Verify sentinel not-found -> healthy.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 44, Stderr: "could not be found"}, nil
	}
	if err := s.Verify(ctx); err != nil {
		t.Fatalf("Verify healthy = %v", err)
	}

	// Launch failure -> unavailable.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{}, errors.New("exec failed")
	}
	if err := s.Verify(ctx); !errors.As(err, &se) || se.State != plugins.StoreStateUnavailable {
		t.Fatalf("Verify launch error = %v, want unavailable StoreError", err)
	}
}

func TestI18nCatalogParityAndReferences(t *testing.T) {
	t.Parallel()

	i18ntest.AssertCatalogParity(t, localeFS)
	i18ntest.AssertKeysReferencedExist(t, ".", localeFS, i18ntest.KeyCheckOptions{CheckUnused: true})
}

func TestI18nMetaAndConfigFieldsLocalization(t *testing.T) {
	p := New()

	t.Run("en", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)

		meta := p.Meta()
		if meta.DisplayName != "macOS Keychain" {
			t.Errorf("DisplayName = %q, want English", meta.DisplayName)
		}
		if !strings.Contains(meta.Description, "Native encrypted storage in macOS Keychain") {
			t.Errorf("Description = %q, want English", meta.Description)
		}
		if fields := p.ConfigFields(); len(fields) != 0 {
			t.Errorf("ConfigFields() = %+v, want empty", fields)
		}
	})

	t.Run("fr", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		meta := p.Meta()
		if meta.DisplayName != "Trousseau macOS (Keychain)" {
			t.Errorf("DisplayName = %q, want French", meta.DisplayName)
		}
		if !strings.Contains(meta.Description, "trousseau d'accès macOS") {
			t.Errorf("Description = %q, want French", meta.Description)
		}
		if fields := p.ConfigFields(); len(fields) != 0 {
			t.Errorf("ConfigFields() = %+v, want empty", fields)
		}
	})
}
