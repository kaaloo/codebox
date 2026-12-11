package wincred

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

func TestWinCredPluginRegistrationAndPlatformFiltering(t *testing.T) {
	t.Parallel()

	p := New()
	regWin := plugins.NewRegistry(plugins.WithGOOS("windows"))
	if err := regWin.RegisterCredentialStore(p); err != nil {
		t.Fatalf("RegisterCredentialStore: %v", err)
	}
	if _, err := regWin.CredentialStore(PluginID); err != nil {
		t.Fatalf("CredentialStore on windows: %v", err)
	}
	if p.Priority() != plugins.StorePriorityNative || !p.Capabilities().Native || p.Capabilities().RequiresConsent {
		t.Fatalf("unexpected priority/capabilities: %d %+v", p.Priority(), p.Capabilities())
	}

	regLinux := plugins.NewRegistry(plugins.WithGOOS("linux"))
	if err := regLinux.RegisterCredentialStore(p); err != nil {
		t.Fatalf("RegisterCredentialStore on linux: %v", err)
	}
	if _, err := regLinux.CredentialStore(PluginID); err == nil {
		t.Fatal("wincred plugin unexpectedly supported on linux")
	}
}

func TestWinCredPutTransportAndPowerShellInjectionDefense(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{onRun: func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{}, nil
	}}
	s, err := (&Plugin{Runner: f}).Open(nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	const secret = "sk-wincred-secret"
	if err := s.Put(context.Background(), "openai-compatible:api.openai.com", secret); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if len(f.calls) != 1 || !strings.HasPrefix(f.calls[0], "powershell -NoProfile -NonInteractive -Command ") {
		t.Fatalf("calls = %v", f.calls)
	}
	if !strings.Contains(f.calls[0], "$op = 'put'; $target = 'codebox/openai-compatible:api.openai.com'") {
		t.Fatalf("script missing op/target: %s", f.calls[0])
	}
	if strings.Contains(f.calls[0], secret) {
		t.Fatalf("secret leaked into argv: %s", f.calls[0])
	}
	if len(f.stdins) != 1 || f.stdins[0] != secret+"\n" {
		t.Fatalf("stdin = %q, want %q", f.stdins, secret+"\n")
	}

	// Single-quote injection in kind and multiline secret must fail before launching powershell.
	f.calls = nil
	if err := s.Put(context.Background(), "openai'; Start-Process calc; #", "ok"); err == nil {
		t.Fatal("Put accepted PowerShell quote injection in kind")
	}
	const multiline = "line1-secret\nline2"
	err = s.Put(context.Background(), "openai-compatible", multiline)
	if err == nil {
		t.Fatal("Put accepted multiline secret for ReadLine")
	}
	if strings.Contains(err.Error(), "line1-secret") {
		t.Fatalf("error leaked rejected secret: %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("rejected inputs executed runner: %v", f.calls)
	}
}

func TestWinCredGetRemoveVerifyAndErrorMapping(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := &fakeRunner{}
	s := &Store{Runner: f}
	var se *plugins.StoreError

	// Get trims CRLF.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{Stdout: "sk-win\r\n"}, nil
	}
	v, err := s.Get(ctx, "mistral")
	if err != nil || v != "sk-win" {
		t.Fatalf("Get = (%q, %v), want sk-win", v, err)
	}

	// Get exit 1 -> ErrCredentialNotFound.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 1}, nil
	}
	if _, err := s.Get(ctx, "mistral"); !errors.Is(err, plugins.ErrCredentialNotFound) {
		t.Fatalf("Get not found = %v, want ErrCredentialNotFound", err)
	}

	// Remove exit 1 -> ErrCredentialNotFound.
	if err := s.Remove(ctx, "mistral"); !errors.Is(err, plugins.ErrCredentialNotFound) {
		t.Fatalf("Remove not found = %v, want ErrCredentialNotFound", err)
	}

	// Verify exit 0 -> healthy; exit 3 -> corrupt.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 0}, nil
	}
	if err := s.Verify(ctx); err != nil {
		t.Fatalf("Verify healthy = %v", err)
	}
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 3}, nil
	}
	if err := s.Verify(ctx); !errors.As(err, &se) || se.State != plugins.StoreStateCorrupt {
		t.Fatalf("Verify unexpected sentinel = %v, want corrupt StoreError", err)
	}

	// CredWriteW failure (exit 2) -> denied.
	f.onRun = func(string, []string, string) (storeutil.ExecResult, error) {
		return storeutil.ExecResult{ExitCode: 2}, nil
	}
	if err := s.Put(ctx, "mistral", "v1"); !errors.As(err, &se) || se.State != plugins.StoreStateDenied {
		t.Fatalf("Put CredWriteW failure = %v, want denied StoreError", err)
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
		if meta.DisplayName != "Windows Credential Manager" {
			t.Errorf("DisplayName = %q, want English", meta.DisplayName)
		}
		if !strings.Contains(meta.Description, "Native encrypted storage in Windows Credential Manager") {
			t.Errorf("Description = %q, want English", meta.Description)
		}
		if fields := p.ConfigFields(); len(fields) != 0 {
			t.Errorf("ConfigFields() = %+v, want empty", fields)
		}
	})

	t.Run("fr", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)

		meta := p.Meta()
		if meta.DisplayName != "Windows Credential Manager" {
			t.Errorf("DisplayName = %q, want French", meta.DisplayName)
		}
		if !strings.Contains(meta.Description, "Stockage chiffré natif dans Windows Credential Manager") {
			t.Errorf("Description = %q, want French", meta.Description)
		}
		if fields := p.ConfigFields(); len(fields) != 0 {
			t.Errorf("ConfigFields() = %+v, want empty", fields)
		}
	})
}
