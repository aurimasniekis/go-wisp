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
root for the steps marked so. On Debian and Ubuntu also install `uidmap`, `dbus-user-session` and
`systemd-container` (it has `machinectl`).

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

- The brain has a network of its own (`--brain-network`), but the workers are in wisp's container, and they can start
  containers of their own. So match traffic by **user id** on the host: the daemon user's **and its whole `/etc/subuid`
  range**. Containers on Docker's networks send as the daemon's user. A `--network host` container is, since Docker Engine
  29.5, on the host's real network, and a process in it that isn't root sends with an id from the range.
  `grep '^<daemon-user>:' /etc/subuid` prints `<daemon-user>:<first>:<count>`; the range ends at `<first>+<count>-1`.
- Cover IPv4 and IPv6, loopback included: the host's own addresses as well as its neighbours'.
- Let through what is needed: DNS to the host's resolver (which may be `127.0.0.53`), HTTPS to the model's API and your
  MCP servers, Telegram (TCP, and UDP for calls), Pulse, the speech providers, the sites the brain and workers should
  reach and, because builds run as the same user, the image registry and `downloads.claude.ai`. An MCP server on the
  local network needs an exception for its address and port only.

An example for nftables, which allows the public internet and rejects the host and the local network. **It has not been
tried**; only its syntax was checked.

```text
table inet wisp {
	chain output {
		type filter hook output priority filter; policy accept;
		meta skuid { <uid>, <first>-<last> } jump daemon
	}
	chain daemon {
		ct state established,related accept
		ip daddr <resolver> meta l4proto { tcp, udp } th dport 53 accept
		ip daddr <mcp-address> tcp dport <port> accept
		fib daddr type local reject
		ip daddr { 10.0.0.0/8, 100.64.0.0/10, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/4 } reject
		ip6 daddr { fc00::/7, fe80::/10, ff00::/8 } reject
		ip6 daddr <local-public-prefix> reject
	}
}
```

The last line is for a local network with public addresses, as is usual with IPv6; drop the lines you don't need.
[Go-live checks](#go-live-checks) has the commands to test the result.

**Load the rules at boot, before the daemon's user starts.** Rules loaded by hand are gone after a reboot, and nothing
reports that. As root, put the table in `/etc/wisp/firewall.nft`, with these two lines above it, so that loading the file
again replaces the table instead of adding every rule a second time:

```text
table inet wisp
delete table inet wisp
```

Then `/etc/systemd/system/wisp-firewall.service`, and a drop-in that keeps the daemon's user from starting without it,
`/etc/systemd/system/user@<uid>.service.d/wisp.conf`. Neither has been tried on a real host.

```ini
[Unit]
Description=Firewall rules for Wisp
After=nftables.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft -f /etc/wisp/firewall.nft
ExecReload=/usr/sbin/nft -f /etc/wisp/firewall.nft

[Install]
WantedBy=multi-user.target
```

```ini
[Unit]
Requires=wisp-firewall.service
After=wisp-firewall.service
```

Run `systemctl daemon-reload && systemctl enable --now wisp-firewall`, and after a change to the file
`systemctl reload wisp-firewall` (a restart or stop of the unit restarts or stops the daemon and wisp too). After a
failed or stopped `wisp-firewall`, start it and then the daemon's user again with `systemctl start user@<uid>`.

**A file that begins with `flush ruleset`**, as Debian's default `/etc/nftables.conf` does, deletes every table when
`nftables.service` loads or reloads it, and Debian's unit does the same when it is stopped: these, and the rules of the
host's own Docker. Don't reload it on a running host; if you did, reload `wisp-firewall` and restart the host's Docker,
if it has one.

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
(umask 077; read -rs TOKEN && printf %s "$TOKEN" > secrets/CLAUDE_CODE_OAUTH_TOKEN)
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
  port comes from there, whoever sent it. So with proxies on `edge`, don't publish wisp's port or trust the gateway.
- With one proxy, list only that one.

### A reverse proxy outside this daemon

A proxy that isn't a container of this daemon needs a published port. Add it in a `compose.override.yaml`, and put the
address to publish on and the one proxy to trust, `edge`'s gateway, in `.env`:

```yaml
services:
  wisp:
    ports: ["${WISP_PUBLISH_ADDRESS:?set WISP_PUBLISH_ADDRESS in .env}:8740:8740"]
```

```sh
WISP_PUBLISH_ADDRESS=127.0.0.1
WISP_TRUSTED_PROXIES=192.0.2.1/32
```

- **A proxy that runs directly on the host** connects to `127.0.0.1`.
- **A proxy in a container of another daemon** (the host's own) can't reach the host's loopback. Publish on the host's
  address on `docker0`, that daemon's default bridge, which the proxy reaches as `host.docker.internal` (in Compose:
  `extra_hosts: ["host.docker.internal:host-gateway"]`; it means `docker0`, not the bridge of the proxy's own network).
  The address must exist when wisp's container starts: `restart: unless-stopped` doesn't retry a failed start, so if the
  rootless daemon starts first after a reboot, wisp stays down. Start the daemon's user after that daemon, with
  `After=docker.service` in the `[Unit]` section of [the drop-in](#firewall) (not tried), and check with a reboot before
  going live. Any other container there, and the host's neighbours if they route to that address, could connect and
  claim an address, so the host's firewall must **let only the proxy reach the port**. With a fixed address for the
  proxy, add this to `/etc/wisp/firewall.nft`, with `table inet wisp-proxy` and `delete table inet wisp-proxy` above it
  (not tried; only its syntax was checked):

  ```text
  table inet wisp-proxy {
  	chain input {
  		type filter hook input priority filter; policy accept;
  		ip daddr <bridge-address> tcp dport 8740 ip saddr != <proxy-address> reject
  	}
  }
  ```

**Never publish on `0.0.0.0` or an address that other machines reach.** Every request through a published port comes from
the gateway, whoever sent it: whoever can connect can claim any address. The proxy must trust its own tunnel and send
**one** address, the visitor's, replacing the header (Caddy: `header_up X-Forwarded-For {client_ip}`, not tried here).
Processes on the host can claim an address too, and so can a worker through the Docker socket unless the firewall stops
it: the audit log's addresses are only as good as that. Sign-in is required on this port as everywhere.

Before going live, request a page through the proxy and directly (from the host, before the rule above is in place), each
with a made-up `X-Forwarded-For`, and compare `client_ip` in wisp's log: the direct request must show the address it made
up, which shows that wisp sees it come from the gateway; through the proxy it must show your own. Without the header, a
direct request must show `192.0.2.1`. If it shows something else, don't trust the gateway.

## Resources

| Limit | Example (9 GB) | 6 GB server | Where |
|---|---|---|---|
| wisp's container: the server, a Front per assistant, every worker | 4 GB, 2 CPUs, 1024 processes | 3 GB | `mem_limit`, `memswap_limit` in `compose.yaml` |
| Each brain container: one per operator, and one per playground in use | 2 GB, 2 CPUs, 512 processes | 1.5 GB | `--brain-memory` (`1536m`), `--brain-cpus`, `--brain-pids` |
| The playground | on | off | `--playground=false` |
| The daemon's user: all of the above, the daemon and the proxies | 9 GB, 4 CPUs, 4096 processes | 6 GB | `MemoryMax` in [the slice](#limits) |

The memory is for one operator: in the first column 4 GB, two brain containers and 1 GB for the rest, and 4 GB more for
each further one. In the second, wisp and one brain leave 1.5 GB. With the playground on, 6 GB would be full.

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
top. Two limits bound how many run at once, each `4` by default; `0` is no limit:

- `--brain-parallel-turns` (`WISP_BRAIN_PARALLEL_TURNS`): brain turns in each brain container, so per operator and per
  playground in use. More turns wait in line.
- `--max-workers` (`WISP_MAX_WORKERS`): workers in wisp's container, over all operators and the playground. The brain is
  refused more, and told what it can do instead.

Lower them on a server with little memory: `compose.yaml` takes both variables from `.env`. They count processes, not
memory, so at a container's limit the kernel still kills one: in wisp's container a worker first, or the core with all
of them (then restart wisp: no worker starts before that). That turn or worker fails, a Front is started afresh, and a
killed wisp or brain container is started again. At the slice's limit the kernel chooses among all containers and the
daemon. On disk, a worker leaves about 24 MB in the data volume until its conversation is deleted (`keep` in the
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

Then, with wisp running. If you [move existing data](#moving-an-existing-data-folder), do what needs a brain container or
a message (the brain's part of 1 and 3, and 5) after its step 7. You can test the brain's network earlier with a
container of your own: `docker run --rm --network wisp-brain --entrypoint sh wisp-brain:claude -c "$t" <address> <port>`.

1. `docker compose exec wisp cat /sys/fs/cgroup/memory.max` prints wisp's own limit, and
   `docker exec <brain-container> cat /sys/fs/cgroup/memory.max` the brain's. As root on the host,
   `systemctl show user-<uid>.slice -p MemoryMax -p MemoryCurrent` shows the daemon's, and a current value that grows
   when a container uses memory.
2. The log (`docker compose logs wisp`) has no `can't enforce container limits` and no `brain workers are off`.
3. The firewall holds, now and again after a reboot of the host. Test TCP connections, not HTTP: `curl` also fails on
   an open port that speaks no HTTP, such as SSH. For the host's own address, another machine's and the router's, take a
   port that is open there, and first see it answer to another user of the host (not the daemon's):

   ```sh
   t='timeout 5 bash -c "</dev/tcp/$0/$1" && echo open || echo blocked'
   sh -c "$t" <address> <port>
   ```

   Then from wisp's container (the workers), from a brain's, and from a host-network container that isn't root, as a
   worker could start. Set `t` again in the daemon user's shell first. All must print `blocked`:

   ```sh
   docker compose exec wisp sh -c "$t" <address> <port>
   docker exec <brain-container> sh -c "$t" <address> <port>
   docker run --rm --network host --user 1000 --entrypoint sh wisp:claude -c "$t" <address> <port>
   ```

   Run the last one for a port on the host's `127.0.0.1` too. And `docker exec <brain-container> sh -c "$t"
   api.anthropic.com 443` must print `open`.

4. Sign in through the public address, then look at the Audit page: it shows your own address, not a proxy's. A request
   with a made-up header (`curl -H 'X-Forwarded-For: 203.0.113.99' …`) shows your address too.
5. The Health page is all right, and the assistant answers a message and does a small job.
6. `docker compose stop wisp` ends within the 90 seconds, and `docker ps -aq --filter label=wisp.brain.owner` prints
   nothing. Start it again: you are still signed in.

## Moving an existing data folder

From a Wisp that ran elsewhere. Read it to the end first.

1. **Before you stop the old Wisp**, let its running jobs finish, and look at the reminders and timers that are due or
   soon due. What is overdue or was cut off is run when the new Wisp starts its assistants, **for real**: cancel what must
   not happen then. Then stop it, make sure that nothing starts it again, and **copy the whole folder cold**: the database
   with its `wisp.db-wal`, `attachments/`, `audio/`, `telegram/` and the rest. A copy taken while Wisp runs may be
   broken: TDLib and SQLite are writing. The brain's conversations are in Docker volumes, one per operator. On the old
   machine, list them, then archive each (`busybox` is a small public image; a misspelled name makes an empty volume):

   ```sh
   docker volume ls -q --filter name=wisp-brain-
   (umask 077; docker run --rm --network none -v wisp-brain-<operator>:/v:ro busybox \
     tar -C /v --numeric-owner -cz . > wisp-brain-<operator>.tgz)
   ```

   Put the archives in `backup/` on the server and restore them as in [Backup](#backup).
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
   Wisp remembers the old paths of earlier workers' folders, so it never deletes them: remove `/data/work` entries yourself
   when you don't need them.
6. **Start with Telegram off.** Before the first start, do the same with `settings telegram`, setting `"enabled": false`.
   If memory is on, set `"enabled": false` in `settings memory` the same way: a dream can otherwise start by itself and
   call the model. Start wisp, sign in, and look at the conversations and the Health page. Signing in and opening the
   console's pages, the chat page included, start no assistant. **Send no chat message** (web chat or API channel): the
   first one starts every operator's assistant. Overdue reminders and timers then fire and cut jobs go on, against real
   services. Results meant for Telegram show in the web chat, marked "Meant for Telegram"
   ([gateways.md](gateways.md#when-a-channel-has-no-gateway)). With Telegram off, after a restart a due reminder waits
   until someone writes in the web chat. Leave the playground alone too: its brain uses your real MCP servers.
7. **Then turn Telegram on**, in the console under Configuration > Settings > Telegram. If you turned memory off, turn
   it on first, on the same page's Memory tab. Turning Telegram on starts the assistants at once, with no message needed:
   what is overdue or cut runs now, and the Pulse feeds are read. A result that is ready before Telegram has connected goes
   to the web chat instead, so look there afterwards. (After `config put` instead of the page, run
   `docker compose restart wisp`: a running wisp doesn't see that change.) The Telegram session continues without a login.
   **It runs in one process at a time**: from here on the old Wisp must never start again, or Telegram may end the session
   for both. Don't log out on the old machine either: that ends the session too.

**Going back.** Before step 7, and if you sent no chat message, start the old Wisp again: what was done in the new one is
not in it. After step 7, stop the new one for good first, then take a cold copy of its volume back to the old machine,
with the same key and the same release of Wisp. If the new data can't be used, the old folder still works, without what
happened since, and Telegram may ask for a login. **The old folder still holds the reminders and cut jobs as not done**:
whatever the new Wisp ran of them, the old one runs a second time. Keep the old folder and its key until a backup of the
new one has been restored once.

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

Restore the database and `attachments/` together, from the same copy. At its start wisp deletes files of the iOS app that
the database has no record of, so before you try an older database on a newer folder, copy the folder.

**The iOS app's files** are in `attachments/` in the data folder, with a file `.app` that says the folder is there. When
the database has files of the app and `.app` is missing, as with a volume that isn't mounted, the app's uploads and
downloads answer `files_missing` and the Health page names the file. If you restored without the data folder and accept
that those files are lost, create it:

```sh
docker compose exec wisp sh -c 'mkdir -p /data/attachments && touch /data/attachments/.app'
```

Each missing file is then marked deleted when the app next asks for it.

## Update

1. Read the release's changelog, and take its `deploy/` files: the Claude Code pin is in them. Carry your own edits of
   `compose.yaml` (the 6 GB sizes, say) over to the new one. Put the new digests in `.env` and keep the old ones.
2. `docker compose --profile images build`. The running wisp goes on; the downloads happen here. The new images take the
   old names, so a brain that starts from now on uses the new one: go on right away.
3. From 0.3.0 or earlier, first verify the audit log's chain on the running wisp: as an admin, open
   `<your console>/api/v1/audit/verify` in the browser where you are signed in, or call it with a token for everything
   your account can do. Keep the `head_seq` and `head_hash` it answers (its Audit page doesn't show them). If it
   answers `ok: false`, keep `broken_at` and `problem` instead. After the update you compare them: the new wisp
   converts the audit log, so it can't be asked for them later, and `before_upgrade.problem` should name the same event.
4. Have at least twice as much free disk space as `wisp.db` is large: an update may write tables anew, and the
   write-ahead log then holds them a second time.
5. `docker compose stop wisp`, and copy the volumes as in [Backup](#backup), without starting it again. Check that you
   have the key-encryption key and that the copy opens, for it is the only way back. Use SQLite's own `sqlite3` on
   files unpacked for this check, never the new `wisp`, which would convert them:

   ```sh
   mkdir backup/check && tar -C backup/check -xzf backup/wisp_data.tgz
   sqlite3 backup/check/wisp.db "PRAGMA integrity_check"    # must say ok
   rm -r backup/check
   ```

6. `docker compose up -d`. The new wisp brings the database up to date and starts brains from the new image. A large
   database takes a while: the console answers only when it is done, and wisp logs each migration.

**From 0.3.0 or earlier, the audit log is converted** to a new hash chain at the first start
([console.md](console.md#audit)). The start logs how far it is every 10,000 events; 100,000 made-up events took about
8 seconds when we tried it. If something restarts wisp when `/healthz` doesn't answer, give it more time for this
start: a start that is stopped begins the conversion again. The Compose example only shows the container as unhealthy
meanwhile.

Once it has started, press "Verify the chain" on the Audit page: it shows whether the old log was intact, and its last
event and hash, which should be the ones you kept (or a later event, if something was recorded in between). If
`before_upgrade` is missing from `GET /api/v1/audit/verify` after an update from 0.3.0, the old log was gone before the
new wisp saw it. The old log stays in the database, which is larger from then on by the size of the log.

**Stop wisp first**, also outside Docker: every `wisp` command that opens the database brings it up to date, so a new
`wisp items` would change it under an old `wisp serve` that still runs.

**When the start fails** at the database, wisp says at which migration and stops. A migration is applied whole or not at
all, so nothing is lost: put right what it names (a full disk, say) and start it again, or go back as below.

**Going back** needs the backup: wisp changes its database only forwards, so an older wisp must not open one that a newer
wisp has used. Put the old digests and `deploy/` files back and build. Then remove the volumes, which deletes their
contents for good (check the archives first), and restore them:

```sh
docker compose down
docker volume rm wisp_data wisp-brain-<operator>    # each operator's
```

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

Also on 2026-12-22, for the later changes to this page, with a build of the image without Claude Code: publishing on a
loopback address and on another address of the host, both of which wisp sees as `edge`'s gateway; signing in and reading
the chat starting no assistant, and the first chat message starting it; the TCP test commands, including a host-network
container that isn't root reaching the host's loopback; and archiving and restoring a brain volume. The nftables examples
were only checked for syntax.

**Not run:**

- everything under [Host](#host): the user, the delegation, the slice and the daemon's unit (its syntax was checked), on
  a real systemd host. The same goes for the split setup in [container.md](container.md#the-docker-daemon), with wisp on
  the host's own daemon;
- **enforced limits**: the daemon enforced none, so the go-live checks have only shown their "Not enforced" column;
- the firewall, a real tunnel, and a proxy in a container of another daemon;
- a real model turn, and with it the memory of real conversations;
- Telegram: a login, a call, and a session that moves with its data folder;
- the published images, and an update from one release to the next.
