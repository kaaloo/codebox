package codebox

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	opencodeplugin "github.com/etalab-ia/codebox/plugins/agent/opencode"
	piplugin "github.com/etalab-ia/codebox/plugins/agent/pi"
)

// TestInternalCodeboxRetiresLegacyEnginesAndSDKImports is an AST-level
// architecture guard ensuring the deleted legacy runtime/dispatcher/revoker/
// ACP engines and direct Microsandbox SDK lifecycle dependencies cannot creep
// back into internal/codebox.
func TestInternalCodeboxRetiresLegacyEnginesAndSDKImports(t *testing.T) {
	forbiddenDecls := map[string]bool{
		"MicrosandboxRuntime":               true,
		"NewMicrosandboxRuntime":            true,
		"NewMicrosandboxRuntimeForInstance": true,
		"AgentVM":                           true,
		"NewAgentVM":                        true,
		"NewAgentVMForInstance":             true,
		"Dispatcher":                        true,
		"NewDispatcher":                     true,
		"Backend":                           true,
		"Reconciler":                        true,
		"Revoker":                           true,
		"NewRevoker":                        true,
		"RunACP":                            true,
		"NewACPPolicyReader":                true,
		"msbClient":                         true,
		"sdkMSBClient":                      true,
		"pluginGuestClient":                 true,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read internal/codebox directory: %v", err)
	}
	fset := token.NewFileSet()
	parsedCount := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsedCount++
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", name, err)
			}
			if importPath == "github.com/superradcompany/microsandbox/sdk/go" || strings.HasPrefix(importPath, "github.com/superradcompany/microsandbox/") {
				t.Errorf("%s imports microsandbox SDK directly (%q); all Microsandbox SDK usage belongs exclusively in plugins/runtime/microsandbox", name, importPath)
			}
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && forbiddenDecls[d.Name.Name] {
					t.Errorf("%s re-introduces retired legacy symbol %s", name, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok && forbiddenDecls[ts.Name.Name] {
						t.Errorf("%s re-introduces retired legacy type %s", name, ts.Name.Name)
					}
				}
			}
		}
	}
	if parsedCount == 0 {
		t.Fatal("architecture guard parsed zero Go files")
	}

	// Ensure no retired legacy source files remain on disk.
	for _, retired := range []string{
		"dispatcher.go",
		"agentvm.go",
		"agentvmimage.go",
		"agentvmtemplate.go",
		"acp.go",
		"acp_policy.go",
		"statusbar.go",
		"revoke.go",
		"reconcile.go",
		"microsandbox_sdk.go",
		"msb_runtime_install.go",
	} {
		if _, err := os.Stat(filepath.Join(".", retired)); err == nil {
			t.Errorf("retired legacy engine file %s still exists", retired)
		}
	}
}

// TestSharedPinsMatchPluginConstants keeps the agent release pins exported for
// CI/build scripts in internal/codebox strictly synchronized with their owning
// agent plugins. Microsandbox guest image pins are checked in
// architecture_guard_microsandbox_test.go so pure-Go -tags no_microsandbox
// test runs stay decoupled from the CGO plugin.
func TestSharedPinsMatchPluginConstants(t *testing.T) {
	if OpenCodeVersion != opencodeplugin.Version {
		t.Errorf("OpenCodeVersion = %q, want opencode plugin Version %q", OpenCodeVersion, opencodeplugin.Version)
	}
	if PiPackage != piplugin.Package || PiVersion != piplugin.Version {
		t.Errorf("Pi pin = %s@%s, want pi plugin %s@%s", PiPackage, PiVersion, piplugin.Package, piplugin.Version)
	}
}

// TestCoreImportsOnlyRootPluginsPackage ensures production files in
// internal/core depend only on the root packages/plugins contract package (plus
// stdlib) and never pull in plugin helper subpackages or concrete plugins.
func TestCoreImportsOnlyRootPluginsPackage(t *testing.T) {
	const pluginsHelperPrefix = "github.com/etalab-ia/codebox/packages/plugins/"
	const internalPluginsPrefix = "github.com/etalab-ia/codebox/apps/codebox/internal/plugins/"
	const monorepoPluginsPrefix = "github.com/etalab-ia/codebox/plugins/"

	coreDir := filepath.Join("..", "core")
	entries, err := os.ReadDir(coreDir)
	if err != nil {
		t.Fatalf("read internal/core directory: %v", err)
	}
	fset := token.NewFileSet()
	parsedCount := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsedCount++
		path := filepath.Join(coreDir, name)
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", path, err)
			}
			if strings.HasPrefix(importPath, pluginsHelperPrefix) {
				t.Errorf("%s imports plugin helper subpackage %q; internal/core must import only root packages/plugins", name, importPath)
			}
			if strings.HasPrefix(importPath, internalPluginsPrefix) || strings.HasPrefix(importPath, monorepoPluginsPrefix) {
				t.Errorf("%s imports concrete plugin %q; internal/core must stay decoupled from concrete plugins", name, importPath)
			}
		}
	}
	if parsedCount == 0 {
		t.Fatal("parsed zero internal/core Go files")
	}
}

// TestMonorepoPluginBoundaries enforces monorepo plugin isolation across
// plugins/<kind>/<name>:
//   - no plugin imports another plugin (even within the same kind, where Moon's
//     implicit self-tag rule does not block sibling dependencies);
//   - no plugin imports any application module under apps/;
//   - each plugin kind only imports its own helper subpackage under packages/plugins/;
//   - every plugin directory under plugins/<kind>/<name> is listed in go.work,
//     carries a moon.yml with id "plugin-<kind>-<name>", and declares relative
//     replace directives for every local github.com/etalab-ia/codebox/* require.
func TestMonorepoPluginBoundaries(t *testing.T) {
	const (
		modulePrefix  = "github.com/etalab-ia/codebox/"
		helperPrefix  = modulePrefix + "packages/plugins/"
		pluginsPrefix = modulePrefix + "plugins/"
		appsPrefix    = modulePrefix + "apps/"
	)
	allowedHelperByKind := map[string]string{
		"agent":            helperPrefix + "agentutil",
		"provider":         helperPrefix + "openaihttp",
		"runtime":          helperPrefix + "rtutil",
		"credential-store": helperPrefix + "storeutil",
		"secret-source":    helperPrefix + "storeutil",
	}

	repoRoot := filepath.Join("..", "..", "..", "..")
	goWorkRaw, err := os.ReadFile(filepath.Join(repoRoot, "go.work"))
	if err != nil {
		t.Fatalf("read go.work: %v", err)
	}
	goWorkText := string(goWorkRaw)

	pluginsRoot := filepath.Join(repoRoot, "plugins")
	kindEntries, err := os.ReadDir(pluginsRoot)
	if err != nil {
		t.Fatalf("read plugins directory: %v", err)
	}

	fset := token.NewFileSet()
	parsedCount := 0
	pluginCount := 0
	for _, kindEntry := range kindEntries {
		if !kindEntry.IsDir() {
			continue
		}
		kind := kindEntry.Name()
		allowedHelper, knownKind := allowedHelperByKind[kind]
		if !knownKind {
			t.Errorf("unexpected plugin kind directory plugins/%s", kind)
			continue
		}
		nameEntries, err := os.ReadDir(filepath.Join(pluginsRoot, kind))
		if err != nil {
			t.Fatalf("read plugins/%s: %v", kind, err)
		}
		for _, nameEntry := range nameEntries {
			if !nameEntry.IsDir() {
				continue
			}
			pluginCount++
			name := nameEntry.Name()
			relMod := "plugins/" + kind + "/" + name
			selfMod := modulePrefix + relMod
			pluginDir := filepath.Join(pluginsRoot, kind, name)

			if !strings.Contains(goWorkText, "./"+relMod) {
				t.Errorf("%s is missing from go.work", relMod)
			}
			moonRaw, err := os.ReadFile(filepath.Join(pluginDir, "moon.yml"))
			if err != nil {
				t.Errorf("%s missing moon.yml: %v", relMod, err)
			} else {
				wantID := `id: "plugin-` + kind + `-` + name + `"`
				if !strings.Contains(string(moonRaw), wantID) {
					t.Errorf("%s/moon.yml missing expected %s", relMod, wantID)
				}
				wantTag := `- "plugin-` + kind + `"`
				if !strings.Contains(string(moonRaw), wantTag) {
					t.Errorf("%s/moon.yml missing expected tag %s", relMod, wantTag)
				}
			}

			goModRaw, err := os.ReadFile(filepath.Join(pluginDir, "go.mod"))
			if err != nil {
				t.Errorf("%s missing go.mod: %v", relMod, err)
			} else {
				goModText := string(goModRaw)
				if !strings.Contains(goModText, "module "+selfMod) {
					t.Errorf("%s/go.mod does not declare module %s", relMod, selfMod)
				}
				for _, line := range strings.Split(goModText, "\n") {
					trimmed := strings.TrimSpace(line)
					if strings.HasPrefix(trimmed, modulePrefix) && strings.HasSuffix(trimmed, " v0.0.0") {
						depMod := strings.Fields(trimmed)[0]
						depRel := strings.TrimPrefix(depMod, modulePrefix)
						wantReplace := depMod + " => ../../../" + depRel
						if !strings.Contains(goModText, wantReplace) {
							t.Errorf("%s/go.mod requires %s without relative replace %q", relMod, depMod, wantReplace)
						}
					}
				}
			}

			err = filepath.Walk(pluginDir, func(path string, info os.FileInfo, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if info.IsDir() || !strings.HasSuffix(path, ".go") {
					return nil
				}
				parsedCount++
				file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
				if err != nil {
					t.Fatalf("parse %s: %v", path, err)
				}
				for _, imp := range file.Imports {
					importPath, err := strconv.Unquote(imp.Path.Value)
					if err != nil {
						t.Fatalf("unquote import in %s: %v", path, err)
					}
					if strings.HasPrefix(importPath, appsPrefix) {
						t.Errorf("%s imports application package %q; plugins must never depend on apps/*", filepath.ToSlash(path), importPath)
					}
					if strings.HasPrefix(importPath, pluginsPrefix) && importPath != selfMod && !strings.HasPrefix(importPath, selfMod+"/") {
						t.Errorf("%s imports another plugin %q; plugins must remain isolated from sibling plugins", filepath.ToSlash(path), importPath)
					}
					if strings.HasPrefix(importPath, helperPrefix) && importPath != allowedHelper {
						t.Errorf("%s (kind %s) imports %q; only %q is allowed for this kind", filepath.ToSlash(path), kind, importPath, allowedHelper)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("walk %s: %v", pluginDir, err)
			}
		}
	}
	if pluginCount == 0 {
		t.Fatal("discovered zero plugin modules under plugins/")
	}
	if parsedCount == 0 {
		t.Fatal("parsed zero plugin Go files")
	}
}

// TestMicrosandboxSDKConfinedToRuntimePlugin enforces Layer 4 CGO isolation:
//   - outside plugins/runtime/microsandbox (and the standalone out-of-workspace
//     project-secrets native qualification fixtures), no Go source or test file
//     in apps/, packages/, or plugins/ may import the Microsandbox Go SDK;
//   - outside plugins/runtime/microsandbox, any Go file importing
//     plugins/runtime/microsandbox MUST carry a //go:build constraint that
//     excludes -tags no_microsandbox so pure-Go CGO_ENABLED=0 builds stay clean.
func TestMicrosandboxSDKConfinedToRuntimePlugin(t *testing.T) {
	const (
		sdkPrefix    = "github.com/superradcompany/microsandbox/"
		sdkExact     = "github.com/superradcompany/microsandbox/sdk/go"
		pluginExact  = "github.com/etalab-ia/codebox/plugins/runtime/microsandbox"
		pluginPrefix = pluginExact + "/"
	)

	repoRoot := filepath.Join("..", "..", "..", "..")
	skipPrefixes := []string{
		"plugins/runtime/microsandbox/",
		"apps/codebox/tests/integration/project-secrets/native/",
		"apps/codebox/tests/integration/project-secrets/native-phase3/",
		"apps/codebox/tests/integration/project-secrets/native-phase4/",
	}

	fset := token.NewFileSet()
	parsedCount := 0
	for _, root := range []string{"apps", "packages", "plugins"} {
		rootDir := filepath.Join(repoRoot, root)
		err := filepath.Walk(rootDir, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			if info.IsDir() {
				dirSlash := relSlash + "/"
				for _, skip := range skipPrefixes {
					if dirSlash == skip || strings.HasPrefix(dirSlash, skip) {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") {
				return nil
			}
			parsedCount++
			file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly|parser.ParseComments)
			if err != nil {
				t.Fatalf("parse %s: %v", relSlash, err)
			}
			importsMSBPlugin := false
			for _, imp := range file.Imports {
				importPath, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatalf("unquote import in %s: %v", relSlash, err)
				}
				if importPath == sdkExact || strings.HasPrefix(importPath, sdkPrefix) {
					t.Errorf("%s imports Microsandbox SDK %q; all Microsandbox SDK imports must remain confined to plugins/runtime/microsandbox", relSlash, importPath)
				}
				if importPath == pluginExact || strings.HasPrefix(importPath, pluginPrefix) {
					importsMSBPlugin = true
				}
			}
			if importsMSBPlugin && !fileExcludesNoMicrosandbox(file) {
				t.Errorf("%s imports %s without a //go:build constraint excluding no_microsandbox", relSlash, pluginExact)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", rootDir, err)
		}
	}
	if parsedCount == 0 {
		t.Fatal("parsed zero Go files across apps/, packages/, plugins/")
	}
}

func fileExcludesNoMicrosandbox(file *ast.File) bool {
	var expr constraint.Expr
	for _, cg := range file.Comments {
		if cg.Pos() >= file.Package {
			break
		}
		for _, c := range cg.List {
			if constraint.IsGoBuild(c.Text) {
				parsed, err := constraint.Parse(c.Text)
				if err != nil {
					return false
				}
				expr = parsed
			}
		}
	}
	if expr == nil {
		return false
	}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, cgo := range []bool{false, true} {
			if expr.Eval(func(tag string) bool {
				switch tag {
				case "no_microsandbox":
					return true
				case goos:
					return true
				case "cgo":
					return cgo
				default:
					return false
				}
			}) {
				return false
			}
		}
	}
	return true
}
