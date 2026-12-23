# Container image

`make image` builds `wisp:latest` from `Dockerfile`: `wisp` with the web UI, and everything `wisp serve` runs. It is
linux/amd64 only. [deployment.md](deployment.md) shows how to run it on a server with Docker Compose.

| In the image | For |
|---|---|
| `wisp` | the console, the Front, the gateways |
| TDLib and NTgCalls, in `/opt/wisp/lib` (`WISP_LIB_DIR`) | Telegram ([gateways.md](gateways.md#native-libraries)) |
| `claude` (Claude Code), not in [the public image](#without-claude-code) | the Front, memory dreams and the workers |
| `hc` and `herdr-core` | the workers' terminals ([brain.md](brain.md#workers)) |
| `docker` | the brain's containers, on a Docker daemon you give it ([below](#the-docker-daemon)) |
| `git`, `curl`, `bash` | the workers |
| `tini` | PID 1: passes signals on and reaps orphaned processes |

The base is Debian 13, because the pinned TDLib needs GLIBC_2.38. The licences are in `/usr/share/doc/wisp` and
`/usr/share/doc/<package>`; [NOTICE](../NOTICE) lists them.

## Without Claude Code

Claude Code is not open source, and its terms are Anthropic's, so the public images hold none. There are two:

| Image | Without Claude Code | With it, for local use |
|---|---|---|
| wisp (`Dockerfile`) | `make image IMAGE_TARGET=wisp-base` | `make image` |
| the brain's (`docker/brain.Dockerfile`) | `make brain-image BRAIN_IMAGE_TARGET=brain-base` | `make brain-image` |

Without it the console runs, but nothing that needs the model does: `wisp serve` warns at start, and a message gets an
error that says Claude Code is missing.

## Published images

A `v*` tag publishes the two images without Claude Code to Docker Hub, linux/amd64 only:

| Image | Built from |
|---|---|
| [`aurimasniekis/wisp`](https://hub.docker.com/r/aurimasniekis/wisp) | `Dockerfile`, target `wisp-base` |
| [`aurimasniekis/wisp-brain`](https://hub.docker.com/r/aurimasniekis/wisp-brain) | `docker/brain.Dockerfile`, target `brain-base` |

The tag `v0.1.2` gives each the tags `0.1.2` and `0.1.2-source` (its [source](#source-and-licences)). The highest release
of a minor line also gets `0.1`, and the highest release of all `latest`. A prerelease such as `v0.2.0-rc.1` gets only its
own two tags. Version and source tags are never replaced.

Each version tag is an index with build provenance. Its digest, which is what to deploy by, is in the summary of the
release workflow's run. The images are public as soon as the workflow pushes them, while the GitHub release is still a
draft.

## Adding Claude Code

Whoever runs wisp adds Claude Code in images of their own. `deploy/wisp.Dockerfile` and `deploy/brain.Dockerfile` do
that: each takes an image by digest as `BASE` and adds the Claude Code that wisp pins, checked against its SHA-256.
`docker buildx imagetools inspect <image>:<tag>` prints an image's digest.

```sh
docker build -f deploy/wisp.Dockerfile --build-arg BASE=<image>@sha256:<digest> -t wisp:claude deploy
docker build -f deploy/brain.Dockerfile --build-arg BASE=<brain-image>@sha256:<digest> -t wisp-brain:claude deploy
docker run --rm --entrypoint claude wisp:claude --version
docker run --rm wisp-brain:claude claude --version
```

Then run `wisp:claude` where this page says `wisp:latest`, and set the setup's `brain.image` to `wisp-brain:claude`
(on [the daemon](#the-docker-daemon) wisp uses). Rebuild both when you move to a newer image.

## Source and licences

Both images hold GPL and LGPL software, among others. Their licence texts are in the images: in the published brain
image, under `/usr/share/licenses`, with the list of packages and versions in `PACKAGES.tsv`. (The local `brain` target
leaves those texts out, so that it builds without Alpine's source servers.) Under `ripgrep/crates` there are those of the
Rust crates linked into ripgrep, taken from the list its binary carries and downloaded from crates.io; the build fails
when one is missing.

The source of each image is published as an image too: in the same registry repository, tagged `<version>-source`, and
kept as long as the image. The release workflow does that with `scripts/publish-images.sh`; to build them yourself:

```sh
make image IMAGE_TARGET=wisp-base IMAGE=<image>:<version>
make brain-image BRAIN_IMAGE_TARGET=brain-base BRAIN_IMAGE=<brain-image>:<version>
make image-sources IMAGE=<image>:<version> BRAIN_IMAGE=<brain-image>:<version>
```

The last one builds `<image>:<version>-source` (target `wisp-sources`) and `<brain-image>:<version>-source` (target
`brain-sources`), to push as they are. Run the three one after another on one builder: the source images then list the
packages from the same cached layers that the images hold, and `image-sources` fails when a list differs from what is
installed in its image.

A source image holds only files. To read them:

```sh
id=$(docker create <image>:<version>-source none)
docker cp "$id:/" ./sources && docker rm "$id"
```

- `PACKAGES.tsv` lists the image's packages with their versions.
- `debian/` (wisp) has Debian's source packages; `<package>-<version>/` (the brain's) has Alpine's build files and the
  upstream archives they name.
- `SKIPPED.tsv` names the source packages left out, with the reason: `golang-1.24`, `llvm-toolchain-19`, `openssl` and
  `rustc` from Debian, and `openssl` from Alpine. They are large and under permissive licences that ask for no source
  (`docker/sources/skip.tsv`). No other source package is left out. Permissively licensed code linked into other packages
  (for example the Rust crates in `sqv` and `ripgrep`) is not listed, and its source may not be in.
- `ntgcalls/` (wisp) has the source of NTgCalls and of the FFmpeg and GLib it statically links, with their build scripts;
  its `README` names each one.

The TDLib and herdr-core binaries and the other libraries in NTgCalls are permissively licensed, and their source is not
in the source images; [NOTICE](../NOTICE) names where each comes from.

## Running it

It runs as `65532:65532` and needs no capabilities. The root filesystem can be read-only; three places must be writable:

| Path | What |
|---|---|
| `/data` | a volume: the database (`WISP_DB=/data/wisp.db`) and everything else wisp keeps. A local filesystem, because SQLite uses WAL. |
| `/tmp` | a tmpfs, with `exec`: tools the workers run may execute files from it |
| `/home/wisp` | `HOME`, a tmpfs: Claude Code's own files. Owned by 65532. |

The two tmpfs mounts are emptied at every restart, and what they hold uses memory (it counts against a memory limit of
the container). The sizes below are a starting point: a write to a full one fails.

```sh
run() {
  docker run --rm --read-only --cap-drop ALL --security-opt no-new-privileges \
    --tmpfs /tmp:exec,mode=1777,size=1g \
    --tmpfs /home/wisp:exec,uid=65532,gid=65532,mode=0700,size=512m \
    -v wisp-data:/data -v "$PWD/secrets:/run/secrets:ro" \
    -e WISP_KEK_FILE=/run/secrets/kek -e WISP_SECRETS_DIR=/run/secrets "$@"
}
run -v "$PWD/wisp.setup.yaml:/setup.yaml:ro" wisp:latest seed --setup /setup.yaml   # once
run -it wisp:latest account add you                                               # once: asks for a password
run -d --name wisp --stop-timeout 90 -p 127.0.0.1:8740:8740 \
  wisp:latest serve --addr 0.0.0.0:8740 --public-url https://wisp.example.com
```

- **Command.** The default is `serve --addr 0.0.0.0:8740`. Arguments replace all of it, so repeat `--addr`: without it
  wisp listens on the container's loopback only. `--public-url` is the address the browser uses.
- **Secrets** come as mounted files, never in the image or its build arguments: the key-encryption key
  (`WISP_KEK_FILE`) and the secrets folder (`WISP_SECRETS_DIR`), as in [console.md](console.md#secrets). User 65532
  must be able to read them, and the key file must be closed to everyone else (owner 65532, mode 0400).
- **Health.** The image's health check asks `/healthz` on port 8740; `/readyz` is for monitoring.
- **Stopping.** SIGTERM lets turns end, removes the brain's containers and stops the workers. That takes longer than
  Docker's 10 seconds, hence `--stop-timeout`.
- **Workers** run in this container as wisp's user, so they can read what wisp can: the data, the key file and the Docker
  socket. `--workers=false` turns them off.
- **Workers' tools.** They have `git`, `curl`, `bash`, Perl and the basic Unix tools (`sed`, `awk`, `find`, `tar`,
  `gzip`). There is no Go, Node.js, Python, compiler, `make`, `jq`, `ssh` or `unzip`, and they can't install packages.
  Work that needs one needs an image of your own, built `FROM` this one.

## An existing data folder

To move a Wisp that ran outside a container:

1. Stop the old Wisp.
2. Copy the **whole** data folder into the volume: the database with its `wisp.db-wal`, which holds the latest writes,
   and everything next to it. The database must be named `wisp.db` (or set `WISP_DB`).
3. Give all of it to wisp's user: `chown -R 65532:65532`. When only the database's owner is right, wisp starts, but the
   workers stay off, with one warning in the log.
4. Give it the same key-encryption key through `WISP_KEK_FILE`. A folder used with `serve --dev` has the key in
   `dev.kek`, which plain `serve` doesn't read: move that file to where you keep secrets, outside the data folder, and
   point `WISP_KEK_FILE` at it (owner 65532, mode 0400).

With the old data folder in `./data`, the volume of the example above, and the key in place as `./secrets/kek`:

```sh
docker run --rm --user 0 -v wisp-data:/data -v "$PWD/data:/old:ro" --entrypoint sh wisp:latest \
  -c 'cp -a /old/. /data/ && rm -f /data/dev.kek && chown -R 65532:65532 /data'
```

Don't `seed` it: it has its setup and accounts.

## The Docker daemon

The brain's sessions run in containers of their own ([brain.md](brain.md#sandbox)), which wisp starts with the `docker`
client. The container needs a daemon for that, and neither a privileged container nor the host's network: a mounted
socket is enough.

Whoever can use a Docker daemon controls it: the host's own daemon would give wisp root on the host. Use a **rootless
daemon that serves only wisp**, run by an unprivileged user of the host:

[deployment.md](deployment.md) runs wisp's own container on that daemon too, which needs no extra group. The steps below
are for a wisp container on another daemon, such as the host's, with one daemon and one wisp container, on a host whose
`wisp-docker` group only they use. **They have not been tried on a real systemd host.**

1. As root, make the group, add the daemon's user to it, and make a directory for the socket that the group can enter.
   `/run` is emptied at boot, so have the host make the directory again then (systemd-tmpfiles, say), before the daemon
   starts:

   ```sh
   groupadd wisp-docker
   usermod -aG wisp-docker <daemon-user>
   install -d -m 0750 -o <daemon-user> -g wisp-docker /run/wisp-docker
   ```

   After `usermod`, restart the daemon user's systemd manager (`systemctl restart user@<uid>.service`, or reboot):
   until then `chgrp` in step 2 fails with "Operation not permitted". Restarting only the daemon is not enough.

2. Have the daemon listen there (`dockerd-rootless.sh -H unix:///run/wisp-docker/docker.sock`). After **every** start, as
   the daemon's user (`ExecStartPost=` in its systemd unit, say), give the socket to the group. A rootless daemon can't
   do this itself: its own `--group` only names groups of its user namespace.

   ```sh
   chgrp wisp-docker /run/wisp-docker/docker.sock && chmod 0660 /run/wisp-docker/docker.sock
   ```

   `ExecStartPost=` is not a shell, so write the two commands as `ExecStartPost=sh -c '...'` or as two `ExecStartPost=`
   lines.

3. Mount the **directory**, not the socket: a restarted daemon makes a new socket, which a mounted file doesn't follow.
4. Give wisp's user that group with `--group-add`, by number:

   ```sh
   run … -v /run/wisp-docker:/run/wisp-docker -e DOCKER_HOST=unix:///run/wisp-docker/docker.sock \
     --group-add "$(stat -c %g /run/wisp-docker)" wisp:latest serve …
   ```

   When wisp's own container runs on a rootless daemon too, that daemon must have the group: add the line
   `<its-user>:<gid>:1` to `/etc/subgid`, restart it, and use the number that `ls -lnd /run/wisp-docker` shows **inside**
   a container, not the host's. A group it doesn't have shows as 65534, and the socket refuses wisp.

A rootless daemon is not harmless: whoever uses it can read and change everything its host user can. And that is not
only wisp: the workers run as wisp's user and can use the socket too.

A daemon on another machine works too: `DOCKER_HOST=tcp://…:2376` with `DOCKER_TLS_VERIFY=1` and client certificates in
`DOCKER_CERT_PATH`. Never use its port without TLS.

- The brain's image (`make brain-image` or [your own](#adding-claude-code), the setup's `brain.image`) must be on **that** daemon, or in a registry it can
  pull from.
- Nothing of wisp's filesystem is mounted into the brain's containers: they keep `/work` in a volume of that daemon, and
  wisp talks to them through `docker exec`. So the two need no common paths.
- **One wisp per daemon.** wisp removes the brain containers its database's earlier run left, found by the database's
  path, which is `/data/wisp.db` in every container: two wisps on one daemon would remove each other's.
- Memory, CPU and process limits need cgroups on that daemon ([brain.md](brain.md#sandbox)).

**Without a daemon, leave `brain.image` empty** in the setup: the console and the Front then run, without the brain.
With `brain.image` set and no daemon that wisp can reach (none answers, or it refuses access), or a brain container
that doesn't start, the operator's assistant starts without its brain: the Front answers, and says that it can't do work now. `/readyz` shows `assistants` as
degraded, and the log has Docker's own error. wisp tries again, at most a minute apart, for as long as it
runs, and gives the assistant its brain once a container starts ([brain.md](brain.md), "When the brain can't start"). Without
Telegram, `/readyz` shows `assistants` as degraded only after the first chat message.
