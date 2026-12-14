# Changelog

All notable changes to Wisp are recorded here. The format follows [Keep a Changelog](https://keepachangelog.com/),
and versions follow [Semantic Versioning](https://semver.org/). Release notes for tagged versions are also
generated from Conventional Commits by the release workflow.

## [Unreleased]

### Added

- The Front, the assistant's voice: one long-lived Claude Code session per operator across every source, with
  format retries, do-not-disturb and live-source guards, threads for work handed to the Mind and the Crew, and
  an item for everything it does ([docs/front.md](docs/front.md)).
- The setup: sources, status, abilities, settings, the base personality, personas and operators as data, seeded
  once from a YAML file into SQLite (`wisp seed`, `wisp import`; `wisp.setup.example.yaml`).
- Persona bundles with a neutral default persona ([docs/personas.md](docs/personas.md)).
- `wisp chat` to talk to the Front from the terminal, and `wisp items` to print what it did.
- Repository bootstrap: toolchains, conventions, CI, Dependabot and the tag-gated release configuration. No
  product code yet.
