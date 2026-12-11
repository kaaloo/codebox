package microsandbox

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

type stubMSBClient struct {
	Client
	sandboxes map[string]SandboxInfo
}

func (s *stubMSBClient) Doctor(context.Context) (string, error) { return "doctor ok\n", nil }

func (s *stubMSBClient) Lookup(_ context.Context, name string) (SandboxInfo, bool, error) {
	sb, ok := s.sandboxes[name]
	return sb, ok, nil
}

func (s *stubMSBClient) Stop(_ context.Context, name string) error {
	if sb, ok := s.sandboxes[name]; ok {
		sb.Status = "stopped"
		s.sandboxes[name] = sb
	}
	return nil
}

func (s *stubMSBClient) Remove(_ context.Context, name string) error {
	delete(s.sandboxes, name)
	return nil
}

func TestI18nCatalogParityAndReferences(t *testing.T) {
	i18ntest.AssertCatalogParity(t, localeFS)
	i18ntest.AssertKeysReferencedExist(t, ".", localeFS, i18ntest.KeyCheckOptions{CheckUnused: true})
}

func TestI18nMetaConfigFieldsAndProgress(t *testing.T) {
	p := New()

	// English (default).
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	enMeta := p.Meta()
	if enMeta.DisplayName != "Microsandbox" {
		t.Fatalf("EN DisplayName = %q", enMeta.DisplayName)
	}
	if !strings.Contains(enMeta.Description, "Isolated microVM") {
		t.Fatalf("EN Description = %q", enMeta.Description)
	}

	enFields := p.ConfigFields()
	if len(enFields) != 4 {
		t.Fatalf("len(ConfigFields) = %d, want 4", len(enFields))
	}
	if enFields[0].Label != "Allocated CPUs" || enFields[1].Label != "Memory (MiB)" || enFields[2].Label != "Standard guest image" || enFields[3].Label != "Browser guest image" {
		t.Fatalf("unexpected EN ConfigFields labels: %+v", enFields)
	}

	enBar := captureStderr(t, func() {
		progress := &runtimeDownloadProgress{total: 2 << 20, enabled: true}
		_, _ = progress.Write(make([]byte, 1<<20))
		progress.finish()
	})
	if !strings.Contains(enBar, "\r  Downloading █████░░░░░ 1.0 MB / 2.0 MB") {
		t.Errorf("EN progress bar = %q", enBar)
	}

	enUnknown := captureStderr(t, func() {
		progress := &runtimeDownloadProgress{total: -1, enabled: true}
		_, _ = progress.Write(make([]byte, 1<<20))
		progress.finish()
	})
	if !strings.Contains(enUnknown, "\r  Downloading 1.0 MB") {
		t.Errorf("EN unknown-total progress = %q", enUnknown)
	}

	var enOut bytes.Buffer
	clientEN := &stubMSBClient{sandboxes: map[string]SandboxInfo{
		"demo": {Name: "demo", Status: "running"},
	}}
	pEN := New(WithClient(clientEN), WithOutput(&enOut, io.Discard))
	instEN, err := pEN.Open(plugins.RuntimeOpenSpec{InstanceName: "demo", StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open EN: %v", err)
	}
	if st, err := instEN.Status(context.Background()); err != nil || st != "demo: running" {
		t.Fatalf("EN Status = (%q, %v), want %q", st, err, "demo: running")
	}
	if err := instEN.Doctor(context.Background()); err != nil {
		t.Fatalf("EN Doctor: %v", err)
	}
	if err := pEN.StopInstance(context.Background(), "demo"); err != nil {
		t.Fatalf("EN StopInstance: %v", err)
	}
	if err := instEN.Clean(context.Background()); err != nil {
		t.Fatalf("EN Clean: %v", err)
	}
	for _, want := range []string{
		"Microsandbox runtime is ready.",
		"Stopping demo...",
		"Removing demo (sandbox and local state)...",
		"demo removed.",
	} {
		if !strings.Contains(enOut.String(), want) {
			t.Errorf("EN lifecycle output missing %q:\n%s", want, enOut.String())
		}
	}

	// French parity.
	i18ntest.UseLocale(t, i18n.LocaleFrench)
	frMeta := p.Meta()
	if frMeta.DisplayName != "Microsandbox" {
		t.Fatalf("FR DisplayName = %q", frMeta.DisplayName)
	}
	if !strings.Contains(frMeta.Description, "MicroVM isolée") {
		t.Fatalf("FR Description = %q", frMeta.Description)
	}

	frFields := p.ConfigFields()
	if frFields[0].Label != "CPU alloués" || frFields[1].Label != "Mémoire (Mio)" || frFields[2].Label != "Image invitée standard" || frFields[3].Label != "Image invitée navigateur" {
		t.Fatalf("unexpected FR ConfigFields labels: %+v", frFields)
	}

	frBar := captureStderr(t, func() {
		progress := &runtimeDownloadProgress{total: 2 << 20, enabled: true}
		_, _ = progress.Write(make([]byte, 1<<20))
		progress.finish()
	})
	if !strings.Contains(frBar, "\r  Téléchargement █████░░░░░ 1.0 Mo / 2.0 Mo") {
		t.Errorf("FR progress bar = %q", frBar)
	}

	frUnknown := captureStderr(t, func() {
		progress := &runtimeDownloadProgress{total: -1, enabled: true}
		_, _ = progress.Write(make([]byte, 1<<20))
		progress.finish()
	})
	if !strings.Contains(frUnknown, "\r  Téléchargement 1.0 Mo") {
		t.Errorf("FR unknown-total progress = %q", frUnknown)
	}

	var frOut bytes.Buffer
	clientFR := &stubMSBClient{sandboxes: map[string]SandboxInfo{
		"demo": {Name: "demo", Status: "running"},
	}}
	pFR := New(WithClient(clientFR), WithOutput(&frOut, io.Discard))
	instFR, err := pFR.Open(plugins.RuntimeOpenSpec{InstanceName: "demo", StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open FR: %v", err)
	}
	if st, err := instFR.Status(context.Background()); err != nil || st != "demo : running" {
		t.Fatalf("FR Status = (%q, %v), want %q", st, err, "demo : running")
	}
	if err := instFR.Doctor(context.Background()); err != nil {
		t.Fatalf("FR Doctor: %v", err)
	}
	if err := pFR.StopInstance(context.Background(), "demo"); err != nil {
		t.Fatalf("FR StopInstance: %v", err)
	}
	if err := instFR.Clean(context.Background()); err != nil {
		t.Fatalf("FR Clean: %v", err)
	}
	for _, want := range []string{
		"Le runtime Microsandbox est prêt.",
		"Arrêt de demo...",
		"Suppression de demo (sandbox et état local)...",
		"demo supprimée.",
	} {
		if !strings.Contains(frOut.String(), want) {
			t.Errorf("FR lifecycle output missing %q:\n%s", want, frOut.String())
		}
	}
}
