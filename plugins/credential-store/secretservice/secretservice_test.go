package secretservice

import (
	"context"
	"errors"
	"io"
	"os/exec"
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

func TestSecretServicePluginRegistrationAndPlatformFiltering(t *testing.T) {
	t.Parallel()

	p := New()
	regLinux := plugins.NewRegistry(plugins.WithGOOS("linux"))
	if err := regLinux.RegisterCredentialStore(p); err != nil {
		t.Fatalf("RegisterCredentialStore: %v", err)
	}
	if _, err := regLinux.CredentialStore(PluginID); err != nil {
		t.Fatalf("CredentialStore on linux: %v", err)
	}
	if p.Priority() != plugins.StorePriorityNative || !p.Capabilities().Native || p.Capabilities().RequiresConsent {
		t.Fatalf("unexpected priority/capabilities: %d %+v", p.Priority(), p.Capabilities())
	}

	regDarwin := plugins.NewRegistry(plugins.WithGOOS("darwin"))
	if err := regDarwin.RegisterCredentialStore(p); err != nil {
		t.Fatalf("RegisterCredentialStore on darwin: %v", err)
	}
	if _, err := regDarwin.CredentialStore(PluginID); err == nil {
		t.Fatal("secret-service plugin unexpectedly supported on darwin")
	}
}

func TestSecretServicePutKeepsSecretOutOfArgv(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{onRun: func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{}, nil
	}}
	s, err := (&Plugin{Runner: f}).Open(nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	const secret = "sk-secret-value-456"
	if err := s.Put(context.Background(), "openai-compatible", secret); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if len(f.calls) != 1 || f.calls[0] != "secret-tool store --label codebox/openai-compatible service codebox/openai-compatible" {
		t.Fatalf("calls = %v", f.calls)
	}
	if strings.Contains(f.calls[0], secret) {
		t.Fatalf("secret leaked into argv: %s", f.calls[0])
	}
	if len(f.stdins) != 1 || f.stdins[0] != secret {
		t.Fatalf("stdin = %q, want %q", f.stdins, secret)
	}
}

func TestSecretServiceErrorStatesAndHints(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := &fakeRunner{}
	s := &Store{Runner: f}
	var se *plugins.StoreError

	// Missing item: non-zero exit + empty stderr -> ErrCredentialNotFound.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 1}, nil
	}
	if _, err := s.Get(ctx, "openai-compatible"); !errors.Is(err, plugins.ErrCredentialNotFound) {
		t.Fatalf("Get missing = %v, want ErrCredentialNotFound", err)
	}
	if err := s.Verify(ctx); err != nil {
		t.Fatalf("Verify reachable = %v, want nil", err)
	}

	// Locked collection -> StoreStateLocked.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 1, Stderr: "secret-tool: Failed to unlock the collection\n"}, nil
	}
	if _, err := s.Get(ctx, "openai-compatible"); !errors.As(err, &se) || se.State != plugins.StoreStateLocked {
		t.Fatalf("Get locked = %v, want locked StoreError", err)
	}
	if err := s.Verify(ctx); !errors.As(err, &se) || se.State != plugins.StoreStateLocked {
		t.Fatalf("Verify locked = %v, want locked StoreError", err)
	}

	// Permission denied -> StoreStateDenied.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 1, Stderr: "secret-tool: operation not permitted"}, nil
	}
	if _, err := s.Get(ctx, "openai-compatible"); !errors.As(err, &se) || se.State != plugins.StoreStateDenied {
		t.Fatalf("Get denied = %v, want denied StoreError", err)
	}

	// Missing secret-tool binary -> StoreStateUnavailable with install hint.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{}, &exec.Error{Name: "secret-tool", Err: exec.ErrNotFound}
	}
	err := s.Verify(ctx)
	if !errors.As(err, &se) || se.State != plugins.StoreStateUnavailable {
		t.Fatalf("Verify missing tool = %v, want unavailable StoreError", err)
	}
	if !errors.Is(err, exec.ErrNotFound) || !strings.Contains(err.Error(), "libsecret-tools") {
		t.Fatalf("Verify missing tool missing hint/wrapped err: %v", err)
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
		if meta.DisplayName != "Linux Secret Service (libsecret)" {
			t.Errorf("DisplayName = %q, want English", meta.DisplayName)
		}
		if !strings.Contains(meta.Description, "Native encrypted storage via D-Bus Secret Service") {
			t.Errorf("Description = %q, want English", meta.Description)
		}
		if fields := p.ConfigFields(); len(fields) != 0 {
			t.Errorf("ConfigFields() = %+v, want empty", fields)
		}
	})

	t.Run("fr", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		meta := p.Meta()
		if meta.DisplayName != "Secret Service Linux (libsecret)" {
			t.Errorf("DisplayName = %q, want French", meta.DisplayName)
		}
		if !strings.Contains(meta.Description, "Stockage chiffré natif via D-Bus Secret Service") {
			t.Errorf("Description = %q, want French", meta.Description)
		}
		if fields := p.ConfigFields(); len(fields) != 0 {
			t.Errorf("ConfigFields() = %+v, want empty", fields)
		}
	})
}
