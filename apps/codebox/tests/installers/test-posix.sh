#!/bin/sh
set -eu

repo_root=$(CDPATH='' cd "$(dirname "$0")/../../../.." && pwd)
installer="$repo_root/scripts/install.sh"
temp_root=$(mktemp -d "${TMPDIR:-/tmp}/codebox-installer-test.XXXXXX")
trap 'rm -rf "$temp_root"' 0

fake_bin="$temp_root/fake bin"
mkdir -p "$fake_bin"
real_mv=$(command -v mv)

cat > "$fake_bin/uname" <<'EOF'
#!/bin/sh
case "$1" in
	-s) printf '%s\n' "${FAKE_OS:-Linux}" ;;
	-m) printf '%s\n' "${FAKE_ARCH:-x86_64}" ;;
	*) exit 2 ;;
esac
EOF

cat > "$fake_bin/curl" <<'EOF'
#!/bin/sh
set -eu
output=''
url=''
while [ "$#" -gt 0 ]; do
	case "$1" in
		-o|--output) output=$2; shift 2 ;;
		-w|--write-out) shift 2 ;;
		-*) shift ;;
		*) url=$1; shift ;;
	esac
done
printf '%s\n' "$url" >> "$FAKE_URL_LOG"
case "$url" in
	*/releases/latest)
		printf '%s' "$FAKE_RELEASE_URL"
		;;
	*/SHA256SUMS)
		cp "$FAKE_SUMS" "$output"
		;;
	*/"$FAKE_ASSET")
		if [ "${FAKE_FAIL_DOWNLOAD:-0}" = 1 ]; then
			printf 'partial' > "$output"
			exit 22
		fi
		if [ "${FAKE_MISSING_ASSET:-0}" = 1 ]; then
			exit 22
		fi
		cp "$FAKE_BINARY" "$output"
		;;
	*)
		printf 'unexpected URL: %s\n' "$url" >&2
		exit 22
		;;
esac
EOF

cat > "$fake_bin/mv" <<'EOF'
#!/bin/sh
set -eu
destination=''
for arg do destination=$arg; done
if [ "${FAKE_FAIL_REPLACE:-0}" = 1 ] && [ "$destination" = "$FAKE_TARGET" ]; then
	exit 1
fi
exec "$REAL_MV" "$@"
EOF
chmod +x "$fake_bin/uname" "$fake_bin/curl" "$fake_bin/mv"

fake_binary="$temp_root/fake codebox"
cat > "$fake_binary" <<'EOF'
#!/bin/sh
if [ "${1:-}" = version ]; then
	printf 'codebox (Go)\n  version:  9.8.6\n'
	exit 0
fi
if [ "${1:-}" = setup ] && [ "${2:-}" = --check-complete ]; then
	exit "${FAKE_SETUP_COMPLETE:-1}"
fi
[ "$#" -eq 0 ] || exit 7
printf called > "$FAKE_SETUP_LOG"
exit "${FAKE_SETUP_EXIT:-0}"
EOF
asset='codebox-linux-x64'
release_tag='codebox-v9.8.7'
release_url="https://github.com/etalab-ia/codebox/releases/tag/$release_tag"
if command -v sha256sum >/dev/null 2>&1; then
	expected=$(sha256sum "$fake_binary" | awk '{print $1}')
else
	expected=$(shasum -a 256 "$fake_binary" | awk '{print $1}')
fi
good_sums="$temp_root/good SHA256SUMS"
printf '%064d  codebox-windows-x64.exe\n%s  codebox-darwin-arm64\n%s  codebox-linux-arm64\n%s  %s\n' \
	0 "$expected" "$expected" "$expected" "$asset" > "$good_sums"
bad_sums="$temp_root/bad SHA256SUMS"
printf '%064d  %s\n' 0 "$asset" > "$bad_sums"

run_installer() {
	home_dir=$1
	sums_file=$2
	fail_download=$3
	fail_replace=$4
	setup_exit=$5
	platform_os=${6:-Linux}
	platform_arch=${7:-x86_64}
	asset_name=${8:-$asset}
	FAKE_OS=$platform_os \
	FAKE_ARCH=$platform_arch \
	FAKE_ASSET=$asset_name \
	FAKE_BINARY="$fake_binary" \
	FAKE_SUMS="$sums_file" \
	FAKE_URL_LOG="$temp_root/urls" \
	FAKE_SETUP_LOG="$temp_root/setup-called" \
	FAKE_RELEASE_URL="$release_url" \
	FAKE_FAIL_DOWNLOAD=$fail_download \
	FAKE_MISSING_ASSET=${FAKE_MISSING_ASSET:-0} \
	FAKE_FAIL_REPLACE=$fail_replace \
	FAKE_SETUP_EXIT=$setup_exit \
	FAKE_SETUP_COMPLETE=${FAKE_SETUP_COMPLETE:-1} \
	FAKE_TARGET="$home_dir/.local/bin/codebox" \
	CODEBOX_NIXOS_MARKER="${FAKE_NIXOS_MARKER:-$temp_root/absent-nixos-marker}" \
	CODEBOX_NIX_LD_LOADER="${FAKE_NIX_LD_LOADER:-$temp_root/absent-nix-ld-loader}" \
	REAL_MV="$real_mv" \
	HOME="$home_dir" PATH="$fake_bin:$PATH" \
		"$installer"
}

home="$temp_root/home with spaces"
mkdir -p "$home/.local/bin"
printf 'old version\n' > "$home/.local/bin/codebox"
rm -f "$temp_root/setup-called"
run_installer "$home" "$good_sums" 0 0 0 > "$temp_root/success.out"
cmp -s "$home/.local/bin/codebox" "$fake_binary" || { printf 'new binary was not installed\n' >&2; exit 1; }
[ "$(cat "$home/.local/bin/codebox.previous")" = 'old version' ] || {
	printf 'prior binary was not retained\n' >&2
	exit 1
}
[ ! -e "$temp_root/setup-called" ] || { printf 'non-interactive install unexpectedly launched interactive codebox\n' >&2; exit 1; }
grep -F "$release_tag" "$temp_root/urls" >/dev/null || { printf 'downloads were not pinned to one release\n' >&2; exit 1; }

# The install result must be announced before the next-step guidance, in English,
# with the resolved version and platform.
success_out="$temp_root/success.out"
grep -F 'Installing codebox' "$success_out" >/dev/null || { printf 'installer header is not in English\n' >&2; exit 1; }
grep -F '✓ Downloaded version 9.8.7 (Linux x64)' "$success_out" >/dev/null || { printf 'version/platform line missing or wrong\n' >&2; exit 1; }
grep -F '✓ Integrity verified' "$success_out" >/dev/null || { printf 'integrity line missing\n' >&2; exit 1; }
grep -F '✓ Installed to ~/.local/bin/codebox' "$success_out" >/dev/null || { printf 'installed-path line missing\n' >&2; exit 1; }
grep -F 'Open a terminal in a project directory and run:' "$success_out" >/dev/null || { printf 'non-interactive next-step guidance missing\n' >&2; exit 1; }
grep -F '~/.local/bin/codebox' "$success_out" >/dev/null || { printf 'non-interactive launch command missing\n' >&2; exit 1; }
install_line=$(grep -n 'Installed to ~/.local/bin/codebox' "$success_out" | cut -d: -f1)
guidance_line=$(grep -n 'Open a terminal in a project directory' "$success_out" | cut -d: -f1)
[ "$install_line" -lt "$guidance_line" ] || { printf 'install result did not appear before next-step guidance\n' >&2; exit 1; }

# Interactive terminal (including curl | sh where stdin is a pipe while stdout
# and /dev/tty are the controlling terminal): the installer must invoke bare
# `codebox` (the 6-step first-run flow), never legacy `codebox setup`, and must
# attach the real PTY slave device rather than /dev/tty (on macOS, kqueue
# rejects /dev/tty with EINVAL / os error 22).
pipe_tty_home="$temp_root/pipe tty home"
mkdir -p "$pipe_tty_home/.local/bin"
pipe_tty_binary="$temp_root/pipe tty fake codebox"
cat > "$pipe_tty_binary" <<'EOF'
#!/bin/sh
if [ "${1:-}" = version ]; then
	printf 'codebox (Go)\n  version:  9.8.6\n'
	exit 0
fi
if [ "${1:-}" = setup ] && [ "${2:-}" = --check-complete ]; then
	exit "${FAKE_SETUP_COMPLETE:-1}"
fi
[ "$#" -eq 0 ] || exit 7
python3 -c '
import os, select, sys
assert os.isatty(0), "stdin is not a tty"
stdin_tty = os.ttyname(0)
stdout_tty = os.ttyname(1)
assert stdin_tty != "/dev/tty", f"stdin must not be /dev/tty (got {stdin_tty})"
assert stdin_tty == stdout_tty, f"stdin tty {stdin_tty} != stdout tty {stdout_tty}"
if hasattr(select, "kqueue"):
    kq = select.kqueue()
    try:
        kq.control([select.kevent(0, select.KQ_FILTER_READ, select.KQ_EV_ADD)], 0, 0)
    finally:
        kq.close()
with open(os.environ["FAKE_TTY_LOG"], "w") as f:
    f.write(stdin_tty + "\n")
'
printf called > "$FAKE_SETUP_LOG"
exit "${FAKE_SETUP_EXIT:-0}"
EOF
chmod +x "$pipe_tty_binary"
if command -v sha256sum >/dev/null 2>&1; then
	pipe_tty_expected=$(sha256sum "$pipe_tty_binary" | awk '{print $1}')
else
	pipe_tty_expected=$(shasum -a 256 "$pipe_tty_binary" | awk '{print $1}')
fi
pipe_tty_sums="$temp_root/pipe-tty SHA256SUMS"
printf '%s  codebox-darwin-arm64\n%s  codebox-linux-arm64\n%s  %s\n' \
	"$pipe_tty_expected" "$pipe_tty_expected" "$pipe_tty_expected" "$asset" > "$pipe_tty_sums"
python3 - "$pipe_tty_home" "$installer" "$fake_bin" "$asset" "$pipe_tty_sums" "$release_url" "$pipe_tty_binary" "$real_mv" <<'PY' > "$temp_root/pipe-tty.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
setup_log = os.path.join(home, "launch-called")
tty_log = os.path.join(home, "stdin-tty")
env = {
    "HOME": home, "PATH": f"{fake_bin}:{home}/.local/bin:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": setup_log, "FAKE_TTY_LOG": tty_log,
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    # Simulate `curl ... | sh`: stdin is a pipe, while stdout and /dev/tty stay on the PTY.
    r_fd, w_fd = os.pipe()
    with open(installer, "rb") as f:
        script_bytes = f.read()
    if os.fork() == 0:
        os.close(r_fd)
        os.write(w_fd, script_bytes)
        os.close(w_fd)
        os._exit(0)
    os.close(w_fd)
    os.dup2(r_fd, 0)
    os.close(r_fd)
    os.execve("/bin/sh", ["sh"], env)
out = b""
deadline = time.time() + 8
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.3)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if os.path.exists(setup_log):
        _, status = os.waitpid(pid, os.WNOHANG)
        if status != 0 or True:
            break
quiet = time.time() + 1.5
while time.time() < quiet:
    r, _, _ = select.select([fd], [], [], 0.2)
    if not r: break
    try: chunk = os.read(fd, 4096)
    except OSError: break
    if not chunk: break
    out += chunk
try:
    os.waitpid(pid, 0)
except ChildProcessError:
    pass
sys.stdout.write(out.decode("utf-8", "replace"))
PY
[ -f "$pipe_tty_home/launch-called" ] || { printf 'curl|sh interactive install did not invoke bare codebox with a real PTY device\n' >&2; cat "$temp_root/pipe-tty.out" >&2; exit 1; }
[ -s "$pipe_tty_home/stdin-tty" ] || { printf 'curl|sh did not record stdin tty device\n' >&2; cat "$temp_root/pipe-tty.out" >&2; exit 1; }
[ "$(cat "$pipe_tty_home/stdin-tty")" != '/dev/tty' ] || { printf 'curl|sh passed /dev/tty instead of the real PTY device\n' >&2; exit 1; }
grep -F 'Starting setup' "$temp_root/pipe-tty.out" >/dev/null || { printf 'interactive launch banner missing\n' >&2; exit 1; }
install_line=$(grep -n 'Installed to ~/.local/bin/codebox' "$temp_root/pipe-tty.out" | cut -d: -f1)
launch_line=$(grep -n 'Starting setup' "$temp_root/pipe-tty.out" | cut -d: -f1)
[ "$install_line" -lt "$launch_line" ] || { printf 'install result did not appear before interactive launch\n' >&2; exit 1; }

# A completed installation upgrading to a new binary reports the transition and
# keeps its configuration without launching the first-run wizard. The fake
# binary exposes the same version and completion-probe surface as production.
completed_home="$temp_root/completed upgrade"
mkdir -p "$completed_home/.local/bin"
cp "$fake_binary" "$completed_home/.local/bin/codebox"
chmod +x "$completed_home/.local/bin/codebox"
rm -f "$temp_root/setup-called"
( export FAKE_SETUP_COMPLETE=0; run_installer "$completed_home" "$good_sums" 0 0 0 ) > "$temp_root/completed.out"
[ ! -e "$temp_root/setup-called" ] || { printf 'completed upgrade unexpectedly invoked setup\n' >&2; exit 1; }
grep -F 'Upgraded codebox from 9.8.6 to 9.8.7' "$temp_root/completed.out" >/dev/null || { printf 'upgrade transition missing\n' >&2; cat "$temp_root/completed.out" >&2; exit 1; }
grep -F 'Existing configuration kept.' "$temp_root/completed.out" >/dev/null || { printf 'completed configuration notice missing\n' >&2; exit 1; }
if grep -F 'Starting setup' "$temp_root/completed.out" >/dev/null; then
	printf 'completed upgrade announced first-run setup\n' >&2
	exit 1
fi

# Reinstalling the same release when the installed binary reports a leading 'v'
# (e.g. "version: v9.8.7", matching stamped release binaries) must report a
# replacement, not an upgrade from v9.8.7 to 9.8.7 (#561).
reinstall_home="$temp_root/reinstall same version"
mkdir -p "$reinstall_home/.local/bin"
cat > "$reinstall_home/.local/bin/codebox" <<'EOF'
#!/bin/sh
if [ "${1:-}" = "version" ]; then
	printf 'codebox\n  version:  v9.8.7\n'
	exit 0
fi
if [ "${1:-}" = "setup" ] && [ "${2:-}" = "--check-complete" ]; then
	exit 0
fi
exit 0
EOF
chmod +x "$reinstall_home/.local/bin/codebox"
( export FAKE_SETUP_COMPLETE=0; run_installer "$reinstall_home" "$good_sums" 0 0 0 ) > "$temp_root/reinstall.out"
grep -F 'Replaced existing installation with codebox 9.8.7' "$temp_root/reinstall.out" >/dev/null || { printf 'same-version reinstall notice missing\n' >&2; cat "$temp_root/reinstall.out" >&2; exit 1; }
if grep -F 'Upgraded' "$temp_root/reinstall.out" >/dev/null; then
	printf 'same-version reinstall falsely reported an upgrade\n' >&2
	cat "$temp_root/reinstall.out" >&2
	exit 1
fi

mac_home="$temp_root/mac home"
mkdir -p "$mac_home"
run_installer "$mac_home" "$good_sums" 0 0 0 Darwin arm64 codebox-darwin-arm64 > "$temp_root/mac.out"
cmp -s "$mac_home/.local/bin/codebox" "$fake_binary" || { printf 'macOS arm64 asset mapping failed\n' >&2; exit 1; }

arm_home="$temp_root/linux arm home"
mkdir -p "$arm_home"
run_installer "$arm_home" "$good_sums" 0 0 0 Linux aarch64 codebox-linux-arm64 > "$temp_root/arm.out"
cmp -s "$arm_home/.local/bin/codebox" "$fake_binary" || { printf 'Linux arm64 asset mapping failed\n' >&2; exit 1; }

# NixOS without nix-ld: the installer must stop BEFORE downloading anything
# and print the exact configuration line and rebuild command, instead of
# letting `codebox setup` die on the stub-ld error. Nothing may be installed.
nixos_marker="$temp_root/NIXOS"
printf 'nixos\n' > "$nixos_marker"
nix_home="$temp_root/nixos home"
mkdir -p "$nix_home"
rm -f "$temp_root/setup-called"
: > "$temp_root/urls"
# The subshell exports in these cases are deliberate: a per-call flag must
# not leak into the calling shell (env-prefix assignments before shell
# functions persist on macOS /bin/sh). SC2030/SC2031 flag that intended scoping.
# shellcheck disable=SC2030,SC2031
if ( export FAKE_NIXOS_MARKER="$nixos_marker"; run_installer "$nix_home" "$good_sums" 0 0 0 ) > "$temp_root/nixos.out" 2>&1; then
	printf 'NixOS install without nix-ld unexpectedly succeeded\n' >&2
	exit 1
fi
[ ! -e "$nix_home/.local/bin/codebox" ] || { printf 'NixOS refusal still installed a binary\n' >&2; exit 1; }
[ ! -s "$temp_root/urls" ] || { printf 'NixOS refusal happened after a download\n' >&2; exit 1; }
[ ! -e "$temp_root/setup-called" ] || { printf 'setup ran on NixOS without nix-ld\n' >&2; exit 1; }
grep -F 'programs.nix-ld.enable = true;' "$temp_root/nixos.out" >/dev/null || { printf 'NixOS refusal omitted the configuration line\n' >&2; exit 1; }
grep -F 'sudo nixos-rebuild switch' "$temp_root/nixos.out" >/dev/null || { printf 'NixOS refusal omitted the rebuild command\n' >&2; exit 1; }
grep -F 'nix.dev/permalink/stub-ld' "$temp_root/nixos.out" >/dev/null || { printf 'NixOS refusal omitted the documentation link\n' >&2; exit 1; }

# NixOS WITH nix-ld (the loader symlink exists): installation proceeds
# normally, without the NixOS refusal.
nix_ld_loader="$temp_root/ld.so"
printf 'loader\n' > "$nix_ld_loader"
nix_ok_home="$temp_root/nixos nix-ld home"
mkdir -p "$nix_ok_home"
# shellcheck disable=SC2030,SC2031
( export FAKE_NIXOS_MARKER="$nixos_marker" FAKE_NIX_LD_LOADER="$nix_ld_loader"; run_installer "$nix_ok_home" "$good_sums" 0 0 0 ) > "$temp_root/nixos-ld.out"
cmp -s "$nix_ok_home/.local/bin/codebox" "$fake_binary" || { printf 'NixOS with nix-ld did not install\n' >&2; exit 1; }
if grep -F 'nix-ld' "$temp_root/nixos-ld.out" >/dev/null; then
	printf 'NixOS refusal printed even though nix-ld is present\n' >&2
	exit 1
fi

# A dangling loader symlink (nix-ld enabled then removed without rebuild)
# must count as absent: the kernel cannot exec through a broken link.
nix_broken_home="$temp_root/nixos broken loader home"
mkdir -p "$nix_broken_home"
ln -sf "$temp_root/no-such-loader" "$temp_root/broken-ld.so"
# shellcheck disable=SC2031
if ( export FAKE_NIXOS_MARKER="$nixos_marker" FAKE_NIX_LD_LOADER="$temp_root/broken-ld.so"; run_installer "$nix_broken_home" "$good_sums" 0 0 0 ) > "$temp_root/nixos-broken.out" 2>&1; then
	printf 'NixOS install with a dangling loader unexpectedly succeeded\n' >&2
	exit 1
fi
grep -F 'programs.nix-ld.enable = true;' "$temp_root/nixos-broken.out" >/dev/null || { printf 'dangling-loader refusal omitted the configuration line\n' >&2; exit 1; }

target="$home/.local/bin/codebox"
printf 'keep me\n' > "$target"
cp "$target" "$temp_root/expected-target"
if run_installer "$home" "$bad_sums" 0 0 0 > "$temp_root/mismatch.out" 2>&1; then
	printf 'checksum mismatch unexpectedly succeeded\n' >&2
	exit 1
fi
cmp -s "$target" "$temp_root/expected-target" || { printf 'checksum failure changed the installed binary\n' >&2; exit 1; }

if run_installer "$home" "$good_sums" 1 0 0 > "$temp_root/download.out" 2>&1; then
	printf 'partial download unexpectedly succeeded\n' >&2
	exit 1
fi
cmp -s "$target" "$temp_root/expected-target" || { printf 'download failure changed the installed binary\n' >&2; exit 1; }

# A release whose binaries are not (yet) uploaded: the tag resolves but the
# asset 404s. The failure must name the release, explain the likely cause and
# give a retry path, not dump a raw curl URL error. The installation must stay
# untouched.
missing_home="$temp_root/missing asset home"
mkdir -p "$missing_home/.local/bin"
printf 'keep installed\n' > "$missing_home/.local/bin/codebox"
rm -f "$temp_root/setup-called"
if ( export FAKE_MISSING_ASSET=1; run_installer "$missing_home" "$good_sums" 0 0 0 ) > "$temp_root/missing-asset.out" 2>&1; then
	printf 'missing release asset unexpectedly succeeded\n' >&2
	exit 1
fi
[ "$(cat "$missing_home/.local/bin/codebox")" = 'keep installed' ] || { printf 'missing-asset failure changed the installed binary\n' >&2; exit 1; }
grep -F "$release_tag" "$temp_root/missing-asset.out" >/dev/null || { printf 'missing-asset error did not name the release\n' >&2; exit 1; }
grep -F 'try again in a few minutes' "$temp_root/missing-asset.out" >/dev/null || { printf 'missing-asset error did not suggest a retry\n' >&2; exit 1; }
grep -F "releases/tag/$release_tag" "$temp_root/missing-asset.out" >/dev/null || { printf 'missing-asset error did not link the release page\n' >&2; exit 1; }
[ ! -e "$temp_root/setup-called" ] || { printf 'setup ran after a missing-asset failure\n' >&2; exit 1; }

if run_installer "$home" "$good_sums" 0 1 0 > "$temp_root/replace.out" 2>&1; then
	printf 'interrupted replacement unexpectedly succeeded\n' >&2
	exit 1
fi
cmp -s "$target" "$temp_root/expected-target" || { printf 'failed replacement changed the installed binary\n' >&2; exit 1; }
cmp -s "$home/.local/bin/codebox.previous" "$temp_root/expected-target" || { printf 'rollback copy missing after failed replacement\n' >&2; exit 1; }

# Interactive launch failure (exit 9): binary stays installed, previous binary
# is retained, rollback command and bare codebox resume command are printed.
set +e
python3 - "$home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" "$temp_root/setup-failure.exit" <<'PY' > "$temp_root/setup-failure.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv, exit_file = sys.argv[1:10]
env = {
    "HOME": home, "PATH": f"{fake_bin}:{home}/.local/bin:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls-fail"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-fail-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"),
    "FAKE_SETUP_EXIT": "9", "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
deadline = time.time() + 10
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.3)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    else:
        wpid, status = os.waitpid(pid, os.WNOHANG)
        if wpid == pid:
            with open(exit_file, "w") as f:
                f.write(str(os.waitstatus_to_exitcode(status)))
            break
if not os.path.exists(exit_file):
    _, status = os.waitpid(pid, 0)
    with open(exit_file, "w") as f:
        f.write(str(os.waitstatus_to_exitcode(status)))
sys.stdout.write(out.decode("utf-8", "replace"))
PY
set -e
[ "$(cat "$temp_root/setup-failure.exit")" -eq 9 ] || { printf 'setup failure returned unexpected exit code %s\n' "$(cat "$temp_root/setup-failure.exit")" >&2; cat "$temp_root/setup-failure.out" >&2; exit 1; }
cmp -s "$target" "$fake_binary" || { printf 'setup failure rolled back the new binary unexpectedly\n' >&2; exit 1; }
[ "$(cat "$home/.local/bin/codebox.previous")" = 'keep me' ] || { printf 'setup failure did not retain the previous binary\n' >&2; exit 1; }
# Tilde expansion does not split on spaces or re-expand shell metacharacters in
# HOME (this test's $home has a space), so ~/.local/bin/... is both safe and readable.
grep -F 'To roll back to the previous version: mv ~/.local/bin/codebox.previous ~/.local/bin/codebox' "$temp_root/setup-failure.out" >/dev/null || { printf 'setup failure omitted a usable rollback command\n' >&2; exit 1; }

# Post-setup launch failure: if the 6-step wizard completed setup before the
# agent launch exited non-zero, the installer must NOT claim that setup is
# unfinished.
post_setup_home="$temp_root/post setup home"
mkdir -p "$post_setup_home/.local/bin"
post_setup_binary="$temp_root/post setup fake codebox"
cat > "$post_setup_binary" <<'EOF'
#!/bin/sh
if [ "${1:-}" = version ]; then
	printf 'codebox (Go)\n  version:  9.8.6\n'
	exit 0
fi
if [ "${1:-}" = setup ] && [ "${2:-}" = --check-complete ]; then
	[ -f "$FAKE_SETUP_DONE_MARKER" ]
	exit $?
fi
[ "$#" -eq 0 ] || exit 7
printf done > "$FAKE_SETUP_DONE_MARKER"
exit 1
EOF
chmod +x "$post_setup_binary"
if command -v sha256sum >/dev/null 2>&1; then
	post_setup_expected=$(sha256sum "$post_setup_binary" | awk '{print $1}')
else
	post_setup_expected=$(shasum -a 256 "$post_setup_binary" | awk '{print $1}')
fi
post_setup_sums="$temp_root/post-setup SHA256SUMS"
printf '%s  codebox-darwin-arm64\n%s  codebox-linux-arm64\n%s  %s\n' \
	"$post_setup_expected" "$post_setup_expected" "$post_setup_expected" "$asset" > "$post_setup_sums"
set +e
python3 - "$post_setup_home" "$installer" "$fake_bin" "$asset" "$post_setup_sums" "$release_url" "$post_setup_binary" "$real_mv" "$temp_root/post-setup.exit" <<'PY' > "$temp_root/post-setup.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv, exit_file = sys.argv[1:10]
env = {
    "HOME": home, "PATH": f"{fake_bin}:{home}/.local/bin:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_DONE_MARKER": os.path.join(home, "setup-done"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
deadline = time.time() + 10
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.3)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    else:
        wpid, status = os.waitpid(pid, os.WNOHANG)
        if wpid == pid:
            with open(exit_file, "w") as f:
                f.write(str(os.waitstatus_to_exitcode(status)))
            break
if not os.path.exists(exit_file):
    _, status = os.waitpid(pid, 0)
    with open(exit_file, "w") as f:
        f.write(str(os.waitstatus_to_exitcode(status)))
sys.stdout.write(out.decode("utf-8", "replace"))
PY
set -e
[ "$(cat "$temp_root/post-setup.exit")" -eq 1 ] || { printf 'post-setup launch failure returned unexpected exit code %s\n' "$(cat "$temp_root/post-setup.exit")" >&2; exit 1; }
grep -F 'codebox is installed and configured, but startup failed.' "$temp_root/post-setup.out" >/dev/null || { printf 'post-setup launch failure did not report completed setup\n' >&2; cat "$temp_root/post-setup.out" >&2; exit 1; }
grep -F 'Relaunch it anytime: ~/.local/bin/codebox' "$temp_root/post-setup.out" >/dev/null || { printf 'post-setup launch failure omitted relaunch command\n' >&2; cat "$temp_root/post-setup.out" >&2; exit 1; }
if grep -F 'setup is not complete' "$temp_root/post-setup.out" >/dev/null; then
	printf 'post-setup launch failure falsely claimed setup was unfinished\n' >&2
	exit 1
fi

# No interactive terminal: the installer must NOT edit a shell profile file on
# its own, must say how to get PATH in the current shell, and must NOT launch
# interactive codebox (which requires a TTY); instead it prints next-step guidance.
if command -v setsid >/dev/null 2>&1; then
	detached_home="$temp_root/detached home"
	mkdir -p "$detached_home"
	: > "$temp_root/detached-urls"
	rm -f "$temp_root/detached-setup-called"
	set +e
	setsid env FAKE_OS=Linux FAKE_ARCH=x86_64 FAKE_ASSET=$asset FAKE_BINARY="$fake_binary" \
		FAKE_SUMS="$good_sums" FAKE_URL_LOG="$temp_root/detached-urls" \
		FAKE_RELEASE_URL="$release_url" FAKE_SETUP_LOG="$temp_root/detached-setup-called" \
		FAKE_TARGET="$detached_home/.local/bin/codebox" REAL_MV="$real_mv" \
		SHELL=/bin/zsh HOME="$detached_home" PATH="$fake_bin:$PATH" \
		"$installer" > "$temp_root/detached.out" 2>&1 < /dev/null
	detached_status=$?
	set -e
	[ "$detached_status" -eq 0 ] || { printf 'headless install did not complete (exit %s)\n' "$detached_status" >&2; exit 1; }
	[ ! -e "$temp_root/detached-setup-called" ] || { printf 'headless install unexpectedly launched interactive codebox\n' >&2; exit 1; }
	for profile in .zshenv .bash_profile .profile .zprofile .bashrc; do
		[ ! -e "$detached_home/$profile" ] || { printf 'headless install edited ~/%s without asking\n' "$profile" >&2; exit 1; }
	done
	grep -F 'will not be found in a new terminal' "$temp_root/detached.out" >/dev/null || { printf 'headless install did not warn about PATH\n' >&2; exit 1; }
	grep -F 'export PATH="$HOME/.local/bin:$PATH"' "$temp_root/detached.out" >/dev/null || { printf 'headless install did not print the PATH line\n' >&2; exit 1; }
	grep -F 'Open a terminal in a project directory and run:' "$temp_root/detached.out" >/dev/null || { printf 'headless install did not print project launch guidance\n' >&2; exit 1; }
fi

	# Linux never targets a login file: a new terminal there is a non-login
	# bash, which reads only ~/.bashrc. A ~/.profile present alongside must be
	# left alone (and no ~/.bash_profile may be created to shadow it).
	bash_home="$temp_root/bash home"
	mkdir -p "$bash_home"
	printf 'export EDITOR=vi\n' > "$bash_home/.profile"
	# No terminal means nothing is written, so drive the interactive path
	# through a pty: that is where the prompt names the target file.
	python3 - "$bash_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/bash-profile.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/bin/bash", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")  # accept the PATH change
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Starting setup" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	grep -F 'Add the following line to ~/.bashrc?' "$temp_root/bash-profile.out" >/dev/null || { printf 'linux bash must target ~/.bashrc even when ~/.profile exists\n' >&2; exit 1; }
	[ ! -e "$bash_home/.bash_profile" ] || { printf 'installer created a shadowing ~/.bash_profile\n' >&2; exit 1; }
	grep -F 'export PATH="$HOME/.local/bin:$PATH"' "$bash_home/.bashrc" >/dev/null || { printf 'PATH line not written to ~/.bashrc\n' >&2; exit 1; }
	grep -F 'export EDITOR=vi' "$bash_home/.profile" >/dev/null || { printf 'existing ~/.profile content was destroyed\n' >&2; exit 1; }

	# Empty SHELL: unknown, must fall back to ~/.profile, not ~/.zshenv.
	empty_home="$temp_root/empty shell home"
	mkdir -p "$empty_home"
	python3 - "$empty_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/empty-shell.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Starting setup" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	# An unknown shell gets the line to run, not a profile edit: there is no
	# startup file we can be sure it reads, and claiming one was edited would be
	# false for fish/nushell and for anything unrecognized.
	grep -F 'For this terminal, run:' "$temp_root/empty-shell.out" >/dev/null || { printf 'an unknown SHELL must get the line to run\n' >&2; exit 1; }
	grep -F 'Add the following line to' "$temp_root/empty-shell.out" >/dev/null && { printf 'an unknown SHELL must not be offered a profile edit\n' >&2; exit 1; }
	[ ! -e "$empty_home/.zshenv" ] || { printf 'empty SHELL must not be treated as zsh\n' >&2; exit 1; }
	[ ! -e "$empty_home/.profile" ] || { printf 'an unknown SHELL must not have a profile edited\n' >&2; exit 1; }

	# fish does not read ~/.profile, and a POSIX `export` means nothing to it:
	# offering to edit that file would report a change with no effect.
	fish_home="$temp_root/fish home"
	mkdir -p "$fish_home"
	python3 - "$fish_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/fish.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/usr/bin/fish", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Starting setup" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	grep -F 'Add the following line to' "$temp_root/fish.out" >/dev/null && { printf 'fish must not be offered a POSIX profile edit\n' >&2; exit 1; }
	[ ! -e "$fish_home/.profile" ] || { printf 'fish must not have ~/.profile edited\n' >&2; exit 1; }

	# A HOME containing shell metacharacters must not break the printed
	# recovery commands: they reference "$HOME" literally rather than inlining
	# the expanded path.
	meta_home="$temp_root/met a\${x} home"
	mkdir -p "$meta_home"
	: > "$meta_home/.zshenv"
	python3 - "$meta_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/meta.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"),
    "FAKE_SETUP_EXIT": "1", "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Resume" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	if grep -qF "$meta_home" "$temp_root/meta.out"; then
		printf 'the expanded HOME leaked into a printed recovery command\n' >&2; exit 1
	fi

	# An unwritable profile must not fail the install before the wizard runs:
	# the PATH edit is a convenience, the binary is already in place.
	# A directory in place of the profile file fails the append for any uid
	# (a chmod 0444 file does not stop root).
	ro_home="$temp_root/readonly home"
	mkdir -p "$ro_home/.zshenv"
	python3 - "$ro_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/readonly.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
setup_log = os.path.join(home, "setup-called")
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": setup_log,
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")
deadline = time.time() + 8
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    # This block asserts that setup RAN, so the banner is not a completion
    # signal: it is printed before setup is exec'd. The marker the fake setup
    # writes is the condition the assertions depend on; the deadline above
    # stays as the backstop.
    if os.path.exists(setup_log): break
# The assertions grep the captured output, so the marker alone is not enough:
# bytes printed before it (the profile warning, the banner) can still be
# sitting unread in the pty buffer. Drain until the pty goes quiet.
quiet_deadline = time.time() + 2
while time.time() < quiet_deadline:
    r, _, _ = select.select([fd], [], [], 0.2)
    if not r: break
    try: chunk = os.read(fd, 4096)
    except OSError: break
    if not chunk: break
    out += chunk
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	# The banner is still worth asserting: it is what the user sees. It just
	# cannot double as a completion signal, since it precedes setup.
	grep -F 'Starting setup' "$temp_root/readonly.out" >/dev/null || { printf 'setup launch line missing\n' >&2; exit 1; }
	grep -F 'Could not update ~/.zshenv.' "$temp_root/readonly.out" >/dev/null || { printf 'an unwritable profile must be reported, not fatal\n' >&2; exit 1; }
	[ -e "$ro_home/setup-called" ] || { printf 'an unwritable profile must not prevent the wizard from running\n' >&2; exit 1; }

	# A `codebox.previous` directory would swallow the backup silently.
	prev_home="$temp_root/prev home"
	mkdir -p "$prev_home/.local/bin/codebox.previous"
	env FAKE_OS=Linux FAKE_ARCH=x86_64 FAKE_ASSET=$asset FAKE_BINARY="$fake_binary" \
		FAKE_SUMS="$good_sums" FAKE_URL_LOG="$temp_root/prev-urls" \
		FAKE_RELEASE_URL="$release_url" FAKE_SETUP_LOG="$prev_home/setup-called" \
		FAKE_TARGET="$prev_home/.local/bin/codebox" REAL_MV="$real_mv" \
		HOME="$prev_home" PATH="$fake_bin:$PATH" \
		"$installer" > "$temp_root/prev.out" 2>&1 || true
	grep -F 'is not a regular file' "$temp_root/prev.out" >/dev/null || { printf 'a non-regular backup path must be refused\n' >&2; exit 1; }
	[ ! -e "$prev_home/.local/bin/codebox.previous/codebox.previous" ] || { printf 'the backup was moved inside a directory\n' >&2; exit 1; }

	# Ctrl-C during setup: the signal must reach the wizard AND the wrapper must
	# still print the recovery guidance. Guarding the wrapper by IGNORING SIGINT
	# would look like it works here but would silently make the wizard
	# uninterruptible, because an ignored signal disposition is inherited
	# across exec.
	sig_home="$temp_root/sig home"
	mkdir -p "$sig_home"
	cat > "$temp_root/sig-setup" <<'EOS'
#!/bin/sh
if [ "${1:-}" = setup ] && [ "${2:-}" = --check-complete ]; then
	exit 1
fi
[ "$#" -eq 0 ] || exit 7
printf called > "$FAKE_SETUP_LOG"
printf 'wizard started\n'
sleep 20
EOS
	chmod +x "$temp_root/sig-setup"
	sha256sum "$temp_root/sig-setup" | awk '{print $1"  codebox-linux-x64"}' > "$temp_root/sig-sums"
	fake_state="$temp_root/sig-bin"
	rm -rf "$fake_state"; mkdir -p "$fake_state"
	cat > "$fake_state/uname" <<'EOS'
#!/bin/sh
case "$1" in -s) echo Linux;; -m) echo x86_64;; *) exit 2;; esac
EOS
	cat > "$fake_state/curl" <<'EOS'
#!/bin/sh
out=''; url=''
while [ $# -gt 0 ]; do case "$1" in -o|--output) out=$2; shift 2;; -w|--write-out) shift 2;; -*) shift;; *) url=$1; shift;; esac; done
case "$url" in
	*/releases/latest) printf '%s' "$FAKE_RELEASE_URL";;
	*/SHA256SUMS) cp "$FAKE_SUMS" "$out";;
	*/"$FAKE_ASSET") cp "$FAKE_BINARY" "$out";;
	*) exit 22;;
esac
EOS
	chmod +x "$fake_state/uname" "$fake_state/curl"
	python3 - "$temp_root" "$installer" "$sig_home" "$fake_state" "$real_mv" <<'PY' > "$temp_root/sig.out" 2>&1
import os, pty, sys, time, select, signal
root, installer, home, fake_state, real_mv = sys.argv[1:6]
env = {
    "HOME": home, "PATH": f"{fake_state}:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": "codebox-linux-x64",
    "FAKE_BINARY": os.path.join(root, "sig-setup"), "FAKE_SUMS": os.path.join(root, "sig-sums"),
    "FAKE_URL_LOG": os.path.join(root, "sig-urls"),
    "FAKE_RELEASE_URL": "https://github.com/etalab-ia/codebox/releases/tag/codebox-v9.8.7",
    "FAKE_SETUP_LOG": os.path.join(root, "sig-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
time.sleep(1.5)
os.write(fd, b"\n")          # accept the PATH prompt
time.sleep(2.0)              # let the wizard start
os.killpg(os.getpgid(pid), signal.SIGINT)   # what a terminal Ctrl-C sends
out = b""
deadline = time.time() + 10
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	grep -F 'wizard started' "$temp_root/sig.out" >/dev/null || { printf 'the wizard never started\n' >&2; exit 1; }
	grep -F 'Setup was interrupted.' "$temp_root/sig.out" >/dev/null || { printf 'an interrupted setup must reach the recovery block\n' >&2; exit 1; }
	grep -F 'Resume anytime: ~/.local/bin/codebox' "$temp_root/sig.out" >/dev/null || { printf 'an interrupted setup must print the resume command\n' >&2; exit 1; }
	if grep -F 'codebox setup' "$temp_root/sig.out" >/dev/null; then
		printf 'an interrupted setup must not point back to legacy setup\n' >&2
		exit 1
	fi

	# Linux bash with an existing ~/.bashrc: a new terminal there is a
	# non-login shell, which reads ~/.bashrc and neither ~/.bash_profile nor
	# ~/.profile. Targeting the login files would leave codebox unavailable
	# until the user logged out and back in.
	rc_home="$temp_root/rc home"
	mkdir -p "$rc_home"
	printf 'export EDITOR=vi\n' > "$rc_home/.bashrc"
	python3 - "$rc_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/bashrc.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/bin/bash", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Starting setup" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	grep -F 'Add the following line to ~/.bashrc?' "$temp_root/bashrc.out" >/dev/null || { printf 'linux bash must target ~/.bashrc\n' >&2; exit 1; }
	[ ! -e "$rc_home/.bash_profile" ] || { printf 'installer created a shadowing ~/.bash_profile on linux\n' >&2; exit 1; }
	grep -F 'export PATH="$HOME/.local/bin:$PATH"' "$rc_home/.bashrc" >/dev/null || { printf 'PATH line not written to ~/.bashrc\n' >&2; exit 1; }
	grep -F 'export EDITOR=vi' "$rc_home/.bashrc" >/dev/null || { printf 'existing ~/.bashrc content was destroyed\n' >&2; exit 1; }

	# macOS bash with no ~/.bash_profile: a login shell falls back to
	# ~/.profile, so that existing file is the one to extend. Creating a
	# ~/.bash_profile would shadow it and hide whatever it initialises.
	mac_home="$temp_root/mac home"
	mkdir -p "$mac_home"
	printf 'export EDITOR=vi\n' > "$mac_home/.profile"
	# The darwin leg downloads the darwin asset, so the fake curl must be
	# offered that name rather than the linux one.
	python3 - "$mac_home" "$installer" "$fake_bin" 'codebox-darwin-arm64' "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/mac-bash.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/bin/bash", "TERM": "xterm",
    "FAKE_OS": "Darwin", "FAKE_ARCH": "arm64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Starting setup" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	grep -F 'Add the following line to ~/.profile?' "$temp_root/mac-bash.out" >/dev/null || { printf 'macos bash must extend an existing ~/.profile\n' >&2; exit 1; }
	[ ! -e "$mac_home/.bash_profile" ] || { printf 'installer shadowed ~/.profile with a new ~/.bash_profile\n' >&2; exit 1; }
	grep -F 'export PATH="$HOME/.local/bin:$PATH"' "$mac_home/.profile" >/dev/null || { printf 'PATH line not written to ~/.profile on macos\n' >&2; exit 1; }

	# A read that fails at the PATH prompt (Ctrl-D) is a refusal, never an
	# implicit "yes": closing stdin without answering must not edit a profile.
	ctrl_home="$temp_root/ctrl-d home"
	mkdir -p "$ctrl_home"
	printf 'export EDITOR=vi\n' > "$ctrl_home/.profile"
	python3 - "$ctrl_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/ctrl-d.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
# Ctrl-D on an empty line: the pending read returns EOF, not an empty answer.
os.write(fd, b"\x04")
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Starting setup" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	[ ! -e "$ctrl_home/.zshenv" ] || { printf 'a failed prompt read must not edit the profile\n' >&2; exit 1; }
	grep -F 'Could not read response' "$temp_root/ctrl-d.out" >/dev/null || { printf 'a failed prompt read must be reported as a refusal\n' >&2; exit 1; }

	# Re-running the installer from the same terminal (where PATH is still
	# unchanged) must not append the stanza a second time: every new shell
	# would otherwise prepend ~/.local/bin once per install.
	dup_home="$temp_root/dup home"
	mkdir -p "$dup_home"
	printf '\n# codebox\nexport PATH="$HOME/.local/bin:$PATH"\n' > "$dup_home/.zshenv"
	python3 - "$dup_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/dup.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Starting setup" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	count=$(grep -c 'local/bin' "$dup_home/.zshenv" || true)
	[ "$count" -eq 1 ] || { printf 'installer appended the PATH line again (count=%s)\n' "$count" >&2; exit 1; }
	grep -F 'The line is already present in ~/.zshenv.' "$temp_root/dup.out" >/dev/null || { printf 'installer did not report the already-present line\n' >&2; exit 1; }

	# A profile that merely MENTIONS codebox (an alias, a comment) must not be
	# mistaken for one that already exports the PATH: the exact line decides.
	mention_home="$temp_root/mention home"
	mkdir -p "$mention_home"
	printf "alias jc='codebox'\n# codebox notes\n" > "$mention_home/.zshenv"
	python3 - "$mention_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/mention.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Starting setup" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	grep -qxF 'export PATH="$HOME/.local/bin:$PATH"' "$mention_home/.zshenv" || { printf 'a mere mention of codebox must not suppress the PATH line\n' >&2; exit 1; }
	grep -F 'Added the line to ~/.zshenv.' "$temp_root/mention.out" >/dev/null || { printf 'installer did not report adding the line\n' >&2; exit 1; }

	# Conversely, the exact export present WITHOUT the marker must not be
	# duplicated either.
	exact_home="$temp_root/exact home"
	mkdir -p "$exact_home"
	printf 'export PATH="$HOME/.local/bin:$PATH"\n' > "$exact_home/.zshenv"
	python3 - "$exact_home" "$installer" "$fake_bin" "$asset" "$good_sums" "$release_url" "$fake_binary" "$real_mv" <<'PY' > "$temp_root/exact.out" 2>&1
import os, pty, sys, time, select
home, installer, fake_bin, asset, sums, relurl, binary, real_mv = sys.argv[1:9]
env = {
    "HOME": home, "PATH": f"{fake_bin}:/usr/bin:/bin", "SHELL": "/bin/zsh", "TERM": "xterm",
    "FAKE_OS": "Linux", "FAKE_ARCH": "x86_64", "FAKE_ASSET": asset, "FAKE_BINARY": binary,
    "FAKE_SUMS": sums, "FAKE_URL_LOG": os.path.join(home, "urls"),
    "FAKE_RELEASE_URL": relurl, "FAKE_SETUP_LOG": os.path.join(home, "setup-called"),
    "FAKE_TARGET": os.path.join(home, ".local/bin/codebox"), "REAL_MV": real_mv,
}
pid, fd = pty.fork()
if pid == 0:
    os.execve("/bin/sh", ["sh", installer], env)
out = b""
time.sleep(1.2)
os.write(fd, b"\n")
deadline = time.time() + 6
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.4)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk
    if b"Starting setup" in out: break
sys.stdout.write(out.decode("utf-8", "replace"))
PY
	exact_count=$(grep -cxF 'export PATH="$HOME/.local/bin:$PATH"' "$exact_home/.zshenv" || true)
	[ "$exact_count" -eq 1 ] || { printf 'an exact export line must not be duplicated (count=%s)\n' "$exact_count" >&2; exit 1; }
# The resume command must name the installed binary by absolute path: the
# invoking shell may not have ~/.local/bin on PATH (the very case handled
# above), so a bare `codebox setup` would be a command not found.
# Quoted, so the line survives a HOME containing spaces (this test's $home has
# one); a bare absolute path would split at the space when pasted.
# Tilde expansion (~/.local/bin/codebox) is immune to spaces and shell
# metacharacters in HOME while staying readable when printed for the user.
grep -F 'Resume anytime: ~/.local/bin/codebox' "$temp_root/setup-failure.out" >/dev/null || { printf 'setup failure omitted a resolvable resume command\n' >&2; exit 1; }
if grep -F 'codebox setup' "$temp_root/setup-failure.out" >/dev/null; then
	printf 'setup failure must not point back to legacy setup\n' >&2
	exit 1
fi
grep -F 'codebox is installed, but setup is not complete.' "$temp_root/setup-failure.out" >/dev/null || { printf 'setup failure message is not in English\n' >&2; exit 1; }

unsupported_home="$temp_root/unsupported"
mkdir -p "$unsupported_home"
: > "$temp_root/unsupported-urls"
if env FAKE_OS=Darwin FAKE_ARCH=x86_64 FAKE_ASSET=$asset FAKE_BINARY="$fake_binary" \
	FAKE_SUMS="$good_sums" FAKE_URL_LOG="$temp_root/unsupported-urls" \
	FAKE_RELEASE_URL="$release_url" FAKE_SETUP_LOG="$temp_root/setup-called" \
	FAKE_TARGET="$unsupported_home/codebox" REAL_MV="$real_mv" \
	HOME="$unsupported_home" PATH="$fake_bin:$PATH" \
	"$installer" > "$temp_root/unsupported.out" 2>&1; then
	printf 'unsupported macOS Intel target unexpectedly succeeded\n' >&2
	exit 1
fi
[ ! -s "$temp_root/unsupported-urls" ] || { printf 'unsupported target performed network requests\n' >&2; exit 1; }

blocked_home="$temp_root/home with blocked bin"
mkdir -p "$blocked_home/.local"
printf 'not a directory\n' > "$blocked_home/.local/bin"
: > "$temp_root/blocked-urls"
if env FAKE_OS=Linux FAKE_ARCH=x86_64 FAKE_ASSET=$asset FAKE_BINARY="$fake_binary" \
	FAKE_SUMS="$good_sums" FAKE_URL_LOG="$temp_root/blocked-urls" \
	FAKE_RELEASE_URL="$release_url" FAKE_SETUP_LOG="$temp_root/setup-called" \
	FAKE_TARGET="$blocked_home/.local/bin/codebox" REAL_MV="$real_mv" \
	HOME="$blocked_home" PATH="$fake_bin:$PATH" \
	"$installer" > "$temp_root/blocked.out" 2>&1; then
	printf 'an unusable installation directory unexpectedly succeeded\n' >&2
	exit 1
fi
[ ! -s "$temp_root/blocked-urls" ] || { printf 'permission failure performed network requests\n' >&2; exit 1; }

# install.ps1 declares `#Requires -Version 5.1`: Windows PowerShell 5.1 decodes
# a BOM-less file with the ANSI code page, so the file must stay UTF-8 WITH a
# BOM. This check runs on every POSIX host, unlike the PowerShell suite, which
# needs pwsh.
installer_ps1="$repo_root/scripts/install.ps1"
bom=$(od -An -tx1 -N 3 "$installer_ps1" | tr -d ' \n')
[ "$bom" = 'efbbbf' ] || { printf 'install.ps1 must be saved as UTF-8 with a BOM (found %s)\n' "$bom" >&2; exit 1; }
# The BOM must sit ahead of the directive on the very first line: PowerShell
# only honors #Requires at the top of the file.
requires_hex=$(printf '%s' '#Requires -Version 5.1' | od -An -tx1 | tr -d ' \n')
first_directive=$(od -An -tx1 -j 3 -N 22 "$installer_ps1" | tr -d ' \n')
[ "$first_directive" = "$requires_hex" ] || { printf 'install.ps1 must start with the BOM then #Requires -Version 5.1\n' >&2; exit 1; }
grep -q 'try again in a few minutes' "$installer_ps1" || { printf 'install.ps1 missing-asset retry hint is not in English\n' >&2; exit 1; }
grep -q 'codebox installer:' "$installer_ps1" || { printf 'install.ps1 error prefix is not in English\n' >&2; exit 1; }
if grep -Eq 'installateur codebox :|réessayez dans quelques minutes' "$installer_ps1"; then
	printf 'install.ps1 still contains French user-facing strings\n' >&2
	exit 1
fi

printf 'POSIX installer checks passed\n'
