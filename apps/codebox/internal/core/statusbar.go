package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

//go:embed assets/status-core.ts
var coreStatusCoreTS []byte

const (
	statusBarCoreFile    = "status-core.ts"
	statusBarConfigFile  = "config.json"
	statusBarVersionFile = ".codebox-version"
)

// StatusBarBundle holds the merged, deterministic status bar files and archive
// installed outside /workspace inside any runtime guest.
type StatusBarBundle struct {
	Files         map[string][]byte
	VersionDigest string
	Archive       []byte
	ArchiveSHA256 string
}

type statusBarConfigDoc struct {
	ProjectName   string            `json:"projectName,omitempty"`
	ProviderNames map[string]string `json:"providerNames,omitempty"`
}

// BuildStatusBarBundle merges Core's shared status-core.ts and generated
// config.json with an AgentPlugin's StatusBarFiles, returning a deterministic
// version digest and tar.gz archive.
func BuildStatusBarBundle(
	agent plugin.AgentPlugin,
	spec plugin.AgentGuestSpec,
	projectName string,
	endpoints []plugin.InferenceEndpoint,
) (StatusBarBundle, error) {
	if agent == nil {
		return StatusBarBundle{}, errors.New("plugin d'agent manquant pour la barre d'état")
	}
	if !agent.Capabilities().SupportsStatusBar {
		return StatusBarBundle{}, fmt.Errorf("l'agent %s ne prend pas en charge la barre d'état gérée", agent.Meta().DisplayName)
	}
	if len(spec.StatusBarFiles) == 0 {
		return StatusBarBundle{}, fmt.Errorf("l'agent %s ne fournit aucun fichier de barre d'état", agent.Meta().DisplayName)
	}

	providerNames := make(map[string]string, len(endpoints))
	for _, ep := range endpoints {
		id := strings.TrimSpace(ep.InstanceID)
		if id == "" {
			continue
		}
		name := strings.TrimSpace(ep.DisplayName)
		if name == "" {
			name = id
		}
		providerNames[id] = name
	}

	configJSON, err := json.Marshal(statusBarConfigDoc{
		ProjectName:   cleanProjectBaseName(projectName),
		ProviderNames: providerNames,
	})
	if err != nil {
		return StatusBarBundle{}, err
	}
	configJSON = append(configJSON, '\n')

	files := map[string][]byte{
		statusBarCoreFile:   append([]byte(nil), coreStatusCoreTS...),
		statusBarConfigFile: configJSON,
	}
	for name, body := range spec.StatusBarFiles {
		if err := validateStatusBarFileName(name); err != nil {
			return StatusBarBundle{}, err
		}
		if name == statusBarCoreFile || name == statusBarConfigFile || name == statusBarVersionFile {
			return StatusBarBundle{}, fmt.Errorf("le fichier de barre d'état %q entre en conflit avec un fichier réservé", name)
		}
		files[name] = append([]byte(nil), body...)
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	h := sha256.New()
	_, _ = h.Write([]byte(agent.Meta().ID + "\x00"))
	for _, name := range names {
		_, _ = h.Write([]byte(name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(files[name])
		_, _ = h.Write([]byte{0})
	}
	versionDigest := hex.EncodeToString(h.Sum(nil))
	files[statusBarVersionFile] = []byte(versionDigest + "\n")

	archive, archiveSHA, err := encodeStatusBarArchive(files)
	if err != nil {
		return StatusBarBundle{}, err
	}
	return StatusBarBundle{
		Files:         files,
		VersionDigest: versionDigest,
		Archive:       archive,
		ArchiveSHA256: archiveSHA,
	}, nil
}

// InstallStatusBar transfers bundle into a running guest via sess and installs
// it atomically at spec.StatusBarTarget with symlink, conflict, and SHA-256
// verification guards.
func InstallStatusBar(ctx context.Context, sess plugin.GuestSession, spec plugin.AgentGuestSpec, bundle StatusBarBundle) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if sess == nil {
		return errors.New("session invitée manquante pour installer la barre d'état")
	}
	if len(bundle.Archive) == 0 || len(bundle.VersionDigest) < 16 || bundle.ArchiveSHA256 == "" {
		return errors.New("lot de barre d'état incomplet")
	}

	archivePath := "/tmp/codebox-status-" + bundle.VersionDigest[:16] + ".tar.gz"
	script, err := BuildStatusBarInstallScript(spec.StatusBarTarget, archivePath, bundle.VersionDigest, bundle.ArchiveSHA256)
	if err != nil {
		return err
	}
	if err := sess.WriteBytes(ctx, bundle.Archive, archivePath, 0o600); err != nil {
		return fmt.Errorf("copie de la barre d'état gérée dans la sandbox : %w", err)
	}
	res, err := sess.ExecShell(ctx, script)
	if err != nil {
		return fmt.Errorf("installation de la barre d'état gérée dans la sandbox : %w", err)
	}
	if res.ExitCode != 0 {
		detail := strings.TrimSpace(res.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(res.Stdout)
		}
		return fmt.Errorf("installation de la barre d'état gérée échouée (code %d) : %s", res.ExitCode, detail)
	}
	return nil
}

// BuildStatusBarInstallScript generates a symlink-checked, SHA-256-verified,
// atomic POSIX install script for a validated "$XDG_CONFIG_HOME/..." or
// "$HOME/..." target path outside /workspace.
func BuildStatusBarInstallScript(target, archivePath, versionDigest, archiveSHA256 string) (string, error) {
	anchor, segments, err := ParseGuestHomeTarget(target)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(archivePath) == "" || strings.TrimSpace(versionDigest) == "" {
		return "", errors.New("paramètres d'installation de la barre d'état incomplets")
	}

	var b strings.Builder
	b.WriteString("set -eu\n")
	b.WriteString("if [ -z \"${HOME:-}\" ]; then echo 'HOME n’est pas défini dans la sandbox' >&2; exit 1; fi\n")
	b.WriteString("config_home=${XDG_CONFIG_HOME:-\"$HOME/.config\"}\n")
	b.WriteString("case \"$config_home\" in /*) ;; *) echo 'XDG_CONFIG_HOME doit être un chemin absolu' >&2; exit 1 ;; esac\n")

	prefix := "$HOME"
	if anchor == "$XDG_CONFIG_HOME" {
		prefix = "$config_home"
		b.WriteString("if [ -L \"$config_home\" ]; then rm -f -- " + shellQuote(archivePath) + "; echo 'lien symbolique refusé dans le chemin de la barre d’état' >&2; exit 1; fi\n")
	}

	cur := prefix
	for i := 0; i < len(segments)-1; i++ {
		cur += "/" + segments[i]
		fmt.Fprintf(&b, "if [ -L \"%s\" ]; then rm -f -- %s; echo 'lien symbolique refusé dans le chemin de la barre d’état' >&2; exit 1; fi\n", cur, shellQuote(archivePath))
	}
	fmt.Fprintf(&b, "parent=\"%s\"\n", cur)
	fmt.Fprintf(&b, "dest=\"$parent/%s\"\n", segments[len(segments)-1])
	fmt.Fprintf(&b, "archive=%s\n", shellQuote(archivePath))
	fmt.Fprintf(&b, "version=%s\n", shellQuote(versionDigest))
	b.WriteString("if [ -L \"$dest\" ]; then rm -f -- \"$archive\"; echo 'lien symbolique refusé au chemin de la barre d’état gérée' >&2; exit 1; fi\n")
	b.WriteString("if [ -e \"$dest\" ]; then\n")
	b.WriteString("  if [ ! -d \"$dest\" ] || [ -L \"$dest/" + statusBarVersionFile + "\" ] || [ ! -f \"$dest/" + statusBarVersionFile + "\" ]; then rm -f -- \"$archive\"; echo 'le chemin de la barre d’état gérée entre en conflit avec des données utilisateur ; refus de l’écraser' >&2; exit 1; fi\n")
	b.WriteString("  if [ \"$(cat -- \"$dest/" + statusBarVersionFile + "\")\" = \"$version\" ]; then rm -f -- \"$archive\"; exit 0; fi\n")
	b.WriteString("fi\n")
	if archiveSHA256 != "" {
		b.WriteString("if ! (cd \"$(dirname \"$archive\")\" && printf '%s  %s\\n' ")
		fmt.Fprintf(&b, "%s %s | sha256sum -c - >/dev/null); then rm -f -- \"$archive\"; echo 'l’archive de la barre d’état a changé pendant le transfert' >&2; exit 1; fi\n", shellQuote(archiveSHA256), shellQuote(archivePath))
	}
	b.WriteString("mkdir -p -- \"$parent\" \"$config_home/codebox/status-staging\"\n")
	b.WriteString("stage=$(mktemp -d \"$config_home/codebox/status-staging/codebox-status.XXXXXX\")\n")
	b.WriteString("mkdir -- \"$stage/new\"\n")
	b.WriteString("cleanup() { rm -rf -- \"$stage\"; rm -f -- \"$archive\"; }\n")
	b.WriteString("trap cleanup EXIT HUP INT TERM\n")
	b.WriteString("tar -xzf \"$archive\" -C \"$stage/new\"\n")
	b.WriteString("if [ -e \"$dest\" ]; then\n")
	b.WriteString("  mv -- \"$dest\" \"$stage/old\"\n")
	b.WriteString("  if ! mv -- \"$stage/new\" \"$dest\"; then mv -- \"$stage/old\" \"$dest\" 2>/dev/null || true; exit 1; fi\n")
	b.WriteString("else\n")
	b.WriteString("  mv -- \"$stage/new\" \"$dest\"\n")
	b.WriteString("fi\n")
	b.WriteString("rm -rf -- \"$stage\" \"$archive\"\n")
	b.WriteString("trap - EXIT HUP INT TERM\n")
	return b.String(), nil
}

// ParseGuestHomeTarget validates a guest target path anchored at "$HOME/" or
// "$XDG_CONFIG_HOME/" and splits it into strictly safe POSIX path segments.
func ParseGuestHomeTarget(target string) (anchor string, segments []string, err error) {
	trimmed := strings.TrimSpace(target)
	var rest string
	switch {
	case strings.HasPrefix(trimmed, "$XDG_CONFIG_HOME/"):
		anchor = "$XDG_CONFIG_HOME"
		rest = strings.TrimPrefix(trimmed, "$XDG_CONFIG_HOME/")
	case strings.HasPrefix(trimmed, "$HOME/"):
		anchor = "$HOME"
		rest = strings.TrimPrefix(trimmed, "$HOME/")
	default:
		return "", nil, fmt.Errorf("chemin invité invalide %q : doit commencer par $HOME/ ou $XDG_CONFIG_HOME/", target)
	}
	parts := strings.Split(rest, "/")
	if len(parts) == 0 {
		return "", nil, fmt.Errorf("chemin invité invalide %q : segment manquant", target)
	}
	for _, seg := range parts {
		if err := validateSafePathSegment(seg); err != nil {
			return "", nil, fmt.Errorf("chemin invité invalide %q : %w", target, err)
		}
	}
	return anchor, parts, nil
}

func validateSafePathSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." || len(seg) > 128 {
		return fmt.Errorf("segment de chemin non autorisé %q", seg)
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("caractère non autorisé dans le segment %q", seg)
		}
	}
	return nil
}

func validateStatusBarFileName(name string) error {
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("nom de fichier de barre d'état invalide %q : sous-dossier interdit", name)
	}
	return validateSafePathSegment(name)
}

func cleanProjectBaseName(projectName string) string {
	trimmed := strings.TrimSpace(projectName)
	if trimmed == "" {
		return ""
	}
	base := filepath.Base(filepath.Clean(trimmed))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return ""
	}
	return base
}

func encodeStatusBarArchive(files map[string][]byte) ([]byte, string, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, "", err
	}
	gz.ModTime = time.Unix(0, 0).UTC()
	tw := tar.NewWriter(gz)
	for _, name := range names {
		body := files[name]
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
			ModTime:  time.Unix(0, 0).UTC(),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, "", err
		}
		if _, err := tw.Write(body); err != nil {
			return nil, "", err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	if err := gz.Close(); err != nil {
		return nil, "", err
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:]), nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
