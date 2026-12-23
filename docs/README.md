# docs

Design docs for Wisp: what each part does, why, and the decisions behind it. A part's design lands here before its code. Contributor docs are in [`dev/`](dev/), starting with [the conventions](dev/conventions.md).

- [Front](front.md): the assistant's voice: the turn loop, its setup data and the items it emits.
- [Brain](brain.md): the work: wakes, sessions, routines, workers and their recordings.
- [Console](console.md): `wisp serve`: the API, web UI, accounts and roles, sign-in and SSO, secrets, the
  playground, Terralink, health and metrics.
- [Memory](memory.md): what the assistant remembers about its operator: notes, dreams that learn them from
  conversations, and how the Front and the brain read them.
- [Personas](personas.md): persona bundles and how they are imported.
- [Voice](voice.md): speech to text and text to speech, the voice-line store, audio and its items.
- [Container image](container.md): what the image holds, how to run it, and the Docker daemon it needs.
- [Deployment](deployment.md): wisp on one server with Docker Compose: the host, the key, proxies, backup, moving an
  existing data folder.
- [The iOS app](ios-app.md): the source and API for the iOS app: the contract, the durable message log and its event
  stream. Milestone 1 (chat with voice messages, images and files) is built;
  of inner traffic the brain's work is built; its workers and their terminals are specified and not built yet.
- [Gateways](gateways.md): live assistants and the Telegram gateway (user account, voice notes, calls).
