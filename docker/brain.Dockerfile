# The brain's sandbox (docs/brain.md, "Sandbox"). Claude Code runs here with
# every tool and no permission prompts; the supervisor, the router and the
# brain's tools stay in the wisp process. Build it with `make brain-image`.
#
#   brain-base     the image without Claude Code (--target brain-base)
#   brain-sources  the source of its packages (--target brain-sources, make image-sources)
#   brain          the image: brain-base and Claude Code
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
FROM docker.io/library/alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f AS brain-packages
RUN apk add --no-cache bash ca-certificates curl git jq ripgrep libgcc libstdc++ \
 && adduser -D -s /bin/bash brain \
 && mkdir -p /work && chown brain:brain /work

# ---- Their source and licence texts ----
FROM docker.io/library/alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f AS brain-fetch
RUN apk add --no-cache abuild git libarchive-tools spdx-licenses-text
COPY --from=brain-packages /lib/apk/db/installed /tmp/installed
COPY --chmod=0755 sources/alpine.sh /usr/local/bin/alpine-sources
RUN alpine-sources /tmp/installed /out /licences

FROM scratch AS brain-sources
COPY --from=brain-fetch /out/ /

# ---- Without Claude Code ----
FROM brain-packages AS brain-base
COPY --from=brain-fetch /licences/ /usr/share/licenses/
LABEL org.opencontainers.image.source="https://github.com/aurimasniekis/go-wisp"
USER brain
WORKDIR /work
ENV PATH=/home/brain/.local/bin:$PATH \
    DISABLE_AUTOUPDATER=1 \
    USE_BUILTIN_RIPGREP=0 \
    IS_SANDBOX=1

# ---- With Claude Code ----
FROM brain-base AS brain
COPY --from=claude --chmod=0755 /claude /usr/local/bin/claude
RUN claude --version
