package agentvm

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/internal/rtutil"
)

// BaseTemplateSpec describes the Lima base template codebox builds for the
// agent-vm runtime when using the default owned template name.
type BaseTemplateSpec struct {
	Name     string
	Image    string
	DiskGB   int
	MemoryGB int
	CPUs     int
}

func baseTemplateCreateArgs(spec BaseTemplateSpec) []string {
	return []string{
		"create",
		"--name=" + spec.Name,
		spec.Image,
		"--set", ".mounts=[]",
		"--disk=" + strconv.Itoa(spec.DiskGB),
		"--memory=" + strconv.Itoa(spec.MemoryGB),
		"--cpus=" + strconv.Itoa(spec.CPUs),
		"--tty=false",
	}
}

func templateValidateSupported(ctx context.Context, r rtutil.CommandRunner) (bool, error) {
	res, err := r.Run(ctx, "limactl", "template", "validate", "--help")
	if err != nil {
		return false, err
	}
	return res.ExitCode == 0, nil
}

// ValidateBaseTemplateImage verifies that `limactl create` can resolve image
// before deleting any existing base template. Best-effort when limactl lacks
// the `template validate` subcommand (Lima 1.0.x).
func ValidateBaseTemplateImage(ctx context.Context, r rtutil.CommandRunner, image string) error {
	if strings.TrimSpace(image) == "" {
		return fmt.Errorf("AGENT_VM_IMAGE est vide ; indiquez une image Lima (par exemple %s)", DefaultImage)
	}
	supported, err := templateValidateSupported(ctx, r)
	if err != nil {
		return err
	}
	if !supported {
		return nil
	}
	res, err := r.Run(ctx, "limactl", "template", "validate", image)
	if err != nil {
		return err
	}
	if res.ExitCode == 0 {
		return nil
	}
	witness, witnessErr := r.Run(ctx, "limactl", "info")
	if witnessErr != nil {
		return witnessErr
	}
	if witness.ExitCode != 0 {
		return fmt.Errorf("impossible de valider AGENT_VM_IMAGE=%q : limactl a échoué à son propre diagnostic (code de sortie %d) : %s ; le contrôle de l'image a signalé : %s",
			image, witness.ExitCode, rtutil.CommandDiagnostic(witness), rtutil.CommandDiagnostic(res))
	}
	remedy := fmt.Sprintf("indiquez une image résolvable dans AGENT_VM_IMAGE (par exemple %s)", DefaultImage)
	if image == DefaultImage {
		remedy = "il s'agit de l'image par défaut intégrée, donc le magasin de templates de ce limactl est incomplet ; indiquez une autre image résolvable dans AGENT_VM_IMAGE, ou réparez le magasin de templates de Lima"
	}
	return fmt.Errorf("AGENT_VM_IMAGE=%q n'est pas une image Lima que ce limactl peut résoudre : %s ; %s",
		image, rtutil.CommandDiagnostic(res), remedy)
}

// DeleteBaseTemplate deletes a Lima base template by name.
func DeleteBaseTemplate(ctx context.Context, r rtutil.CommandRunner, name string) error {
	res, err := r.Run(ctx, "limactl", "delete", name, "--force")
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("échec de limactl delete %s (code de sortie %d) : %s", name, res.ExitCode, res.Stderr)
	}
	return nil
}

func createBaseTemplate(ctx context.Context, r rtutil.CommandRunner, spec BaseTemplateSpec) error {
	res, err := r.Run(ctx, "limactl", baseTemplateCreateArgs(spec)...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("échec de limactl create pour %s (code de sortie %d) : %s", spec.Name, res.ExitCode, rtutil.CommandDiagnostic(res))
	}
	return nil
}

// BuildBaseTemplate creates, starts, provisions, and cleanly stops the owned
// Lima base template, writing markerPath only once all steps succeed.
func BuildBaseTemplate(ctx context.Context, r rtutil.CommandRunner, spec BaseTemplateSpec, markerPath, script string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	_, _ = fmt.Fprintf(out, "Construction du template de base %s (plusieurs minutes)...\n", spec.Name)

	if err := DeleteBaseTemplate(ctx, r, spec.Name); err != nil {
		return err
	}
	_ = os.Remove(markerPath)

	if err := createBaseTemplate(ctx, r, spec); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(out, "Démarrage de %s...\n", spec.Name)
	if err := rtutil.RunOK(r, ctx, "limactl", "start", spec.Name); err != nil {
		_ = DeleteBaseTemplate(ctx, r, spec.Name)
		return fmt.Errorf("échec de limactl start pour %s : %w", spec.Name, err)
	}

	_, _ = fmt.Fprintf(out, "Provisioning de %s...\n", spec.Name)
	if err := rtutil.RunStdinOK(r, ctx, strings.NewReader(script), "limactl", "shell", spec.Name, "sh", "-s"); err != nil {
		_ = DeleteBaseTemplate(ctx, r, spec.Name)
		return fmt.Errorf("échec du provisioning de %s : %w", spec.Name, err)
	}

	_, _ = fmt.Fprintf(out, "Arrêt de %s...\n", spec.Name)
	if err := rtutil.RunOK(r, ctx, "limactl", "stop", spec.Name); err != nil {
		_ = DeleteBaseTemplate(ctx, r, spec.Name)
		return fmt.Errorf("échec de limactl stop pour %s : %w", spec.Name, err)
	}

	if err := rtutil.AtomicWriteFile(markerPath, []byte(spec.Name+"\n"), 0o644); err != nil {
		return fmt.Errorf("le template %s a été construit mais son marqueur de fin n'a pas pu être écrit : %w", spec.Name, err)
	}

	_, _ = fmt.Fprintf(out, "Template de base %s prêt.\n", spec.Name)
	return nil
}
