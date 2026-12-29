# Contributing to Wisp

- Read [`AGENTS.md`](AGENTS.md) and [`docs/dev/conventions.md`](docs/dev/conventions.md) first. They cover the
  rules, the layout and where each convention comes from.
- Commits follow [Conventional Commits 1.0.0](https://www.conventionalcommits.org/). Pull requests are
  squash-merged, so the pull request title becomes the commit. Add a [`CHANGELOG.md`](CHANGELOG.md) entry under
  **Unreleased** for a change that users notice.
- `make check` must pass. It runs everything CI runs.
- Keep changes small: one concern per pull request.

> License: Apache-2.0 (see [LICENSE](LICENSE) and [NOTICE](NOTICE)). Contributions are accepted under the same
> license.

## Developer Certificate of Origin

Wisp uses the [Developer Certificate of Origin](https://developercertificate.org/) (DCO) instead of a
contributor licence agreement. By signing off a commit you certify that you wrote the change, or otherwise
have the right to submit it under the project's licence.

Sign off every commit with `git commit -s`. That adds a trailer with your name and email:

```text
Signed-off-by: Your Name <you@example.com>
```

To sign off commits you already made on a branch: `git rebase --signoff main`.

## Setup

- Go 1.27.5 (pinned in `go.mod`).
- Python 3, for `scripts/leak-check.py`.
- Rust stable with rustfmt and clippy, for `companion/` (pinned in `companion/rust-toolchain.toml`; rustup
  installs it on first use).
- Node 26 (`ui/.node-version`) and pnpm 11 (`packageManager` in `ui/package.json`), for `ui/`. Node no longer
  ships corepack, which provides that pnpm: run `npm install -g corepack && corepack enable` with the npm of a Node
  you can write to (nvm or fnm); a system-wide install needs `sudo`.
- `make tools` installs the pinned golangci-lint, govulncheck and actionlint into `.bin/`.

## Everyday commands

| Command | What it does |
|---|---|
| `make tools` | Install the pinned linters into `.bin/`. |
| `make check` | Everything CI runs, in one command. |
| `make fmt` | Format Go code (and the companion's Rust code once it exists). |
| `make lint` | golangci-lint and actionlint. |
| `make test` | Go tests, then companion and UI tests when those projects exist. |
| `make race` | Go tests with the race detector, as CI runs them. |
| `make full-size` | Go tests without it, as CI and the release workflow run them. |
| `make build` | A static `bin/wisp`. |
| `make gen` | Regenerate committed generated files (nothing yet). `make gen-check` fails when they drift. |
| `make leak-check` | Fail if a tracked file names anything on the private deny-list. |

## Rules

- **Neutral naming.** Code, packages, files and identifiers say `front`, `assistant` and `persona`, never the
  name of a particular persona.
- **No private assets.** No private persona bundles, personal data, credentials or non-redistributable assets
  (anything game-derived included). Under `personas/` only `personas/default/` can be tracked, and `private/`
  is ignored everywhere. The leak check enforces a deny-list of private names; see
  [docs/dev/conventions.md](docs/dev/conventions.md#leak-check) to add one.
- **Tests are offline**: no network, only fakes and fixtures.
- **Generated files are never edited by hand.** Regenerate them with `make gen`.
- **Documentation**: plain, precise English. Every command and configuration key shown must exist.

## Reporting security issues

See [SECURITY.md](SECURITY.md). Report privately; do not open public issues.
