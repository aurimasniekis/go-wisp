# The brain's image with Claude Code (docs/container.md, "Adding Claude Code"): your own image, built from the published
# one, which has none. Claude Code is Anthropic's, under Anthropic's terms. BASE is the published image by digest:
#
#   docker build -f deploy/brain.Dockerfile --build-arg BASE=<image>@sha256:<digest> -t wisp-brain:claude deploy
ARG BASE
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

FROM ${BASE}
COPY --from=claude --chmod=0755 /claude /usr/local/bin/claude
RUN claude --version
