#!/usr/bin/env bash
# Hermetic unit & regression tests for qualify-dual-pass.sh (no microVMs booted).
set -euo pipefail

SCRIPT_DIR=$(CDPATH='' cd "$(dirname "$0")" && pwd -P)
SCRIPT="$SCRIPT_DIR/qualify-dual-pass.sh"

TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/test-qualify-dual-pass.XXXXXX")
cleanup() {
  rm -rf "$TMP_ROOT"
}
trap cleanup EXIT

PASS_COUNT=0
assert_ok() {
  PASS_COUNT=$((PASS_COUNT + 1))
}

# 1. Syntax check
bash -n "$SCRIPT"
assert_ok

# 2. --help and --dry-run
bash "$SCRIPT" --help >/dev/null
bash "$SCRIPT" --dry-run >/dev/null
bash "$SCRIPT" --pass darwin --dry-run >/dev/null
bash "$SCRIPT" --pass linux --dry-run >/dev/null
assert_ok

# 3. Invalid --pass exits 2
set +e
bash "$SCRIPT" --pass invalid --dry-run >/dev/null 2>&1
rc=$?
set -e
[ "$rc" -eq 2 ]
assert_ok

# 4. Regression (Finding 1): no non-fatal `[ ... ] && [ ... ]` assertions in harness
if grep -En '^\s*\[[^]]+\]\s*&&\s*\[' "$SCRIPT" >/dev/null 2>&1; then
  printf 'FAIL: found non-fatal compound [ ... ] && [ ... ] assertion in %s\n' "$SCRIPT" >&2
  exit 1
fi
# Prove fatal exit when E1=0 and E2..E5=2 with matching hashes under bash -e
set +e
bash -euo pipefail -c '
  E1=0 E2=2 E3=2 E4=2 E5=2
  MANIFEST_SHA_BEFORE=abc MANIFEST_SHA_AFTER=abc
  SETTINGS_SHA_BEFORE=def SETTINGS_SHA_AFTER=def
  {
    [ "$E1" -eq 2 ]
    [ "$E2" -eq 2 ]
    [ "$E3" -eq 2 ]
    [ "$E4" -eq 2 ]
    [ "$E5" -eq 2 ]
    [ "$MANIFEST_SHA_BEFORE" = "$MANIFEST_SHA_AFTER" ]
    [ "$SETTINGS_SHA_BEFORE" = "$SETTINGS_SHA_AFTER" ]
  } >/dev/null 2>&1
'
rc=$?
set -e
[ "$rc" -ne 0 ]
assert_ok

# 5. Regression (Finding 2): dirty working tree is rejected before building
DIRTY_REPO="$TMP_ROOT/dirty-repo"
mkdir -p "$DIRTY_REPO"
(
  cd "$DIRTY_REPO"
  git init -q
  git config user.name "Test"
  git config user.email "test@example.test"
  printf 'v1\n' > file.txt
  git add file.txt
  git commit -q -m "init"
  printf 'dirty\n' >> file.txt
)
set +e
dirty_out=$(CODEBOX_QUAL_REPO_ROOT="$DIRTY_REPO" bash "$SCRIPT" --pass darwin 2>&1)
rc=$?
set -e
[ "$rc" -eq 2 ]
printf '%s' "$dirty_out" | grep -Fq "uncommitted changes"
assert_ok

# 6. Regression (Finding 3): failed run prints redacted diagnostics before deleting WORK_ROOT
CLEAN_REPO="$TMP_ROOT/clean-repo"
mkdir -p "$CLEAN_REPO/apps/codebox/cmd/codebox"
(
  cd "$CLEAN_REPO"
  git init -q
  git config user.name "Test"
  git config user.email "test@example.test"
  printf 'module example.com/fake\n\ngo 1.26\n' > apps/codebox/go.mod
  cat > apps/codebox/cmd/codebox/main.go <<'GOEOF'
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "plugins" {
		fmt.Println(`{"runtimes":[{"id":"microsandbox"}]}`)
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "doctor" {
		// Force step 02 failure by succeeding on empty MSB_HOME and emitting temp path, canary, and DNS
		fmt.Printf("simulated failure home=%s canary=host-canary-not-a-secret\n", os.Getenv("HOME"))
		fmt.Println("  Host DNS: 198.51.100.42 (ok)")
		os.Exit(0)
	}
	fmt.Println("fake-codebox")
}
GOEOF
  git add -A
  git commit -q -m "init fake repo"
)
# Only run the Go fake-build failure check on Darwin/arm64 (where Pass A runs natively).
if [ "$(uname -s)" = "Darwin" ] && [ "$(uname -m)" = "arm64" ] && command -v go >/dev/null 2>&1; then
  set +e
  fail_out=$(CODEBOX_QUAL_REPO_ROOT="$CLEAN_REPO" bash "$SCRIPT" --pass darwin 2>&1)
  rc=$?
  set -e
  [ "$rc" -ne 0 ]
  printf '%s' "$fail_out" | grep -Fq "=== Redacted failure diagnostics (darwin-arm64: 02-doctor-readonly.txt) ==="
  printf '%s' "$fail_out" | grep -Fq "home=<QUAL_TMP>/a/h"
  printf '%s' "$fail_out" | grep -Fq "<REDACTED_CANARY>"
  printf '%s' "$fail_out" | grep -Fq "<REDACTED_HOST_DNS>"
  if printf '%s' "$fail_out" | grep -Fq "host-canary-not-a-secret"; then
    printf 'FAIL: raw canary leaked in failure diagnostics\n' >&2
    exit 1
  fi
  if printf '%s' "$fail_out" | grep -Fq "198.51.100.42"; then
    printf 'FAIL: raw DNS IP leaked in failure diagnostics\n' >&2
    exit 1
  fi
  assert_ok
fi

# 7. Regression (Round 2): guest opencode check must be fatal (no fallback masking failure)
if grep -Fq "OPENCODE_NOT_IN_PATH" "$SCRIPT"; then
  printf 'FAIL: guest opencode check still contains non-fatal fallback\n' >&2
  exit 1
fi
grep -Fq "command -v opencode && opencode --version && echo PTY1_OK" "$SCRIPT"
assert_ok

# 8. Regression (Round 3): setup doctor crash (exit 139 + empty JSON) must fail step 03
CRASH_REPO="$TMP_ROOT/crash-repo"
mkdir -p "$CRASH_REPO/apps/codebox/cmd/codebox"
(
  cd "$CRASH_REPO"
  git init -q
  git config user.name "Test"
  git config user.email "test@example.test"
  printf 'module example.com/fake\n\ngo 1.26\n' > apps/codebox/go.mod
  cat > apps/codebox/cmd/codebox/main.go <<'GOEOF'
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "plugins":
			fmt.Println(`{"runtimes":[{"id":"microsandbox"}]}`)
			os.Exit(0)
		case "doctor":
			fmt.Fprintln(os.Stderr, "runtime missing")
			os.Exit(1)
		case "setup":
			// Simulate crash (exit 139) with empty JSON output
			os.Exit(139)
		}
	}
	fmt.Println("fake-codebox")
}
GOEOF
  git add -A
  git commit -q -m "init crash repo"
)
if [ "$(uname -s)" = "Darwin" ] && [ "$(uname -m)" = "arm64" ] && command -v go >/dev/null 2>&1; then
  set +e
  crash_out=$(CODEBOX_QUAL_REPO_ROOT="$CRASH_REPO" bash "$SCRIPT" --pass darwin 2>&1)
  rc=$?
  set -e
  [ "$rc" -ne 0 ]
  printf '%s' "$crash_out" | grep -Fq "=== Redacted failure diagnostics (darwin-arm64: 03-setup-doctor.txt) ==="
  printf '%s' "$crash_out" | grep -Fq "unexpected setup doctor exit status: 139"
  assert_ok
fi

printf 'ok - %d checks passed for qualify-dual-pass.sh\n' "$PASS_COUNT"
