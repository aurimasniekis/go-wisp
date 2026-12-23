# The brain's sandbox (docs/brain.md, "Sandbox"). Claude Code runs here with
# every tool and no permission prompts; the supervisor, the router and the
# brain's tools stay in the wisp process. Build it with `make brain-image`.
#
#   brain-base     the image without Claude Code, with its packages' licence texts (--target brain-base), to publish
#   brain-sources  the source of its packages, an image of its own (--target brain-sources, make image-sources)
#   brain          the image for local use: brain-base without the licence texts, and with Claude Code
#
# Only brain-base and brain-sources fetch the sources, so only they need Alpine's source servers.
#
# Claude Code is pinned by version and SHA-256 (docs/dev/conventions.md, "Container images"); a mismatch fails the build.
ARG CLAUDE_CODE_VERSION=2.1.352

FROM scratch AS claude-amd64
ARG CLAUDE_CODE_VERSION
ADD --checksum=sha256:ab4bf3550a626975d2460a1f779ab86458cb953de7c54e7450af44dee4c5cfcb \
  https://downloads.claude.ai/claude-code-releases/${CLAUDE_CODE_VERSION}/linux-x64-musl/claude /claude

FROM scratch AS claude-arm64
ARG CLAUDE_CODE_VERSION
ADD --checksum=sha256:25faf184d030daada8f53e358b7d54f6b1f57a2e0937d8d7f1423c9213caede4 \
  https://downloads.claude.ai/claude-code-releases/${CLAUDE_CODE_VERSION}/linux-arm64-musl/claude /claude

FROM claude-${TARGETARCH} AS claude

# ---- The packages ----
FROM docker.io/library/alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS brain-packages
RUN apk add --no-cache bash ca-certificates curl git jq ripgrep libgcc libstdc++ \
 && adduser -D -s /bin/bash brain \
 && mkdir -p /work && chown brain:brain /work

# ---- Their source and licence texts ----
FROM docker.io/library/alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS brain-fetch
RUN apk add --no-cache abuild binutils curl git jq libarchive-tools pigz spdx-licenses-text
COPY --from=brain-packages /lib/apk/db/installed /tmp/installed
COPY --chmod=0755 sources/alpine.sh /usr/local/bin/alpine-sources
COPY sources/skip.tsv /tmp/skip.tsv
RUN alpine-sources /tmp/installed /out /licences /tmp/skip.tsv
# ripgrep's Rust crates are linked into it: their licence texts, for the list the binary carries of them.
COPY --from=brain-packages /usr/bin/rg /tmp/rg
COPY --chmod=0755 sources/rust-crates.sh /usr/local/bin/rust-crates
RUN set -eu; \
    objcopy --dump-section .dep-v0=/tmp/rg.deps.z /tmp/rg /dev/null; \
    pigz -dz </tmp/rg.deps.z >/tmp/rg.deps.json; \
    tar -xzOf /out/ripgrep-*/distfiles/ripgrep-*.tar.gz --wildcards '*/Cargo.lock' >/tmp/rg.lock; \
    rust-crates /tmp/rg.deps.json /tmp/rg.lock /licences/ripgrep/crates

FROM scratch AS brain-sources
ARG VERSION=dev
LABEL org.opencontainers.image.title="wisp brain sources" \
      org.opencontainers.image.description="Source of the packages in the brain's image of the same version" \
      org.opencontainers.image.source="https://github.com/aurimasniekis/go-wisp" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=brain-fetch /out/ /

# ---- What brain-base and brain share ----
FROM brain-packages AS brain-runtime
LABEL org.opencontainers.image.source="https://github.com/aurimasniekis/go-wisp"
USER brain
WORKDIR /work
ENV PATH=/home/brain/.local/bin:$PATH \
    DISABLE_AUTOUPDATER=1 \
    USE_BUILTIN_RIPGREP=0 \
    IS_SANDBOX=1

# ---- Without Claude Code ----
FROM brain-runtime AS brain-base
COPY --from=brain-fetch /licences/ /usr/share/licenses/
# Here, below everything shared: the package layer must be the same for every VERSION.
ARG VERSION=dev
LABEL org.opencontainers.image.title="wisp brain" \
      org.opencontainers.image.description="Sandbox of the brain's sessions, without Claude Code" \
      org.opencontainers.image.version="${VERSION}"

# ---- With Claude Code ----
FROM brain-runtime AS brain
COPY --from=claude --chmod=0755 /claude /usr/local/bin/claude
RUN claude --version
