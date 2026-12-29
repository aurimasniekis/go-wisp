# Conventions

How go-wisp is built, checked and released, and where each choice comes from. Wisp follows the house style
of its sibling Go applications:

- [go-spaceman](https://github.com/aurimasniekis/go-spaceman)
- [go-hallpass](https://github.com/aurimasniekis/go-hallpass)
- [go-orbit](https://github.com/aurimasniekis/go-orbit)
- [go-playhead](https://github.com/aurimasniekis/go-playhead)

[go-x](https://github.com/aurimasniekis/go-x) is the shared library Wisp will depend on. Its column is for
information only: it is a multi-module library, not an application, and is used only where the four
applications have nothing and this repository still needs something.

Surveyed on 2026-12-14, at the `main` branch of each repository.

## Open questions

These are places where the references disagree and the rules below did not settle the matter on merit. A
choice was made so the bootstrap could go ahead; each can be revisited without touching product code.

1. **Lint strictness.** The references split two and two. go-spaceman and go-hallpass use `default: standard`
   plus `depguard` (no `math/rand`, no `log`), `forbidigo` (only `cmd/` may print), `revive`, `errorlint`,
   `contextcheck` and `goimports`. go-orbit and go-playhead use a smaller curated set with `gofmt` only. Wisp
   follows the newer pair (go-orbit, go-playhead) as the tie-break rule says. The stricter set is a better
   fit for a server that holds secrets and talks to agents. Should Wisp adopt it before the first package
   lands?
2. **Concurrency groups in CI.** go-spaceman, go-hallpass and go-x cancel superseded runs; go-orbit and
   go-playhead do not. Wisp follows the newer pair and has none. Adding one is a two-line change.
3. **gitleaks.** go-spaceman and go-hallpass scan history with gitleaks; go-orbit and go-playhead do not. Wisp
   has no gitleaks job yet. It has its own leak check for private names (see [Leak check](#leak-check)), which
   does not look for secrets.
4. **Coverage floor.** go-spaceman and go-hallpass enforce a statement-coverage floor on chosen packages; the
   newer pair do not. Wisp has none. Revisit when there are security-critical packages to hold to one.
5. **Commit types for dependency updates.** go-x's Dependabot uses a `deps` commit type. The applications'
   own dependency commits are `chore(deps):`, `fix(deps):` or `build:`. Wisp's Dependabot writes
   `chore(deps):` for Go, Cargo and npm, and `ci:` for actions.

## How choices are made

1. If the four applications agree, Wisp does the same.
2. If they disagree, the majority wins.
3. If they split evenly, the newest project wins. By creation date the order is go-playhead (2026-12-10),
   go-orbit (2026-12-09), go-spaceman (2026-11-04), then go-hallpass (2026-10-24).
4. If none of the four has the practice and this repository needs it, Wisp follows go-x.
5. The bootstrap task overrides all of the above where it asks for something specific (Apache-2.0, DCO, the
   leak check, the layout). Those are listed under [Deliberate deviations](#deliberate-deviations).

## Survey

Legend: **SM** go-spaceman, **HP** go-hallpass, **OR** go-orbit, **PH** go-playhead, **X** go-x.

### Go setup

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| Go version pin | `go 1.27.5` | `go 1.27.5` | `go 1.27.5` | `go 1.27.5` | `go 1.27.0` per module | `go 1.27.5` |
| `toolchain` line | none | none | none | none | forbidden by lint | none |
| Module path | `github.com/aurimasniekis/go-spaceman` | `…/go-hallpass` | `…/go-orbit` | `…/go-playhead` | `…/go-x/<module>` | `github.com/aurimasniekis/go-wisp` |
| Modules | root + `tools/` (vet analyzers) | root + `tools/` | single | single | one per library, generated `go.work` (uncommitted) | single |
| Layout | `cmd/`, `internal/`, `api/`, `web/`, `docs/`, `site/`, `deploy/`, `scripts/`, `tools/`, `test/` | same as SM | `cmd/`, `internal/`, `api/`, `web/`, `migrations/`, `docs/`, `site/`, `deploy/` | same as OR | one directory per module, `scripts/` | see [Layout](#layout) |
| `pkg/` | no | no | no | no | n/a | no |
| Dependency on go-x | no | no | no | no | n/a | yes |
| Version injection | `-X …/internal/buildinfo.Version` | same | `-X main.version` | `-X main.version` | n/a | `-X main.version` |

### Task runner

All five use **Make**. There is no Taskfile, `just`, mage or mise.

| Target | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| default goal | `all: check build` | `all: check build` | `all: build` | `all: build` | `help` | `all: build` |
| build | `build` (CGO off, `-trimpath`) | `build` | `build` (UI then binary), `build-go` | same as OR | `build` | `build` |
| tests | `test`, `race` (script) | `test`, `race` | `test` = `test-go` + `test-web`, `race` | same as OR | `test` (`-race -shuffle=on`) | `test`, `race` |
| lint | `lint`, `vet`, `custom-vet` | same | `lint` = `golint` + web lint + gofmt check, `vet` | same as OR | `lint` = `lint-go` + `lint-meta` | `lint` = `golint` + `lint-actions` |
| format | none (gofmt via lint) | none | gofmt check in `lint` | same | `fmt`, `fmt-check` | `fmt`, `fmt-check` |
| generate | `generate`, `sqlc-check`, `api-check` | same | `gen`, `gen-api`, `gen-web`, `gen-config` | same | `gen`, `gen-check` | `gen`, `gen-check` (aliases `generate`, `generate-check`) |
| vulnerabilities | `vuln` | `vuln` | CI only | CI only | `vuln` | `vuln` |
| tools | expects tools on `PATH` | same | `go run …@version` | same | `tools` builds pinned tool modules into `.bin/` | `tools` installs pinned versions into `.bin/` |
| one-shot gate | `check` | `check` | `check` | `check` | `check` | `check` |

### Lint and format

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| golangci-lint | v2.15.0 | v2.15.0 | v2.15.0 | v2.15.0 | v2.16.0 | v2.15.0 |
| Base set | `standard` + 16 | `standard` + 16 | `none` + 11 | `none` + 11 | `none` + about 45 | `none` + 11 (OR/PH) |
| gosec | yes | yes | yes (G104, G304, G115 off) | same as OR | yes | yes (as OR/PH) |
| depguard / forbidigo | yes | yes | no | no | forbidigo only | no ([open question 1](#open-questions)) |
| Formatters | gofmt, goimports (local prefix) | same | gofmt | gofmt | gofumpt, gci | gofmt |
| Custom analyzers | `tools/analyzers` (`txscope`) via `go vet -vettool` | `txscope`, `nohostkeyignore` | no | no | `gox check-structure` | no |
| `.editorconfig` | yes | yes | no | no | yes | yes (required by the task) |
| Markdown / YAML lint | no | no | no | no | markdownlint-cli2, yamllint | no |
| Workflow lint | no | no | no | no | actionlint | actionlint (see [deviations](#deliberate-deviations)) |

### Tests

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| Race detector | yes, `-count=1` in CI | `-race -count=1` | `-race -count=1` | same | `-race -shuffle=on` | `-race -count=1` |
| Coverage | floor script on chosen packages | same | no | no | `cover` target | no ([open question 4](#open-questions)) |
| Fuzzing | `fuzz-smoke`, nightly 10m | same | no | no | `fuzz` | none yet |
| Libraries | stdlib `testing`, no testify | same | same; "no testify, cobra, ORM or sqlc" | same | stdlib; `testing/synctest` in 5 packages | stdlib `testing` |
| Golden files / `-update` | config and CLI references | yes | config examples, MCP tools, event catalog | same | `scripts/` testdata | none yet |
| Build tags for heavy suites | `fault`, `real` | `fault`, `openssh`, `oidcinterop` | none (black-box `internal/acceptance`) | same | none | none yet |

### Code generation

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| Tools | sqlc, OpenAPI from huma, openapi-typescript | sqlc, own `apigen`, openapi-typescript | OpenAPI from huma, `gen:api` in web | same as OR | `gox gen` | none yet |
| Drift check | `sqlc diff`, `git diff --exit-code` after regenerating | same | tests with `-update`, `git diff --exit-code` in CI | same | `gen --check` | `gen-check`: regenerate, then `git diff --exit-code` (no-op for now) |

### GitHub Actions

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| Workflows | `ci.yaml`, `release.yaml`, `pages.yaml` | same | `ci.yml`, `release.yml`, `pages.yaml` | same as OR | `ci`, `codeql`, `dependency-review`, `docs`, `release`, `scorecard`, `security` | `ci.yml`, `companion.yml`, `ui.yml`, `release.yml` |
| CI triggers | push `main`, PRs, nightly cron | same | push `main`, PRs | same | PRs, push `main`, dispatch | push `main`, PRs |
| Jobs | go, race, coverage, fuzz, web, site, security, … | go, web, e2e, openssh, nightly interop, security | go, web, e2e, docker | same | plan, structure, meta-lint, docs, module matrix | go, test, hygiene; companion; ui |
| Action pinning | full SHA + `# vX.Y.Z` | same | same | same | same | same |
| Top-level permissions | `contents: read` | same | same | same | `{}` then per job | `contents: read` |
| Concurrency | `ci-<ref>-<event>`, cancel | same | none | none | per PR, cancel on PRs | none ([open question 2](#open-questions)) |
| `persist-credentials: false` | yes | yes | yes | yes | yes | yes |
| Runner | `ubuntu-24.04` | same | same | same | `ubuntu-24.04` or self-hosted | `ubuntu-24.04` |
| Go caching | setup-go + `actions/cache` | setup-go | setup-go | setup-go | setup-go + `.bin` cache | setup-go + `.bin` cache |
| How CI runs checks | mostly `make` targets | `make` targets | inline commands | inline commands | `make` targets | `make` targets |
| Required checks | none (no branch protection) | none | none | none | rulesets | none yet |

### Releases

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| Builder | `scripts/release-build.sh` | same | GoReleaser v2.20.5 | same | release-please, per-module tags | GoReleaser v2.20.5 |
| Trigger | `v*` tags + dispatch | `v*` tags | `v*` tags | `v*` tags | release-please PR merge | `v*` tags |
| Platforms | linux amd64/arm64 (darwin on request) | linux amd64/arm64, darwin arm64 | linux, darwin, windows × amd64/arm64 | same as OR | n/a | linux amd64/arm64, darwin arm64 |
| GitHub release | draft | draft | draft, `prerelease: auto` | same | release-please | draft, `prerelease: auto` |
| Versioning | SemVer `v0.x` | same | same | same | SemVer per module | SemVer, `v` tags |
| Changelog | Keep a Changelog `CHANGELOG.md` | same | Keep a Changelog + GoReleaser groups by commit type | same | release-please | Keep a Changelog + GoReleaser groups |
| Signing / SBOM | SPDX SBOMs with syft | SHA256SUMS | checksums; image provenance and SBOM | same | n/a | checksums only |
| Containers | distroless-ish Debian, non-root, GHCR + Docker Hub | distroless static, non-root | distroless static nonroot, digest-pinned, GHCR + Docker Hub | same | n/a | Debian 13, non-root, digest-pinned ([Container images](#container-images)); Docker Hub |
| Homebrew / apt | no | no | no | no | n/a | no |

### Dependency updates

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| Bot | none committed | none | none | none | Dependabot, weekly Monday, grouped, no automerge | Dependabot (go-x style) |

### Security

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| govulncheck | v1.9.0 in CI | v1.9.0 | v1.10.0 | v1.10.0 | v1.11.0, weekly | v1.10.0 |
| gosec | via golangci-lint | same | same | same | same | same |
| CodeQL | no | no | no | no | yes | no |
| Secret scanning | gitleaks | gitleaks | no | no | no | private-name leak check ([open question 3](#open-questions)) |
| `SECURITY.md` | yes | yes | yes | yes | yes | yes |
| Private vulnerability reporting | enabled | disabled | enabled | enabled | enabled | to enable when the repository is created |

### Repository hygiene

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| Licence | Apache-2.0 + NOTICE | same | same | same | MIT | Apache-2.0 + NOTICE |
| SPDX or licence headers | no | no | no | no | no | no |
| README | logo, what it is, links, status | long-form | what it does, quick start, docs, known limits, development, licence | same | module table | what it is, status, layout, development, licence |
| CONTRIBUTING | short | yes | yes | yes | points at AGENTS.md | yes, with DCO |
| CODE_OF_CONDUCT | no | no | no | no | no | no |
| CODEOWNERS | no | no | no | no | `* @aurimasniekis` + generated | `* @aurimasniekis` |
| Issue / PR templates | no | no | no | no | issue forms, PR checklist | issue forms, PR checklist |
| `.gitignore` | yes | yes | yes | yes, ignores AGENTS/CLAUDE | yes | yes |
| `.gitattributes` | no | no | no | no | yes | yes |
| `CHANGELOG.md` | yes | yes | yes | yes | per module | yes |

### Containers and dev setup

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| Dockerfile | root, multi-stage, non-root 65532 | root, distroless static | `deploy/Dockerfile`, distroless static nonroot | same | none | root, multi-stage, Debian 13 slim, non-root 65532 |
| Compose | `deploy/compose.yaml` | same | no | no | no | `deploy/compose.yaml` ([deployment.md](../deployment.md)) |
| Devcontainer | no | no | no | no | no | no |
| Tool versions | `go.mod`, `packageManager` in `web/package.json` | same | same | same | `go.mod`, tool modules | `go.mod`, `companion/rust-toolchain.toml`, `ui/package.json` + `ui/.node-version` |
| mise / asdf / `.tool-versions` | no | no | no | no | no | no |
| Node / pnpm | Node ≥ 24, pnpm 10.11.0 | same | Node 24, pnpm 11.23.0 | same | n/a | Node 26, pnpm 11.23.0 |

### AI instructions

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| `AGENTS.md` | yes | yes | yes | ignored by git | yes | yes |
| `CLAUDE.md` | one line pointing at AGENTS.md | none | `@AGENTS.md` | ignored by git | `@AGENTS.md` | `@AGENTS.md` |
| `.claude/` | no | no | no | no | `skills/` (task checklists) | no |
| Style | ground rules, layout, conventions, gates | rules, contract, git workflow | ground rules, layout, conventions | n/a | workflow, skills, rules | overview, layout, `check`, conventions, rules |

### Commits and branches

| Practice | SM | HP | OR | PH | X | Wisp |
|---|---|---|---|---|---|---|
| Commit style | Conventional Commits | same | same | same | same, scope = module | Conventional Commits |
| Commit linting | no | no | no | no | optional lefthook hook | no |
| Merge style | merge commits | merge commits | squash (`(#N)` suffix) | squash | squash only | squash |
| Branch names | `<type>/<topic>`, `next/vX`, `release/vX` | same | `<type>/<topic>` | same | `<type>/<module>-<topic>` | `<type>/<topic>` |
| Sign-off | no | no | no | no | no | DCO `Signed-off-by` |

## Layout

```text
cmd/wisp/          the single Go binary
internal/          Go packages
migrations/        SQLite schema migrations (as go-orbit and go-playhead)
personas/default/  the neutral default persona bundle
companion/         Rust desktop companion (toolchain pin only; Cargo workspace later)
ui/                TypeScript web UI (Node and pnpm pins only)
scripts/           repository automation (leak check)
Dockerfile         wisp's container image
docker/            the brain's container image; licence texts for wisp's
deploy/            the Compose example, and the Dockerfiles that add Claude Code
docs/              design docs; docs/dev/ for contributor docs
```

Only folders with real content exist. Others (shared contracts, scenarios, evaluation cases) are added with
their first content, not as placeholders. The web UI lives in `ui/` rather than the references' `web/`.

## Container images

`Dockerfile` is wisp's image ([docs/container.md](../container.md), `make image`) and `docker/brain.Dockerfile` the
brain's sandbox (`make brain-image`). Both need BuildKit, Docker's default builder.

- **Base images** are pinned by digest. `docker buildx imagetools inspect <image>:<tag>` prints the current one: take
  the index's `Digest:`.
  Dependabot proposes new ones weekly, for `Dockerfile` and `docker/brain.Dockerfile`. It reads only an image written out
  on a `FROM` line, so don't name one through `ARG`. Check that a new Node.js or Go version suits `.node-version` and
  `go.mod`.
- **Downloads** are pinned by version and SHA-256, and a mismatch fails the build. Change both together:

| Download | Pinned in | SHA-256 from |
|---|---|---|
| TDLib, NTgCalls | `internal/telegram/libs`; NTgCalls also in `Dockerfile`, for its notices (the build fails when they differ) | the release archive |
| NTgCalls, FFmpeg and GLib source | `Dockerfile` (`ntgcalls-downloads`) and `docker/sources/ntgcalls.txt`: with a new NTgCalls, take the versions from its `version.properties` (the build fails when an archive is missing) and the commits of its build scripts | the archives |
| Claude Code | `Dockerfile` (`linux-x64`) and `docker/brain.Dockerfile` (`linux-x64-musl`, `linux-arm64-musl`): keep the versions equal. `deploy/*.Dockerfile` repeat the pins (a test compares them) | `https://downloads.claude.ai/claude-code-releases/<version>/manifest.json` |
| corepack | `Dockerfile` (`web`): Node no longer ships it | the npm registry's tarball |
| herdr-core | `Dockerfile`; go-x `herdr/core` names the version it was checked against (`SchemaVersion`) | `https://releases.herdr.dev/core/<version>/manifest.json` |

- **Debian and Alpine packages** are not pinned: a build takes the current ones, with their security fixes.
- **Licences.** NOTICE lists what the images bundle; the build collects the texts and fails on a Go module without one
  (`scripts/go-licences.sh`, which also makes the release archives' texts; its platform list follows
  `.goreleaser.yml`). `docker/licenses/` has those that no download carries. Public images hold no Claude Code (targets
  `wisp-base` and `brain-base`), and are published with source images (`make image-sources`, `docker/sources/`), tagged
  `<version>-source` in the same registry repository. They hold the source of every distribution package except those in
  `docker/sources/skip.tsv`: a short list of large, permissively licensed ones, not a list of the GPL ones, so that a
  new package is in by default. The list is of source packages: permissively licensed code linked into other packages (for
  example the Rust crates in `sqv` and `ripgrep`) is not listed. `brain-base`
  takes its packages' licence files from those sources, so it and `brain-sources` need Alpine's source servers; `brain`
  doesn't. It also takes the licence texts of the Rust crates linked into ripgrep from crates.io
  (`docker/sources/rust-crates.sh`, by the list cargo-auditable put into the binary).
- **amd64 only.** The arm64 builds of the native libraries are not checked in a container. The brain's image also
  builds for arm64.

### Publishing

The release workflow's `images` job runs `scripts/publish-images.sh`: `build`, the login, then `push`. The build runs
before the login. From the login step on, the registry token is in the runner's Docker configuration, where every later
step can read it. The job runs in the `docker-hub` environment, which the repository's administrator limits to `v*` tags
and gives `DOCKERHUB_TOKEN`.

- **What is checked** before anything is pushed: each source image lists the packages of its image, and no layer of the
  four holds Claude Code, by its names or by the checksums the Dockerfiles pin (`scripts/check-no-claude.py`).
- **Order.** Both source images first, then both images, then `X.Y` and `latest`.
- **Provenance.** The job turns on Docker's containerd image store, so the index that was built and checked is the one
  pushed.
- **One tag at a time.** Push one version tag and wait for its run to finish before the next. The `images` jobs don't run
  together, but GitHub keeps only one of them waiting and cancels an older one that waits. The version tags that decide
  `X.Y` and `latest` are read from the repository just before those move.
- **A rerun** is **Re-run failed jobs**, never **Re-run all jobs**: that runs GoReleaser again, which makes a second
  draft release while the first is a draft, and fails on the existing files once it is published, so the `images` job
  never starts. Rerunning the failed `images` job is safe: a tag that is there is left as it is. When only a source tag
  was pushed, the rerun pushes the image if its packages still match, and fails if the distribution has updated one
  since: release a new version then.
- **CI** (`images.yml`) runs `build`, starts wisp's image and runs `push` against a registry on the runner, on pull
  requests (except ones that only change documentation or the companion) and weekly. It has no registry secret.

### For the person who tags

1. Merge first, check that the `ci` run of the commit on `main` is green, and the latest `images` run (on the last
   pull request that changed more than text, or the weekly one), and tag a commit on `main`. One tag at a time.
2. Consider a prerelease such as `v0.1.0-rc.1` first: it exercises the login and the push, and moves neither `X.Y` nor
   `latest`. Its image tags are public and stay.
3. The images are public as soon as they are pushed, while the GitHub release is still a draft.
4. If the `images` job fails or is cancelled, use **Re-run failed jobs**, never **Re-run all jobs**, and do it soon: a
   distribution update between the source push and the image push forces a new version.
5. Never delete or move a tag to recover.
6. Afterwards, compare the digests in the run's summary with Docker Hub, check that each image has its `-source` tag, and
   deploy by digest.
7. Edit the draft GitHub release: for a first release, replace the generated commit list with the changelog's
   introduction and a link to CHANGELOG.md at the tag. Check the archives and checksums, then publish it.

## Opt-in tests

Tests that need something a plain `go test` hasn't got are skipped unless asked for. `.github/workflows/optin.yml` runs
these on pull requests that touch their packages, and weekly, with the versions of the `Dockerfile`; a skip fails it.

| Tests | Need | Asked for with |
|---|---|---|
| `internal/worker`, `TestRealCore…` | `herdr-core` and `hc` on `PATH` | `WISP_TEST_HERDR=1` |
| `internal/telegram/td` and `ntg` | the libraries TDLib loads, a C compiler; TDLib and NTgCalls are downloaded | `WISP_NATIVE_TEST=1` |
| `internal/assistant`, the brain's containers | Docker and `wisp-brain:latest` (`make brain-image`) | the image being there |

CI doesn't run the tests that need a credential (`WISP_TEST_CLAUDE`, `WISP_MEMORY_SMOKE`).

## Leak check

`scripts/leak-check.py` fails when a tracked file's path or contents contain a name from
`scripts/leak-denylist.txt`. The list stores salted SHA-256 hashes, so the names themselves are not in the
repository. Matching is by whole word, ignoring case, for phrases of up to four words, so an entry for a
short name does not match longer words that contain it.

To add a name:

```sh
python3 -I scripts/leak-check.py --hash   # type the name at the prompt; it is not echoed
```

Append the printed line to `scripts/leak-denylist.txt` with a comment that does not reveal the name (for
example `# persona name, added 2026-12-14`), then run `make leak-check`.

The hashes are a guard against accidents, not a secret. A short or common name can be recovered by guessing.

## Deliberate deviations

| Where | References | Wisp | Why |
|---|---|---|---|
| Contributor terms | No CLA or DCO | DCO sign-off | Required by the bootstrap task. |
| Layout | `web/`, `api/` | `ui/`, `companion/` | Wisp has a Rust client; the UI folder is named `ui/`. |
| Rust and TypeScript jobs | UI job always runs | Separate workflows with path filters and a guard step | `companion/` has no Rust project yet. The guard keeps its job green until one lands. |
| Lint tools | `golangci-lint` from `PATH` or `go run …@version` in each place | One pin per tool in the `Makefile`; `make tools` installs into `.bin/`, and CI caches it | One source of versions, and CI runs the same targets as `make check`. |
| golangci-lint in CI | `golangci-lint-action` | `make lint` | Same reason. |
| Workflow lint | Only go-x runs actionlint | `make lint-actions` is part of `check` | Workflows are most of this repository today. |
| Formatter target | gofmt check inside `lint` | Separate `fmt` and `fmt-check` (go-x names) | The task asks for `fmt`. |
| Generate target names | `gen` (OR, PH, X) or `generate` (SM, HP) | `gen` and `gen-check`, with `generate` and `generate-check` as aliases | The task names `generate` and `generate:check`. Make targets use hyphens, like `sqlc-check` and `api-check`. |
| Release platforms | OR/PH also build windows and darwin amd64 | linux amd64/arm64, darwin arm64 | Required by the bootstrap task; matches go-hallpass. |
| Release extras | Container image to GHCR and Docker Hub; `before: make web` | Binaries, with `before: make ui third-party-licenses`; two images to Docker Hub only | Public images hold no Claude Code and come with source images, so a script pushes them ([Publishing](#publishing)). |
| Docs site | VitePress `site/` and `pages.yaml` | None | Nothing to publish yet. |
| `.editorconfig`, `.gitattributes`, CODEOWNERS, templates | Only some or only go-x | All present | Required by the bootstrap task; go-x style. |
| `.gitignore` | Project build outputs | Also `personas/*` except `personas/default/`, and `private/` anywhere | Private persona bundles and assets must not be committed by accident. |
| Leak check | gitleaks (SM, HP) for secrets | Hashed private-name deny-list | Required by the bootstrap task; it covers names, not secrets. |
| `ui/.node-version` | Node major only in CI YAML | Also in `ui/.node-version` | One place for CI and local tools to read. |
| Dependabot `cargo` and `npm` | none | Configured for `companion/` and `ui/` | Required by the task. Until a manifest exists, Dependabot logs a "dependency file not found" error for that ecosystem; it does not affect CI. |
