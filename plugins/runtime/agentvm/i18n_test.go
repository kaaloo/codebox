package agentvm

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

type stubRunner struct {
	handler func(name string, args []string) (plugins.ExecResult, error)
}

func (s *stubRunner) Run(_ context.Context, name string, args ...string) (plugins.ExecResult, error) {
	if s.handler != nil {
		return s.handler(name, args)
	}
	return plugins.ExecResult{}, nil
}

func (s *stubRunner) RunEnv(_ context.Context, _ []string, name string, args ...string) (plugins.ExecResult, error) {
	return s.Run(context.Background(), name, args...)
}

func (s *stubRunner) RunStdin(_ context.Context, _ io.Reader, name string, args ...string) (plugins.ExecResult, error) {
	return s.Run(context.Background(), name, args...)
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
	if enMeta.DisplayName != "agent-vm (Lima)" {
		t.Fatalf("EN DisplayName = %q", enMeta.DisplayName)
	}
	if !strings.Contains(enMeta.Description, "Linux virtual machine via Lima") {
		t.Fatalf("EN Description = %q", enMeta.Description)
	}
	if !strings.Contains(enMeta.TrustNotice, "plaintext") {
		t.Fatalf("EN TrustNotice = %q", enMeta.TrustNotice)
	}

	enFields := p.ConfigFields()
	if len(enFields) != 5 {
		t.Fatalf("len(ConfigFields) = %d, want 5", len(enFields))
	}
	if enFields[0].Label != "Lima base template" || enFields[3].Label != "Memory (GiB)" || enFields[4].Label != "Disk (GiB)" {
		t.Fatalf("unexpected EN ConfigFields labels: %+v", enFields)
	}

	var enOut bytes.Buffer
	spec := BaseTemplateSpec{Name: "agent-vm-base", Image: DefaultImage, DiskGB: 20, MemoryGB: 4, CPUs: 2}
	if err := BuildBaseTemplate(context.Background(), &stubRunner{}, spec, filepath.Join(t.TempDir(), "ready"), "echo ok\n", &enOut); err != nil {
		t.Fatalf("EN BuildBaseTemplate: %v", err)
	}
	for _, want := range []string{
		"Building base template agent-vm-base (several minutes)...",
		"Starting agent-vm-base...",
		"Provisioning agent-vm-base...",
		"Stopping agent-vm-base...",
		"Base template agent-vm-base ready.",
	} {
		if !strings.Contains(enOut.String(), want) {
			t.Errorf("EN BuildBaseTemplate output missing %q:\n%s", want, enOut.String())
		}
	}

	var enStopOut bytes.Buffer
	pStop := New(
		WithRunner(&stubRunner{handler: func(_ string, args []string) (plugins.ExecResult, error) {
			if len(args) > 0 && args[0] == "list" {
				return plugins.ExecResult{Stdout: "opencode-demo|Running\n"}, nil
			}
			return plugins.ExecResult{}, nil
		}}),
		WithOutput(&enStopOut, io.Discard),
	)
	if err := pStop.StopInstance(context.Background(), "opencode-demo"); err != nil {
		t.Fatalf("EN StopInstance: %v", err)
	}
	if !strings.Contains(enStopOut.String(), "Stopping opencode-demo...") {
		t.Errorf("EN StopInstance output = %q", enStopOut.String())
	}

	inst, err := pStop.Open(plugins.RuntimeOpenSpec{InstanceName: "demo", ProjectRoot: t.TempDir(), StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if st, err := inst.Status(context.Background()); err != nil || st != "opencode-demo is running" {
		t.Fatalf("EN Status = (%q, %v), want %q", st, err, "opencode-demo is running")
	}

	// French parity.
	i18ntest.UseLocale(t, i18n.LocaleFrench)
	frMeta := p.Meta()
	if frMeta.DisplayName != "agent-vm (Lima)" {
		t.Fatalf("FR DisplayName = %q", frMeta.DisplayName)
	}
	if !strings.Contains(frMeta.Description, "Machine virtuelle Linux via Lima") {
		t.Fatalf("FR Description = %q", frMeta.Description)
	}
	if !strings.Contains(frMeta.TrustNotice, "identifiants en clair") {
		t.Fatalf("FR TrustNotice = %q", frMeta.TrustNotice)
	}

	frFields := p.ConfigFields()
	if frFields[0].Label != "Template de base Lima" || frFields[3].Label != "Mémoire (Gio)" || frFields[4].Label != "Disque (Gio)" {
		t.Fatalf("unexpected FR ConfigFields labels: %+v", frFields)
	}

	var frOut bytes.Buffer
	if err := BuildBaseTemplate(context.Background(), &stubRunner{}, spec, filepath.Join(t.TempDir(), "ready"), "echo ok\n", &frOut); err != nil {
		t.Fatalf("FR BuildBaseTemplate: %v", err)
	}
	for _, want := range []string{
		"Construction du template de base agent-vm-base (plusieurs minutes)...",
		"Démarrage de agent-vm-base...",
		"Provisioning de agent-vm-base...",
		"Arrêt de agent-vm-base...",
		"Template de base agent-vm-base prêt.",
	} {
		if !strings.Contains(frOut.String(), want) {
			t.Errorf("FR BuildBaseTemplate output missing %q:\n%s", want, frOut.String())
		}
	}

	var frStopOut bytes.Buffer
	pStopFR := New(
		WithRunner(&stubRunner{handler: func(_ string, args []string) (plugins.ExecResult, error) {
			if len(args) > 0 && args[0] == "list" {
				return plugins.ExecResult{Stdout: "opencode-demo|Running\n"}, nil
			}
			return plugins.ExecResult{}, nil
		}}),
		WithOutput(&frStopOut, io.Discard),
	)
	if err := pStopFR.StopInstance(context.Background(), "opencode-demo"); err != nil {
		t.Fatalf("FR StopInstance: %v", err)
	}
	if !strings.Contains(frStopOut.String(), "Arrêt de opencode-demo...") {
		t.Errorf("FR StopInstance output = %q", frStopOut.String())
	}

	instFR, err := pStopFR.Open(plugins.RuntimeOpenSpec{InstanceName: "demo", ProjectRoot: t.TempDir(), StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open FR: %v", err)
	}
	if st, err := instFR.Status(context.Background()); err != nil || st != "opencode-demo est en cours d'exécution" {
		t.Fatalf("FR Status = (%q, %v), want %q", st, err, "opencode-demo est en cours d'exécution")
	}
}
