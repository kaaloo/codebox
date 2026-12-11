package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins"
)

const trustRecordSchemaVersion = 1

// TrustRecord persists host-local content-hash approvals for execution-relevant
// project files (agent plugins, extensions, MCP commands/endpoints). It lives
// strictly in host state, never inside the repository.
type TrustRecord struct {
	SchemaVersion int      `json:"schemaVersion"`
	Project       string   `json:"project"`
	Approved      []string `json:"approved,omitempty"`
}

// UnapprovedTrustInput describes one execution-relevant project file that is
// unapproved, modified since approval, or unreadable/symlinked.
type UnapprovedTrustInput struct {
	RelPath string
	Kind    string
	Reason  string
	Hash    string
}

// TrustRecordPath returns the host-state path of the trust approval record for
// canonicalProjectRoot, keyed by SHA-256 of the canonical path so distinct
// checkouts never collide.
func TrustRecordPath(stateDir, canonicalProjectRoot string) string {
	digest := sha256.Sum256([]byte(filepath.ToSlash(canonicalProjectRoot)))
	return filepath.Join(stateDir, "projects", hex.EncodeToString(digest[:]), "trust.json")
}

func canonicalProjectDir(projectRoot string) (string, error) {
	if strings.TrimSpace(projectRoot) == "" {
		return "", errors.New("empty project root for trust verification")
	}
	abs, err := filepath.Abs(projectRoot)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolving project root: %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return "", errors.New("project root must be an existing directory")
	}
	return canonical, nil
}

// ReadTrustRecord loads the host-local trust record for projectRoot, refusing
// symlinked record files or parent directories. A missing record returns an
// empty TrustRecord (nothing approved).
func ReadTrustRecord(stateDir, projectRoot string) (TrustRecord, error) {
	canonical, err := canonicalProjectDir(projectRoot)
	if err != nil {
		return TrustRecord{}, err
	}
	p := TrustRecordPath(stateDir, canonical)
	if err := checkTrustRecordPaths(stateDir, p); err != nil {
		return TrustRecord{}, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return TrustRecord{SchemaVersion: trustRecordSchemaVersion, Project: canonical}, nil
		}
		return TrustRecord{}, err
	}
	var rec TrustRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return TrustRecord{}, fmt.Errorf("trust record %s: %w", p, err)
	}
	if rec.SchemaVersion < 1 || rec.SchemaVersion > trustRecordSchemaVersion {
		return TrustRecord{}, fmt.Errorf("trust record %s: unsupported schema version %d (expected %d)", p, rec.SchemaVersion, trustRecordSchemaVersion)
	}
	return rec, nil
}

// WriteTrustRecord atomically persists rec under owner-only permissions (0600),
// refusing symlinked state directories or target files.
func WriteTrustRecord(stateDir, projectRoot string, rec TrustRecord) error {
	canonical, err := canonicalProjectDir(projectRoot)
	if err != nil {
		return err
	}
	p := TrustRecordPath(stateDir, canonical)
	if err := checkTrustRecordPaths(stateDir, p); err != nil {
		return err
	}
	rec.SchemaVersion = trustRecordSchemaVersion
	rec.Project = canonical
	approved := append([]string(nil), rec.Approved...)
	sort.Strings(approved)
	rec.Approved = approved

	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".trust.json.tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, p)
}

func checkTrustRecordPaths(stateDir, recordPath string) error {
	parent := filepath.Dir(recordPath)
	projectsDir := filepath.Dir(parent)
	for _, p := range []string{stateDir, projectsDir, parent, recordPath} {
		fi, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; refusing to use this trust record", p)
		}
		if p != recordPath && !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", p)
		}
		if p == recordPath && !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
	}
	return nil
}

// DiscoverAllTrustInputs runs DiscoverTrustInputs across every registered
// AgentPlugin so a repository-controlled manifest switching agents cannot
// bypass trust review of another agent's auto-discovered execution surface.
func DiscoverAllTrustInputs(projectRoot string, agents []plugins.AgentPlugin) ([]plugins.TrustInput, error) {
	canonical, err := canonicalProjectDir(projectRoot)
	if err != nil {
		return nil, err
	}
	byPath := make(map[string]plugins.TrustInput)
	for _, ag := range agents {
		if ag == nil {
			continue
		}
		inputs, err := ag.DiscoverTrustInputs(canonical)
		if err != nil {
			return nil, fmt.Errorf("inspecting trust inputs (%s): %w", ag.Meta().ID, err)
		}
		for _, in := range inputs {
			norm := filepath.ToSlash(filepath.Clean(in.RelPath))
			if norm == "" || norm == "." {
				return nil, fmt.Errorf("agent plugin %q returned invalid trust path %q", ag.Meta().ID, in.RelPath)
			}
			if _, exists := byPath[norm]; !exists {
				in.RelPath = norm
				byPath[norm] = in
			}
		}
	}
	out := make([]plugins.TrustInput, 0, len(byPath))
	for _, in := range byPath {
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out, nil
}

// DiscoverUnapprovedTrustInputs evaluates every discovered execution input
// across agents against the host-local trust record, hashing each file through
// Core's own symlink-confined regular-file reader.
func DiscoverUnapprovedTrustInputs(stateDir, projectRoot string, agents []plugins.AgentPlugin) ([]UnapprovedTrustInput, error) {
	canonical, err := canonicalProjectDir(projectRoot)
	if err != nil {
		return nil, err
	}
	inputs, err := DiscoverAllTrustInputs(canonical, agents)
	if err != nil {
		return nil, err
	}
	record, err := ReadTrustRecord(stateDir, canonical)
	if err != nil {
		return nil, err
	}
	approved := make(map[string]string, len(record.Approved))
	for _, entry := range record.Approved {
		rel, hash, ok := strings.Cut(entry, ":")
		if ok {
			approved[rel] = hash
		}
	}

	var out []UnapprovedTrustInput
	for _, in := range inputs {
		hash, err := hashConfinedRegularFile(canonical, in.RelPath)
		if err != nil {
			out = append(out, UnapprovedTrustInput{
				RelPath: in.RelPath,
				Kind:    in.Kind,
				Reason:  "unreadable: " + err.Error(),
			})
			continue
		}
		prior, wasApproved := approved[in.RelPath]
		switch {
		case !wasApproved:
			out = append(out, UnapprovedTrustInput{
				RelPath: in.RelPath,
				Kind:    in.Kind,
				Reason:  "unapproved",
				Hash:    hash,
			})
		case prior != hash:
			out = append(out, UnapprovedTrustInput{
				RelPath: in.RelPath,
				Kind:    in.Kind,
				Reason:  "modified since approval",
				Hash:    hash,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out, nil
}

// ApproveReviewedTrustInputs records approval strictly for the exact file
// hashes presented to the user, refusing if any reviewed file changed or if new
// unapproved inputs appeared before approval completed.
func ApproveReviewedTrustInputs(stateDir, projectRoot string, agents []plugins.AgentPlugin, reviewed []UnapprovedTrustInput) error {
	canonical, err := canonicalProjectDir(projectRoot)
	if err != nil {
		return err
	}
	record, err := ReadTrustRecord(stateDir, canonical)
	if err != nil {
		return err
	}
	normalized := make([]UnapprovedTrustInput, 0, len(reviewed))
	for _, item := range reviewed {
		rel := filepath.ToSlash(filepath.Clean(item.RelPath))
		hash, err := hashConfinedRegularFile(canonical, rel)
		if err != nil || item.Hash == "" || hash != item.Hash {
			return fmt.Errorf("%s changed or cannot be read; re-run verification", rel)
		}
		item.RelPath = rel
		normalized = append(normalized, item)
	}
	for _, item := range normalized {
		prefix := item.RelPath + ":"
		kept := record.Approved[:0]
		for _, entry := range record.Approved {
			if !strings.HasPrefix(entry, prefix) {
				kept = append(kept, entry)
			}
		}
		record.Approved = append(kept, prefix+item.Hash)
	}
	if err := WriteTrustRecord(stateDir, canonical, record); err != nil {
		return err
	}
	remaining, err := DiscoverUnapprovedTrustInputs(stateDir, canonical, agents)
	if err != nil {
		return err
	}
	if len(remaining) > 0 {
		return errors.New("project inputs changed; re-run verification")
	}
	return nil
}

// ApproveAllTrustInputs records approval for every live execution input at its
// current content hash and prunes approvals for deleted files so a deleted file
// cannot silently inherit an old approval if recreated later.
func ApproveAllTrustInputs(stateDir, projectRoot string, agents []plugins.AgentPlugin) error {
	canonical, err := canonicalProjectDir(projectRoot)
	if err != nil {
		return err
	}
	inputs, err := DiscoverAllTrustInputs(canonical, agents)
	if err != nil {
		return err
	}
	entries := make([]string, 0, len(inputs))
	for _, in := range inputs {
		hash, err := hashConfinedRegularFile(canonical, in.RelPath)
		if err != nil {
			return fmt.Errorf("approving %s: %w", in.RelPath, err)
		}
		entries = append(entries, in.RelPath+":"+hash)
	}
	return WriteTrustRecord(stateDir, canonical, TrustRecord{
		SchemaVersion: trustRecordSchemaVersion,
		Project:       canonical,
		Approved:      entries,
	})
}

func confinedProjectPath(root, rel string) (string, error) {
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if cleaned == "." {
		return root, nil
	}
	if filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("project path %s must be relative to the project root", cleaned)
	}
	cur := root
	for _, part := range strings.Split(cleaned, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return "", fmt.Errorf("project path %s escapes the project root", cleaned)
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s is a symlink; refusing to approve a redirectable path", cur)
		}
	}
	return cur, nil
}

func hashConfinedRegularFile(root, rel string) (string, error) {
	p, err := confinedProjectPath(root, rel)
	if err != nil {
		return "", err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symlink; refusing to approve a redirectable path", p)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file; refusing to hash", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	opened, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(fi, opened) {
		return "", fmt.Errorf("%s changed while opening; refusing to hash", p)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
