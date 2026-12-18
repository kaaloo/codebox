package codebox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestValidatePinnedImageRef(t *testing.T) {
	t.Parallel()

	validDigest := strings.Repeat("a", 64)
	valid := []string{
		"ghcr.io/etalab-ia/codebox-guest@sha256:" + validDigest,
		"ghcr.io/etalab-ia/codebox-guest:sha-abc123@sha256:" + validDigest,
	}
	for _, ref := range valid {
		if err := ValidatePinnedImageRef(ref); err != nil {
			t.Fatalf("ValidatePinnedImageRef(%q) unexpected error: %v", ref, err)
		}
	}

	invalid := []string{
		"ghcr.io/etalab-ia/codebox-guest:latest",
		"ghcr.io/etalab-ia/codebox-guest:v1",
		"ghcr.io/etalab-ia/codebox-guest:latest@sha256:" + validDigest,
		"ghcr.io/etalab-ia/codebox-guest@sha256:" + strings.Repeat("A", 64),
		"ghcr.io/etalab-ia/codebox-guest@sha256:short",
		"@sha256:" + validDigest,
		"ghcr.io/etalab-ia/codebox-guest @sha256:" + validDigest,
	}
	for _, ref := range invalid {
		if err := ValidatePinnedImageRef(ref); err == nil {
			t.Fatalf("ValidatePinnedImageRef(%q) accepted unpinned/invalid reference", ref)
		}
	}
}

func TestDefaultGuestImagesArePrebakedAndDigestPinned(t *testing.T) {
	t.Parallel()

	for name, ref := range map[string]string{
		"msbBaseImage":        msbBaseImage,
		"msbBrowserBaseImage": msbBrowserBaseImage,
		"msbImage":            msbImage,
		"msbBrowserImage":     msbBrowserImage,
	} {
		if err := ValidatePinnedImageRef(ref); err != nil {
			t.Fatalf("%s (%q) failed ValidatePinnedImageRef: %v", name, ref, err)
		}
	}
	if !strings.HasPrefix(msbImage, "ghcr.io/shangrila-labs/codebox-guest@sha256:") {
		t.Fatalf("msbImage = %q, want prebaked ghcr.io/shangrila-labs/codebox-guest@sha256:...", msbImage)
	}
	if !strings.HasPrefix(msbBrowserImage, "ghcr.io/shangrila-labs/codebox-guest-browser@sha256:") {
		t.Fatalf("msbBrowserImage = %q, want prebaked ghcr.io/shangrila-labs/codebox-guest-browser@sha256:...", msbBrowserImage)
	}
}

func TestLoadConfigGuestImageOverrides(t *testing.T) {
	t.Parallel()

	digest := strings.Repeat("0", 64)
	customGuest := "ghcr.io/etalab-ia/codebox-guest@sha256:" + digest
	customBrowser := "ghcr.io/etalab-ia/codebox-guest-browser@sha256:" + digest

	cfg := LoadConfig(func(k string) (string, bool) {
		switch k {
		case "CODEBOX_GUEST_IMAGE":
			return customGuest, true
		case "CODEBOX_BROWSER_IMAGE":
			return customBrowser, true
		default:
			return "", false
		}
	})
	if cfg.GuestImageErr != nil {
		t.Fatalf("unexpected GuestImageErr: %v", cfg.GuestImageErr)
	}
	if got := msbImageForConfig(cfg, nil); got != customGuest {
		t.Fatalf("msbImageForConfig(standard) = %q, want %q", got, customGuest)
	}
	if got := msbImageForConfig(cfg, []string{"chrome-devtools"}); got != customBrowser {
		t.Fatalf("msbImageForConfig(browser) = %q, want %q", got, customBrowser)
	}

	badCfg := LoadConfig(func(k string) (string, bool) {
		if k == "CODEBOX_GUEST_IMAGE" {
			return "ghcr.io/etalab-ia/codebox-guest:latest", true
		}
		return "", false
	})
	if badCfg.GuestImageErr == nil {
		t.Fatal("expected GuestImageErr for floating tag")
	}
}

func TestGuestPrepSkipsNetworkInstallsOnPrebakedImage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script test")
	}
	t.Parallel()

	// Exercise the browser-guest-prep prebaked fast-path and standard guest-prep
	// guards in an isolated fake root/PATH where apk, apt-get, curl, and npm
	// fail unconditionally if invoked.
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	stateDir := filepath.Join(tmp, "var/lib/codebox")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Failing stubs for every network package manager / downloader.
	for _, cmd := range []string{"apk", "apt-get", "curl", "npm"} {
		script := "#!/bin/sh\necho \"unexpected network command: " + cmd + " $*\" >&2\nexit 99\n"
		if err := os.WriteFile(filepath.Join(binDir, cmd), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Stub prebaked binaries returning exact pinned versions.
	if err := os.WriteFile(filepath.Join(binDir, "opencode"), []byte("#!/bin/sh\necho 'opencode v"+OpenCodeVersion+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "pi"), []byte("#!/bin/sh\necho '"+PiVersion+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "chrome-devtools-mcp"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Prebaked markers inside the fake state directory.
	if err := os.WriteFile(filepath.Join(stateDir, "toolchain-ready"), []byte("prebaked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "prebaked-browser-mcps"), []byte("chrome-devtools-mcp@1.10.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rewriteStatePath := func(s string) string {
		return strings.ReplaceAll(s, "/var/lib/codebox", stateDir)
	}

	homeDir := filepath.Join(tmp, "home")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	baseEnv := []string{
		"PATH=" + binDir + ":/usr/bin:/bin",
		"HOME=" + homeDir,
		"CODEBOX_OPENCODE_VERSION=" + OpenCodeVersion,
		"CODEBOX_PI_VERSION=" + PiVersion,
		"CODEBOX_PI_MODELS_JSON={}",
		"CODEBOX_PI_SETTINGS_JSON={}",
		"CODEBOX_PI_MCP_JSON={}",
		"CODEBOX_PI_CONFIG_FINGERPRINT=fp-pi",
		"CODEBOX_BROWSER_MCP_PACKAGES=chrome-devtools-mcp@1.10.1",
		"CODEBOX_BROWSER_MCP_BINARIES=chrome-devtools-mcp",
		"CODEBOX_BROWSER_MCP_FINGERPRINT=fp-browser",
	}

	for name, script := range map[string]string{
		"guest-prep.sh":         rewriteStatePath(guestPrepScript),
		"pi-guest-prep.sh":      rewriteStatePath(piGuestPrepScript),
		"browser-guest-prep.sh": rewriteStatePath(browserGuestPrepScript),
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("/bin/sh", "-c", script)
			cmd.Env = baseEnv
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s failed on prebaked markers (should make zero network calls): %v\noutput:\n%s", name, err, out)
			}
		})
	}

	// Confirm browser-mcps-ready marker was stamped from the prebaked list.
	gotMarker, err := os.ReadFile(filepath.Join(stateDir, "browser-mcps-ready"))
	if err != nil {
		t.Fatalf("browser-mcps-ready not written: %v", err)
	}
	if strings.TrimSpace(string(gotMarker)) != "fp-browser" {
		t.Fatalf("browser-mcps-ready = %q, want %q", strings.TrimSpace(string(gotMarker)), "fp-browser")
	}
}

func TestBrowserGuestPrepReconcilesStalePrebakedOpenCodeAndMCPs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX guest prep script runs inside Linux microVMs")
	}
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "var-lib-codebox")
	optDir := filepath.Join(tmp, "opt-codebox")
	usrLocalBin := filepath.Join(tmp, "usr-local-bin")
	toolBin := filepath.Join(tmp, "tool-bin")
	homeDir := filepath.Join(tmp, "home")
	for _, d := range []string{stateDir, filepath.Join(optDir, "opencode-prebaked", "bin"), filepath.Join(optDir, "browser-mcps", "node_modules", ".bin"), usrLocalBin, toolBin, homeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Prebaked markers with older versions than the CLI requires.
	if err := os.WriteFile(filepath.Join(stateDir, "toolchain-ready"), []byte("prebaked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "prebaked-browser-mcps"), []byte("chrome-devtools-mcp@1.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Stale prebaked OpenCode and browser MCP symlinks under /usr/local/bin.
	prebakedOC := filepath.Join(optDir, "opencode-prebaked", "bin", "opencode")
	if err := os.WriteFile(prebakedOC, []byte("#!/bin/sh\necho 'opencode v0.0.1-stale'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(prebakedOC, filepath.Join(usrLocalBin, "opencode")); err != nil {
		t.Fatal(err)
	}
	prebakedMCP := filepath.Join(optDir, "browser-mcps", "node_modules", ".bin", "chrome-devtools-mcp")
	if err := os.WriteFile(prebakedMCP, []byte("#!/bin/sh\necho stale-mcp\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(prebakedMCP, filepath.Join(usrLocalBin, "chrome-devtools-mcp")); err != nil {
		t.Fatal(err)
	}

	// Fake npm enforces private --prefix (fails with EEXIST if called without
	// --prefix, reproducing npm refusing to overwrite non-npm symlinks in
	// /usr/local/bin) and installs the requested binary into <prefix>/bin/.
	npmLog := filepath.Join(tmp, "npm.log")
	fakeNPM := fmt.Sprintf(`#!/bin/sh
set -eu
printf '%%s\n' "$*" >> %q
prefix=""
pkg=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --prefix)
      prefix="$2"
      shift 2
      ;;
    -*)
      shift
      ;;
    install)
      shift
      ;;
    *)
      pkg="$1"
      shift
      ;;
  esac
done
if [ -z "$prefix" ]; then
  echo "npm ERR! EEXIST: file already exists in /usr/local/bin" >&2
  exit 1
fi
mkdir -p "$prefix/bin"
case "$pkg" in
  @opencode/cli@*)
    ver="${pkg#@opencode/cli@}"
    printf '#!/bin/sh\necho "opencode v%%s"\n' "$ver" > "$prefix/bin/opencode"
    chmod 0755 "$prefix/bin/opencode"
    ;;
  chrome-devtools-mcp@*)
    printf '#!/bin/sh\necho upgraded-mcp\n' > "$prefix/bin/chrome-devtools-mcp"
    chmod 0755 "$prefix/bin/chrome-devtools-mcp"
    ;;
esac
`, npmLog)
	if err := os.WriteFile(filepath.Join(toolBin, "npm"), []byte(fakeNPM), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolBin, "git"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	script := strings.NewReplacer(
		"/var/lib/codebox", stateDir,
		"/opt/codebox", optDir,
		"/usr/local/bin", usrLocalBin,
	).Replace(browserGuestPrepScript)

	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = []string{
		"PATH=" + usrLocalBin + ":" + toolBin + ":/usr/bin:/bin",
		"HOME=" + homeDir,
		"CODEBOX_OPENCODE_VERSION=" + OpenCodeVersion,
		"CODEBOX_BROWSER_MCP_PACKAGES=chrome-devtools-mcp@1.10.1",
		"CODEBOX_BROWSER_MCP_BINARIES=chrome-devtools-mcp",
		"CODEBOX_BROWSER_MCP_FINGERPRINT=fp-browser-upgraded",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("browser-guest-prep.sh failed reconciling stale prebaked image: %v\noutput:\n%s", err, out)
	}

	// Verify OpenCode was upgraded and now reports the managed version.
	ocOut, err := exec.Command(filepath.Join(usrLocalBin, "opencode"), "--version").CombinedOutput()
	if err != nil || strings.TrimSpace(string(ocOut)) != "opencode v"+OpenCodeVersion {
		t.Fatalf("upgraded opencode --version = %q (err=%v), want %q", strings.TrimSpace(string(ocOut)), err, "opencode v"+OpenCodeVersion)
	}
	// Verify chrome-devtools-mcp symlink was atomically pointed at the private npm prefix.
	mcpOut, err := exec.Command(filepath.Join(usrLocalBin, "chrome-devtools-mcp")).CombinedOutput()
	if err != nil || strings.TrimSpace(string(mcpOut)) != "upgraded-mcp" {
		t.Fatalf("upgraded chrome-devtools-mcp = %q (err=%v), want upgraded-mcp", strings.TrimSpace(string(mcpOut)), err)
	}
	logBytes, err := os.ReadFile(npmLog)
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(logBytes)
	if !strings.Contains(logStr, "--prefix "+filepath.Join(optDir, "opencode")) {
		t.Fatalf("expected npm to upgrade OpenCode in private prefix; log:\n%s", logStr)
	}
	if !strings.Contains(logStr, "--prefix "+filepath.Join(optDir, "browser-mcps-npm")) {
		t.Fatalf("expected npm to upgrade browser MCP in private prefix; log:\n%s", logStr)
	}
}
