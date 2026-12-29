# Changelog

All notable changes to Wisp are recorded here. The format follows [Keep a Changelog](https://keepachangelog.com/),
and versions follow [Semantic Versioning](https://semver.org/). Release notes for tagged versions are also
generated from Conventional Commits by the release workflow.

## [Unreleased]

## [0.5.3] - 2026-12-29

Sign-in, sessions and API tokens are brought up to date, and the console ends an open page when its session ends.

0.5.2 was tagged but never released: two tests failed in its release build. 0.5.3 is the same with the fixes below.

### Upgrading

- The database doesn't change, and 0.5.1 can still open it. Sessions, API tokens, second factors and linked identities
  stay valid.

### Added

- When an administrator resets a password, they can also revoke the account's API tokens.

### Changed

- Sign-in, sessions and API tokens use the current go-x releases. Resetting a password or second factor, unlinking an
  identity or deleting an account ends the account's sessions in the same step; `wisp account delete` also revokes its
  API tokens.
- The console's live updates, chat, playground and worker terminal end within seconds after sign-out, or when the
  account loses access.
- The console says when signing out failed.
- When your session ends while the page has text that is not saved or sent, the page stays with a notice, so you can
  copy the text before you sign in again.
- Worker terminals in the console draw lines, blocks and arrows in JetBrains Mono, like the rest of the text.

### Fixed

- A Telegram voice note was now and then kept but shown in the iOS app without its audio. A transcript or spoken answer
  that was ready just as its time ran out is no longer thrown away either.
- The console no longer asks for its session again and again if that request is answered with 401.
- A lost connection or a server error while the console checks your session no longer replaces the page, and what you
  typed on it, with an error. The page stays and the check is tried again.
- When the chat opens by itself on a signed-out page, it no longer takes the focus from the field you are typing in.

## [0.5.1] - 2026-12-28

The iOS app gets topics: a talk in the Quick Chat that is worth keeping becomes a chat of its own, with a title, and the
app can rename, archive and delete it.

0.5.0 was tagged but never released: a test hung in its release build. 0.5.1 is the same with that test fixed.

### Upgrading

- **API tokens with write access to the area `app` (`app:write`), or for everything your account can do, can now also
  rename, archive and delete topics.** That includes the tokens you have. Deleting is for good: the topic's messages
  leave the Quick Chat too. Revoke the tokens that shouldn't.
- The first start changes the database. Make a backup before the update ([docs/deployment.md](docs/deployment.md#backup)):
  0.4.0 doesn't open the changed database, so only the backup leads back.

### Added

- **Topics in the iOS app** ([docs/ios-app.md](docs/ios-app.md#topics)). The server now lists `topics` in
  `GET /app`, for an app that knows them.
  - A topic is a chat of its own with a title, which can be made, renamed, archived and deleted. What is written in one
    is answered there, and each chat has its own queue and progress. Deleting a topic is for good: it also takes its rows
    out of the Quick Chat, and closes its open questions as not answered. A talk among the small things can get a topic
    of its own later, and a new message brings an archived topic back.
  - A talk is one stretch of conversation in the Quick Chat. It ends after 30 quiet minutes, later while something is
    still at work for it, and at the latest 6 hours after your last message in it (the quiet time, when that is
    longer). Then it shows as a topic too, and stays in the Quick Chat.
  - A plain "yes" counts only where the question is shown, so a "yes" in one topic never answers a question of another.
    A reply to the question counts from every chat.
  - A small model sorts every ended talk: one worth keeping becomes a topic with a title, any other goes into the topic
    for small things. It also names a topic you made without a title. When it fails, the talk is a topic with its first
    words as the title. The model is asked once about each talk and each topic to name, up to 3 times when calls fail, and
    each call costs at most $0.05. The Operators page shows why each talk went where it did and what sorting it cost, and
    Health says when the model keeps failing.
  - Up to 500 topics stay unarchived, and 5000 in all. When there are 500, a new one archives the one left alone for
    longest; at 5000 a new topic is refused, and talks go among the small things.
  - Two new settings: `topics.quiet`, the quiet time (30 minutes, from 5 minutes to 24 hours), and `topics.model`, the
    model that sorts and names (`haiku`).
  - An app that doesn't know topics goes on with the Quick Chat as before, and no talk begins until one of your apps
    asks for topics. From then on what is written or answered in a topic doesn't show in such an app, and it isn't told
    that a topic was deleted, so it may keep the rows of it that it already has.

## [0.4.0] - 2026-12-25

The audit log, sign-in data, the change feed, the keyring and the memory move to new storage formats, your own messages
go first when brain turns are limited, and small gaps in the console, the iOS app and the images are closed.

### Upgrading

- Update in this order:
  1. **With 0.3.0 still running, verify the audit log's chain**: as an admin, open
     `<your console>/api/v1/audit/verify` in the browser where you are signed in, or call it with a token for everything
     your account can do. Note `head_seq` and `head_hash`; the Audit page of 0.3.0 doesn't show them. If it answers
     `ok: false`, note `broken_at` and `problem` instead; after the update, `before_upgrade.problem` should name the
     same event.
  2. Check the free disk space: have at least twice as much as `wisp.db` is large. The old audit log stays in the
     database, which grows by the size of that log.
  3. **Stop Wisp, then make a backup, without starting it again** ([docs/deployment.md](docs/deployment.md#backup); with
     Docker Compose, follow [docs/deployment.md](docs/deployment.md#update)). The first start of 0.4.0 converts the
     database and 0.3.0 then refuses it: only the backup leads back. Every `wisp` command that opens the
     database converts it, so don't run a new one beside an old `wisp serve`.
  4. Update and start. The first start can take longer while the audit log is converted; it logs how far it is every
     10,000 events. If something restarts Wisp when `/healthz` doesn't answer, give this start more time: a stopped
     conversion begins again.
  5. Verify again and compare: `before_upgrade` has the old log's last event and hash, which should be the ones you
     noted, or a later event if something was recorded in between. If `before_upgrade` is missing, the old log was
     gone.
- Sign-ins, API tokens and secrets stay valid. Reload console pages that were open during the update.
- **API clients:**
  - In `GET /api/v1/audit/verify`, the top-level `ok` stays true for a log that was damaged before the update;
    `before_upgrade.ok` says so.
  - `at` in `GET /api/v1/watch` is in milliseconds; it was in microseconds.
  - `GET /api/v1/audit` gives times to the millisecond, and `next_before` has another form: don't keep one across the
    update.
  - Memory: the fields `conflict` (notes) and `merged` (revisions) are gone. Saving, deleting or undoing a note that
    changed since it was read answers 412 instead of merging. Saving without `base` still replaces the note; send
    `create: true` to only write a new one. Dreams have the new status `refused`.
- Memory notes named like `people/ona~c2df21077.md` come from old conflicts: move what is missing into the real note
  and delete them.
- A prompt you edited, or one with a draft, is not updated: take the changes to the built-in Front prompt over by hand.

### Added

- The check of the audit log's chain says what the log of 0.3.0 was like when it was converted (`before_upgrade`), also
  on the Audit page. It checks the kept old log too and says when it was changed, is missing or could not be checked
  ([docs/console.md](docs/console.md#audit)). A damaged old log doesn't stop the start; Wisp warns of it at every start.
- With a limit on brain turns (`--brain-parallel-turns`, 4 by default),
  you are told when a job has waited 10 seconds for a free turn.
- The console warns when a new operator's id already has data.
- `POST /api/v1/memory/{operator}/note` takes `create`, which never replaces a note.

### Changed

- **Breaking:** the database is converted at the first start, and older versions refuse it afterwards. The audit log
  moves to a new hash chain. See Upgrading.
- **Breaking:** a memory note that changed since it was read is no longer merged, and the console offers to load the
  current version.
- **Breaking:** the times of the change feed and the cursor of the audit log's pages have new forms. See Upgrading.
- A dream whose notes changed while it ran is rejected by itself, or answers 409 when it is accepted in a review.
- With the limit on turns reached, your own messages go before routines, events and timers.
- `wisp serve` logs the database migrations it applies.

### Fixed

- Several `wisp` commands started at once on an old database no longer fail.
- Adding a note on the Memory page under a path that is in use no longer replaces that note, and deleting one no longer
  deletes a version that wasn't on screen.
- Large integers in the details of audit events are no longer rounded by the API.
- Escape in "Confirm it's you" no longer closes the dialog under it.
- Two-factor secrets and recovery codes no longer stay in the page's cache.
- A terminal and the playground stop retrying once access is gone, the playground's unread badge stays right, and old
  terminal queries no longer type into a worker.
- Unlinking an identity can no longer wait forever on ending its sessions.
- The brain image ships the licence texts of the Rust crates in ripgrep.
- iOS app: an ended worker is no longer shown as running until the next restart, and its terminal no longer stays silent
  when nothing is being recorded.
- iOS app: a task whose message was pruned while the brain was away no longer holds up the messages after it.

## [0.3.0] - 2026-12-24

The iOS app can show the brain's work, down to its workers' terminals, Wisp goes on answering without Docker, and a
plain "yes" allows a worker's permission request only where it is clear what it answers.

### Upgrading

- **Every API token with the area `app` now also reads the brain's work**, the tokens you already have included: what
  its tools were given and answered, where only the secrets Wisp recognises are masked, and its workers' terminals,
  where nothing is masked. Revoke the tokens that shouldn't.
- This version changes the database. Make a backup first ([docs/deployment.md](docs/deployment.md#backup)): 0.2.0
  refuses to start with the upgraded database.
- **Link each administrator's account to its operator** on the Accounts page (Accounts → access): until then, what it
  writes in that operator's web chat, or sends with its tokens on the API channel, allows no worker's permission
  request. Accounts made with `wisp account` or on the Accounts page have no link at first. Answers on Telegram and in
  the iOS app are not affected.
- A prompt you edited, or one with a draft, is not updated: take the changes to the built-in Front and brain prompts
  over by hand.

### Added

- The iOS app can show the brain's work ([docs/ios-app.md](docs/ios-app.md#inner-traffic)): its tasks and replies, its
  sessions, and its tool calls with their input and output, with the secrets Wisp recognises masked. An app has to ask
  for this, and it starts at the first request: earlier work is not shown.
- The iOS app can also show the brain's workers and watch their terminals, live or recorded, where workers run. It
  can't type into them.
- The Accounts page links administrators' accounts to operators too.
- The console shows what a resting brain session waits for.
- The Health page says when some of the brain's work can't be shown in the iOS app.

### Changed

- While Docker can't be used, or a brain container doesn't start, the assistant answers without its brain and says it
  can't do work now, instead of not starting. Routines, reminders and the brain's news wait until the brain is there.
- A call declined while the assistant is still starting is explained with a line in the chat.
- A message that a restart cuts is still answered after it. The web chat now says so, and an API client that waits gets
  `unavailable` with a note not to send it again.
- A message given up after three tries is now reported to you.
- A question of a job that was asked in the iOS app is asked in the app only, not on Telegram or in a call too. The app
  can't notify yet, so such a question can run out while the app is closed.
- A plain "yes" no longer allows a worker's permission request while it may be meant for another job's question: one
  that was shown, or told again, where you write in the last hour, or that ran out in the last hour with no word from
  you since. Wisp says which questions are meant; answer again after that, or reply to the question.
- "Always allow" is taken only when the question asked for it. After any other question a request is allowed once.
- Messages forwarded on Telegram still reach the assistant, but answer no question and allow nothing.
- An administrator's account that isn't linked to an operator can still write in that operator's web chat and on the API
  channel, but can't allow what a worker asks for; Wisp says so when it refuses such an answer.
- When Claude's service is overloaded or can't be reached and fails at once, the assistant says so after about 20
  seconds instead of about 6 minutes. A job you wait for says so after about 3 minutes.
- A job you wait for is no longer tried once more before you are told, when Claude is at its usage limit, signed out,
  out of credit, overloaded or unreachable. Missing credit is now named as the cause.
- While Telegram is connecting after a start, or when the brain comes later because Docker wasn't there, results of
  jobs and reminders wait for Telegram for up to 20 seconds before they go to the web chat.
- A tool call of the brain is recorded when it ends, not at the end of its turn.
- The Telegram state is `not_started` when the account could not be started.

### Fixed

- A slow first start no longer holds up the Telegram login or setup changes.
- A changed setup that can't be loaded no longer cuts a start that is under way, and shows on the Health page.
- With a Docker that hangs, shutdown removes all operators' brain containers at once, not one after another.
- A locked database no longer makes a stop take longer because of trace items waiting for another try.
- A Telegram reload during a call no longer leaves the assistant thinking the call goes on.
- After a restart, Telegram messages are taken up in order, and one that came before the operators' accounts were found
  is asked for again.
- A Telegram send refused during a log-out now says in the web chat that it may also have arrived on Telegram.
- The console shows why a send failed when its message went to the web chat instead, and an empty stored line is no
  longer put back into the chat.
- You are told when the turn with a question's default fails, and when a turn fails after its note was withdrawn.
- A routine that can't run during an outage is reported once, not at each run.
- A turn nobody was waiting for that failed before it told anybody anything is tried again.
- "Thanks" after a result no longer leads to a note that the job stopped.
- An answer to a worker's permission question that was written before the question arrived no longer goes unnoticed:
  Wisp asks you to say it again if it was meant as the answer.
- A question that couldn't be delivered, or that Telegram refuses after taking it, no longer counts as asked. It can be
  answered by a reply to it or to a note about it, or in plain words once such a note has arrived.
- A question is no longer lost when its job asks for advice in the same turn.
- The assistant no longer claims that a message is on Telegram when it went to the web chat.
- iOS app: a forwarded message, or one from an account that isn't linked to the operator, no longer moves a job's
  answers out of the app.
- iOS app: across a restart, Wisp no longer loses that a reminder of an open question arrived.
- iOS app: progress no longer ends early for an answer in several parts, or with files sent on their own.
- iOS app: a file is no longer recorded as gone when the file store is away for a moment while it is being sent.
- iOS app: a failing log for one operator no longer delays other operators' messages from Telegram and the web chat,
  and the Health page says when such messages are behind because the database hangs.
- Voice notes kept for the iOS app that never show in it are no longer left on disk for good, and one that is just
  being added is no longer deleted.

## [0.2.0] - 2026-12-23

Wisp gets a server side for the iOS app, Telegram replies answer the question they reply to, and more fixes for
permission questions, uploads and setup changes.

### Upgrading

- This version changes the database. Make a backup first ([docs/deployment.md](docs/deployment.md#backup)): 0.1.1
  refuses to start with the upgraded database.
- To use the iOS app, a reverse proxy in front must let uploads of 21 MiB through, must not buffer the app's event
  stream and must not limit how long a request may take in all ([docs/ios-app.md](docs/ios-app.md)).
- A prompt you edited, or one with a draft, is not updated: take the changes to the built-in prompts over by hand.
- If you use `wisp import` with a setup file that has its own `sources`, add `ios_client` and `ios_client_voice` to it, or the import removes them.

### Added

- A source for the iOS app: an API for it under `/api/v1/app` ([docs/ios-app.md](docs/ios-app.md)). The app can send
  text, voice messages, images and files, gets the answers and later results of its jobs, also over a restart, shows
  what the assistant is doing, and keeps history and read state. Voice messages need speech to text.
- The iOS app needs the source `ios_client` (and `ios_client_voice` for voice messages), which existing setups get at
  the next start, and an API token with the area `app`. Operator accounts have the area; a token issued for one before
  this version does not.
- The iOS app also shows what is said on Telegram and in the web chat, so **a token with the area `app` also reads it**.
  For operators who use the app, voice notes on Telegram, both ways, are kept as long as their messages are.
- API: `send-chat` takes an optional `key`; a message sent again under the same key is taken once (until Wisp restarts).

### Changed

- A Telegram reply answers only the question it replies to, and the assistant is told which question or job you reply
  to, also after a restart. A reply to anything else answers no question and takes back a "yes" not yet used.
- Once you have sent a message from the iOS app, a plain answer counts only where the question was shown. Elsewhere,
  reply to the question; Wisp tells you when an answer didn't count.
- The assistant answers, or says why not, within about 10 minutes of starting on a message, however often it retries.
- A file that waits to upload shows "Waiting its turn", or "The server is busy, trying again", instead of 0%.
- Every 413 for a request body over the size limit has the code `too_large`. A request whose `Content-Length` was already over the limit got no code in 0.1.1.
- The built-in Front and brain prompts have new rules for replies.
- What you wrote while a permission question was open is given to the assistant again when the question is answered or expires, with a note that it doesn't answer it.

### Fixed

- A "no" from before a restart or a failed turn, or one that arrives out of order, no longer lets a later "yes" allow a
  permission request.
- After a restart, a job that had a question open or given up may ask one time more.
- A question from the brain that expired or was closed while Wisp was down is no longer asked after the restart.
- A job is no longer lost when Wisp is killed just as its first turn begins.
- When a job can't start and many reports wait for it, your own messages are no longer dropped without a word.
- When the assistant could not hand a task over, it no longer answers "On it."; it says that it got stuck, or that it did
  not do it.
- A setup change saved while one operator's message is being answered no longer makes the others wait for that answer.
- A setup change whose setup can't be loaded no longer stops the assistants; it is tried again.
- A Telegram account changed during a call is looked up once the call has ended.
- A settings reload or setup change while operators were being looked up on Telegram could leave them shown as not
  found.
- A refused upload is tried again by the page for up to ten minutes, instead of failing.
- Web chat: a message sent again after its answer was lost is no longer posted and answered twice (until Wisp
  restarts), and a send that fails while the window is minimised or shows another chat is reported.
- Worker terminal: after keystrokes fail to send, nothing typed behind them is sent until you choose "Type again".
- A request under way while its account is deleted is answered `unauthenticated`, not `forbidden` or "not found".
- An encoded slash in an operator's path no longer gets past the access check as another operator.

## [0.1.1] - 2026-12-23

A release of fixes: messages, jobs and permission answers survive restarts, outages and setup changes better.

### Changed

- A "yes" to a worker's permission request counts only while the brain session that got it keeps running; if that session does not act on it, it is asked again.
- The brain names the permission requests its question is about, and the answer allows only those.
- While a call delays a changed Telegram account from taking effect, what would be written on Telegram is shown in the web chat.
- The web UI is built on Mantine 9 and current dependencies; it looks and works as before.
- The account page's session list names the SSO provider by its label.
- At most 6 uploads of one account (16 in all) run at once; the console sends files three at a time.
- The problem code of a request body found too large while it is read is `too_large`; it was `request_entity_too_large`. A request whose `Content-Length` is already over the limit gets a 413 without a code.
- The brain's image is on Alpine 3.25. Building the web UI needs Node 26.
- The built-in brain prompt has new rules for permission requests. A prompt you edited, or one with a draft, is not updated: take the changes over by hand.

### Fixed

- A restart while the assistant was answering no longer loses the message; it is answered once Wisp is back, if that is within 15 minutes.
- A setup change made while the assistant was answering no longer loses the reply.
- A hanging Claude process no longer blocks later messages: it is ended after about 90 seconds of silence (3 minutes while the model thinks), 6 minutes in all, and after a second try you are told why.
- A brain job whose turn failed just as Wisp stopped is no longer lost without a word: it is tried again after the restart.
- A brain turn that had finished is no longer run again after a restart if its process was slow to close; a job that had finished and reported is no longer run again when Wisp stopped during its last words, nor done again when its turn fails while another message waits.
- A timer or event that was waiting when a brain job finished no longer starts another turn; a message sent then reopens the job properly.
- A message to a brain session while Wisp shut down could empty what the session had waiting, so the work was lost over the restart.
- A message answered before a later part of the same turn failed now starts its job, as the answer said.
- A brain session that fails to start keeps its cause in the log; a job that never ran says it was not done.
- `wisp chat` shows the job a failed turn still started.
- When Claude can't answer, Wisp now says that the request was not done and why: the usage limit (with the time it resets), the sign-in, or Claude's service being overloaded or unreachable, instead of asking you to say it again.
- A message sent while a setup change was replacing the assistant was refused and never answered; it now waits for the new assistant.
- A setup change late in answering what a restart had cut no longer loses the messages still waiting.
- News and questions from the brain are no longer lost when Wisp stops, restarts or applies a setup change while the assistant is about to tell them, if that is within 15 minutes.
- A stop during a setup change no longer waits without a limit for a send that hangs.
- A start of the assistants and Telegram that can't load the setup is tried again, and `/readyz` shows it as degraded.
- A worker's permission request no longer runs out while its session waits for an answer to another question; it is asked about next.
- A "yes" to another question, a late answer to a question already given up or closed before the operator saw it, or words written before the question no longer allow a worker's permission request.
- A "no" sent to a permission question is no longer lost when a turn fails or the conversation is lost or compacted, and an earlier "yes" no longer allows the request.
- When Wisp denies a permission request itself, the brain is woken with the reason, so a worker left at its dialog can be stopped.
- Input that arrives as the Telegram gateway closes no longer panics with "send on closed channel".
- Messages that arrive before the operators' accounts are found are no longer ignored.
- When the assistant can't take a Telegram message, you are told to send it again instead of getting no answer.
- A Telegram voice note or file, and what was sent after it, that was still being fetched when Wisp stopped or restarted its Telegram connection is answered afterwards, or Wisp asks for it to be sent again.
- A Telegram message keeps the time it was sent, also when Wisp gets to it later.
- With Telegram off or not logged in, the result of a reminder or job meant for it was lost. It now shows in the web chat, marked; after a restart those of the last 7 days come back, at most 500.
- After a restart, news given again waits for Telegram to connect instead of being lost.
- A call that starts as a setup change is applied is no longer cut off from its assistant.
- The web chat shows new messages on a page that stayed open over a restart; a result meant for another channel counts as new until the chat has shown it.
- The web chat reconnects after a restart of Wisp behind a reverse proxy, instead of staying disconnected until a reload.
- The web chat and the API channel no longer show the error's text for a failed message.
- An administrator unlinking an SSO identity now ends the account's sessions.
- An action confirmed while offline is not sent later by itself; it fails at once, the form keeps what you typed, and you send it again.
- An answer that comes after you moved on no longer changes the page you are on; failures, and tokens or recovery codes you did not see, are reported.
- A playground message that could not be sent is no longer shown as sent, or twice after sending it again.
- Sending a chat or playground message, or saving a secret, right after its file arrived could leave the file out; a secret can no longer be saved while its file is still being read, and a failed read is reported.
- A saved secret's value no longer stays in the page's request cache.
- An empty file picked for a secret is refused instead of silently keeping the old value.
- Text typed or files added while a message is being sent are no longer cleared.
- The playground and a live worker terminal reconnect after a restart behind a reverse proxy, without repeating output or losing new events.
- A sign-in request that is cancelled or times out is no longer reported as an internal error, and a late request with a replaced session cookie no longer signs the browser out.
- The "Confirm it's you" dialog opens above the dialog or drawer that asked for it, so its password field is no longer hidden.
- Files over 1 MiB can be sent in the web chat, the playground and the API, up to 20 MiB, also over slow connections; large downloads are no longer cut off after a minute. A reverse proxy in front must allow 21 MiB.
- Uploading a file from the console no longer fails for a signed-in browser.
- Clearer messages for a file that is just over the size limit or sent without a length.
- An upload for an operator that doesn't exist is refused before the file is sent, and a failed upload no longer leaves its temporary file behind.
- A start of the workers' core that fails is tried once more a second later.
- A failed removal of containers left by an earlier run is tried again later, without slowing container starts.

## [0.1.0] - 2026-12-22

The first release of Wisp, a self-hosted personal assistant: one persona that its operator talks to in the web console,
on Telegram (text, voice notes and calls) and through an API. A Front talks, and a brain does the work. The desktop
companion is not part of it yet.

### Added

- Version tags publish both images without Claude Code to Docker Hub, `aurimasniekis/wisp` and
  `aurimasniekis/wisp-brain` (linux/amd64), with build provenance and each with its source image
  (docs/container.md, "Published images").
- Release archives carry the licence texts of Go and of every Go module in the binary (`third_party_licenses/go/`),
  and Ghostty's include those of the code and data in its WebAssembly build. They include libopus's and json2yaml's,
  whose code is in linked modules, and NOTICE says where to get the source of the MPL-2.0 module.
- A container image for wisp (`Dockerfile`, `make image`; linux/amd64): the web UI, TDLib and NTgCalls, Claude Code,
  herdr-core for the workers and the Docker client, on Debian 13. It runs as an unprivileged user with a read-only root.
  The target `wisp-base` leaves Claude Code out (docs/container.md).
- Images without Claude Code for public distribution: the brain's image has the target `brain-base`
  (`make brain-image BRAIN_IMAGE_TARGET=brain-base`), `deploy/` has Dockerfiles that add the pinned Claude Code to
  either image by digest, `make image-sources` builds a source image for each (the source of its packages, all but a few
  large permissively licensed ones, and of NTgCalls, FFmpeg and GLib), and the brain's image without Claude Code carries
  its packages' licence texts. Without Claude Code, `wisp serve` warns at start and a chat message is answered with an
  error that says how to add it.
- A Docker Compose example (`deploy/compose.yaml`) and a deployment guide (docs/deployment.md): a rootless Docker daemon
  for wisp alone, limits, the key as a file, a reverse proxy behind a tunnel, moving an existing data folder, backup and
  update.
- `wisp serve --trusted-proxies` (`WISP_TRUSTED_PROXIES`): CIDR ranges of the reverse proxies in front of the console.
  From these, the client's address is read from `X-Forwarded-For`, so sign-in throttling, sessions, API tokens and
  the audit log no longer see one shared address. Empty by default: the header is ignored. The access log now has
  `client_ip`.
- Limits for the brain's containers: `--brain-memory`, `--brain-cpus`, `--brain-pids` and `--brain-network` on
  `wisp serve` and `wisp chat` (`WISP_BRAIN_*`). The host's network is refused. A daemon without cgroups does not
  enforce the memory, CPU and process limits (docs/brain.md, "Sandbox"); `wisp serve` warns at start when it can't
  enforce the memory or process limit.
- Limits on what runs at once, for hosts with little memory: `--brain-parallel-turns` (`WISP_BRAIN_PARALLEL_TURNS`,
  4 brain turns per operator) and `wisp serve --max-workers` (`WISP_MAX_WORKERS`, 4 workers over all operators); 0 is no
  limit. Turns above the limit wait in line, as `queued` sessions, also across a restart. A worker above it is refused
  with an error that tells the brain what it can do. On Linux the kernel now kills a worker before wisp when memory
  runs out. Workers left running by a crash of wisp are ended at the next start.
- A worker's permission request no longer runs out while its session waits for a turn or handles it: the 10 minutes start
  after that, up to an hour after the request. The operator's words allow a request only when they were asked after the
  session heard of it.
- Release binaries include the web UI, so `wisp serve` serves the console without `--ui-dir`. Release archives
  carry the licence texts of the UI's packages and fonts in `third_party_licenses/`.
- Status expressions have `clock(t)`: a time in the operator's zone, for people ("09:23" today, "Thu 09:23" this week, the date before).
- Call replies are streamed: a reply that isn't a stored line starts playing with its first audio instead of after all of it has been made, and is stored once finished. The call's timings count from the first audio.
- Stock voice lines written by a model: on the Voice page, pick a category (greeting, filler, ack, done, sorry, goodbye) and a count, and Opus writes new lines (up to 50) in the persona's voice, with audio tags, each spoken and stored under the category. The lines table filters by category, voice and model. A call's greeting picks from these too.
- `voice.tts.volume`: how loud spoken audio plays in calls and is sent in voice notes, in percent (1–200, default 100). It applies at playback, so stored voice lines follow it too.
- The assistant can end a call: when the operator says goodbye, the Front marks its answer `hangup="yes"` and the call ends once the goodbye has played.
- A call greets the operator 2.5 s after it connects, unless they speak first, with one of the persona's `lines.greetings` (the base has three plain ones), played from the voice-line store once made; the Front is told what it said and doesn't greet again. Before, a call stayed silent until the operator spoke.
- Call timings on a call's conversation page: connected → greeting and → first words heard, heard → answer playing, last words → transcript, and making the audio. A call's transcripts and state now belong to its conversation and show inside the turn they started.
- Memory ([docs/memory.md](docs/memory.md)): what the assistant remembers about its operator, as notes (one per person, place, preference or plan) in wisp's database, built on go-x `llm/memory` and `llm/dreamer`. The Front and the brain get them before a session's turn when they changed; brain sessions also search and read them, and `remember` a fact for later. Dreams learn the notes from the operator's conversations after a quiet spell and every night, each change citing what was said and checked by guardrails; one with a refused change waits for review. The console's Memory page shows the notes, their history with undo, and each dream with its evidence. Off until `settings/memory` turns it on.
- Tool calls' inputs and outputs and items' raw records show as a JSON tree you can fold, or as formatted JSON, with a copy button. JSON inside a tool's text result is opened too, and the Steps table sums a tool's output up by its keys instead of printing it whole.
- A new Brain page shows what the brain does, plans and did. It has the period's numbers (sessions by what started them, turns and their times, tool calls and failures, cost, problems), a Scheduled list (session timers such as "at 19:00, remind me", routines' next runs, question deadlines, what sessions wait on), triggers, turns by hour, recent problems and advice, every tool with its calls, failures and times, and a filterable list of sessions. Each session has its own page with its steps in order, their times and how long each took, its holds and tools (`GET /brain/stats`, `GET /brain/sessions/{thread}`; tool calls now record `at` and `duration_ms`).
- Nothing is left in silence. A Front turn still unanswered after its retries gets the advisor's advice and one more try, then a plain fallback (a brain note goes out as it is, a message gets "could you say it again?"); a failed Front session does the same. A brain job whose turn fails, or ends without telling the operator anything, is woken once with the advisor's advice, and then the operator is told it stopped.
- An advisor for stuck brain sessions: before telling the operator it couldn't do a job, a session calls `stuck`, and Opus 5.5 reads the request, the session's record and every tool it has (the services' too) and says what to do instead. The turn's unsent notes are withdrawn meanwhile, and `finish` with outcome `failed` needs advice first. The brain prompt also says a request to tell another agent, team or space to do something is passed on to them, and that its own limits are not facts about others.
- A worker toolkit: each worker gets the `wisp` MCP server, which knows which worker is calling (go-x `claude/hooks` v0.3.0) (`report_result` with text and files, `ask`, `report_progress`) and a CLAUDE.md that says what it is and how to report. A result wakes the brain with the text and its files already kept for the operator, instead of the brain reading the worker's screen.
- Voice on request: in implied routing the Front can add `as="voice"` (or `as="text"`) to a reply or send, which goes as that form on the same channel, so "send it to me as a voice message" gets a Telegram voice note. The Front no longer puts delivery in a task, and the brain no longer says it can't deliver.
- A brain note can carry `content`, what the operator asked to get (a menu, a list, a draft), whole and in its original language. The Front passes it on as it is and may copy it; before, the copy check made it boil a menu down to price ranges.
- The brain finds the branch at a named landmark (checks the candidates' addresses) instead of settling on a nearby one.
- The console shows what the status rules see: each operator's Pulse states, the latest event of each subject and the status they give, on the Brain page and under Configuration › Status, where the rules are written.
- Wisp publishes what happens on it to Pulse: with `publish: true` in an operator's `pulse` section, conversations,
  messages, Front turns, brain sessions, notes, tool calls, workers, calls and problems go out as
  `evt.wisp.<entity>.<action>` events, metadata only (docs/brain.md, "Publishing").
- Secrets from files: `wisp serve --secrets-dir` (`WISP_SECRETS_DIR`), such as `/run/secrets`, gives `${NAME}` the
  file `NAME`'s contents when no secret of that name is stored, ahead of the environment. The Secrets page lists
  them, read-only. For a Pulse client's `.creds` mounted by the deployment, say.
- A secret's value can be loaded from a file on the Secrets page (a Pulse `.creds`, a key), kept with its line
  breaks, which the one-line value field can't take.
- Files on the web chat, the API channel and the playground: attach them with the paperclip, a drop or a paste
  (screenshots and copied files), up to 10 a message and 20 MiB each (`POST /api/v1/attachments/{operator}`, then
  `files` on the message). They reach the assistant as Telegram's do: the brain looks at an image or reads a text
  file, and hands anything to a worker. The chat, playground and conversation pages show a message's files, images
  as thumbnails that open full size.
- Files to the operator: a brain session keeps a file a worker made (`share_file`) and sends it with a note
  (`note` `files`); the Front sends it with its words, Telegram as a photo or a document, the web chat and the
  playground with the message. `worker_send` hands files to a running worker.
- Workers get the MCP servers ticked **Workers**, their tools allowed but the denied ones, their secrets staged for the launch.
- Who may use an MCP server is set on the server: `for: [brain, workers]`, the **Available for** checkboxes in the
  console. The brain settings' `mcp` list is gone; the `mcp_for` migration moves it onto the servers, and a setup
  file's `brain.mcp` still works. The example setup no longer seeds placeholder servers.
- An open conversation's page follows it live: new items appear as they happen, with a Live badge; `GET /conversations/{id}` takes `after`.
- `wisp config list|get|put|delete`: one setup resource at a time from the terminal, checked like the console's.
- MCP server checks: wisp connects to each MCP server with its secrets and lists its tools (HTTP and SSE every
  5 minutes and after a change, stdio on request). The Health page lists every server, the MCP servers page shows
  each one's state, its tools and a Test button, and a new `mcp` health check degrades when one fails.
- Built-in prompts follow wisp: at start, a Front or brain prompt nobody edited (its text is an earlier built-in)
  gets the current built-in as its next version; edited and custom prompts are left alone.
- The Front can send a voice note from any source when the operator asks for one: `send` to `telegram_voice`.
- Deepgram speech to text ([docs/voice.md](docs/voice.md)), with go-x `deepgram`: live for calls and batch for
  voice notes; provider `deepgram`, a natural fallback for ElevenLabs' Scribe.
- ElevenLabs speech ([docs/voice.md](docs/voice.md)), with go-x `elevenlabs`: text to speech for calls
  (streamed) and voice notes (whole lines), and speech to text live (Scribe realtime) and for recordings.
  Provider `elevenlabs` in the voice settings.
- Telegram voice notes ([docs/voice.md](docs/voice.md#voice-notes)), with go-x `oggopus`: notes in are
  transcribed and passed on; replies on `telegram_voice` are spoken and sent as voice notes, captioned with
  their text.
- Files from Telegram ([docs/gateways.md](docs/gateways.md#files)): photos, documents, audio and video are kept
  as attachments and named in the message; the brain's `attachment` tool shows images and text files, and
  `start_worker` can give files to a worker. Served to the console, deleted with the conversations.
- Live checks of every answer ([docs/front.md](docs/front.md)): style and leak checks; style
  problems are recorded (`front.check`), leaks are sent back for another answer. `checks` in the front settings.
- Front restarts ([docs/front.md](docs/front.md)): a turn whose session fails is retried once on a fresh session,
  and a session that compacts its context is replaced; the new one keeps the short ids and gets a recap of the
  conversation's last lines.
- Web chat ([docs/gateways.md](docs/gateways.md#web-chat)): a messenger on every page that talks to an operator's live
  assistant on `web_chat`, with answers and later notes streamed in; area `chat` for operators. A bubble at the bottom
  right counts new answers and opens a window there that resizes from its edges, fills the screen on a phone and
  remembers its size, operator and channel. An old `/chat` link opens it. The same endpoints serve the `api` source for
  programs, with `wait` to get the answer in the response.
- Worker takeover ([docs/brain.md](docs/brain.md#takeover)): an admin types into a live worker's terminal from its
  page; the brain stops typing and waking on its turns until it is handed back, then reads the screen and carries on.
- Conversation retention ([docs/console.md](docs/console.md#conversations)): `keep` in the conversations settings
  deletes ended conversations (but not those with feedback) with their items every hour, and the finished
  workers of threads left empty, with their recordings and directories.
- The Pulse feed ([docs/brain.md](docs/brain.md#pulse)): follows Pulse over NATS with the operator's own Pulse client
  (`pulse: {url, creds, api, subject}`): events arrive live, state changes are verified with pulsed's signing keys, and
  the feed starts from each state's latest change. Each live assistant feeds the computed status and the brain's
  subscriptions and watches from it. The MCP server stays for lookups. The Brain page shows each feed.
- The brain's stored state ([docs/brain.md](docs/brain.md#stored-state)): a live assistant's sessions, holds,
  open questions and conversations survive a restart (`brain_sessions`, and a `/work` Docker volume per
  operator); a session cut short or whose workers stopped is woken to say so.
- The audit log ([docs/console.md](docs/console.md#audit)): sign-in events and every write through the API and
  Terralink, in a tamper-evident go-x `auditchain` with sealed details; the Audit page lists, filters and
  verifies it (`GET /api/v1/audit`, `GET /api/v1/audit/verify`).
- Linking SSO identities to your own account on the account page, and any number of SSO providers, each with
  its own redirect URI (go-x `auth/webapi` v0.2.1).
- The Brain page: the live assistants' brain sessions with their holds, questions and workers, a wake for
  admins, and every brain session's history from its items (`GET /brain/live`, `GET /brain/sessions`,
  `POST /brain/wake`).
- Forms for every configuration kind and settings document, generated from the Go types and their doc
  comments (`internal/setup/formgen`), with the JSON editor kept as a tab on the same document.
- The `operator` role ([docs/console.md](docs/console.md#accounts-and-sign-in)): an account linked to operators
  sees only their conversations, feedback, playgrounds and workers; others read as `404`. Set with
  `PUT /api/v1/accounts/{id}/access` or the role and operators on the Accounts page (a step-up). The last admin
  stays one.
- Voice ([docs/voice.md](docs/voice.md)): the `voice` settings (text-to-speech and speech-to-text providers,
  voice, models, fallback), a voice-line store that reuses every line said before (matched by its words and
  audio tags, several takes, categories, plays), stored audio (content-addressed under `<data>/audio`, served at
  `/api/v1/audio/{id}`), per-side health with a minute's back-off, system lines for when a side is down, and the
  items `speech.heard`, `speech.spoken` and `speech.problem` in the turn's conversation. Only what the persona says is
  stored. ElevenLabs and Deepgram are built in; OpenAI-compatible speech is not yet.
- Playground voice: on speech sources the typed text stands for speech to text, and replies to spoken sources go
  through text to speech, with the audio to play under each reply.
- Console: the Voice page (both sides' state, system lines, a test line, every stored line with its audio) and
  the Health page; conversations play the spoken audio in their turn.
- Health and metrics: go-x `health` checks (database, data directory and disk, both speech sides) on
  `/healthz`, `/readyz` and `/api/v1/health`; Prometheus metrics (go-x `metrics`, namespace `wisp`, with speech
  requests, latency, billed characters and audio, and voice-line hits) on `/metrics` for a token with
  `metrics:read`, or unauthenticated on `--metrics-addr`.
- Telegram's native libraries: pinned, SHA-256-checked TDLib 1.8.61 and NTgCalls 3.0.7, and their bindings over
  purego (`internal/telegram/{libs,td,ntg}`), with an ABI test against a C stand-in.
- The Telegram gateway ([docs/gateways.md](docs/gateways.md)): live assistants per operator in `wisp serve`
  (`internal/live`), and the persona's Telegram user account (`internal/telegram`): operators' chat messages in and replies
  out; calls from operators answered with live speech to text, spoken replies and talking over the reply; outgoing
  calls with a ring timeout that falls back to the chat; the speech-down line and hang-up in calls; everyone else
  ignored and recorded. The login (phone, code, two-step password) is on the console's Telegram page, the API
  (`/api/v1/telegram`, area `telegram`, with step-up) and `wisp telegram login`; `wisp telegram libs
  install|status` fetches the libraries. A `telegram` health check follows the account.
- Brain workers ([docs/brain.md](docs/brain.md#workers)): sessions start interactive Claude Code in recorded
  120×40 terminals of an isolated herdr core (`internal/worker`, go-x `claude/interactive`), each in a fresh empty
  folder where it clones or fetches what its job needs (`workers.allow` in the brain settings, read at each start;
  `wisp serve --workers=false` turns them off). The tools
  `start_worker`, `worker_status`, `worker_read`, `worker_send`, `decide_permission` and `worker_stop`; turns,
  dialogs, permission requests (relayed by `wisp hook`, denied when unanswered) and exits wake the session and
  are `brain.worker` items. Every terminal is recorded whole (go-x `term/recording`, 256 MiB cap) and served at
  `/api/v1/workers` (area `workers`): records, a live SSE stream and an asciicast v3 download. The console's
  Workers pages and conversations show the terminal with ghostty-web, live or replayed.
- SSO sign-in configuration: `sso_provider` resources (OpenID Connect, client secrets as `${NAME}` secrets) and the
  `sign_in` settings (JIT account rules, SSO second factor), in setup files, the console (Access → SSO providers,
  Settings → Sign-in) and Terralink. A change rebuilds sign-in in place; an unusable configuration leaves SSO off,
  reported by the `signin.sso` health check.
- Sign-in: console accounts with passwords, TOTP and recovery codes, browser sessions with CSRF protection and step-up,
  and `wisp_at_…` API tokens per account (go-x `auth/webapi` and `auth/sqlstore`). Every API request needs a session or
  a token, `--dev` included; `wisp account add` makes the first account, `/api/v1/accounts` manages them, and Terralink
  takes account tokens. `wisp serve` needs a key-encryption key and takes `--public-url`.
- Console sign-in: the sign-in page (password, authenticator or recovery code, SSO buttons), a session gate that
  returns to the page after sign-in, step-up for sensitive actions, and the account (password, authenticator app
  with QR code, sessions), API tokens and accounts pages. Deleting an account revokes its tokens; an account
  added with `wisp account add` works in a running server within seconds.
- The Front, the assistant's voice: one long-lived Claude Code session per operator across every source, with
  format retries, do-not-disturb and live-source guards, threads for work handed to the brain, and
  an item for everything it does ([docs/front.md](docs/front.md)).
- The brain, which does the work: sessions of headless Claude Code in a sandbox, woken by Front tasks, timers,
  Pulse events and states, routines and outside calls, routed by thread. Sessions subscribe, watch, schedule their
  own wakes and ask the operator one question at a time; how long a question waits depends on its urgency, and an
  unanswered question falls back to its default. Every session, wake, turn and tool call is an item
  ([docs/brain.md](docs/brain.md)).
- The hub joins one operator's Front and brain: the Front's tasks go to the brain, and the brain's notes come
  back to the Front, a turn's notes together. `wisp chat` runs both when the setup's `brain` section names a
  container image (`make brain-image`), with `/event`, `/state`, `/wake` and `/sessions` to drive the brain by
  hand.
- The stored setup is configuration resources: one row per operator, persona, source, status field,
  phrase list, MCP server, routine and settings document, each with a revision. Every write is checked against
  the whole setup in its transaction and recorded in a go-x `changefeed`. The Front's and the brain's prompts are
  versioned like go-spaceman's (a draft, immutable published versions, rollback, diff); `wisp seed` and imports
  publish a new version only when the text changed. Secrets are sealed in the database with a go-x `keyring`
  (key-encryption key from `WISP_KEK_FILE` or `WISP_KEK`) and never read back through the API
  ([docs/console.md](docs/console.md)).
- Conversations: every item belongs to one, started by an operator message on a source, a call, or a brain
  session from a routine, an event or an API wake. Brain sessions inherit the conversation of the task that
  started them; a note after its conversation ended starts one that follows it. Text conversations end after a
  quiet gap (`conversations` in the setup, 30 minutes by default), calls when the call ends. Session items
  name the prompt version they ran with.
- `wisp serve`: the console's API (`/api/v1`: configuration resources, prompts with drafts, publishing, rollback
  and diff, write-only secrets, conversations with their items, feedback, and the change feed at `/api/v1/watch`),
  described in `api/openapi.json`, and the web UI. `wisp feedback list|show|resolve|ack` reads operators' feedback back, with
  the conversation it is about, to improve the prompts.
- The playground's server side: `wisp serve` runs an assistant per operator for the playground page, with or without the
  brain, streams every turn's deliveries and tasks to the page, and flags its conversations as playground ones. `wisp
  chat` and the playground take secrets from the secrets store, then the environment.
- The Front starts its session when the assistant starts, and replaces a session idle for `session_idle` (30
  minutes by default) with a fresh, warm one, so a message never waits for the CLI to start.
- `wisp serve` keeps a playground running for every operator, with one Front session until **Clear playground**,
  which saves its conversations and starts afresh from the stored setup; a setup change is shown, not applied. The
  chat shows the brain's tasks and items between the messages, the Prompts card shows the system prompts, and
  sources are tabs with readable names.
- Status fields can be computed: a field's `expr` (expr-lang) reads Pulse `states` and `events` and picks one of
  its values. The status follows every state change and event (and the time, each minute); a computed field
  cannot be set directly. `wisp chat`'s `/state` and `/event` and the playground's new World card feed it, with
  or without the brain; the playground's state and event endpoints are now `/state` and `/event`.
- The conversation page shows what the models were sent: the system prompt of each Front and brain session behind
  a toggle (the conversation API returns the Front sessions as `sessions`), with envelopes, outputs, tool calls and
  raw records highlighted by `@tanstack/highlight`.
- The playground records every input in its run, so a page that comes back shows the whole run, and edits the status as
  a JSON object.
- Terraform through Terralink: `wisp serve --terralink` publishes the `wisp` Link, with a resource type per
  configuration kind (`id`, a JSON `document`, `position`, `revision`), prompts and write-only secrets, checked by
  the Terralink conformance suite. A resource's document must carry the resource's own id.
- `operator.zone`: the operator's time zone; the Front and the brain show times in it.
- The database is opened with go-x `sqlitedb` and migrated with go-x `sqlmigrate`.
- The setup's `mcp` section: the operator's MCP servers, with secrets referred to as `${NAME}` and taken from the
  secrets store, a secrets folder or wisp's environment, and per-server deny lists. Each launch receives them through a
  go-x `claude/settings` profile, which now configures the whole brain launch (prompt, skills, credential) in a config
  directory of its own.
- The setup: sources, status, settings, the base personality, personas and operators as data, seeded
  once from a YAML file into SQLite (`wisp seed`, `wisp import`; `wisp.setup.example.yaml`).
- Persona bundles with a neutral default persona ([docs/personas.md](docs/personas.md)).
- The console's web UI scaffold in `ui/`: React, Vite, TanStack Router and Query, and Mantine themed from go-orbit's
  design tokens. `make ui` builds it, and `-tags embedui` embeds it
  ([ui/README.md](ui/README.md)).
- The console's pages: an overview; conversations with filters and a timeline nested by span (Front turns with
  what came in and what was delivered, brain sessions by thread with collapsible tool calls, the raw record on
  demand); feedback on a conversation or an item with replies and state changes; a JSON editor per configuration
  kind and the settings documents, with If-Match, the whole-setup check's findings and reload on a conflict; prompt
  drafts, publishing, version history, diffs and roll back; write-only secrets; and the playground with one chat and a
  source switcher (unread counts on the others), status, calls and brain controls. The change feed keeps open pages current and drives the live badge.
- `wisp chat` to talk to the Front from the terminal, and `wisp items` to print what it did.
- Repository bootstrap: toolchains, conventions, CI, Dependabot and the tag-gated release configuration.

### Changed

- The brain's image pins its base image and Claude Code (version and SHA-256) instead of installing the latest one.
- Brain containers now start with limits by default (2 GB of memory without extra swap, 2 CPUs, 512 processes), with
  all capabilities dropped and `no-new-privileges`. The network is Docker's default, as before.
- With workers, the brain coordinates: it calls the operator's services (MCP) itself and hands what they don't cover (web lookups, research, writing, code, files, commands) to a worker. Workers run on Opus 5.5 (`claude-opus-5-5`) unless the brain settings' `workers.model` names another.
- Abilities are gone. The Front answers only what it knows from the conversation and hands the brain everything else in plain words: anything that needs a tool, a service, fresh information or an action, or that is hard or long. The brain decides how, with a worker for longer jobs, and every session gets every MCP server for the brain. The Front's prompt names those services. The Abilities page, the `ability` kind (and its Terralink type) and per-ability MCP narrowing are removed; a migration deletes stored abilities, and a setup file's `abilities` section is ignored. Before, the Front refused anything the abilities didn't list.
- The Settings page shows one settings document per tab (the open one in the URL), and forms show their groups on tabs instead of one long column.

### Fixed

- With Telegram disabled, a setup or secret change made before the assistants had been started crashed wisp.
- An assistant that failed to start, because wisp came up before Docker or Docker hung, stayed stopped until the
  setup changed or wisp restarted: no chat, reminder or routine ran. It is now tried again with growing delays (3 s
  up to 1 minute), the docker commands of a container's start and removal have time limits, so shutdown no longer
  hangs on them, and the error carries Docker's own message. Containers that a killed wisp left are now removed
  also when Docker was down as wisp started again.
- Setup changes in quick succession could start an operator's assistant twice and leave one, with its brain
  container, running.
- A reminder, a finished worker's report, an expired question or a routine run was lost when the brain failed to
  start and nobody was waiting for an answer. Such starts are now tried again after 1, 5 and 15 minutes, across
  restarts; then one note says what was not done. Sessions that failed together, or that a restart wakes, start
  5 s apart; after a restart the operator's own message doesn't wait behind them. A reopened session no longer keeps the failed outcome of its earlier run.
- `wisp serve` never came up when Docker commands hung: removing an earlier run's brain containers now gives up
  after 30 s with a warning.
- A brain session whose process failed to start was dead for good: nobody was told, and later messages on its thread
  were dropped. When the operator is waiting for an answer, it is now rescued once, then they are told the job
  stopped, and a later message starts it again. A routine run that can't start ends, so failed runs don't pile up.
  A brain container that was removed or has stopped is replaced without restarting wisp, and a conversation lost
  with it is begun afresh, which the session is told.
- Checking an MCP server while the periodic check was finishing could crash wisp.
- The processes wisp starts (the Front, dreams and the stock-line writer, stdio MCP servers, the Docker CLI, the
  workers' herdr core and terminals) no longer inherit `WISP_KEK_FILE` or `WISP_KEK`. A herdr core that an earlier
  wisp left running (after a crash or a kill) still has them: stop it once after upgrading. A process running as
  wisp's user can still read the key file.
- A `${NAME}` reference no longer reads wisp's key-encryption key from the secrets folder: not by a name starting
  `WISP_KEK`, nor, under any name, from the file `WISP_KEK_FILE` or the `--dev` key leads to, nor from a copy or a
  renamed file (the key is recognised by its content, in environment variables too); the Secrets page does not list it
  either. When the key file can't be read, every value that reads as a key is refused, with a warning. `wisp chat` without a key-encryption key now warns that stored secrets are not read.
- The Front, the memory dreams and the voice page's stock-line writer use the configured
  `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_API_KEY` secret (stored or a file), so it is enough for all of wisp, in a
  container too. Developers who are logged in to Claude Code locally: a configured credential now takes effect for
  these instead of that login, and an inherited `ANTHROPIC_AUTH_TOKEN` is removed from their environment.
- A stored Claude Code credential that does not open is now an error where it is needed, instead of being replaced
  by one from the environment or a local login. A stored `ANTHROPIC_API_KEY` that does not open no longer stops runs
  that have a working `CLAUDE_CODE_OAUTH_TOKEN`, and a secret that could not be read (a database error) is no longer
  reported as one that does not open.
- A restart no longer sends a brain note that was withdrawn: when a session asks the advisor, the notes it wrote that turn are held back, but a restart counted them as unanswered and handed them to the Front.
- Brain containers no longer pile up: wisp shuts down cleanly on SIGTERM too (it removed its containers only on Ctrl-C), and at start it removes the containers an earlier run of the same database left behind (a crash or a kill), found by their `wisp.brain.owner` label.
- The brain sees the operator's own words with a task (`<said>` in the wake), not only the Front's rewording, which could lose a name (a service's name read as an ordinary word).
- Telegram: a text over Telegram's 4096-character limit is sent in pieces, cut at paragraph, line or word breaks, instead of being lost. A message TDLib accepted but then failed to send is logged and recorded as a `telegram.problem` ("not sent") instead of passing as sent.
- A Pulse state that has ended (expired or cleared) is no longer active in the status rules when it keeps a value (`me.at_work` keeps `{"place": null}`, an iPhone driving state `{"driving": false}`): `state(name).active` is Pulse's own flag, not guessed from the value.
- A live transcript's recorded time ran from when the call's recognizer opened (136 s by the end of a call), because ElevenLabs sends no speech-start event; it now runs from the first partial words, with the end-of-turn wait (`commit_ms`) recorded too.
- The Pulse feed reads states with one plain consumer, left to expire, instead of an ordered one: every start used to try to delete consumers, which Pulse's credentials may not, and NATS logged a permission violation each time. NATS's asynchronous errors and the subscription's own trouble (missed heartbeats) now go to the log, labelled as such.
- A brain tool call's output was cut at 4,000 characters when it was recorded, so a long result (a list of spaces) was no longer JSON and showed as one long line. Items now keep 64 KB of it, cut at a character's edge, and an output still cut short shows laid out as JSON with a note.
- The brain session page and the conversation view were hard to read. A brain session on the conversation page now starts closed to its purpose, numbers and last word. A turn shows its envelope behind a toggle, each tool call on one line with its arguments, status and duration, and its result in a box. Events and turns are in time order, prose is no longer in mono, times are 24-hour, and the Steps table no longer wraps or cuts its columns (with gaps over a minute marked). Also fixed: a finished session showed as "running" when a turn recorded its end, the brain's own notes were blank, and every restart added a "restored" line to each finished session.
- A brain session reopened by a later wake read as ended (and could be listed twice) on the Brain page: its end is now its latest one, unless a wake came after it.
- The `data.disk` health check warned all the time on a big home disk: it now wants a flat 10 GB free instead of 5% of the disk.
- "Send it as a voice note" was forgotten when the result came minutes later, and the voice note boiled a menu down to prices in 40 words. The Front now marks the task with the form (`<task as="voice">`); the job's notes come back marked and must go out in that form. Content the operator asked for is read whole on voice, by name, with the names (dishes, places) kept in their original language inside English sentences, and the default Telegram voice note allows 200 words.
- Workers asked the operator about every tool call (a web search, each page fetched), and one started inside a project stopped at Claude Code's "Allow external CLAUDE.md file imports?" dialog. Workers now run in auto mode, where Claude Code's classifier allows what fits the job and only the rest is asked, and the CLAUDE.md files in the folders above a worker's are excluded.
- A brain session that finished was saved as still running, so the next restart woke it again to redo its turn, at a full turn's cost. Its state is now saved when its run ends.
- A restart no longer fills Conversations with empty brain conversations: restoring a saved session (and other brain bookkeeping) joins its thread's open conversation but starts none. A migration deletes the empty ones already made.
- Pulse creds pasted into the Secrets page lost their line breaks, and the feed failed with "expected 3 chunks". Wisp now rebuilds the creds from their JWT and seed (line breaks lost or CRLF, or base64), and pasting text with line breaks into a secret's value keeps them.
- A message or a brain note that wisp stopped before answering is answered after the restart, once its gateway is back, instead of being left unanswered.
- A brain turn still running when wisp stopped could be saved as finished: the task was lost after the restart, with the operator told "I'll check" and nothing after. Such a turn now counts as cut, and its wakes, and the queued ones, come again after the restart.
- The Brain page's sessions showed starting and ending times in 1970 ("58 years ago"): items keep milliseconds, and they were read as microseconds.
- A `${WISP_KEK}` (or `${WISP_KEK_FILE}`) reference no longer reads wisp's key-encryption key from the environment.
- The assistant knows the operator's services: brain turns name their MCP servers (`services`), and the Front's prompt
  lists them, with an MCP server's new optional `summary`. Before, the Front said it couldn't
  ask, and the brain searched the web for a service's name.
- A setup change refused because something uses an MCP server that doesn't exist now says what uses it ("the brain
  settings (mcp) use MCP server …: take it out there first"), once.
- A brain MCP server that can't be set up (its secret not set, say) no longer stops the operator's whole live
  assistant, and with it Telegram: the brain starts without that server, and a `brain.problem` item, the
  Telegram page and the new `assistants` health check say why. Adding a missing secret now restarts the live
  assistants.
- Actions that ask for a recent sign-in outside the account pages (the Telegram login, managing accounts) sent
  the browser to sign-in, which came straight back, instead of asking for the password: a step-up 401 was taken
  for a lost session.
- The conversations list could freeze the browser tab, on opening it or a conversation: tables queued a page
  reset on every recomputed row model, which re-rendered them in a loop. Tables have no pages, so that's off.

[Unreleased]: https://github.com/aurimasniekis/go-wisp/compare/v0.5.3...HEAD
[0.5.3]: https://github.com/aurimasniekis/go-wisp/compare/v0.5.1...v0.5.3
[0.5.1]: https://github.com/aurimasniekis/go-wisp/compare/v0.4.0...v0.5.1
[0.4.0]: https://github.com/aurimasniekis/go-wisp/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/aurimasniekis/go-wisp/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/aurimasniekis/go-wisp/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/aurimasniekis/go-wisp/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/aurimasniekis/go-wisp/releases/tag/v0.1.0
