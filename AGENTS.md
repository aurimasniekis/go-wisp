# AGENTS.md — working in go-wisp

Wisp is a self-hosted personal assistant: the operator talks to one assistant persona across the web,
Telegram (text, voice notes, voice and video calls), a desktop companion and an API. It is being rebuilt from
scratch. **Today the Front and the first brain are built** ([`docs/front.md`](docs/front.md),
[`docs/brain.md`](docs/brain.md)): their setup in SQLite, the hub joining them (`internal/hub`) and a terminal
chat; the brain's sessions get the operator's MCP servers from the setup. Workers, stored state and the
gateways are not built.

**Read first:** [`docs/dev/conventions.md`](docs/dev/conventions.md) has the house style, where each choice
comes from, the open questions and every deliberate deviation from the sibling projects.

## System overview

The assistant has three layers:

- **Front**: the assistant's voice: one long-lived session per operator that talks on every source and hands
  work to the brain ([`docs/front.md`](docs/front.md)).
- **Brain**: does the work: several sessions per operator, each one job, woken by the Front, schedules, Pulse
  events, the API and its workers ([`docs/brain.md`](docs/brain.md)).
- **Workers**: interactive Claude Code sessions the brain starts for coding and other long work.

They run in four kinds of process:

- **server**: the Go binary `wisp` (`cmd/wisp`). It holds the Front, the brain, the gateway, memory
  and one SQLite file.
- **node**: Node agents that run the Claude Code sessions for the brain and its workers.
- **companion**: the Rust desktop companion (`companion/`): the persona's avatar, microphone and push-to-talk.
- **UI**: the TypeScript web UI (`ui/`).

The persona itself is data (a persona bundle), not code.

## Layout

- `cmd/wisp/`: the single Go binary: `seed`, `import`, `chat`, `items`; `serve`, `node` and `ctl` come later.
- `internal/`: the Go packages (`front`, `front/claude`, `setup`, `persona`, `trace`, `store`).
- `migrations/`: SQLite schema migrations, embedded in the binary.
- `personas/default/`: the neutral default persona bundle (the only tracked one).
- `companion/`: Rust desktop companion (Cargo workspace, later). `rust-toolchain.toml` pins the toolchain.
- `ui/`: TypeScript web UI (later). `package.json` pins pnpm; `.node-version` pins Node.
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

`make check` runs `fmt-check`, `vet`, `lint` (golangci-lint, actionlint), `gen-check`, `race`, `vuln`,
`leak-check`, `companion-check`, `ui-check` and `build`. The companion and UI checks skip, with a message,
until `companion/Cargo.toml` or `ui/pnpm-lock.yaml` exists. CI runs the same targets.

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
  Tests use stdlib `testing`, table-driven with `t.Run`; no testify.
- Lint: golangci-lint v2 (`.golangci.yml`), formatted with gofmt. Version pins for every tool are in the
  `Makefile` and nowhere else.
- The version is injected at build time with `-X main.version=…` (`make build`, GoReleaser).
- Workflows pin every action by full commit SHA with a `# vX.Y.Z` comment, start from
  `permissions: contents: read` and check out with `persist-credentials: false`.
- Releases: GoReleaser on `v*` tags only, as a draft GitHub release. Never create, move or delete tags.
- `CHANGELOG.md` follows Keep a Changelog; add user-visible changes under **Unreleased**.
- Docs: plain, precise English. Every command and configuration key shown must exist.

## Git

- Work on a branch named `<type>/<topic>` (for example `feat/gateway-telegram`) and open a pull request
  against `main`; never push to `main` directly. Push only when the operator allows it.
- Commits and pull request titles are Conventional Commits (`feat(gateway): …`, `fix(store): …`; repo-wide
  changes use `build`, `ci`, `docs`, `test` or `chore`). Pull requests are squash-merged.
- Sign off every commit (`git commit -s`, DCO).
- Stage only the files you changed, by explicit path.
