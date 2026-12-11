// Package i18ntest provides test-only locale isolation and catalog integrity
// guards for modules using packages/i18n. Keeping these helpers in a separate
// subpackage avoids importing testing or go/parser into production binaries.
package i18ntest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"text/template/parse"

	"github.com/BurntSushi/toml"
	"github.com/etalab-ia/codebox/packages/i18n"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

// UseLocale sets the process-wide active UI locale for the duration of t and
// restores the previous locale in t.Cleanup.
func UseLocale(t testing.TB, tag language.Tag) {
	t.Helper()
	prev := i18n.SetLocale(tag)
	t.Cleanup(func() {
		i18n.SetLocale(prev)
	})
}

// ClearLocaleEnv clears CODEBOX_LANG and ambient POSIX locale variables for the
// duration of t so tests never depend on the workstation's OS locale.
func ClearLocaleEnv(t testing.TB) {
	t.Helper()
	for _, key := range []string{i18n.EnvLang, "LC_ALL", "LC_MESSAGES", "LANG"} {
		t.Setenv(key, "")
	}
}

// AssertCatalogParity verifies that fsys contains valid, synchronized English
// and French TOML catalogs under locales/*.toml:
//   - both "en" and "fr" locales exist with identical message ID sets;
//   - no message ID is duplicated across files within a locale;
//   - every message has non-empty "other" text and matching plural forms;
//   - every Go text/template parses cleanly and references the exact same
//     placeholder fields across "en" and "fr";
//   - every message renders error-free through packages/i18n.Catalog for both
//     locales (including plural counts 0, 1, and 2 for pluralized entries).
func AssertCatalogParity(t *testing.T, fsys fs.FS) {
	t.Helper()
	for _, problem := range checkCatalogParity(fsys) {
		t.Error(problem)
	}
}

func checkCatalogParity(fsys fs.FS) []string {
	byLang, err := parseAllLocaleFiles(fsys)
	if err != nil {
		return []string{fmt.Sprintf("parse locale catalogs: %v", err)}
	}
	catalog, err := i18n.NewCatalog(fsys)
	if err != nil {
		return []string{fmt.Sprintf("load catalog: %v", err)}
	}

	required := i18n.SupportedCodes()
	for _, code := range required {
		if _, ok := byLang[code]; !ok {
			return []string{fmt.Sprintf("missing required locale %q under locales/*.toml", code)}
		}
	}

	enMsgs := byLang[i18n.CodeEnglish]
	if len(enMsgs) == 0 {
		return []string{"English catalog contains zero messages"}
	}

	var problems []string
	enKeys := sortedKeys(enMsgs)
	for _, code := range required {
		if code == i18n.CodeEnglish {
			continue
		}
		otherMsgs := byLang[code]
		for _, id := range enKeys {
			if _, ok := otherMsgs[id]; !ok {
				problems = append(problems, fmt.Sprintf("locale %q is missing message key %q present in %q", code, id, i18n.CodeEnglish))
			}
		}
		for _, id := range sortedKeys(otherMsgs) {
			if _, ok := enMsgs[id]; !ok {
				problems = append(problems, fmt.Sprintf("locale %q has orphan message key %q absent from %q", code, id, i18n.CodeEnglish))
			}
		}
	}

	for _, id := range enKeys {
		enMsg := enMsgs[id]
		enForms := nonEmptyPluralForms(enMsg)
		if strings.TrimSpace(enMsg.Other) == "" {
			problems = append(problems, fmt.Sprintf("locale %q key %q has empty 'other' translation", i18n.CodeEnglish, id))
		}
		enVarsByForm := make(map[string][]string, len(enForms))
		for form, src := range enForms {
			vars, err := extractTemplateVars(src, enMsg.LeftDelim, enMsg.RightDelim)
			if err != nil {
				problems = append(problems, fmt.Sprintf("locale %q key %q (%s) invalid template: %v", i18n.CodeEnglish, id, form, err))
				continue
			}
			enVarsByForm[form] = vars
		}

		for _, code := range required {
			if code == i18n.CodeEnglish {
				continue
			}
			otherMsg, ok := byLang[code][id]
			if !ok {
				continue
			}
			if strings.TrimSpace(otherMsg.Other) == "" {
				problems = append(problems, fmt.Sprintf("locale %q key %q has empty 'other' translation", code, id))
			}
			otherForms := nonEmptyPluralForms(otherMsg)
			if !slices.Equal(sortedKeys(enForms), sortedKeys(otherForms)) {
				problems = append(problems, fmt.Sprintf("key %q plural forms mismatch: en=%v %s=%v", id, sortedKeys(enForms), code, sortedKeys(otherForms)))
			}
			for form, src := range otherForms {
				vars, err := extractTemplateVars(src, otherMsg.LeftDelim, otherMsg.RightDelim)
				if err != nil {
					problems = append(problems, fmt.Sprintf("locale %q key %q (%s) invalid template: %v", code, id, form, err))
					continue
				}
				if enVars, hasForm := enVarsByForm[form]; hasForm && !slices.Equal(enVars, vars) {
					problems = append(problems, fmt.Sprintf("key %q (%s) placeholder mismatch: en=%v %s=%v", id, form, enVars, code, vars))
				}
			}
		}

		allVars := map[string]any{}
		for _, vars := range enVarsByForm {
			for _, name := range vars {
				setDummyVar(allVars, name, "sample")
			}
		}
		isPlural := len(enForms) > 1
		counts := []any{nil}
		if isPlural {
			counts = []any{0, 1, 2}
		}
		for _, tag := range i18n.SupportedTags() {
			loc := catalog.For(tag)
			for _, cnt := range counts {
				data := cloneDummyMap(allVars)
				if cnt != nil {
					data["Count"] = cnt
				}
				rendered, err := loc.TryLocalize(id, cnt, data)
				if err != nil {
					problems = append(problems, fmt.Sprintf("smoke render key %q (lang=%s, count=%v): %v", id, loc.Code(), cnt, err))
				} else if strings.TrimSpace(rendered) == "" {
					problems = append(problems, fmt.Sprintf("smoke render key %q (lang=%s, count=%v) produced empty output", id, loc.Code(), cnt))
				}
			}
		}
	}

	return problems
}

// KeyCheckOptions configures AssertKeysReferencedExist.
type KeyCheckOptions struct {
	// Receivers limits AST matching to calls whose receiver identifier is in
	// this list (for example "catalog", "ui18n", "loc"). When empty, defaults
	// to []string{"catalog", "ui18n"}.
	Receivers []string
	// CheckUnused reports catalog keys not referenced by any static literal
	// call in dir. Enable only when the module does not construct dynamic keys.
	CheckUnused bool
	// IgnoreUnusedPrefixes exempts keys matching any of these prefixes from
	// CheckUnused (useful for dynamic lookups like "huh.keys.*").
	IgnoreUnusedPrefixes []string
}

// AssertKeysReferencedExist parses non-test Go files under dir and verifies
// that every string-literal message ID passed to .T(...), .Tf(...), or .Tp(...)
// on a configured receiver exists in the English catalog of fsys.
func AssertKeysReferencedExist(t *testing.T, dir string, fsys fs.FS, opts KeyCheckOptions) {
	t.Helper()
	for _, problem := range checkKeysReferencedExist(dir, fsys, opts) {
		t.Error(problem)
	}
}

func checkKeysReferencedExist(dir string, fsys fs.FS, opts KeyCheckOptions) []string {
	byLang, err := parseAllLocaleFiles(fsys)
	if err != nil {
		return []string{fmt.Sprintf("parse locale catalogs: %v", err)}
	}
	enMsgs, ok := byLang[i18n.CodeEnglish]
	if !ok {
		return []string{"missing English locale catalog"}
	}

	receivers := opts.Receivers
	if len(receivers) == 0 {
		receivers = []string{"catalog", "ui18n"}
	}
	receiverSet := make(map[string]bool, len(receivers))
	for _, r := range receivers {
		receiverSet[r] = true
	}

	var problems []string
	referenced := map[string]bool{}
	fset := token.NewFileSet()
	parsedFiles := 0

	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			base := d.Name()
			if base == ".git" || base == "testdata" || base == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		parsedFiles++
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			method := sel.Sel.Name
			if method != "T" && method != "Tf" && method != "Tp" {
				return true
			}
			if !matchesReceiver(sel.X, receiverSet) {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			key, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			referenced[key] = true
			if _, exists := enMsgs[key]; !exists {
				pos := fset.Position(lit.Pos())
				problems = append(problems, fmt.Sprintf("%s:%d: references unknown i18n key %q", filepath.ToSlash(pos.Filename), pos.Line, key))
			}
			return true
		})
		return nil
	})
	if err != nil {
		return []string{fmt.Sprintf("walk %s: %v", dir, err)}
	}
	if parsedFiles == 0 {
		return []string{fmt.Sprintf("parsed zero Go files under %s", dir)}
	}

	if opts.CheckUnused {
		for _, id := range sortedKeys(enMsgs) {
			if referenced[id] {
				continue
			}
			ignored := false
			for _, prefix := range opts.IgnoreUnusedPrefixes {
				if strings.HasPrefix(id, prefix) {
					ignored = true
					break
				}
			}
			if !ignored {
				problems = append(problems, fmt.Sprintf("catalog key %q is never referenced by a static literal call under %s", id, dir))
			}
		}
	}

	return problems
}

func matchesReceiver(expr ast.Expr, allowed map[string]bool) bool {
	switch x := expr.(type) {
	case *ast.Ident:
		return allowed[x.Name]
	case *ast.SelectorExpr:
		return allowed[x.Sel.Name]
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "For" {
			return matchesReceiver(sel.X, allowed)
		}
	}
	return false
}

func parseAllLocaleFiles(fsys fs.FS) (map[string]map[string]*goi18n.Message, error) {
	if fsys == nil {
		return nil, fmt.Errorf("locale filesystem is nil")
	}
	paths, err := fs.Glob(fsys, "locales/*.toml")
	if err != nil {
		return nil, fmt.Errorf("glob locales/*.toml: %w", err)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no TOML locale files found under locales/*.toml")
	}
	sort.Strings(paths)

	unmarshalFuncs := map[string]goi18n.UnmarshalFunc{
		"toml": toml.Unmarshal,
	}
	byLang := map[string]map[string]*goi18n.Message{}
	for _, p := range paths {
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		mf, err := goi18n.ParseMessageFileBytes(data, p, unmarshalFuncs)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", p, err)
		}
		_, code := i18n.Canonicalize(mf.Tag)
		if base, conf := mf.Tag.Base(); conf == language.No || (base.String() != i18n.CodeEnglish && base.String() != i18n.CodeFrench) {
			return nil, fmt.Errorf("locale file %s has unsupported language tag %q", p, mf.Tag)
		}
		if byLang[code] == nil {
			byLang[code] = map[string]*goi18n.Message{}
		}
		for _, m := range mf.Messages {
			if _, dup := byLang[code][m.ID]; dup {
				return nil, fmt.Errorf("duplicate message key %q for locale %q (in %s)", m.ID, code, p)
			}
			byLang[code][m.ID] = m
		}
	}
	return byLang, nil
}

func nonEmptyPluralForms(m *goi18n.Message) map[string]string {
	forms := map[string]string{}
	if m.Zero != "" {
		forms["zero"] = m.Zero
	}
	if m.One != "" {
		forms["one"] = m.One
	}
	if m.Two != "" {
		forms["two"] = m.Two
	}
	if m.Few != "" {
		forms["few"] = m.Few
	}
	if m.Many != "" {
		forms["many"] = m.Many
	}
	if m.Other != "" {
		forms["other"] = m.Other
	}
	return forms
}

func extractTemplateVars(src, leftDelim, rightDelim string) ([]string, error) {
	tpl, err := template.New("msg").Delims(leftDelim, rightDelim).Parse(src)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var walk func(n parse.Node)
	walk = func(n parse.Node) {
		if n == nil {
			return
		}
		switch node := n.(type) {
		case *parse.ListNode:
			if node == nil {
				return
			}
			for _, child := range node.Nodes {
				walk(child)
			}
		case *parse.ActionNode:
			walk(node.Pipe)
		case *parse.PipeNode:
			if node == nil {
				return
			}
			for _, cmd := range node.Cmds {
				walk(cmd)
			}
		case *parse.CommandNode:
			for _, arg := range node.Args {
				walk(arg)
			}
		case *parse.FieldNode:
			if len(node.Ident) > 0 {
				seen[strings.Join(node.Ident, ".")] = true
			}
		case *parse.ChainNode:
			walk(node.Node)
		case *parse.IfNode:
			walk(node.Pipe)
			walk(node.List)
			walk(node.ElseList)
		case *parse.RangeNode:
			walk(node.Pipe)
			walk(node.List)
			walk(node.ElseList)
		case *parse.WithNode:
			walk(node.Pipe)
			walk(node.List)
			walk(node.ElseList)
		}
	}
	for _, t := range tpl.Templates() {
		if t.Tree != nil {
			walk(t.Tree.Root)
		}
	}
	return sortedKeys(seen), nil
}

func setDummyVar(m map[string]any, dotted string, val any) {
	parts := strings.Split(dotted, ".")
	cur := m
	for i := 0; i < len(parts)-1; i++ {
		next, ok := cur[parts[i]].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[parts[i]] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = val
}

func cloneDummyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if sub, ok := v.(map[string]any); ok {
			out[k] = cloneDummyMap(sub)
		} else {
			out[k] = v
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
