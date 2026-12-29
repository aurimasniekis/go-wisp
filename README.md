# Wisp

Wisp is a self-hosted personal assistant. Its operator talks to one assistant persona across the web, Telegram
(text, voice notes, and voice and video calls), a desktop companion and an API. One Go server, `wisp`, holds
the assistant's voice, its thinking and its background work (Claude Code sessions), along with the gateways,
voice, a web console and a single SQLite file. A Rust desktop companion will give the persona an avatar, a
microphone and push-to-talk.

## Status

Early days: 0.1.0 is the first release, and things may still change between minor versions. Built: the Front, the
assistant's voice, and the brain, which does the work ([docs/front.md](docs/front.md), [docs/brain.md](docs/brain.md));
interactive workers; voice ([docs/voice.md](docs/voice.md)); the Telegram gateway with chat, voice notes and calls
([docs/gateways.md](docs/gateways.md)); and `wisp serve`, the web console with accounts, roles, SSO, the playground,
health and metrics ([docs/console.md](docs/console.md)); the server side of the iOS app, with the brain's work, its
workers and their terminals ([docs/ios-app.md](docs/ios-app.md)). The app itself is not in this repository. Container
images without Claude Code are published on version tags ([docs/container.md](docs/container.md)), and
[docs/deployment.md](docs/deployment.md) explains how to run them on a server. Wisp is a rebuild from scratch; nothing
carries over from the earlier system except the persona, which lives outside this repository.

## Layout

| Path | What lives there |
|---|---|
| `cmd/wisp/` | The single Go binary: `serve`, `seed`, `import`, `chat`, `items`, `account`, `feedback`, `telegram`, `config`, `openapi`. |
| `internal/` | The Go packages: the assistant (`front`, `brain`, `hub`, `worker`, …), voice, the Telegram gateway and the console. |
| `api/` | The console API's OpenAPI description, generated. |
| `migrations/` | The SQLite schema migrations, embedded in the binary. |
| `personas/default/` | The neutral default persona bundle; your own stays outside the repository. |
| `companion/` | The Rust desktop companion (a Cargo workspace, later). |
| `ui/` | The TypeScript web UI. |
| `scripts/` | Repository automation. |
| `docs/` | Design docs; `docs/dev/` has the contributor docs. |

Other top-level folders are added when their first real content lands, not as placeholders.

## Trying it

You need the `claude` CLI, logged in.

```sh
cp wisp.setup.example.yaml wisp.setup.yaml   # edit the operator; it is gitignored
go run ./cmd/wisp seed                       # stores it in data/wisp.db
go run ./cmd/wisp chat                       # /help lists the commands
go run ./cmd/wisp items                      # everything the Front did, as JSON lines
make serve                                   # the console on http://127.0.0.1:8740
```

## Development

You need Go 1.27.5, Python 3 for the leak check, Node 26 with pnpm 11 (through corepack, which you install with npm) for
`ui/`, and, once that project exists, Rust stable for `companion/`.

```sh
make tools   # install the pinned linters into .bin/
make check   # everything CI runs
```

`make check` changes no files: unformatted code fails it, and `make fmt` fixes that. It runs `go vet`,
golangci-lint, actionlint, the generated-code drift check, the Go tests with and without the race detector, govulncheck,
the leak check, the companion check (skipped while it has no project), the UI checks and the build. [CONTRIBUTING.md](CONTRIBUTING.md) has the rest, and [docs/dev/conventions.md](docs/dev/conventions.md)
explains where each convention comes from. Changes reach `main` through a pull request from a branch named
`<type>/<topic>`; nothing is committed straight to `main`.

## Licensing

- The code is licensed under the [Apache License 2.0](LICENSE); see also [NOTICE](NOTICE).
- Third-party assets keep their own licences, recorded next to them and in NOTICE.
- Nothing game-derived or otherwise non-redistributable is ever committed: no ripped models, voices, art or
  text. Private persona bundles and assets stay outside the repository: `.gitignore` lets only
  `personas/default/` be tracked under `personas/`, and ignores `private/`.
