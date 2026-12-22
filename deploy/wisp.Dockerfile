# wisp's image with Claude Code (docs/container.md, "Adding Claude Code"): your own image, built from the published one,
# which has none. Claude Code is Anthropic's, under Anthropic's terms. BASE is the published image by digest:
#
#   docker build -f deploy/wisp.Dockerfile --build-arg BASE=<image>@sha256:<digest> -t wisp:claude deploy
ARG BASE

FROM scratch AS claude
ARG CLAUDE_CODE_VERSION=2.1.352
ARG CLAUDE_CODE_SHA256=8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa
ADD --checksum=sha256:${CLAUDE_CODE_SHA256} \
  https://downloads.claude.ai/claude-code-releases/${CLAUDE_CODE_VERSION}/linux-x64/claude /claude

FROM ${BASE}
COPY --from=claude --chmod=0755 /claude /usr/local/bin/claude
RUN HOME=/tmp/claude-check claude --version && rm -rf /tmp/claude-check
