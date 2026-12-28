# AGENTS.md — working in go-wisp

Wisp is a self-hosted personal assistant: the operator talks to one assistant persona across the web, Telegram (text,
voice notes, voice and video calls), a desktop companion and an API. It is being rebuilt from scratch. **Built today:**
the Front and the brain ([`docs/front.md`](docs/front.md), [`docs/brain.md`](docs/brain.md)) joined by the hub;
interactive Claude Code workers with terminal recordings; voice (speech to text, text to speech, the voice-line store;
[`docs/voice.md`](docs/voice.md)); the Telegram gateway with chat, voice notes and calls
([`docs/gateways.md`](docs/gateways.md)); the server side of the iOS app, the channel `ios`
([`docs/ios-app.md`](docs/ios-app.md)); and `wisp serve`, the console: its API, web UI, accounts and roles, SSO,
secrets, playground, health and metrics ([`docs/console.md`](docs/console.md)). Not built: the desktop companion, the
avatar's video in calls, and OpenAI-compatible speech (waiting on go-x).

**Read first:** [`docs/dev/conventions.md`](docs/dev/conventions.md) has the house style, where each choice
comes from, the open questions and every deliberate deviation from the sibling projects.

## System overview

The assistant has three layers:

- **Front**: the assistant's voice: one long-lived session per operator that talks on every source and hands
  work to the brain ([`docs/front.md`](docs/front.md)).
- **Brain**: does the work: several sessions per operator, each one job, woken by the Front, schedules, Pulse
  events, the API and its workers ([`docs/brain.md`](docs/brain.md)).
- **Workers**: interactive Claude Code sessions the brain starts for coding and other long work, in
  terminals (go-x `herdr/core`) that are recorded for live view and replay.

They run as:

- **server**: the Go binary `wisp` (`cmd/wisp`). It holds the Front, the brain, the workers, the gateways,
  voice, the console's API and one SQLite file. The brain's sessions run in a container (`make brain-image`).
- **UI**: the TypeScript web UI (`ui/`), served by `wisp serve`.
- **companion**: the Rust desktop companion (`companion/`, not built yet): the persona's avatar, microphone
  and push-to-talk.

The persona itself is data (a persona bundle), not code.

## Layout

- `cmd/wisp/`: the single Go binary: `serve`, `seed`, `import`, `chat`, `items`, `account`, `feedback`,
  `telegram`, `config`, `openapi`, `hook`.
- `internal/`: the Go packages. The assistant: `front`, `brain`, `hub`, `live`, `worker`, `assistant`,
  `tools`, `persona`, `status`. Voice and gateways: `voice`, `audiostore`, `telegram`. The console: `api`,
  `signin`, `accounts`, `secrets`, `config`, `prompts`, `setup`, `conversation`, `feedback`, `playground`,
  `terralink`, `obs`. Storage and items: `store`, `trace`. The iOS app's log, files and gateway: `applog`, `appfiles`,
  `iosapp`.
- `migrations/`: SQLite schema migrations, embedded in the binary.
- `personas/default/`: the neutral default persona bundle (the only tracked one).
- `companion/`: Rust desktop companion (Cargo workspace, later). `rust-toolchain.toml` pins the toolchain.
- `ui/`: TypeScript web UI (React, Mantine, TanStack Router and Query; the API client is generated from
  `api/openapi.json`). `package.json` pins pnpm; `.node-version` pins Node.
- `deploy/`: the Compose example and the Dockerfiles that add Claude Code ([`docs/deployment.md`](docs/deployment.md)).
- `scripts/`: repository automation (`leak-check.py`).
- `docs/`: design docs; `docs/dev/` for contributor docs.

Don't create empty or placeholder folders: a folder is added with its first real content.

## The gate

```sh
make tools   # once per clone: pinned golangci-lint, govulncheck, actionlint in .bin/
make check   # everything CI runs
make serve   # build the UI and wisp, seed data/wisp.db if empty, run the console on 127.0.0.1:8740 (--dev)
make serve-dev  # the same API, with the UI from Vite (hot reload) on localhost:5173
```

`make check` runs `fmt-check`, `vet`, `lint` (golangci-lint, actionlint), `gen-check`, `leak-check`, `race`, `full-size`,
`vuln`, `companion-check`, `ui-check` and `build`. The companion check skips, with a message, until
`companion/Cargo.toml` exists. CI runs the same targets.

`make gen` regenerates `api/openapi.json` and the rest; then `cd ui && pnpm gen:api` regenerates the UI's API
types and the route tree. `gen-check` compares against the committed tree, so it fails while generated files
are uncommitted.

## Rules

- **Neutral naming.** Code says `front`, `assistant` and `persona`. Never use a particular persona's name in
  code, package names, identifiers, file names, tests, docs or commit messages: personas are bundles that
  live outside this public repository.
- **No private assets.** Never commit private persona bundles, personal data, credentials, private
  infrastructure details or anything non-redistributable (game-derived art, models, voices or text
  included). Under `personas/` only `personas/default/` can be tracked; `private/` is ignored at any depth. `make leak-check` fails
  on names from the hashed deny-list.
- **Every change passes `make check`.** Don't skip or weaken a check to make it pass; fix the cause, or record
  the reason in `docs/dev/conventions.md`.
- **Keep changes small.** One concern per pull request.
- **No product code without a design.** Add design docs to `docs/` before the code they describe.
- **Offline tests.** No network in tests; use fakes and fixtures.
- **Generated files** are never edited by hand; `make gen` regenerates them and `make gen-check` catches drift.

## Conventions

- Go 1.27.5 (`go.mod`, no `toolchain` line), one module `github.com/aurimasniekis/go-wisp`, stdlib first.
  Generic code belongs in go-x (`github.com/aurimasniekis/go-x`), not here; ask for a missing piece there.
  TDLib and NTgCalls bindings stay in go-wisp (`internal/telegram`).
  Tests use stdlib `testing`, table-driven with `t.Run`; no testify.
- Lint: golangci-lint v2 (`.golangci.yml`), formatted with gofmt. Version pins for every tool are in the
  `Makefile` and nowhere else.
- The version is injected at build time with `-X main.version=…` (`make build`, GoReleaser).
- Workflows pin every action by full commit SHA with a `# vX.Y.Z` comment, start from
  `permissions: contents: read` and check out with `persist-credentials: false`.
- Releases: on `v*` tags only. GoReleaser makes a draft GitHub release; the images go to Docker Hub
  (`scripts/publish-images.sh`). Never create, move or delete tags.
- `CHANGELOG.md` follows Keep a Changelog; add user-visible changes under **Unreleased**.
- Docs: plain, precise English. Every command and configuration key shown must exist.

## Git

- Never commit straight to `main`, before the first release or after it. Work on a branch named
  `<type>/<topic>` (for example `feat/gateway-telegram`), push the branch to the repository's GitHub remote and open
  a pull request against `main`. Push only when the operator allows it. Dependabot opens its dependency updates as pull requests the same way.
- Commits and pull request titles are Conventional Commits (`feat(gateway): …`, `fix(store): …`; repo-wide
  changes use `build`, `ci`, `docs`, `test` or `chore`). Pull requests are squash-merged.
- Sign off every commit (`git commit -s`, DCO).
- Stage only the files you changed, by explicit path.
