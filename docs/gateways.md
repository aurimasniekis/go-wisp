# Gateways

Status: design, 2026-12-14.

A gateway connects a channel (Telegram, the web, the desktop, the API) to the operators' assistants. It turns
what arrives into Front input (messages, live sources) and carries the Front's deliveries back. The first
gateway is Telegram, with text, voice notes and voice calls.

## Live assistants

`wisp serve` runs one **live assistant** per operator, next to (and separate from) the playground's: the same
setup, the Front, the brain and the hub, with deliveries routed to the gateways instead of a page.

- Each delivery goes to the gateway that owns its target source's channel (`telegram_*` → Telegram). A delivery
  whose gateway is not running is recorded as a problem item and goes to the source's text companion if that
  one has a gateway.
- Input from all gateways goes through the operator's assistant one turn at a time, as the Front requires.
- A setup change rebuilds the live assistants when they are idle (no call in progress), like the playground's.
- Conversations are tracked as for the playground (`internal/conversation`), without the playground flag.

## Telegram

The persona uses a real Telegram **user account**, not a bot: bots cannot make or take calls, and one identity
for chat and calls is what the operator expects. This is the Rust predecessor's design.

### Native libraries

- **TDLib** (`tdjson`, its JSON interface): logs in, keeps chats and users, sends and receives messages and
  files, and does call signalling and key exchange.
- **NTgCalls** (its C API): carries the call media over WebRTC. Wisp sends 48 kHz mono PCM in 10 ms frames and
  receives the other side's PCM.

Both are loaded at run time with [purego](https://github.com/ebitengine/purego), so `wisp` still builds with
`CGO_ENABLED=0` and runs without them when Telegram is off. `wisp telegram libs` downloads pinned builds for the
platform into `<data>/lib` and checks them against SHA-256s compiled into the binary:

| Library | Version | From |
|---|---|---|
| TDLib | 1.8.61 | the prebuilt archives the tdlib-rs project publishes (macOS, Linux; x86_64, aarch64) |
| NTgCalls | 3.0.7 | the project's shared-library releases (macOS arm64, Linux x86_64, aarch64) |

NTgCalls has no macOS x86_64 build, so calls are off there (chat and voice notes still work).

`--lib-dir` (or `WISP_LIB_DIR`) points at your own builds instead. On macOS the prebuilt TDLib needs Homebrew's
`openssl@3`. The code that talks to the libraries is in `internal/telegram/td` and `internal/telegram/ntg`; it
stays in go-wisp.

- **Protocol layers** come from the library (`ntg.Protocol()`: layer 92 for 3.0.7), never a constant.
- **purego on amd64** places `ntg_send_external_frame`'s 16-byte frame struct in registers where the System V ABI
  puts it on the stack (five integer arguments come first). The binding passes it as two 8-byte integers instead;
  `abi_test.go` checks every signature against a C stand-in with NTgCalls' ABI (it needs `cc`).
- **Callbacks** copy what they receive and never call back into the instance: the work goes to a goroutine.
- **Native tests** run against the real libraries with `WISP_NATIVE_TEST=1` (`WISP_NATIVE_DIR` reuses a library
  folder); they never log in or connect a call.

### Account and login

1. Create an app at my.telegram.org ("API development tools"): its api_id and api_hash go into the `telegram`
   settings (the hash as a secret).
2. Log in from the console's Telegram page, or `wisp telegram login`: phone number, the code Telegram sends,
   and the two-step password if there is one. The API is `GET /telegram`, `POST /telegram/login {phone}`,
   `/code {code}`, `/password {password}`, `/logout` (area `telegram`; login steps need a recent sign-in).
3. TDLib keeps the session in `<data>/telegram` (its database, encrypted with a key from the keyring). Later
   starts skip the login. The directory is a logged-in session: keep it private.

### Who the persona talks to

Each operator has a `telegram` field: a user id, `@username` or `+phone`, resolved to a user id after login and
matched on the id from then on. The settings' `allow` lists other people the account may answer (none by
default; they are not operators, so for now their messages are only recorded).

- A message or call from anyone else is ignored and logged with the sender's id. She never messages or calls
  anyone on her own except operators, and never joins a group call unless told to.
- This keeps the account inside Telegram's terms: automating a user account to message people who did not ask
  for it is spam.

### Sources

| Source | In | Out |
|---|---|---|
| `telegram_chat` | text messages (and the captions of files) | text messages, Markdown rendered with TDLib's parser |
| `telegram_voice` | voice notes, transcribed ([voice.md](voice.md)) | voice notes, plus the text |
| `telegram_call` | the call's speech, transcribed live | speech in the call |
| `telegram_video_call` | as `telegram_call` | as `telegram_call`; the video is a still picture until the avatar exists |

- **Incoming call** from an operator: accepted at once. The source becomes live (`Input.Live`), and the
  persona greets after `greet_after` (2.5 s) unless the operator speaks first.
- **Outgoing call** (a `call` delivery via `telegram_call`): the account calls the operator; when the call
  connects, the delivery's text is the opening line. Unanswered after `ring_timeout` (45 s), the text goes to the
  chat instead.
- **Hanging up:** either side; the source stops being live and the conversation notes it. A call that fails
  to connect becomes a problem item.
- **Files** (photos, documents) are recorded and their captions passed on; reading them comes later.

### Items

`telegram.message` (in or out, chat, the Telegram message id, kind: text, voice, file), `telegram.call` (state
changes: ringing, accepted, connected, ended with the reason and duration), `telegram.ignored` (a message or call
from someone not allowed), and `telegram.problem`. Speech items are in [voice.md](voice.md).

### Settings

```yaml
telegram:
  enabled: true
  api_id: 12345
  api_hash: ${TG_API_HASH}         # a secret
  allow: []                        # other people she may answer: ids, @usernames, +phones
  greet_after: 2.5s
  ring_timeout: 45s
  video: {width: 720, height: 1280, fps: 15}
```

and on each operator `telegram: "@username"`.
