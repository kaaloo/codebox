#!/usr/bin/env python3
"""Workspace validation, formatting/vet checks, and multi-module test runner for CI."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys
import tempfile
from typing import Callable, Mapping, Sequence

PROTOTOOLS_GO_RE = re.compile(r'^go\s*=\s*"([^"\n]+)"\s*$', re.MULTILINE)
GO_TOOLCHAIN_RE = re.compile(r"^toolchain\s+go(\S+)\s*$", re.MULTILINE)
GO_DIRECTIVE_RE = re.compile(r"^go\s+(\S+)\s*$", re.MULTILINE)
SKIP_WALK_DIRS = frozenset({".git", ".moon", "node_modules"})


class WorkspaceError(RuntimeError):
    """A workspace invariant, discovery step, or subprocess check failed."""


CommandRunner = Callable[..., subprocess.CompletedProcess[str]]


def default_run(
    args: Sequence[str],
    *,
    cwd: Path,
    env: Mapping[str, str] | None = None,
    capture_output: bool = False,
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        list(args),
        cwd=cwd,
        env=dict(env) if env is not None else None,
        text=True,
        capture_output=capture_output,
        check=False,
    )


def normalize_rel_dir(raw: str) -> str:
    """Normalize a workspace-relative directory path to clean POSIX form."""
    normalized = raw.strip().replace("\\", "/")
    while normalized.startswith("./"):
        normalized = normalized[2:]
    normalized = normalized.rstrip("/")
    if not normalized or normalized == ".":
        return "."
    return PurePosixPath(normalized).as_posix()


def parse_prototools_go(text: str) -> str:
    match = PROTOTOOLS_GO_RE.search(text)
    if not match or not match.group(1).strip():
        raise WorkspaceError("could not find pinned Go version in .prototools")
    return match.group(1).strip()


def parse_go_toolchain(text: str, label: str) -> str:
    match = GO_TOOLCHAIN_RE.search(text)
    if match:
        return match.group(1).strip()
    match = GO_DIRECTIVE_RE.search(text)
    if match:
        return match.group(1).strip()
    raise WorkspaceError(f"{label}: missing both 'toolchain go...' and 'go ...' directives")


def run_checked(
    args: Sequence[str],
    *,
    cwd: Path,
    run_cmd: CommandRunner = default_run,
    env: Mapping[str, str] | None = None,
    capture_output: bool = False,
) -> subprocess.CompletedProcess[str]:
    try:
        result = run_cmd(args, cwd=cwd, env=env, capture_output=capture_output)
    except OSError as exc:
        raise WorkspaceError(f"failed to invoke {' '.join(args)}: {exc}") from exc
    if result.returncode != 0:
        details = ""
        if capture_output:
            combined = "\n".join(part for part in (result.stdout, result.stderr) if part and part.strip())
            if combined:
                details = f"\n{combined}"
        raise WorkspaceError(f"command exited with status {result.returncode}: {' '.join(args)}{details}")
    return result


def discover_go_work_dirs(repo_root: Path, *, run_cmd: CommandRunner = default_run) -> list[str]:
    result = run_checked(["go", "work", "edit", "-json"], cwd=repo_root, run_cmd=run_cmd, capture_output=True)
    try:
        payload = json.loads(result.stdout)
    except json.JSONDecodeError as exc:
        raise WorkspaceError(f"invalid JSON from 'go work edit -json': {exc}") from exc
    uses = payload.get("Use")
    if not isinstance(uses, list) or not uses:
        raise WorkspaceError("go.work declares no 'use' module directories")
    dirs: set[str] = set()
    for entry in uses:
        if not isinstance(entry, dict) or not isinstance(entry.get("DiskPath"), str):
            raise WorkspaceError(f"malformed go.work Use entry: {entry!r}")
        rel = normalize_rel_dir(entry["DiskPath"])
        if rel == ".":
            raise WorkspaceError("go.work entry resolved to repository root")
        dirs.add(rel)
    return sorted(dirs)


def discover_moon_projects_on_disk(repo_root: Path) -> list[str]:
    found: list[str] = []
    for current, dirnames, filenames in os.walk(repo_root):
        dirnames[:] = sorted(d for d in dirnames if d not in SKIP_WALK_DIRS)
        if "moon.yml" in filenames:
            rel = Path(current).relative_to(repo_root).as_posix()
            if rel != ".":
                found.append(rel)
    if not found:
        raise WorkspaceError("no moon.yml project manifests found on disk")
    return sorted(found)


def discover_moon_projects_from_cli(repo_root: Path, *, run_cmd: CommandRunner = default_run) -> list[str]:
    result = run_checked(["moon", "query", "projects"], cwd=repo_root, run_cmd=run_cmd, capture_output=True)
    try:
        payload = json.loads(result.stdout)
    except json.JSONDecodeError as exc:
        raise WorkspaceError(f"invalid JSON from 'moon query projects': {exc}") from exc
    projects = payload.get("projects")
    if not isinstance(projects, list) or not projects:
        raise WorkspaceError("'moon query projects' returned no projects")
    sources: list[str] = []
    for project in projects:
        if not isinstance(project, dict) or not isinstance(project.get("source"), str):
            raise WorkspaceError(f"malformed Moon project entry: {project!r}")
        sources.append(normalize_rel_dir(project["source"]))
    return sorted(sources)


def read_text_checked(path: Path, label: str) -> str:
    try:
        return path.read_text(encoding="utf-8")
    except OSError as exc:
        raise WorkspaceError(f"failed to read {label}: {exc}") from exc


def validate_workspace(repo_root: Path, *, run_cmd: CommandRunner = default_run) -> None:
    prototools_path = repo_root / ".prototools"
    go_work_path = repo_root / "go.work"
    proto_go = parse_prototools_go(read_text_checked(prototools_path, ".prototools"))
    work_go = parse_go_toolchain(read_text_checked(go_work_path, "go.work"), "go.work")
    if proto_go != work_go:
        raise WorkspaceError(f"Go toolchain mismatch: .prototools pins {proto_go}, go.work has {work_go}")

    work_dirs = discover_go_work_dirs(repo_root, run_cmd=run_cmd)
    for rel_dir in work_dirs:
        mod_path = repo_root / rel_dir / "go.mod"
        if not mod_path.is_file():
            raise WorkspaceError(f"workspace module missing go.mod: {rel_dir}/go.mod")
        mod_go = parse_go_toolchain(read_text_checked(mod_path, f"{rel_dir}/go.mod"), f"{rel_dir}/go.mod")
        if mod_go != proto_go:
            raise WorkspaceError(f"Go toolchain mismatch in {rel_dir}/go.mod: got {mod_go}, expected {proto_go}")
        moon_path = repo_root / rel_dir / "moon.yml"
        if not moon_path.is_file():
            raise WorkspaceError(f"workspace module missing moon.yml: {rel_dir}/moon.yml")

    run_checked(["proto", "status"], cwd=repo_root, run_cmd=run_cmd)
    run_checked(["moon", "sync", "config-schemas"], cwd=repo_root, run_cmd=run_cmd)

    expected_projects = discover_moon_projects_on_disk(repo_root)
    actual_projects = discover_moon_projects_from_cli(repo_root, run_cmd=run_cmd)
    if expected_projects != actual_projects:
        missing = sorted(set(expected_projects) - set(actual_projects))
        extra = sorted(set(actual_projects) - set(expected_projects))
        raise WorkspaceError(
            "Moon project mismatch between on-disk moon.yml files and 'moon query projects': "
            f"missing={missing}, unexpected={extra}"
        )

    run_checked(["moon", "query", "tasks"], cwd=repo_root, run_cmd=run_cmd, capture_output=True)


def tracked_manifest_files(repo_root: Path, work_dirs: Sequence[str]) -> list[str]:
    tracked = [".protolock", "go.work"]
    for rel_dir in work_dirs:
        tracked.append(f"{rel_dir}/go.mod")
        if (repo_root / rel_dir / "go.sum").is_file():
            tracked.append(f"{rel_dir}/go.sum")
    return tracked


def check_fmt_vet(repo_root: Path, *, run_cmd: CommandRunner = default_run) -> None:
    run_checked(["moon", "run", ":fmt-check", ":vet"], cwd=repo_root, run_cmd=run_cmd)
    work_dirs = discover_go_work_dirs(repo_root, run_cmd=run_cmd)
    tracked = tracked_manifest_files(repo_root, work_dirs)
    run_checked(["git", "diff", "--exit-code", "--", *tracked], cwd=repo_root, run_cmd=run_cmd)


def run_grouped(
    label: str,
    args: Sequence[str],
    *,
    cwd: Path,
    run_cmd: CommandRunner = default_run,
    env: Mapping[str, str] | None = None,
) -> None:
    print(f"::group::{label}", flush=True)
    try:
        run_checked(args, cwd=cwd, run_cmd=run_cmd, env=env)
    finally:
        print("::endgroup::", flush=True)


def test_workspace(
    repo_root: Path,
    *,
    race: bool = False,
    exclude: Sequence[str] = (),
    workspace_modules: Sequence[str] = (),
    run_cmd: CommandRunner = default_run,
    base_env: Mapping[str, str] | None = None,
) -> int:
    work_dirs = discover_go_work_dirs(repo_root, run_cmd=run_cmd)
    excluded_set = {normalize_rel_dir(item) for item in exclude}
    workspace_order = [normalize_rel_dir(item) for item in workspace_modules]
    workspace_set = set(workspace_order)

    unknown_workspace = sorted(workspace_set - set(work_dirs))
    if unknown_workspace:
        raise WorkspaceError(f"--workspace-module not present in go.work: {', '.join(unknown_workspace)}")

    env_root = dict(os.environ if base_env is None else base_env)
    standalone_env = dict(env_root)
    standalone_env["GOWORK"] = "off"

    test_flags = ["-race", "./..."] if race else ["./..."]
    tested = 0

    for rel_dir in work_dirs:
        if rel_dir in excluded_set or rel_dir in workspace_set:
            continue
        cmd = ["go", "-C", rel_dir, "test", *test_flags]
        run_grouped(f"GOWORK=off {' '.join(cmd)}", cmd, cwd=repo_root, run_cmd=run_cmd, env=standalone_env)
        tested += 1

    for rel_dir in workspace_order:
        if rel_dir in excluded_set:
            continue
        cmd = ["go", "-C", rel_dir, "test", *test_flags]
        run_grouped(" ".join(cmd), cmd, cwd=repo_root, run_cmd=run_cmd, env=env_root)
        tested += 1

    if tested == 0:
        raise WorkspaceError("no workspace modules were selected to test")
    return tested


def test_native(
    repo_root: Path,
    *,
    exclude: Sequence[str] = (),
    run_cmd: CommandRunner = default_run,
) -> int:
    work_dirs = discover_go_work_dirs(repo_root, run_cmd=run_cmd)
    excluded_set = {normalize_rel_dir(item) for item in exclude}
    tested = 0
    for rel_dir in work_dirs:
        if rel_dir in excluded_set:
            continue
        cmd = ["go", "-C", rel_dir, "test", "./..."]
        run_grouped(" ".join(cmd), cmd, cwd=repo_root, run_cmd=run_cmd)
        tested += 1
    if tested == 0:
        raise WorkspaceError("no workspace modules were selected for native testing")
    return tested


def test_upstream_update(
    repo_root: Path,
    *,
    target: str,
    candidate_version: str = "",
    npm_package: str = "",
    run_cmd: CommandRunner = default_run,
    base_env: Mapping[str, str] | None = None,
) -> None:
    if target not in {"microsandbox", "opencode", "pi"}:
        raise WorkspaceError(f"unsupported upstream update target: {target!r}")

    env_root = dict(os.environ if base_env is None else base_env)
    standalone_env = dict(env_root)
    standalone_env["GOWORK"] = "off"

    run_checked(["go", "-C", "apps/codebox", "test", "./..."], cwd=repo_root, run_cmd=run_cmd, env=env_root)

    if target == "microsandbox":
        for rel_dir in ("plugins/runtime/microsandbox", "apps/codebox/tests/integration/project-secrets/native"):
            run_checked(["go", "-C", rel_dir, "test", "./..."], cwd=repo_root, run_cmd=run_cmd, env=standalone_env)
    elif target == "opencode":
        run_checked(["go", "-C", "plugins/agent/opencode", "test", "./..."], cwd=repo_root, run_cmd=run_cmd, env=standalone_env)
        run_checked([sys.executable, ".github/scripts/test_guest_images.py"], cwd=repo_root, run_cmd=run_cmd, env=env_root)
        run_checked(["apps/codebox/tests/integration/opencode/run.sh"], cwd=repo_root, run_cmd=run_cmd, env=env_root)
    elif target == "pi":
        if not npm_package or not candidate_version:
            raise WorkspaceError("pi target requires both --npm-package and --candidate-version")
        run_checked(["go", "-C", "plugins/agent/pi", "test", "./..."], cwd=repo_root, run_cmd=run_cmd, env=standalone_env)
        run_checked([sys.executable, ".github/scripts/test_guest_images.py"], cwd=repo_root, run_cmd=run_cmd, env=env_root)
        with tempfile.TemporaryDirectory(prefix="codebox-pi-smoke-") as smoke_dir:
            run_checked(
                ["npm", "install", "--prefix", smoke_dir, "--no-audit", "--no-fund", f"{npm_package}@{candidate_version}"],
                cwd=repo_root,
                run_cmd=run_cmd,
                env=env_root,
            )
            pi_bin = str(Path(smoke_dir) / "node_modules" / ".bin" / "pi")
            ver_res = run_checked([pi_bin, "--version"], cwd=repo_root, run_cmd=run_cmd, env=env_root, capture_output=True)
            actual = (ver_res.stdout + ver_res.stderr).strip()
            if actual != candidate_version:
                raise WorkspaceError(f"pi --version mismatch: got {actual!r}, expected {candidate_version!r}")
            run_checked([pi_bin, "--help"], cwd=repo_root, run_cmd=run_cmd, env=env_root, capture_output=True)


PURE_GO_TEST_PATTERN = (
    "^(TestMSBRuntimeHooks.*|TestInternalCodeboxRetiresLegacyEnginesAndSDKImports|"
    "TestMicrosandboxSDKConfinedToRuntimePlugin|TestMonorepoPluginBoundaries)$"
)


def verify_pure_go(
    repo_root: Path,
    *,
    run_cmd: CommandRunner = default_run,
    base_env: Mapping[str, str] | None = None,
) -> None:
    pure_env = dict(os.environ if base_env is None else base_env)
    pure_env["CGO_ENABLED"] = "0"

    with tempfile.TemporaryDirectory(prefix="codebox-purego-") as tmp_dir:
        bin_name = "codebox-purego.exe" if os.name == "nt" else "codebox-purego"
        bin_path = str(Path(tmp_dir) / bin_name)
        run_checked(
            ["go", "-C", "apps/codebox", "build", "-tags", "no_microsandbox", "-o", bin_path, "./cmd/codebox"],
            cwd=repo_root,
            run_cmd=run_cmd,
            env=pure_env,
        )
        plugins_res = run_checked([bin_path, "plugins", "--json"], cwd=repo_root, run_cmd=run_cmd, env=pure_env, capture_output=True)
        try:
            payload = json.loads(plugins_res.stdout)
        except json.JSONDecodeError as exc:
            raise WorkspaceError(f"invalid JSON from 'codebox plugins --json': {exc}") from exc
        runtimes = payload.get("runtimes")
        if not isinstance(runtimes, list):
            raise WorkspaceError("'codebox plugins --json' did not return a 'runtimes' list")
        runtime_ids = [entry.get("id") for entry in runtimes if isinstance(entry, dict)]
        if "microsandbox" in runtime_ids:
            raise WorkspaceError(f"pure-Go build unexpectedly registered microsandbox runtime: {runtime_ids}")

        sdk_res = run_cmd([bin_path, "-print-msb-sdk-version"], cwd=repo_root, env=pure_env, capture_output=True)
        if sdk_res.returncode == 0:
            raise WorkspaceError("expected -print-msb-sdk-version to fail when built with -tags no_microsandbox")

    run_checked(
        ["go", "-C", "apps/codebox", "test", "-tags", "no_microsandbox", "./internal/codebox", "-run", PURE_GO_TEST_PATTERN],
        cwd=repo_root,
        run_cmd=run_cmd,
        env=pure_env,
    )


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--repo-root",
        type=Path,
        default=Path(__file__).resolve().parents[2],
        help="Repository root directory (defaults to the checkout containing this script).",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    sub.add_parser("validate-workspace", help="Verify Go/proto toolchain pins and Moon project/task graph.")
    sub.add_parser("check-fmt-vet", help="Run Moon :fmt-check :vet and assert tracked Go/proto manifests stay clean.")

    ws_test = sub.add_parser("test-workspace", help="Run workspace module tests (standalone GOWORK=off + workspace modules).")
    ws_test.add_argument("--race", action="store_true", help="Enable the Go race detector.")
    ws_test.add_argument("--exclude", action="append", default=[], help="Workspace-relative module directory to skip.")
    ws_test.add_argument(
        "--workspace-module",
        action="append",
        default=[],
        help="Workspace-relative module directory to test in workspace mode (after standalone modules).",
    )

    native_test = sub.add_parser("test-native", help="Run native platform tests across non-excluded go.work modules.")
    native_test.add_argument("--exclude", action="append", default=[], help="Workspace-relative module directory to skip.")

    upstream = sub.add_parser("test-upstream-update", help="Run hosted verification for a prepared upstream update.")
    upstream.add_argument("--target", required=True, help="Update target: microsandbox, opencode, or pi.")
    upstream.add_argument("--candidate-version", default="", help="Candidate version (required for pi).")
    upstream.add_argument("--npm-package", default="", help="npm package name (required for pi).")

    sub.add_parser("verify-pure-go", help="Verify CGO_ENABLED=0 -tags no_microsandbox build, CLI behavior, and guard tests.")
    return parser


def main(argv: Sequence[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    repo_root = args.repo_root.resolve()
    try:
        if args.command == "validate-workspace":
            validate_workspace(repo_root)
        elif args.command == "check-fmt-vet":
            check_fmt_vet(repo_root)
        elif args.command == "test-workspace":
            test_workspace(
                repo_root,
                race=args.race,
                exclude=args.exclude,
                workspace_modules=args.workspace_module,
            )
        elif args.command == "test-native":
            test_native(repo_root, exclude=args.exclude)
        elif args.command == "test-upstream-update":
            test_upstream_update(
                repo_root,
                target=args.target,
                candidate_version=args.candidate_version,
                npm_package=args.npm_package,
            )
        elif args.command == "verify-pure-go":
            verify_pure_go(repo_root)
        else:
            raise WorkspaceError(f"unknown subcommand: {args.command}")
    except WorkspaceError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
