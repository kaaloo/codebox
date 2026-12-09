#!/bin/sh
# pi-guest-prep: prepares a Microsandbox guest for the Pi harness (#176).
#
# The guest image is a generic Alpine base with the managed toolchain; unlike
# the OpenCode image it ships no agent CLI, so the pinned Pi release is
# installed from npm here. The version comes from the sandbox environment
# (CODEBOX_PI_VERSION): the guest never invents one.
set -eu

if [ ! -f /var/lib/codebox/toolchain-ready ]; then
  printf '%s\n' 'codebox : installation des paquets système avec apk…'
  apk add --no-cache bash build-base ca-certificates curl git nodejs npm procps python3 py3-pip
  mkdir -p /var/lib/codebox
  touch /var/lib/codebox/toolchain-ready
fi

# A private prefix keeps the managed install separate from anything a user's
# own template might ship under the default npm prefix.
if [ "$(pi --version 2>&1 || true)" != "${CODEBOX_PI_VERSION}" ]; then
  printf '%s\n' "codebox : installation de Pi ${CODEBOX_PI_VERSION} avec npm…"
  npm install --global --prefix /opt/codebox/pi --ignore-scripts "@earendil-works/pi-coding-agent@${CODEBOX_PI_VERSION}"
  ln -sf /opt/codebox/pi/bin/pi /usr/local/bin/pi
fi
test "$(pi --version 2>&1)" = "${CODEBOX_PI_VERSION}"

# The managed configuration is non-secret and travels through the sandbox
# environment, which the runtime keeps separate from the provider key: the key
# stays a network-proxy secret and only ever reaches its approved provider host.
if [ -z "${HOME:-}" ]; then
  echo "pi-guest-prep : la variable HOME n'est pas définie dans la sandbox" >&2
  exit 1
fi
if [ -z "${CODEBOX_PI_MODELS_JSON:-}" ] || [ -z "${CODEBOX_PI_SETTINGS_JSON:-}" ] || [ -z "${CODEBOX_PI_MCP_JSON:-}" ]; then
  echo "pi-guest-prep : la configuration Pi gérée est absente de l'environnement de la sandbox" >&2
  exit 1
fi
printf '%s\n' 'codebox : écriture de la configuration Pi…'
mkdir -p "$HOME/.pi/agent"
printf '%s\n' "${CODEBOX_PI_MODELS_JSON}" > "$HOME/.pi/agent/models.json"
printf '%s\n' "${CODEBOX_PI_SETTINGS_JSON}" > "$HOME/.pi/agent/settings.json"
printf '%s\n' "${CODEBOX_PI_MCP_JSON}" > "$HOME/.pi/agent/mcp.json"
chmod 600 "$HOME/.pi/agent/models.json" "$HOME/.pi/agent/settings.json" "$HOME/.pi/agent/mcp.json"

# The readiness marker is written last, and only once the configuration files
# (models, settings and MCP) are on disk: the probe requires it, so a guest
# whose configuration is still being written is never reported ready. Its
# content is the fingerprint of what was written, which is compared against the
# configuration the host is sending.
if [ -z "${CODEBOX_PI_CONFIG_FINGERPRINT:-}" ]; then
  echo "pi-guest-prep : le hash de la configuration Pi gérée est absent de l'environnement de la sandbox" >&2
  exit 1
fi
pi_config_marker=/var/lib/codebox/pi-config-ready
printf '%s\n' "$CODEBOX_PI_CONFIG_FINGERPRINT" > "${pi_config_marker}.tmp"
mv "${pi_config_marker}.tmp" "$pi_config_marker"

# The identity configured by the global setup (P11) reaches the guest through
# the sandbox environment; these defaults keep an unconfigured machine usable.
git config --global user.name "${CODEBOX_GIT_NAME:-Codebox Agent}"
git config --global user.email "${CODEBOX_GIT_EMAIL:-codebox@noreply.localhost}"
git config --global --add safe.directory '*'
