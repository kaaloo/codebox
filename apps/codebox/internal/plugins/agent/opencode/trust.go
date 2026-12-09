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

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/internal/agentutil"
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
func (p *Plugin) DiscoverTrustInputs(projectRoot string) ([]plugin.TrustInput, error) {
	byPath := make(map[string]plugin.TrustInput)
	add := func(rel, kind, reason string) {
		norm := filepath.ToSlash(filepath.Clean(rel))
		if norm == "" || norm == "." {
			return
		}
		if _, exists := byPath[norm]; !exists {
			byPath[norm] = plugin.TrustInput{
				RelPath: norm,
				Kind:    kind,
				Reason:  reason,
			}
		}
	}

	if cfgRel := findProjectConfigRel(projectRoot); cfgRel != "" {
		raw, err := agentutil.ReadConfinedRegularFile(projectRoot, cfgRel, agentutil.DefaultMaxConfigBytes)
		if err != nil {
			return nil, fmt.Errorf("lecture de la configuration OpenCode du projet %s : %w", filepath.ToSlash(cfgRel), err)
		}
		cfg, err := agentutil.ParseJSONC(raw)
		if err != nil {
			return nil, fmt.Errorf("analyse de la configuration OpenCode du projet %s : %w", filepath.ToSlash(cfgRel), err)
		}
		cfgAbs := filepath.Join(projectRoot, cfgRel)

		hasExecDecls := false
		for _, key := range []string{"plugin", "plugins"} {
			plugins, ok := cfg[key].([]any)
			if !ok {
				continue
			}
			for _, item := range plugins {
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
					return nil, fmt.Errorf("inspection du plugin déclaré %q : %w", ref, err)
				}
				for _, f := range files {
					add(f, "plugin", "plugin OpenCode local déclaré dans la configuration du projet")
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
			add(cfgRel, "config", "configuration OpenCode du projet déclarant des plugins ou serveurs MCP")
		}
	}

	for _, relDir := range []string{filepath.Join(".opencode", "plugin"), filepath.Join(".opencode", "plugins")} {
		absDir, err := agentutil.ConfinedProjectPath(projectRoot, relDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("lecture de %s : %w", filepath.ToSlash(relDir), err)
		}
		entries, err := os.ReadDir(absDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("lecture de %s : %w", filepath.ToSlash(relDir), err)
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
				return nil, fmt.Errorf("inspection du plugin %s : %w", filepath.ToSlash(relFile), err)
			}
			add(relFile, "plugin", "plugin OpenCode chargé automatiquement depuis .opencode/")
		}
	}

	out := make([]plugin.TrustInput, 0, len(byPath))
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
		return nil, fmt.Errorf("%s n'est ni un fichier ni un dossier régulier", abs)
	}
	return agentutil.WalkConfinedRegularFiles(root, rel)
}

func declaredPluginTarget(configPath, ref string) (target string, local bool, err error) {
	if strings.HasPrefix(ref, "file://") {
		parsed, err := url.Parse(ref)
		if err != nil {
			return "", true, fmt.Errorf("analyse de l'URL de fichier : %w", err)
		}
		if parsed.Host != "" && parsed.Host != "localhost" {
			return "", true, fmt.Errorf("l'hôte %q de l'URL de fichier est hors du projet local", parsed.Host)
		}
		if parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", true, fmt.Errorf("l'URL de fichier ne doit pas contenir de requête ni de fragment")
		}
		p := parsed.Path
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		target = filepath.FromSlash(p)
		if !filepath.IsAbs(target) {
			return "", true, fmt.Errorf("l'URL de fichier %q ne résout pas vers un chemin absolu", ref)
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
