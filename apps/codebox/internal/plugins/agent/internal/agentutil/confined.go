// Package agentutil provides shared low-level primitives for built-in coding
// agent plugins (symlink-confined project inspection, JSONC parsing, strict
// JSON decoding, POSIX shell quoting, and IR endpoint helpers).
//
// It depends exclusively on internal/plugin and the Go standard library.
package agentutil

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultMaxConfigBytes bounds untrusted project configuration reads.
const DefaultMaxConfigBytes int64 = 1 << 20 // 1 MiB

// ConfinedProjectPath verifies that no component of rel below root is a symlink
// or parent traversal ("..") and returns the joined filesystem path. The walk
// starts at root so legitimate OS symlinks above root (such as /var -> /private/var
// on macOS) are allowed while any untrusted symlink inside the checkout fails
// closed.
func ConfinedProjectPath(root, rel string) (string, error) {
	cleaned := filepath.Clean(rel)
	if cleaned == "." {
		return root, nil
	}
	if filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("le chemin de projet %s doit être relatif à la racine du projet", cleaned)
	}
	cur := root
	for _, part := range strings.Split(cleaned, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return "", fmt.Errorf("le chemin de projet %s sort de la racine du projet", cleaned)
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s est un lien symbolique ; refus de suivre des chemins de projet hors de la copie de travail", cur)
		}
	}
	return cur, nil
}

// ReadConfinedRegularFile reads a single regular file at rel below root without
// following symlinks, verifying os.SameFile after open to guard against swaps,
// and enforcing maxBytes.
func ReadConfinedRegularFile(root, rel string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxConfigBytes
	}
	abs, err := ConfinedProjectPath(root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s n'est pas un fichier régulier ; refus de lecture", abs)
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("%s a changé pendant son ouverture ; refus de lecture", abs)
	}
	if opened.Size() > maxBytes {
		return nil, fmt.Errorf("%s dépasse la limite de taille autorisée (%d octets)", abs, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s dépasse la limite de taille autorisée (%d octets)", abs, maxBytes)
	}
	return data, nil
}

// WalkConfinedRegularFiles returns every regular file under relDir below root
// as normalized slash-separated project-relative paths. Any symlink or
// non-regular file (FIFO, device, socket) fails closed rather than being
// skipped so executable inputs cannot hide outside the trust boundary.
func WalkConfinedRegularFiles(root, relDir string) ([]string, error) {
	absDir, err := ConfinedProjectPath(root, relDir)
	if err != nil {
		return nil, err
	}
	var files []string
	err = filepath.WalkDir(absDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if _, err := ConfinedProjectPath(root, rel); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s n'est pas un fichier régulier", path)
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}
