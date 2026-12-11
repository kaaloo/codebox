package plugins

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestPackagesPluginsDependencyBoundary enforces that the root packages/plugins
// contract package depends exclusively on the Go standard library, and that its
// helper subpackages never import applications, concrete plugins, or arbitrary
// third-party modules (only stdlib, root packages/plugins, and golang.org/x/sys
// for Windows filesystem error classification).
func TestPackagesPluginsDependencyBoundary(t *testing.T) {
	const rootModule = "github.com/etalab-ia/codebox/packages/plugins"
	fset := token.NewFileSet()
	rootParsed := 0
	subpkgParsed := 0

	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		dir := filepath.ToSlash(filepath.Dir(path))
		isRoot := dir == "."
		if isRoot {
			rootParsed++
		} else {
			subpkgParsed++
		}
		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", path, err)
			}
			isStdlib := !strings.Contains(strings.Split(importPath, "/")[0], ".")
			if isStdlib {
				continue
			}
			if isRoot {
				t.Errorf("root contract file %s imports non-stdlib package %q", path, importPath)
				continue
			}
			if importPath == rootModule || strings.HasPrefix(importPath, "golang.org/x/sys/") {
				continue
			}
			t.Errorf("helper subpackage file %s imports disallowed package %q", path, importPath)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk packages/plugins: %v", err)
	}
	if rootParsed == 0 {
		t.Fatal("parsed zero root packages/plugins files")
	}
	if subpkgParsed == 0 {
		t.Fatal("parsed zero helper subpackage files")
	}
}
