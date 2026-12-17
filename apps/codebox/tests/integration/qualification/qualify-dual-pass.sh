#!/usr/bin/env bash
# Dual-pass native Microsandbox qualification runner for Apple Silicon hosts:
#   - Pass A (darwin-arm64): native macOS Hypervisor.framework
#   - Pass B (linux-arm64):  nested-virt Linux aarch64 sandbox via `msb --nested-virt=true`
#                            with verified /dev/kvm read/write access
#
# Everything executes in short canonical temp directories (/private/tmp/cbq.XXX on macOS)
# with isolated HOME, XDG_*, MSB_HOME, sealed host Keychain, synthetic markers only,
# automatic redaction audit, and guaranteed cleanup of inner/outer sandboxes.
set -euo pipefail

SCRIPT_DIR=$(CDPATH='' cd "$(dirname "$0")" && pwd -P)
REPO_ROOT="${CODEBOX_QUAL_REPO_ROOT:-$(CDPATH='' cd "$SCRIPT_DIR/../../../../.." && pwd -P)}"
QUAL_DIR="$REPO_ROOT/apps/codebox/tests/integration/qualification"

PASS_MODE="both"
SAVE_EVIDENCE=0
DRY_RUN=0
OUTER_IMAGE="golang:1.26-bookworm"
OUTER_CPUS=4
OUTER_MEM="8G"
OUTER_DISK="16G"

usage() {
  cat <<'EOF'
Usage: bash apps/codebox/tests/integration/qualification/qualify-dual-pass.sh [options]

Runs the dual-pass Microsandbox qualification protocol from docs/qualification-beta.md:
  Pass A  darwin-arm64  Native macOS Hypervisor.framework
  Pass B  linux-arm64   Nested-virt Linux aarch64 via `msb create --nested-virt=true` (/dev/kvm)

Options:
  --pass MODE       Which pass to run: darwin, linux, or both (default: both)
  --save-evidence   Write redacted evidence into <os-arch>/<YYYY-MM-DD>-<short-sha>/
  --image IMAGE     OCI image for the Pass B outer Linux sandbox (default: golang:1.26-bookworm)
  --dry-run         Validate host prerequisites, flags, paths, and redaction without booting VMs
  --help, -h        Show this help and exit
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --pass)
      [ "$#" -ge 2 ] || { printf 'error: --pass requires an argument (darwin|linux|both)\n' >&2; exit 2; }
      PASS_MODE=$2
      shift 2
      ;;
    --save-evidence)
      SAVE_EVIDENCE=1
      shift
      ;;
    --image)
      [ "$#" -ge 2 ] || { printf 'error: --image requires an OCI image name\n' >&2; exit 2; }
      OUTER_IMAGE=$2
      shift 2
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    --help|-h)
      usage
      exit 0
      ;;
    *)
      printf 'error: unknown option: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

case "$PASS_MODE" in
  darwin|linux|both) ;;
  *)
    printf 'error: invalid --pass value %q (expected darwin, linux, or both)\n' "$PASS_MODE" >&2
    exit 2
    ;;
esac

HOST_OS=$(uname -s)
HOST_ARCH=$(uname -m)
HOST_NAME=$(hostname 2>/dev/null || true)
ORIGINAL_HOME="${HOME:-}"
ORIGINAL_USER="${USER:-$(id -un 2>/dev/null || echo unknown)}"
DATE_TAG=$(date -u +%Y-%m-%d)
FULL_SHA=$(git -C "$REPO_ROOT" rev-parse HEAD)
SHORT_SHA=$(git -C "$REPO_ROOT" rev-parse --short HEAD)

SYNTHETIC_KEY="synthetic-qual-openai-compat-key-not-a-secret"
CANARY_VAL="host-canary-not-a-secret"

# Short canonical temp root: avoids macOS /tmp -> /private/tmp symlink (os error 20 in msb 0.8.4)
# and stays well below macOS's 104-byte Unix domain socket path limit.
TMP_BASE="/tmp"
if [ "$HOST_OS" = "Darwin" ] && [ -d "/private/tmp" ]; then
  TMP_BASE="/private/tmp"
fi
WORK_ROOT=$(mktemp -d "$TMP_BASE/cbq.XXX")
WORK_ROOT=$(CDPATH='' cd "$WORK_ROOT" && pwd -P)

OUTER_MSB_HOME="$WORK_ROOT/m"
OUTER_SANDBOX_NAME="qual-linux-arm64-$$"
DARWIN_PROJ1=""
DARWIN_TEAM=""
DARWIN_BIN=""
DARWIN_HOME=""
DARWIN_MSB_LIVE=""
DARWIN_SEALED_BIN=""
PASS_A_DONE=0
PASS_B_DONE=0

redact_stream() {
  local extra_tmp="${1:-}"
  awk \
    -v work_root="$WORK_ROOT" \
    -v extra_tmp="$extra_tmp" \
    -v orig_home="$ORIGINAL_HOME" \
    -v orig_user="$ORIGINAL_USER" \
    -v host_name="$HOST_NAME" \
    -v syn_key="$SYNTHETIC_KEY" \
    -v syn_canary="$CANARY_VAL" \
    '
    function replace_all(str, needle, repl,    idx, out) {
      if (needle == "") return str
      out = ""
      while ((idx = index(str, needle)) > 0) {
        out = out substr(str, 1, idx - 1) repl
        str = substr(str, idx + length(needle))
      }
      return out str
    }
    {
      line = $0
      gsub(/\r/, "", line)
      line = replace_all(line, work_root, "<QUAL_TMP>")
      if (extra_tmp != "") line = replace_all(line, extra_tmp, "<QUAL_TMP>")
      if (orig_home != "" && orig_home != "/") line = replace_all(line, orig_home, "<HOST_HOME>")
      if (host_name != "") line = replace_all(line, host_name, "<HOST_NAME>")
      line = replace_all(line, syn_key, "<REDACTED_SYNTHETIC_KEY>")
      line = replace_all(line, syn_canary, "<REDACTED_CANARY>")
      if (orig_user != "" && orig_user != "root" && orig_user != "unknown") {
        line = replace_all(line, "/" orig_user "/", "/<USER>/")
      }
      # Redact Host DNS line and JSON Host DNS value to avoid leaking local ISP/VPN DNS IPs.
      if (line ~ /^  Host DNS: /) {
        sub(/^  Host DNS: .*\(ok\)$/, "  Host DNS: <REDACTED_HOST_DNS> (ok)", line)
      }
      gsub(/"name":"Host DNS","value":"[^"]*"/, "\"name\":\"Host DNS\",\"value\":\"<REDACTED_HOST_DNS>\"", line)
      print line
    }
    '
}

audit_redacted_dir() {
  local dir="$1"
  local needles=("$SYNTHETIC_KEY" "$CANARY_VAL")
  if [ -n "$ORIGINAL_HOME" ] && [ "$ORIGINAL_HOME" != "/" ]; then
    needles+=("$ORIGINAL_HOME")
  fi
  if [ -n "$HOST_NAME" ]; then
    needles+=("$HOST_NAME")
  fi
  if [ -n "$ORIGINAL_USER" ] && [ "$ORIGINAL_USER" != "root" ] && [ "$ORIGINAL_USER" != "unknown" ]; then
    needles+=("/$ORIGINAL_USER/")
  fi
  local needle
  for needle in "${needles[@]}"; do
    if grep -rnF -- "$needle" "$dir" >/dev/null 2>&1; then
      printf 'error: redaction audit failed in %s (matched %s)\n' "$dir" "$needle" >&2
      grep -rnF -- "$needle" "$dir" >&2 || true
      return 1
    fi
  done
}

emit_failure_diagnostics() {
  local spec plat raw_dir extra_tmp fail_dir f latest done_flag
  for spec in "darwin-arm64:$WORK_ROOT/ev-a::$PASS_A_DONE" "linux-arm64:$WORK_ROOT/ev-b:/tmp/q:$PASS_B_DONE"; do
    IFS=':' read -r plat raw_dir extra_tmp done_flag <<< "$spec"
    [ "$done_flag" -eq 0 ] || continue
    [ -d "$raw_dir" ] || continue
    latest=""
    for f in "$raw_dir"/*.txt; do
      [ -s "$f" ] || continue
      latest="$f"
    done
    [ -n "$latest" ] || continue
    fail_dir="$WORK_ROOT/fail-redacted/$plat"
    mkdir -p "$fail_dir"
    redact_stream "$extra_tmp" < "$latest" > "$fail_dir/$(basename "$latest")" || continue
    if audit_redacted_dir "$fail_dir" >/dev/null 2>&1; then
      printf '\n=== Redacted failure diagnostics (%s: %s) ===\n' "$plat" "$(basename "$latest")" >&2
      tail -n 60 "$fail_dir/$(basename "$latest")" >&2
      printf '=== End redacted failure diagnostics ===\n' >&2
    else
      printf '\nwarning: withheld failure diagnostics for %s (%s) because redaction audit failed\n' \
        "$plat" "$(basename "$latest")" >&2
    fi
  done
}

cleanup() {
  rc=$?
  set +e
  if [ "$rc" -ne 0 ] && [ -d "$WORK_ROOT" ]; then
    emit_failure_diagnostics
  fi
  if [ -n "$DARWIN_BIN" ] && [ -x "$DARWIN_BIN" ] && [ -n "$DARWIN_MSB_LIVE" ]; then
    for proj in "$DARWIN_PROJ1" "$DARWIN_TEAM"; do
      if [ -n "$proj" ] && [ -d "$proj" ]; then
        (
          cd "$proj"
          env -i HOME="$DARWIN_HOME" USER="codebox-qual" LOGNAME="codebox-qual" \
            PATH="$DARWIN_SEALED_BIN:/usr/local/bin:/usr/bin:/bin" \
            XDG_CONFIG_HOME="$DARWIN_HOME/.config" XDG_DATA_HOME="$DARWIN_HOME/.local/share" \
            XDG_STATE_HOME="$DARWIN_HOME/.local/state" XDG_CACHE_HOME="$DARWIN_HOME/.cache" \
            MSB_HOME="$DARWIN_MSB_LIVE" MSB_BACKEND="local" \
            "$DARWIN_BIN" clean --runtime microsandbox >/dev/null 2>&1 || true
        )
      fi
    done
  fi
  if [ -d "$OUTER_MSB_HOME" ] && command -v msb >/dev/null 2>&1; then
    MSB_HOME="$OUTER_MSB_HOME" msb stop "$OUTER_SANDBOX_NAME" >/dev/null 2>&1 || true
    MSB_HOME="$OUTER_MSB_HOME" msb rm "$OUTER_SANDBOX_NAME" >/dev/null 2>&1 \
      || MSB_HOME="$OUTER_MSB_HOME" msb remove "$OUTER_SANDBOX_NAME" >/dev/null 2>&1 || true
  fi
  if [ -d "$WORK_ROOT" ]; then
    chmod -R u+w "$WORK_ROOT" 2>/dev/null || true
    rm -rf "$WORK_ROOT"
  fi
  exit "$rc"
}
trap cleanup EXIT

if [ "$DRY_RUN" -eq 1 ]; then
  printf 'DRY RUN — Microsandbox dual-pass qualification\n'
  printf '  commit:        %s (%s)\n' "$SHORT_SHA" "$FULL_SHA"
  printf '  host:          %s/%s\n' "$HOST_OS" "$HOST_ARCH"
  printf '  pass mode:     %s\n' "$PASS_MODE"
  printf '  temp root:     %s (len=%d)\n' "$WORK_ROOT" "${#WORK_ROOT}"
  printf '  outer image:   %s (--cpus %s --memory %s --root-disk %s --nested-virt=true)\n' \
    "$OUTER_IMAGE" "$OUTER_CPUS" "$OUTER_MEM" "$OUTER_DISK"
  printf '  save evidence: %s\n' "$([ "$SAVE_EVIDENCE" -eq 1 ] && echo yes || echo no)"
  if [ "$PASS_MODE" = "darwin" ] || [ "$PASS_MODE" = "both" ]; then
    printf '  darwin target: %s/darwin-arm64/%s-%s/\n' "$QUAL_DIR" "$DATE_TAG" "$SHORT_SHA"
  fi
  if [ "$PASS_MODE" = "linux" ] || [ "$PASS_MODE" = "both" ]; then
    printf '  linux target:  %s/linux-arm64/%s-%s/\n' "$QUAL_DIR" "$DATE_TAG" "$SHORT_SHA"
  fi
  # Self-test redaction filter on synthetic sensitive line.
  sample=$(printf 'path=%s/foo home=%s host=%s key=%s canary=%s\n  Host DNS: 198.51.100.1 (ok)\n' \
    "$WORK_ROOT" "$ORIGINAL_HOME" "$HOST_NAME" "$SYNTHETIC_KEY" "$CANARY_VAL" | redact_stream "/tmp/q")
  printf '%s\n' "$sample" > "$WORK_ROOT/redact-selftest.txt"
  audit_redacted_dir "$WORK_ROOT"
  printf '  redaction:     self-test passed\n'
  exit 0
fi

# Emit the shared guest/host 7-step qualification harness body so Pass A and Pass B stay identical.
write_harness_script() {
  local target_script="$1"
  cat > "$target_script" <<'HARNESS_EOF'
#!/usr/bin/env bash
set -euo pipefail

BIN="${1:?bin}"
WORK="${2:?work}"
EV="${3:?ev}"
FULL_SHA="${4:?full_sha}"
SHORT_SHA="${5:?short_sha}"
CONTEXT="${6:?context}"

mkdir -p "$WORK" "$EV"
OS_NAME=$(uname -s)
SMOKE_HOME="$WORK/h"
MSB_EMPTY="$WORK/m0"
MSB_LIVE="$WORK/m1"
SEALED_BIN="$WORK/sealed"
mkdir -p \
  "$SMOKE_HOME/.config" \
  "$SMOKE_HOME/.local/bin" \
  "$SMOKE_HOME/.local/share" \
  "$SMOKE_HOME/.local/state" \
  "$SMOKE_HOME/.cache" \
  "$SEALED_BIN"

cat > "$SMOKE_HOME/.gitconfig" <<'GITCFG'
[user]
	name = Codebox Qualification
	email = qualif@example.test
[init]
	defaultBranch = main
GITCFG

if [ "$OS_NAME" = "Darwin" ]; then
  cat > "$SEALED_BIN/security" <<'SECSHIM'
#!/bin/sh
printf 'security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.\n' >&2
exit 44
SECSHIM
  chmod +x "$SEALED_BIN/security"
  ISO_PATH="$SEALED_BIN:$SMOKE_HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
  USER_SHELL="/bin/zsh"
  SETTINGS_DIR_REL="Library/Application Support/codebox"
else
  ISO_PATH="$SMOKE_HOME/.local/bin:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
  USER_SHELL="/bin/bash"
  SETTINGS_DIR_REL=".config/codebox"
fi

SYNTHETIC_KEY="synthetic-qual-openai-compat-key-not-a-secret"
CANARY_VAL="host-canary-not-a-secret"
GUEST_MARKER="qual-$(printf '%s' "$OS_NAME" | tr '[:upper:]' '[:lower:]')-marker-$$"

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

run_iso() {
  local msb_dir="$1"
  shift
  env -i \
    HOME="$SMOKE_HOME" \
    USER="codebox-qual" \
    LOGNAME="codebox-qual" \
    PATH="$ISO_PATH" \
    SHELL="$USER_SHELL" \
    TERM="xterm-256color" \
    LANG="C.UTF-8" \
    XDG_CONFIG_HOME="$SMOKE_HOME/.config" \
    XDG_DATA_HOME="$SMOKE_HOME/.local/share" \
    XDG_STATE_HOME="$SMOKE_HOME/.local/state" \
    XDG_CACHE_HOME="$SMOKE_HOME/.cache" \
    MSB_HOME="$msb_dir" \
    MSB_BACKEND="local" \
    GIT_CONFIG_GLOBAL="$SMOKE_HOME/.gitconfig" \
    GIT_CONFIG_NOSYSTEM="1" \
    "$@"
}

run_pty() {
  local msb_dir="$1"
  local proj_dir="$2"
  local guest_cmd="$3"
  local expect="$4"
  (
    cd "$proj_dir"
    run_iso "$msb_dir" python3 - "$BIN" "$guest_cmd" "$expect" <<'PY'
import errno, fcntl, os, pty, select, struct, subprocess, sys, termios, time
bin_path, guest_cmd, expect = sys.argv[1], sys.argv[2], sys.argv[3]
master, slave = pty.openpty()
try:
    fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 90, 0, 0))
    proc = subprocess.Popen(
        [bin_path, "shell", "--runtime", "microsandbox"],
        stdin=slave, stdout=slave, stderr=slave, close_fds=True,
    )
    chunks = []
    warmup_until = time.monotonic() + 1.0
    while time.monotonic() < warmup_until and proc.poll() is None:
        r, _, _ = select.select([master], [], [], 0.05)
        if r:
            try:
                data = os.read(master, 4096)
                if not data: break
                chunks.append(data)
            except OSError as exc:
                if exc.errno == errno.EIO: break
                if exc.errno in (errno.EAGAIN, errno.EINTR): continue
                raise
    if proc.poll() is None:
        payload = (guest_cmd + "; exit $?\n").encode("utf-8")
        view = memoryview(payload)
        while view:
            written = os.write(master, view)
            if written <= 0: break
            view = view[written:]
    deadline = time.monotonic() + 120.0
    while time.monotonic() < deadline:
        r, _, _ = select.select([master], [], [], 0.2)
        if r:
            try:
                data = os.read(master, 4096)
                if not data: break
                chunks.append(data)
            except OSError as exc:
                if exc.errno == errno.EIO: break
                if exc.errno in (errno.EAGAIN, errno.EINTR): continue
                raise
        if proc.poll() is not None:
            while True:
                r2, _, _ = select.select([master], [], [], 0.05)
                if not r2: break
                try:
                    data = os.read(master, 4096)
                    if not data: break
                    chunks.append(data)
                except OSError as exc:
                    if exc.errno in (errno.EIO, errno.EAGAIN): break
                    if exc.errno == errno.EINTR: continue
                    raise
            break
    if proc.poll() is None:
        proc.kill()
        proc.wait(timeout=5)
        sys.stderr.write("TIMEOUT on codebox shell\n")
        sys.exit(1)
    out = b"".join(chunks).decode("utf-8", errors="replace")
    sys.stdout.write(out)
    if proc.returncode != 0:
        sys.stderr.write(f"codebox shell exit={proc.returncode}\n")
        sys.exit(proc.returncode or 1)
    if expect not in out:
        sys.stderr.write(f"expected marker not found: {expect!r}\n")
        sys.exit(1)
finally:
    os.close(slave)
    os.close(master)
PY
  )
}

# 01: Inventory
{
  echo "META date=$(date -u +%Y-%m-%dT%H:%M:%SZ) source=$FULL_SHA short=$SHORT_SHA context=$CONTEXT"
  echo "--- uname -a ---"
  uname -a
  echo "--- uname -m ---"
  uname -m
  if [ "$OS_NAME" = "Darwin" ]; then
    echo "--- sw_vers ---"
    sw_vers
    echo "--- cpu ---"
    sysctl -n machdep.cpu.brand_string
  else
    echo "--- /dev/kvm check ---"
    ls -la /dev/kvm
    echo "$ test -r /dev/kvm -a -w /dev/kvm"
    test -r /dev/kvm -a -w /dev/kvm
    echo "KVM_RW_EXIT=$?"
  fi
  echo "--- codebox version ---"
  run_iso "$MSB_EMPTY" "$BIN" version
  echo "--- codebox -print-msb-sdk-version ---"
  run_iso "$MSB_EMPTY" "$BIN" -print-msb-sdk-version
  echo "--- codebox plugins --json ---"
  run_iso "$MSB_EMPTY" "$BIN" plugins --json > "$WORK/plugins.json"
  cat "$WORK/plugins.json"
  python3 - "$WORK/plugins.json" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
runtimes = [r.get("id") for r in data.get("runtimes", [])]
if runtimes != ["microsandbox"]:
    raise SystemExit(f"expected only ['microsandbox'] runtime, got {runtimes!r}")
PY
} > "$EV/01-inventory.txt" 2>&1

# 02: Read-only doctor on nonexistent MSB_HOME
{
  echo "META date=$(date -u +%Y-%m-%dT%H:%M:%SZ) source=$FULL_SHA"
  echo "BEFORE_EXISTS=$(test -e "$MSB_EMPTY" && echo yes || echo no)"
  set +e
  run_iso "$MSB_EMPTY" "$BIN" doctor --runtime microsandbox
  RC=$?
  set -e
  echo "DOCTOR_EMPTY_EXIT=$RC"
  echo "AFTER_EXISTS=$(test -e "$MSB_EMPTY" && echo yes || echo no)"
  [ "$RC" -ne 0 ]
  [ ! -e "$MSB_EMPTY" ]
} > "$EV/02-doctor-readonly.txt" 2>&1

# 03: Auth fallback + init + setup doctor + JSON + leak check
PROJ1="$WORK/proj1"
mkdir -p "$PROJ1"
(
  cd "$PROJ1"
  run_iso "$MSB_LIVE" git init -q
  printf 'initial readme\n' > README.md
  printf 'keep me\n' > keep.txt
  printf 'OPENAI_COMPATIBLE_API_KEY=%s\n' "$CANARY_VAL" > .env
  chmod 600 .env
  run_iso "$MSB_LIVE" git add README.md keep.txt
  run_iso "$MSB_LIVE" git commit -q -m "init"
)
{
  echo "META date=$(date -u +%Y-%m-%dT%H:%M:%SZ) source=$FULL_SHA"
  echo "--- auth add openai-compatible --stdin --fallback ---"
  printf '%s\n' "$SYNTHETIC_KEY" | (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" auth add openai-compatible --stdin --fallback)
  echo "AUTH_ADD_EXIT=$?"
  echo "--- codebox init --yes ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" init --root "$PROJ1" --runtime microsandbox --isolation full --yes)
  echo "INIT_EXIT=$?"
  echo "--- codebox setup doctor ---"
  set +e
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" setup doctor) > "$WORK/setup-doctor.txt" 2>&1
  SETUP_TEXT_RC=$?
  cat "$WORK/setup-doctor.txt"
  echo "SETUP_DOCTOR_TEXT_EXIT=$SETUP_TEXT_RC"
  echo "--- codebox setup doctor --json ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" setup doctor --json) > "$WORK/setup-doctor.json" 2> "$WORK/setup-doctor.json.err"
  SETUP_JSON_RC=$?
  cat "$WORK/setup-doctor.json"
  if [ -s "$WORK/setup-doctor.json.err" ]; then
    cat "$WORK/setup-doctor.json.err"
  fi
  echo "SETUP_DOCTOR_JSON_EXIT=$SETUP_JSON_RC"
  set -e
  if [ "$SETUP_TEXT_RC" -ne 0 ] && [ "$SETUP_TEXT_RC" -ne 1 ]; then
    echo "ERROR: unexpected setup doctor exit status: $SETUP_TEXT_RC"
    exit 1
  fi
  if [ "$SETUP_JSON_RC" -ne 0 ] && [ "$SETUP_JSON_RC" -ne 1 ]; then
    echo "ERROR: unexpected setup doctor --json exit status: $SETUP_JSON_RC"
    exit 1
  fi
  [ "$SETUP_TEXT_RC" -eq "$SETUP_JSON_RC" ]
  python3 - "$WORK/setup-doctor.txt" "$WORK/setup-doctor.json" "$SETUP_JSON_RC" <<'PY'
import json, sys
text_path, json_path, rc = sys.argv[1], sys.argv[2], int(sys.argv[3])
text = open(text_path, encoding="utf-8").read()
report = json.load(open(json_path, encoding="utf-8"))
if not isinstance(report, dict) or not report.get("platform"):
    raise SystemExit("setup doctor --json missing platform")
sections = report.get("sections")
if not isinstance(sections, list) or not sections:
    raise SystemExit("setup doctor --json missing sections")
if f"Platform: {report['platform']}" not in text:
    raise SystemExit(f"platform {report['platform']!r} missing from text report")
has_failed = False
for sec in sections:
    title = sec.get("title", "")
    items = sec.get("items", [])
    if not title or not isinstance(items, list) or not items:
        raise SystemExit(f"invalid section in setup doctor --json: {sec!r}")
    if f"{title}:" not in text:
        raise SystemExit(f"section {title!r} missing from text report")
    for item in items:
        name, val, status = item.get("name", ""), item.get("value", ""), item.get("status", "")
        if status == "failed":
            has_failed = True
        needle = f"{name}: {val} ({status})"
        if needle not in text:
            raise SystemExit(f"item {needle!r} missing from text report")
expected_rc = 1 if (has_failed or report.get("fatal")) else 0
if rc != expected_rc:
    raise SystemExit(f"setup doctor exit={rc} disagrees with parsed report status (expected {expected_rc})")
PY
} > "$EV/03-setup-doctor.txt" 2>&1
{
  echo "--- secret leak check ---"
  LEAK_KEY=$(grep -Fc "$SYNTHETIC_KEY" "$EV/03-setup-doctor.txt" || true)
  LEAK_CANARY=$(grep -Fc "$CANARY_VAL" "$EV/03-setup-doctor.txt" || true)
  echo "LEAK_SYNTHETIC_KEY=$LEAK_KEY"
  echo "LEAK_DOTENV_CANARY=$LEAK_CANARY"
  [ "$LEAK_KEY" -eq 0 ]
  [ "$LEAK_CANARY" -eq 0 ]
} >> "$EV/03-setup-doctor.txt" 2>&1

# 04: MicroVM lifecycle
mkdir -p "$MSB_LIVE"
{
  echo "META date=$(date -u +%Y-%m-%dT%H:%M:%SZ) source=$FULL_SHA"
  echo "--- codebox start --runtime microsandbox ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" start --runtime microsandbox)
  echo "START_EXIT=$?"
  echo "--- codebox check --isolation full ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" check --isolation full)
  echo "CHECK_EXIT=$?"
  echo "--- post-install codebox doctor --runtime microsandbox ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" doctor --runtime microsandbox)
  echo "DOCTOR_POST_EXIT=$?"
  echo "--- codebox workspace status ---"
  ws_out=$(cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" workspace status)
  WS_STATUS_RC=$?
  printf '%s\n' "$ws_out"
  echo "WS_STATUS_EXIT=$WS_STATUS_RC"
  [ "$WS_STATUS_RC" -eq 0 ]
  printf '%s\n' "$ws_out" | grep -Fq ".env"
  echo "--- PTY 1: stty, mount check, .env exclusion, guest edits (2 files), opencode check ---"
  run_pty "$MSB_LIVE" "$PROJ1" \
    "stty size && echo MOUNT_INFO: && (findmnt -n -o SOURCE,FSTYPE,TARGET /workspace 2>/dev/null || mount | grep ' /workspace ' || df -T /workspace) && echo ENV_CHECK: && test ! -e /workspace/.env && echo ENV_ABSENT_OK && printf 'guest edit one %s\n' '$GUEST_MARKER' >> /workspace/README.md && printf 'guest edit two %s\n' '$GUEST_MARKER' > /workspace/unselected.txt && echo PERSIST_FILE > /workspace/persist-check.txt && command -v opencode && opencode --version && echo PTY1_OK" \
    "PTY1_OK"
  echo "PTY1_EXIT=$?"

  echo "--- Verify zero host writes before explicit apply ---"
  echo "HOST_README=$(cat "$PROJ1/README.md")"
  echo "HOST_UNSELECTED_EXISTS=$(test -e "$PROJ1/unselected.txt" && echo yes || echo no)"
  echo "HOST_PERSIST_EXISTS=$(test -e "$PROJ1/persist-check.txt" && echo yes || echo no)"
  if grep -Fq "$GUEST_MARKER" "$PROJ1/README.md"; then
    echo "ERROR: host README.md was modified before explicit apply"
    exit 1
  fi
  test ! -e "$PROJ1/unselected.txt"
  test ! -e "$PROJ1/persist-check.txt"

  echo "--- codebox workspace export ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" workspace export --out "$WORK/export.patch")
  echo "EXPORT_EXIT=$?"
  echo "--- diff preview ---"
  cat "$WORK/export.patch"

  echo "--- Selective apply (README.md only, leave unselected.txt unapplied) ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" git apply --include=README.md "$WORK/export.patch")
  echo "APPLY_EXIT=$?"
  echo "HOST_README_AFTER_APPLY=$(cat "$PROJ1/README.md")"
  echo "HOST_UNSELECTED_AFTER_APPLY=$(test -e "$PROJ1/unselected.txt" && echo yes || echo no)"
  grep -Fq "$GUEST_MARKER" "$PROJ1/README.md"
  test ! -e "$PROJ1/unselected.txt"

  echo "--- codebox stop ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" stop --runtime microsandbox)
  echo "STOP_EXIT=$?"

  echo "--- non-destructive restart ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" restart --runtime microsandbox)
  echo "RESTART_EXIT=$?"

  echo "--- PTY 2: persistence & reconnect verification ---"
  run_pty "$MSB_LIVE" "$PROJ1" \
    "grep -Fxq PERSIST_FILE /workspace/persist-check.txt && cat /workspace/persist-check.txt && test ! -e /workspace/.env && echo PTY2_PERSIST_OK" \
    "PTY2_PERSIST_OK"
  echo "PTY2_EXIT=$?"

  echo "--- cleanup proj1 sandbox ---"
  (cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" clean --runtime microsandbox)
  echo "CLEAN1_EXIT=$?"
} > "$EV/04-microvm-lifecycle.txt" 2>&1

# 05: codebox init --replace preservation
PROJ2="$WORK/proj2"
mkdir -p "$PROJ2/.codebox"
(
  cd "$PROJ2"
  run_iso "$MSB_LIVE" git init -q
  printf 'proj2 readme\n' > README.md
  printf '{"customUnmanagedKey":"preserve-me"}\n' > .codebox/custom-unmanaged.json
  cat > AGENTS.md <<'AGENTSEOF'
# Custom User Header

User instructions before managed block.

<!-- BEGIN CODEBOX MANAGED SKILLS -->
old managed content
<!-- END CODEBOX MANAGED SKILLS -->

User instructions after managed block.
AGENTSEOF
  run_iso "$MSB_LIVE" git add README.md AGENTS.md .codebox/custom-unmanaged.json
  run_iso "$MSB_LIVE" git commit -q -m "init"
)
{
  echo "META date=$(date -u +%Y-%m-%dT%H:%M:%SZ) source=$FULL_SHA"
  (cd "$PROJ2" && run_iso "$MSB_LIVE" "$BIN" init --root "$PROJ2" --runtime microsandbox --isolation full --yes)
  echo "INIT1_EXIT=$?"
  (cd "$PROJ2" && run_iso "$MSB_LIVE" "$BIN" init --root "$PROJ2" --runtime microsandbox --isolation full --replace --yes)
  echo "INIT_REPLACE_EXIT=$?"
  echo "--- .codebox/custom-unmanaged.json ---"
  cat "$PROJ2/.codebox/custom-unmanaged.json"
  echo "--- AGENTS.md ---"
  cat "$PROJ2/AGENTS.md"
  grep -Fq '"customUnmanagedKey":"preserve-me"' "$PROJ2/.codebox/custom-unmanaged.json"
  grep -Fq 'User instructions before managed block.' "$PROJ2/AGENTS.md"
  grep -Fq 'User instructions after managed block.' "$PROJ2/AGENTS.md"
} > "$EV/05-init-replace.txt" 2>&1

# 06: Team repo clone check
TEAM_ORIGIN="$WORK/team-origin.git"
TEAM_SEED="$WORK/team-seed"
TEAM_CLONE="$WORK/team-clone"
mkdir -p "$TEAM_SEED"
(
  cd "$TEAM_SEED"
  run_iso "$MSB_LIVE" git init -q
  printf 'team repo\n' > README.md
  run_iso "$MSB_LIVE" git add README.md
  run_iso "$MSB_LIVE" git commit -q -m "init"
  run_iso "$MSB_LIVE" "$BIN" init --root "$TEAM_SEED" --runtime microsandbox --isolation full --yes
  run_iso "$MSB_LIVE" git add -A
  run_iso "$MSB_LIVE" git commit -q -m "add versioned codebox config"
)
run_iso "$MSB_LIVE" git clone --bare -q "$TEAM_SEED" "$TEAM_ORIGIN"
run_iso "$MSB_LIVE" git clone -q "$TEAM_ORIGIN" "$TEAM_CLONE"
{
  echo "META date=$(date -u +%Y-%m-%dT%H:%M:%SZ) source=$FULL_SHA"
  echo "--- codebox update (no-op) ---"
  (cd "$TEAM_CLONE" && run_iso "$MSB_LIVE" "$BIN" update)
  echo "TEAM_UPDATE_EXIT=$?"
  echo "--- codebox start --runtime microsandbox ---"
  (cd "$TEAM_CLONE" && run_iso "$MSB_LIVE" "$BIN" start --runtime microsandbox)
  echo "TEAM_START_EXIT=$?"
  echo "--- codebox check ---"
  (cd "$TEAM_CLONE" && run_iso "$MSB_LIVE" "$BIN" check)
  echo "TEAM_CHECK_EXIT=$?"
  echo "--- codebox clean --runtime microsandbox ---"
  (cd "$TEAM_CLONE" && run_iso "$MSB_LIVE" "$BIN" clean --runtime microsandbox)
  echo "TEAM_CLEAN_EXIT=$?"
} > "$EV/06-team-repo.txt" 2>&1

# 07: Retired agent-vm fail-closed spot checks
PROJ_RETIRED="$WORK/proj-retired"
mkdir -p "$PROJ_RETIRED/.codebox"
(
  cd "$PROJ_RETIRED"
  run_iso "$MSB_LIVE" git init -q
  printf 'retired check\n' > README.md
  run_iso "$MSB_LIVE" git add README.md
  run_iso "$MSB_LIVE" git commit -q -m "init"
)
sed 's/"microsandbox"/"agent-vm"/g' "$PROJ1/.codebox/project.json" > "$PROJ_RETIRED/.codebox/project.json"
cp "$PROJ1/.codebox/lock.json" "$PROJ_RETIRED/.codebox/lock.json"
MANIFEST_SHA_BEFORE=$(sha256_file "$PROJ_RETIRED/.codebox/project.json")

PROJ_NO_MANIFEST="$WORK/proj-no-manifest"
mkdir -p "$PROJ_NO_MANIFEST"
(
  cd "$PROJ_NO_MANIFEST"
  run_iso "$MSB_LIVE" git init -q
  printf 'no manifest\n' > README.md
  run_iso "$MSB_LIVE" git add README.md
  run_iso "$MSB_LIVE" git commit -q -m "init"
)

HOME_RETIRED="$WORK/home-retired"
SETTINGS_FILE="$HOME_RETIRED/$SETTINGS_DIR_REL/settings.json"
mkdir -p "$(dirname "$SETTINGS_FILE")"
cat > "$SETTINGS_FILE" <<'SETTINGSEOF'
{
  "schemaVersion": 3,
  "defaults": {
    "runtime": {
      "id": "agent-vm"
    }
  }
}
SETTINGSEOF
SETTINGS_SHA_BEFORE=$(sha256_file "$SETTINGS_FILE")

{
  echo "META date=$(date -u +%Y-%m-%dT%H:%M:%SZ) source=$FULL_SHA"
  set +e

  echo "--- 7.1 codebox start --runtime agent-vm ---"
  OUT1=$(cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" start --runtime agent-vm 2>&1)
  E1=$?
  printf '%s\n' "$OUT1"
  echo "EXIT_7_1=$E1"

  echo "--- 7.2 CODEBOX_RUNTIME=agent-vm codebox start ---"
  OUT2=$(cd "$PROJ1" && run_iso "$MSB_LIVE" env CODEBOX_RUNTIME=agent-vm "$BIN" start 2>&1)
  E2=$?
  printf '%s\n' "$OUT2"
  echo "EXIT_7_2=$E2"

  echo "--- 7.3 .codebox/project.json runtime.id=agent-vm ---"
  OUT3=$(cd "$PROJ_RETIRED" && run_iso "$MSB_LIVE" "$BIN" start 2>&1)
  E3=$?
  printf '%s\n' "$OUT3"
  echo "EXIT_7_3=$E3"
  MANIFEST_SHA_AFTER=$(sha256_file "$PROJ_RETIRED/.codebox/project.json")
  echo "MANIFEST_UNCHANGED=$(test "$MANIFEST_SHA_BEFORE" = "$MANIFEST_SHA_AFTER" && echo yes || echo no)"

  echo "--- 7.4 settings.json defaults.runtime.id=agent-vm via codebox doctor ---"
  OUT4=$(cd "$PROJ_NO_MANIFEST" && env -i HOME="$HOME_RETIRED" USER="codebox-qual" LOGNAME="codebox-qual" PATH="$ISO_PATH" XDG_CONFIG_HOME="$HOME_RETIRED/.config" MSB_HOME="$MSB_LIVE" "$BIN" doctor </dev/null 2>&1)
  E4=$?
  printf '%s\n' "$OUT4"
  echo "EXIT_7_4=$E4"
  SETTINGS_SHA_AFTER=$(sha256_file "$SETTINGS_FILE")
  echo "SETTINGS_UNCHANGED=$(test "$SETTINGS_SHA_BEFORE" = "$SETTINGS_SHA_AFTER" && echo yes || echo no)"

  echo "--- 7.5 codebox start --acknowledge-guest-credentials ---"
  OUT5=$(cd "$PROJ1" && run_iso "$MSB_LIVE" "$BIN" start --acknowledge-guest-credentials 2>&1)
  E5=$?
  printf '%s\n' "$OUT5"
  echo "EXIT_7_5=$E5"

  set -e
  [ "$E1" -eq 2 ]
  [ "$E2" -eq 2 ]
  [ "$E3" -eq 2 ]
  [ "$E4" -eq 2 ]
  [ "$E5" -eq 2 ]
  printf '%s\n' "$OUT1" | grep -Fq "microsandbox"
  printf '%s\n' "$OUT2" | grep -Fq "microsandbox"
  printf '%s\n' "$OUT3" | grep -Fq "microsandbox"
  printf '%s\n' "$OUT4" | grep -Fq "microsandbox"
  printf '%s\n' "$OUT5" | grep -Fq -- "--acknowledge-guest-credentials"
  [ "$MANIFEST_SHA_BEFORE" = "$MANIFEST_SHA_AFTER" ]
  [ "$SETTINGS_SHA_BEFORE" = "$SETTINGS_SHA_AFTER" ]
} > "$EV/07-retired-agent-vm.txt" 2>&1
HARNESS_EOF
  chmod +x "$target_script"
}

save_redacted_evidence() {
  local platform_dir="$1"
  local raw_dir="$2"
  local extra_tmp="$3"
  local dest="$WORK_ROOT/redacted-$platform_dir"
  if [ "$SAVE_EVIDENCE" -eq 1 ]; then
    dest="$QUAL_DIR/$platform_dir/$DATE_TAG-$SHORT_SHA"
  fi
  mkdir -p "$dest"
  for f in "$raw_dir"/*.txt; do
    [ -f "$f" ] || continue
    redact_stream "$extra_tmp" < "$f" > "$dest/$(basename "$f")"
  done
  audit_redacted_dir "$dest"
  printf '  redacted evidence verified: %s\n' "$dest"
}

# Require a clean working tree for live qualification so commit-scoped evidence
# identifies the exact tested source across both passes.
if [ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]; then
  printf 'error: working tree has uncommitted changes; commit or stash them before running commit-scoped qualification\n' >&2
  exit 2
fi

git -C "$REPO_ROOT" bundle create "$WORK_ROOT/repo.bundle" HEAD >/dev/null 2>&1
write_harness_script "$WORK_ROOT/harness.sh"

if [ "$PASS_MODE" = "darwin" ] || [ "$PASS_MODE" = "both" ]; then
  if [ "$HOST_OS" != "Darwin" ] || [ "$HOST_ARCH" != "arm64" ]; then
    printf 'error: Pass A requires macOS Apple Silicon (Darwin/arm64); detected %s/%s\n' "$HOST_OS" "$HOST_ARCH" >&2
    exit 2
  fi
  printf '=== Pass A: darwin-arm64 (native Hypervisor.framework) ===\n'
  DARWIN_WORK="$WORK_ROOT/a"
  DARWIN_EV="$WORK_ROOT/ev-a"
  DARWIN_SRC="$WORK_ROOT/src-a"
  DARWIN_BIN="$DARWIN_WORK/codebox"
  DARWIN_HOME="$DARWIN_WORK/h"
  DARWIN_MSB_LIVE="$DARWIN_WORK/m1"
  DARWIN_SEALED_BIN="$DARWIN_WORK/sealed"
  DARWIN_PROJ1="$DARWIN_WORK/proj1"
  DARWIN_TEAM="$DARWIN_WORK/team-clone"
  mkdir -p "$DARWIN_WORK" "$DARWIN_EV"
  git clone -q "$WORK_ROOT/repo.bundle" "$DARWIN_SRC"
  (cd "$DARWIN_SRC/apps/codebox" && CGO_ENABLED=1 go build -o "$DARWIN_BIN" ./cmd/codebox)
  bash "$WORK_ROOT/harness.sh" "$DARWIN_BIN" "$DARWIN_WORK" "$DARWIN_EV" "$FULL_SHA" "$SHORT_SHA" "native-macos-apple-silicon"
  save_redacted_evidence "darwin-arm64" "$DARWIN_EV" ""
  PASS_A_DONE=1
  printf 'Pass A (darwin-arm64): PASS\n'
fi

if [ "$PASS_MODE" = "linux" ] || [ "$PASS_MODE" = "both" ]; then
  printf '=== Pass B: linux-arm64 (msb --nested-virt + /dev/kvm) ===\n'
  if ! command -v msb >/dev/null 2>&1; then
    printf 'Pass B (linux-arm64): UNQUALIFIED (host-blocked: msb CLI not installed on host)\n' >&2
    exit 1
  fi
  mkdir -p "$OUTER_MSB_HOME" "$WORK_ROOT/ev-b"

  if ! MSB_HOME="$OUTER_MSB_HOME" msb create \
    --name "$OUTER_SANDBOX_NAME" \
    --cpus "$OUTER_CPUS" \
    --memory "$OUTER_MEM" \
    --root-disk "$OUTER_DISK" \
    --nested-virt=true \
    --net public \
    --mount-dir "$WORK_ROOT:/work" \
    "$OUTER_IMAGE"; then
    printf 'Pass B (linux-arm64): UNQUALIFIED (host-blocked: msb --nested-virt=true failed to start)\n' >&2
    exit 1
  fi

  if ! MSB_HOME="$OUTER_MSB_HOME" msb exec "$OUTER_SANDBOX_NAME" -- sh -c \
    'test "$(uname -m)" = "aarch64" && test -r /dev/kvm -a -w /dev/kvm'; then
    printf 'Pass B (linux-arm64): UNQUALIFIED (host-blocked: native aarch64 or rw /dev/kvm unavailable inside outer sandbox)\n' >&2
    exit 1
  fi

  MSB_HOME="$OUTER_MSB_HOME" msb exec "$OUTER_SANDBOX_NAME" -- bash -euo pipefail -c "
    rm -rf /tmp/src /tmp/q
    git clone -q /work/repo.bundle /tmp/src
    mkdir -p /tmp/q
    (cd /tmp/src/apps/codebox && CGO_ENABLED=1 go build -o /tmp/q/codebox ./cmd/codebox)
    bash /work/harness.sh /tmp/q/codebox /tmp/q /work/ev-b '$FULL_SHA' '$SHORT_SHA' 'msb-nested-virt-on-macos-apple-silicon'
  "
  save_redacted_evidence "linux-arm64" "$WORK_ROOT/ev-b" "/tmp/q"
  PASS_B_DONE=1
  printf 'Pass B (linux-arm64): PASS\n'
fi
