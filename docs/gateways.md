# Gateways

Status: built, 2026-12-15 (video waits for the avatar).

A gateway connects a channel (Telegram, the web, the desktop, the API) to the operators' assistants. It turns
what arrives into Front input (messages, live sources) and carries the Front's deliveries back. The first
gateways are Telegram, with text, voice notes and voice calls, and the console's web chat. The iOS app's
(channel `ios`, `internal/iosapp`) is described in [ios-app.md](ios-app.md#from-a-send-to-an-answer).

## Live assistants

`wisp serve` runs one **live assistant** per operator, next to (and separate from) the playground's: the same
setup, the Front, the brain and the hub, with deliveries routed to the gateways instead of a page.

- Each delivery goes to the gateway that owns its target source's channel (`telegram_*` → Telegram). A delivery
  that fails is recorded as a problem item and goes to the source's text companion. What a channel can't carry at
  all goes to the web chat ([When a channel has no gateway](#when-a-channel-has-no-gateway)).
- Input from all gateways goes through the operator's assistant one turn at a time, as the Front requires, in
  the order it arrived.
- What is said while a setup change replaces the assistant waits for the new one, and a web chat message is taken
  meanwhile. A stop ends the wait: a Telegram message is then left to be taken in
  ([Over a restart](#over-a-restart)). An operator without an assistant gets the error at once.
- A setup change rebuilds the live assistants when they are idle (no call in progress), like the playground's. It
  lets the turns under way end first, and the other operators are served meanwhile.
  A reply to a message that was being answered is still delivered, unless the change removed the operator. When
  the changed setup can't be loaded, the assistants go on as they are and the change is tried again after growing
  delays.
- A call puts the rebuild off; after it the Telegram accounts are looked up again. Until it is done, for an operator whose Telegram account was changed, a call that
  is already going on is finished, everything else meant for Telegram goes to the web chat, and no new call is
  made. The same goes for a reply under way as the change is made.
- The first start doesn't hold up the Telegram account: the login, the operators' accounts and setup changes go on
  beside it, however long a pull of the brain's image takes. Until an operator's assistant is there, what they write
  waits for it and their calls are declined, with a line in the chat that asks them to call again in a moment.
- An assistant that fails to start is tried again until it does
  ([brain.md](brain.md), "When the assistant can't start"); without Docker, or without its brain's container,
  it starts without its brain ("When the brain can't start").
- Conversations are tracked as for the playground (`internal/conversation`), without the playground flag.

## When a channel has no gateway

The result of a reminder or a job must not be lost because its channel is away. A delivery for a channel that
can't reach the operator goes to the **web chat at once**: it is not held for the channel to come back, and it is
not sent there again when the channel does, at the price of being read in the web chat although Telegram was meant.
The one exception is a start (below). The Front is told with its next turn where its message arrived
([front.md](front.md#the-turn-loop)).

- **When:** Telegram is off, not set up, not logged in (or still connecting), or the operator's account has not
  been found; and always for the desktop channel, which has no gateway yet. A send that fails for another reason
  is a problem, as before.
- **A send that fails as Telegram goes away** (it is turned off, say, while the message is being sent) goes to
  the web chat too. Unless it is certain that nothing was sent, the line ends with "(This may also have arrived on
  Telegram.)". The one case where it may be read twice.
- **Still lost:** a send that fails while Telegram still counts as able to reach the operator is only the problem
  item (and the companion's try), even if the account goes a moment later.
- **Calls** are not redirected: a call that can't be made leaves its text to the companion (`telegram_chat`),
  and that text goes to the web chat.
- **Marked:** the message carries `for`, the channel it was meant for, and the chat shows "Meant for Telegram".
  Its files go with it.
- **Restarts:** it is kept as a `gateway.redirect` item and put back into the web chat when wisp starts, unlike
  the chat's other lines. Only those of the last 7 days come back, at most 500 per operator; older ones stay in the
  conversation history. It goes when its conversation is deleted (`keep`).
- **Early news:** while Telegram is connecting after a start, what the brain has to tell an operator with a Telegram
  account waits before the Front's turn about it, until Telegram is there or 20 seconds have passed since the
  operator's brain first started, also when that is later than the assistant, as Docker wasn't there. The operator can be
  answered meanwhile. A setup change or a stop ends the
  wait at once, and the news is then told by the next assistant, so nothing is lost or told twice.
- **What a restart cut** still waits for a channel that is connecting: a message with no answer for its own, the
  brain's news for any (not for Telegram when it is off or the operator has no account). All that is given again
  waits up to 2 minutes together.
- **Not covered:** nothing is delivered while no assistant runs. With Telegram off, the assistants start at the
  first chat message, so after a restart a due reminder waits until someone writes in the web chat. Once a message
  was sent from the iOS app, the assistants start with wisp.

## Web chat

The console's **chat** talks to an operator's live assistant on `web_chat` (channel `web`): the same assistant,
brain and memory as Telegram, not the playground's. It is a messenger on every page: a bubble at the bottom right
(counting the answers that came while it was closed, and what was
[meant for another channel](#when-a-channel-has-no-gateway) until this browser has shown it; it covers only the
operator and channel the chat is set to) opens a window there. The window resizes from its top and left
edges and its top-left corner, takes the whole screen on a phone, and minimizes with Esc. It keeps its size, its
operator (a menu when there are several) and its channel (web chat, or API: what programs see) across pages and
reloads. An old `/chat` link opens it.

- `POST /api/v1/chat/{operator}/messages {text, files}` adds the message and returns it at once; the turn runs after,
  so a slow turn doesn't hold the request. Its answers, and anything the persona sends on `web_chat` later (a
  brain note, say), arrive on `GET /chat/{operator}/stream` (SSE `message` events, ids their sequence numbers;
  `after` or `Last-Event-ID` to resume). `GET /chat/{operator}/messages` lists them.
- **Sent again:** a message may carry `key` (up to 64 characters, a new random value per message). Send it again under
  the same key when its answer was lost: it is taken once, and the answer is the first one (with `wait`, its replies).
  The same key with other text or files is refused (409). Keys belong to the operator and channel, the newest 500 are
  kept in memory. When a message's turn fails without having started a job, its key is forgotten, so sending it again
  takes it again; a job it did start is not started twice, and a turn that a stop of wisp cut keeps its key, as the
  message is answered after the restart. The chat then says "Wisp is restarting; it will answer this when it is back.",
  and a client that waits gets 503 (`unavailable`) saying not to send it again. A restart forgets all keys: a message sent again after one is a new message,
  so it can show and be answered twice. The message's line carries its key. The page sends one, keeps it while the box
  still holds the text that failed, and when the line with it arrives, clears that text and the error.
- **Sequence numbers** rise, over restarts too: they start at the time wisp started the log, in Unix milliseconds.
  A number higher than any it has given (the clock was set back) gets everything it keeps. So a client may be sent
  a line again, under a new number: its `id` tells.
- **Files:** the page's paperclip, a drop on the chat or a paste (a screenshot, or files copied in the file
  manager) uploads each file at once (`POST /api/v1/attachments/{operator}`, multipart `file`, up to 20 MiB) and
  shows it as a chip with its progress; the message carries their ids (`files`, up to 10), and may be files alone.
  They reach the assistant as Telegram's do ([Files](#files)).
- Wisp keeps the last 500 lines per operator in memory; the conversations keep everything, as for any source.
  Lines meant for another channel also [come back after a restart](#when-a-channel-has-no-gateway).
- A turn that fails is answered like any other, with the persona's line saying why
  ([front.md](front.md#the-turn-loop)). A system line, "That did not reach the assistant.", comes only when there is
  no such answer; neither carries the error's text, which goes to the log.
- **Who writes:** what an account that is not linked to the operator writes here (an admin sees every chat) reaches the
  assistant like any message, but allows nothing a worker asks for ([console.md](console.md)). The API
  channel goes by the token's account.
- Area `chat`: operators read and write the chats of the operators they see; the first message starts the live
  assistants if Telegram hasn't.

**The API channel** (source `api`, channel `api`) is the same gateway for programs, with an API token: pass
`source: "api"` (and `?source=api` to the list and the stream). With `wait: true` the request returns after the
turn, with what the persona answered (`replies`), or 504 after 2 minutes, the answer then arriving on the stream:

```sh
curl -s -H "Authorization: Bearer $WISP_TOKEN" -H 'Content-Type: application/json' \
  -d '{"text":"is the backup done?","source":"api","wait":true}' https://wisp.example.com/api/v1/chat/me/messages
```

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
  folder); they never log in or connect a call. CI runs them (`.github/workflows/optin.yml`).

### Account and login

1. Create an app at my.telegram.org ("API development tools"): its api_id and api_hash go into the `telegram`
   settings (the hash as a secret).
2. Log in from the console's Telegram page, or `wisp telegram login`: phone number, the code Telegram sends,
   and the two-step password if there is one. The API is `GET /telegram`, `POST /telegram/login {phone}`,
   `/code {code}`, `/password {password}`, `/logout` (area `telegram`; login steps need a recent sign-in).
3. TDLib keeps the session in `<data>/telegram` (its database, encrypted with a random key that is kept sealed
   by the keyring's `telegram` purpose in `<data>/telegram/key.sealed`). Later starts skip the login. The
   directory is a logged-in session: keep it private. `wisp telegram login` needs `wisp serve` stopped: TDLib's
   database is one process's at a time.

The gateway's state (`GET /telegram`, the console page, and the `telegram` health check) is the login's
(`starting`, `phone`, `code`, `password`, `ready`, …) or why there is no account: `off` (not enabled),
`not_configured` (no api_id or api_hash), `no_libraries` (run `wisp telegram libs install`), `failed` or
`not_started` (the last start failed before there was an account; why is on the Health page and in the log). The
health check is degraded in every state but `off` and `ready`. A change to the telegram settings or a secret
restarts the account; a change to the operators rebuilds the live assistants and resolves their accounts again. A
start of the account that can't load the setup is tried again, and the check is degraded (`not_started`) meanwhile
([brain.md](brain.md), "When the assistant can't start").
When the setup can't be loaded, a restart keeps the old account running with the old settings until a later try succeeds.

### Who the persona talks to

Each operator has a `telegram` field: a user id, `@username` or `+phone`, resolved to a user id after login and
matched on the id from then on. The settings' `allow` lists other people the account may answer (none by
default; they are not operators, so for now their messages are only recorded, as `telegram.ignored` with the
reason). Operators that could not be found are listed on the console page.

- A message or call from anyone else is ignored and logged with the sender's id, never its content. She never messages or calls
  anyone on her own except operators, and never joins a group call unless told to.
- This keeps the account inside Telegram's terms: automating a user account to message people who did not ask
  for it is spam.

### Before the accounts are found

Telegram can bring messages, written while wisp was down, before the operators' accounts are found, when nobody can
tell an operator from a stranger. Until the first look for the accounts has finished, messages and calls are held,
in memory only, and then taken in the order they came. A look made before the setup is loaded doesn't count. Held
calls are taken as soon as the accounts are found; held messages wait a moment longer, behind what a stop left
([Over a restart](#over-a-restart)). A stranger's is ignored like any other. Messages of groups
and channels, and wisp's own, are never taken and so not held.

At most 1000 are held, and 50 of one sender, for at most two minutes from the first. What is over a limit, or still
held when the gateway closes, is let go: a `telegram.ignored` item keeps who sent it, its id and kind, never its
content, and it is not read again. Once that sender turns out to be an operator, they are asked once to send it
again. The senders are remembered in memory, until every operator's account is found and the operators among them
were told. The item has the message's id only while an operator's account is not found; after a restart of wisp,
an operator with such an item of the last day is asked too, and a `telegram.missed` item says they were. The same request is made after an operator's account could not be found at a look and is found
at a later one.

An operator whose assistant failed to start is an operator all the same: their messages are answered as below
([Over a restart](#over-a-restart)), and their calls declined.

### Sources

| Source | In | Out |
|---|---|---|
| `telegram_chat` | text messages (and the captions of files) | text messages, Markdown rendered with TDLib's parser |
| `telegram_voice` | voice notes, transcribed ([voice.md](voice.md#voice-notes)) | voice notes, with the text as the caption |
| `telegram_call` | the call's speech, transcribed live | speech in the call |
| `telegram_video_call` | as `telegram_call` | as `telegram_call`; the video is a still picture until the avatar exists |

- **Incoming call** from an operator: accepted at once (declined while another call with the same operator is
  going, or when NTgCalls is not loaded). The source becomes live (`Input.Live`) as the call connects, which
  starts the call's conversation; its `connected` item carries `setup_ms` (ringing to connected). After
  `greet_after` (2.5 s), unless the operator has spoken, one of the persona's `lines.greetings` plays
  ([personas.md](personas.md)): a stored voice line (category `greeting`) once it has been made, so it starts at
  once. The Front is told what it said (`Input.Greeted`, the `said` of the call's status line) and doesn't
  greet again; a greeting is not a turn.
- **In the call:** the operator's audio (48 kHz, 10 ms frames) goes to the live recognizer in 100 ms batches;
  each final utterance is a `speech.heard` item (with `speech_ms`, from the first partial words to the final
  transcript, and `commit_ms`, from the last partial words to it) and a message on `telegram_call`. The call's
  items join its conversation, whose page shows the call's timings (connected → greeting and → first words,
  heard → answer playing, last words → transcript, making the audio). Replies are spoken (stored
  voice lines first, [voice.md](voice.md)) and played in 10 ms frames, silence in between. When the operator
  starts speaking, what is playing stops (a `barge_in` call item).
- **Speech down:** with speech to text or text to speech down when the call connects or during it, the call
  plays that side's system line and hangs up after `down_hangup`, unless the side works again by then
  ([voice.md](voice.md), "When speech fails"). A reply that can't be spoken goes to the chat.
- **Outgoing call** (a `call` delivery via `telegram_call`): the account calls the operator; when the call
  connects, the delivery's text is the opening line. Unanswered after `ring_timeout` (45 s), the text goes to the
  chat instead.
- **Hanging up:** either side; the source stops being live and the conversation notes it. The assistant hangs
  up when the Front marks its answer to a goodbye with `hangup="yes"` (`Output.Hangup`): the call ends once that
  reply has played, plus 0.8 s, with the reason "the assistant hung up". A call that fails
  to connect becomes a problem item.
- **Files** (photos, documents, audio, video, animations): see [Files](#files).
- **Long texts** over Telegram's limit (4096 UTF-16 units) go out in pieces of at most 4000, cut at a paragraph,
  line or word break; each piece has its own `telegram.message` item (`part`, `parts`). TDLib queues a message
  and sends it after; one it then fails to send is logged and recorded as a `telegram.problem` ("not sent", with
  Telegram's error), since its `telegram.message` was recorded when it was queued.
- **Voice notes** in are transcribed and passed on as `telegram_voice` messages; out they are spoken and sent
  as voice notes ([voice.md](voice.md#voice-notes)). One that can't be heard is answered in the chat, with a
  `telegram.problem` item; one that can't be spoken goes to `telegram_chat` instead.
- **Forwarded messages** are passed on as such: they reach the assistant, but answer no question and allow nothing
  ([brain.md](brain.md#workers)).
- **Replies.** A message the operator sends with Telegram's reply carries what it replies to
  ([brain.md](brain.md#workers)): a reply to a question answers that question and no other. The gateway remembers
  which of the last 1000 messages it sent carried a note of the brain (each part of a long one, a voice note, the
  text of an unanswered call). Once Telegram confirms such a message, a `telegram.note` item records it, so that a
  reply still finds its question after a restart of wisp; if those items can't be read within 2 s, the reply answers no
  question. When wisp stops, or a settings change replaces the gateway,
  before Telegram has confirmed a message, there is no item: a reply to it answers no question, and the operator
  answers in a message of its own. For an operator who uses the iOS app that doesn't count either, and the question runs
  out ([ios-app.md](ios-app.md#answers-stay-in-the-app)): the gateway tells the brain that a question is shown only once
  it is confirmed, or played in a call.
- **Video calls** are taken as voice calls; `telegram_video_call` deliveries go to the call like
  `telegram_call`'s.

### Files

A file an operator sends is downloaded (TDLib, up to 2 minutes) into `<data>/attachments/<operator>/<id>/` (up to 20
MiB; larger ones are noted and a `telegram.problem` recorded), with a `telegram.file` item. The message the Front
gets is the caption and a line naming it, `[photo f-…: photo.jpg, 120 KB]`.

The web chat, the API channel and the playground's written sources take files too: uploaded first
(`POST /api/v1/attachments/{operator}?source=`, area `attachments`, write; the operator must exist), then named
in the message's `files`. An upload's type comes from its bytes for images, audio, video and PDFs (the name and
the declared type are hints), so only a real JPEG, PNG, GIF or WebP is a `photo`, shown inline and to the model;
anything else is a `document`. The server caps every other request's body at 1 MiB and keeps short read and write
times; the upload has its own (21 MiB, ten minutes for the body), and downloading a file, a stored audio or a
recording's asciicast has ten minutes too. At most 6 uploads of one account and 16 in all run at once (each can hold
21 MiB in the temporary folder for ten minutes); one more is answered 429, and the console sends its files three at a
time. A reverse proxy with a lower body limit of its own refuses the upload
first. The console shows a message's files: images as thumbnails that open full size,
other files as downloads, on the chat, the playground and the conversation pages.

 The Front can't open files: it hands
them to the brain in a task, and the brain's `attachment` tool shows an image or a text file, or `start_worker`
gives files to a worker ([brain.md](brain.md#session-tools)). The console serves them at
`GET /api/v1/attachments/{operator}/{id}` (area `attachments`): images inline, anything else as a download, never
as a page. They are deleted with the conversations (`keep`).

**Files to the operator.** A brain session sends files with a note: its own operator's files, or one a worker
made, kept with `share_file` ([brain.md](brain.md#session-tools)). The Front sees the note's file names
(`files="chart.png (photo)"`) and the files go with its first written delivery for the note; when it only calls,
they follow in the chat on their own (a `runtime.guard` item, `files go in writing`). Telegram sends a photo (a
JPEG, PNG or WebP up to 10 MB) as a photo and anything else as a document; one file takes the text as its
caption (up to 1024 characters), several follow it. The web chat and the playground show them with the message.

### Over a restart

A message is handled one at a time per operator, and downloading a file or hearing a voice note takes a while. So
that a stop need not lose it, nor what waits behind it, a message with something to take in gets a `gateway.inbox`
item before anything is done with it (the Telegram message id, its kind, the sender's id and wisp's own account id,
never its text or its file), and another once the gateway is done with it. What a stop cut short stays open. When
the account is back and the assistants have given again what they were answering at the stop (at most two minutes are
waited for that), the open messages the Front has not had (no `operator.message`; those are answered as in
[brain.md](brain.md#restarts)) are read again from Telegram and taken in as usual; a file saved before the stop is
not saved again. They go before what arrived meanwhile. While TDLib doesn't say which account is wisp's own, it is
asked again, up to once a minute, and nothing is read until it does. After a change of the settings or a secret, the new gateway also takes what the old one gave up.

- One older than 15 minutes, taken up three times already, that Telegram can't give, that now holds nothing to take
  in, or that arrived before wisp knew its own account id: the operator is asked to send it again, in the chat.
- One deleted in Telegram meanwhile, that reached another account of wisp's, written by an account that is no
  longer the operator's, or older than a day is left, with a line in the log. After a week it is not looked at.

**A message nobody took.** When no assistant takes a message (it failed to start, say), the operator reads "I can't
answer right now. Please send it again later.", and the gateway is done with it. One line covers what was sent
before it went out and in the 5 seconds after, for a minute; what is sent later gets a line of its own. When that
line, or another of the gateway's own (say, that a voice note held no words), could certainly not be sent, the
message stays open and is taken up again at the next look for waiting messages (a restart, a setup change, an
assistant that starts late), as above. The line asking for what a stop left ("I restarted before I could take in
some of what you sent") is tried again only after a restart of wisp. A turn that fails is answered by the Front's
own line ([front.md](front.md#the-turn-loop)).

This does not cover every loss. A line of which it isn't certain that nothing was sent counts as sent. A reply that
could not be delivered is not sent again. An item is written a moment after it is made, so a process killed at once
can lose it.

### Items

`telegram.message` (in or out, the Telegram message id, kind: text, voice, file, and the length; never the
text, which the turn's own items have), `telegram.call` (states: ringing, accepted, declined, connected,
degraded with the side and the hang-up delay, recovered, barge_in, ended with the reason and duration),
`telegram.file` (a file kept: its attachment id, kind, name, type and size), `telegram.unheard` (a voice note that gave no words: its
message's id and time, the reason `unavailable`, `unreadable` or `empty`, the line the operator got, and its file when
that was kept), `gateway.untaken` (a message that no assistant took, also of the web chat: what its `operator.message`
would have, and the line), `gateway.companion` (a call's text that goes to the chat instead), `telegram.note` (a sent message that
carried a note of the brain: its lasting Telegram message id, wisp's own account id and the note's id),
`telegram.ignored` (a message or call from someone who is not known to be an operator, in the `telegram` trace),
`telegram.missed` (an operator was asked to send again a message let go before their account was found),
`gateway.inbox` (see [Over a restart](#over-a-restart)) and `telegram.problem`. Items about an operator go in the operator's live conversation. Speech items are in
[voice.md](voice.md).

### Settings

```yaml
telegram:
  enabled: true
  api_id: 12345
  api_hash: ${TG_API_HASH}         # a secret
  allow: []                        # other people she may answer: ids, @usernames, +phones
  greet_after: 2.5s
  ring_timeout: 45s
  test_dc: false                   # Telegram's test servers (a test account)
```

and on each operator `telegram: "@username"`.
