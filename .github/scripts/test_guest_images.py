#!/usr/bin/env python3
"""Verify prebaked guest image Dockerfiles, lockfiles, and workflow match Go version pins."""

import json
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[2]
STD_DIR = ROOT / "deploy/guest-images/standard"
BROWSER_DIR = ROOT / "deploy/guest-images/browser"
WORKFLOW = ROOT / ".github/workflows/build-guest-images.yml"

MICROSANDBOX_GO = ROOT / "apps/codebox/internal/codebox/microsandbox.go"
OPENCODE_GO = ROOT / "apps/codebox/internal/codebox/opencodeconfig.go"
HARNESS_GO = ROOT / "apps/codebox/internal/codebox/harness.go"
GITHUB_GO = ROOT / "apps/codebox/internal/codebox/github.go"
MCP_GO = ROOT / "apps/codebox/internal/codebox/mcp.go"


def extract_go_const(path: Path, name: str) -> str:
    match = re.search(rf'\b{re.escape(name)}\s*=\s*"([^"]+)"', path.read_text())
    if not match:
        raise AssertionError(f"constant {name} not found in {path}")
    return match.group(1)


class PrebakedGuestImagesTest(unittest.TestCase):
    def test_standard_dockerfile_and_lockfile_match_go_pins(self):
        dockerfile = (STD_DIR / "Dockerfile").read_text()
        pkg = json.loads((STD_DIR / "package.json").read_text())
        lock = json.loads((STD_DIR / "package-lock.json").read_text())

        msb_base_image = extract_go_const(MICROSANDBOX_GO, "msbBaseImage")
        msb_image = extract_go_const(MICROSANDBOX_GO, "msbImage")
        opencode_ver = extract_go_const(OPENCODE_GO, "OpenCodeVersion")
        pi_ver = extract_go_const(HARNESS_GO, "PiVersion")
        gh_ver = extract_go_const(GITHUB_GO, "githubCLIVersion")
        gh_amd64 = extract_go_const(GITHUB_GO, "githubCLIAMD64SHA")
        gh_arm64 = extract_go_const(GITHUB_GO, "githubCLIARM64SHA")

        self.assertIn(f"FROM {msb_base_image}", dockerfile)
        self.assertRegex(msb_image, r"^ghcr\.io/shangrila-labs/codebox-guest@sha256:[0-9a-f]{64}$")
        self.assertIn(f"ARG OPENCODE_VERSION={opencode_ver}", dockerfile)
        self.assertIn(f"ARG PI_VERSION={pi_ver}", dockerfile)
        self.assertIn(f"ARG GH_VERSION={gh_ver}", dockerfile)
        self.assertIn(gh_amd64, dockerfile)
        self.assertIn(gh_arm64, dockerfile)
        self.assertIn("npm ci --ignore-scripts", dockerfile)
        self.assertIn("openssl dgst -sha512", dockerfile)
        self.assertIn("/var/lib/codebox/toolchain-ready", dockerfile)
        self.assertIn("/opt/codebox/opencode-prebaked/bin/opencode", dockerfile)
        self.assertNotIn("/opt/codebox/opencode/bin/opencode", dockerfile)
        self.assertNotIn("npm install --global", dockerfile)

        self.assertEqual(pi_ver, pkg["dependencies"]["@earendil-works/pi-coding-agent"])
        self.assertIn("node_modules/@earendil-works/pi-coding-agent", lock["packages"])
        self.assertEqual(pi_ver, lock["packages"]["node_modules/@earendil-works/pi-coding-agent"]["version"])

    def test_browser_dockerfile_and_lockfile_match_go_pins(self):
        dockerfile = (BROWSER_DIR / "Dockerfile").read_text()
        pkg = json.loads((BROWSER_DIR / "package.json").read_text())
        lock = json.loads((BROWSER_DIR / "package-lock.json").read_text())

        browser_base_image = extract_go_const(MICROSANDBOX_GO, "msbBrowserBaseImage")
        browser_image = extract_go_const(MICROSANDBOX_GO, "msbBrowserImage")
        apt_snap = extract_go_const(MICROSANDBOX_GO, "msbBrowserAptSnapshot")
        node_ver = extract_go_const(MICROSANDBOX_GO, "msbBrowserNodeVersion")
        node_amd64 = extract_go_const(MICROSANDBOX_GO, "msbBrowserNodeSHA256AMD64")
        node_arm64 = extract_go_const(MICROSANDBOX_GO, "msbBrowserNodeSHA256ARM64")
        opencode_ver = extract_go_const(OPENCODE_GO, "OpenCodeVersion")
        mcp_ver = re.search(
            r'Package:\s*"chrome-devtools-mcp",\s+Version:\s*"([^"]+)"',
            MCP_GO.read_text(),
        )
        self.assertIsNotNone(mcp_ver, "chrome-devtools-mcp version not found in mcp.go")
        chrome_mcp_ver = mcp_ver.group(1)

        self.assertIn(f"FROM {browser_base_image}", dockerfile)
        self.assertRegex(browser_image, r"^ghcr\.io/shangrila-labs/codebox-guest-browser@sha256:[0-9a-f]{64}$")
        self.assertLess(
            dockerfile.index("install -y --no-install-recommends ca-certificates"),
            dockerfile.index("https://snapshot.debian.org"),
            "ca-certificates must be bootstrapped before switching APT to HTTPS snapshot sources",
        )
        self.assertIn(f"ARG APT_SNAPSHOT={apt_snap}", dockerfile)
        self.assertIn(f'ARG NODE_VERSION="{node_ver}"', dockerfile)
        self.assertIn(node_amd64, dockerfile)
        self.assertIn(node_arm64, dockerfile)
        self.assertIn(f"ARG OPENCODE_VERSION={opencode_ver}", dockerfile)
        self.assertIn(f'ARG CHROME_DEVTOOLS_MCP_VERSION="{chrome_mcp_ver}"', dockerfile)
        self.assertIn("npm ci --ignore-scripts", dockerfile)
        self.assertIn("openssl dgst -sha512", dockerfile)
        self.assertIn("/var/lib/codebox/prebaked-browser-mcps", dockerfile)
        self.assertIn("/opt/codebox/opencode-prebaked/bin/opencode", dockerfile)
        self.assertNotIn("/opt/codebox/opencode/bin/opencode", dockerfile)
        self.assertNotIn("npm install --global", dockerfile)

        self.assertEqual(chrome_mcp_ver, pkg["dependencies"]["chrome-devtools-mcp"])
        self.assertIn("node_modules/chrome-devtools-mcp", lock["packages"])
        self.assertEqual(chrome_mcp_ver, lock["packages"]["node_modules/chrome-devtools-mcp"]["version"])

    def test_guest_image_workflow_publishes_multiarch_with_minimal_permissions(self):
        wf = WORKFLOW.read_text()
        self.assertIn("platforms: linux/amd64,linux/arm64", wf)
        self.assertIn("ghcr.io/shangrila-labs/codebox-guest", wf)
        self.assertIn("ghcr.io/shangrila-labs/codebox-guest-browser", wf)
        self.assertIn("packages: write", wf)


if __name__ == "__main__":
    unittest.main()
