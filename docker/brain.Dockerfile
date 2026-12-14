# The brain's sandbox (docs/brain.md, "Sandbox"). Claude Code runs here with
# every tool and no permission prompts; the supervisor, the router and the
# brain's tools stay in the wisp process. Build it with `make brain-image`.
FROM alpine:3.22

RUN apk add --no-cache bash ca-certificates curl git jq ripgrep libgcc libstdc++ \
 && adduser -D -s /bin/bash brain \
 && mkdir -p /work && chown brain:brain /work

USER brain
WORKDIR /work
ENV PATH=/home/brain/.local/bin:$PATH \
    DISABLE_AUTOUPDATER=1 \
    USE_BUILTIN_RIPGREP=0 \
    IS_SANDBOX=1

RUN curl -fsSL https://claude.ai/install.sh | bash \
 && claude --version
