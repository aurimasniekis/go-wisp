# Wisp's container image (docs/container.md), linux/amd64 only: the pinned TDLib and NTgCalls are checked there.
#
#   runtime      the Debian base of the two stages that run there
#   web          the web UI (ui/dist) and the licences of what it embeds
#   build        the wisp binary with the UI (-tags embedui), its modules' licences, and TDLib and NTgCalls
#   third-party  herdr-core and the licences of everything in the image
#   claude       Claude Code
#   wisp-base    the image without Claude Code (--target wisp-base)
#   wisp         the image: wisp-base and Claude Code
#   wisp-sources the source of wisp-base's Debian packages, and of NTgCalls, FFmpeg and GLib: an image of its own
#                (--target wisp-sources, make image-sources)
#
# Base images are pinned by digest. Every other download is pinned by version and SHA-256, and a mismatch fails the
# build; Debian packages come at their current trixie versions. docs/dev/conventions.md ("Container images") says how
# to update a pin. No secret belongs in a build argument: none is needed.

# Each image is named on a FROM line, not through ARG: Dependabot reads only those.

# NTgCalls' version: the notices in the image and the source in wisp-sources. It must be what internal/telegram/libs
# installs; the source's URLs and checksums below change with it.
ARG NTGCALLS_VERSION=3.0.7

# Debian 13: the pinned TDLib needs GLIBC_2.38.
FROM docker.io/library/debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS runtime

# ---- Web UI ----
FROM docker.io/library/node:24.24.0-trixie-slim@sha256:fc3d17e5f2086c620cceb5410af6a7b1e44e6e3079865fbd991101784c896fe6 AS web
ENV CI=true COREPACK_ENABLE_DOWNLOAD_PROMPT=0
WORKDIR /src/ui
# pnpm's version is package.json's packageManager.
COPY ui/package.json ui/pnpm-lock.yaml ui/.npmrc ./
RUN corepack enable && corepack install && pnpm install --frozen-lockfile
COPY ui/ ./
RUN pnpm run build && node scripts/third-party-licences.mjs /out/npm.txt

# ---- Binary and native libraries ----
FROM docker.io/library/golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS build
ARG VERSION=dev
ENV CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-mod=readonly
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
COPY --from=web /src/ui/dist/ ui/dist/
RUN go build -tags embedui -trimpath -buildvcs=false -ldflags "-s -w -X main.version=${VERSION}" -o /out/wisp ./cmd/wisp
# The licences of Go and of every module in the binary; one without a licence file fails the build.
RUN set -eu; \
    install -D -m 0644 "$(go env GOROOT)/LICENSE" /out/licenses/go/LICENSE; \
    go list -tags embedui -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/wisp \
      | sort -u > /tmp/modules; \
    while read -r module dir; do \
      mkdir -p "/out/licenses/go/$module"; \
      find "$dir" -maxdepth 1 -type f \( -iname 'licen[cs]e*' -o -iname 'copying*' -o -iname 'notice*' \) \
        -exec install -m 0644 -t "/out/licenses/go/$module" {} +; \
      [ -n "$(ls "/out/licenses/go/$module")" ] || { echo "no licence file in $module" >&2; exit 1; }; \
    done < /tmp/modules
# TDLib and NTgCalls: the versions and SHA-256s compiled into wisp (internal/telegram/libs). They are installed
# private to their owner; the container's user must read them.
RUN /out/wisp telegram libs install --lib-dir /out/lib && chmod 0755 /out/lib && chmod 0644 /out/lib/*

# ---- herdr-core and notices ----
FROM runtime AS third-party
ARG HERDR_CORE_VERSION=0.1.23
ARG HERDR_CORE_SHA256=c2779a183d8dae5183e08a3492b7fcb24e95d5da26386428365a884a9c02066d
# The archive wisp installs NTgCalls from, for the notices in it.
ARG NTGCALLS_VERSION
ARG NTGCALLS_SHA256=817bf6e070d96117ed3d9e96f61be1f922e699104ed9ab47a59e3b22dc1d2d6a
RUN apt-get update && apt-get install -y --no-install-recommends unzip
ADD --checksum=sha256:${HERDR_CORE_SHA256} \
  https://releases.herdr.dev/core/${HERDR_CORE_VERSION}/herdr-core-linux-x86_64.tar.gz /tmp/herdr-core.tar.gz
ADD --checksum=sha256:${NTGCALLS_SHA256} \
  https://github.com/pytgcalls/ntgcalls/releases/download/v${NTGCALLS_VERSION}/ntgcalls.linux-x86_64-shared_libs.zip /tmp/ntgcalls.zip
COPY --from=build /out/lib/manifest.json /tmp/
COPY LICENSE NOTICE /out/doc/
COPY docker/licenses/ /out/doc/third_party_licenses/
COPY --from=web /out/npm.txt /out/doc/third_party_licenses/
COPY --from=build /out/licenses/ /out/doc/third_party_licenses/
# A checkout's own file modes (umask 077, say) must not hide the licences from the container's user: hence chmod.
RUN set -eu; \
    grep -q "$NTGCALLS_SHA256" /tmp/manifest.json \
      || { echo "NTGCALLS_VERSION and NTGCALLS_SHA256 differ from internal/telegram/libs" >&2; exit 1; }; \
    cd /out/doc/third_party_licenses; mkdir ntgcalls herdr-core; \
    unzip -q /tmp/ntgcalls.zip LICENSE THIRD_PARTY_NOTICES.md -d ntgcalls; \
    tar -xzf /tmp/herdr-core.tar.gz -C /out --no-same-owner herdr-core; \
    tar -xzf /tmp/herdr-core.tar.gz -C herdr-core --no-same-owner LICENSE THIRD-PARTY-NOTICES; \
    chmod -R a+rX /out/doc

# ---- Claude Code ----
FROM scratch AS claude
ARG CLAUDE_CODE_VERSION=2.1.352
ARG CLAUDE_CODE_SHA256=8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa
ADD --checksum=sha256:${CLAUDE_CODE_SHA256} \
  https://downloads.claude.ai/claude-code-releases/${CLAUDE_CODE_VERSION}/linux-x64/claude /claude

# ---- Runtime without Claude Code ----
FROM runtime AS wisp-base
# libc++, libunwind, OpenSSL and zlib: TDLib and NTgCalls. docker-cli: the brain's containers. git, curl: the workers;
# curl: the health check. tini: PID 1, which reaps what the workers' herdr core leaves.
RUN set -eu; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl docker-cli git libc++1 libc++abi1 libssl3t64 \
      libunwind-19 tini tzdata zlib1g; \
    rm -rf /var/lib/apt/lists/* /var/cache/apt/archives/* /var/log/apt /var/log/dpkg.log; \
    groupadd --gid 65532 wisp; \
    useradd --uid 65532 --gid 65532 --home-dir /home/wisp --no-create-home --shell /bin/bash wisp; \
    install -d -m 0700 -o 65532 -g 65532 /data /home/wisp
# Below the package step: a build argument above it would give each VERSION its own package layer, and the source image
# (below) must list the packages of the very layer this image holds.
ARG VERSION=dev
COPY --from=third-party /out/doc/ /usr/share/doc/wisp/
COPY --from=third-party --chmod=0755 /out/herdr-core /usr/local/bin/herdr-core
RUN ln -s herdr-core /usr/local/bin/hc
COPY --from=build /out/lib/ /opt/wisp/lib/
COPY --from=build --chmod=0755 /out/wisp /usr/local/bin/wisp
LABEL org.opencontainers.image.title="wisp" \
      org.opencontainers.image.description="Self-hosted personal assistant" \
      org.opencontainers.image.source="https://github.com/aurimasniekis/go-wisp" \
      org.opencontainers.image.version="${VERSION}"
# Claude Code can't update itself in a read-only image.
ENV HOME=/home/wisp \
    WISP_DB=/data/wisp.db \
    WISP_LIB_DIR=/opt/wisp/lib \
    DISABLE_AUTOUPDATER=1
USER 65532:65532
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8740/tcp
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
  CMD ["curl", "--noproxy", "*", "-fsS", "-o", "/dev/null", "http://127.0.0.1:8740/healthz"]
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/wisp"]
CMD ["serve", "--addr", "0.0.0.0:8740"]

# ---- Source of NTgCalls, FFmpeg and GLib (docker/sources/ntgcalls.txt) ----
FROM scratch AS ntgcalls-downloads
ADD --checksum=sha256:0e7f72edf493f6408b3ef41f12c39f688817802e501ce7eabf015c7de5959ac5 \
  https://github.com/pytgcalls/ntgcalls/archive/6cbf3c5404e00f72dcefb85c6b8fb856f7078557.tar.gz /ntgcalls-3.0.7.tar.gz
ADD --checksum=sha256:8c3850283eb25fa026482078a04051e0be17347b09ef81a0849bec15a96e002e \
  https://ffmpeg.org/releases/ffmpeg-9.0.2.tar.xz /ffmpeg-9.0.2.tar.xz
ADD --checksum=sha256:93c941aa17d5eb1d53fe838365f29a8b4e539c222a256d974ec8f30fc413e396 \
  https://download.gnome.org/sources/glib/2.90/glib-2.90.1.tar.xz /glib-2.90.1.tar.xz
ADD --checksum=sha256:9657b36d75df68a9f5dc067b6b41d783dcee6fe37058c90ba5b6b3b6759721aa \
  https://github.com/pytgcalls/ffmpeg/archive/a5c91a77da6ee26c508a2ffc3e50c6f36f81e90e.tar.gz /build-ffmpeg.tar.gz
ADD --checksum=sha256:51238eb136ca81c9747db6c0c5bbbf98559e4a1b75712426e90990a5858a569d \
  https://github.com/pytgcalls/glib/archive/d12e38f484b44f1e3427fdbe62ded50ab14ecd98.tar.gz /build-glib.tar.gz
ADD --checksum=sha256:5177555e6382b5424378756ac4037633a278471228d040bc91be13b1f2682ee4 \
  https://github.com/pytgcalls/build-toolkit/archive/f0ad2519c1df29cc0940dedf208441051239db0c.tar.gz /build-toolkit.tar.gz

FROM runtime AS ntgcalls-source
ARG NTGCALLS_VERSION
COPY --from=ntgcalls-downloads / /out/
COPY docker/sources/ntgcalls.txt /out/README
# The archives are the versions the library names: NTgCalls' own, and those in its version.properties.
RUN set -eu; cd /out; \
    tar -xzf "ntgcalls-${NTGCALLS_VERSION}.tar.gz" -C /tmp; \
    cd /tmp/ntgcalls-*; \
    grep -q "^project(ntgcalls VERSION ${NTGCALLS_VERSION} " CMakeLists.txt; \
    for lib in ffmpeg glib; do \
      version=$(sed -n "s/^version\.$lib=//p" version.properties); \
      [ -f "/out/$lib-$version.tar.xz" ] || { echo "NTgCalls uses $lib $version: its source is missing" >&2; exit 1; }; \
    done; \
    chmod -R a+rX /out

# ---- Source of the Debian packages ----
FROM runtime AS source-fetch
COPY --from=wisp-base /var/lib/dpkg/status /tmp/status
COPY --chmod=0755 docker/sources/debian.sh /usr/local/bin/debian-sources
COPY docker/sources/skip.tsv /tmp/skip.tsv
RUN debian-sources /tmp/status /out /tmp/skip.tsv

FROM scratch AS wisp-sources
ARG VERSION=dev
LABEL org.opencontainers.image.title="wisp sources" \
      org.opencontainers.image.description="Source of the packages and NTgCalls in wisp's image of the same version" \
      org.opencontainers.image.source="https://github.com/aurimasniekis/go-wisp" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=source-fetch /out/ /
COPY --from=ntgcalls-source /out/ /ntgcalls/

# ---- Runtime ----
FROM wisp-base AS wisp
COPY --from=claude --chmod=0755 /claude /usr/local/bin/claude
