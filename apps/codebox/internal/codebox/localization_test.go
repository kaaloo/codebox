package codebox

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var frenchInternalProse = regexp.MustCompile(`[àâäéèêëîïôöùûüçÀÂÄÉÈÊËÎÏÔÖÙÛÜÇ]|(?i)\b(impossible|invalide|introuvable|requis|requise|manquant|manquante|échec|erreur|refusé|refusée|inconnu|inconnue|non supporté|doit être|ne peut pas|aucun|aucune|veuillez|vérifiez)\b`)

// TestGoSourcesAvoidHardcodedFrench guards the packages/i18n localization
// boundary across the entire monorepo: user-facing UI strings live in embedded
// TOML catalogs (verified by i18ntest.AssertCatalogParity and
// AssertKeysReferencedExist), and all lower-level Go errors/logs/diagnostics
// remain English-only. Hardcoded French prose must never creep back into Go
// source files.
func TestGoSourcesAvoidHardcodedFrench(t *testing.T) {
	t.Parallel()

	roots := []string{
		".",
		"../../cmd/codebox",
		"../../../../packages/plugins",
		"../../../../packages/secrets",
		"../../../../packages/i18n",
		"../../../../plugins",
		"../../../../apps/codebox-server",
		"../gatewayclient",
		"../core",
		"../ui18n",
	}
	for _, root := range roots {
		root := root
		t.Run(root, func(t *testing.T) {
			walkLocalizationRoot(t, root, func(t *testing.T, fset *token.FileSet, path string, file *ast.File) {
				ast.Inspect(file, func(node ast.Node) bool {
					switch node := node.(type) {
					case *ast.CallExpr:
						for _, index := range userFacingCallArgs(node) {
							if index < len(node.Args) {
								checkFrenchLiterals(t, fset, node.Args[index])
							}
						}
					case *ast.KeyValueExpr:
						key, ok := node.Key.(*ast.Ident)
						if ok && userFacingField(key.Name) {
							checkFrenchLiterals(t, fset, node.Value)
						}
					case *ast.ReturnStmt:
						if enclosingDisplayFunction(file, node.Pos()) {
							for _, result := range node.Results {
								checkFrenchLiterals(t, fset, result)
							}
						}
					}
					return true
				})
			})
		})
	}
}

func walkLocalizationRoot(t *testing.T, root string, inspect func(*testing.T, *token.FileSet, string, *ast.File)) {
	t.Helper()
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != root && (entry.Name() == "testdata" || entry.Name() == "tests" || strings.HasPrefix(entry.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Errorf("parse %s: %v", path, err)
			return nil
		}
		inspect(t, fset, path, file)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

func checkFrenchLiterals(t *testing.T, fset *token.FileSet, expression ast.Expr) {
	t.Helper()
	ast.Inspect(expression, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Errorf("unquote %s: %v", fset.Position(literal.Pos()), err)
			return true
		}
		if match := frenchInternalProse.FindString(text); match != "" {
			t.Errorf("%s: Go source text contains hardcoded French %q (move UI strings to TOML catalogs or keep internal errors in English): %s", fset.Position(literal.Pos()), match, strconv.Quote(text))
		}
		return true
	})
}

func userFacingCallArgs(call *ast.CallExpr) []int {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	name := selector.Sel.Name
	if ident, ok := selector.X.(*ast.Ident); ok {
		switch ident.Name {
		case "fmt":
			switch name {
			case "Errorf", "Printf", "Sprintf":
				if name == "Sprintf" {
					return nil // Covered when nested in a display call.
				}
				return []int{0}
			case "Fprintf":
				return []int{1}
			case "Print", "Println":
				return allArgIndexes(call.Args)
			case "Fprint", "Fprintln":
				indexes := allArgIndexes(call.Args[1:])
				for index := range indexes {
					indexes[index]++
				}
				return indexes
			}
		case "errors":
			if name == "New" {
				return []int{0}
			}
		case "http":
			if name == "Error" {
				return []int{1}
			}
		}
	}

	switch name {
	case "Say", "say", "print", "AddWarning", "Title", "Description", "Placeholder", "PrintErr", "PrintErrf", "PrintErrln":
		return []int{0}
	case "warn":
		return []int{0, 1}
	case "storeErrorf":
		return []int{3}
	case "writeError":
		return []int{3}
	}
	return nil
}

func allArgIndexes(args []ast.Expr) []int {
	indexes := make([]int, len(args))
	for index := range args {
		indexes[index] = index
	}
	return indexes
}

func userFacingField(name string) bool {
	switch name {
	case "Short", "Long", "Example", "Title", "Description", "Summary", "Reason":
		return true
	}
	return false
}

func enclosingDisplayFunction(file *ast.File, position token.Pos) bool {
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || position < function.Pos() || position > function.End() {
			continue
		}
		name := function.Name.Name
		if name == "Error" || name == "String" {
			return true
		}
		for _, marker := range []string{"Format", "Screen", "Preview", "Summary", "Message", "Warning", "Title", "Description", "Line"} {
			if strings.Contains(name, marker) {
				return true
			}
		}
	}
	return false
}
