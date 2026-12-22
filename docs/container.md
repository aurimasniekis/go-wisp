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

With one daemon and one wisp container, on a host whose `wisp-docker` group only they use:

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

- The brain's image (`make brain-image`, the setup's `brain.image`) must be on **that** daemon, or in a registry it can
  pull from.
- Nothing of wisp's filesystem is mounted into the brain's containers: they keep `/work` in a volume of that daemon, and
  wisp talks to them through `docker exec`. So the two need no common paths.
- **One wisp per daemon.** wisp removes the brain containers its database's earlier run left, found by the database's
  path, which is `/data/wisp.db` in every container: two wisps on one daemon would remove each other's.
- Memory, CPU and process limits need cgroups on that daemon ([brain.md](brain.md#sandbox)).

**Without a daemon, leave `brain.image` empty** in the setup: the console and the Front then run, without the brain.
With `brain.image` set and no daemon that wisp can reach, the operator's whole assistant doesn't start, the Front
included: chat answers 404, and `/readyz` shows `assistants` as degraded. wisp tries again, at most a minute apart,
for as long as it runs, so the assistant starts once the daemon can be reached ([brain.md](brain.md), "When the
assistant can't start"). Without Telegram, `/readyz` shows
`assistants` as degraded only after the first chat message.
