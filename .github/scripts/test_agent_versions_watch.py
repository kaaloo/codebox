#!/usr/bin/env python3
"""Deterministic unit tests for the OpenCode and Pi release watcher and updater."""

from __future__ import annotations

import base64
from datetime import datetime, timezone
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock
import urllib.parse

SCRIPT = Path(__file__).with_name("agent_versions_watch.py")
SPEC = importlib.util.spec_from_file_location("agent_versions_watch", SCRIPT)
WATCH = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
sys.modules[SPEC.name] = WATCH
SPEC.loader.exec_module(WATCH)
REPO_ROOT = Path(__file__).resolve().parents[2]


def make_tarball(package_json: dict) -> bytes:
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w:gz") as archive:
        payload = json.dumps(package_json).encode("utf-8")
        member = tarfile.TarInfo("package/package.json")
        member.size = len(payload)
        member.mode = 0o644
        archive.addfile(member, io.BytesIO(payload))
    return output.getvalue()


def sri_for(payload: bytes) -> tuple[str, str]:
    digest = hashlib.sha512(payload)
    sri = "sha512-" + base64.b64encode(digest.digest()).decode("ascii")
    return sri, digest.hexdigest()


def make_attestation_doc(
    npm_package: str,
    version: str,
    sha512_hex: str,
    repo_url: str,
    builder_id: str = "https://github.com/actions/runner/github-hosted",
    workflow_path: str = ".github/workflows/release.yml",
    workflow_ref: str = "refs/tags/v1.0.0",
) -> dict:
    purl = f"pkg:npm/{urllib.parse.quote(npm_package, safe='/')}@{version}"
    statement = {
        "predicateType": WATCH.SLSA_PROVENANCE_V1,
        "subject": [{"name": purl, "digest": {"sha512": sha512_hex}}],
        "predicate": {
            "buildDefinition": {
                "externalParameters": {
                    "workflow": {
                        "repository": repo_url,
                        "path": workflow_path,
                        "ref": workflow_ref,
                    }
                }
            },
            "runDetails": {"builder": {"id": builder_id}},
        },
    }
    payload_b64 = base64.b64encode(json.dumps(statement).encode("utf-8")).decode("ascii")
    return {
        "attestations": [
            {
                "predicateType": WATCH.SLSA_PROVENANCE_V1,
                "bundle": {"dsseEnvelope": {"payload": payload_b64}},
            }
        ]
    }


def make_packument(
    npm_package: str,
    latest: str,
    version_times: dict[str, str],
    deprecated: set[str] | None = None,
    integrity: str | None = None,
) -> dict:
    deprecated = deprecated or set()
    sri = integrity or ("sha512-" + base64.b64encode(b"\x11" * 64).decode("ascii"))
    versions = {}
    for ver in version_times:
        encoded = urllib.parse.quote(npm_package, safe="")
        entry = {
            "name": npm_package,
            "version": ver,
            "dist": {
                "tarball": f"https://registry.npmjs.org/{npm_package}/-/pkg-{ver}.tgz",
                "integrity": sri,
                "attestations": {
                    "url": f"https://registry.npmjs.org/-/npm/v1/attestations/{encoded}@{ver}",
                },
            },
        }
        if ver in deprecated:
            entry["deprecated"] = "broken release"
        versions[ver] = entry
    return {
        "name": npm_package,
        "dist-tags": {"latest": latest},
        "time": dict(version_times),
        "versions": versions,
    }


class VersionSelectionTest(unittest.TestCase):
    def test_reads_live_repo_pins(self):
        for key, spec in WATCH.AGENT_SPECS.items():
            version = WATCH.read_pinned_version(REPO_ROOT, spec)
            WATCH.parse_semver(version)
            self.assertTrue(version, key)

    def test_selects_highest_cooled_non_deprecated_stable_release(self):
        now = datetime(2026, 11, 30, 12, 0, tzinfo=timezone.utc)
        packument = make_packument(
            "@opencode/cli",
            latest="2.4.3",
            version_times={
                "2.2.5": "2026-10-30T23:14:07.000Z",
                "2.3.2": "2026-11-18T01:30:57.000Z",
                "2.4.0": "2026-11-23T09:15:15.000Z",
                "2.4.1": "2026-11-23T15:56:19.000Z",  # < 7 days old by 4 hours
                "2.4.2": "2026-11-26T00:46:05.000Z",
                "2.4.3": "2026-11-29T19:34:46.000Z",
                "2.5.0-beta.1": "2026-11-01T00:00:00.000Z",
                "2.9.0": "2026-11-01T00:00:00.000Z",  # higher than dist-tags.latest
            },
        )
        selected = WATCH.select_candidate_release(packument, "2.2.5", min_age_days=7, now=now)
        self.assertTrue(selected["update_available"])
        self.assertEqual(selected["candidate_version"], "2.4.0")
        self.assertEqual(selected["latest_version"], "2.4.3")

    def test_skips_deprecated_and_never_downgrades(self):
        now = datetime(2026, 11, 30, 12, 0, tzinfo=timezone.utc)
        packument = make_packument(
            "@earendil-works/pi-coding-agent",
            latest="1.7.0",
            version_times={
                "1.5.2": "2026-11-10T12:24:55.000Z",
                "1.6.0": "2026-11-20T11:09:15.000Z",
                "1.7.0": "2026-11-27T16:58:41.000Z",
            },
            deprecated={"1.6.0"},
        )
        selected = WATCH.select_candidate_release(packument, "1.5.2", min_age_days=7, now=now)
        self.assertFalse(selected["update_available"])
        self.assertEqual(selected["candidate_version"], "")

        # When pinned is already newer than cooled versions, never propose a downgrade.
        packument_fresh = make_packument(
            "@earendil-works/pi-coding-agent",
            latest="1.7.0",
            version_times={
                "1.6.0": "2026-11-20T11:09:15.000Z",
                "1.7.0": "2026-11-27T16:58:41.000Z",
            },
        )
        no_downgrade = WATCH.select_candidate_release(packument_fresh, "1.7.0", min_age_days=7, now=now)
        self.assertFalse(no_downgrade["update_available"])

        # Zero cooldown selects latest directly.
        immediate = WATCH.select_candidate_release(packument_fresh, "1.5.2", min_age_days=0, now=now)
        self.assertTrue(immediate["update_available"])
        self.assertEqual(immediate["candidate_version"], "1.7.0")


class VerificationSecurityTest(unittest.TestCase):
    def test_tarball_rejects_untrusted_host_integrity_mismatch_and_bad_layout(self):
        spec = WATCH.AGENT_SPECS["opencode"]
        good_tarball = make_tarball({"name": "@opencode/cli", "version": "2.4.0", "bin": {"opencode": "bin/oc"}})
        good_sri, good_hex = sri_for(good_tarball)

        with self.assertRaisesRegex(WATCH.WatchError, "registry.npmjs.org"):
            WATCH.download_and_verify_tarball(spec, "2.4.0", "https://evil.example/cli.tgz", good_sri)

        with self.assertRaisesRegex(WATCH.WatchError, "unsupported SRI"):
            WATCH.download_and_verify_tarball(
                spec, "2.4.0", "https://registry.npmjs.org/@opencode/cli/-/cli-2.4.0.tgz", "sha1-abc"
            )

        with mock.patch.object(WATCH.urllib.request, "urlopen", return_value=io.BytesIO(b"tampered")):
            with self.assertRaisesRegex(WATCH.WatchError, "SHA-512 mismatch"):
                WATCH.download_and_verify_tarball(
                    spec, "2.4.0", "https://registry.npmjs.org/@opencode/cli/-/cli-2.4.0.tgz", good_sri
                )

        wrong_bin = make_tarball({"name": "@opencode/cli", "version": "2.4.0", "bin": {"other": "bin/other"}})
        wrong_bin_sri, _ = sri_for(wrong_bin)
        with mock.patch.object(WATCH.urllib.request, "urlopen", return_value=io.BytesIO(wrong_bin)):
            with self.assertRaisesRegex(WATCH.WatchError, "missing expected bin"):
                WATCH.download_and_verify_tarball(
                    spec, "2.4.0", "https://registry.npmjs.org/@opencode/cli/-/cli-2.4.0.tgz", wrong_bin_sri
                )

        with mock.patch.object(WATCH.urllib.request, "urlopen", return_value=io.BytesIO(good_tarball)):
            actual = WATCH.download_and_verify_tarball(
                spec, "2.4.0", "https://registry.npmjs.org/@opencode/cli/-/cli-2.4.0.tgz", good_sri
            )
            self.assertEqual(actual, good_hex)

    def test_provenance_fails_closed_on_wrong_repo_or_digest(self):
        spec = WATCH.AGENT_SPECS["pi"]
        sha = "ab" * 64
        url = "https://registry.npmjs.org/-/npm/v1/attestations/@earendil-works%2Fpi-coding-agent@1.6.0"

        bad_repo = make_attestation_doc(spec.npm_package, "1.6.0", sha, "https://github.com/attacker/pi")
        with mock.patch.object(WATCH, "fetch_json", return_value=bad_repo):
            with self.assertRaisesRegex(WATCH.WatchError, "SLSA provenance repository"):
                WATCH.verify_provenance_attestation(spec, "1.6.0", url, sha)

        bad_digest = make_attestation_doc(spec.npm_package, "1.6.0", "cd" * 64, spec.provenance_repo_url)
        with mock.patch.object(WATCH, "fetch_json", return_value=bad_digest):
            with self.assertRaisesRegex(WATCH.WatchError, "SLSA provenance subject"):
                WATCH.verify_provenance_attestation(spec, "1.6.0", url, sha)

        good_doc = make_attestation_doc(spec.npm_package, "1.6.0", sha, spec.provenance_repo_url)
        with mock.patch.object(WATCH, "fetch_json", return_value=good_doc):
            info = WATCH.verify_provenance_attestation(spec, "1.6.0", url, sha)
            self.assertEqual(info["repository"], spec.provenance_repo_url)

    def test_fetch_json_retries_transient_non_json_and_5xx_but_not_404(self):
        url = "https://registry.npmjs.org/-/npm/v1/attestations/@earendil-works%2Fpi-coding-agent@1.6.0"
        sleeps: list[float] = []
        responses = [
            io.BytesIO(b"OK\n"),
            WATCH.urllib.error.HTTPError(url, 502, "Bad Gateway", hdrs=None, fp=None),
            io.BytesIO(b'{"attestations":[]}'),
        ]
        with mock.patch.object(WATCH.urllib.request, "urlopen", side_effect=responses) as urlopen:
            doc = WATCH.fetch_json(url, max_attempts=4, sleep_fn=sleeps.append)
        self.assertEqual(doc, {"attestations": []})
        self.assertEqual(urlopen.call_count, 3)
        self.assertEqual(sleeps, [1.0, 2.0])

        sleeps.clear()
        not_found = WATCH.urllib.error.HTTPError(url, 404, "Not Found", hdrs=None, fp=None)
        with mock.patch.object(WATCH.urllib.request, "urlopen", side_effect=not_found) as urlopen:
            with self.assertRaisesRegex(WATCH.WatchError, "404"):
                WATCH.fetch_json(url, max_attempts=4, sleep_fn=sleeps.append)
        self.assertEqual(urlopen.call_count, 1)
        self.assertEqual(sleeps, [])

    def test_sigstore_attestation_verifies_via_gh_and_fails_closed_on_policy_mismatches(self):
        spec = WATCH.AGENT_SPECS["pi"]
        tarball = make_tarball({"name": spec.npm_package, "version": "1.6.0", "bin": {"pi": "dist/cli.js"}})
        sri, sha = sri_for(tarball)
        purl = WATCH.expected_npm_purl(spec, "1.6.0")
        att_doc = make_attestation_doc(
            spec.npm_package,
            "1.6.0",
            sha,
            spec.provenance_repo_url,
            workflow_ref="refs/tags/v1.6.0",
        )

        def make_gh_output(
            repo_uri: str = spec.provenance_repo_url,
            runner_env: str = "github-hosted",
            issuer: str = WATCH.GITHUB_OIDC_ISSUER,
            cert_ref: str = "refs/tags/v1.6.0",
            subject_sha: str = sha,
            timestamps: list[dict] | None = None,
        ) -> str:
            return json.dumps(
                [
                    {
                        "verificationResult": {
                            "signature": {
                                "certificate": {
                                    "issuer": issuer,
                                    "sourceRepositoryURI": repo_uri,
                                    "runnerEnvironment": runner_env,
                                    "sourceRepositoryRef": cert_ref,
                                }
                            },
                            "verifiedTimestamps": [{"timestamp": "2026-11-20T11:09:15Z"}]
                            if timestamps is None
                            else timestamps,
                            "statement": {
                                "predicateType": WATCH.SLSA_PROVENANCE_V1,
                                "subject": [{"name": purl, "digest": {"sha512": subject_sha}}],
                            },
                        }
                    }
                ]
            )

        calls: list[list[str]] = []

        def ok_run(cmd, check, capture_output, text):
            calls.append(cmd)
            self.assertEqual(cmd[:3], ["gh", "attestation", "verify"])
            bundle_idx = cmd.index("--bundle") + 1
            self.assertTrue(Path(cmd[bundle_idx]).is_file())
            self.assertTrue(Path(cmd[3]).is_file())
            return subprocess.CompletedProcess(cmd, 0, stdout=make_gh_output(), stderr="")

        metadata = {
            "candidate_version": "1.6.0",
            "tarball_url": "https://registry.npmjs.org/@earendil-works/pi-coding-agent/-/pi-coding-agent-1.6.0.tgz",
            "integrity": sri,
            "attestations_url": "https://registry.npmjs.org/-/npm/v1/attestations/@earendil-works%2Fpi-coding-agent@1.6.0",
        }
        with (
            mock.patch.object(WATCH.urllib.request, "urlopen", return_value=io.BytesIO(tarball)),
            mock.patch.object(WATCH, "fetch_json", return_value=att_doc),
            mock.patch.object(WATCH.subprocess, "run", side_effect=ok_run),
        ):
            verified = WATCH.verify_release(spec, metadata)
        self.assertEqual(verified["sha512_hex"], sha)
        self.assertEqual(len(calls), 1)
        for flag in ("--digest-alg", "sha512", "--deny-self-hosted-runners", "--repo", spec.upstream_repo):
            self.assertIn(flag, calls[0])

        with tempfile.TemporaryDirectory() as tmp:
            archive_path = Path(tmp) / "pkg.tgz"
            archive_path.write_bytes(tarball)
            bundle = att_doc["attestations"][0]["bundle"]

            for bad_out, expected_err in (
                (make_gh_output(repo_uri="https://github.com/attacker/pi"), "certificate repository"),
                (make_gh_output(runner_env="self-hosted"), "runnerEnvironment"),
                (make_gh_output(issuer="https://evil.example"), "certificate issuer"),
                (make_gh_output(cert_ref="refs/heads/tampered"), "certificate ref"),
                (make_gh_output(timestamps=[]), "verified transparency timestamps"),
                (make_gh_output(subject_sha="00" * 64), "attestation subject"),
            ):
                with mock.patch.object(
                    WATCH.subprocess,
                    "run",
                    return_value=subprocess.CompletedProcess(["gh"], 0, stdout=bad_out, stderr=""),
                ):
                    with self.assertRaisesRegex(WATCH.WatchError, expected_err):
                        WATCH.verify_sigstore_attestation(
                            spec,
                            "1.6.0",
                            archive_path,
                            bundle,
                            sha,
                            expected_workflow_ref="refs/tags/v1.6.0",
                        )


class IssueAndUpdateTest(unittest.TestCase):
    def copy_repo_subset(self, spec: WATCH.AgentSpec) -> tuple[Path, list[str]]:
        tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp)
        root = tmp / "repo"
        root.mkdir()
        extra = [f"{spec.lockfile_dir}/package-lock.json"] if spec.lockfile_dir else []
        relatives = sorted(
            set(
                [spec.pin_file, "apps/codebox/CHANGELOG.md", "docs/decisions/2026-11-09-pi-harness.md"]
                + [rule.relative_path for rule in spec.replacements]
                + extra
            )
        )
        for rel in relatives:
            dest = root / rel
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(REPO_ROOT / rel, dest)
        return root, relatives

    def bump_minor(self, version: str) -> str:
        major, minor, _ = WATCH.parse_semver(version)
        return f"{major}.{minor + 1}.0"

    def test_coordinated_update_for_opencode_and_pi_preserves_history(self):
        for key, spec in WATCH.AGENT_SPECS.items():
            with self.subTest(agent=key):
                root, _ = self.copy_repo_subset(spec)
                old = WATCH.read_pinned_version(root, spec)
                new = self.bump_minor(old)
                changelog_before = (root / "apps/codebox/CHANGELOG.md").read_bytes()
                adr_before = (root / "docs/decisions/2026-11-09-pi-harness.md").read_bytes()
                body_path = root.parent / f"{key}-pr.md"
                metadata = {
                    "pinned_version": old,
                    "candidate_version": new,
                    "latest_version": f"{new.rsplit('.', 1)[0]}.9",
                    "latest_published_at": "2026-11-29T00:00:00Z",
                    "published_at": "2026-11-20T00:00:00Z",
                    "min_age_days": 7,
                    "integrity": "sha512-" + base64.b64encode(b"\x22" * 64).decode("ascii"),
                }
                verified: dict = {
                    "sha512_hex": "22" * 64,
                    "repository": spec.provenance_repo_url,
                    "workflow_path": ".github/workflows/release.yml",
                    "workflow_ref": f"refs/tags/v{new}",
                    "builder_id": "https://github.com/actions/runner/github-hosted",
                }
                if spec.native_binary_pins:
                    verified["native_binary_sha512"] = {
                        pin.arg_name: base64.b64encode(bytes([0x30 + idx]) * 64).decode("ascii")
                        for idx, pin in enumerate(spec.native_binary_pins)
                    }

                def fake_lockfile(pkg_text: str, existing_lock: str | None, npm_pkg: str, expected_ver: str) -> str:
                    self.assertIn(f'"{npm_pkg}": "{expected_ver}"', pkg_text)
                    self.assertIsNotNone(existing_lock)
                    return json.dumps(
                        {"lockfileVersion": 3, "packages": {f"node_modules/{npm_pkg}": {"version": expected_ver}}},
                        indent=2,
                    ) + "\n"

                WATCH.apply_update(
                    root,
                    spec,
                    metadata,
                    verified,
                    issue_number=567,
                    body_path=body_path,
                    refresh_lockfile_fn=fake_lockfile,
                )
                self.assertEqual(WATCH.read_pinned_version(root, spec), new)
                for rule in spec.replacements:
                    updated_text = (root / rule.relative_path).read_text()
                    self.assertIn(rule.new_template.format(old=old, new=new), updated_text)
                for pin in spec.native_binary_pins:
                    updated_df = (root / pin.relative_path).read_text()
                    expected_digest = verified["native_binary_sha512"][pin.arg_name]
                    self.assertIn(f'ARG {pin.arg_name}="{expected_digest}"', updated_df)
                if spec.lockfile_dir:
                    lock_doc = json.loads((root / spec.lockfile_dir / "package-lock.json").read_text())
                    self.assertEqual(lock_doc["packages"][f"node_modules/{spec.npm_package}"]["version"], new)
                self.assertEqual((root / "apps/codebox/CHANGELOG.md").read_bytes(), changelog_before)
                self.assertEqual((root / "docs/decisions/2026-11-09-pi-harness.md").read_bytes(), adr_before)
                body = body_path.read_text()
                self.assertIn("Closes #567", body)
                self.assertIn(f"compare/v{old}...v{new}", body)
                self.assertIn("7-day release cooldown", body)
                if spec.lockfile_dir:
                    self.assertIn(f"{spec.lockfile_dir}/package-lock.json", body)

    def test_failed_replacement_leaves_tree_byte_identical(self):
        spec = WATCH.AGENT_SPECS["pi"]
        root, relatives = self.copy_repo_subset(spec)
        old = WATCH.read_pinned_version(root, spec)
        new = self.bump_minor(old)
        # Corrupt the test file so the second replacement rule fails.
        test_file = root / "apps/codebox/internal/codebox/pi_runtime_test.go"
        test_file.write_text(test_file.read_text().replace(old, "9.9.9"))
        before = {rel: (root / rel).read_bytes() for rel in relatives}
        metadata = {"pinned_version": old, "candidate_version": new}
        with self.assertRaisesRegex(WATCH.WatchError, "expected 1 occurrences"):
            WATCH.apply_update(root, spec, metadata, {}, issue_number=12, body_path=root.parent / "pr.md")
        after = {rel: (root / rel).read_bytes() for rel in relatives}
        self.assertEqual(after, before)

    def test_guest_image_pin_and_lockfile_failures_leave_tree_byte_identical(self):
        oc_spec = WATCH.AGENT_SPECS["opencode"]
        oc_root, oc_relatives = self.copy_repo_subset(oc_spec)
        oc_old = WATCH.read_pinned_version(oc_root, oc_spec)
        oc_new = self.bump_minor(oc_old)
        oc_before = {rel: (oc_root / rel).read_bytes() for rel in oc_relatives}
        with self.assertRaisesRegex(WATCH.WatchError, "missing native_binary_sha512"):
            WATCH.apply_update(
                oc_root,
                oc_spec,
                {"pinned_version": oc_old, "candidate_version": oc_new},
                {},
                issue_number=12,
                body_path=oc_root.parent / "oc-pr.md",
            )
        self.assertEqual({rel: (oc_root / rel).read_bytes() for rel in oc_relatives}, oc_before)

        pi_spec = WATCH.AGENT_SPECS["pi"]
        pi_root, pi_relatives = self.copy_repo_subset(pi_spec)
        pi_old = WATCH.read_pinned_version(pi_root, pi_spec)
        pi_new = self.bump_minor(pi_old)
        pi_before = {rel: (pi_root / rel).read_bytes() for rel in pi_relatives}

        def failing_lockfile(*_args):
            raise WATCH.WatchError("npm lockfile refresh failed")

        with self.assertRaisesRegex(WATCH.WatchError, "npm lockfile refresh failed"):
            WATCH.apply_update(
                pi_root,
                pi_spec,
                {"pinned_version": pi_old, "candidate_version": pi_new},
                {},
                issue_number=12,
                body_path=pi_root.parent / "pi-pr.md",
                refresh_lockfile_fn=failing_lockfile,
            )
        self.assertEqual({rel: (pi_root / rel).read_bytes() for rel in pi_relatives}, pi_before)

    def test_verify_native_binary_package_checks_binary_member_and_provenance(self):
        spec = WATCH.AGENT_SPECS["opencode"]
        pin = spec.native_binary_pins[0]
        version = "2.5.1"

        def make_native_tarball(include_binary: bool) -> bytes:
            output = io.BytesIO()
            with tarfile.open(fileobj=output, mode="w:gz") as archive:
                payload = json.dumps({"name": pin.npm_package, "version": version}).encode("utf-8")
                pkg_member = tarfile.TarInfo("package/package.json")
                pkg_member.size = len(payload)
                pkg_member.mode = 0o644
                archive.addfile(pkg_member, io.BytesIO(payload))
                if include_binary:
                    bin_bytes = b"\x7fELF"
                    bin_member = tarfile.TarInfo(pin.binary_member)
                    bin_member.size = len(bin_bytes)
                    bin_member.mode = 0o755
                    archive.addfile(bin_member, io.BytesIO(bin_bytes))
            return output.getvalue()

        bad_tarball = make_native_tarball(include_binary=False)
        bad_sri, _ = sri_for(bad_tarball)
        bad_meta = {
            "dist": {
                "tarball": f"https://registry.npmjs.org/{pin.npm_package}/-/bin-{version}.tgz",
                "integrity": bad_sri,
                "attestations": {"url": "https://registry.npmjs.org/-/npm/v1/attestations/pkg"},
            }
        }
        with (
            mock.patch.object(WATCH, "fetch_json", return_value=bad_meta),
            mock.patch.object(WATCH.urllib.request, "urlopen", return_value=io.BytesIO(bad_tarball)),
        ):
            with self.assertRaisesRegex(WATCH.WatchError, "package/bin/opencode"):
                WATCH.verify_native_binary_package(spec, pin, version)

        good_tarball = make_native_tarball(include_binary=True)
        good_sri, good_sha = sri_for(good_tarball)
        good_meta = {
            "dist": {
                "tarball": f"https://registry.npmjs.org/{pin.npm_package}/-/bin-{version}.tgz",
                "integrity": good_sri,
                "attestations": {"url": "https://registry.npmjs.org/-/npm/v1/attestations/pkg"},
            }
        }
        att_doc = make_attestation_doc(
            pin.npm_package,
            version,
            good_sha,
            spec.provenance_repo_url,
            workflow_ref="refs/heads/dev",
        )
        purl = WATCH.expected_npm_purl_for_package(pin.npm_package, version)
        gh_out = json.dumps(
            [
                {
                    "verificationResult": {
                        "signature": {
                            "certificate": {
                                "issuer": WATCH.GITHUB_OIDC_ISSUER,
                                "sourceRepositoryURI": spec.provenance_repo_url,
                                "runnerEnvironment": "github-hosted",
                                "sourceRepositoryRef": "refs/heads/dev",
                            }
                        },
                        "verifiedTimestamps": [{"timestamp": "2026-12-09T20:35:20Z"}],
                        "statement": {
                            "predicateType": WATCH.SLSA_PROVENANCE_V1,
                            "subject": [{"name": purl, "digest": {"sha512": good_sha}}],
                        },
                    }
                }
            ]
        )
        with (
            mock.patch.object(WATCH, "fetch_json", side_effect=[good_meta, att_doc]),
            mock.patch.object(WATCH.urllib.request, "urlopen", return_value=io.BytesIO(good_tarball)),
            mock.patch.object(
                WATCH.subprocess,
                "run",
                return_value=subprocess.CompletedProcess(["gh"], 0, stdout=gh_out, stderr=""),
            ),
        ):
            digest_b64 = WATCH.verify_native_binary_package(spec, pin, version)
        self.assertEqual(f"sha512-{digest_b64}", good_sri)

    def test_open_or_find_issue_is_idempotent(self):
        spec = WATCH.AGENT_SPECS["opencode"]
        metadata = {
            "pinned_version": "2.2.5",
            "candidate_version": "2.4.0",
            "latest_version": "2.4.3",
            "latest_published_at": "2026-11-29T19:34:46Z",
            "published_at": "2026-11-23T09:15:15Z",
            "min_age_days": 7,
            "integrity": "sha512-abc",
        }
        verified = {
            "sha512_hex": "aa" * 64,
            "repository": spec.provenance_repo_url,
            "workflow_path": ".github/workflows/release.yml",
            "workflow_ref": "refs/heads/dev",
        }
        title = WATCH.issue_title_for(spec, "2.4.0")
        self.assertEqual(title, "OpenCode update: v2.4.0 available")
        self.assertEqual(WATCH.issue_title_for(WATCH.AGENT_SPECS["pi"], "1.6.0"), "Pi update: v1.6.0 available")
        body_path = Path(tempfile.mkdtemp()) / "issue.md"
        self.addCleanup(shutil.rmtree, body_path.parent)

        # Existing open issue is reused without calling `gh issue create`.
        existing_payload = json.dumps([{"number": 701, "title": title}])
        with mock.patch.object(
            WATCH.subprocess,
            "run",
            return_value=subprocess.CompletedProcess(["gh"], 0, stdout=existing_payload, stderr=""),
        ) as run:
            number = WATCH.open_or_find_issue(spec, metadata, verified, body_path)
            self.assertEqual(number, 701)
            self.assertEqual(run.call_count, 1)

        # Missing issue creates a new one and returns its parsed number.
        responses = [
            subprocess.CompletedProcess(["gh"], 0, stdout="[]", stderr=""),
            subprocess.CompletedProcess(["gh"], 0, stdout="https://github.com/etalab-ia/codebox/issues/702\n", stderr=""),
        ]
        with mock.patch.object(WATCH.subprocess, "run", side_effect=responses) as run:
            number = WATCH.open_or_find_issue(spec, metadata, verified, body_path)
            self.assertEqual(number, 702)
            self.assertEqual(run.call_count, 2)
            self.assertIn("v2.4.0", body_path.read_text())
            self.assertIn("v2.4.3", body_path.read_text())


class LifecycleAndSupersedeTest(unittest.TestCase):
    def make_bot_pr(
        self,
        number: int,
        head: str,
        *,
        is_draft: bool = True,
        pr_author: str = "github-actions",
        commit_authors: tuple[str, ...] = ("github-actions[bot]",),
        committer_email: str = WATCH.GITHUB_WEBFLOW_EMAIL,
        signer_login: str | None = "web-flow",
        timeline_events: tuple[dict, ...] = (),
        comments: tuple[str, ...] = (),
    ) -> dict:
        commit_nodes = []
        for login in commit_authors:
            email = WATCH.GITHUB_ACTIONS_BOT_EMAIL if login == "github-actions[bot]" else f"{login}@example.com"
            sig = (
                {"isValid": True, "state": "VALID", "signer": {"login": signer_login}}
                if signer_login is not None
                else None
            )
            commit_nodes.append(
                {
                    "commit": {
                        "oid": "00" * 20,
                        "author": {"name": login, "email": email, "user": {"login": login}},
                        "committer": {"name": "GitHub", "email": committer_email},
                        "signature": sig,
                    }
                }
            )
        return {
            "number": number,
            "headRefName": head,
            "isDraft": is_draft,
            "author": {"login": pr_author},
            "commits": {"totalCount": len(commit_nodes), "nodes": commit_nodes},
            "comments": {"nodes": [{"body": body} for body in comments]},
            "timelineItems": {"nodes": list(timeline_events)},
        }

    def test_select_github_release_enforces_cooldown_and_skips_draft_prerelease(self):
        now = datetime(2026, 12, 1, 12, 0, tzinfo=timezone.utc)
        latest = {"tag_name": "v0.8.4", "draft": False, "prerelease": False, "published_at": "2026-11-30T14:17:52Z"}
        releases = [
            latest,
            {"tag_name": "v0.8.5-rc.1", "draft": False, "prerelease": True, "published_at": "2026-11-01T00:00:00Z"},
            {"tag_name": "v0.8.9", "draft": True, "prerelease": False, "published_at": "2026-11-01T00:00:00Z"},
            {"tag_name": "v0.9.0", "draft": False, "prerelease": False, "published_at": "2026-11-01T00:00:00Z"},
            {"tag_name": "v0.8.3", "draft": False, "prerelease": False, "published_at": "2026-11-26T07:45:42Z"},
            {"tag_name": "v0.8.2", "draft": False, "prerelease": False, "published_at": "2026-11-24T11:44:54Z"},
            {"tag_name": "v0.8.1", "draft": False, "prerelease": False, "published_at": "2026-11-23T07:41:41Z"},
        ]
        cooled = WATCH.select_github_release(releases, latest, pinned_version="0.8.1", min_age_days=7, now=now)
        self.assertTrue(cooled["update_available"])
        self.assertEqual(cooled["candidate_version"], "0.8.2")
        self.assertEqual(cooled["latest_version"], "0.8.4")

        none_ready = WATCH.select_github_release(releases, latest, pinned_version="0.8.2", min_age_days=7, now=now)
        self.assertFalse(none_ready["update_available"])
        self.assertEqual(none_ready["candidate_version"], "")

        urgent = WATCH.select_github_release(releases, latest, pinned_version="0.8.1", min_age_days=0, now=now)
        self.assertTrue(urgent["update_available"])
        self.assertEqual(urgent["candidate_version"], "0.8.4")

    def test_classify_open_prs_skips_when_newer_pr_already_open(self):
        spec = WATCH.TARGET_LIFECYCLE_SPECS["microsandbox"]
        prs = [
            {"number": 582, "headRefName": "automation/msb-runtime-v0.8.4"},
            {"number": 550, "headRefName": "ci/550-pin-actions-and-images"},
        ]
        classified = WATCH.classify_open_prs(spec, "0.8.2", prs)
        self.assertEqual(
            classified,
            {"newer_pr_open": "true", "newer_pr_number": "582", "newer_pr_version": "0.8.4", "pr_number": ""},
        )

        exact = WATCH.classify_open_prs(spec, "0.8.4", prs)
        self.assertEqual(
            exact,
            {"newer_pr_open": "false", "newer_pr_number": "", "newer_pr_version": "", "pr_number": "582"},
        )

        with self.assertRaisesRegex(WATCH.WatchError, "duplicate open"):
            WATCH.classify_open_prs(spec, "0.8.4", prs + [{"number": 589, "headRefName": "automation/msb-runtime-v0.8.4"}])

    def test_is_untouched_bot_draft_rejects_human_amend_force_push_and_review_toggle(self):
        # Genuine web-flow signed bot draft -> True.
        self.assertTrue(self.make_bot_pr(582, "automation/pi-v1.6.0") and WATCH.is_untouched_bot_draft(self.make_bot_pr(582, "automation/pi-v1.6.0")))
        # `git commit --amend` without `--reset-author` keeps bot author, but replaces committer & signer -> False!
        amended_ssh = self.make_bot_pr(
            582,
            "automation/pi-v1.6.0",
            commit_authors=("github-actions[bot]",),
            committer_email="maintainer@example.com",
            signer_login="kaaloo",
        )
        self.assertFalse(WATCH.is_untouched_bot_draft(amended_ssh))
        # Unsigned amended commit keeping bot author -> False!
        amended_unsigned = self.make_bot_pr(
            582,
            "automation/pi-v1.6.0",
            commit_authors=("github-actions[bot]",),
            signer_login=None,
        )
        self.assertFalse(WATCH.is_untouched_bot_draft(amended_unsigned))
        # Human force-push event on timeline -> False!
        force_pushed = self.make_bot_pr(
            582,
            "automation/pi-v1.6.0",
            timeline_events=({"__typename": "HeadRefForcePushedEvent", "actor": {"login": "kaaloo"}},),
        )
        self.assertFalse(WATCH.is_untouched_bot_draft(force_pushed))
        # Marked ready for review and converted back to draft -> False!
        toggled_ready = self.make_bot_pr(
            582,
            "automation/pi-v1.6.0",
            timeline_events=({"__typename": "ReadyForReviewEvent", "actor": {"login": "kaaloo"}},),
        )
        self.assertFalse(WATCH.is_untouched_bot_draft(toggled_ready))

    def test_supersede_closes_bot_drafts_and_legacy_issues_while_preserving_active_prs(self):
        msb = WATCH.TARGET_LIFECYCLE_SPECS["microsandbox"]
        open_prs = [
            # New candidate PR that must exist before anything is superseded.
            self.make_bot_pr(610, "automation/msb-runtime-v0.8.5"),
            # Untouched older bot draft -> close + delete branch + close issue.
            self.make_bot_pr(582, "automation/msb-runtime-v0.8.2", is_draft=True),
            # Ready-for-review older PR -> leave open, post note once, preserve its issue.
            self.make_bot_pr(595, "automation/msb-runtime-v0.8.3", is_draft=False),
            # Draft PR amended by a human (`git commit --amend` keeping bot author) -> leave open, preserve its issue!
            self.make_bot_pr(
                601,
                "automation/msb-runtime-v0.8.4",
                is_draft=True,
                commit_authors=("github-actions[bot]",),
                committer_email="maintainer@example.com",
                signer_login="kaaloo",
                comments=("Note: a newer cooled Microsandbox release (`v0.8.5`) is available in #610.",),
            ),
        ]
        open_issues = [
            # Legacy French Microsandbox issue for 0.8.1 (orphan) -> close.
            {"number": 570, "title": "Mise à jour du runtime Microsandbox : v0.8.1 disponible", "author": {"login": "app/github-actions"}},
            # English Microsandbox issue for 0.8.2 (superseded draft #582) -> close.
            {"number": 581, "title": "Microsandbox runtime update: v0.8.2 available", "author": {"login": "app/github-actions"}},
            # Issue for 0.8.3 (active ready PR #595) -> preserve!
            {"number": 594, "title": "Microsandbox runtime update: v0.8.3 available", "author": {"login": "app/github-actions"}},
            # Issue for 0.8.4 (human-amended PR #601) -> preserve!
            {"number": 600, "title": "Microsandbox runtime update: v0.8.4 available", "author": {"login": "app/github-actions"}},
            # Human-authored issue with matching title -> never auto-close!
            {"number": 569, "title": "Microsandbox runtime update: v0.8.0 available", "author": {"login": "kaaloo"}},
            # New candidate issue -> never close!
            {"number": 609, "title": "Microsandbox runtime update: v0.8.5 available", "author": {"login": "app/github-actions"}},
        ]

        calls: list[list[str]] = []

        def fake_run(cmd, check, capture_output, text):
            calls.append(cmd)
            if cmd[:3] == ["gh", "api", "graphql"]:
                payload = {"data": {"repository": {"pullRequests": {"nodes": open_prs}}}}
                return subprocess.CompletedProcess(cmd, 0, stdout=json.dumps(payload), stderr="")
            if cmd[:3] == ["gh", "issue", "list"]:
                return subprocess.CompletedProcess(cmd, 0, stdout=json.dumps(open_issues), stderr="")
            return subprocess.CompletedProcess(cmd, 0, stdout="", stderr="")

        with mock.patch.object(WATCH.subprocess, "run", side_effect=fake_run):
            WATCH.supersede_older_updates(
                msb,
                "0.8.5",
                new_pr_number=610,
                new_issue_number=609,
                repository="etalab-ia/codebox",
            )

        mutation_calls = calls[2:]
        self.assertEqual(
            mutation_calls,
            [
                ["gh", "pr", "close", "582", "--delete-branch", "--comment", "Superseded by #610 (`v0.8.5`)."],
                [
                    "gh",
                    "pr",
                    "comment",
                    "595",
                    "--body",
                    "Note: a newer cooled Microsandbox release (`v0.8.5`) is available in #610.",
                ],
                [
                    "gh",
                    "issue",
                    "close",
                    "570",
                    "--reason",
                    "not planned",
                    "--comment",
                    "Superseded by #609 (#610, `v0.8.5`).",
                ],
                [
                    "gh",
                    "issue",
                    "close",
                    "581",
                    "--reason",
                    "not planned",
                    "--comment",
                    "Superseded by #609 (#610, `v0.8.5`).",
                ],
            ],
        )

        # Fail closed without closing anything if the new candidate PR is not actually open.
        with self.assertRaisesRegex(WATCH.WatchError, "cannot supersede"):
            WATCH.plan_supersede_actions(
                msb,
                "0.8.6",
                new_pr_number=999,
                new_issue_number=620,
                open_prs=open_prs,
                open_issues=open_issues,
            )


class WorkflowGuardrailsTest(unittest.TestCase):
    def test_upstream_versions_watch_workflow_preserves_security_and_draft_boundaries(self):
        self.assertFalse((REPO_ROOT / ".github/workflows/msb-runtime-watch.yml").exists())
        self.assertFalse((REPO_ROOT / ".github/workflows/agent-versions-watch.yml").exists())
        workflow = (REPO_ROOT / ".github/workflows/upstream-versions-watch.yml").read_text()
        for required in (
            "name: Watch upstream versions",
            "sign-commits: true",
            "draft: always-true",
            "steps.versions.outputs.update_available == 'true'",
            "steps.existing-pr.outputs.newer_pr_open != 'true'",
            "steps.existing-pr.outputs.pr_number == ''",
            '["microsandbox", "opencode", "pi"]',
            'cron: "0 9 * * 1"',
            "python3 .github/scripts/ci_workspace.py test-upstream-update",
            "python3 .github/scripts/agent_versions_watch.py supersede",
        ):
            self.assertIn(required, workflow)
        ci_ws = (REPO_ROOT / ".github/scripts/ci_workspace.py").read_text()
        self.assertIn("apps/codebox/tests/integration/opencode/run.sh", ci_ws)
        # Job-level `if:` (4-space indent, evaluated before strategy.matrix)
        # cannot reference `matrix.*` without causing a GitHub Actions startup_failure.
        jobs_section = workflow.split("\njobs:\n", 1)[1]
        for job_chunk in jobs_section.split("\n    steps:\n")[:-1]:
            if "\n    if:" in job_chunk:
                if_part = job_chunk.split("\n    if:", 1)[1]
                self.assertNotIn("matrix.", if_part, "job-level if: cannot reference matrix context")
        self.assertNotRegex(workflow, r"(?i)self-hosted|scaleway|SCW_|msb-hardware")
        for required_workflow in ("ci.yml", "gitleaks.yml", "osv-scanner.yml"):
            text = (REPO_ROOT / ".github/workflows" / required_workflow).read_text()
            self.assertIn("ready_for_review", text, required_workflow)


if __name__ == "__main__":
    unittest.main()
