# docs

Design docs for Wisp: what each part does, why, and the decisions behind it. A part's design lands here before its code. Contributor docs are in [`dev/`](dev/), starting with [the conventions](dev/conventions.md).

- [Front](front.md): the assistant's voice: the turn loop, its setup data and the items it emits.
- [Voice](voice.md): speech to text and text to speech, the voice-line store, audio and its items.
- [Gateways](gateways.md): live assistants and the Telegram gateway (user account, voice notes, calls).
