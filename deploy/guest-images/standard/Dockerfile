# Prebaked standard Microsandbox guest image for codebox (OpenCode + Pi + GitHub CLI).
# Eliminates runtime `apk add` and `npm install` calls at sandbox boot (#549),
# enabling cold startup under strict default-deny guest network egress (#552).
FROM ghcr.io/anomalyco/opencode@sha256:b34342987ca889fc2cc19cbc046eefc2418e5980a3d696e209fbb401a288f631

ARG OPENCODE_VERSION=2.5.1
ARG OPENCODE_MUSL_AMD64_SHA512="ym2LEWxKoFodXdJgIjmRZWnPz8FqvtUklOC0/2+N8fhs7at9Fl7NAy3AkieOSZN8mU1807lnj3hqYhLxFtQPlw=="
ARG OPENCODE_MUSL_ARM64_SHA512="q80TCwZ7dhlTYmCz47F0RozkH4QrhYkhdgZ3cQS7WuzGjCXFGCyYTGKRh+RediW+xUtrhOS7Qa7E6quCl8jTKw=="
ARG PI_VERSION=1.9.0
ARG GH_VERSION=2.100.0
ARG GH_AMD64_SHA256="e4d4bb4498e8d007abe545b6568926793ace1b6447da598294a610018cb164be"
ARG GH_ARM64_SHA256="ea4e7a581a32ccad6cc7923cb1576ac5859ba4b9a16ab22eb8f8a96e78e2e961"

# 1. Base development toolchain (cached in image; no runtime apk add needed).
RUN apk add --no-cache bash build-base ca-certificates curl git nodejs npm openssl procps python3 py3-pip

# 2. Pinned OpenCode CLI native musl binary verified by SHA-512 (zero npm postinstall scripts).
RUN set -eu; \
    case "$(uname -m)" in \
      x86_64|amd64) oc_arch=x64; oc_sha512="$OPENCODE_MUSL_AMD64_SHA512" ;; \
      aarch64|arm64) oc_arch=arm64; oc_sha512="$OPENCODE_MUSL_ARM64_SHA512" ;; \
      *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    tmp="$(mktemp -d)"; \
    trap 'rm -rf "$tmp"' EXIT; \
    tgz="$tmp/opencode.tgz"; \
    curl -fsSL "https://registry.npmjs.org/@opencode/cli-linux-${oc_arch}-musl/-/cli-linux-${oc_arch}-musl-${OPENCODE_VERSION}.tgz" -o "$tgz"; \
    actual="$(openssl dgst -sha512 -binary "$tgz" | openssl base64 -A)"; \
    test "$actual" = "$oc_sha512"; \
    mkdir -p /opt/codebox/opencode-prebaked/bin; \
    tar -xzf "$tgz" -C "$tmp" package/bin/opencode; \
    install -m 0755 "$tmp/package/bin/opencode" /opt/codebox/opencode-prebaked/bin/opencode; \
    ln -sf /opt/codebox/opencode-prebaked/bin/opencode /usr/local/bin/opencode; \
    test "$(opencode --version)" = "opencode v${OPENCODE_VERSION}"

# 3. Pinned Pi coding agent installed strictly from committed package-lock.json with --ignore-scripts.
COPY deploy/guest-images/standard/package.json deploy/guest-images/standard/package-lock.json /opt/codebox/pi/
RUN set -eu; \
    cd /opt/codebox/pi; \
    npm ci --ignore-scripts --omit=dev --no-audit --no-fund; \
    ln -sf /opt/codebox/pi/node_modules/.bin/pi /usr/local/bin/pi; \
    test "$(pi --version 2>&1)" = "${PI_VERSION}"

# 4. Pinned GitHub CLI verified by SHA-256.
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

# 5. Readiness marker so guest-prep.sh / pi-guest-prep.sh skip runtime network installs.
RUN mkdir -p /var/lib/codebox && printf 'prebaked\n' > /var/lib/codebox/toolchain-ready
