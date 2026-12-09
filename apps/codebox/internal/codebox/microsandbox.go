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
	msbImage        = "ghcr.io/etalab-ia/codebox-guest@sha256:1b79b6170187c21f5fa7120a7b53beeb00bc4544ef87b60b81fd237132a88cdb"
	msbBrowserImage = "ghcr.io/etalab-ia/codebox-guest-browser@sha256:8b44b094ff05135c4078fa1ca862135c084d6c076404a3e416ea1c3a7556ca35"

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
		return fmt.Errorf("ne doit pas contenir d'espaces")
	}
	idx := strings.LastIndex(ref, "@sha256:")
	if idx <= 0 {
		return fmt.Errorf("doit référencer une image épinglée par empreinte @sha256:... (reçu %q)", ref)
	}
	name := ref[:idx]
	if strings.HasSuffix(name, ":latest") {
		return fmt.Errorf("ne doit pas utiliser le tag flottant :latest (reçu %q)", ref)
	}
	digest := ref[idx+len("@sha256:"):]
	if len(digest) != 64 {
		return fmt.Errorf("doit contenir une empreinte sha256 de 64 caractères hexadécimaux (reçu %q)", ref)
	}
	for _, r := range digest {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return fmt.Errorf("doit contenir une empreinte sha256 hexadécimale en minuscules (reçu %q)", ref)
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
	fmt.Fprintf(os.Stderr, "Remarque : %s contient des fichiers qui ressemblent à des secrets dans la copie du poste. Ils ne sont PAS montés dans la sandbox et le filtre de transfert les exclut"+
		" (réintégrez un fichier précis avec 'codebox workspace allow <path>' si la sandbox en a réellement besoin).\n", dir)
	for _, f := range res.DotenvFiles {
		fmt.Fprintf(os.Stderr, "  fichier .env (exclu du transfert) : %s\n", f)
	}
	for _, f := range res.GitleaksFindings {
		fmt.Fprintf(os.Stderr, "  secret trouvé dans la copie (exclu du transfert) : %s\n", f)
	}
}
