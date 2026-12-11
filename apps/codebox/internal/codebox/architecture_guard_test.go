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

	opencodeplugin "github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/opencode"
	piplugin "github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/pi"
	msbplugin "github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/microsandbox"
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
				t.Errorf("%s imports microsandbox SDK directly; SDK lifecycle belongs exclusively in internal/plugins/runtime/microsandbox (only msb_runtime_install.go may read msb.SDKVersion)", name)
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

// TestPluginAxisHelperBoundaries ensures each plugin axis only imports its own
// helper subpackage under packages/plugins (never another axis's utilities).
func TestPluginAxisHelperBoundaries(t *testing.T) {
	const helperPrefix = "github.com/etalab-ia/codebox/packages/plugins/"
	allowedHelperByAxis := map[string]string{
		"agent":    helperPrefix + "agentutil",
		"provider": helperPrefix + "openaihttp",
		"runtime":  helperPrefix + "rtutil",
		"secrets":  helperPrefix + "storeutil",
	}

	pluginsRoot := filepath.Join("..", "plugins")
	fset := token.NewFileSet()
	parsedCount := 0
	for axis, allowedHelper := range allowedHelperByAxis {
		axisDir := filepath.Join(pluginsRoot, axis)
		err := filepath.Walk(axisDir, func(path string, info os.FileInfo, walkErr error) error {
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
				if strings.HasPrefix(importPath, helperPrefix) && importPath != allowedHelper {
					t.Errorf("%s (axis %s) imports %q; only %q is allowed for this axis", filepath.ToSlash(path), axis, importPath, allowedHelper)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", axisDir, err)
		}
	}
	if parsedCount == 0 {
		t.Fatal("parsed zero plugin Go files")
	}
}
