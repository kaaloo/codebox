---
name: qualify-microsandbox
description: Run the dual-pass native Microsandbox microVM qualification protocol (darwin-arm64 native + linux-arm64 via msb --nested-virt with verified /dev/kvm), record commit-scoped redacted evidence, and verify retired agent-vm fail-closed checks. Use whenever qualifying a codebox release or runtime change on Apple Silicon.
---

# Qualify Microsandbox (Dual-Pass Protocol)

Use this skill when running native Microsandbox microVM qualification for `codebox` against `docs/qualification-beta.md` on an Apple Silicon host (M3+ / macOS 15+ with `Hypervisor.framework` nesting support).

## Preflight Invariants

1. **Verify CLI flags before invoking:** Confirm installed `msb --version`, `msb create --help`, and the candidate `codebox` binary (`version`, `-print-msb-sdk-version`, `plugins --json` — only `microsandbox` must appear under `runtimes`). Never guess flags.
2. **Isolate host state completely:** Use disposable temp directories for `HOME`, `XDG_*`, and `MSB_HOME`; seal the macOS `security` CLI so host Keychain is never touched; use only synthetic non-secret canary markers (`OPENAI_COMPATIBLE_API_KEY=host-canary-not-a-secret`).
3. **macOS `MSB_HOME` path constraints (`msb` 0.8.4+):**
   - Always canonicalize `MSB_HOME` via `pwd -P` (use `/private/tmp/cbq.XXX`, never symlinked `/tmp/...`, which causes `mount workspace_...: Not a directory (os error 20)`).
   - Keep `MSB_HOME` short to stay below macOS's 104-byte Unix domain socket path limit.
4. **Never fabricate pass status:** If `msb --nested-virt=true` fails to boot or `uname -m != aarch64` or `test -r /dev/kvm -a -w /dev/kvm` fails inside the outer Linux sandbox, record Pass B as **UNQUALIFIED (host-blocked)** — never fall back to emulation.

## Reusable Runner

Validate prerequisites and redaction first with `--dry-run`:

```bash
bash apps/codebox/tests/integration/qualification/qualify-dual-pass.sh --dry-run
```

Run both passes and write redacted, commit-scoped evidence (`<os-arch>/<YYYY-MM-DD>-<short-sha>/`):

```bash
bash apps/codebox/tests/integration/qualification/qualify-dual-pass.sh --pass both --save-evidence
```

Use `--pass darwin` or `--pass linux` to run a single pass.

## What Both Passes Verify (`01`–`07`)

1. `01-inventory.txt` — `git rev-parse --short HEAD`, OS/arch/chip/kernel (`uname -a`, `sw_vers` / `test -r /dev/kvm -a -w /dev/kvm`), `codebox version`, `-print-msb-sdk-version`, `codebox plugins --json` (`microsandbox` only).
2. `02-doctor-readonly.txt` — `codebox doctor --runtime microsandbox` with nonexistent `$MSB_HOME` (and `MSB_PATH`/`MSB_LIBKRUNFW_PATH` unset): non-zero exit, zero files created.
3. `03-setup-doctor.txt` — `codebox setup doctor` and `codebox setup doctor --json`: consistent reports and `0` leaked synthetic keys or `.env` canaries.
4. `04-microvm-lifecycle.txt` — `codebox start --runtime microsandbox`, `codebox check --isolation full`, post-install `codebox doctor --runtime microsandbox`, `codebox workspace status`, PTY `codebox shell --runtime microsandbox` confirming isolated `virtiofs` `/workspace` (not a host bind mount), `.env` absent in guest, `opencode` present, zero host writes prior to explicit apply, `codebox workspace export` diff + selective `git apply`, `codebox stop` + `codebox restart` + persistence on PTY reconnect, and `codebox clean`.
5. `05-init-replace.txt` — `codebox init --replace --yes` preserves unmanaged `.codebox/` files and user text outside `<!-- BEGIN CODEBOX MANAGED SKILLS -->` / `<!-- END CODEBOX MANAGED SKILLS -->` in `AGENTS.md`.
6. `06-team-repo.txt` — Cloned versioned team repo: no-op `codebox update`, `codebox start`, `codebox check`, `codebox clean`.
7. `07-retired-agent-vm.txt` — Fail-closed exit `2` with explicit `microsandbox` message and unchanged file SHA-256 (zero silent migration) across:
   - `codebox start --runtime agent-vm`
   - `CODEBOX_RUNTIME=agent-vm codebox start`
   - `.codebox/project.json` with `runtime.id: "agent-vm"` (paired with matching `lock.json`)
   - User `settings.json` (`~/Library/Application Support/codebox/settings.json` on macOS via `os.UserConfigDir()`, `$XDG_CONFIG_HOME/codebox/settings.json` on Linux) with `defaults.runtime.id: "agent-vm"` via `codebox doctor`
   - Removed flag `codebox start --acknowledge-guest-credentials`

## Evidence Hygiene & Cleanup

- Preserve all historical evidence directories; write new runs into commit-scoped `<os-arch>/<YYYY-MM-DD>-<short-sha>/` subdirectories and cross-reference them in `<os-arch>/README.md`.
- Explicitly note the outer `msb --nested-virt` host context in `linux-arm64/README.md`.
- Confirm zero leaks of local usernames, hostnames, host paths, host DNS IPs, or synthetic canary/key values (`grep` audit + `pre-commit run gitleaks`).
- Confirm all inner microVMs, the outer `msb` sandbox, and all `/private/tmp/cbq.*` temp directories are deleted. Never commit directly to `main`.
