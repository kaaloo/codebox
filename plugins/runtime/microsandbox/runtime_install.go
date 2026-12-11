package microsandbox

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
	"golang.org/x/term"
)

// msbRuntimeReleaseURL is the upstream Microsandbox release the runtime is
// fetched from. Upstream publishes immutable releases, so the archives cannot
// be swapped after publication, and GitHub issues a Sigstore-signed release
// attestation covering them (see msb-runtime-watch.yml). The download is
// nevertheless verified against the digest baked in msbRuntimeArtifactFor
// before extraction: that digest is the trust anchor, and the download source
// is untrusted by design. A local mirror is deliberately not kept, because it
// would not add any guarantee.
const (
	msbRuntimeVersion     = "0.8.4"
	msbRuntimeReleaseURL  = "https://github.com/superradcompany/microsandbox/releases/download/v0.8.4"
	msbRuntimeHTTPTimeout = 5 * time.Minute
	msbRuntimeMaxArchive  = 128 << 20
	msbRuntimeMaxFile     = 64 << 20

	// RuntimeVersion is the pinned upstream Microsandbox hosted runtime version
	// expected to match the embedded Go SDK.
	RuntimeVersion = msbRuntimeVersion
)

type msbRuntimeArtifact struct {
	name       string
	sha256     string
	msbName    string
	libName    string
	libSymlink [][2]string
}

func msbRuntimeArtifactFor(goos, goarch string) (msbRuntimeArtifact, error) {
	platform := ""
	switch goarch {
	case "amd64":
		platform = "x86_64"
	case "arm64":
		platform = "aarch64"
	default:
		return msbRuntimeArtifact{}, fmt.Errorf("unsupported Microsandbox architecture: %s", goarch)
	}

	var artifact msbRuntimeArtifact
	switch goos + "/" + goarch {
	case "darwin/arm64":
		artifact = msbRuntimeArtifact{
			sha256:     "2fb3b4ef8f7b5564f9558f2e93a647f3aee23ed20eb63558717bd0509ee8f569",
			msbName:    "msb",
			libName:    "libkrunfw.5.dylib",
			libSymlink: [][2]string{{"libkrunfw.dylib", "libkrunfw.5.dylib"}},
		}
	case "linux/arm64":
		artifact = msbRuntimeArtifact{
			sha256:  "f5fde4a34c49e47aa4261787aab103fcb091023eec2c8992afb1bf8f36918472",
			msbName: "msb",
			libName: "libkrunfw.so.5.6.1",
			libSymlink: [][2]string{
				{"libkrunfw.so.5", "libkrunfw.so.5.6.1"},
				{"libkrunfw.so", "libkrunfw.so.5"},
			},
		}
	case "linux/amd64":
		artifact = msbRuntimeArtifact{
			sha256:  "1061fdaff3012ce365ba9bbaf2efeb065d2f0eb9666e4e91253412f9b18533c0",
			msbName: "msb",
			libName: "libkrunfw.so.5.6.1",
			libSymlink: [][2]string{
				{"libkrunfw.so.5", "libkrunfw.so.5.6.1"},
				{"libkrunfw.so", "libkrunfw.so.5"},
			},
		}
	case "windows/arm64":
		artifact = msbRuntimeArtifact{
			sha256:  "90feb0799ad8e7fb39a071b35038bb47d58408662de93551b35b783dbfb59d2f",
			msbName: "msb.exe",
			libName: "libkrunfw.dll",
		}
	case "windows/amd64":
		artifact = msbRuntimeArtifact{
			sha256:  "96acdfb649e0ded0d0bef100e458fe18932debd34c290246a8598fa2a12ccdf8",
			msbName: "msb.exe",
			libName: "libkrunfw.dll",
		}
	default:
		return msbRuntimeArtifact{}, fmt.Errorf("unsupported Microsandbox platform: %s/%s", goos, goarch)
	}
	artifact.name = fmt.Sprintf("microsandbox-%s-%s.tar.gz", goos, platform)
	return artifact, nil
}

// SDKVersion returns the Microsandbox SDK version this build embeds. It backs
// the hidden -print-msb-sdk-version CLI flag used by CI to compare the
// embedded SDK against the latest upstream release.
func SDKVersion() string {
	return msb.SDKVersion()
}

// EnsureRuntime verifies or installs the pinned managed Microsandbox runtime
// (or validates explicit MSB_PATH/MSB_LIBKRUNFW_PATH overrides).
func EnsureRuntime(ctx context.Context) error {
	return ensureMSBRuntime(ctx, nil)
}

func ensureMSBRuntime(ctx context.Context, client *http.Client) error {
	if msb.SDKVersion() != msbRuntimeVersion {
		return fmt.Errorf("Microsandbox SDK/runtime version mismatch: SDK %s, hosted runtime %s", msb.SDKVersion(), msbRuntimeVersion)
	}
	if external, err := validateExternalMSBRuntime(ctx); external || err != nil {
		return err
	}

	artifact, err := msbRuntimeArtifactFor(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	home, err := msbRuntimeHome()
	if err != nil {
		return err
	}

	if managedMSBRuntimeTrusted(home, artifact) {
		if _, err := msb.ResolveRuntime(msb.RuntimeConfig{}); err == nil {
			return nil
		}
		_ = os.Remove(msbRuntimeMarker(home))
	}

	fmt.Println(catalog.Tf("progress.downloading_sandbox", map[string]any{"Version": msbRuntimeVersion}))
	if client == nil {
		client = &http.Client{Timeout: msbRuntimeHTTPTimeout}
	}
	if err := downloadAndInstallMSBRuntime(ctx, client, home, artifact); err != nil {
		return err
	}
	if _, err := msb.ResolveRuntime(msb.RuntimeConfig{}); err != nil {
		_ = os.Remove(msbRuntimeMarker(home))
		return fmt.Errorf("validating installed Microsandbox runtime: %w", err)
	}
	return writeMSBRuntimeMarker(home, artifact)
}

// validateExternalMSBRuntime preserves the SDK's direct path overrides as an
// explicit alternative to the managed, verified download.
func validateExternalMSBRuntime(ctx context.Context) (bool, error) {
	msbPath := os.Getenv("MSB_PATH")
	libPath := os.Getenv("MSB_LIBKRUNFW_PATH")
	if msbPath == "" && libPath == "" {
		return false, nil
	}
	if msbPath == "" || libPath == "" {
		return true, fmt.Errorf("set both MSB_PATH and MSB_LIBKRUNFW_PATH for a manually installed Microsandbox runtime")
	}
	for name, file := range map[string]string{"MSB_PATH": msbPath, "MSB_LIBKRUNFW_PATH": libPath} {
		info, err := os.Stat(file)
		if err != nil {
			return true, fmt.Errorf("%s points to %s: %w", name, file, err)
		}
		if !info.Mode().IsRegular() {
			return true, fmt.Errorf("%s must point to a regular file: %s", name, file)
		}
	}
	version, err := installedMSBVersion(ctx, msbPath)
	if err != nil {
		return true, err
	}
	if version != msbRuntimeVersion {
		return true, fmt.Errorf("MSB_PATH reports msb %s; codebox requires msb %s", version, msbRuntimeVersion)
	}
	return true, nil
}

// ValidateInstalledRuntime performs read-only integrity, provenance, and
// version validation of the managed or external Microsandbox runtime without
// downloading or mutating trust markers.
func ValidateInstalledRuntime(ctx context.Context) error {
	return validateInstalledMSBRuntime(ctx)
}

// validateInstalledMSBRuntime checks the selected runtime without repairing,
// downloading, or changing its provenance marker.
func validateInstalledMSBRuntime(ctx context.Context) error {
	if msb.SDKVersion() != msbRuntimeVersion {
		return fmt.Errorf("Microsandbox SDK/runtime version mismatch: SDK %s, hosted runtime %s", msb.SDKVersion(), msbRuntimeVersion)
	}
	if external, err := validateExternalMSBRuntime(ctx); external || err != nil {
		return err
	}
	artifact, err := msbRuntimeArtifactFor(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	home, err := msbRuntimeHome()
	if err != nil {
		return err
	}
	if !managedMSBRuntimeTrusted(home, artifact) {
		return fmt.Errorf("managed Microsandbox runtime is missing or failed integrity checks; run 'codebox start --runtime microsandbox' to install or repair it")
	}
	return nil
}

func installedMSBVersion(ctx context.Context, binary string) (string, error) {
	out, err := exec.CommandContext(ctx, binary, "--version").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("running %s --version: %w: %s", binary, err, strings.TrimSpace(string(out)))
	}
	version := strings.TrimSpace(string(out))
	if !strings.HasPrefix(version, "msb ") {
		return "", fmt.Errorf("unexpected output from %s --version: %q", binary, version)
	}
	return strings.TrimPrefix(version, "msb "), nil
}

func msbRuntimeHome() (string, error) {
	if home := os.Getenv("MSB_HOME"); home != "" {
		return home, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home directory: %w", err)
	}
	return filepath.Join(home, ".microsandbox"), nil
}

func msbRuntimeMarker(home string) string {
	return filepath.Join(home, fmt.Sprintf(".codebox-runtime-v%s.sha256", msbRuntimeVersion))
}

func markerContent(artifact msbRuntimeArtifact) string {
	return artifact.sha256 + "  " + artifact.name + "\n"
}

func managedMSBRuntimeTrusted(home string, artifact msbRuntimeArtifact) bool {
	marker, err := os.ReadFile(msbRuntimeMarker(home))
	if err != nil || string(marker) != markerContent(artifact) {
		return false
	}
	for _, file := range []string{
		filepath.Join(home, "bin", artifact.msbName),
		filepath.Join(home, "lib", artifact.libName),
	} {
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	for _, link := range artifact.libSymlink {
		target, err := os.Readlink(filepath.Join(home, "lib", link[0]))
		if err != nil || target != link[1] {
			return false
		}
	}
	return true
}

func downloadAndInstallMSBRuntime(ctx context.Context, client *http.Client, home string, artifact msbRuntimeArtifact) error {
	if err := os.MkdirAll(home, 0o755); err != nil {
		return fmt.Errorf("creating Microsandbox directory %s: %w", home, err)
	}
	archive, err := os.CreateTemp(home, ".codebox-msb-runtime-*.tar.gz")
	if err != nil {
		return fmt.Errorf("creating runtime download file: %w", err)
	}
	archivePath := archive.Name()
	defer os.Remove(archivePath)

	url := msbRuntimeReleaseURL + "/" + artifact.name
	reqCtx, cancel := context.WithTimeout(ctx, msbRuntimeHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		archive.Close()
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		archive.Close()
		return fmt.Errorf("downloading %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		archive.Close()
		return fmt.Errorf("downloading %s: HTTP %d", url, resp.StatusCode)
	}
	progress := &runtimeDownloadProgress{total: resp.ContentLength, enabled: term.IsTerminal(int(os.Stderr.Fd()))}
	n, err := io.Copy(archive, io.LimitReader(io.TeeReader(resp.Body, progress), msbRuntimeMaxArchive+1))
	progress.finish()
	if err != nil {
		archive.Close()
		return fmt.Errorf("downloading %s: %w", url, err)
	}
	if n > msbRuntimeMaxArchive {
		archive.Close()
		return fmt.Errorf("downloading %s: archive exceeds %d bytes", url, msbRuntimeMaxArchive)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		archive.Close()
		return err
	}
	fmt.Fprintf(os.Stderr, "  %s\n", catalog.T("progress.verifying_integrity"))
	if err := verifySHA256(archive, artifact.sha256); err != nil {
		archive.Close()
		return fmt.Errorf("verifying %s: %w", artifact.name, err)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		archive.Close()
		return err
	}
	fmt.Fprintf(os.Stderr, "  %s\n", catalog.T("progress.preparing"))
	if err := extractMSBRuntime(archive, home, artifact); err != nil {
		archive.Close()
		return fmt.Errorf("extracting %s: %w", artifact.name, err)
	}
	if err := archive.Close(); err != nil {
		return err
	}
	return nil
}

type runtimeDownloadProgress struct {
	total   int64
	read    int64
	last    time.Time
	enabled bool
}

func (p *runtimeDownloadProgress) Write(data []byte) (int, error) {
	p.read += int64(len(data))
	if p.enabled && time.Since(p.last) >= 250*time.Millisecond {
		p.render()
	}
	return len(data), nil
}

func (p *runtimeDownloadProgress) render() {
	if p.total <= 0 {
		fmt.Fprintf(os.Stderr, "\r  %s", catalog.Tf("progress.downloading_unknown_total", map[string]any{
			"Downloaded": runtimeBytes(p.read),
		}))
	} else {
		fraction := float64(p.read) / float64(p.total)
		if fraction > 1 {
			fraction = 1
		}
		filled := int(fraction * 10)
		bar := strings.Repeat("█", filled) + strings.Repeat("░", 10-filled)
		fmt.Fprintf(os.Stderr, "\r  %s", catalog.Tf("progress.downloading_bar", map[string]any{
			"Bar":        bar,
			"Downloaded": runtimeBytes(p.read),
			"Total":      runtimeBytes(p.total),
		}))
	}
	p.last = time.Now()
}

func (p *runtimeDownloadProgress) finish() {
	if p.enabled {
		p.render()
		fmt.Fprintln(os.Stderr)
	}
}

func runtimeBytes(n int64) string {
	return catalog.Tf("progress.megabytes", map[string]any{
		"Value": fmt.Sprintf("%.1f", float64(n)/(1<<20)),
	})
}

func verifySHA256(r io.Reader, expected string) error {
	hash := sha256.New()
	if _, err := io.Copy(hash, r); err != nil {
		return err
	}
	actual := fmt.Sprintf("%x", hash.Sum(nil))
	if actual != strings.ToLower(expected) {
		return fmt.Errorf("SHA-256 hash mismatch: got %s, want %s", actual, expected)
	}
	return nil
}

func extractMSBRuntime(r io.Reader, home string, artifact msbRuntimeArtifact) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("reading gzip: %w", err)
	}
	defer gz.Close()

	destinations := map[string]string{
		artifact.msbName: filepath.Join(home, "bin", artifact.msbName),
		artifact.libName: filepath.Join(home, "lib", artifact.libName),
	}
	found := make(map[string]bool, len(destinations))
	tarReader := tar.NewReader(gz)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("reading tar: %w", err)
		}
		name := path.Base(header.Name)
		destination, wanted := destinations[name]
		if !wanted {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return fmt.Errorf("%s is not a regular file", header.Name)
		}
		if found[name] {
			return fmt.Errorf("duplicate runtime file %s", name)
		}
		if err := atomicCopyFile(destination, tarReader, 0o755); err != nil {
			return err
		}
		found[name] = true
	}
	for name := range destinations {
		if !found[name] {
			return fmt.Errorf("runtime archive is missing %s", name)
		}
	}
	for _, link := range artifact.libSymlink {
		linkPath := filepath.Join(home, "lib", link[0])
		if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("removing old symlink %s: %w", linkPath, err)
		}
		if err := os.Symlink(link[1], linkPath); err != nil {
			return fmt.Errorf("creating symlink %s -> %s: %w", linkPath, link[1], err)
		}
	}
	return nil
}

func atomicCopyFile(destination string, source io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(destination), ".codebox-runtime-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	n, err := io.Copy(temp, io.LimitReader(source, msbRuntimeMaxFile+1))
	if err != nil {
		temp.Close()
		return err
	}
	if n > msbRuntimeMaxFile {
		temp.Close()
		return fmt.Errorf("runtime file exceeds %d bytes", msbRuntimeMaxFile)
	}
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		_ = os.Remove(destination)
	}
	if err := os.Rename(tempName, destination); err != nil {
		return fmt.Errorf("replacing %s: %w", destination, err)
	}
	return nil
}

func writeMSBRuntimeMarker(home string, artifact msbRuntimeArtifact) error {
	return atomicCopyFile(msbRuntimeMarker(home), strings.NewReader(markerContent(artifact)), 0o644)
}

// msbRuntimeBinary returns the path to the managed (or MSB_PATH-overridden)
// msb CLI binary for host diagnostics.
func msbRuntimeBinary() (string, error) {
	if path := os.Getenv("MSB_PATH"); path != "" {
		return path, nil
	}
	home, err := msbRuntimeHome()
	if err != nil {
		return "", err
	}
	name := "msb"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(home, "bin", name), nil
}

// RuntimeHome returns the managed Microsandbox home directory ($MSB_HOME or
// ~/.microsandbox).
func RuntimeHome() (string, error) {
	return msbRuntimeHome()
}

// ManagedRuntimeTrusted reports whether home contains the integrity-verified
// managed Microsandbox runtime for goos/goarch.
func ManagedRuntimeTrusted(home, goos, goarch string) bool {
	artifact, err := msbRuntimeArtifactFor(goos, goarch)
	if err != nil {
		return false
	}
	return managedMSBRuntimeTrusted(home, artifact)
}

// RuntimeBinary returns the path to the managed (or MSB_PATH-overridden) msb
// CLI binary.
func RuntimeBinary() (string, error) {
	return msbRuntimeBinary()
}

// InstalledVersion executes `binary --version` and parses its `msb <ver>` line.
func InstalledVersion(ctx context.Context, binary string) (string, error) {
	return installedMSBVersion(ctx, binary)
}

// IsSandboxNotFound reports whether err represents a Microsandbox SDK
// sandbox-not-found error.
func IsSandboxNotFound(err error) bool {
	return msb.IsKind(err, msb.ErrSandboxNotFound)
}

// DiagnosticSandboxLogs fetches the current status and recent log lines for a
// named Microsandbox instance for hardware-qualification diagnostics.
func DiagnosticSandboxLogs(ctx context.Context, name string) (string, []string, error) {
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = h.Close() }()
	statusStr := ""
	if status, serr := h.Status(ctx); serr == nil {
		statusStr = fmt.Sprint(status)
	}
	entries, lerr := h.Logs(ctx, msb.LogOptions{
		Tail: 100,
		Sources: []msb.LogSource{
			msb.LogSourceSystem,
			msb.LogSourceStderr,
			msb.LogSourceStdout,
			msb.LogSourceOutput,
		},
	})
	if lerr != nil {
		return statusStr, nil, lerr
	}
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, fmt.Sprintf("[%s]: %s", e.Source, strings.TrimSpace(e.Text())))
	}
	return statusStr, lines, nil
}
