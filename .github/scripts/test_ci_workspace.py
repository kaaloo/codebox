#!/usr/bin/env python3
"""Unit tests for .github/scripts/ci_workspace.py."""

from __future__ import annotations

import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).with_name("ci_workspace.py")
SPEC = importlib.util.spec_from_file_location("ci_workspace", SCRIPT)
assert SPEC is not None and SPEC.loader is not None
CI_WS = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(CI_WS)


def make_completed(args, *, returncode=0, stdout="", stderr=""):
    return subprocess.CompletedProcess(list(args), returncode, stdout=stdout, stderr=stderr)


class FakeRunner:
    def __init__(self, handler):
        self.handler = handler
        self.calls: list[tuple[list[str], Path, dict[str, str] | None]] = []

    def __call__(self, args, *, cwd, env=None, capture_output=False):
        cmd = list(args)
        env_copy = dict(env) if env is not None else None
        self.calls.append((cmd, cwd, env_copy))
        return self.handler(cmd, cwd, env_copy, capture_output)


class ParseAndDiscoveryTest(unittest.TestCase):
    def test_parse_prototools_and_go_toolchain(self):
        self.assertEqual("1.26.10", CI_WS.parse_prototools_go('go = "1.26.10"\n'))
        with self.assertRaises(CI_WS.WorkspaceError):
            CI_WS.parse_prototools_go('node = "22"\n')

        self.assertEqual("1.26.10", CI_WS.parse_go_toolchain("go 1.26.0\ntoolchain go1.26.10\n", "go.mod"))
        self.assertEqual("1.26.10", CI_WS.parse_go_toolchain("go 1.26.10\n", "go.mod"))
        with self.assertRaises(CI_WS.WorkspaceError):
            CI_WS.parse_go_toolchain("module example.com/foo\n", "go.mod")

    def test_normalize_rel_dir_handles_windows_and_posix(self):
        self.assertEqual("apps/codebox", CI_WS.normalize_rel_dir("./apps/codebox"))
        self.assertEqual("apps/codebox", CI_WS.normalize_rel_dir(".\\apps\\codebox\\"))
        self.assertEqual("plugins/runtime/microsandbox", CI_WS.normalize_rel_dir("././plugins/runtime/microsandbox/"))
        self.assertEqual(".", CI_WS.normalize_rel_dir("."))

    def test_discover_moon_projects_skips_ignored_dirs(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for rel in ("apps/codebox", "packages/secrets", "e2e/codebox-server", ".moon/cache", ".git/hooks", "apps/ui/node_modules/pkg"):
                d = root / rel
                d.mkdir(parents=True)
                (d / "moon.yml").write_text("id: x\n", encoding="utf-8")
            self.assertEqual(
                ["apps/codebox", "e2e/codebox-server", "packages/secrets"],
                CI_WS.discover_moon_projects_on_disk(root),
            )


class ValidateWorkspaceTest(unittest.TestCase):
    def make_repo(self, root: Path, *, go_ver: str = "1.26.10", mod_ver: str | None = None, include_moon: bool = True):
        (root / ".prototools").write_text(f'go = "{go_ver}"\n', encoding="utf-8")
        (root / "go.work").write_text(f"go 1.26.0\ntoolchain go{go_ver}\n", encoding="utf-8")
        for rel in ("apps/codebox", "packages/secrets"):
            d = root / rel
            d.mkdir(parents=True)
            v = mod_ver if mod_ver is not None else go_ver
            (d / "go.mod").write_text(f"module example.com/{rel}\n\ngo 1.26.0\ntoolchain go{v}\n", encoding="utf-8")
            if include_moon:
                (d / "moon.yml").write_text(f"id: {rel.replace('/', '-')}\n", encoding="utf-8")
        e2e = root / "e2e/codebox-server"
        e2e.mkdir(parents=True)
        (e2e / "moon.yml").write_text("id: codebox-server-e2e\n", encoding="utf-8")

    def test_validate_workspace_happy_path(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.make_repo(root)

            def handler(cmd, cwd, env, capture):
                if cmd == ["go", "work", "edit", "-json"]:
                    return make_completed(cmd, stdout=json.dumps({"Use": [{"DiskPath": "./apps/codebox"}, {"DiskPath": "./packages/secrets"}]}))
                if cmd == ["moon", "query", "projects"]:
                    return make_completed(
                        cmd,
                        stdout=json.dumps(
                            {"projects": [{"source": "apps/codebox"}, {"source": "packages/secrets"}, {"source": "e2e/codebox-server"}]}
                        ),
                    )
                return make_completed(cmd)

            runner = FakeRunner(handler)
            CI_WS.validate_workspace(root, run_cmd=runner)
            invoked = [call[0] for call in runner.calls]
            self.assertEqual(
                [
                    ["go", "work", "edit", "-json"],
                    ["proto", "status"],
                    ["moon", "sync", "config-schemas"],
                    ["moon", "query", "projects"],
                    ["moon", "query", "tasks"],
                ],
                invoked,
            )

    def test_validate_workspace_rejects_toolchain_mismatch(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.make_repo(root, go_ver="1.26.10", mod_ver="1.26.9")

            def handler(cmd, cwd, env, capture):
                if cmd == ["go", "work", "edit", "-json"]:
                    return make_completed(cmd, stdout=json.dumps({"Use": [{"DiskPath": "./apps/codebox"}]}))
                return make_completed(cmd)

            with self.assertRaisesRegex(CI_WS.WorkspaceError, "Go toolchain mismatch in apps/codebox/go.mod"):
                CI_WS.validate_workspace(root, run_cmd=FakeRunner(handler))

    def test_validate_workspace_rejects_missing_moon_manifest(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.make_repo(root, include_moon=False)

            def handler(cmd, cwd, env, capture):
                if cmd == ["go", "work", "edit", "-json"]:
                    return make_completed(cmd, stdout=json.dumps({"Use": [{"DiskPath": "./apps/codebox"}]}))
                return make_completed(cmd)

            with self.assertRaisesRegex(CI_WS.WorkspaceError, "missing moon.yml: apps/codebox/moon.yml"):
                CI_WS.validate_workspace(root, run_cmd=FakeRunner(handler))

    def test_validate_workspace_rejects_moon_project_mismatch(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.make_repo(root)

            def handler(cmd, cwd, env, capture):
                if cmd == ["go", "work", "edit", "-json"]:
                    return make_completed(cmd, stdout=json.dumps({"Use": [{"DiskPath": "./apps/codebox"}, {"DiskPath": "./packages/secrets"}]}))
                if cmd == ["moon", "query", "projects"]:
                    return make_completed(cmd, stdout=json.dumps({"projects": [{"source": "apps/codebox"}]}))
                return make_completed(cmd)

            with self.assertRaisesRegex(CI_WS.WorkspaceError, "Moon project mismatch"):
                CI_WS.validate_workspace(root, run_cmd=FakeRunner(handler))


class FmtVetAndTestRunnersTest(unittest.TestCase):
    def test_check_fmt_vet_tracks_existing_go_sums_only(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "apps/codebox").mkdir(parents=True)
            (root / "apps/codebox/go.sum").write_text("", encoding="utf-8")
            (root / "packages/secrets").mkdir(parents=True)

            def handler(cmd, cwd, env, capture):
                if cmd == ["go", "work", "edit", "-json"]:
                    return make_completed(cmd, stdout=json.dumps({"Use": [{"DiskPath": "./apps/codebox"}, {"DiskPath": "./packages/secrets"}]}))
                return make_completed(cmd)

            runner = FakeRunner(handler)
            CI_WS.check_fmt_vet(root, run_cmd=runner)
            self.assertEqual(
                [
                    ["moon", "run", ":fmt-check", ":vet"],
                    ["go", "work", "edit", "-json"],
                    ["git", "diff", "--exit-code", "--", ".protolock", "go.work", "apps/codebox/go.mod", "apps/codebox/go.sum", "packages/secrets/go.mod"],
                ],
                [call[0] for call in runner.calls],
            )

    def test_test_workspace_runs_standalone_then_workspace_modules(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def handler(cmd, cwd, env, capture):
                if cmd == ["go", "work", "edit", "-json"]:
                    return make_completed(
                        cmd,
                        stdout=json.dumps(
                            {
                                "Use": [
                                    {"DiskPath": "./apps/codebox"},
                                    {"DiskPath": "./apps/codebox-server"},
                                    {"DiskPath": "./packages/plugins"},
                                    {"DiskPath": "./packages/secrets"},
                                ]
                            }
                        ),
                    )
                return make_completed(cmd)

            runner = FakeRunner(handler)
            tested = CI_WS.test_workspace(
                root,
                race=True,
                exclude=["apps/codebox-server", "packages/secrets"],
                workspace_modules=["apps/codebox"],
                run_cmd=runner,
                base_env={"PATH": "/usr/bin"},
            )
            self.assertEqual(2, tested)
            test_calls = runner.calls[1:]
            self.assertEqual(["go", "-C", "packages/plugins", "test", "-race", "./..."], test_calls[0][0])
            self.assertEqual("off", test_calls[0][2]["GOWORK"])
            self.assertEqual(["go", "-C", "apps/codebox", "test", "-race", "./..."], test_calls[1][0])
            self.assertNotIn("GOWORK", test_calls[1][2])

    def test_test_workspace_rejects_unknown_workspace_module(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def handler(cmd, cwd, env, capture):
                return make_completed(cmd, stdout=json.dumps({"Use": [{"DiskPath": "./apps/codebox"}]}))

            with self.assertRaisesRegex(CI_WS.WorkspaceError, "not present in go.work"):
                CI_WS.test_workspace(root, workspace_modules=["apps/nonexistent"], run_cmd=FakeRunner(handler))

    def test_test_native_excludes_server_and_fails_when_empty(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def handler(cmd, cwd, env, capture):
                if cmd == ["go", "work", "edit", "-json"]:
                    return make_completed(
                        cmd,
                        stdout=json.dumps(
                            {
                                "Use": [
                                    {"DiskPath": ".\\apps\\codebox"},
                                    {"DiskPath": "./apps/codebox-server"},
                                    {"DiskPath": "./packages/secrets"},
                                ]
                            }
                        ),
                    )
                return make_completed(cmd)

            runner = FakeRunner(handler)
            tested = CI_WS.test_native(root, exclude=["apps/codebox-server"], run_cmd=runner)
            self.assertEqual(2, tested)
            self.assertEqual(
                [
                    ["go", "-C", "apps/codebox", "test", "./..."],
                    ["go", "-C", "packages/secrets", "test", "./..."],
                ],
                [call[0] for call in runner.calls[1:]],
            )

            with self.assertRaisesRegex(CI_WS.WorkspaceError, "no workspace modules were selected"):
                CI_WS.test_native(root, exclude=["apps/codebox", "apps/codebox-server", "packages/secrets"], run_cmd=FakeRunner(handler))

    def test_run_grouped_closes_group_on_failure(self):
        import contextlib
        import io

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def failing_handler(cmd, cwd, env, capture):
                return make_completed(cmd, returncode=1)

            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                with self.assertRaisesRegex(CI_WS.WorkspaceError, "exited with status 1"):
                    CI_WS.run_grouped("failing step", ["go", "test"], cwd=root, run_cmd=FakeRunner(failing_handler))
            self.assertEqual(["::group::failing step", "::endgroup::"], buf.getvalue().splitlines())

    def test_cli_main_returns_nonzero_with_diagnostic_on_error(self):
        import contextlib
        import io

        with tempfile.TemporaryDirectory() as tmp:
            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                code = CI_WS.main(["--repo-root", tmp, "validate-workspace"])
            self.assertEqual(1, code)
            self.assertIn("error:", err.getvalue())


class UpstreamUpdateTest(unittest.TestCase):
    def test_microsandbox_target_runs_cli_plugin_and_native_kit(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            runner = FakeRunner(lambda cmd, cwd, env, cap: make_completed(cmd))
            CI_WS.test_upstream_update(root, target="microsandbox", run_cmd=runner, base_env={"PATH": "/usr/bin"})
            self.assertEqual(
                [
                    ["go", "-C", "apps/codebox", "test", "./..."],
                    ["go", "-C", "plugins/runtime/microsandbox", "test", "./..."],
                    ["go", "-C", "apps/codebox/tests/integration/project-secrets/native", "test", "./..."],
                ],
                [call[0] for call in runner.calls],
            )
            self.assertNotIn("GOWORK", runner.calls[0][2])
            self.assertEqual("off", runner.calls[1][2]["GOWORK"])
            self.assertEqual("off", runner.calls[2][2]["GOWORK"])

    def test_opencode_target_runs_plugins_and_host_integration(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            runner = FakeRunner(lambda cmd, cwd, env, cap: make_completed(cmd))
            CI_WS.test_upstream_update(root, target="opencode", run_cmd=runner, base_env={"PATH": "/usr/bin"})
            self.assertEqual(
                [
                    ["go", "-C", "apps/codebox", "test", "./..."],
                    ["go", "-C", "plugins/agent/opencode", "test", "./..."],
                    [CI_WS.sys.executable, ".github/scripts/test_guest_images.py"],
                    ["apps/codebox/tests/integration/opencode/run.sh"],
                ],
                [call[0] for call in runner.calls],
            )
            self.assertEqual("off", runner.calls[1][2]["GOWORK"])
            self.assertNotIn("GOWORK", runner.calls[2][2])
            self.assertNotIn("GOWORK", runner.calls[3][2])

    def test_pi_target_runs_plugin_and_checks_npm_cli_version(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def handler(cmd, cwd, env, cap):
                if cmd[-1] == "--version":
                    return make_completed(cmd, stdout="1.7.0\n")
                return make_completed(cmd)

            runner = FakeRunner(handler)
            CI_WS.test_upstream_update(
                root,
                target="pi",
                candidate_version="1.7.0",
                npm_package="@earendil-works/pi-coding-agent",
                run_cmd=runner,
                base_env={"PATH": "/usr/bin"},
            )
            self.assertEqual(["go", "-C", "apps/codebox", "test", "./..."], runner.calls[0][0])
            self.assertEqual(["go", "-C", "plugins/agent/pi", "test", "./..."], runner.calls[1][0])
            self.assertEqual("off", runner.calls[1][2]["GOWORK"])
            self.assertEqual([CI_WS.sys.executable, ".github/scripts/test_guest_images.py"], runner.calls[2][0])
            self.assertEqual("npm", runner.calls[3][0][0])
            self.assertEqual("@earendil-works/pi-coding-agent@1.7.0", runner.calls[3][0][-1])
            self.assertEqual("--version", runner.calls[4][0][-1])
            self.assertEqual("--help", runner.calls[5][0][-1])

    def test_pi_target_rejects_version_mismatch_and_missing_args(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaisesRegex(CI_WS.WorkspaceError, "requires both"):
                CI_WS.test_upstream_update(root, target="pi", run_cmd=FakeRunner(lambda c, w, e, cap: make_completed(c)))

            def wrong_version(cmd, cwd, env, cap):
                if cmd[-1] == "--version":
                    return make_completed(cmd, stdout="1.6.9\n")
                return make_completed(cmd)

            with self.assertRaisesRegex(CI_WS.WorkspaceError, "pi --version mismatch"):
                CI_WS.test_upstream_update(
                    root,
                    target="pi",
                    candidate_version="1.7.0",
                    npm_package="@earendil-works/pi-coding-agent",
                    run_cmd=FakeRunner(wrong_version),
                )

    def test_unknown_target_fails_closed(self):
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaisesRegex(CI_WS.WorkspaceError, "unsupported upstream update target"):
                CI_WS.test_upstream_update(Path(tmp), target="unknown", run_cmd=FakeRunner(lambda c, w, e, cap: make_completed(c)))


class VerifyPureGoTest(unittest.TestCase):
    def test_verify_pure_go_happy_path_sets_cgo_zero_and_checks_binary(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def handler(cmd, cwd, env, cap):
                if len(cmd) >= 3 and cmd[1:] == ["plugins", "--json"]:
                    return make_completed(cmd, stdout=json.dumps({"runtimes": []}))
                if len(cmd) >= 2 and cmd[1] == "-print-msb-sdk-version":
                    return make_completed(cmd, returncode=1, stderr="non compilé")
                return make_completed(cmd)

            runner = FakeRunner(handler)
            CI_WS.verify_pure_go(root, run_cmd=runner, base_env={"PATH": "/usr/bin"})
            self.assertEqual(4, len(runner.calls))
            self.assertEqual("0", runner.calls[0][2]["CGO_ENABLED"])
            self.assertEqual("build", runner.calls[0][0][3])
            self.assertIn("no_microsandbox", runner.calls[0][0])
            self.assertEqual(["plugins", "--json"], runner.calls[1][0][1:])
            self.assertEqual(["-print-msb-sdk-version"], runner.calls[2][0][1:])
            self.assertEqual("0", runner.calls[3][2]["CGO_ENABLED"])
            self.assertEqual("test", runner.calls[3][0][3])
            self.assertIn(CI_WS.PURE_GO_TEST_PATTERN, runner.calls[3][0])

    def test_verify_pure_go_fails_if_microsandbox_registered(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def handler(cmd, cwd, env, cap):
                if len(cmd) >= 3 and cmd[1:] == ["plugins", "--json"]:
                    return make_completed(cmd, stdout=json.dumps({"runtimes": [{"id": "microsandbox"}]}))
                return make_completed(cmd)

            with self.assertRaisesRegex(CI_WS.WorkspaceError, "unexpectedly registered microsandbox"):
                CI_WS.verify_pure_go(root, run_cmd=FakeRunner(handler), base_env={"PATH": "/usr/bin"})

    def test_verify_pure_go_fails_if_print_msb_sdk_version_succeeds(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def handler(cmd, cwd, env, cap):
                if len(cmd) >= 3 and cmd[1:] == ["plugins", "--json"]:
                    return make_completed(cmd, stdout=json.dumps({"runtimes": []}))
                if len(cmd) >= 2 and cmd[1] == "-print-msb-sdk-version":
                    return make_completed(cmd, returncode=0, stdout="0.8.4\n")
                return make_completed(cmd)

            with self.assertRaisesRegex(CI_WS.WorkspaceError, "expected -print-msb-sdk-version to fail"):
                CI_WS.verify_pure_go(root, run_cmd=FakeRunner(handler), base_env={"PATH": "/usr/bin"})


if __name__ == "__main__":
    unittest.main()
