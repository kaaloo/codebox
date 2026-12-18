# Prebaked browser-MCP Microsandbox guest image for codebox (Chromium + Node + OpenCode + chrome-devtools-mcp + gh).
# Eliminates runtime apt/curl/npm installs at sandbox boot (#549).
FROM debian:bookworm-slim@sha256:3783cc01769c7b2b1b83a5c5ad96c815348e28ed7da68e2e3687004faa906251

ARG APT_SNAPSHOT=20261002T000000Z
ARG CHROMIUM_PACKAGE_VERSION_AMD64="154.0.8037.92-1~deb12u1"
ARG CHROMIUM_PACKAGE_VERSION_ARM64="154.0.8037.57-1~deb12u1"
ARG CHROMIUM_VERSION_AMD64="154.0.8037.92"
ARG CHROMIUM_VERSION_ARM64="154.0.8037.57"
ARG FONTS_LIBERATION_VERSION="1:1.07.4-11"
ARG NODE_VERSION="22.14.0"
ARG NODE_NPM_VERSION="10.9.2"
ARG NODE_SHA256_AMD64="69b09dba5c8dcb05c4e4273a4340db1005abeafe3927efda2bc5b249e80437ec"
ARG NODE_SHA256_ARM64="08bfbf538bad0e8cbb0269f0173cca28d705874a67a22f60b57d99dc99e30050"
ARG OPENCODE_VERSION=2.5.1
ARG OPENCODE_GLIBC_AMD64_SHA512="U0NG5ofVscMnoZoDas9NUfZ+6dDc26Tm1yhBBpcR2LioteLzy4dyKjxYVFTFjS0UinqiKLn0iJfbDzG4XUONjg=="
ARG OPENCODE_GLIBC_ARM64_SHA512="2CZ0V0Fd5be4B1K+eh9B8UISg+LxifXlwsiOMGCCgZswYeqVrPLu7XbXA0+WYk/sAAC6sydUer8YJxoEJJwMpA=="
ARG CHROME_DEVTOOLS_MCP_VERSION="1.10.1"
ARG GH_VERSION=2.100.0
ARG GH_AMD64_SHA256="e4d4bb4498e8d007abe545b6568926793ace1b6447da598294a610018cb164be"
ARG GH_ARM64_SHA256="ea4e7a581a32ccad6cc7923cb1576ac5859ba4b9a16ab22eb8f8a96e78e2e961"

# 1. Bootstrap ca-certificates from the base image's GPG-signed HTTP repositories
#    before switching APT to the HTTPS snapshot.debian.org archive.
RUN set -eu; \
    apt-get update; \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates; \
    rm -f /etc/apt/sources.list.d/debian.sources; \
    printf '%s\n' \
      "deb [check-valid-until=no] https://snapshot.debian.org/archive/debian/${APT_SNAPSHOT} bookworm main" \
      "deb [check-valid-until=no] https://snapshot.debian.org/archive/debian-security/${APT_SNAPSHOT} bookworm-security main" \
      > /etc/apt/sources.list; \
    apt-get -o Acquire::Check-Valid-Until=false update; \
    case "$(uname -m)" in \
      x86_64|amd64) chromium_pkg="$CHROMIUM_PACKAGE_VERSION_AMD64"; chromium_ver="$CHROMIUM_VERSION_AMD64" ;; \
      aarch64|arm64) chromium_pkg="$CHROMIUM_PACKAGE_VERSION_ARM64"; chromium_ver="$CHROMIUM_VERSION_ARM64" ;; \
      *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      curl git libnss3-tools openssl xz-utils \
      "chromium=${chromium_pkg}" \
      "fonts-liberation=${FONTS_LIBERATION_VERSION}"; \
    rm -rf /var/lib/apt/lists/*; \
    test "$(dpkg-query -W -f='${Version}' chromium)" = "$chromium_pkg"; \
    test "$(dpkg-query -W -f='${Version}' fonts-liberation)" = "$FONTS_LIBERATION_VERSION"; \
    test "$(chromium --version | sed 's/^Chromium //; s/ .*//')" = "$chromium_ver"

# 2. SHA-256-verified Node.js binary archive.
RUN set -eu; \
    case "$(uname -m)" in \
      x86_64|amd64) node_arch=x64; node_sha256="$NODE_SHA256_AMD64" ;; \
      aarch64|arm64) node_arch=arm64; node_sha256="$NODE_SHA256_ARM64" ;; \
      *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    archive="/tmp/node-v${NODE_VERSION}-linux-${node_arch}.tar.xz"; \
    curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${node_arch}.tar.xz" -o "$archive"; \
    printf '%s  %s\n' "$node_sha256" "$archive" | sha256sum -c -; \
    tar -xJf "$archive" --strip-components=1 -C /usr/local; \
    rm -f "$archive"; \
    test "$(node --version)" = "v${NODE_VERSION}"; \
    test "$(npm --version)" = "${NODE_NPM_VERSION}"

# 3. Pinned OpenCode CLI native glibc binary verified by SHA-512 (zero npm postinstall scripts).
RUN set -eu; \
    case "$(uname -m)" in \
      x86_64|amd64) oc_arch=x64; oc_sha512="$OPENCODE_GLIBC_AMD64_SHA512" ;; \
      aarch64|arm64) oc_arch=arm64; oc_sha512="$OPENCODE_GLIBC_ARM64_SHA512" ;; \
      *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    tmp="$(mktemp -d)"; \
    trap 'rm -rf "$tmp"' EXIT; \
    tgz="$tmp/opencode.tgz"; \
    curl -fsSL "https://registry.npmjs.org/@opencode/cli-linux-${oc_arch}/-/cli-linux-${oc_arch}-${OPENCODE_VERSION}.tgz" -o "$tgz"; \
    actual="$(openssl dgst -sha512 -binary "$tgz" | openssl base64 -A)"; \
    test "$actual" = "$oc_sha512"; \
    mkdir -p /opt/codebox/opencode-prebaked/bin; \
    tar -xzf "$tgz" -C "$tmp" package/bin/opencode; \
    install -m 0755 "$tmp/package/bin/opencode" /opt/codebox/opencode-prebaked/bin/opencode; \
    ln -sf /opt/codebox/opencode-prebaked/bin/opencode /usr/local/bin/opencode; \
    test "$(opencode --version)" = "opencode v${OPENCODE_VERSION}"

# 4. Pinned chrome-devtools-mcp installed strictly from committed package-lock.json with --ignore-scripts.
COPY deploy/guest-images/browser/package.json deploy/guest-images/browser/package-lock.json /opt/codebox/browser-mcps/
RUN set -eu; \
    cd /opt/codebox/browser-mcps; \
    npm ci --ignore-scripts --omit=dev --no-audit --no-fund; \
    ln -sf /opt/codebox/browser-mcps/node_modules/.bin/chrome-devtools-mcp /usr/local/bin/chrome-devtools-mcp; \
    command -v chrome-devtools-mcp >/dev/null

# 5. Pinned GitHub CLI verified by SHA-256.
RUN set -eu; \
    case "$(uname -m)" in \
      x86_64|amd64) gh_arch=amd64; gh_sha256="$GH_AMD64_SHA256" ;; \
      aarch64|arm64) gh_arch=arm64; gh_sha256="$GH_ARM64_SHA256" ;; \
      *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    tmp="$(mktemp -d)"; \
    trap 'rm -rf "$tmp"' EXIT; \
    tgz="$tmp/gh.tar.gz"; \
    curl -fsSL "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${gh_arch}.tar.gz" -o "$tgz"; \
    printf '%s  %s\n' "$gh_sha256" "$tgz" | sha256sum -c -; \
    tar -xzf "$tgz" -C "$tmp"; \
    install -m 0755 "$tmp/gh_${GH_VERSION}_linux_${gh_arch}/bin/gh" /usr/local/bin/gh; \
    /usr/local/bin/gh --version | grep -q "^gh version ${GH_VERSION}"

# 6. Prebaked readiness markers so browser-guest-prep.sh skips all runtime network installs.
RUN mkdir -p /var/lib/codebox && \
    printf 'prebaked\n' > /var/lib/codebox/toolchain-ready && \
    printf 'chrome-devtools-mcp@%s\n' "$CHROME_DEVTOOLS_MCP_VERSION" > /var/lib/codebox/prebaked-browser-mcps
