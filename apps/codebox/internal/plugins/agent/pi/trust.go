package pi

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/internal/agentutil"
)

const extensionGlobMetacharacters = "*?[]{}"

// DiscoverTrustInputs inspects projectRoot read-only and returns every Pi
// execution-relevant project file (.pi/settings.json, local files declared in
// its "extensions" and "packages" fields, and every file under .pi/extensions/)
// for Core's content-hashed trust gate.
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

	settingsRel := filepath.Join(".pi", "settings.json")
	if abs, err := agentutil.ConfinedProjectPath(projectRoot, settingsRel); err == nil {
		info, lerr := os.Lstat(abs)
		if lerr != nil {
			return nil, fmt.Errorf("inspection de %s : %w", filepath.ToSlash(settingsRel), lerr)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s n'est pas un fichier régulier", abs)
		}
		add(settingsRel, "config", "paramètres Pi locaux du projet")

		declared, err := declaredCodeFiles(projectRoot, settingsRel, abs)
		if err != nil {
			return nil, fmt.Errorf("inspection de %s : %w", filepath.ToSlash(settingsRel), err)
		}
		for _, f := range declared {
			add(f, "extension", "extension ou paquet local déclaré dans .pi/settings.json")
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspection de %s : %w", filepath.ToSlash(settingsRel), err)
	}

	extDirRel := filepath.Join(".pi", "extensions")
	if files, err := agentutil.WalkConfinedRegularFiles(projectRoot, extDirRel); err == nil {
		for _, f := range files {
			add(f, "extension", "extension Pi chargée automatiquement depuis .pi/extensions/")
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("lecture de %s : %w", filepath.ToSlash(extDirRel), err)
	}

	out := make([]plugin.TrustInput, 0, len(byPath))
	for _, item := range byPath {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out, nil
}

func declaredCodeFiles(root, settingsRel, settingsAbs string) ([]string, error) {
	raw, err := agentutil.ReadConfinedRegularFile(root, settingsRel, agentutil.DefaultMaxConfigBytes)
	if err != nil {
		return nil, fmt.Errorf("lecture des paramètres Pi du projet %s : %w", filepath.ToSlash(settingsRel), err)
	}
	parsed, err := agentutil.ParseJSONC(raw)
	if err != nil {
		return nil, fmt.Errorf("analyse des paramètres Pi du projet %s : %w", filepath.ToSlash(settingsRel), err)
	}

	groups := []struct {
		kind    string
		values  []string
		remotes bool
	}{
		{kind: "extension", values: extensionEntries(parsed["extensions"])},
		{kind: "paquet", values: packageSources(parsed["packages"]), remotes: true},
	}
	var files []string
	for _, group := range groups {
		for _, entry := range group.values {
			declared := strings.TrimSpace(entry)
			if declared == "" {
				continue
			}
			if strings.HasPrefix(declared, "!") || strings.HasPrefix(declared, "-") {
				continue
			}
			declared = strings.TrimPrefix(declared, "+")
			if group.remotes && packageSourceIsRemote(declared) {
				continue
			}
			resolved, err := declaredPathTargetFiles(root, settingsAbs, group.kind, declared)
			if err != nil {
				return nil, err
			}
			files = append(files, resolved...)
		}
	}
	sort.Strings(files)
	return files, nil
}

func extensionEntries(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case []any:
		var out []string
		for _, entry := range typed {
			if s, ok := entry.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func packageSources(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case []any:
		var out []string
		for _, entry := range typed {
			switch item := entry.(type) {
			case string:
				out = append(out, item)
			case map[string]any:
				if source, ok := item["source"].(string); ok {
					out = append(out, source)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func packageSourceIsRemote(source string) bool {
	trimmed := strings.TrimSpace(source)
	if trimmed == "" {
		return true
	}
	for _, prefix := range []string{"npm:", "git:", "git@", "http://", "https://", "ssh://", "git://"} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func declaredPathTargetFiles(root, settingsAbs, kind, entry string) ([]string, error) {
	label := fmt.Sprintf("Pi %s %q déclaré", kind, entry)
	if entry == "~" || strings.HasPrefix(entry, "~/") || strings.HasPrefix(entry, `~\`) {
		return nil, fmt.Errorf("%s : un chemin relatif au dossier personnel ne peut pas être épinglé par contenu ; déplacez le fichier dans le projet", label)
	}
	parent, isPattern := extensionPatternParent(entry)
	target := parent
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(settingsAbs), target)
	}
	rel, err := filepath.Rel(root, filepath.Clean(target))
	if err != nil {
		return nil, fmt.Errorf("%s : %w", label, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%s : résout hors du projet ; seuls les chemins à l'intérieur du projet peuvent être épinglés par contenu", label)
	}
	if isPattern && rel == "." {
		return nil, fmt.Errorf("%s : un motif ancré à la racine du projet correspond à trop de fichiers pour être épinglé par contenu ; listez les fichiers explicitement", label)
	}
	abs, err := agentutil.ConfinedProjectPath(root, rel)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s : %w", label, err)
	}
	info, err := os.Lstat(abs)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s : %w", label, err)
	}
	if info.Mode().IsRegular() {
		return []string{filepath.ToSlash(rel)}, nil
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s : %s n'est ni un fichier ni un dossier régulier", label, abs)
	}
	files, err := agentutil.WalkConfinedRegularFiles(root, rel)
	if err != nil {
		return nil, fmt.Errorf("%s : %w", label, err)
	}
	return files, nil
}

func extensionPatternParent(entry string) (string, bool) {
	if !strings.ContainsAny(entry, extensionGlobMetacharacters) {
		return entry, false
	}
	var literal []string
	for _, part := range strings.Split(filepath.ToSlash(entry), "/") {
		if strings.ContainsAny(part, extensionGlobMetacharacters) {
			break
		}
		literal = append(literal, part)
	}
	if len(literal) == 0 {
		return ".", true
	}
	return filepath.FromSlash(strings.Join(literal, "/")), true
}
