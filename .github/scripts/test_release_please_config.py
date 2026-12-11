import json
import re
import subprocess
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[2]
WORKFLOW_PATH = REPO_ROOT / ".github/workflows/release-please.yml"
SCOPE_SCRIPT = REPO_ROOT / ".github/scripts/platform-ci-scope.sh"
SEMVER_RE = re.compile(r"^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$")


def parse_release_please_job(workflow_text: str):
    """Extract job outputs and all steps from the release-please job."""
    lines = workflow_text.splitlines()
    in_job = False
    in_outputs = False
    in_steps = False
    outputs = {}
    steps = []
    current = None
    in_with = False

    for line in lines:
        if re.match(r"^  [a-zA-Z0-9_-]+:\s*$", line):
            if in_job:
                break
            if line.strip() == "release-please:":
                in_job = True
            continue
        if not in_job:
            continue

        if line == "    outputs:":
            in_outputs = True
            in_steps = False
            continue
        if line == "    steps:":
            in_outputs = False
            in_steps = True
            continue
        if re.match(r"^    [a-zA-Z0-9_-]+:", line):
            in_outputs = False
            in_steps = False
            continue

        if in_outputs:
            m = re.match(r"^      ([a-zA-Z0-9_]+):\s*(.+?)\s*$", line)
            if m:
                outputs[m.group(1)] = m.group(2)
            continue

        if not in_steps:
            continue

        step_start = re.match(r"^      - name:\s*(.+?)\s*$", line)
        if step_start:
            if current is not None:
                steps.append(current)
            current = {"name": step_start.group(1), "with": {}}
            in_with = False
            continue

        if current is None:
            continue

        if line == "        with:":
            in_with = True
            continue

        if in_with:
            kv = re.match(r"^          ([a-zA-Z0-9_-]+):\s*(.+?)\s*$", line)
            if kv:
                current["with"][kv.group(1)] = kv.group(2)
            elif not line.strip().startswith("#") and line.strip() != "":
                in_with = False

        if not in_with:
            kv = re.match(r"^        ([a-zA-Z0-9_-]+):\s*(.+?)\s*$", line)
            if kv:
                current[kv.group(1)] = kv.group(2)

    if current is not None:
        steps.append(current)

    return outputs, steps


def parse_workflow_permissions(workflow_text: str):
    """Extract top-level permissions and per-job permissions from a workflow file."""
    top_permissions = None
    job_permissions = {}
    in_top_perms = False
    in_jobs = False
    current_job = None
    in_job_perms = False

    for line in workflow_text.splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue

        if not line.startswith(" "):
            in_top_perms = False
            in_job_perms = False
            current_job = None
            if line == "permissions: {}":
                top_permissions = {}
                in_jobs = False
            elif line == "permissions:":
                top_permissions = {}
                in_top_perms = True
                in_jobs = False
            elif line == "jobs:":
                in_jobs = True
            else:
                in_jobs = False
            continue

        if in_top_perms:
            kv = re.match(r"^  ([a-zA-Z0-9_-]+):\s*(.+?)\s*$", line)
            if kv:
                top_permissions[kv.group(1)] = kv.group(2)
            continue

        if not in_jobs:
            continue

        job_match = re.match(r"^  ([a-zA-Z0-9_-]+):\s*$", line)
        if job_match:
            current_job = job_match.group(1)
            job_permissions[current_job] = None
            in_job_perms = False
            continue

        if current_job is None:
            continue

        if line == "    permissions: {}":
            job_permissions[current_job] = {}
            in_job_perms = False
            continue
        if line == "    permissions:":
            job_permissions[current_job] = {}
            in_job_perms = True
            continue
        if re.match(r"^    [a-zA-Z0-9_-]+:", line):
            in_job_perms = False
            continue

        if in_job_perms:
            kv = re.match(r"^      ([a-zA-Z0-9_-]+):\s*(.+?)\s*$", line)
            if kv:
                job_permissions[current_job][kv.group(1)] = kv.group(2)

    return top_permissions, job_permissions


def parse_job_environments(workflow_text: str):
    """Extract per-job environment names from a workflow file."""
    environments = {}
    in_jobs = False
    current_job = None
    in_env_block = False

    def clean_scalar(raw: str) -> str:
        raw = raw.strip()
        quoted = re.match(r"""^(['"])(.*?)\1(?:\s+#.*)?$""", raw)
        if quoted:
            return quoted.group(2)
        return re.sub(r"\s+#.*$", "", raw).strip()

    for line in workflow_text.splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue

        if not line.startswith(" "):
            in_jobs = line == "jobs:"
            current_job = None
            in_env_block = False
            continue

        if not in_jobs:
            continue

        job_match = re.match(r"^  ([a-zA-Z0-9_-]+):\s*$", line)
        if job_match:
            current_job = job_match.group(1)
            environments[current_job] = None
            in_env_block = False
            continue

        if current_job is None:
            continue

        if re.match(r"^    environment:\s*(#.*)?$", line):
            in_env_block = True
            continue
        env_inline = re.match(r"^    environment:\s*(.+?)\s*$", line)
        if env_inline:
            environments[current_job] = clean_scalar(env_inline.group(1))
            in_env_block = False
            continue
        if re.match(r"^    [a-zA-Z0-9_-]+:", line):
            in_env_block = False
            continue

        if in_env_block:
            name_match = re.match(r"^      name:\s*(.+?)\s*$", line)
            if name_match:
                environments[current_job] = clean_scalar(name_match.group(1))
                in_env_block = False

    return environments


def parse_release_please_steps(workflow_text: str):
    """Extract release-please-action steps and job outputs from the release-please job."""
    outputs, steps = parse_release_please_job(workflow_text)
    rp_steps = [
        s
        for s in steps
        if s.get("uses", "").startswith("googleapis/release-please-action@")
    ]
    return outputs, rp_steps


class ReleasePleaseConfigTest(unittest.TestCase):
    def test_no_legacy_root_files_remain(self):
        self.assertFalse((REPO_ROOT / "release-please-config.json").exists())
        self.assertFalse((REPO_ROOT / ".release-please-manifest.json").exists())

    def test_workflow_uses_empty_top_level_permissions_and_least_privilege_jobs(self):
        top_perms, job_perms = parse_workflow_permissions(
            WORKFLOW_PATH.read_text(encoding="utf-8")
        )
        self.assertEqual(top_perms, {}, "release-please.yml must declare top-level permissions: {}")
        self.assertEqual(
            job_perms,
            {
                "release-please": {
                    "contents": "write",
                    "issues": "write",
                    "pull-requests": "write",
                },
                "build-linux": {"contents": "read"},
                "build-desktop": {"contents": "read"},
                "publish": {"contents": "write", "actions": "read"},
                "publish-server-release": {"contents": "write"},
                "build-codebox-server-container": {"contents": "read"},
                "deploy-codebox-server": {"contents": "read"},
                "notify-codebox-server-deployment-failure": {"issues": "write"},
            },
        )

    def test_release_please_job_targets_main_environment(self):
        environments = parse_job_environments(WORKFLOW_PATH.read_text(encoding="utf-8"))
        self.assertEqual(
            environments.get("release-please"),
            "main",
            "release-please job must target the 'main' environment to receive RELEASE_PLEASE_APP_ID and RELEASE_PLEASE_APP_PRIVATE_KEY",
        )
        scoped_jobs = {job: env for job, env in environments.items() if env is not None}
        self.assertEqual(
            scoped_jobs,
            {"release-please": "main"},
            "only the release-please job should bind to the 'main' environment",
        )

    def test_workflow_mints_least_privilege_app_token_with_fallback(self):
        _, steps = parse_release_please_job(WORKFLOW_PATH.read_text(encoding="utf-8"))
        token_steps = [
            s
            for s in steps
            if s.get("uses", "").startswith("actions/create-github-app-token@")
        ]
        self.assertEqual(len(token_steps), 1, "expected one create-github-app-token step")
        token_step = token_steps[0]

        # Must pin create-github-app-token to a full 40-hex commit SHA.
        self.assertRegex(
            token_step["uses"],
            r"^actions/create-github-app-token@[0-9a-f]{40}(\s+#.*)?$",
        )
        self.assertEqual(token_step.get("id"), "app_token")
        self.assertEqual(
            token_step.get("if"),
            "github.event_name == 'push' && vars.RELEASE_PLEASE_APP_ID != ''",
        )
        self.assertEqual(
            token_step["with"],
            {
                "client-id": "${{ vars.RELEASE_PLEASE_APP_ID }}",
                "private-key": "${{ secrets.RELEASE_PLEASE_APP_PRIVATE_KEY }}",
                "permission-contents": "write",
                "permission-issues": "write",
                "permission-pull-requests": "write",
            },
        )

        # App token step must run before every release-please-action step,
        # and each release-please step must pass the token with github.token fallback.
        token_idx = steps.index(token_step)
        rp_steps = [
            s
            for s in steps
            if s.get("uses", "").startswith("googleapis/release-please-action@")
        ]
        self.assertEqual(len(rp_steps), 4)
        for step in rp_steps:
            self.assertGreater(steps.index(step), token_idx)
            self.assertEqual(
                step["with"].get("token"),
                "${{ steps.app_token.outputs.token || github.token }}",
            )

    def test_workflow_runs_separate_release_passes_before_pr_passes(self):
        outputs, rp_steps = parse_release_please_steps(
            WORKFLOW_PATH.read_text(encoding="utf-8")
        )
        self.assertEqual(len(rp_steps), 4, "expected 2 release steps + 2 PR steps")

        release_steps = rp_steps[:2]
        pr_steps = rp_steps[2:]

        for step in release_steps:
            self.assertEqual(step["with"].get("skip-github-pull-request"), "true")
            self.assertNotIn("skip-github-release", step["with"])

        for step in pr_steps:
            self.assertEqual(step["with"].get("skip-github-release"), "true")
            self.assertNotIn("skip-github-pull-request", step["with"])

        release_pairs = [
            (s["with"]["config-file"], s["with"]["manifest-file"])
            for s in release_steps
        ]
        pr_pairs = [
            (s["with"]["config-file"], s["with"]["manifest-file"]) for s in pr_steps
        ]
        self.assertEqual(release_pairs, pr_pairs)

        # Each component must own a distinct manifest and config file.
        self.assertEqual(len({c for c, _ in release_pairs}), 2)
        self.assertEqual(len({m for _, m in release_pairs}), 2)

        # Job outputs must read from the release-pass step IDs.
        # Root package "." emits unprefixed outputs; subdirectory packages prefix with "<path>--".
        self.assertIn("steps.release_codebox.outputs['release_created']", outputs["codebox_release_created"])
        self.assertIn("steps.release_codebox.outputs['tag_name']", outputs["codebox_tag_name"])
        self.assertIn("steps.release_codebox_server.outputs['apps/codebox-server--release_created']", outputs["codebox_server_release_created"])
        self.assertIn("steps.release_codebox_server.outputs['apps/codebox-server--tag_name']", outputs["codebox_server_tag_name"])

    def test_per_component_configs_and_manifests_are_isolated_and_valid(self):
        _, rp_steps = parse_release_please_steps(
            WORKFLOW_PATH.read_text(encoding="utf-8")
        )
        components = {}
        manifests_by_component = {}
        configs_by_component = {}

        for step in rp_steps[:2]:
            cfg_rel = step["with"]["config-file"]
            man_rel = step["with"]["manifest-file"]

            cfg_path = REPO_ROOT / cfg_rel
            man_path = REPO_ROOT / man_rel
            self.assertTrue(cfg_path.is_file(), f"missing {cfg_rel}")
            self.assertTrue(man_path.is_file(), f"missing {man_rel}")

            # Configs and manifests must live outside package trees so config
            # edits cannot trigger spurious component releases.
            self.assertFalse(cfg_rel.startswith("apps/"))
            self.assertFalse(man_rel.startswith("apps/"))

            cfg = json.loads(cfg_path.read_text(encoding="utf-8"))
            man = json.loads(man_path.read_text(encoding="utf-8"))

            # separate-pull-requests keeps component-scoped branch names so
            # separate invocations do not collide on release-please--branches--main.
            self.assertIs(cfg.get("separate-pull-requests"), True)
            # always-update ensures release branches are always rebuilt cleanly
            # onto current main (required under signed-commit enforcement).
            self.assertIs(cfg.get("always-update"), True)
            self.assertRegex(cfg.get("bootstrap-sha", ""), r"^[0-9a-f]{40}$")
            self.assertNotIn("release-as", cfg)
            self.assertFalse(cfg.get("bump-patch-for-minor-pre-major"))

            packages = cfg.get("packages", {})
            self.assertEqual(len(packages), 1, f"{cfg_rel} must own exactly 1 package")
            self.assertEqual(list(packages.keys()), list(man.keys()))

            pkg_path, pkg_cfg = next(iter(packages.items()))
            version = man[pkg_path]
            self.assertRegex(version, SEMVER_RE)
            self.assertEqual(pkg_cfg.get("versioning"), "default")
            self.assertIs(pkg_cfg.get("bump-minor-pre-major"), True)
            self.assertFalse(pkg_cfg.get("bump-patch-for-minor-pre-major"))
            self.assertEqual(pkg_cfg.get("initial-version"), "0.1.0")
            self.assertNotIn("release-as", pkg_cfg)
            self.assertIs(pkg_cfg.get("include-component-in-tag"), True)
            self.assertTrue((REPO_ROOT / pkg_path / pkg_cfg["changelog-path"]).is_file())
            component = pkg_cfg.get("component")
            self.assertTrue(component)
            self.assertNotIn(component, components)
            components[component] = pkg_path
            manifests_by_component[component] = man_rel
            configs_by_component[component] = pkg_cfg

        self.assertEqual(
            components,
            {
                "codebox": ".",
                "codebox-server": "apps/codebox-server",
            },
        )
        # Because codebox tracks root "." so plugins/ and packages/ commits
        # feed CLI releases, its exclude-paths must isolate codebox-server paths.
        codebox_excludes = set(configs_by_component["codebox"].get("exclude-paths", []))
        for required_exclude in (
            "apps/codebox-server",
            "deploy/codebox-server",
            "e2e/codebox-server",
            ".github/release-please",
        ):
            self.assertIn(required_exclude, codebox_excludes)

        # Verify platform-ci-scope.sh stays aligned with the split manifests.
        server_res = subprocess.run(
            ["bash", str(SCOPE_SCRIPT), "pull_request"],
            input=f"{manifests_by_component['codebox-server']}\napps/codebox-server/CHANGELOG.md\n",
            text=True,
            capture_output=True,
            check=True,
        )
        server_scope = dict(line.split("=", 1) for line in server_res.stdout.strip().splitlines())
        self.assertEqual(
            server_scope,
            {"run_check": "false", "run_platforms": "false", "run_artifacts": "false"},
        )

        cli_res = subprocess.run(
            ["bash", str(SCOPE_SCRIPT), "pull_request"],
            input=f"{manifests_by_component['codebox']}\n",
            text=True,
            capture_output=True,
            check=True,
        )
        cli_scope = dict(line.split("=", 1) for line in cli_res.stdout.strip().splitlines())
        self.assertEqual(
            cli_scope,
            {"run_check": "true", "run_platforms": "true", "run_artifacts": "true"},
        )


if __name__ == "__main__":
    unittest.main()
