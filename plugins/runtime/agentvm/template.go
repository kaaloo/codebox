package agentvm

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins/rtutil"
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
		return fmt.Errorf("AGENT_VM_IMAGE is empty; specify a Lima image (for example %s)", DefaultImage)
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
		return fmt.Errorf("cannot validate AGENT_VM_IMAGE=%q: limactl failed its own diagnostic (exit code %d): %s; image check reported: %s",
			image, witness.ExitCode, rtutil.CommandDiagnostic(witness), rtutil.CommandDiagnostic(res))
	}
	remedy := fmt.Sprintf("specify a resolvable image in AGENT_VM_IMAGE (for example %s)", DefaultImage)
	if image == DefaultImage {
		remedy = "this is the built-in default image, so this limactl installation's template store is incomplete; specify another resolvable image in AGENT_VM_IMAGE, or repair Lima's template store"
	}
	return fmt.Errorf("AGENT_VM_IMAGE=%q is not a Lima image this limactl can resolve: %s; %s",
		image, rtutil.CommandDiagnostic(res), remedy)
}

// DeleteBaseTemplate deletes a Lima base template by name.
func DeleteBaseTemplate(ctx context.Context, r rtutil.CommandRunner, name string) error {
	res, err := r.Run(ctx, "limactl", "delete", name, "--force")
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("limactl delete %s failed (exit code %d): %s", name, res.ExitCode, res.Stderr)
	}
	return nil
}

func createBaseTemplate(ctx context.Context, r rtutil.CommandRunner, spec BaseTemplateSpec) error {
	res, err := r.Run(ctx, "limactl", baseTemplateCreateArgs(spec)...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("limactl create failed for %s (exit code %d): %s", spec.Name, res.ExitCode, rtutil.CommandDiagnostic(res))
	}
	return nil
}

// BuildBaseTemplate creates, starts, provisions, and cleanly stops the owned
// Lima base template, writing markerPath only once all steps succeed.
func BuildBaseTemplate(ctx context.Context, r rtutil.CommandRunner, spec BaseTemplateSpec, markerPath, script string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	_, _ = fmt.Fprintln(out, catalog.Tf("progress.building_template", map[string]any{"Name": spec.Name}))

	if err := DeleteBaseTemplate(ctx, r, spec.Name); err != nil {
		return err
	}
	_ = os.Remove(markerPath)

	if err := createBaseTemplate(ctx, r, spec); err != nil {
		return err
	}

	_, _ = fmt.Fprintln(out, catalog.Tf("progress.starting", map[string]any{"Name": spec.Name}))
	if err := rtutil.RunOK(r, ctx, "limactl", "start", spec.Name); err != nil {
		_ = DeleteBaseTemplate(ctx, r, spec.Name)
		return fmt.Errorf("limactl start failed for %s: %w", spec.Name, err)
	}

	_, _ = fmt.Fprintln(out, catalog.Tf("progress.provisioning", map[string]any{"Name": spec.Name}))
	if err := rtutil.RunStdinOK(r, ctx, strings.NewReader(script), "limactl", "shell", spec.Name, "sh", "-s"); err != nil {
		_ = DeleteBaseTemplate(ctx, r, spec.Name)
		return fmt.Errorf("provisioning %s failed: %w", spec.Name, err)
	}

	_, _ = fmt.Fprintln(out, catalog.Tf("progress.stopping", map[string]any{"Name": spec.Name}))
	if err := rtutil.RunOK(r, ctx, "limactl", "stop", spec.Name); err != nil {
		_ = DeleteBaseTemplate(ctx, r, spec.Name)
		return fmt.Errorf("limactl stop failed for %s: %w", spec.Name, err)
	}

	if err := rtutil.AtomicWriteFile(markerPath, []byte(spec.Name+"\n"), 0o644); err != nil {
		return fmt.Errorf("template %s was built, but its completion marker could not be written: %w", spec.Name, err)
	}

	_, _ = fmt.Fprintln(out, catalog.Tf("status.template_ready", map[string]any{"Name": spec.Name}))
	return nil
}
