#!/usr/bin/env python3
"""Watch upstream npm releases for OpenCode and Pi, verify provenance, and prepare draft PR updates."""

from __future__ import annotations

import argparse
import base64
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
import hashlib
import hmac
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile
import time
from typing import Callable
import urllib.error
import urllib.parse
import urllib.request

NPM_REGISTRY_ORIGIN = "https://registry.npmjs.org"
SLSA_PROVENANCE_V1 = "https://slsa.dev/provenance/v1"
GITHUB_HOSTED_BUILDER_PREFIX = "https://github.com/actions/runner/"
GITHUB_OIDC_ISSUER = "https://token.actions.githubusercontent.com"
MAX_ARCHIVE_BYTES = 128 << 20
REGISTRY_MAX_ATTEMPTS = 4
REGISTRY_RETRY_BASE_SECONDS = 1.0
TRANSIENT_HTTP_STATUSES = frozenset({408, 429, 500, 502, 503, 504})
STABLE_SEMVER_RE = re.compile(r"^([0-9]+)\.([0-9]+)\.([0-9]+)$")
SRI_SHA512_RE = re.compile(r"^sha512-([A-Za-z0-9+/=]+)$")
USER_AGENT = "codebox-upstream-versions-watch"
GITHUB_ACTIONS_LOGINS = frozenset({"app/github-actions", "github-actions", "github-actions[bot]"})


class WatchError(RuntimeError):
    """An upstream version resolution, verification, or update precondition failed."""


@dataclass(frozen=True)
class TargetLifecycleSpec:
    key: str
    display_name: str
    branch_prefix: str
    commit_prefix: str
    issue_title_prefix: str
    legacy_issue_title_prefixes: tuple[str, ...] = ()


TARGET_LIFECYCLE_SPECS: dict[str, TargetLifecycleSpec] = {
    "microsandbox": TargetLifecycleSpec(
        key="microsandbox",
        display_name="Microsandbox",
        branch_prefix="automation/msb-runtime-v",
        commit_prefix="chore(msb): update Microsandbox runtime to v",
        issue_title_prefix="Microsandbox runtime update",
        legacy_issue_title_prefixes=("Mise à jour du runtime Microsandbox",),
    ),
    "opencode": TargetLifecycleSpec(
        key="opencode",
        display_name="OpenCode",
        branch_prefix="automation/opencode-v",
        commit_prefix="chore(opencode): update OpenCode to v",
        issue_title_prefix="OpenCode update",
    ),
    "pi": TargetLifecycleSpec(
        key="pi",
        display_name="Pi",
        branch_prefix="automation/pi-v",
        commit_prefix="chore(pi): update Pi to v",
        issue_title_prefix="Pi update",
    ),
}


@dataclass(frozen=True)
class ReplacementRule:
    relative_path: str
    old_template: str
    new_template: str
    expected_count: int = 1


@dataclass(frozen=True)
class NativeBinaryPin:
    npm_package: str
    relative_path: str
    arg_name: str
    binary_member: str = "package/bin/opencode"


@dataclass(frozen=True)
class AgentSpec:
    key: str
    display_name: str
    npm_package: str
    bin_name: str
    upstream_repo: str
    provenance_repo_url: str
    issue_title_prefix: str
    branch_prefix: str
    commit_prefix: str
    pin_file: str
    pin_regex: str
    replacements: tuple[ReplacementRule, ...]
    native_binary_pins: tuple[NativeBinaryPin, ...] = ()
    lockfile_dir: str = ""


AGENT_SPECS: dict[str, AgentSpec] = {
    "opencode": AgentSpec(
        key="opencode",
        display_name="OpenCode",
        npm_package="@opencode/cli",
        bin_name="opencode",
        upstream_repo="anomalyco/opencode",
        provenance_repo_url="https://github.com/anomalyco/opencode",
        issue_title_prefix="OpenCode update",
        branch_prefix="automation/opencode-v",
        commit_prefix="chore(opencode): update OpenCode to v",
        pin_file="apps/codebox/internal/codebox/opencodeconfig.go",
        pin_regex=r'const OpenCodeVersion = "([0-9]+\.[0-9]+\.[0-9]+)"',
        replacements=(
            ReplacementRule(
                "apps/codebox/internal/codebox/opencodeconfig.go",
                'const OpenCodeVersion = "{old}"',
                'const OpenCodeVersion = "{new}"',
            ),
            ReplacementRule(
                "plugins/agent/opencode/opencode.go",
                'Version = "{old}"',
                'Version = "{new}"',
            ),
            ReplacementRule(
                "deploy/guest-images/standard/Dockerfile",
                "ARG OPENCODE_VERSION={old}",
                "ARG OPENCODE_VERSION={new}",
            ),
            ReplacementRule(
                "deploy/guest-images/browser/Dockerfile",
                "ARG OPENCODE_VERSION={old}",
                "ARG OPENCODE_VERSION={new}",
            ),
            ReplacementRule(
                "apps/codebox/tests/integration/opencode/pin.json",
                '"version": "{old}"',
                '"version": "{new}"',
            ),
            ReplacementRule(
                "apps/codebox/tests/integration/opencode/README.md",
                "`@opencode/cli@{old}`",
                "`@opencode/cli@{new}`",
            ),
            ReplacementRule(
                "apps/codebox/tests/integration/guest-capabilities/pin.json",
                '"opencode_version": "{old}"',
                '"opencode_version": "{new}"',
            ),
            ReplacementRule(
                "apps/codebox/tests/integration/guest-capabilities/run.sh",
                "npm install -g @opencode/cli@{old}",
                "npm install -g @opencode/cli@{new}",
            ),
            ReplacementRule(
                "apps/codebox/tests/integration/guest-capabilities/run.sh",
                '"opencode v{old}"',
                '"opencode v{new}"',
            ),
            ReplacementRule(
                "README.md",
                "npm install -g @opencode/cli@{old}",
                "npm install -g @opencode/cli@{new}",
            ),
            ReplacementRule(
                "docs/installation.md",
                "npm install -g @opencode/cli@{old}",
                "npm install -g @opencode/cli@{new}",
            ),
            ReplacementRule(
                "docs/usage.md",
                "**OpenCode v{old}**",
                "**OpenCode v{new}**",
            ),
            ReplacementRule(
                "docs/usage.md",
                "@opencode/cli@{old}",
                "@opencode/cli@{new}",
            ),
        ),
        native_binary_pins=(
            NativeBinaryPin(
                "@opencode/cli-linux-x64-musl",
                "deploy/guest-images/standard/Dockerfile",
                "OPENCODE_MUSL_AMD64_SHA512",
            ),
            NativeBinaryPin(
                "@opencode/cli-linux-arm64-musl",
                "deploy/guest-images/standard/Dockerfile",
                "OPENCODE_MUSL_ARM64_SHA512",
            ),
            NativeBinaryPin(
                "@opencode/cli-linux-x64",
                "deploy/guest-images/browser/Dockerfile",
                "OPENCODE_GLIBC_AMD64_SHA512",
            ),
            NativeBinaryPin(
                "@opencode/cli-linux-arm64",
                "deploy/guest-images/browser/Dockerfile",
                "OPENCODE_GLIBC_ARM64_SHA512",
            ),
        ),
    ),
    "pi": AgentSpec(
        key="pi",
        display_name="Pi",
        npm_package="@earendil-works/pi-coding-agent",
        bin_name="pi",
        upstream_repo="earendil-works/pi",
        provenance_repo_url="https://github.com/earendil-works/pi",
        issue_title_prefix="Pi update",
        branch_prefix="automation/pi-v",
        commit_prefix="chore(pi): update Pi to v",
        pin_file="apps/codebox/internal/codebox/harness.go",
        pin_regex=r'PiVersion = "([0-9]+\.[0-9]+\.[0-9]+)"',
        replacements=(
            ReplacementRule(
                "apps/codebox/internal/codebox/harness.go",
                'PiVersion = "{old}"',
                'PiVersion = "{new}"',
            ),
            ReplacementRule(
                "plugins/agent/pi/pi.go",
                'Version = "{old}"',
                'Version = "{new}"',
            ),
            ReplacementRule(
                "deploy/guest-images/standard/Dockerfile",
                "ARG PI_VERSION={old}",
                "ARG PI_VERSION={new}",
            ),
            ReplacementRule(
                "deploy/guest-images/standard/package.json",
                '"@earendil-works/pi-coding-agent": "{old}"',
                '"@earendil-works/pi-coding-agent": "{new}"',
            ),
            ReplacementRule(
                "apps/codebox/internal/codebox/pi_runtime_test.go",
                'PiVersion != "{old}"',
                'PiVersion != "{new}"',
            ),
            ReplacementRule(
                "apps/codebox/internal/codebox/pi_runtime_test.go",
                "@earendil-works/pi-coding-agent@{old}",
                "@earendil-works/pi-coding-agent@{new}",
            ),
        ),
        lockfile_dir="deploy/guest-images/standard",
    ),
}


def parse_semver(version: str) -> tuple[int, int, int]:
    match = STABLE_SEMVER_RE.fullmatch(version)
    if not match:
        raise WatchError(f"not a stable semantic version: {version!r}")
    return int(match.group(1)), int(match.group(2)), int(match.group(3))


def parse_iso8601(timestamp: str) -> datetime:
    if not isinstance(timestamp, str) or not timestamp:
        raise WatchError(f"invalid publish timestamp: {timestamp!r}")
    normalized = timestamp[:-1] + "+00:00" if timestamp.endswith("Z") else timestamp
    try:
        parsed = datetime.fromisoformat(normalized)
    except ValueError as error:
        raise WatchError(f"invalid publish timestamp {timestamp!r}: {error}") from error
    if parsed.tzinfo is None:
        raise WatchError(f"publish timestamp lacks timezone: {timestamp!r}")
    return parsed.astimezone(timezone.utc)


def read_pinned_version(repo_root: Path, spec: AgentSpec) -> str:
    path = repo_root / spec.pin_file
    try:
        content = path.read_text()
    except OSError as error:
        raise WatchError(f"read {spec.pin_file}: {error}") from error
    matches = re.findall(spec.pin_regex, content)
    if len(matches) != 1:
        raise WatchError(f"{spec.pin_file}: expected 1 pinned version match, found {len(matches)}")
    parse_semver(matches[0])
    return matches[0]


def require_registry_url(url: str, label: str) -> str:
    if not isinstance(url, str):
        raise WatchError(f"{label} must be a string URL")
    parsed = urllib.parse.urlparse(url)
    if parsed.scheme != "https" or parsed.netloc != "registry.npmjs.org":
        raise WatchError(f"{label} must be on {NPM_REGISTRY_ORIGIN}, got {url!r}")
    return url


def is_retryable_registry_error(error: Exception) -> bool:
    if isinstance(error, urllib.error.HTTPError):
        return error.code in TRANSIENT_HTTP_STATUSES
    return isinstance(error, (urllib.error.URLError, TimeoutError, OSError, json.JSONDecodeError, UnicodeDecodeError))


def fetch_json(
    url: str,
    timeout: int = 60,
    max_attempts: int = REGISTRY_MAX_ATTEMPTS,
    sleep_fn: Callable[[float], None] = time.sleep,
) -> dict:
    require_registry_url(url, "registry JSON URL")
    if max_attempts < 1:
        raise WatchError("max_attempts must be positive")
    for attempt in range(1, max_attempts + 1):
        request = urllib.request.Request(
            url,
            headers={
                "User-Agent": USER_AGENT,
                "Accept": "application/json",
            },
        )
        try:
            with urllib.request.urlopen(request, timeout=timeout) as response:
                parsed = json.loads(response.read().decode("utf-8"))
            if not isinstance(parsed, dict):
                raise json.JSONDecodeError("expected JSON object", str(parsed), 0)
            return parsed
        except Exception as error:
            if attempt < max_attempts and is_retryable_registry_error(error):
                sleep_fn(REGISTRY_RETRY_BASE_SECONDS * (2 ** (attempt - 1)))
                continue
            raise WatchError(f"fetch {url}: {error}") from error
    raise WatchError(f"fetch {url}: exhausted retry attempts")


def fetch_npm_packument(package_name: str) -> dict:
    encoded = urllib.parse.quote(package_name, safe="")
    return fetch_json(f"{NPM_REGISTRY_ORIGIN}/{encoded}")


def select_candidate_release(
    packument: dict,
    pinned_version: str,
    min_age_days: int,
    now: datetime | None = None,
) -> dict:
    if min_age_days < 0:
        raise WatchError("min_age_days must be non-negative")
    pinned_tuple = parse_semver(pinned_version)
    now_utc = (now or datetime.now(timezone.utc)).astimezone(timezone.utc)
    cutoff = now_utc - timedelta(days=min_age_days)

    dist_tags = packument.get("dist-tags")
    versions = packument.get("versions")
    times = packument.get("time")
    if not isinstance(dist_tags, dict) or not isinstance(versions, dict) or not isinstance(times, dict):
        raise WatchError("npm packument is missing dist-tags, versions, or time")

    latest_version = dist_tags.get("latest")
    if not isinstance(latest_version, str):
        raise WatchError("npm packument is missing dist-tags.latest")
    latest_tuple = parse_semver(latest_version)

    eligible: list[tuple[tuple[int, int, int], str, str]] = []
    for candidate, meta in versions.items():
        if not STABLE_SEMVER_RE.fullmatch(candidate):
            continue
        if not isinstance(meta, dict):
            continue
        if meta.get("deprecated"):
            continue
        candidate_tuple = parse_semver(candidate)
        if candidate_tuple <= pinned_tuple or candidate_tuple > latest_tuple:
            continue
        published_raw = times.get(candidate)
        if not isinstance(published_raw, str):
            continue
        published_at = parse_iso8601(published_raw)
        if published_at <= cutoff:
            eligible.append((candidate_tuple, candidate, published_raw))

    if not eligible:
        return {
            "pinned_version": pinned_version,
            "latest_version": latest_version,
            "latest_published_at": times.get(latest_version, ""),
            "min_age_days": min_age_days,
            "update_available": False,
            "candidate_version": "",
        }

    eligible.sort(key=lambda item: item[0])
    _, chosen_version, chosen_published = eligible[-1]
    meta = versions[chosen_version]
    dist = meta.get("dist")
    if not isinstance(dist, dict):
        raise WatchError(f"{chosen_version}: missing dist metadata")
    tarball_url = require_registry_url(dist.get("tarball", ""), "tarball URL")
    integrity = dist.get("integrity", "")
    if not isinstance(integrity, str) or not SRI_SHA512_RE.fullmatch(integrity):
        raise WatchError(f"{chosen_version}: dist.integrity must be a sha512 SRI string")
    attestations = dist.get("attestations")
    if not isinstance(attestations, dict):
        raise WatchError(f"{chosen_version}: dist.attestations is missing")
    attestations_url = require_registry_url(attestations.get("url", ""), "attestations URL")

    return {
        "pinned_version": pinned_version,
        "latest_version": latest_version,
        "latest_published_at": times.get(latest_version, ""),
        "min_age_days": min_age_days,
        "update_available": True,
        "candidate_version": chosen_version,
        "published_at": chosen_published,
        "tarball_url": tarball_url,
        "integrity": integrity,
        "attestations_url": attestations_url,
    }


def sri_sha512_to_hex(integrity: str) -> str:
    match = SRI_SHA512_RE.fullmatch(integrity)
    if not match:
        raise WatchError(f"unsupported SRI integrity format: {integrity!r}")
    try:
        raw = base64.b64decode(match.group(1), validate=True)
    except Exception as error:
        raise WatchError(f"invalid base64 in SRI integrity: {error}") from error
    if len(raw) != 64:
        raise WatchError(f"sha512 SRI digest must decode to 64 bytes, got {len(raw)}")
    return raw.hex()


def expected_npm_purl_for_package(npm_package: str, version: str) -> str:
    return f"pkg:npm/{urllib.parse.quote(npm_package, safe='/')}@{version}"


def expected_npm_purl(spec: AgentSpec, version: str) -> str:
    return expected_npm_purl_for_package(spec.npm_package, version)


def statement_matches_subject(statement: dict, expected_purl: str, expected_sha512_hex: str) -> bool:
    subjects = statement.get("subject")
    if not isinstance(subjects, list) or not subjects:
        return False
    for subject in subjects:
        if not isinstance(subject, dict):
            continue
        digest_info = subject.get("digest")
        sha512 = digest_info.get("sha512") if isinstance(digest_info, dict) else None
        if (
            subject.get("name") == expected_purl
            and isinstance(sha512, str)
            and hmac.compare_digest(sha512.lower(), expected_sha512_hex.lower())
        ):
            return True
    return False


def download_and_verify_tarball(
    spec: AgentSpec,
    version: str,
    tarball_url: str,
    integrity: str,
    destination: Path | None = None,
    max_attempts: int = REGISTRY_MAX_ATTEMPTS,
    sleep_fn: Callable[[float], None] = time.sleep,
    *,
    expected_package: str | None = None,
    required_member: str | None = None,
) -> str:
    require_registry_url(tarball_url, "tarball URL")
    expected_hex = sri_sha512_to_hex(integrity)
    package_name = expected_package or spec.npm_package
    if max_attempts < 1:
        raise WatchError("max_attempts must be positive")
    with tempfile.TemporaryDirectory(prefix=f"codebox-{spec.key}-tarball-") as temporary:
        archive_path = Path(temporary) / f"{spec.key}-{version}.tgz"
        actual_hex = ""
        for attempt in range(1, max_attempts + 1):
            digest = hashlib.sha512()
            size = 0
            request = urllib.request.Request(tarball_url, headers={"User-Agent": USER_AGENT})
            try:
                with urllib.request.urlopen(request, timeout=90) as response, archive_path.open("wb") as output:
                    while chunk := response.read(1024 * 1024):
                        size += len(chunk)
                        if size > MAX_ARCHIVE_BYTES:
                            raise WatchError(f"tarball exceeds {MAX_ARCHIVE_BYTES}-byte limit")
                        digest.update(chunk)
                        output.write(chunk)
                actual_hex = digest.hexdigest()
                break
            except WatchError:
                raise
            except Exception as error:
                if attempt < max_attempts and is_retryable_registry_error(error):
                    sleep_fn(REGISTRY_RETRY_BASE_SECONDS * (2 ** (attempt - 1)))
                    continue
                raise WatchError(f"download {tarball_url}: {error}") from error

        if not hmac.compare_digest(actual_hex, expected_hex):
            raise WatchError(f"tarball SHA-512 mismatch: got {actual_hex}, expected {expected_hex}")

        try:
            with tarfile.open(archive_path, mode="r:gz") as archive:
                members = archive.getmembers()
                pkg_members = [
                    member for member in members if member.name == "package/package.json" and member.isfile()
                ]
                if len(pkg_members) != 1:
                    raise WatchError(f"tarball must contain exactly one package/package.json, found {len(pkg_members)}")
                extracted = archive.extractfile(pkg_members[0])
                if extracted is None:
                    raise WatchError("cannot read package/package.json from tarball")
                package_json = json.loads(extracted.read().decode("utf-8"))
                if required_member is not None:
                    matching_binaries = [
                        member for member in members if member.name == required_member and member.isfile()
                    ]
                    if len(matching_binaries) != 1:
                        raise WatchError(
                            f"tarball must contain exactly one {required_member}, found {len(matching_binaries)}"
                        )
        except WatchError:
            raise
        except (OSError, tarfile.TarError, json.JSONDecodeError, UnicodeDecodeError) as error:
            raise WatchError(f"inspect tarball: {error}") from error

        if package_json.get("name") != package_name:
            raise WatchError(
                f"tarball package.json name = {package_json.get('name')!r}, expected {package_name!r}"
            )
        if package_json.get("version") != version:
            raise WatchError(f"tarball package.json version = {package_json.get('version')!r}, expected {version!r}")
        if required_member is None:
            bin_field = package_json.get("bin")
            has_bin = (isinstance(bin_field, dict) and spec.bin_name in bin_field) or (
                isinstance(bin_field, str) and spec.bin_name == package_name.split("/")[-1]
            )
            if not has_bin:
                raise WatchError(f"tarball package.json is missing expected bin entry {spec.bin_name!r}")
        if destination is not None:
            shutil.copyfile(archive_path, destination)
    return actual_hex


def extract_provenance_bundle(
    spec: AgentSpec,
    version: str,
    attestations_url: str,
    expected_sha512_hex: str,
    *,
    expected_package: str | None = None,
) -> tuple[dict[str, str], dict]:
    document = fetch_json(attestations_url)
    entries = document.get("attestations")
    if not isinstance(entries, list):
        raise WatchError("npm attestations payload is missing attestations list")

    package_name = expected_package or spec.npm_package
    expected_purl = expected_npm_purl_for_package(package_name, version)
    for entry in entries:
        if not isinstance(entry, dict) or entry.get("predicateType") != SLSA_PROVENANCE_V1:
            continue
        bundle = entry.get("bundle")
        if not isinstance(bundle, dict):
            raise WatchError("SLSA provenance attestation is missing Sigstore bundle")
        envelope = bundle.get("dsseEnvelope")
        payload_b64 = envelope.get("payload") if isinstance(envelope, dict) else None
        if not isinstance(payload_b64, str):
            raise WatchError("SLSA provenance attestation is missing dsseEnvelope.payload")
        try:
            statement = json.loads(base64.b64decode(payload_b64, validate=True).decode("utf-8"))
        except Exception as error:
            raise WatchError(f"invalid SLSA provenance DSSE payload: {error}") from error
        if statement.get("predicateType") != SLSA_PROVENANCE_V1:
            raise WatchError("SLSA statement predicateType mismatch")
        if not statement_matches_subject(statement, expected_purl, expected_sha512_hex):
            raise WatchError(f"SLSA provenance subject does not match {expected_purl} and expected SHA-512")

        predicate = statement.get("predicate")
        workflow = (
            predicate.get("buildDefinition", {}).get("externalParameters", {}).get("workflow", {})
            if isinstance(predicate, dict)
            else {}
        )
        builder_id = (
            predicate.get("runDetails", {}).get("builder", {}).get("id", "")
            if isinstance(predicate, dict)
            else ""
        )
        repo_url = workflow.get("repository", "") if isinstance(workflow, dict) else ""
        workflow_path = workflow.get("path", "") if isinstance(workflow, dict) else ""
        workflow_ref = workflow.get("ref", "") if isinstance(workflow, dict) else ""
        if repo_url != spec.provenance_repo_url:
            raise WatchError(
                f"SLSA provenance repository = {repo_url!r}, expected {spec.provenance_repo_url!r}"
            )
        if not isinstance(builder_id, str) or not builder_id.startswith(GITHUB_HOSTED_BUILDER_PREFIX):
            raise WatchError(f"SLSA provenance builder = {builder_id!r}, expected GitHub-hosted Actions runner")
        return (
            {
                "repository": repo_url,
                "workflow_path": str(workflow_path),
                "workflow_ref": str(workflow_ref),
                "builder_id": builder_id,
            },
            bundle,
        )

    raise WatchError(f"no {SLSA_PROVENANCE_V1} attestation found for {package_name}@{version}")


def verify_provenance_attestation(
    spec: AgentSpec,
    version: str,
    attestations_url: str,
    expected_sha512_hex: str,
) -> dict[str, str]:
    provenance, _ = extract_provenance_bundle(spec, version, attestations_url, expected_sha512_hex)
    return provenance


def verify_sigstore_attestation(
    spec: AgentSpec,
    version: str,
    archive_path: Path,
    bundle: dict,
    expected_sha512_hex: str,
    expected_workflow_ref: str = "",
    *,
    expected_package: str | None = None,
) -> None:
    """Cryptographically verify the downloaded npm tarball against its SLSA v1 Sigstore bundle via gh."""
    with tempfile.TemporaryDirectory(prefix=f"codebox-{spec.key}-bundle-") as temporary:
        bundle_path = Path(temporary) / f"{spec.key}-{version}.sigstore.json"
        bundle_path.write_text(json.dumps(bundle) + "\n")
        verify_cmd = [
            "gh",
            "attestation",
            "verify",
            str(archive_path),
            "--bundle",
            str(bundle_path),
            "--repo",
            spec.upstream_repo,
            "--digest-alg",
            "sha512",
            "--deny-self-hosted-runners",
            "--predicate-type",
            SLSA_PROVENANCE_V1,
            "--cert-oidc-issuer",
            GITHUB_OIDC_ISSUER,
            "--format",
            "json",
        ]
        try:
            result = subprocess.run(verify_cmd, check=True, capture_output=True, text=True)
        except (OSError, subprocess.CalledProcessError) as error:
            stderr = getattr(error, "stderr", "")
            raise WatchError(f"gh attestation verify failed: {error} {stderr}".strip()) from error

    try:
        verified_entries = json.loads(result.stdout)
    except json.JSONDecodeError as error:
        raise WatchError(f"invalid gh attestation verify JSON: {error}") from error
    if not isinstance(verified_entries, list) or not verified_entries:
        raise WatchError("gh attestation verify returned no verified attestations")

    package_name = expected_package or spec.npm_package
    expected_purl = expected_npm_purl_for_package(package_name, version)
    for item in verified_entries:
        if not isinstance(item, dict):
            continue
        vr = item.get("verificationResult")
        if not isinstance(vr, dict):
            continue
        cert = vr.get("signature", {}).get("certificate", {}) if isinstance(vr.get("signature"), dict) else {}
        if not isinstance(cert, dict):
            continue
        if cert.get("issuer") != GITHUB_OIDC_ISSUER:
            raise WatchError(f"attestation certificate issuer = {cert.get('issuer')!r}, expected {GITHUB_OIDC_ISSUER!r}")
        if cert.get("sourceRepositoryURI") != spec.provenance_repo_url:
            raise WatchError(
                f"attestation certificate repository = {cert.get('sourceRepositoryURI')!r}, "
                f"expected {spec.provenance_repo_url!r}"
            )
        if cert.get("runnerEnvironment") != "github-hosted":
            raise WatchError(
                f"attestation certificate runnerEnvironment = {cert.get('runnerEnvironment')!r}, expected 'github-hosted'"
            )
        cert_ref = cert.get("sourceRepositoryRef")
        if expected_workflow_ref and isinstance(cert_ref, str) and cert_ref and cert_ref != expected_workflow_ref:
            raise WatchError(
                f"attestation certificate ref = {cert_ref!r} disagrees with statement ref {expected_workflow_ref!r}"
            )
        timestamps = vr.get("verifiedTimestamps")
        if not isinstance(timestamps, list) or not timestamps:
            raise WatchError("attestation is missing verified transparency timestamps")
        statement = vr.get("statement")
        if not isinstance(statement, dict) or statement.get("predicateType") != SLSA_PROVENANCE_V1:
            raise WatchError("verified attestation statement predicateType mismatch")
        if statement_matches_subject(statement, expected_purl, expected_sha512_hex):
            return

    raise WatchError(f"verified Sigstore attestation subject does not match {expected_purl} and expected SHA-512")


def verify_native_binary_package(spec: AgentSpec, pin: NativeBinaryPin, version: str) -> str:
    encoded = urllib.parse.quote(pin.npm_package, safe="")
    meta = fetch_json(f"{NPM_REGISTRY_ORIGIN}/{encoded}/{version}")
    dist = meta.get("dist")
    if not isinstance(dist, dict):
        raise WatchError(f"{pin.npm_package}@{version}: missing dist metadata")
    tarball_url = require_registry_url(dist.get("tarball", ""), f"{pin.npm_package} tarball URL")
    integrity = dist.get("integrity", "")
    if not isinstance(integrity, str) or not SRI_SHA512_RE.fullmatch(integrity):
        raise WatchError(f"{pin.npm_package}@{version}: dist.integrity must be a sha512 SRI string")
    attestations = dist.get("attestations")
    if not isinstance(attestations, dict):
        raise WatchError(f"{pin.npm_package}@{version}: dist.attestations is missing")
    attestations_url = require_registry_url(attestations.get("url", ""), f"{pin.npm_package} attestations URL")

    with tempfile.TemporaryDirectory(prefix=f"codebox-{spec.key}-native-") as temporary:
        archive_path = Path(temporary) / f"{pin.arg_name}-{version}.tgz"
        sha512_hex = download_and_verify_tarball(
            spec,
            version,
            tarball_url,
            integrity,
            destination=archive_path,
            expected_package=pin.npm_package,
            required_member=pin.binary_member,
        )
        provenance, bundle = extract_provenance_bundle(
            spec,
            version,
            attestations_url,
            sha512_hex,
            expected_package=pin.npm_package,
        )
        verify_sigstore_attestation(
            spec,
            version,
            archive_path,
            bundle,
            sha512_hex,
            expected_workflow_ref=provenance["workflow_ref"],
            expected_package=pin.npm_package,
        )
    return integrity[len("sha512-") :]


def verify_release(spec: AgentSpec, metadata: dict) -> dict:
    version = metadata.get("candidate_version", "")
    parse_semver(version)
    with tempfile.TemporaryDirectory(prefix=f"codebox-{spec.key}-verify-") as temporary:
        archive_path = Path(temporary) / f"{spec.key}-{version}.tgz"
        sha512_hex = download_and_verify_tarball(
            spec,
            version,
            metadata["tarball_url"],
            metadata["integrity"],
            destination=archive_path,
        )
        provenance, bundle = extract_provenance_bundle(spec, version, metadata["attestations_url"], sha512_hex)
        verify_sigstore_attestation(
            spec,
            version,
            archive_path,
            bundle,
            sha512_hex,
            expected_workflow_ref=provenance["workflow_ref"],
        )
    result: dict = {
        "sha512_hex": sha512_hex,
        **provenance,
    }
    if spec.native_binary_pins:
        result["native_binary_sha512"] = {
            pin.arg_name: verify_native_binary_package(spec, pin, version) for pin in spec.native_binary_pins
        }
    return result


def issue_title_for(spec: AgentSpec, version: str) -> str:
    return f"{spec.issue_title_prefix}: v{version} available"


def open_or_find_issue(spec: AgentSpec, metadata: dict, verified: dict[str, str], issue_body_path: Path) -> int:
    version = metadata["candidate_version"]
    pinned = metadata["pinned_version"]
    title = issue_title_for(spec, version)

    list_cmd = [
        "gh",
        "issue",
        "list",
        "--state",
        "open",
        "--limit",
        "100",
        "--search",
        f'"{spec.issue_title_prefix}" in:title',
        "--json",
        "number,title",
    ]
    try:
        result = subprocess.run(list_cmd, check=True, capture_output=True, text=True)
        issues = json.loads(result.stdout)
    except (OSError, subprocess.CalledProcessError, json.JSONDecodeError) as error:
        raise WatchError(f"list open tracking issues: {error}") from error

    matching = [item["number"] for item in issues if isinstance(item, dict) and item.get("title") == title]
    if len(matching) > 1:
        raise WatchError(f"expected at most one open tracking issue for v{version}, found {matching}")
    if len(matching) == 1:
        number = int(matching[0])
        print(f"A tracking issue for {spec.display_name} v{version} is already open (#{number}).")
        return number

    latest_note = ""
    latest_version = metadata.get("latest_version", "")
    if latest_version and latest_version != version:
        latest_note = (
            f"- Latest upstream version (still within {metadata['min_age_days']}-day cooldown): "
            f"`v{latest_version}` (published `{metadata.get('latest_published_at', 'unknown')}`)\n"
        )

    issue_body_path.write_text(
        f"A new cooled upstream {spec.display_name} release (`{spec.npm_package}`) is available.\n\n"
        f"- Pinned version: `v{pinned}`\n"
        f"- Eligible upstream version: `v{version}` (published `{metadata['published_at']}`)\n"
        f"{latest_note}"
        f"- Tarball SRI integrity: `{metadata['integrity']}`\n"
        f"- SLSA v1 provenance: `{verified['repository']}` (`{verified['workflow_path']}` @ `{verified['workflow_ref']}`)\n"
        f"- Upstream diff: https://github.com/{spec.upstream_repo}/compare/v{pinned}...v{version}\n\n"
        "Verification performed before opening this issue:\n"
        "1. Downloaded the npm tarball from `https://registry.npmjs.org/` and matched its SHA-512 against `dist.integrity` and the SLSA v1 provenance subject.\n"
        "2. Verified `package/package.json` metadata and expected CLI binary entry (`" + spec.bin_name + "`).\n"
        "3. Cryptographically verified the Sigstore SLSA v1 provenance bundle against the downloaded tarball via `gh attestation verify` (`--digest-alg sha512 --deny-self-hosted-runners`).\n\n"
        "Automation and review:\n"
        f"1. The watcher prepares one signed draft PR updating all {spec.display_name} pins, tests, and documentation together.\n"
        "2. Marking the draft ready for review starts the required hosted CI and review checks. Merging remains manual.\n"
    )

    create_cmd = [
        "gh",
        "issue",
        "create",
        "--title",
        title,
        "--label",
        "enhancement",
        "--body-file",
        str(issue_body_path),
    ]
    try:
        created = subprocess.run(create_cmd, check=True, capture_output=True, text=True)
    except (OSError, subprocess.CalledProcessError) as error:
        stderr = getattr(error, "stderr", "")
        raise WatchError(f"create tracking issue: {error} {stderr}".strip()) from error
    issue_url = created.stdout.strip()
    tail = issue_url.rsplit("/", 1)[-1]
    if not tail.isdigit():
        raise WatchError(f"could not parse created tracking issue number from {issue_url!r}")
    print(issue_url)
    return int(tail)


def replace_exact(
    contents: dict[Path, str],
    root: Path,
    relative: str,
    old: str,
    new: str,
    expected_count: int = 1,
) -> None:
    path = root / relative
    text = contents.get(path)
    if text is None:
        try:
            text = path.read_text()
        except OSError as error:
            raise WatchError(f"read {relative}: {error}") from error
    actual_count = text.count(old)
    if actual_count != expected_count:
        raise WatchError(f"{relative}: expected {expected_count} occurrences of {old!r}, found {actual_count}")
    contents[path] = text.replace(old, new)


def replace_dockerfile_arg(
    contents: dict[Path, str],
    root: Path,
    relative: str,
    arg_name: str,
    new_value: str,
) -> None:
    sri_sha512_to_hex(f"sha512-{new_value}")
    path = root / relative
    text = contents.get(path)
    if text is None:
        try:
            text = path.read_text()
        except OSError as error:
            raise WatchError(f"read {relative}: {error}") from error
    pattern = re.compile(rf'^ARG {re.escape(arg_name)}="[A-Za-z0-9+/=]+"$', re.MULTILINE)
    matches = pattern.findall(text)
    if len(matches) != 1:
        raise WatchError(f"{relative}: expected 1 ARG {arg_name} definition, found {len(matches)}")
    contents[path] = pattern.sub(f'ARG {arg_name}="{new_value}"', text, count=1)


def refresh_npm_lockfile(
    package_json_text: str,
    existing_lockfile_text: str | None,
    npm_package: str,
    expected_version: str,
) -> str:
    with tempfile.TemporaryDirectory(prefix="codebox-lockfile-") as temporary:
        work_dir = Path(temporary)
        (work_dir / "package.json").write_text(package_json_text)
        if existing_lockfile_text is not None:
            (work_dir / "package-lock.json").write_text(existing_lockfile_text)
        cmd = [
            "npm",
            "install",
            "--package-lock-only",
            "--ignore-scripts",
            "--no-audit",
            "--no-fund",
        ]
        try:
            subprocess.run(cmd, cwd=work_dir, check=True, capture_output=True, text=True)
        except (OSError, subprocess.CalledProcessError) as error:
            stderr = getattr(error, "stderr", "")
            raise WatchError(f"refresh package-lock.json for {npm_package}@{expected_version}: {error} {stderr}".strip()) from error
        lockfile_path = work_dir / "package-lock.json"
        if not lockfile_path.is_file():
            raise WatchError("npm install --package-lock-only did not produce package-lock.json")
        updated = lockfile_path.read_text()
    try:
        parsed = json.loads(updated)
    except json.JSONDecodeError as error:
        raise WatchError(f"refreshed package-lock.json is invalid JSON: {error}") from error
    packages = parsed.get("packages")
    entry = packages.get(f"node_modules/{npm_package}") if isinstance(packages, dict) else None
    resolved_version = entry.get("version") if isinstance(entry, dict) else None
    if resolved_version != expected_version:
        raise WatchError(
            f"refreshed package-lock.json resolved {npm_package} to {resolved_version!r}, expected {expected_version!r}"
        )
    return updated


def write_pr_body(
    path: Path,
    spec: AgentSpec,
    metadata: dict,
    verified: dict,
    issue_number: int,
) -> None:
    old = metadata["pinned_version"]
    new = metadata["candidate_version"]
    latest_version = metadata.get("latest_version", "")
    cooldown_line = ""
    if latest_version and latest_version != new:
        cooldown_line = (
            f"\nNote: `{spec.npm_package}@{latest_version}` is already published on npm "
            f"(`{metadata.get('latest_published_at', 'unknown')}`) but remains within the "
            f"{metadata['min_age_days']}-day release cooldown.\n"
        )
    rel_paths = list(dict.fromkeys(r.relative_path for r in spec.replacements))
    if spec.lockfile_dir:
        lockfile_rel = f"{spec.lockfile_dir}/package-lock.json"
        if lockfile_rel not in rel_paths:
            rel_paths.append(lockfile_rel)
    updated_files = "\n".join(f"- `{file_path}`" for file_path in rel_paths)
    native_section = ""
    native_digests = verified.get("native_binary_sha512")
    if isinstance(native_digests, dict) and native_digests:
        native_lines = "\n".join(f"  - `{arg_name}`: `sha512-{digest}`" for arg_name, digest in native_digests.items())
        native_section = f"- Verified native binary SHA-512 digests:\n{native_lines}\n"
    path.write_text(
        f"Prepare the coordinated {spec.display_name} (`{spec.npm_package}`) update from v{old} to v{new}. "
        "The npm tarball was downloaded, checked against `dist.integrity` and the SLSA v1 provenance subject, "
        "and cryptographically verified via `gh attestation verify` (`--digest-alg sha512 --deny-self-hosted-runners`).\n\n"
        "This PR stays a draft so review remains explicit. Marking it ready for review triggers the required hosted CI checks. "
        f"Review the [upstream release](https://github.com/{spec.upstream_repo}/releases/tag/v{new}) and "
        f"[changes since v{old}](https://github.com/{spec.upstream_repo}/compare/v{old}...v{new}).\n"
        f"{cooldown_line}\n"
        f"Closes #{issue_number}\n\n"
        "<details><summary>Update details</summary>\n\n"
        f"- Package: `{spec.npm_package}@{new}` (published `{metadata['published_at']}`)\n"
        f"- Verified SRI integrity: `{metadata['integrity']}`\n"
        f"- Verified SHA-512: `{verified['sha512_hex']}`\n"
        f"- SLSA v1 provenance: `{verified['repository']}` (`{verified['workflow_path']}` @ `{verified['workflow_ref']}`)\n"
        f"{native_section}\n"
        "Updated files:\n"
        f"{updated_files}\n\n"
        "</details>\n\n"
        "## Qualification boundary\n\n"
        "Hosted tests cover the Go unit suite, guest-image manifest checks, and host-side agent checks; "
        "prebaked GHCR guest images must be published from `deploy/guest-images/` and pinned in `microsandbox.go` and `plugins/runtime/microsandbox/client.go` for offline `integration-guest-prep`, "
        "and live microVM startup and interactive TUI qualification remain a separate manual step on native hardware. "
        "Historical ADRs and changelogs are left untouched.\n"
    )


def apply_update(
    repo_root: Path,
    spec: AgentSpec,
    metadata: dict,
    verified: dict,
    issue_number: int,
    body_path: Path,
    *,
    refresh_lockfile_fn: Callable[[str, str | None, str, str], str] = refresh_npm_lockfile,
) -> None:
    if issue_number <= 0:
        raise WatchError("a positive tracking issue number is required")
    old = read_pinned_version(repo_root, spec)
    new = metadata.get("candidate_version", "")
    if parse_semver(new) <= parse_semver(old):
        raise WatchError(f"candidate version {new} must be greater than pinned version {old}")
    if old != metadata.get("pinned_version"):
        raise WatchError(
            f"checkout pin {old} drifted from resolved metadata pin {metadata.get('pinned_version')}"
        )

    contents: dict[Path, str] = {}
    for rule in spec.replacements:
        replace_exact(
            contents,
            repo_root,
            rule.relative_path,
            rule.old_template.format(old=old, new=new),
            rule.new_template.format(old=old, new=new),
            expected_count=rule.expected_count,
        )

    if spec.native_binary_pins:
        native_digests = verified.get("native_binary_sha512")
        if not isinstance(native_digests, dict):
            raise WatchError(f"{spec.display_name}: verified metadata is missing native_binary_sha512")
        for pin in spec.native_binary_pins:
            digest = native_digests.get(pin.arg_name)
            if not isinstance(digest, str) or not digest:
                raise WatchError(f"{spec.display_name}: missing verified SHA-512 for {pin.arg_name}")
            replace_dockerfile_arg(contents, repo_root, pin.relative_path, pin.arg_name, digest)

    if spec.lockfile_dir:
        pkg_path = repo_root / spec.lockfile_dir / "package.json"
        lock_path = repo_root / spec.lockfile_dir / "package-lock.json"
        pkg_text = contents.get(pkg_path)
        if pkg_text is None:
            try:
                pkg_text = pkg_path.read_text()
            except OSError as error:
                raise WatchError(f"read {spec.lockfile_dir}/package.json: {error}") from error
        existing_lock = lock_path.read_text() if lock_path.is_file() else None
        contents[lock_path] = refresh_lockfile_fn(pkg_text, existing_lock, spec.npm_package, new)

    for path, text in contents.items():
        path.write_text(text)

    write_pr_body(body_path, spec, metadata, verified, issue_number)
    print(f"Prepared {spec.display_name} v{old} -> v{new}; PR body: {body_path}")


def strip_v_prefix(tag: str) -> str:
    if not isinstance(tag, str) or not tag.startswith("v"):
        raise WatchError(f"expected v-prefixed release tag, got {tag!r}")
    version = tag[1:]
    parse_semver(version)
    return version


def select_github_release(
    releases: list[dict],
    latest_release: dict,
    pinned_version: str,
    min_age_days: int,
    now: datetime | None = None,
) -> dict:
    if min_age_days < 0:
        raise WatchError("min_age_days must be non-negative")
    pinned_tuple = parse_semver(pinned_version)
    now_utc = (now or datetime.now(timezone.utc)).astimezone(timezone.utc)
    cutoff = now_utc - timedelta(days=min_age_days)

    if not isinstance(latest_release, dict) or not isinstance(releases, list):
        raise WatchError("invalid GitHub releases payload")
    latest_version = strip_v_prefix(latest_release.get("tag_name", ""))
    latest_tuple = parse_semver(latest_version)
    latest_published = str(latest_release.get("published_at") or "")

    candidates: list[dict] = list(releases)
    if all(not isinstance(item, dict) or item.get("tag_name") != f"v{latest_version}" for item in candidates):
        candidates.append(latest_release)

    eligible: list[tuple[tuple[int, int, int], str, str]] = []
    seen_versions: set[str] = set()
    for item in candidates:
        if not isinstance(item, dict) or item.get("draft") or item.get("prerelease"):
            continue
        tag = item.get("tag_name", "")
        if not isinstance(tag, str) or not tag.startswith("v"):
            continue
        candidate = tag[1:]
        if not STABLE_SEMVER_RE.fullmatch(candidate) or candidate in seen_versions:
            continue
        seen_versions.add(candidate)
        candidate_tuple = parse_semver(candidate)
        if candidate_tuple <= pinned_tuple or candidate_tuple > latest_tuple:
            continue
        published_raw = item.get("published_at")
        if not isinstance(published_raw, str) or not published_raw:
            continue
        if parse_iso8601(published_raw) <= cutoff:
            eligible.append((candidate_tuple, candidate, published_raw))

    if not eligible:
        return {
            "pinned_version": pinned_version,
            "latest_version": latest_version,
            "latest_published_at": latest_published,
            "min_age_days": min_age_days,
            "update_available": False,
            "candidate_version": "",
        }

    eligible.sort(key=lambda entry: entry[0])
    _, chosen_version, chosen_published = eligible[-1]
    return {
        "pinned_version": pinned_version,
        "latest_version": latest_version,
        "latest_published_at": latest_published,
        "min_age_days": min_age_days,
        "update_available": True,
        "candidate_version": chosen_version,
        "published_at": chosen_published,
    }


def fetch_github_releases(upstream_repo: str) -> tuple[list[dict], dict]:
    try:
        latest_res = subprocess.run(
            ["gh", "api", f"repos/{upstream_repo}/releases/latest"],
            check=True,
            capture_output=True,
            text=True,
        )
        list_res = subprocess.run(
            ["gh", "api", f"repos/{upstream_repo}/releases?per_page=50"],
            check=True,
            capture_output=True,
            text=True,
        )
        latest = json.loads(latest_res.stdout)
        releases = json.loads(list_res.stdout)
    except (OSError, subprocess.CalledProcessError, json.JSONDecodeError) as error:
        stderr = getattr(error, "stderr", "")
        raise WatchError(f"fetch GitHub releases for {upstream_repo}: {error} {stderr}".strip()) from error
    if not isinstance(latest, dict) or not isinstance(releases, list):
        raise WatchError(f"unexpected GitHub releases JSON shape for {upstream_repo}")
    return releases, latest


def parse_branch_version(spec: TargetLifecycleSpec, head_ref: object) -> str | None:
    if not isinstance(head_ref, str) or not head_ref.startswith(spec.branch_prefix):
        return None
    version = head_ref[len(spec.branch_prefix) :]
    return version if STABLE_SEMVER_RE.fullmatch(version) else None


def parse_issue_version(spec: TargetLifecycleSpec, title: object) -> str | None:
    if not isinstance(title, str):
        return None
    patterns = [(f"{spec.issue_title_prefix}: v", " available")]
    for legacy in spec.legacy_issue_title_prefixes:
        patterns.append((f"{legacy} : v", " disponible"))
        patterns.append((f"{legacy}: v", " disponible"))
    for prefix, suffix in patterns:
        if title.startswith(prefix) and title.endswith(suffix):
            version = title[len(prefix) : len(title) - len(suffix)]
            if STABLE_SEMVER_RE.fullmatch(version):
                return version
    return None


GITHUB_ACTIONS_BOT_EMAIL = "41898282+github-actions[bot]@users.noreply.github.com"
GITHUB_WEBFLOW_EMAIL = "noreply@github.com"
SUPERSEDE_PRS_QUERY = """
query($owner: String!, $repo: String!) {
  repository(owner: $owner, name: $repo) {
    pullRequests(states: OPEN, first: 100) {
      nodes {
        number
        headRefName
        isDraft
        author { login }
        commits(first: 20) {
          totalCount
          nodes {
            commit {
              oid
              author { name email user { login } }
              committer { name email }
              signature { isValid state signer { login } }
            }
          }
        }
        comments(last: 50) {
          nodes { body }
        }
        timelineItems(itemTypes: [HEAD_REF_FORCE_PUSHED_EVENT, READY_FOR_REVIEW_EVENT], first: 20) {
          nodes {
            __typename
            ... on HeadRefForcePushedEvent { actor { login } }
            ... on ReadyForReviewEvent { actor { login } }
          }
        }
      }
    }
  }
}
"""


def is_bot_actor(actor: object) -> bool:
    if not isinstance(actor, dict):
        return False
    return actor.get("login") in GITHUB_ACTIONS_LOGINS or actor.get("name") in GITHUB_ACTIONS_LOGINS


def is_unamended_bot_commit(commit: object) -> bool:
    """Return True only for commits created on GitHub by github-actions[bot] and signed by web-flow.

    A local `git commit --amend` without `--reset-author` keeps `author` as github-actions[bot]
    but replaces `committer` and cannot produce a valid `web-flow` signature; a human edit via
    GitHub's web UI or GraphQL API is signed by `web-flow` but stamps the human as `author`.
    """
    if not isinstance(commit, dict):
        return False
    author = commit.get("author")
    if not isinstance(author, dict):
        return False
    bot_authored = is_bot_actor(author.get("user")) or (
        author.get("name") == "github-actions[bot]" and author.get("email") == GITHUB_ACTIONS_BOT_EMAIL
    )
    if not bot_authored:
        return False
    committer = commit.get("committer")
    if not isinstance(committer, dict) or committer.get("email") != GITHUB_WEBFLOW_EMAIL:
        return False
    signature = commit.get("signature")
    if not isinstance(signature, dict) or signature.get("isValid") is not True or signature.get("state") != "VALID":
        return False
    signer = signature.get("signer")
    return isinstance(signer, dict) and signer.get("login") == "web-flow"


def is_untouched_bot_draft(pr: dict) -> bool:
    if pr.get("isDraft") is not True or not is_bot_actor(pr.get("author")):
        return False
    timeline = pr.get("timelineItems")
    timeline_nodes = timeline.get("nodes") if isinstance(timeline, dict) else None
    if not isinstance(timeline_nodes, list):
        return False
    for event in timeline_nodes:
        if not isinstance(event, dict):
            return False
        kind = event.get("__typename")
        if kind == "ReadyForReviewEvent":
            return False
        if kind == "HeadRefForcePushedEvent" and not is_bot_actor(event.get("actor")):
            return False
    commits_conn = pr.get("commits")
    if not isinstance(commits_conn, dict):
        return False
    nodes = commits_conn.get("nodes")
    total = commits_conn.get("totalCount")
    if not isinstance(nodes, list) or not isinstance(total, int) or total < 1 or total != len(nodes):
        return False
    return all(isinstance(node, dict) and is_unamended_bot_commit(node.get("commit")) for node in nodes)


def pr_comment_bodies(pr: dict) -> list[str]:
    raw_comments = pr.get("comments")
    if isinstance(raw_comments, dict):
        raw_comments = raw_comments.get("nodes")
    if not isinstance(raw_comments, list):
        return []
    return [str(item.get("body") or "") for item in raw_comments if isinstance(item, dict)]


def classify_open_prs(spec: TargetLifecycleSpec, candidate_version: str, open_prs: list[dict]) -> dict[str, str]:
    candidate_tuple = parse_semver(candidate_version)
    exact_matches: list[int] = []
    higher_matches: list[tuple[tuple[int, int, int], str, int]] = []

    for pr in open_prs:
        if not isinstance(pr, dict):
            continue
        version = parse_branch_version(spec, pr.get("headRefName"))
        number = pr.get("number")
        if version is None or not isinstance(number, int):
            continue
        ver_tuple = parse_semver(version)
        if ver_tuple == candidate_tuple:
            exact_matches.append(number)
        elif ver_tuple > candidate_tuple:
            higher_matches.append((ver_tuple, version, number))

    if len(exact_matches) > 1:
        raise WatchError(f"duplicate open {spec.display_name} update PRs for v{candidate_version}: {exact_matches}")
    if higher_matches:
        higher_matches.sort(key=lambda entry: entry[0])
        _, newer_ver, newer_num = higher_matches[-1]
        return {
            "newer_pr_open": "true",
            "newer_pr_number": str(newer_num),
            "newer_pr_version": newer_ver,
            "pr_number": "",
        }
    return {
        "newer_pr_open": "false",
        "newer_pr_number": "",
        "newer_pr_version": "",
        "pr_number": str(exact_matches[0]) if exact_matches else "",
    }


def plan_supersede_actions(
    spec: TargetLifecycleSpec,
    candidate_version: str,
    new_pr_number: int,
    new_issue_number: int,
    open_prs: list[dict],
    open_issues: list[dict],
) -> tuple[int, list[tuple[int, str]], list[tuple[int, str]], list[tuple[int, str]]]:
    if new_issue_number <= 0:
        raise WatchError("a positive tracking issue number is required to supersede older issues")
    candidate_tuple = parse_semver(candidate_version)
    expected_head = f"{spec.branch_prefix}{candidate_version}"

    matching_new = [
        pr["number"]
        for pr in open_prs
        if isinstance(pr, dict) and pr.get("headRefName") == expected_head and isinstance(pr.get("number"), int)
    ]
    if len(matching_new) > 1:
        raise WatchError(f"duplicate open {spec.display_name} update PRs on {expected_head}: {matching_new}")
    resolved_pr = new_pr_number if new_pr_number > 0 else (matching_new[0] if matching_new else 0)
    if resolved_pr <= 0 or resolved_pr not in matching_new:
        raise WatchError(
            f"cannot supersede older {spec.display_name} PRs: expected open PR #{resolved_pr} on {expected_head}"
        )

    older_prs: list[tuple[tuple[int, int, int], str, dict]] = []
    for pr in open_prs:
        if not isinstance(pr, dict) or not isinstance(pr.get("number"), int) or pr["number"] == resolved_pr:
            continue
        version = parse_branch_version(spec, pr.get("headRefName"))
        if version is None:
            continue
        ver_tuple = parse_semver(version)
        if ver_tuple < candidate_tuple:
            older_prs.append((ver_tuple, version, pr))
    older_prs.sort(key=lambda entry: (entry[0], entry[2]["number"]))

    pr_closures: list[tuple[int, str]] = []
    pr_notes: list[tuple[int, str]] = []
    preserved_versions: set[str] = set()
    ref_marker = f"#{resolved_pr}"

    for _, version, pr in older_prs:
        pr_num = int(pr["number"])
        if is_untouched_bot_draft(pr):
            pr_closures.append((pr_num, version))
        else:
            preserved_versions.add(version)
            already_noted = any(ref_marker in body for body in pr_comment_bodies(pr))
            if not already_noted:
                pr_notes.append((pr_num, version))

    older_issues: list[tuple[tuple[int, int, int], str, int]] = []
    for issue in open_issues:
        if not isinstance(issue, dict) or not isinstance(issue.get("number"), int):
            continue
        issue_num = int(issue["number"])
        if issue_num == new_issue_number or not is_bot_actor(issue.get("author")):
            continue
        version = parse_issue_version(spec, issue.get("title"))
        if version is None:
            continue
        ver_tuple = parse_semver(version)
        if ver_tuple < candidate_tuple and version not in preserved_versions:
            older_issues.append((ver_tuple, version, issue_num))
    older_issues.sort(key=lambda entry: (entry[0], entry[2]))
    issue_closures = [(num, ver) for _, ver, num in older_issues]

    return resolved_pr, pr_closures, pr_notes, issue_closures


def resolve_owner_repo(explicit_repo: str = "") -> tuple[str, str]:
    repo = explicit_repo or os.environ.get("GH_REPO", "") or os.environ.get("GITHUB_REPOSITORY", "")
    if not repo:
        try:
            res = subprocess.run(
                ["gh", "repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner"],
                check=True,
                capture_output=True,
                text=True,
            )
            repo = res.stdout.strip()
        except (OSError, subprocess.CalledProcessError) as error:
            stderr = getattr(error, "stderr", "")
            raise WatchError(f"resolve GitHub repository: {error} {stderr}".strip()) from error
    parts = repo.split("/")
    if len(parts) != 2 or not parts[0] or not parts[1]:
        raise WatchError(f"expected OWNER/REPO repository name, got {repo!r}")
    return parts[0], parts[1]


def supersede_older_updates(
    spec: TargetLifecycleSpec,
    candidate_version: str,
    new_pr_number: int,
    new_issue_number: int,
    repository: str = "",
) -> None:
    owner, repo = resolve_owner_repo(repository)
    try:
        pr_res = subprocess.run(
            [
                "gh",
                "api",
                "graphql",
                "-f",
                f"query={SUPERSEDE_PRS_QUERY}",
                "-f",
                f"owner={owner}",
                "-f",
                f"repo={repo}",
            ],
            check=True,
            capture_output=True,
            text=True,
        )
        issue_res = subprocess.run(
            [
                "gh",
                "issue",
                "list",
                "--state",
                "open",
                "--label",
                "enhancement",
                "--limit",
                "100",
                "--json",
                "number,title,author",
            ],
            check=True,
            capture_output=True,
            text=True,
        )
        pr_doc = json.loads(pr_res.stdout)
        open_prs = pr_doc["data"]["repository"]["pullRequests"]["nodes"]
        open_issues = json.loads(issue_res.stdout)
    except (OSError, subprocess.CalledProcessError, KeyError, TypeError, json.JSONDecodeError) as error:
        stderr = getattr(error, "stderr", "")
        raise WatchError(f"list open PRs/issues for superseding: {error} {stderr}".strip()) from error
    if not isinstance(open_prs, list) or not isinstance(open_issues, list):
        raise WatchError("unexpected open PRs/issues payload shape")

    resolved_pr, pr_closures, pr_notes, issue_closures = plan_supersede_actions(
        spec,
        candidate_version,
        new_pr_number,
        new_issue_number,
        open_prs,
        open_issues,
    )

    for old_pr, old_ver in pr_closures:
        comment = f"Superseded by #{resolved_pr} (`v{candidate_version}`)."
        try:
            subprocess.run(
                ["gh", "pr", "close", str(old_pr), "--delete-branch", "--comment", comment],
                check=True,
                capture_output=True,
                text=True,
            )
        except (OSError, subprocess.CalledProcessError) as error:
            stderr = getattr(error, "stderr", "")
            raise WatchError(f"close superseded PR #{old_pr} (v{old_ver}): {error} {stderr}".strip()) from error
        print(f"Closed superseded {spec.display_name} draft PR #{old_pr} (v{old_ver}) -> #{resolved_pr}.")

    for old_pr, old_ver in pr_notes:
        note = f"Note: a newer cooled {spec.display_name} release (`v{candidate_version}`) is available in #{resolved_pr}."
        try:
            subprocess.run(
                ["gh", "pr", "comment", str(old_pr), "--body", note],
                check=True,
                capture_output=True,
                text=True,
            )
        except (OSError, subprocess.CalledProcessError) as error:
            stderr = getattr(error, "stderr", "")
            raise WatchError(f"comment on active PR #{old_pr} (v{old_ver}): {error} {stderr}".strip()) from error
        print(f"Left active {spec.display_name} PR #{old_pr} (v{old_ver}) open with note -> #{resolved_pr}.")

    for old_issue, old_ver in issue_closures:
        comment = f"Superseded by #{new_issue_number} (#{resolved_pr}, `v{candidate_version}`)."
        try:
            subprocess.run(
                ["gh", "issue", "close", str(old_issue), "--reason", "not planned", "--comment", comment],
                check=True,
                capture_output=True,
                text=True,
            )
        except (OSError, subprocess.CalledProcessError) as error:
            stderr = getattr(error, "stderr", "")
            raise WatchError(f"close superseded issue #{old_issue} (v{old_ver}): {error} {stderr}".strip()) from error
        print(f"Closed superseded {spec.display_name} issue #{old_issue} (v{old_ver}) -> #{new_issue_number}.")


def write_github_outputs(output_path: Path | None, values: dict[str, str]) -> None:
    if output_path is None:
        return
    with output_path.open("a", encoding="utf-8") as handle:
        for key, value in values.items():
            if "\n" in value or "\r" in value:
                raise WatchError(f"GitHub output {key!r} contains a newline")
            handle.write(f"{key}={value}\n")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo-root", type=Path, default=Path(__file__).resolve().parents[2])
    subparsers = parser.add_subparsers(dest="command", required=True)

    resolve_parser = subparsers.add_parser("resolve", help="Resolve pinned and cooldown-eligible npm version")
    resolve_parser.add_argument("--agent", choices=sorted(AGENT_SPECS), required=True)
    resolve_parser.add_argument("--min-age-days", type=int, default=7)
    resolve_parser.add_argument("--metadata-path", type=Path, required=True)
    resolve_parser.add_argument("--github-output", type=Path)

    gh_release_parser = subparsers.add_parser(
        "resolve-github-release",
        help="Resolve pinned and cooldown-eligible GitHub release version (Microsandbox)",
    )
    gh_release_parser.add_argument("--pinned-version", required=True)
    gh_release_parser.add_argument("--upstream-repo", default="superradcompany/microsandbox")
    gh_release_parser.add_argument("--min-age-days", type=int, default=7)
    gh_release_parser.add_argument("--metadata-path", type=Path, required=True)
    gh_release_parser.add_argument("--github-output", type=Path)

    open_prs_parser = subparsers.add_parser("check-open-prs", help="Check open automation update PRs for a target")
    open_prs_parser.add_argument("--target", choices=sorted(TARGET_LIFECYCLE_SPECS), required=True)
    open_prs_parser.add_argument("--candidate-version", required=True)
    open_prs_parser.add_argument("--github-output", type=Path)

    issue_parser = subparsers.add_parser("verify-and-issue", help="Verify provenance/signatures and open tracking issue")
    issue_parser.add_argument("--agent", choices=sorted(AGENT_SPECS), required=True)
    issue_parser.add_argument("--metadata-path", type=Path, required=True)
    issue_parser.add_argument("--verified-path", type=Path, required=True)
    issue_parser.add_argument("--issue-body-path", type=Path, required=True)
    issue_parser.add_argument("--github-output", type=Path)

    update_parser = subparsers.add_parser("update", help="Apply coordinated pin/doc updates and render PR body")
    update_parser.add_argument("--agent", choices=sorted(AGENT_SPECS), required=True)
    update_parser.add_argument("--metadata-path", type=Path, required=True)
    update_parser.add_argument("--verified-path", type=Path, required=True)
    update_parser.add_argument("--issue-number", type=int, required=True)
    update_parser.add_argument("--body-path", type=Path, required=True)

    supersede_parser = subparsers.add_parser("supersede", help="Supersede older bot draft PRs and tracking issues")
    supersede_parser.add_argument("--target", choices=sorted(TARGET_LIFECYCLE_SPECS), required=True)
    supersede_parser.add_argument("--candidate-version", required=True)
    supersede_parser.add_argument("--new-pr-number", type=int, default=0)
    supersede_parser.add_argument("--new-issue-number", type=int, required=True)

    args = parser.parse_args()

    if args.command == "resolve":
        spec = AGENT_SPECS[args.agent]
        pinned = read_pinned_version(args.repo_root, spec)
        packument = fetch_npm_packument(spec.npm_package)
        metadata = select_candidate_release(packument, pinned, args.min_age_days)
        args.metadata_path.write_text(json.dumps(metadata, indent=2) + "\n")
        candidate = metadata["candidate_version"]
        update_available = "true" if metadata["update_available"] else "false"
        write_github_outputs(
            args.github_output,
            {
                "pinned_version": pinned,
                "candidate_version": candidate,
                "latest_version": metadata["latest_version"],
                "latest_published_at": str(metadata.get("latest_published_at", "")),
                "min_age_days": str(args.min_age_days),
                "update_available": update_available,
                "display_name": spec.display_name,
                "npm_package": spec.npm_package,
                "branch": f"{spec.branch_prefix}{candidate}" if candidate else "",
                "commit_title": f"{spec.commit_prefix}{candidate}" if candidate else "",
            },
        )
        print(
            f"{spec.display_name}: pinned={pinned} latest={metadata['latest_version']} "
            f"eligible={candidate or 'none'} (min_age_days={args.min_age_days})"
        )
        return

    if args.command == "resolve-github-release":
        lifecycle = TARGET_LIFECYCLE_SPECS["microsandbox"]
        releases, latest = fetch_github_releases(args.upstream_repo)
        metadata = select_github_release(releases, latest, args.pinned_version, args.min_age_days)
        args.metadata_path.write_text(json.dumps(metadata, indent=2) + "\n")
        candidate = metadata["candidate_version"]
        update_available = "true" if metadata["update_available"] else "false"
        write_github_outputs(
            args.github_output,
            {
                "pinned_version": args.pinned_version,
                "candidate_version": candidate,
                "latest_version": metadata["latest_version"],
                "latest_published_at": str(metadata.get("latest_published_at", "")),
                "min_age_days": str(args.min_age_days),
                "update_available": update_available,
                "display_name": lifecycle.display_name,
                "npm_package": "",
                "branch": f"{lifecycle.branch_prefix}{candidate}" if candidate else "",
                "commit_title": f"{lifecycle.commit_prefix}{candidate}" if candidate else "",
            },
        )
        print(
            f"{lifecycle.display_name}: pinned={args.pinned_version} latest={metadata['latest_version']} "
            f"eligible={candidate or 'none'} (min_age_days={args.min_age_days})"
        )
        return

    if args.command == "check-open-prs":
        lifecycle = TARGET_LIFECYCLE_SPECS[args.target]
        try:
            res = subprocess.run(
                ["gh", "pr", "list", "--state", "open", "--limit", "100", "--json", "number,headRefName,title"],
                check=True,
                capture_output=True,
                text=True,
            )
            open_prs = json.loads(res.stdout)
        except (OSError, subprocess.CalledProcessError, json.JSONDecodeError) as error:
            stderr = getattr(error, "stderr", "")
            raise WatchError(f"list open {lifecycle.display_name} PRs: {error} {stderr}".strip()) from error
        outputs = classify_open_prs(lifecycle, args.candidate_version, open_prs)
        write_github_outputs(args.github_output, outputs)
        if outputs["newer_pr_open"] == "true":
            print(
                f"Skipping {lifecycle.display_name} v{args.candidate_version}: newer update PR "
                f"#{outputs['newer_pr_number']} (v{outputs['newer_pr_version']}) is already open."
            )
        elif outputs["pr_number"]:
            print(f"An update PR for {lifecycle.branch_prefix}{args.candidate_version} is already open (#{outputs['pr_number']}).")
        return

    if args.command == "supersede":
        lifecycle = TARGET_LIFECYCLE_SPECS[args.target]
        supersede_older_updates(
            lifecycle,
            args.candidate_version,
            args.new_pr_number,
            args.new_issue_number,
        )
        return

    spec = AGENT_SPECS[args.agent]
    if args.command == "verify-and-issue":
        metadata = json.loads(args.metadata_path.read_text())
        if not metadata.get("update_available"):
            raise WatchError("verify-and-issue called without an eligible update")
        verified = verify_release(spec, metadata)
        args.verified_path.write_text(json.dumps(verified, indent=2) + "\n")
        issue_number = open_or_find_issue(spec, metadata, verified, args.issue_body_path)
        write_github_outputs(args.github_output, {"issue_number": str(issue_number)})
        return

    if args.command == "update":
        metadata = json.loads(args.metadata_path.read_text())
        verified = json.loads(args.verified_path.read_text())
        apply_update(args.repo_root, spec, metadata, verified, args.issue_number, args.body_path)


if __name__ == "__main__":
    main()
