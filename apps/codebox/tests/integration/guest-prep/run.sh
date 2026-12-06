#!/bin/sh
# Containerized integration suite for Microsandbox guest preparation scripts
# (guest-prep.sh, pi-guest-prep.sh, browser-guest-nss-trust.sh) and the pinned
# Pi harness contract. Runs inside Docker using the exact pinned OCI guest
# images declared by codebox — no KVM or libkrun required.
set -eu

HERE=$(CDPATH='' cd "$(dirname "$0")" && pwd)
APPS_CODEBOX=$(CDPATH='' cd "$HERE/../../.." && pwd)
LAB=$(mktemp -d "${TMPDIR:-/tmp}/codebox-guest-prep-XXXXXX")
trap 'rm -rf "$LAB"' EXIT

if ! command -v docker >/dev/null 2>&1; then
	printf 'docker is required for guest-prep containerized integration tests\n' >&2
	exit 2
fi
if ! docker info >/dev/null 2>&1; then
	printf 'docker daemon is not reachable\n' >&2
	exit 2
fi

(cd "$APPS_CODEBOX" && go run ./tests/integration/guest-prep/configcompose "$LAB")
# shellcheck source=/dev/null
. "$LAB/versions.env"

passes=0
failures=0

run_case() {
	name=$1
	shift
	printf '=== %s ===\n' "$name"
	if "$@"; then
		passes=$((passes + 1))
		printf '  ok  %s\n' "$name"
	else
		failures=$((failures + 1))
		printf 'FAIL  %s\n' "$name" >&2
	fi
}

case_g1_pi_guest_prep() {
	docker run --rm --network=none \
		-v "$LAB:/fixtures:ro" \
		-e CODEBOX_PI_VERSION="$CODEBOX_PI_VERSION" \
		-e CODEBOX_GIT_NAME="Codebox Integration" \
		-e CODEBOX_GIT_EMAIL="integration@example.gouv.fr" \
		--entrypoint /bin/sh \
		"$CODEBOX_GUEST_IMAGE" \
		-eu -c '
			export HOME=/root
			export CODEBOX_PI_MODELS_JSON="$(cat /fixtures/pi-models.json)"
			export CODEBOX_PI_SETTINGS_JSON="$(cat /fixtures/pi-settings.json)"
			export CODEBOX_PI_MCP_JSON="$(cat /fixtures/pi-mcp.json)"
			export CODEBOX_PI_CONFIG_FINGERPRINT="$(cat /fixtures/pi-fingerprint.txt)"

			first_out="$(sh /fixtures/pi-guest-prep.sh)"
			if printf "%s" "$first_out" | grep -E "installation des paquets|installation de Pi" >/dev/null; then
				printf "prebaked pi-guest-prep unexpectedly ran package installs:\n%s\n" "$first_out" >&2
				exit 1
			fi

			test -f /var/lib/codebox/toolchain-ready
			test "$(pi --version 2>&1)" = "$CODEBOX_PI_VERSION"
			pi --help >/dev/null

			for f in models.json settings.json mcp.json; do
				target="$HOME/.pi/agent/$f"
				test -f "$target"
				mode="$(stat -c "%a" "$target")"
				test "$mode" = "600"
			done
			cmp -s "$HOME/.pi/agent/models.json" /fixtures/pi-models.json
			cmp -s "$HOME/.pi/agent/settings.json" /fixtures/pi-settings.json
			cmp -s "$HOME/.pi/agent/mcp.json" /fixtures/pi-mcp.json

			# Managed config must reference the env variable, never embed a secret.
			grep -F "\"\$OPENAI_COMPATIBLE_API_KEY\"" "$HOME/.pi/agent/models.json" >/dev/null

			test -f /var/lib/codebox/pi-config-ready
			test "$(cat /var/lib/codebox/pi-config-ready)" = "$CODEBOX_PI_CONFIG_FINGERPRINT"

			test "$(git config --global user.name)" = "Codebox Integration"
			test "$(git config --global user.email)" = "integration@example.gouv.fr"
			git config --global --get-all safe.directory | grep -Fx "*" >/dev/null

			# Idempotency: a second execution must skip apk/npm installs and keep
			# permissions and markers intact.
			second_out="$(sh /fixtures/pi-guest-prep.sh)"
			if printf "%s" "$second_out" | grep -E "installation des paquets|installation de Pi" >/dev/null; then
				printf "second pi-guest-prep run unexpectedly reinstalled packages:\n%s\n" "$second_out" >&2
				exit 1
			fi
			test "$(stat -c "%a" "$HOME/.pi/agent/models.json")" = "600"
			test "$(cat /var/lib/codebox/pi-config-ready)" = "$CODEBOX_PI_CONFIG_FINGERPRINT"

			# Verify the managed Pi status extension and shared status-core load
			# cleanly against the installed Pi packages inside the guest.
			ext_dir="$HOME/.pi/agent/extensions/codebox-status"
			mkdir -p "$ext_dir"
			cp /fixtures/pi-status-extension.ts /fixtures/status-core.ts "$ext_dir/"
			if [ -d /opt/codebox/pi/node_modules/@earendil-works/pi-tui ]; then
				ln -s /opt/codebox/pi/node_modules "$ext_dir/node_modules"
			elif [ -d /opt/codebox/pi/lib/node_modules/@earendil-works/pi-coding-agent/node_modules/@earendil-works/pi-tui ]; then
				ln -s /opt/codebox/pi/lib/node_modules/@earendil-works/pi-coding-agent/node_modules "$ext_dir/node_modules"
			elif [ -d /opt/codebox/pi/lib/node_modules/@earendil-works/pi-tui ]; then
				ln -s /opt/codebox/pi/lib/node_modules "$ext_dir/node_modules"
			fi
			node --experimental-strip-types -e "
				Promise.all([
					import(\"file://$ext_dir/status-core.ts\"),
					import(\"file://$ext_dir/pi-status-extension.ts\"),
				]).then(([core, ext]) => {
					if (typeof core.buildStatusLines !== \"function\") throw new Error(\"missing buildStatusLines\");
					if (typeof core.summarizePiBranch !== \"function\") throw new Error(\"missing summarizePiBranch\");
					if (typeof ext.default !== \"function\") throw new Error(\"missing default extension factory\");
				});
			"

			# Surface missing companion tools (e.g. fd, tracked in #566) cleanly in logs.
			if command -v fd >/dev/null 2>&1; then
				printf "  note: guest companion tool fd is present (%s)\n" "$(command -v fd)"
			else
				printf "  note: guest companion tool fd is absent from base image (tracked in #566)\n"
			fi
		'
}

case_g2_pi_guest_prep_fail_closed() {
	docker run --rm --network=none \
		-v "$LAB:/fixtures:ro" \
		-e CODEBOX_PI_VERSION="$CODEBOX_PI_VERSION" \
		--entrypoint /bin/sh \
		"$CODEBOX_GUEST_IMAGE" \
		-eu -c '
			# Pre-seed toolchain marker and version stub so negative config checks
			# execute fast without hitting apk or npm.
			mkdir -p /var/lib/codebox /usr/local/bin
			touch /var/lib/codebox/toolchain-ready
			rm -f /usr/local/bin/pi
			cat > /usr/local/bin/pi <<EOF
#!/bin/sh
printf "%s\n" "$CODEBOX_PI_VERSION"
EOF
			chmod +x /usr/local/bin/pi

			# 1. Missing managed config JSON must fail closed without writing marker.
			if out="$(HOME=/root sh /fixtures/pi-guest-prep.sh 2>&1)"; then
				printf "expected failure when CODEBOX_PI_*_JSON are missing\n" >&2
				exit 1
			fi
			printf "%s" "$out" | grep -F "pi-guest-prep : la configuration Pi gérée est absente" >/dev/null
			test ! -e /var/lib/codebox/pi-config-ready

			# 2. Missing fingerprint must fail closed without writing marker.
			if out="$(HOME=/root CODEBOX_PI_MODELS_JSON="{}" CODEBOX_PI_SETTINGS_JSON="{}" CODEBOX_PI_MCP_JSON="{}" sh /fixtures/pi-guest-prep.sh 2>&1)"; then
				printf "expected failure when CODEBOX_PI_CONFIG_FINGERPRINT is missing\n" >&2
				exit 1
			fi
			printf "%s" "$out" | grep -F "pi-guest-prep : le hash de la configuration Pi gérée est absent" >/dev/null
			test ! -e /var/lib/codebox/pi-config-ready

			# 3. Empty HOME must fail closed without writing marker.
			if out="$(HOME="" CODEBOX_PI_MODELS_JSON="{}" CODEBOX_PI_SETTINGS_JSON="{}" CODEBOX_PI_MCP_JSON="{}" CODEBOX_PI_CONFIG_FINGERPRINT="abc" sh /fixtures/pi-guest-prep.sh 2>&1)"; then
				printf "expected failure when HOME is empty\n" >&2
				exit 1
			fi
			printf "%s" "$out" | grep -F "pi-guest-prep : la variable HOME n'\''est pas définie" >/dev/null
			test ! -e /var/lib/codebox/pi-config-ready
		'
}

case_g3_opencode_guest_prep() {
	docker run --rm --network=none \
		-v "$LAB:/fixtures:ro" \
		-e CODEBOX_OPENCODE_VERSION="$CODEBOX_OPENCODE_VERSION" \
		-e CODEBOX_GIT_NAME="Codebox Integration" \
		-e CODEBOX_GIT_EMAIL="integration@example.gouv.fr" \
		--entrypoint /bin/sh \
		"$CODEBOX_GUEST_IMAGE" \
		-eu -c '
			first_out="$(sh /fixtures/guest-prep.sh)"
			if printf "%s" "$first_out" | grep -E "installation des paquets|installation d'\''OpenCode" >/dev/null; then
				printf "prebaked guest-prep unexpectedly ran package installs:\n%s\n" "$first_out" >&2
				exit 1
			fi

			test -f /var/lib/codebox/toolchain-ready
			test "$(opencode --version)" = "opencode v${CODEBOX_OPENCODE_VERSION}"
			test -L /usr/local/bin/opencode
			test "$(readlink /usr/local/bin/opencode)" = "/opt/codebox/opencode-prebaked/bin/opencode"
			command -v gh >/dev/null

			test "$(git config --global user.name)" = "Codebox Integration"
			test "$(git config --global user.email)" = "integration@example.gouv.fr"
			git config --global --get-all safe.directory | grep -Fx "*" >/dev/null

			# Idempotency: second run must not reinstall apk packages or npm CLI.
			second_out="$(sh /fixtures/guest-prep.sh)"
			if printf "%s" "$second_out" | grep -E "installation des paquets|installation d'\''OpenCode" >/dev/null; then
				printf "second guest-prep run unexpectedly reinstalled packages:\n%s\n" "$second_out" >&2
				exit 1
			fi
			test "$(opencode --version)" = "opencode v${CODEBOX_OPENCODE_VERSION}"
		'
}

case_g4_browser_nss_trust() {
	docker run --rm --network=none \
		-v "$LAB:/fixtures:ro" \
		--entrypoint /bin/sh \
		"$CODEBOX_BROWSER_IMAGE" \
		-eu -c '
			command -v certutil >/dev/null
			command -v openssl >/dev/null

			work="$(mktemp -d)"
			openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=Synthetic Microsandbox CA" \
				-keyout "$work/ca.key" -out "$work/ca.pem" >/dev/null 2>&1
			openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=Synthetic Host CA 1" \
				-keyout "$work/h1.key" -out "$work/h1.pem" >/dev/null 2>&1
			openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=Synthetic Host CA 2" \
				-keyout "$work/h2.key" -out "$work/h2.pem" >/dev/null 2>&1
			cat "$work/h1.pem" "$work/h2.pem" > "$work/host-cas.pem"

			. /fixtures/browser-guest-nss-trust.sh

			# Missing CA files must be a clean no-op without initializing an empty DB.
			codebox_import_browser_cas "$work/absent-ca.pem" "$work/absent-host.pem" "$work/empty-nssdb"
			test ! -e "$work/empty-nssdb/cert9.db"

			# Importing primary CA + multi-cert host bundle populates cert9.db with C,, trust.
			codebox_import_browser_cas "$work/ca.pem" "$work/host-cas.pem" "$work/nssdb"
			test -f "$work/nssdb/cert9.db"
			listing="$(certutil -d "sql:$work/nssdb" -L)"
			printf "%s\n" "$listing" | grep -E "microsandbox-ca[[:space:]]+C,," >/dev/null
			printf "%s\n" "$listing" | grep -E "microsandbox-host-ca-1[[:space:]]+C,," >/dev/null
			printf "%s\n" "$listing" | grep -E "microsandbox-host-ca-2[[:space:]]+C,," >/dev/null

			# Idempotency / CA rotation: re-importing a rotated CA replaces cleanly.
			openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=Synthetic Microsandbox CA Rotated" \
				-keyout "$work/ca2.key" -out "$work/ca2.pem" >/dev/null 2>&1
			codebox_import_browser_cas "$work/ca2.pem" "$work/host-cas.pem" "$work/nssdb"
			certutil -d "sql:$work/nssdb" -L -n microsandbox-ca | grep -F "Synthetic Microsandbox CA Rotated" >/dev/null
		'
}

case_g5_pi_managed_config_contracts() {
	node - "$LAB" <<'NODE'
const fs = require("node:fs");
const path = require("node:path");
const assert = require("node:assert/strict");

const lab = process.argv[2];
const readJSON = (name) => JSON.parse(fs.readFileSync(path.join(lab, name), "utf8"));

const defaultModels = readJSON("pi-models.json");
assert.ok(defaultModels.providers?.["openai-compatible"], "default Pi models.json must declare openai-compatible provider");
assert.equal(defaultModels.providers["openai-compatible"].api, "openai-completions");
assert.equal(defaultModels.providers["openai-compatible"].apiKey, "$OPENAI_COMPATIBLE_API_KEY");
assert.ok(Array.isArray(defaultModels.providers["openai-compatible"].models) && defaultModels.providers["openai-compatible"].models.length > 0);
assert.ok(
  !defaultModels.providers["openai-compatible"].models.some((m) => /qwen3-coder/i.test(m.id)),
  "unsupported qwen3-coder must stay excluded from managed Pi models.json"
);

const mistralModels = readJSON("pi-models-mistral.json");
assert.ok(mistralModels.providers?.mistral, "Mistral Pi models.json must declare mistral provider");
assert.equal(mistralModels.providers.mistral.apiKey, "$MISTRAL_API_KEY");
assert.equal(mistralModels.providers["openai-compatible"], undefined, "Mistral-only overlay must not include openai-compatible");

const settings = readJSON("pi-settings.json");
assert.equal(settings.enableInstallTelemetry, false, "Pi install telemetry must remain disabled");

const mcp = readJSON("pi-mcp.json");
assert.ok(mcp.mcpServers && mcp.mcpServers["data-gouv"], "managed data-gouv MCP must be present in Pi mcp.json");

const emptyMCP = readJSON("pi-mcp-empty.json");
assert.deepEqual(emptyMCP.mcpServers, {}, "empty MCP selection must produce empty mcpServers object");
NODE
}

case_g6_browser_guest_prep_offline() {
	docker run --rm --network=none \
		-v "$LAB:/fixtures:ro" \
		-e CODEBOX_OPENCODE_VERSION="$CODEBOX_OPENCODE_VERSION" \
		-e CODEBOX_BROWSER_MCP_PACKAGES="$CODEBOX_BROWSER_MCP_PACKAGES" \
		-e CODEBOX_BROWSER_MCP_BINARIES="$CODEBOX_BROWSER_MCP_BINARIES" \
		-e CODEBOX_BROWSER_MCP_FINGERPRINT="browser-offline-fp" \
		-e CODEBOX_GIT_NAME="Codebox Integration" \
		-e CODEBOX_GIT_EMAIL="integration@example.gouv.fr" \
		--entrypoint /bin/sh \
		"$CODEBOX_BROWSER_IMAGE" \
		-eu -c '
			first_out="$(sh /fixtures/browser-guest-prep.sh)"
			if printf "%s" "$first_out" | grep -E "mise à jour des index apt|installation des paquets|téléchargement de Node|installation d'\''OpenCode|installation des MCP navigateur" >/dev/null; then
				printf "prebaked browser-guest-prep unexpectedly ran network installs:\n%s\n" "$first_out" >&2
				exit 1
			fi

			test -f /var/lib/codebox/toolchain-ready
			test "$(cat /var/lib/codebox/browser-mcps-ready)" = "browser-offline-fp"
			test "$(opencode --version)" = "opencode v${CODEBOX_OPENCODE_VERSION}"
			test "$(readlink /usr/local/bin/opencode)" = "/opt/codebox/opencode-prebaked/bin/opencode"
			command -v chromium >/dev/null
			command -v chrome-devtools-mcp >/dev/null
			command -v gh >/dev/null
			test "$(git config --global user.name)" = "Codebox Integration"
			test "$(git config --global user.email)" = "integration@example.gouv.fr"
		'
}

run_case "G1 pi-guest-prep.sh offline end-to-end inside prebaked standard OCI image" case_g1_pi_guest_prep
run_case "G2 pi-guest-prep.sh fail-closed diagnostics offline inside prebaked standard OCI image" case_g2_pi_guest_prep_fail_closed
run_case "G3 guest-prep.sh offline end-to-end inside prebaked standard OCI image" case_g3_opencode_guest_prep
run_case "G4 browser-guest-nss-trust.sh offline inside prebaked browser OCI image" case_g4_browser_nss_trust
run_case "G5 Pi managed configuration JSON contracts" case_g5_pi_managed_config_contracts
run_case "G6 browser-guest-prep.sh offline end-to-end inside prebaked browser OCI image" case_g6_browser_guest_prep_offline

printf '\npasses: %d, failures: %d\n' "$passes" "$failures"
[ "$failures" -eq 0 ]
