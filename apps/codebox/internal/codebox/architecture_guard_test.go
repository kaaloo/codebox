package codebox

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	opencodeplugin "github.com/etalab-ia/codebox/plugins/agent/opencode"
	piplugin "github.com/etalab-ia/codebox/plugins/agent/pi"
	msbplugin "github.com/etalab-ia/codebox/plugins/runtime/microsandbox"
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
			if importPath == "github.com/superradcompany/microsandbox/sdk/go" && name != "msb_runtime_install.go" {
				t.Errorf("%s imports microsandbox SDK directly; SDK lifecycle belongs exclusively in plugins/runtime/microsandbox (only msb_runtime_install.go may read msb.SDKVersion)", name)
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
	} {
		if _, err := os.Stat(filepath.Join(".", retired)); err == nil {
			t.Errorf("retired legacy engine file %s still exists", retired)
		}
	}
}

// TestSharedPinsMatchPluginConstants keeps the guest image and agent release
// pins exported for CI/build scripts in internal/codebox strictly synchronized
// with their owning runtime and agent plugins.
func TestSharedPinsMatchPluginConstants(t *testing.T) {
	if msbImage != msbplugin.DefaultGuestImage {
		t.Errorf("msbImage = %q, want microsandbox plugin DefaultGuestImage %q", msbImage, msbplugin.DefaultGuestImage)
	}
	if msbBrowserImage != msbplugin.DefaultBrowserImage {
		t.Errorf("msbBrowserImage = %q, want microsandbox plugin DefaultBrowserImage %q", msbBrowserImage, msbplugin.DefaultBrowserImage)
	}
	if msbBaseImage != msbplugin.UpstreamBaseImage {
		t.Errorf("msbBaseImage = %q, want microsandbox plugin UpstreamBaseImage %q", msbBaseImage, msbplugin.UpstreamBaseImage)
	}
	if msbBrowserBaseImage != msbplugin.UpstreamBrowserBaseImage {
		t.Errorf("msbBrowserBaseImage = %q, want microsandbox plugin UpstreamBrowserBaseImage %q", msbBrowserBaseImage, msbplugin.UpstreamBrowserBaseImage)
	}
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
