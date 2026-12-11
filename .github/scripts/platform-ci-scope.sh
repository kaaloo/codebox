#!/usr/bin/env bash
# Classify pull_request diffs into three fail-closed CI scope booleans:
#   - run_check:     Moon/Go fmt, vet, race tests, POSIX installer, server e2e smoke
#   - run_platforms: CLI host integration, fixture contracts, and 5 native CGO builds
#   - run_artifacts: release artifact upload/download handoff verification
#
# Non-PR events (e.g. push to main), empty diffs, edits to ci.yml,
# release-please.yml, or this classifier, and any unrecognized path run the
# complete CI graph.
set -euo pipefail

emit() {
  printf 'run_check=%s\nrun_platforms=%s\nrun_artifacts=%s\n' "$1" "$2" "$3"
}

event_name="${1:-}"
if [[ "$event_name" != "pull_request" ]]; then
  emit true true true
  exit 0
fi

run_check=false
run_platforms=false
run_artifacts=false
saw_file=false

while IFS= read -r file || [[ -n "$file" ]]; do
  if [[ -z "$file" ]]; then
    continue
  fi
  saw_file=true
  case "$file" in
    .github/workflows/ci.yml | \
    .github/workflows/release-please.yml | \
    .github/scripts/ci_workspace.py | \
    .github/scripts/test_ci_workspace.py | \
    .github/scripts/platform-ci-scope.sh | \
    .github/scripts/test-platform-ci-scope.sh)
      run_check=true
      run_platforms=true
      run_artifacts=true
      ;;
    .github/scripts/wait-for-artifacts.sh | \
    .github/scripts/test_wait_for_artifacts.py)
      run_artifacts=true
      ;;
    .github/workflows/*.yml | \
    .github/workflows/*.yaml | \
    .github/actionlint.yaml | \
    .github/dependabot.yml | \
    docs/* | \
    README.md | CONTRIBUTING.md | AGENTS.md | CLAUDE.md | LICENSE | \
    apps/codebox-server/README.md | deploy/codebox-server/README.md | \
    .github/release-please/codebox-server.manifest.json | \
    apps/codebox-server/CHANGELOG.md | \
    .github/scripts/agent_versions_watch.py | .github/scripts/test_agent_versions_watch.py | \
    .github/scripts/deploy-codebox-server.sh | .github/scripts/test_deploy_codebox_server.py | .github/scripts/verify-codebox-server-image.sh | \
    .github/scripts/msb-hardware-watchdog.sh | .github/scripts/test-msb-hardware-watchdog.sh | \
    .github/scripts/msb_runtime_update.py | .github/scripts/test_msb_runtime_update.py | \
    .github/scripts/msb_runtime_watch_issue.sh | .github/scripts/test-msb-runtime-watch-issue.sh | \
    .github/scripts/publish-server-release.sh | .github/scripts/test_publish_server_release.py)
      # Validated by platform-scope (actionlint + .github/scripts unit suites),
      # Gitleaks, and OSV-Scanner.
      ;;
    apps/codebox-server/* | deploy/codebox-server/* | e2e/*)
      run_check=true
      ;;
    *)
      run_check=true
      run_platforms=true
      run_artifacts=true
      ;;
  esac
done

if [[ "$saw_file" != true ]]; then
  emit true true true
  exit 0
fi

emit "$run_check" "$run_platforms" "$run_artifacts"
