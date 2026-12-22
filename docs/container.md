# Container image

`make image` builds `wisp:latest` from `Dockerfile`: `wisp` with the web UI, and everything `wisp serve` runs. It is
linux/amd64 only.

| In the image | For |
|---|---|
| `wisp` | the console, the Front, the gateways |
| TDLib and NTgCalls, in `/opt/wisp/lib` (`WISP_LIB_DIR`) | Telegram ([gateways.md](gateways.md#native-libraries)) |
| `claude` (Claude Code) | the Front, memory dreams and the workers |
| `hc` and `herdr-core` | the workers' terminals ([brain.md](brain.md#workers)) |
| `docker` | the brain's containers, on a Docker daemon you give it ([below](#the-docker-daemon)) |
| `git`, `curl`, `bash` | the workers |
| `tini` | PID 1: passes signals on and reaps orphaned processes |

The base is Debian 13, because the pinned TDLib needs GLIBC_2.38. The licences are in `/usr/share/doc/wisp` and
`/usr/share/doc/<package>`; [NOTICE](../NOTICE) lists them.

## Without Claude Code

Claude Code is not open source, and its terms are Anthropic's. It is the image's last layer, so it is easy to leave out:

```sh
make image IMAGE=wisp-base:latest IMAGE_TARGET=wisp-base
```

The console runs without it, but nothing that needs the model does. To add it, put a `claude` binary on the `PATH` in an
image of your own, such as this one, with the version and SHA-256 that `Dockerfile` pins:

```dockerfile
FROM wisp-base:latest
ADD --checksum=sha256:<sha256> --chmod=0755 \
  https://downloads.claude.ai/claude-code-releases/<version>/linux-x64/claude /usr/local/bin/claude
```

## Running it

It runs as `65532:65532` and needs no capabilities. The root filesystem can be read-only; three places must be writable:

| Path | What |
|---|---|
| `/data` | a volume: the database (`WISP_DB=/data/wisp.db`) and everything else wisp keeps. A local filesystem, because SQLite uses WAL. |
| `/tmp` | a tmpfs, with `exec`: tools the workers run may execute files from it |
| `/home/wisp` | `HOME`, a tmpfs: Claude Code's own files. Owned by 65532. |

```sh
run() {
  docker run --rm --read-only --cap-drop ALL --security-opt no-new-privileges \
    --tmpfs /tmp:exec,mode=1777 --tmpfs /home/wisp:exec,uid=65532,gid=65532,mode=0700 \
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

## The Docker daemon

The brain's sessions run in containers of their own ([brain.md](brain.md#sandbox)), which wisp starts with the `docker`
client. The container needs a daemon for that, and neither a privileged container nor the host's network: a mounted
socket is enough.

Whoever can use a Docker daemon controls it: the host's own daemon would give wisp root on the host. Use a **rootless
daemon that serves only wisp**, run by an unprivileged user of the host:

1. Have it listen on a socket in a directory of its own, such as `/run/wisp-docker/docker.sock`. A group must own both,
   with leave to enter the directory (0750) and to use the socket (0660).
2. Mount the **directory**, not the socket: a restarted daemon makes a new socket, which a mounted file doesn't follow.
3. Give wisp's user that group with `--group-add`, by number. When wisp's own container runs on a rootless daemon too, use
   the number `ls -ln` shows inside a container, not the host's.

```sh
run … -v /run/wisp-docker:/run/wisp-docker -e DOCKER_HOST=unix:///run/wisp-docker/docker.sock \
  --group-add "$(stat -c %g /run/wisp-docker/docker.sock)" wisp:latest serve …
```

A daemon on another machine works too: `DOCKER_HOST=tcp://…:2376` with `DOCKER_TLS_VERIFY=1` and client certificates in
`DOCKER_CERT_PATH`. Never use its port without TLS.

- The brain's image (`make brain-image`, the setup's `brain.image`) must be on **that** daemon, or in a registry it can
  pull from.
- Nothing of wisp's filesystem is mounted into the brain's containers: they keep `/work` in a volume of that daemon, and
  wisp talks to them through `docker exec`. So the two need no common paths.
- **One wisp per daemon.** wisp removes the brain containers its database's earlier run left, found by the database's
  path, which is `/data/wisp.db` in every container: two wisps on one daemon would remove each other's.
- Memory, CPU and process limits need cgroups on that daemon ([brain.md](brain.md#sandbox)).

Without a daemon the console and the Front run, but the brain doesn't.
