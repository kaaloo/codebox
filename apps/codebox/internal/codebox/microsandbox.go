package codebox

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	// msbBaseImage and msbBrowserBaseImage are the digest-pinned upstream base
	// images built on by deploy/guest-images/{standard,browser}/Dockerfile.
	msbBaseImage        = "ghcr.io/anomalyco/opencode@sha256:b34342987ca889fc2cc19cbc046eefc2418e5980a3d696e209fbb401a288f631"
	msbBrowserBaseImage = "debian:bookworm-slim@sha256:3783cc01769c7b2b1b83a5c5ad96c815348e28ed7da68e2e3687004faa906251"

	// msbImage and msbBrowserImage are the prebaked multi-arch Codebox guest
	// images published by .github/workflows/build-guest-images.yml (#549).
	// They bake in the pinned toolchain, OpenCode, Pi (standard), Chromium and
	// chrome-devtools-mcp (browser), and gh so cold boots require zero runtime
	// package-manager network calls under strict egress (#552).
	msbImage        = "ghcr.io/shangrila-labs/codebox-guest@sha256:4c20e24b2ad3baa780683b3c8e0948160502f31a0b025b5b48c5db99a5ffabe5"
	msbBrowserImage = "ghcr.io/shangrila-labs/codebox-guest-browser@sha256:0581320eca707b6249bb83da148cf52d885f4f885eadf36c23b6dc3580934c17"

	msbBrowserAptSnapshot = "20261002T000000Z"
	// Chromium point releases differ between architectures in the pinned
	// snapshot (bookworm-security carries .92 for amd64 and .57 for arm64),
	// so the package pin is per-architecture like the Node SHA-256 below.
	msbBrowserChromiumPackageVersionAMD64 = "154.0.8037.92-1~deb12u1"
	msbBrowserChromiumPackageVersionARM64 = "154.0.8037.57-1~deb12u1"
	msbBrowserChromiumVersionAMD64        = "154.0.8037.92"
	msbBrowserChromiumVersionARM64        = "154.0.8037.57"
	msbBrowserFontsLiberationVersion      = "1:1.07.4-11"
	msbBrowserNodeVersion                 = "22.14.0"
	msbBrowserNodeNPMVersion              = "10.9.2"
	msbBrowserNodeSHA256AMD64             = "69b09dba5c8dcb05c4e4273a4340db1005abeafe3927efda2bc5b249e80437ec"
	msbBrowserNodeSHA256ARM64             = "08bfbf538bad0e8cbb0269f0173cca28d705874a67a22f60b57d99dc99e30050"
	msbBrowserOpenCodeVersion             = OpenCodeVersion

	// msbSandbox is the default singleton instance name used when no project
	// identity is available.
	msbSandbox = "codebox-sandbox"

	// msbGuestWorkspace is the owned sealed workspace directory inside guests.
	msbGuestWorkspace = "/workspace"

	// msbProjectSecretHostEnvPrefix namespaces the host-side transport
	// variable of an approved project-secret binding. It is distinct from the
	// built-in CODEBOX_HOST_<var> prefix so the recovery path can tell a
	// project-secret registration (which resolves back through the approved
	// project-secret metadata) from a built-in one (which resolves from the
	// binding registry).
	msbProjectSecretHostEnvPrefix = "CODEBOX_HOST_PROJECT_"

	// msbLaunchAttempts and msbLaunchRetryDelay bound guest-agent retries on
	// freshly booted microVMs (e.g. while installing project skills).
	msbLaunchAttempts   = 10
	msbLaunchRetryDelay = 2 * time.Second
)

func msbImageForMCPs(mcpIDs []string) string {
	if len(browserMCPIDs(mcpIDs)) > 0 {
		return msbBrowserImage
	}
	return msbImage
}

func msbImageForConfig(cfg Config, mcpIDs []string) string {
	if len(browserMCPIDs(mcpIDs)) > 0 {
		if cfg.BrowserImage != "" {
			return cfg.BrowserImage
		}
		return msbBrowserImage
	}
	if cfg.GuestImage != "" {
		return cfg.GuestImage
	}
	return msbImage
}

// ValidatePinnedImageRef verifies that an OCI image reference is pinned by a
// lowercase sha256 digest and contains no whitespace or floating :latest tag.
func ValidatePinnedImageRef(ref string) error {
	if strings.ContainsAny(ref, " \t\r\n") {
		return fmt.Errorf("must not contain whitespace")
	}
	idx := strings.LastIndex(ref, "@sha256:")
	if idx <= 0 {
		return fmt.Errorf("must reference an image pinned by @sha256:... digest (got %q)", ref)
	}
	name := ref[:idx]
	if strings.HasSuffix(name, ":latest") {
		return fmt.Errorf("must not use floating tag :latest (got %q)", ref)
	}
	digest := ref[idx+len("@sha256:"):]
	if len(digest) != 64 {
		return fmt.Errorf("must contain a 64-character hex sha256 digest (got %q)", ref)
	}
	for _, r := range digest {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return fmt.Errorf("must contain a lowercase hex sha256 digest (got %q)", ref)
		}
	}
	return nil
}

// workspaceHygieneCounts returns the number of host-side dotenv and secret
// findings that the transfer filter excludes at the guest boundary.
func workspaceHygieneCounts(ctx context.Context, dir string) (dotenv, secrets int) {
	res, err := ScanWorkspace(ctx, dir)
	if err != nil {
		return 0, 0
	}
	return len(res.DotenvFiles), len(res.GitleaksFindings)
}

// warnWorkspaceHygiene prints host-side advice about secrets sitting in the
// checkout, in full. A block here would be advice pretending to be a security
// boundary, so this is guidance, never a gate.
func warnWorkspaceHygiene(ctx context.Context, dir string) {
	res, err := ScanWorkspace(ctx, dir)
	if err != nil {
		return
	}
	if len(res.DotenvFiles) == 0 && len(res.GitleaksFindings) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "Note: %s contains files that look like secrets in the host copy. They are NOT mounted in the sandbox and the transfer filter excludes them"+
		" (re-include a specific file with 'codebox workspace allow <path>' if the sandbox actually needs it).\n", dir)
	for _, f := range res.DotenvFiles {
		fmt.Fprintf(os.Stderr, "  .env file (excluded from transfer): %s\n", f)
	}
	for _, f := range res.GitleaksFindings {
		fmt.Fprintf(os.Stderr, "  secret found in checkout (excluded from transfer): %s\n", f)
	}
}
