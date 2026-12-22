# Deployment

How to run Wisp on one server with Docker Compose: [`deploy/compose.yaml`](../deploy/compose.yaml) and the host it
needs. [container.md](container.md) describes the images themselves. [What was tried](#what-was-tried) says which steps
of this page have been run, and which have not.

## The shape

```text
browser ── tunnel ── reverse proxy ── wisp ── docker socket ── brain containers
                    └──── network "edge" ────┘                 └─ network "wisp-brain"
            └────────────── one rootless Docker daemon, one unprivileged user ─────────────┘
```

- **One rootless Docker daemon, for Wisp alone**, run by a host user of its own. It runs wisp's container and the
  brain's. Whoever can use a Docker daemon controls it, and wisp can; so never the host's own daemon, which would make
  that root on the host.
- **One wisp per daemon.** A starting wisp removes the brain containers of an earlier run, found by its database's path,
  which is the same in every container. A staging copy needs a daemon of its own.
- **Two networks.** `edge` has wisp and the proxies; `wisp-brain` has the brain's containers. Containers of one can't
  open connections to the other. No port is published.
- **All data is in one volume**, `wisp_data` (`/data`), plus one volume per operator for the brain's conversations
  (`wisp-brain-<operator>`). The root filesystem is read-only.

## What the workers and the playground can do

Both are on in the example.

**Workers** are Claude Code sessions in wisp's own container, as wisp's own user, and they read web pages and other
people's text. Nothing separates them from wisp. A worker that is talked into it can read the key file, the database
(with every conversation and sealed secret, which the key opens), the Telegram session and the secret files, and it can
use the Docker socket, so it can do whatever the daemon's user can. The dedicated user, the firewall below and the
limits bound the damage; they don't protect Wisp's own data. To turn workers off, set `--workers=false`: the brain then
does its work in its own sandbox, without terminals, recordings and takeover.

**The playground** runs a second assistant per operator: a Front from wisp's start on, and a brain container of its own
once it is used with a brain. It costs memory all the time and money when used, and its brain has the same MCP servers
and secrets as the real one: a test there acts on real services. To turn it off, set `--playground=false`.

## Host

You need a Linux host (amd64) with systemd and cgroup v2, Docker's packages with the rootless extras and Compose, and
root for the steps marked so.

### The daemon's user

As root: make a user for the daemon, let its services run without a login, and check that it has at least 65536 ids in
`/etc/subuid` and `/etc/subgid`:

```sh
useradd --create-home --shell /bin/bash <daemon-user>
loginctl enable-linger <daemon-user>
grep '^<daemon-user>:' /etc/subuid /etc/subgid
```

### Limits

A rootless daemon can limit containers only when systemd delegates the cgroup controllers to its user, and the CPU
controller is not delegated by default. As root, in `/etc/systemd/system/user@.service.d/delegate.conf`:

```ini
[Service]
Delegate=cpu cpuset io memory pids
```

The limits in `compose.yaml` are per container, and a worker can start containers without any. So limit the user as a
whole, too ([Resources](#resources) has the sum), in `/etc/systemd/system/user-<uid>.slice.d/wisp.conf`:

```ini
[Slice]
MemoryMax=9G
MemorySwapMax=0
CPUQuota=400%
TasksMax=4096
```

Then `systemctl daemon-reload` and reboot (or restart `user@<uid>.service`).

### The daemon

As the daemon's user, in a real login session (`machinectl shell <daemon-user>@`, not `su`), install the service with
`dockerd-rootless-setuptool.sh install`. Then give the socket a directory of its own, in
`~/.config/systemd/user/docker.service.d/wisp.conf` (use the path of `dockerd-rootless.sh` in the installed unit):

```ini
[Service]
RuntimeDirectory=wisp-docker
RuntimeDirectoryMode=0750
RuntimeDirectoryPreserve=yes
ExecStart=
ExecStart=/usr/bin/dockerd-rootless.sh -H unix://%t/wisp-docker/docker.sock
ExecStartPost=chgrp %G %t/wisp-docker/docker.sock
ExecStartPost=chmod 0660 %t/wisp-docker/docker.sock
```

```sh
systemctl --user daemon-reload && systemctl --user restart docker && systemctl --user enable docker
export DOCKER_HOST=unix://$XDG_RUNTIME_DIR/wisp-docker/docker.sock    # in the user's profile, too
docker info --format '{{.CgroupDriver}} {{.MemoryLimit}} {{.PidsLimit}} {{.CPUCfsQuota}}'
```

The last command **must print `systemd true true true`**. Anything else means that the daemon accepts limits and
enforces none: go back to [Limits](#limits).

- wisp's container mounts the **directory**: a restarted daemon makes a new socket, which a mounted file would not
  follow.
- The daemon's user and its group are user and group 0 inside the containers. So `chgrp` makes the socket's group 0
  there, and the example gives wisp that group. Without it the group can be another one: `WISP_DOCKER_GID` is the number
  a container sees (`docker run --rm -v $XDG_RUNTIME_DIR/wisp-docker:/s <image> stat -c %g /s/docker.sock`).

Running wisp on the host's own daemon, with only the brain on the rootless one, needs a group both sides know:
[container.md](container.md#the-docker-daemon).

### Firewall

**Required:** the host's firewall must keep the brain's containers and the workers away from the local network and from
services on the host. Both run commands from a model that reads untrusted text, and Docker's networks don't stop them:
a container reaches whatever its host reaches. Wisp doesn't filter traffic.

- The brain has a network of its own (`--brain-network`), but the workers are in wisp's container. So the rules must
  cover both, and with this layout one rule can: all traffic of a rootless daemon leaves the host as its user, whatever
  the container, so match on that user's id.
- Let through what they need: DNS, HTTPS to the model's API and to your MCP servers, and for Telegram calls outbound
  UDP. An MCP server on the local network needs an exception for its address and port only.
- Cover IPv6 as well as IPv4, and the host's own addresses as well as its neighbours'.

[Go-live checks](#go-live-checks) has the commands to test it.

## Images

The public images hold no Claude Code ([why](container.md#without-claude-code)). You take them by digest and build two
images of your own on the server, which add the Claude Code that wisp pins.

Copy `deploy/` of the release you run to the server, in a directory of the daemon's user, and write `.env` next to
`compose.yaml`:

```sh
WISP_BASE=<image>@sha256:<digest>
WISP_BRAIN_BASE=<brain-image>@sha256:<digest>
WISP_PUBLIC_URL=https://wisp.example.com
WISP_DOCKER_DIR=/run/user/<uid>/wisp-docker
```

```sh
docker compose --profile images build
docker network create wisp-brain
```

This makes `wisp:claude` and `wisp-brain:claude`, and the brain's network, which Compose doesn't make.

If the setup's `brain.image` names an image in a registry instead, pull it before wisp starts: the first start of a
brain has 10 minutes, pull included, and a longer pull is cut and begun again.

**The workers have no compiler, `make`, Python, Node.js, Go, `jq`, `ssh` or `unzip`**, and can't install packages; they
have `git`, `curl`, `bash`, Perl and the basic Unix tools. If yours need more, add it in `wisp.Dockerfile`, after the
`FROM ${BASE}` line, and take care that the image still runs as user 65532.

## Key and secrets

Wisp encrypts its secrets with a key-encryption key (KEK). It comes as a **file**, never as a value in `compose.yaml` or
`.env`, where `docker inspect` shows it. The file is outside the secrets folder and not under `/run/secrets`, owned by
user 65532, mode 0400. To make a new one:

```sh
mkdir -m 0700 key && mkdir -m 0755 secrets
docker run --rm --user 0 --network none -v "$PWD/key:/key" --entrypoint sh wisp:claude -c \
  'set -eu; umask 077; test ! -e /key/kek; head -c 32 /dev/urandom | base64 > /key/kek; chown 65532:65532 /key/kek; chmod 0400 /key/kek'
```

**Back the key up now**, somewhere else than the data's backups. Without it every stored secret is lost.

Other secrets are files in `secrets/`, one per name, or are set later on the console's Secrets page. A file is used as it
is, so write no line break at its end. Claude Code's credential is `CLAUDE_CODE_OAUTH_TOKEN` (from `claude setup-token`)
or `ANTHROPIC_API_KEY`. **Use the token when workers are on:** with an API key, a worker of the pinned Claude Code stops
at its question whether to use the key, and does nothing until someone answers in the console.

```sh
read -rs TOKEN && printf %s "$TOKEN" > secrets/CLAUDE_CODE_OAUTH_TOKEN; unset TOKEN
docker run --rm --user 0 --network none -v "$PWD/secrets:/s" --entrypoint sh wisp:claude -c \
  'chown 65532:65532 /s/* && chmod 0400 /s/*'
```

On a rootless daemon these files then belong to a host id that only the daemon's containers use. The daemon's user
changes or deletes them the same way, from a container.

## First start

With a new Wisp (for an existing one, see [Moving an existing data folder](#moving-an-existing-data-folder)): write
`wisp.setup.yaml` from [`wisp.setup.example.yaml`](../wisp.setup.example.yaml), with `brain.image: wisp-brain:claude`.
Then:

```sh
docker compose run --rm -v "$PWD/wisp.setup.yaml:/setup.yaml:ro" wisp seed --setup /setup.yaml
docker compose run --rm wisp account add <username>      # asks for a password
docker compose up -d
docker compose ps                                        # healthy
```

The file must be readable by others (mode 0644), and it holds no secrets. While wisp runs, use
`docker compose exec wisp wisp account …` instead of `run`.

## The proxies

Wisp speaks plain HTTP and publishes no port. Your reverse proxy joins the network `edge` with a **fixed address**, and
`--trusted-proxies` names that address, so that wisp takes the visitor's address from `X-Forwarded-For`: sign-in
throttling and the audit log depend on it ([console.md](console.md#accounts-and-sign-in)).

With a tunnel in front of the reverse proxy there are two hops, and **both must be trusted**: wisp trusts the reverse
proxy and the tunnel; the reverse proxy trusts the tunnel and keeps the `X-Forwarded-For` it sent, adding the tunnel's
address. In a `compose.override.yaml`, with Caddy as the reverse proxy:

```yaml
services:
  proxy:
    image: <caddy-image>@sha256:<digest>
    restart: unless-stopped
    volumes: [./Caddyfile:/etc/caddy/Caddyfile:ro]
    networks: {edge: {ipv4_address: 192.0.2.2}}
  tunnel:                          # sends its traffic to http://proxy:8080
    image: <tunnel-image>@sha256:<digest>
    restart: unless-stopped
    networks: {edge: {ipv4_address: 192.0.2.3}}
```

```text
{
	servers {
		trusted_proxies static 192.0.2.3/32
	}
}
:8080 {
	reverse_proxy wisp:8740
}
```

- **A reverse proxy that doesn't trust the tunnel** replaces the header, and every visitor has the tunnel's address: they
  share one sign-in throttle.
- **Never list a hop that adds no address** to the header (one that passes TCP through, say): wisp would believe the next
  entry, which the visitor may have written.
- **No client may have an address in a trusted range**: list single addresses, never `edge`'s whole subnet, a private
  range, `0.0.0.0/0` or `::/0`. The networks' gateway (`192.0.2.1`) counts as a client: a request through a published
  port comes from there, whoever sent it. So don't publish wisp's port, and never trust the gateway.
- With one proxy, list only that one.

## Resources

| Limit | Example | Where |
|---|---|---|
| wisp's container: the server, a Front per assistant, every worker | 4 GB, 2 CPUs, 1024 processes | `compose.yaml` |
| Each brain container: one per operator, and one per playground in use | 2 GB, 2 CPUs, 512 processes | `--brain-memory`, `--brain-cpus`, `--brain-pids` |
| The daemon's user: all of the above, the daemon and the proxies | 9 GB, 4 CPUs, 4096 processes | [the slice](#limits) |

The memory is for one operator: 4 GB, two brain containers and 1 GB for the rest. Add 4 GB for each further one. On a
smaller server, turn the playground off first, then lower the limits.

Measured with a stand-in for the model, so with the real Claude Code but almost empty conversations. Real ones need more:
take these numbers as the least. They are resident memory, summed over a container's processes, so shared pages count
more than once.

| State | wisp's container | Brain container |
|---|---|---|
| Started, nobody has written yet (playground on) | 170 MB | none |
| One operator's assistant running, idle | 300 MB | 2 MB |
| and one idle worker | 480 MB | 2 MB |
| and three brain turns at once | 90 MB more | 420 MB |
| and six brain turns at once | 170 MB more | 840 MB |

So a Front takes about 120 MB, a brain turn 140 MB and a worker 180 MB, before any real work; what a worker runs comes on
top. **Wisp caps neither the turns nor the workers**: at a container's limit the kernel kills a process, and that turn or
worker fails. On disk, a worker leaves about 24 MB in the data volume until its conversation is deleted (`keep` in the
conversations settings).

Stopping took 4 to 7 seconds when idle, 10 seconds with three brain turns, and 24 seconds with three turns and a worker.

## Go-live checks

The daemon must enforce the limits, and `docker inspect` can't tell: it shows them either way. Run this throwaway
project once, and again after a change to the host. In an empty directory, `compose.yaml`:

```yaml
name: limits-check
services:
  check:
    image: wisp:claude
    pull_policy: never
    network_mode: none
    entrypoint: [bash, -c]
    mem_limit: 64m
    memswap_limit: 64m
    cpus: 0.5
    pids_limit: 32
```

```sh
docker compose run --rm check 'head -c 200m /dev/zero | tail -n 1 | wc -c'
docker compose run --rm check 'for i in $(seq 60); do sleep 3 & done; wait; echo all 60 started'
docker compose run --rm check 'time timeout 5 sh -c "while :; do :; done"'
docker compose run --rm check 'cd /sys/fs/cgroup && head memory.max memory.swap.max pids.max cpu.max'
docker compose down
```

| Check | Enforced | Not enforced |
|---|---|---|
| Memory | not `209715200` (`tail` is killed) | `209715200` |
| Processes | `fork: … Resource temporarily unavailable` | `all 60 started` |
| CPU | `user` and `sys` together about 2.5 s | about 5 s |
| Values | `67108864`, `0`, `32`, `50000 100000` | other values, or no such files |

Then, with wisp running:

1. `docker compose exec wisp cat /sys/fs/cgroup/memory.max` prints wisp's own limit, and
   `docker exec <brain-container> cat /sys/fs/cgroup/memory.max` the brain's. As root on the host,
   `systemctl show user-<uid>.slice -p MemoryMax -p MemoryCurrent` shows the daemon's, and a current value that grows
   when a container uses memory.
2. The log (`docker compose logs wisp`) has no `can't enforce container limits` and no `brain workers are off`.
3. The firewall holds, from wisp's container (the workers) and from a brain's. For the host's own address, another
   machine's and the router's, on a port that is open there, both of these must fail, and the last must work:

   ```sh
   docker compose exec wisp curl -m 5 -sS -o /dev/null http://<address>:<port>
   docker exec <brain-container> curl -m 5 -sS -o /dev/null http://<address>:<port>
   docker exec <brain-container> curl -m 5 -sS -o /dev/null https://api.anthropic.com
   ```

4. Sign in through the public address, then look at the Audit page: it shows your own address, not a proxy's. A request
   with a made-up header (`curl -H 'X-Forwarded-For: 203.0.113.99' …`) shows your address too.
5. The Health page is all right, and the assistant answers a message and does a small job.
6. `docker compose stop wisp` ends within the 90 seconds, and `docker ps -aq --filter label=wisp.brain.owner` prints
   nothing. Start it again: you are still signed in.

## Moving an existing data folder

From a Wisp that ran elsewhere. Read it to the end first.

1. **Stop the old Wisp**, make sure that nothing starts it again, and **copy the whole folder cold**: the database with
   its `wisp.db-wal`, `attachments/`, `audio/`, `telegram/` and the rest. A copy taken while Wisp runs may be broken: TDLib
   and SQLite are writing. The brain's conversations are in Docker volumes (`wisp-brain-<operator>`): copy those as in
   [Backup](#backup).
2. **Bring the same key.** Put it at `key/kek` (owner 65532, mode 0400). A folder used with `serve --dev` has it in
   `dev.kek`, which a plain `serve` doesn't read. Keep the key out of the data's archive.
3. Create the volume and fill it, with the copy in `./data`. **Everything must belong to 65532**: when only the
   database's owner is right, wisp starts and the workers stay off, with one warning in the log.

   ```sh
   docker compose up --no-start
   docker run --rm --user 0 --network none -v wisp_data:/data -v "$PWD/data:/old:ro" --entrypoint sh wisp:claude -c \
     'set -eu; test -z "$(ls -A /data)"; cp -a /old/. /data/; rm -rf /data/dev.kek /data/lib /data/herdr /data/run; chown -R 65532:65532 /data; chmod 0700 /data'
   ```

   `lib`, `herdr` and `run` hold the old machine's libraries, sockets and terminals. Don't `seed`.
4. **Check the key:** `docker compose run --rm wisp account list` lists the accounts. With a wrong key it says
   `keys are not wrapped by this key wrapper` and stops, and so does `serve`; nothing is changed.
5. **Name the brain's image.** The stored setup still names the old one:

   ```sh
   docker compose run --rm -T wisp config get settings brain > brain.json    # set "image": "wisp-brain:claude"
   docker compose run --rm -T wisp config put settings brain < brain.json
   ```

   Change MCP and SSO addresses that pointed at the old machine (`localhost`) the same way, or later in the console.
   Secrets that came from the old machine's environment, and a Claude Code login there, don't move: add them as files.
6. **Start without Telegram first.** Do the same with `settings telegram`, setting `"enabled": false`, and start wisp.
   Sign in, look at the conversations and the Health page, and send a message in the web chat. Reminders and timers that
   fell due in between fire at once.
7. **Then turn Telegram on**, on the console's Telegram page or by setting `"enabled": true` again. The session continues
   without a login. **A Telegram session runs in one process at a time**: from here on the old Wisp must never start
   again, or Telegram may end the session for both. Don't log out on the old machine either: that ends the session too.

**Going back.** Before step 7, start the old Wisp again: nothing of its own has changed (what was said to the new one is
not in it). After step 7, stop the new one for good first, then take a cold copy of its volume back to the old machine,
with the same key and the same release of Wisp. If the new data can't be used, the old folder still works, without
what happened since, and Telegram may ask for a login. Keep the old folder and its key until a backup of the new one has
been restored once.

## Backup

Back up cold: stop wisp, copy the volumes, start it.

```sh
umask 077; mkdir -p backup
docker compose stop wisp
for v in wisp_data $(docker volume ls -q --filter name=wisp-brain-); do
  docker run --rm --user 0 --network none -v "$v:/v:ro" --entrypoint tar wisp:claude \
    -C /v --numeric-owner -cz . > "backup/$v.tgz"
done
docker compose start wisp
```

An archive holds every conversation and a logged-in Telegram session: encrypt it before it leaves the server. The key is
not in it; keep it elsewhere.

To restore, on a daemon where wisp does not run, make the volumes and fill each **empty** one:

```sh
docker compose up --no-start
docker run --rm -i --user 0 --network none -v wisp_data:/v --entrypoint sh wisp:claude -c \
  'test -z "$(ls -A /v)" && tar -C /v --numeric-owner -xzp' < backup/wisp_data.tgz
```

and the same for each `wisp-brain-<operator>` (`docker volume create` it first). Test a restore on a daemon of its own,
with Telegram turned off (step 6 above) before the first start.

## Update

1. Read the release's changelog, and take its `deploy/` files: the Claude Code pin is in them. Put the new digests in
   `.env` and keep the old ones.
2. `docker compose --profile images build`. The running wisp goes on; the downloads happen here.
3. Make a [backup](#backup).
4. `docker compose up -d`. The new wisp brings the database up to date and starts brains from the new image.

**Going back** needs the backup: wisp changes its database only forwards, so an older wisp must not open one that a newer
wisp has used. Put the old digests and `deploy/` files back, build, remove the volumes' contents and restore.
`docker image prune` removes the images no longer used.

## What was tried

This page was rehearsed on 2026-12-22 with made-up data, on a rootless Docker 29.7 daemon without cgroups, with local
builds of the images in a throwaway registry and a stand-in for the model's API.

**Run, and working as described:** building the two images by digest; making the key and the secret files; seed, account
and start; sign-in through two reverse proxies in a row, with the visitor's address in the log and the audit log also for
a made-up `X-Forwarded-For`; a chat answer, brain jobs and a worker, against the stand-in; no connection from a brain
container to wisp's; stopping within the grace period with no brain container left; a restart with the sign-in and the
brain's sessions kept, and cut jobs begun again; a new socket in the mounted directory; backup and restore into an empty
volume; the move of a data folder; a wrong, a missing and a too open key, each refused; switching `telegram` off before
the first start.

**Not run:**

- everything under [Host](#host): the user, the delegation, the slice and the daemon's unit (its syntax was checked), on
  a real systemd host. The same goes for the split setup in [container.md](container.md#the-docker-daemon), with wisp on
  the host's own daemon;
- **enforced limits**: the daemon enforced none, so the go-live checks have only shown their "Not enforced" column;
- the firewall, and a real tunnel;
- a real model turn, and with it the memory of real conversations;
- Telegram: a login, a call, and a session that moves with its data folder;
- the published images, and an update from one release to the next.
