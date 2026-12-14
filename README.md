# Wisp

Wisp is a self-hosted personal assistant. Its operator talks to one assistant persona across the web, Telegram
(text, voice notes, and voice and video calls), a desktop companion and an API. One Go server, `wisp`, holds
the assistant's voice, its thinking and its background work, along with the gateway, memory and a single
SQLite file, and Node agents run the Claude Code sessions it needs. A Rust desktop companion gives the persona
an avatar, a microphone and push-to-talk, and a TypeScript web UI serves the browser.

## Status

Early. The Front, the assistant's voice, and the brain, which does the work, run from the terminal: `wisp seed`
stores a setup in SQLite, `make brain-image` builds the brain's sandbox, and `wisp chat` talks to both
([docs/front.md](docs/front.md), [docs/brain.md](docs/brain.md)). The gateways are being built. Wisp is a
rebuild from scratch; nothing carries over from the earlier system except the persona, which lives outside this
repository.

## Layout

| Path | What lives there |
|---|---|
| `cmd/wisp/` | The single Go binary: `seed`, `import`, `chat`, `items`; `serve`, `node` and `ctl` later. |
| `internal/` | The Go packages: `front` (and `front/claude`), `setup`, `persona`, `trace`, `store`. |
| `migrations/` | The SQLite schema migrations, embedded in the binary. |
| `personas/default/` | The neutral default persona bundle; your own stays outside the repository. |
| `companion/` | The Rust desktop companion (a Cargo workspace, later). |
| `ui/` | The TypeScript web UI (later). |
| `scripts/` | Repository automation. |
| `docs/` | Design docs; `docs/dev/` has the contributor docs. |

Other top-level folders are added when their first real content lands, not as placeholders.

## Trying the Front

You need the `claude` CLI, logged in.

```sh
cp wisp.setup.example.yaml wisp.setup.yaml   # edit the operator; it is gitignored
go run ./cmd/wisp seed                       # stores it in data/wisp.db
go run ./cmd/wisp chat                       # /help lists the commands
go run ./cmd/wisp items                      # everything the Front did, as JSON lines
```

## Development

You need Go 1.27.5, Python 3 for the leak check, and, once those projects exist, Rust stable for `companion/`
and Node 24 with pnpm 11 (through corepack) for `ui/`.

```sh
make tools   # install the pinned linters into .bin/
make check   # everything CI runs
```

`make check` changes no files: unformatted code fails it, and `make fmt` fixes that. It runs `go vet`,
golangci-lint, actionlint, the generated-code drift check, the Go tests with the race detector, govulncheck,
the leak check, the companion and UI checks (skipped while those directories have no project) and the
build. [CONTRIBUTING.md](CONTRIBUTING.md) has the rest, and [docs/dev/conventions.md](docs/dev/conventions.md)
explains where each convention comes from.

## Licensing

- The code is licensed under the [Apache License 2.0](LICENSE); see also [NOTICE](NOTICE).
- Third-party assets keep their own licences, recorded next to them and in NOTICE.
- Nothing game-derived or otherwise non-redistributable is ever committed: no ripped models, voices, art or
  text. Private persona bundles and assets stay outside the repository: `.gitignore` lets only
  `personas/default/` be tracked under `personas/`, and ignores `private/`.
