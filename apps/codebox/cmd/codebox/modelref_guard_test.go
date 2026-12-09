package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCmdCodeboxUsesTypedModelRefResolution statically guards against
// reintroducing ad-hoc string-based model reference parsing in cmd/codebox.
// Model references must go through typed plugin.ModelRef / core.ResolveModelRef
// helpers so custom instance IDs (such as openrouter/... or ollama/...) and
// slash-containing model IDs are never misclassified as built-in providers.
func TestCmdCodeboxUsesTypedModelRefResolution(t *testing.T) {
	forbidden := map[string]bool{
		"SplitModelRef":    true,
		"ProviderModelRef": true,
		"ModelRefProvider": true,
		"ProviderModelID":  true,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read cmd/codebox dir: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Clean(name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkgIdent, ok := sel.X.(*ast.Ident)
			if !ok || pkgIdent.Name != "codebox" {
				return true
			}
			if forbidden[sel.Sel.Name] {
				pos := fset.Position(sel.Pos())
				t.Errorf("%s:%d: forbidden legacy model-ref helper codebox.%s; use core.ResolveModelRef / core.ParseBuiltinModelRef / plugin.FormatModelRef", name, pos.Line, sel.Sel.Name)
			}
			return true
		})
	}
}

// TestCmdCodeboxConstructsPluginRegistryThroughInvocation ensures production
// CLI code constructs the plugin registry in a single place (InvocationContext)
// instead of rebuilding ad-hoc registries per subcommand.
func TestCmdCodeboxConstructsPluginRegistryThroughInvocation(t *testing.T) {
	allowed := map[string]bool{
		"invocation.go": true,
		"registry.go":   true,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read cmd/codebox dir: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || allowed[name] {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Clean(name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			ident, ok := call.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			if ident.Name == "newPluginRegistry" {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d: direct newPluginRegistry() call in production CLI code; thread InvocationContext instead", name, pos.Line)
			}
			return true
		})
	}
}
