# Changelog

All notable changes to Wisp are recorded here. The format follows [Keep a Changelog](https://keepachangelog.com/),
and versions follow [Semantic Versioning](https://semver.org/). Release notes for tagged versions are also
generated from Conventional Commits by the release workflow.

## [Unreleased]

### Added

- The Front, the assistant's voice: one long-lived Claude Code session per operator across every source, with
  format retries, do-not-disturb and live-source guards, threads for work handed to the brain, and
  an item for everything it does ([docs/front.md](docs/front.md)).
- The brain, which does the work: sessions of headless Claude Code in a sandbox, woken by Front tasks, timers,
  Pulse events and states, routines and outside calls, routed by thread. Sessions subscribe, watch, schedule their
  own wakes and ask the operator one question at a time; how long a question waits depends on its urgency, and an
  unanswered question falls back to its default. Every session, wake, turn and tool call is an item
  ([docs/brain.md](docs/brain.md)).
- The setup: sources, status, abilities, settings, the base personality, personas and operators as data, seeded
  once from a YAML file into SQLite (`wisp seed`, `wisp import`; `wisp.setup.example.yaml`).
- Persona bundles with a neutral default persona ([docs/personas.md](docs/personas.md)).
- `wisp chat` to talk to the Front from the terminal, and `wisp items` to print what it did.
- Repository bootstrap: toolchains, conventions, CI, Dependabot and the tag-gated release configuration. No
  product code yet.
