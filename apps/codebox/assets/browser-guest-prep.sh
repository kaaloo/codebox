#!/bin/sh
set -eu

toolchain_marker=/var/lib/codebox/toolchain-ready
browser_marker=/var/lib/codebox/browser-mcps-ready
mkdir -p /var/lib/codebox

if [ ! -f "$toolchain_marker" ]; then
  rm -f /etc/apt/sources.list.d/debian.sources
  printf '%s\n' \
    "deb [check-valid-until=no] https://snapshot.debian.org/archive/debian/${CODEBOX_APT_SNAPSHOT} bookworm main" \
    "deb [check-valid-until=no] https://snapshot.debian.org/archive/debian-security/${CODEBOX_APT_SNAPSHOT} bookworm-security main" \
    > /etc/apt/sources.list
  printf '%s\n' 'codebox : mise à jour des index apt…'
  apt-get -o Acquire::Check-Valid-Until=false update
  case "$(uname -m)" in
    x86_64|amd64)
      chromium_package_version=$CODEBOX_CHROMIUM_PACKAGE_VERSION_AMD64
      chromium_version=$CODEBOX_CHROMIUM_VERSION_AMD64
      ;;
    aarch64|arm64)
      chromium_package_version=$CODEBOX_CHROMIUM_PACKAGE_VERSION_ARM64
      chromium_version=$CODEBOX_CHROMIUM_VERSION_ARM64
      ;;
    *)
      echo "Chromium n'est pas qualifié pour $(uname -m)" >&2
      exit 1
      ;;
  esac
  printf '%s\n' 'codebox : installation des paquets système et de Chromium avec apt…'
  apt-get install -y --no-install-recommends \
    ca-certificates curl git libnss3-tools xz-utils \
    "chromium=${chromium_package_version}" \
    "fonts-liberation=${CODEBOX_FONTS_LIBERATION_VERSION}"

  case "$(uname -m)" in
    x86_64|amd64)
      node_arch=x64
      node_sha256=$CODEBOX_NODE_SHA256_AMD64
      ;;
    aarch64|arm64)
      node_arch=arm64
      node_sha256=$CODEBOX_NODE_SHA256_ARM64
      ;;
    *)
      echo "Node.js ${CODEBOX_NODE_VERSION} n'est pas qualifié pour $(uname -m)" >&2
      exit 1
      ;;
  esac
  node_archive="/tmp/node-v${CODEBOX_NODE_VERSION}-linux-${node_arch}.tar.xz"
  printf '%s\n' "codebox : téléchargement de Node.js ${CODEBOX_NODE_VERSION}…"
  curl -fsSL "https://nodejs.org/dist/v${CODEBOX_NODE_VERSION}/node-v${CODEBOX_NODE_VERSION}-linux-${node_arch}.tar.xz" -o "$node_archive"
  printf '%s  %s\n' "$node_sha256" "$node_archive" | sha256sum -c -
  tar -xJf "$node_archive" --strip-components=1 -C /usr/local
  rm -f "$node_archive"

  test "$(node --version)" = "v${CODEBOX_NODE_VERSION}"
  test "$(npm --version)" = "$CODEBOX_NODE_NPM_VERSION"
  test "$(dpkg-query -W -f='${Version}' chromium)" = "$chromium_package_version"
  test "$(dpkg-query -W -f='${Version}' fonts-liberation)" = "$CODEBOX_FONTS_LIBERATION_VERSION"
  test "$(chromium --version | sed 's/^Chromium //; s/ .*//')" = "$chromium_version"

  printf '%s\n' "$CODEBOX_BROWSER_PROFILE" > "${toolchain_marker}.tmp"
  mv "${toolchain_marker}.tmp" "$toolchain_marker"
fi

if [ "$(opencode --version 2>/dev/null || true)" != "opencode v${CODEBOX_OPENCODE_VERSION}" ]; then
  printf '%s\n' "codebox : installation d'OpenCode ${CODEBOX_OPENCODE_VERSION} avec npm…"
  npm install --global --prefix /opt/codebox/opencode "@opencode/cli@${CODEBOX_OPENCODE_VERSION}"
  ln -sf /opt/codebox/opencode/bin/opencode /usr/local/bin/opencode
fi
test "$(opencode --version)" = "opencode v$CODEBOX_OPENCODE_VERSION"

current_fingerprint=
if [ -f "$browser_marker" ]; then
  current_fingerprint=$(cat "$browser_marker")
fi
if [ -n "${CODEBOX_BROWSER_MCP_FINGERPRINT:-}" ] && [ "$current_fingerprint" != "$CODEBOX_BROWSER_MCP_FINGERPRINT" ]; then
  prebaked_list=/var/lib/codebox/prebaked-browser-mcps
  all_prebaked=0
  if [ -f "$prebaked_list" ] && [ -n "${CODEBOX_BROWSER_MCP_PACKAGES:-}" ]; then
    all_prebaked=1
    for package in ${CODEBOX_BROWSER_MCP_PACKAGES:-}; do
      if ! grep -Fxq "$package" "$prebaked_list"; then
        all_prebaked=0
        break
      fi
    done
    if [ "$all_prebaked" -eq 1 ]; then
      for binary in ${CODEBOX_BROWSER_MCP_BINARIES:-}; do
        if ! command -v "$binary" >/dev/null 2>&1; then
          all_prebaked=0
          break
        fi
      done
    fi
  fi
  if [ "$all_prebaked" -ne 1 ]; then
    printf '%s\n' 'codebox : installation des MCP navigateur avec npm…'
    for package in ${CODEBOX_BROWSER_MCP_PACKAGES:-}; do
      npm install --global --prefix /opt/codebox/browser-mcps-npm --ignore-scripts "$package"
    done
    for binary in ${CODEBOX_BROWSER_MCP_BINARIES:-}; do
      if [ -x "/opt/codebox/browser-mcps-npm/bin/$binary" ]; then
        ln -sf "/opt/codebox/browser-mcps-npm/bin/$binary" "/usr/local/bin/$binary"
      fi
    done
  fi
  for binary in ${CODEBOX_BROWSER_MCP_BINARIES:-}; do
    command -v "$binary" >/dev/null
  done
  printf '%s\n' "$CODEBOX_BROWSER_MCP_FINGERPRINT" > "${browser_marker}.tmp"
  mv "${browser_marker}.tmp" "$browser_marker"
fi

git config --global user.name "${CODEBOX_GIT_NAME:-Codebox Agent}"
git config --global user.email "${CODEBOX_GIT_EMAIL:-codebox@noreply.localhost}"
git config --global --add safe.directory '*'
