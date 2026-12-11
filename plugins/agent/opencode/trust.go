package opencode

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/plugins/agentutil"
)

var projectConfigCandidates = []string{
	"opencode.json",
	"opencode.jsonc",
	filepath.Join(".opencode", "opencode.json"),
	filepath.Join(".opencode", "opencode.jsonc"),
}

// findProjectConfigRel returns the first existing OpenCode config file under
// projectRoot in OpenCode's discovery order, using Lstat so symlinks and
// non-regular files stay visible to fail-closed validation instead of silently
// disappearing.
func findProjectConfigRel(projectRoot string) string {
	for _, rel := range projectConfigCandidates {
		if fi, err := os.Lstat(filepath.Join(projectRoot, rel)); err == nil && !fi.IsDir() {
			return rel
		}
	}
	return ""
}

// DiscoverTrustInputs inspects projectRoot read-only and returns every
// OpenCode execution-relevant project file (config declaring plugins or MCP
// servers, local declared plugin files, and auto-discovered .opencode/plugin[s]
// .js/.ts files) for Core's content-hashed trust gate.
func (p *Plugin) DiscoverTrustInputs(projectRoot string) ([]plugins.TrustInput, error) {
	byPath := make(map[string]plugins.TrustInput)
	add := func(rel, kind, reason string) {
		norm := filepath.ToSlash(filepath.Clean(rel))
		if norm == "" || norm == "." {
			return
		}
		if _, exists := byPath[norm]; !exists {
			byPath[norm] = plugins.TrustInput{
				RelPath: norm,
				Kind:    kind,
				Reason:  reason,
			}
		}
	}

	if cfgRel := findProjectConfigRel(projectRoot); cfgRel != "" {
		raw, err := agentutil.ReadConfinedRegularFile(projectRoot, cfgRel, agentutil.DefaultMaxConfigBytes)
		if err != nil {
			return nil, fmt.Errorf("read project OpenCode configuration %s: %w", filepath.ToSlash(cfgRel), err)
		}
		cfg, err := agentutil.ParseJSONC(raw)
		if err != nil {
			return nil, fmt.Errorf("parse project OpenCode configuration %s: %w", filepath.ToSlash(cfgRel), err)
		}
		cfgAbs := filepath.Join(projectRoot, cfgRel)

		hasExecDecls := false
		for _, key := range []string{"plugin", "plugins"} {
			declaredPlugins, ok := cfg[key].([]any)
			if !ok {
				continue
			}
			for _, item := range declaredPlugins {
				ref, _ := item.(string)
				if obj, ok := item.(map[string]any); ok {
					ref, _ = obj["package"].(string)
				}
				if strings.TrimSpace(ref) == "" {
					continue
				}
				hasExecDecls = true
				files, err := declaredPluginFiles(projectRoot, cfgAbs, ref)
				if err != nil {
					return nil, fmt.Errorf("inspect declared plugin %q: %w", ref, err)
				}
				for _, f := range files {
					add(f, "plugin", "local OpenCode plugin declared in project configuration")
				}
			}
		}

		if mcp, ok := cfg["mcp"].(map[string]any); ok {
			servers := []map[string]any{mcp}
			if nested, ok := mcp["servers"].(map[string]any); ok {
				servers = append(servers, nested)
			}
			for _, group := range servers {
				for _, entry := range group {
					m, ok := entry.(map[string]any)
					if !ok {
						continue
					}
					if cmd, ok := m["command"].(string); ok && cmd != "" {
						hasExecDecls = true
					}
					if argv, ok := m["command"].([]any); ok && len(argv) > 0 {
						if encoded, err := json.Marshal(argv); err == nil && len(encoded) > 2 {
							hasExecDecls = true
						}
					}
					if endpoint, ok := m["url"].(string); ok && endpoint != "" {
						hasExecDecls = true
					}
				}
			}
		}

		if hasExecDecls {
			add(cfgRel, "config", "project OpenCode configuration declaring plugins or MCP servers")
		}
	}

	for _, relDir := range []string{filepath.Join(".opencode", "plugin"), filepath.Join(".opencode", "plugins")} {
		absDir, err := agentutil.ConfinedProjectPath(projectRoot, relDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read %s: %w", filepath.ToSlash(relDir), err)
		}
		entries, err := os.ReadDir(absDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read %s: %w", filepath.ToSlash(relDir), err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(entry.Name()))
			if ext != ".js" && ext != ".ts" {
				continue
			}
			relFile := filepath.Join(relDir, entry.Name())
			if _, err := agentutil.ConfinedProjectPath(projectRoot, relFile); err != nil {
				return nil, fmt.Errorf("inspect plugin %s: %w", filepath.ToSlash(relFile), err)
			}
			add(relFile, "plugin", "OpenCode plugin auto-loaded from .opencode/")
		}
	}

	out := make([]plugins.TrustInput, 0, len(byPath))
	for _, input := range byPath {
		out = append(out, input)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out, nil
}

func declaredPluginFiles(root, configPath, ref string) ([]string, error) {
	target, local, err := declaredPluginTarget(configPath, ref)
	if err != nil || !local {
		return nil, err
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return nil, err
	}
	abs, err := agentutil.ConfinedProjectPath(root, rel)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(abs)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode().IsRegular() {
		return []string{filepath.ToSlash(rel)}, nil
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is neither a regular file nor a directory", abs)
	}
	return agentutil.WalkConfinedRegularFiles(root, rel)
}

func declaredPluginTarget(configPath, ref string) (target string, local bool, err error) {
	if strings.HasPrefix(ref, "file://") {
		parsed, err := url.Parse(ref)
		if err != nil {
			return "", true, fmt.Errorf("parse file URL: %w", err)
		}
		if parsed.Host != "" && parsed.Host != "localhost" {
			return "", true, fmt.Errorf("file URL host %q is outside the local project", parsed.Host)
		}
		if parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", true, fmt.Errorf("file URL must not contain a query or fragment")
		}
		p := parsed.Path
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		target = filepath.FromSlash(p)
		if !filepath.IsAbs(target) {
			return "", true, fmt.Errorf("file URL %q does not resolve to an absolute path", ref)
		}
		return target, true, nil
	}
	if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "../") {
		return filepath.Join(filepath.Dir(configPath), ref), true, nil
	}
	if filepath.IsAbs(ref) {
		return filepath.Clean(ref), true, nil
	}
	return "", false, nil
}
