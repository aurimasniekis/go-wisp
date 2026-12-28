# The iOS app: source and API

**Status: milestone 1 is built.** This document is the contract for the iOS app and
the design of the server side behind it.
Milestone 1 (chat with voice messages, images and files) is specified in full, and so is the part of milestone 2 that
comes first, [inner traffic](#inner-traffic). It is built: the brain's work (`inner`), its workers
(`workers`) and their terminals (`terminal`). So are [topics](#topics) (`topics`).
For the rest (audio calls, a System tab) it only says what is kept free.

It has three parts:
1. [The contract](#the-contract): routes, shapes, events, limits, errors. The app can be built from this part alone.
2. [The server](#the-server): how the server keeps those promises, and what was rejected.
3. [Walk-through](#walk-through): the whole of milestone 1, and the brain's work and its workers, with `curl`.

## In short

- The app gets its own channel, `ios`, with two sources: `ios_client` (text) and `ios_client_voice` (voice messages,
  not live). Its routes are under `/api/v1/app`.
- A durable log per operator holds one row per message or attachment. A row has a 32-bit integer id, given out in the
  order rows are shown.
- The app catches up with a snapshot, one event stream that resumes from a cursor, and history that pages backwards.
- A send is stored before it is answered, carries the app's client id for good, and is answered by the assistant once,
  restarts included.
- What the operator asks in the app is answered in the app, a brain job's later answer included. A job's question is
  asked there too, and only there.
- The app also shows what is said on Telegram and in the web chat. It only shows it: nothing is sent to the app instead
  of there, and what is said in the app isn't shown there.
- On request it also gets the inner traffic: what the Front and the brain say to each other, sessions, tool calls, workers
  and their terminals. The token for the chat opens it all, and an app that doesn't ask notices nothing.

## Words

| Word | Meaning |
|---|---|
| **row** | One entry of the log, with its own id: a text message, or one attachment with its caption |
| **chat** | Where a row is shown, an integer: `1` is the **Quick Chat**, the talk with the Front |
| **topic** | A chat of its own, `2` and up, that the operator opens and returns to, see [Topics](#topics). Never called a thread: in go-wisp a `thread` is a brain session |
| **talk** | One stretch of conversation in the Quick Chat. When it has ended, it becomes a topic or goes among the small things |
| **cursor** | A position in the event stream: opaque text, at most 64 characters |
| **client id** | The number the app gives a send, so that a repeat is recognised |
| **file** | A stored attachment, `f-…` |
| **inner row** | A row that isn't part of the talk: a task, a brain reply, a session, a tool call, a worker |
| **job** | One piece of work of the brain, which is one brain session |

# The contract

## Rules for every route

- The prefix is `/api/v1/app`. Requests and answers are JSON, except file bodies and the event stream.
- **Credential:** `Authorization: Bearer wisp_at_…` on every request, downloads and the stream included. Never in a
  URL.
- **Permission:** the area `app`: `app:read` for `GET`, `app:write` for the rest. The operator role gets both.
  `app:read` opens [inner traffic](#inner-traffic) too, workers' terminals included.
- **Operator:** a request names it by its id in the path: `/app/{operator}/…`. An operator the account isn't linked to
  answers 404, as one that doesn't exist does.
- **Times** are RFC 3339 in UTC with milliseconds: `2030-01-02T10:00:00.000Z`. Cut them to whole seconds to sort.
- **An optional field is left out, never `null`**, in both directions. The app never sends `null`; in a request body
  the server treats it as left out. A required field that is `null` is a 422.
- **From the server, unknown fields, event types, row kinds and codes** can appear at any time: ignore them, but store
  the cursor of an event you ignore.
- **To the server,** request bodies refuse unknown fields (422), so a misspelt one is noticed. The app sends a field
  only when the server knows it, see [Versions](#versions).
- **The `Content-Type`** of a JSON request is `application/json`, with or without parameters. A request without one is
  read as JSON, any other type is a 415.

### Versions

The app and the server are updated apart from each other. `GET /app` says what the server can do:

- **`features`** names what this server has beyond the base (`GET /app`, snapshot, history, read state and the stream).
  Everything added later gets a name here, new request fields included. The app uses a route, a request field or a kind
  of file that belongs to a feature only when it is listed. Unknown names are ignored. A name never goes away within
  one `contract`.
- **The base has no name.** A server built between two parts of [Building it](#building-it) answers `contract` 1
  without all of the base. A route it doesn't have yet answers as [Errors](#errors) says for a 404 without a `code`.
- **`contract`** rises only when something here changes incompatibly. When it isn't one the app knows, the app calls
  nothing but `GET /app`, keeps its copy and its unsent messages, and says what must be updated: the app if the number
  is higher, the server if it is lower. It doesn't sign out.

| Feature | Has |
|---|---|
| `messages` | [Sending](#sending) text, and answers |
| `files` | Uploads, downloads, and `file` in a send |
| `groups` | `group` in a send |
| `voice` | The kind `voice`. Listed while the setup has `ios_client_voice` and speech to text is set up; a provider that fails just now doesn't take it away |
| `progress` | [Progress](#progress). Without it there is no `progress` event and the list in `ready` is empty |
| `other_channels` | Rows from Telegram and the web chat, see [Messages from other channels](#messages-from-other-channels). The app sends nothing for it |
| `inner` | `inner=true` on history and the stream, the kinds `task`, `brain_reply`, `session_start`, `session_end` and `tool_call`, and [a call's details](#a-calls-details). See [Inner traffic](#inner-traffic) |
| `workers` | The kind `worker` |
| `terminal` | [A worker's terminal](#a-workers-terminal) |
| `topics` | All of [Topics](#topics) |

A server that doesn't list a name can already have some of its routes and fields; the app uses none of them until it
does.

The app reads `GET /app` at its start, before it opens a new stream after one that ended, and after a 422 it can't
explain: the server may have been replaced by an older one. If the feature a refused message needs is no longer listed,
the message is kept and not counted as failed.

### Errors

Errors are `application/problem+json`, as in the rest of the API:

```json
{"type": "about:blank", "title": "Unauthorized", "status": 401, "detail": "invalid or expired token", "code": "unauthenticated"}
```

`code` is stable, `detail` is for logs. A 422 may add `errors`, a list of `{"field", "message"}`.

| Status | Code | When | The app |
|---|---|---|---|
| 401 | `unauthenticated` | The token is missing, wrong, expired or revoked (an administrator can do that with a password reset), or its account is gone | Signs out and wipes |
| 403 | `forbidden` | The token is valid but lacks the `app` area | Asks for a new token, keeps its data |
| 404 | `not_found` | No such operator or chat for this account, or a topic that was deleted | Reads `GET /app` again, see [Operators](#operators). If the operator is still listed, the chat is gone |
| 404 | `file_unknown` | The server doesn't know this file id. A malformed id and another operator's file get the same | On a send: uploads the file again. On a download: repeats with backoff |
| 404 | `call_unknown` | The operator has no `tool_call` row with this id | Doesn't repeat |
| 404 | `worker_unknown` | The operator has no such worker | Doesn't repeat |
| 405 | none | The server doesn't have this method on this route: it is older than the app | Doesn't repeat, says that Wisp needs an update, and tries again after the next `GET /app` |
| 408 | `upload_timeout` | An upload stopped or took too long | Repeats with backoff, see [An upload without an answer](#an-upload-without-an-answer) |
| 409 | `conflict` | A row already has the file, whoever sent it (once it is deleted: 410). Or the group index is taken | Doesn't repeat the request |
| 409 | `too_many_topics` | There are `topics_all` topics. [Changing topics](#changing-topics) | Says so. Doesn't repeat until the operator has deleted some |
| 409 | `chat_busy` | A topic can't be deleted while a message in it is `queued` or `taken`, and a talk of the small things can't be moved while a question in it is open | Says so, and offers it again |
| 409 | `not_a_topic` | The Quick Chat can't be renamed, archived or deleted | Doesn't repeat |
| 410 | `cursor_expired` | The stream no longer has the events after this cursor | Takes a new snapshot |
| 410 | `cursor_unknown` | The server never gave this cursor, a malformed or too long one included, or lost it (a restored backup) | Drops its copy of this operator, **except messages the server hasn't accepted yet: those stay and are sent**. Takes a new snapshot |
| 410 | `file_gone` | The file is deleted for good, or on a send its stored bytes are damaged | On a download: stops asking. On a send: uploads the file again |
| 410 | `output_gone` | The server no longer has what the call was given and answered | Says so, keeps the row |
| 410 | `terminal_gone` | The worker's recording is deleted, or there was none | Says so, keeps the row |
| 411 | `length_required` | An upload without `Content-Length` | Repeats with it |
| 413 | `too_large` | A body over its limit | Doesn't repeat |
| 415 | `unsupported_media_type` | A JSON request with another `Content-Type` | Doesn't repeat |
| 416 | none | A range outside the file | Drops its partial copy, downloads whole |
| 422 | `validation_failed` | A field is wrong, and `errors` says which; or the body isn't valid JSON (never a 400) | Doesn't repeat. For a message, see [Versions](#versions) |
| 422 | `bad_file` | The bytes aren't what the declared kind needs | Uploads it once more as a `document`. An empty file, or a `document` that gets this: doesn't repeat |
| 422 | `voice_too_long` | A voice message over the limit | Doesn't repeat |
| 429 | `rate_limited` | Too many unsent files of the last hour | Waits for `Retry-After`, which is always there, in seconds: 60 for an upload and its check |
| 503 | `unavailable` | Not possible now | Repeats with backoff |
| 503 | `not_set_up` | The server's setup has no source for the app. Sends and uploads | [Stops and says so](#needs-a-repair) |
| 503 | `files_missing` | The server's file store is missing. Uploads, downloads and new sends with a `file` | [Stops and says so](#needs-a-repair) |
| 507 | `insufficient_storage` | The server's disk is nearly full | Repeats with backoff, up to an hour apart, and says so |

**401 has one meaning.** On these routes a token gets no other 401. Something in front of the server can answer 401
too, so the app wipes only when the body is a problem document with `code` `unauthenticated`.

**A 404 without a `code` on a route of this contract** means that this server doesn't have the route yet. That holds for
every part and every later addition. The app doesn't repeat the request, tells the operator that Wisp needs an update,
and tries again after the next `GET /app`.

**What else isn't in the table** (another status, a 5xx without one of these codes, a broken connection): repeat with
backoff.

#### Needs a repair

`not_set_up` and `files_missing` last until somebody repairs the server, so repeating is of no use. The app stops
repeating what got the answer, keeps it, and tells the operator what is wrong. `problems` in `GET /app` lists the same
codes for each operator: the app reads it at its start, when it opens a stream, and every 5 minutes while it is open and
something is held back. Once the code is gone, it goes on by itself, with the same client ids and `written_at`.

- `not_set_up` stops sends and uploads. Reading and downloads work, and the repeat of a send that was stored still gets
  its 200. A send with a fault of its own gets that first, a 422 or a 404: see [Sending](#sending).
- `files_missing` stops uploads, downloads and new sends with a `file`: such a send gets 503 `files_missing` and nothing
  is stored. The repeat of a send that was stored still gets its 200. Messages without a file work.

### Limits

`GET /app` gives them; use those, not this table.

| Limit | Value |
|---|---|
| `file_bytes` | 20971520 (20 MiB) |
| `group_files` | 10 rows in a group |
| `text_chars` | 8000 Unicode code points |
| `voice_seconds` | 600 |
| `unsent_files` | 100 files uploaded and not sent yet, per operator. Uploads that run count |
| `unsent_bytes` | 1073741824 (1 GiB) of them |
| `unsent_days` | 7: then an unsent file is deleted. Sooner when one of the two limits above is reached, see [Uploading](#uploading) |
| `streams` | 16 open streams per operator |
| `terminals` | 4 open [terminal streams](#a-workers-terminal) per operator, not counted among `streams` |
| `topics` | 500 [topics](#topics) that aren't archived. One more archives the one left alone for longest |
| `topics_all` | 5000 topics, the archived ones included |
| `title_chars` | 80 Unicode code points of a topic's title |

## Who am I

`GET /api/v1/app`

```json
{
  "contract": 1,
  "features": ["messages", "files", "groups", "voice", "progress", "other_channels", "inner", "topics",
               "workers", "terminal"],
  "server": {"id": "s-01j00000000000000000000000", "version": "0.3.0", "time": "2030-01-02T10:00:00.000Z"},
  "account": {"id": "01j00000000000000000000001", "name": "alice", "display_name": "Alice", "role": "operator"},
  "credential": {"kind": "token", "expires_at": "2030-12-31T00:00:00.000Z"},
  "operators": [{"id": "alice", "name": "Alice", "assistant": {"name": "Wisp"}, "problems": []}],
  "limits": {"file_bytes": 20971520, "group_files": 10, "text_chars": 8000, "voice_seconds": 600,
             "unsent_files": 100, "unsent_bytes": 1073741824, "unsent_days": 7, "streams": 16, "terminals": 4,
             "topics": 500, "topics_all": 5000, "title_chars": 80}
}
```

- `server.id` is made once, when `wisp serve` starts, and kept in the database under the key `app.server_id` in
  `meta`: it doesn't change with the address, a restart or an upgrade, and a restored backup keeps it. A backup made
  before a server with this id first started has none, so the server makes a new one after it is restored. A copy of the
  database, such as for a test server, has the original's id, so the app can't tell the two apart.
- `operators` are those the account may use and that the setup still has, in the setup's order. An administrator sees
  all of the setup's. It can be empty.
- `assistant.name` is the persona's display name for that operator.
- `problems` has `not_set_up` or `files_missing` while they last, see [Needs a repair](#needs-a-repair). Often empty.
- `credential.expires_at` is absent when the credential doesn't expire. Tokens last a year at most.
- `credential.kind` is `token` for an API token and `session` for a browser session, which the app doesn't use. A session has no `expires_at`.
- `features` lists only what this server has. Until a part of [Building it](#building-it) lands, its names are missing; the example above shows all of them.

### Operators

- **An operator's id** is 1 to 64 characters of `A-Z`, `a-z`, `0-9`, `_`, `.` and `-`, and begins with a letter or a
  digit. Compare it exactly: `Alice` and `alice` are two operators. A file system that ignores case can't tell the two
  apart, so don't use the bare id as a folder's name.
- **It never changes.** The name can. An operator who gets another id is another operator, with an empty log.
- **The same id is the same operator.** One who is removed from the setup and added again under the old id finds their
  log as it was. So an id must not be given to another person; the server can't notice it.
- **Keep the local copy under `server.id` and the operator's id.**
- **When `GET /app` no longer lists the operator,** that isn't a 401: the account lost the operator, or the setup
  changed. The app stops showing the chat and sending, says so, and keeps the copy and the unsent messages. If the
  operator is listed again, it goes on from its cursor. The copy goes when the app signs out, or when the person asks
  for it. The list is never shorter because of an error: a setup that can't be read is a 503.

## A row

One shape everywhere: the snapshot, history and `message` events.

```json
{
  "id": 1042,
  "rev": 2,
  "kind": "message",
  "chat": 1,
  "at": "2030-01-02T10:00:03.120Z",
  "from": "operator",
  "client_id": "-4611686018427387904",
  "reply_to": 1040,
  "text": "Two photos from the garden",
  "format": "plain",
  "group": {"key": "9b1f4c7e2a6d80535c0e7d1fa4b82c96", "index": 0, "size": 2},
  "file": {"id": "f-01j00000000000000000000002", "kind": "photo", "name": "garden.jpg", "mime": "image/jpeg",
           "size": 482113, "width": 1280, "height": 960},
  "state": "taken"
}
```

| Field | Meaning |
|---|---|
| `id` | The row's id, 1 to 2147483647 |
| `rev` | From 1, higher with every change of this row, see [Which copy is newer](#which-copy-is-newer) |
| `kind` | `message`. Others only where they are asked for, see [Inner traffic](#inner-traffic) |
| `chat` | The chat it was said in. It never changes |
| `topic` | The [topic](#topics) it belongs to. Absent while it belongs to none. An app without topics can see the field and ignores it |
| `at` | The server's time for it |
| `from` | `operator`, `assistant`, or `system`: a fixed line of the server, not the persona's words |
| `via` | The channel it was said on when that isn't the app: `telegram` or `web`, others later. Absent on the app's own rows. An app that doesn't know the field or the value shows the row like any other. See [Messages from other channels](#messages-from-other-channels) |
| `client_id` | On the operator's rows from the app: as sent |
| `reply_to` | On the operator's rows: the row they were answering, as sent. On the assistant's: the operator's row it answers, also for a brain job's later answer. On a system row: the operator's row it is about. For a group it is the lowest id of its rows that had arrived. Absent when there is no such row, or the server doesn't know it |
| `text` | The text or caption; a voice message's transcript or spoken words. Absent when there is none |
| `format` | `plain` or `markdown`, see [Text](#text). There exactly when `text` is: a file alone, or a voice message without its transcript, has none |
| `group` | On rows that belong together |
| `file` | The attachment, at most one |
| `transcript` | On the operator's voice messages: `{"state": "pending"}`, `{"state": "done"}`, or `{"state": "failed", "reason": …}` |
| `state` | On the operator's rows: `queued`, `taken` (a Front turn has it), `done`, `failed` (no turn will answer it) |
| `progress` | On the assistant's and system rows: the id of the progress this row ends. Absent when none was open for it |

**When to show a quote.** On the operator's rows always: they chose to reply. On the assistant's and system rows,
`reply_to` is there on nearly every answer, so the app shows it only when another message of the operator lies between
the two: a row from `operator` with an id between them that isn't of the answered row's own group. There is no field for
this, since the ids and groups already say it.

### Which copy is newer

A history page and the stream have no order between them: a page read before a change can arrive after the change's
event.

- **Of two copies of a row, the one with the higher `rev` is right,** whichever arrived last. With the same `rev` they
  are the same. Everything that changes in a row raises it: state, transcript, a file that is gone.
- A row the app made itself, before or from the answer to a send, counts as `rev` 0.
- A chat's read state has a `rev` of its own, by the same rule, and so has a topic's `topic` object.
- **A row at or below the highest `up_to` of a `removed` event, or `removed_up_to` of a snapshot, is gone,** also when a
  page still brings it. **The app deletes its copies of such rows** as soon as it learns of it, with the files that no
  other row names. Messages the server hasn't accepted yet have no id and stay.

### Ids

- Ids are unique per operator across all chats, rise in the order rows are stored, and are never reused. Gaps are
  normal.
- **A row with a higher id never has an earlier `at`**: the server gives a row the later of its clock and the newest
  row's time. Sorting by whole seconds and then by id therefore gives the order of ids.
- Rows sent together get consecutive ids in the order of their index, see [Groups](#groups).
- An assistant's message with several files is several rows, one id each, with consecutive ids and one group.
- One turn can answer with several messages. The operator's row becomes `done` after the last of them. **It can become
  `done` without any message,** when the assistant has nothing to say: the app must not wait for one.

### Text

- **From the assistant:** `format` is `markdown` for text and `plain` for a voice message's words. Markdown is
  CommonMark with GitHub's tables, strikethrough and bare links, and **a single line break is a line break**, as in chat
  text, not a space. There is no raw HTML: show it as text. Don't load remote images by themselves: an address in a text
  the assistant quotes would otherwise be called from the phone.
- **The longest `text` of a row is 16,000 code points.** A longer answer comes as several messages with consecutive
  ids, cut between paragraphs where possible; a code block that is cut is closed and opened again. Files come with the
  last one. A spoken answer longer than that comes as text. A longer transcript is cut there in the row; the assistant
  gets it whole, also after a restart, as the log keeps it beside the row.
- **From the operator:** the send says `plain` (the default) or `markdown`, the same Markdown. The server stores the
  text as it came and gives it to the Front unchanged. In its Markdown too, a single line break is a line break.
  Formatting is taken as Markdown, not as plain text with ranges.

### Files

| Field | Meaning |
|---|---|
| `id` | `f-` and 26 characters of `a-z0-9`. Never reused, safe as a file name |
| `kind` | `photo`, `document`, `audio`, `animation`, `voice`; `video` from the assistant or another channel only |
| `name` | The file's name without folders, at most 255 bytes |
| `mime` | From the app: the declared type, returned unchanged. From the assistant or another channel: the type the server has for it. A voice message's is always `audio/ogg` |
| `detected_mime` | What the server found, without parameters, when it is another type than `mime`. Parameters and case don't count (`audio/ogg; codecs=opus` is `audio/ogg`), and `application/ogg` is the same as `audio/ogg`. Absent when the server can't tell the type, and always on a voice message. It is a hint: the app goes by `kind` and `mime` |
| `size` | Bytes, always present and equal to what a download serves |
| `width`, `height` | Pixels of the picture **as displayed**, after its orientation tag is applied. Both or neither. From the app: as declared, else what the server could read, see [Uploading](#uploading). A picture the assistant made or found and sends as a `photo` always has them; one the operator sent keeps what it had, also without sizes |
| `duration` | Whole seconds; `0` is valid. Always on `voice`, optional on the rest |
| `waveform` | On `voice` only: 100 levels of 5 bits, least significant bit first, 63 bytes, as standard base64 (84 characters). Always on the assistant's; absent on the operator's when the app gave none |
| `thumbnail` | `{"id", "width", "height", "size"}` on a picture that doesn't come from the app, when there is one: an upright JPEG, at most 320 px on its long side, its sizes as displayed too. Its id is a file id by the same rule, downloaded like any file |
| `gone` | `true` when the bytes are deleted while the row stays. Absent otherwise |

**Without sizes or a waveform** the app shows a neutral shape until the picture is there, and a flat line for a voice
message without a waveform.

**An assistant's `photo`** is a JPEG, PNG or GIF with a long side of at most 4096 px and at most 5 MiB (5242880
bytes), so the app can fetch it by itself. A larger picture, or one whose size the server can't read, comes whole and
unchanged as a `document`, with `width`, `height` and `thumbnail` where they are known. **The exception** is a file
the operator sent, from the app or on another channel: it has the kind and fields it came with, also when the assistant
sends it again, so such a `photo` can be larger, a WebP, or have no sizes.

**A `photo` whose bytes the server can't get when its row is stored** (the file store is missing, the bytes are
deleted, or they can't be read just then) is a `document` without sizes, and stays one, also once the bytes can be
read again. The answer isn't held up for it.

**The same file can be in several rows:** the assistant may send a chart again, or a file the operator sent. The id, the
bytes and the other fields are the same, so one local copy serves all of them; delete it with the last row that names
it.

**When a file goes,** every row that names it comes again with `gone`. All its other fields stay, name, sizes, duration,
waveform and `thumbnail` included, so the bubble keeps its shape. The file and its thumbnail then both answer 410.

## Snapshot

`GET /api/v1/app/{operator}/snapshot?messages=50` (`messages`: 1 to 200, default 50)

```json
{
  "cursor": "8123-9k2mf0qx",
  "removed_up_to": 900,
  "chats": [{
    "id": 1, "kind": "quick",
    "rev": 311, "read_up_to": 1038, "taken_up_to": 1042, "unread": 1,
    "messages": [{"id": 1043, "rev": 1, "kind": "message", "chat": 1, "at": "2030-01-02T10:00:07.450Z", "from": "assistant",
                  "reply_to": 1042, "text": "Lovely. The roses are early.", "format": "markdown"}],
    "has_more": true
  }]
}
```

- It is one consistent read: open the stream at `cursor` and nothing is missed or missing.
- `messages` are the newest, oldest first. `has_more` says whether history has older ones.
- `removed_up_to`: the server no longer has rows with this id or a lower one, in any chat, as `up_to` in a `removed`
  event. `0` before anything was removed.
- `rev` belongs to the chat's three read-state fields, see [Which copy is newer](#which-copy-is-newer).
- `read_up_to` and `taken_up_to` are always there, `0` before anything was read or taken.
- `unread` counts the assistant's messages after `read_up_to`: a group counts once, also when only its last rows are
  after it. The operator's rows, system rows, rows with `via` and inner traffic don't count. Take the number from the
  server instead of counting.
- `taken_up_to` is the highest id of an operator's row for which that row and all the operator's rows before it in
  this chat are `taken`, `done` or `failed`: each has been in a Front turn, or never will be. Rows with `via` count like
  the others, so it can be the id of one. It never moves back. It is the second check mark. A photo that comes late to
  its group can have a lower id although no turn has had it: where the two differ, the row's own `state` counts.
- Both markers stay as they are when retention removes the rows they name, so they can be below `removed_up_to`.
- The snapshot and history work while the assistant itself can't start.
- It has only the Quick Chat, unless it is asked for [topics](#topics).

## History

`GET /api/v1/app/{operator}/chats/{chat}/messages?before=1043&limit=50` (`limit`: 1 to 200, default 50)

```json
{"messages": [], "has_more": false}
```

The newest `limit` rows with an id below `before`, oldest first. Without `before` it starts at the newest.
`has_more: false` means the server has nothing older: that is the beginning, or the end of what retention kept.

`messages` and `limit` outside 1 to 200, a `before` below 1, and a value or `{chat}` that isn't a whole number are a
422 `validation_failed`; nothing is cut to the limit. A `{chat}` the operator doesn't have is a 404 `not_found`.

With `inner=true` the page has the [inner rows](#inner-traffic) too, and `limit` and `has_more` are about all of them.

With [topics](#topics), a page can be out of date by the time it arrives. An app throws it away when something was
[deleted](#events-of-topics) or it [took a new snapshot](#after-an-expired-cursor) since it asked for it.

## Events

`GET /api/v1/app/{operator}/events?cursor=8123-9k2mf0qx`

With `inner=true` it also has the [inner rows](#inner-traffic), and with `topics=true` the [topics](#topics), from the same
cursors.

Server-sent events, one ordered stream per operator for all chats. The cursor comes from the query, else from
`Last-Event-ID`; an empty one counts as none. Before any stream begins, and after the checks every route makes (401,
403, 404), the server looks at these, in this order:

1. No cursor: 422 `validation_failed`. The app does the same as for `cursor_unknown`.
2. A cursor that can't be resumed: 410 `cursor_expired` or `cursor_unknown`. A malformed one, or one over 64 characters,
   is `cursor_unknown`.

Too many streams refuses nothing: the newest stream ends an older one, see **Several streams**.

```
event: message
id: 8124-c71hzz0b
data: {"cursor":"8124-c71hzz0b","type":"message","at":"2030-01-02T10:00:07.450Z","data":{"id":1043,"rev":1,"kind":"message", …}}
```

Every event but `end` has this envelope. Its `at` is the server's clock when the event was stored, of `ready` when it
is sent: order rows by their own `at` and id, not by it. **Store `cursor` after you have stored what the event says.** An event that
isn't history (`ready`, `progress`) has no `id` line, and its `cursor` is that of the last stored event before it, so
storing it is harmless. It can be higher than that of the last event the app received.

| Event | `data` | Stored |
|---|---|---|
| `message` | A row, new or changed: insert it, or replace the copy with the same `id` and a lower `rev` | yes |
| `read` | `{"chat", "rev", "read_up_to", "taken_up_to", "unread"}` | yes |
| `chat` | A topic, new, changed or deleted, see [Events of topics](#events-of-topics). Only with `topics=true` | yes |
| `gone` | `{"id": 1042}`: this row was deleted with its topic. Only with `topics=true`, see [Events of topics](#events-of-topics) | in place of a `message` event |
| `removed` | `{"up_to": 900}`: the server no longer has rows with this id or a lower one, in any chat. The app deletes its copies. A large clean-up sends several, each with a higher `up_to` | yes |
| `ready` | `{"progress": […]}`: every event stored before it has been sent. The list has the progress still open, often none: drop any other bubble | no |
| `progress` | [Progress](#progress) | no |
| `end` | `{"reason": …}` alone, without the envelope; the server then closes the stream | no |

- **Order and repeats:** stored events come in order, each once per position. An event says what the row or marker is
  when it is *sent*, so after a long absence an event can already show a later change, and the later event shows it
  again.
- **`ready` comes once per connection:** after the stored events and before any `progress`.
- **Stored events go before `progress`:** when a `progress` event is sent, every event stored before it has been sent.
  So the row a progress is about is always there first.
  The same holds for `ready`: every event stored before it is sent has been sent.
- **How long:** stored events are kept 30 days, at most 100,000 per operator (those of inner rows not counted);
  the newest always stays. It can be an inner row's, which a stream without `inner=true` doesn't see: what that means
  for a phone that shows the chat only is under [Known limits](#known-limits). After `cursor_expired`, delete the local rows up to `removed_up_to`, take in what the snapshot has, and treat older local
  rows as possibly outdated until history has brought them again.
- **Alive:** a comment line comes every 15 seconds, whatever else is sent. After 45 seconds without a byte, reconnect.
- **Several streams** can be open, one per device, 16 for an operator. The 17th is served, and the server ends an
  older one with `end` `replaced`; its place is free at once. It ends the oldest stream of the same credential (token
  or browser session), and only when that credential has none open, the operator's oldest. So the streams of phones that
  vanished from the network never keep the app out, and they end another device's stream only when a credential without
  an open stream needs a place. Devices that share a token count as one. The app still closes its old stream before it
  opens a new one, and ignores what a stream it has closed still says.

**The server ends a stream** with `end`. When the credential ends while the stream is open, it notices within 15
seconds. The reasons:

| Reason | Meaning | The app |
|---|---|---|
| `unauthenticated` | Token revoked, expired, or its account deleted | Calls `GET /app`; wipes if that answers 401 `unauthenticated` |
| `forbidden` | No longer the `app` area or this operator | Calls `GET /app` |
| `error` | The check itself failed, or the server can't go on reading: the events after the stream's position can have been removed while it was open | Reconnects with its cursor. If those events are gone, that gets 410 `cursor_expired`, and it takes a new snapshot |
| `closing` | The server is stopping | Reconnects with its cursor, after a short random wait |
| `replaced` | All 16 places were taken and a newer stream took this one's | **Doesn't reconnect by itself.** It shows that it is no longer live and offers to connect again. It opens a stream with its cursor when the person asks, or when it next comes to the foreground. So streams never end each other in a loop |

A client that reads nothing may not get the `end`: the server gives a `closing` or `replaced` stream one second more to
take what is written, and then drops the connection.

### Progress

```json
{"chat": 1, "id": "p-01j00000000000000000000003", "message": 1042, "holds": true, "state": "thinking",
 "since": "2030-01-02T10:00:03.300Z"}
```

Each event is the whole state. **At most one is open per chat,** and those of different chats are open side by side:
keep them by `chat`. `topic` is there when the topic it is of is known: with `chat` 7 it is 7, and with `chat` 1 it is
the topic of the talk that a job was asked in, once that has one. Show it in both places then. A topic's own progress
(a `chat` other than 1) comes only with `topics=true`. `since` is when this progress began: it stays the same
through all its states. `message` is left out when the server doesn't know the row. An `ended` event has the fields as
they last were, with `holds` `false` and `outcome`.

| `state` | What the server knows |
|---|---|
| `waiting` | The message waits: for the rest of its group, for a turn that runs now (about a message on another channel, or a job's news), or for a setup change to finish |
| `transcribing` | A voice message is being turned into text |
| `thinking` | A Front turn has it |
| `handed_over` | The brain has the task, and its turn hasn't begun |
| `working` | A brain turn runs |
| `note_received` | The brain has answered, and a Front turn puts it into words |
| `ended` | It ended without a message; `outcome` says why |

- The word that a job [waits for a turn](brain.md#sessions) is a `message` row that names no progress: the job's
  progress goes on as `handed_over`. A start of wisp doesn't add such a row when the run before didn't store it.
- **It is sent again every 8 seconds** while open, unchanged or not. After 20 seconds without one the app may drop the
  bubble and stop holding.
- A state can go back: a turn that was cut makes `thinking` `waiting` again.
- **It always ends in one of two ways:** a `message` event whose row has `progress` equal to its id, or `ended` with
  an `outcome`: `no_message` (the assistant chose to say nothing, or only handed over a task), `failed`, `replaced` (a
  message of the operator, or another job, took its place) or `delayed` (the assistant can't take messages now; this one stays
  `queued` and gets a progress with a new id when it is its turn again).
  When an answer is several rows, the first ends it. The rest follow without a progress, a voice message after up to a
  minute.
- A stream that fell so far behind that the server no longer knows how an id ended says `ended` with `replaced`.
- **An ended id never opens again.** After a `message` row that names it, or its `ended`, ignore any later event or
  `ready` entry with that id: a repeat sent just before the end can arrive just after it.
- **After a broken connection** `ready` decides: a progress that isn't in its list is over. The server doesn't send an
  end for one that ended meanwhile, or that a restart of the server cut. What goes on after a restart has a new id.
- **There are two sorts:** the progress of an operator's message sent in this chat, up to the first row of its answer,
  or to the end of its Front turn when that says nothing; and the progress of a brain job asked in this chat.

**Holding.** While `holds` is `true` the app may keep back the operator's next message, so that the answer comes before
it. It never has to, see [Several messages](#several-messages).

- `holds` can change within one progress: go by the newest event.
- It is `true` only for the progress of an operator's message, and `false` there too in the state `waiting`: what the
  message waits for then isn't its own answer, and can be a message on another channel.
- **It is `true` for at most 5 minutes in one progress.** Then the next event says `false`, and the progress goes on. An
  answer normally takes seconds. When the model's service hangs, the turn takes about 10 minutes at most, and then
  answers with a line that says so.
- **Rows of a group that has begun are never held,** whatever `holds` says and whichever message it is for. A group has
  begun from the first send of index 0, answered or not.
- For a brain job it is always `false`: jobs take minutes.

**A brain job's progress** begins when the job waits for a brain turn, but never while a message of the operator in the
same chat is `queued` or `taken`. So a message that starts a job gives, in this order:

1. the Front's short row, whose `progress` ends the message's own. When the Front says nothing: `ended` with
   `no_message`, which can come before or after step 2;
2. the message's row as `done`;
3. the job's progress, with a new id, `holds` `false` and normally `handed_over`; `working` if the brain has already
   begun. A job that has answered by then gets none, and its row has no `progress`.

It ends at the first of these:
- an answer of the job is stored: that row names it. If the job works on, a new progress begins;
- its brain turn ends and has nothing for the operator, also when the job then waits for a timer, a worker or an event:
  `no_message`;
- the Front turn for its answer says nothing, or nothing that makes a message (an empty answer, a spoken one that is
  only audio tags): `no_message`. An answer in several parts ends it with the first that makes a message, and only
  after the last as `no_message`;
- its brain turn fails and isn't tried again at once: `failed`;
- the operator sends a message in the same chat: `replaced`. It comes back with a new id when no message of theirs there
  waits or is being answered, if the job still waits for a turn, runs, or has an answer on the way;
- another job changes: `replaced`. When that job's progress ends, a job still going on is shown again with a new id;
- what woke it gets no turn: `no_message` when its session had ended, else `failed`;
- the Front tells its answer only outside the app, or as a call: `no_message`;
- the operator moves the job to another channel or another chat of the app: `replaced`;
- the assistant or the app's source is removed: `failed`. A message's progress ends `delayed` then;
- nothing ends it otherwise: `failed`, 30 minutes after an answer that no Front turn put into words, or after 2 hours
  in which the server heard nothing of the job (twice the brain's `turn_timeout` when that is longer, as a turn can be
  silent while a tool runs).

With several jobs in one chat, the one that changed last is shown.

**Also:**
- `message` is the operator's row that caused it; for a group, the lowest id of its rows that have arrived.
- `text` is reserved for the answer so far. Milestone 1 never sends it, see
  [Text as it is produced](#text-as-it-is-produced).
- It isn't history: after a reconnect only `ready` and new events tell of it.

#### Several messages

The app may send without holding: a second device doesn't know what the first one holds, and messages written offline
leave right after each other. The server takes the rows of a chat in order of id, one turn each, a group being one. **The
order is strict only within a chat:** what waits in one (a group for its rest, a voice message for its words) doesn't
hold up another. There is still one turn at a time for all chats: of the messages that are ready the one with the
lowest id goes first, and the others are `waiting`.

**Ids follow the order in which the sends arrive,** and requests that overlap can arrive in any order. So a device sends
its messages one after another, in the order they were written: the next one when the send before it was answered, or
has failed. That is the server's answer to the send, not the assistant's. After it for a group's index 0 the group's ids
are reserved, so the next message needn't wait for its other rows.

**What holds up every message keeps the order:** without a connection, or after a 405, a 404 without a `code`, a 429, a
507, a 503 `unavailable` or a 503 `not_set_up`, the app waits once for all of them and then begins again with the
oldest. **What holds up only one lets later ones pass:** its file is still uploading, it waits for `files_missing`, the
feature it needs is no longer listed, or it alone got no usable answer three times in a row while the server answers
`GET /app`. The passed message gets a higher id, so it is shown and answered after them.

- **The progress shown is that of the chat's oldest row that isn't answered yet.** A row that arrives meanwhile
  opens none and changes nothing in the open one: it is just `queued`. One message of the operator never replaces
  another's progress.
- When the open progress has ended, the next row gets one of its own, with a new id, once it is its turn. In between
  there can be a moment without any.
- While the assistant can't take messages there is no progress. Rows are `queued` for up to 24 hours, then `failed`.
- So a `queued` row without a progress is normal: show it as sent, and no bubble.

| Event | When |
|---|---|
| `message` 1050, `queued` | The first device's message is stored |
| `progress` p1, `message` 1050, `thinking` | Its turn begins |
| `message` 1051, `queued` | The second device sends. p1 goes on for 1050 |
| `message` 1052 with `progress` p1 | The answer to 1050 ends p1 |
| `message` 1050, `done` | |
| `progress` p2, `message` 1051, `waiting` or `thinking` | Now it is 1051's turn |

Events that only change a row's `state` or a marker come in between.

## Sending

`POST /api/v1/app/{operator}/messages`

```json
{
  "client_id": "-4611686018427387904",
  "chat": 1,
  "written_at": "2030-01-02T10:00:02.500Z",
  "text": "Two photos from the garden",
  "format": "plain",
  "file": "f-01j00000000000000000000002",
  "group": {"key": "9b1f4c7e2a6d80535c0e7d1fa4b82c96", "index": 0, "size": 2},
  "reply_to": 1040
}
```

| Field | Rule |
|---|---|
| `client_id` | Required. A signed 64-bit integer as a decimal string, without `+` or leading zeros. Choose it at random: it is unique per operator, over all devices |
| `chat` | Default 1, the Quick Chat; or a [topic's](#topics) id. One that doesn't exist or was deleted answers 404 `not_found`. Nothing is stored then, so the same client id can be sent to the Quick Chat |
| `written_at` | Required. When the operator pressed send, by the server's clock, see [When it was written](#when-it-was-written) |
| `text` | At most 8000 code points. Required without `file`; not allowed with a voice file. An empty one, or one of only white space, counts as left out: no caption beside a file, a 422 without one |
| `format` | `plain` (default) or `markdown`. Without `text` it counts for nothing |
| `file` | A file this operator uploaded and no row has yet. One the assistant sent is a 409, and so is a thumbnail: to send it back, upload the app's copy |
| `group` | `key`: 16 to 64 of `A-Za-z0-9-`, random with at least 64 bits, **never used for another group**; `size`: 2 to 10; `index`: from 0. Needs a `file` that isn't a voice message. All rows of a group name the same `chat` |
| `reply_to` | A row id. Stored as given; if the server still has the row, the Front is told what is being answered: the row's text, or for a file without one the line that names the file. A reply to anything but a job's open question [answers no question](#answers-stay-in-the-app) |

### When it was written

Only words written after a worker's permission question was shown can allow the request, and the app may send hours
after the operator wrote them. So `written_at` says when they pressed send:

- The app takes it at the press, keeps it with the pending message and repeats it unchanged.
- It corrects the phone's clock: at each `GET /app` it keeps the difference between `server.time` and its own clock
  as the answer arrives, and applies it to its clock at the press. It measures again when it can after the phone's
  clock was set. The answer's time on the way errs early, which is the safe side.
- The server gives the Front the **earlier** of `written_at` and its own real clock at receipt, never the row's `at`.
  So a time in the future counts as the moment of receipt. A time far in the past is accepted as it is: the message is
  stored and answered, but it answers no question shown after that time. Neither is refused; a missing or unreadable
  value is a 422.
- **Whole seconds are enough,** if they are cut and never rounded up. Apply the clock correction first, then cut.
  Several messages can have the same value: a message is known by its client id and ordered by its row id, never by this
  time. A cut time only errs on the safe side: an answer written in the same second in which a permission question was
  shown doesn't allow the request.
- A repeat of the send keeps the first value, as it keeps everything else.
- **Sending again by hand:** when the operator sends a failed message again unchanged, it carries the time of the first
  press. That is the safe side: it can't allow what was asked after it was written. If the operator changed the text, it
  is the time of the new press.

**A new client id** is only for a message that is known to have failed: the send got an answer the app doesn't repeat,
or the row is `failed`. A message kept because its feature is gone hasn't failed, see
[Versions](#versions). A 405, or a 404 without a `code`, isn't a failure either: the message is kept. While the outcome
is unknown, repeat with the same one, or the message could be answered twice. A `failed` row has used its file, and
after a 409 for its file the file belongs to another row, so sending it again needs a new upload.

**201** for a new message, once it is stored:

```json
{"id": 1042, "chat": 1, "at": "2030-01-02T10:00:03.120Z", "client_id": "-4611686018427387904",
 "file": {"id": "f-01j00000000000000000000002", "kind": "photo", "name": "garden.jpg", "mime": "image/jpeg",
          "size": 482113, "width": 1280, "height": 960}}
```

**200 with the same body** for a repeat of a client id, for good: after a restart, days later, whatever else the
repeat says. The server doesn't look at the repeat's other fields, so a second upload named in it is simply never
sent, and what would refuse a new send (an unknown field, no `written_at`) doesn't refuse a repeat. It only has to be a
JSON object with that `client_id`. The `message` event of the row carries the client id, for when the answer is lost.

A new message is refused for the first of these that applies: a body that isn't an object or has no valid `client_id`
(422), another field or a wrong one (422), the chat (404), no source for the app (503 `not_set_up`), for a message with
a `file` the missing store (503 `files_missing`) and then the file (404 `file_unknown`, 410 `file_gone`, 409, or 422 for
a voice file), then its group (422 for another `size` or `chat`, 409 for a used `index`), and storing it (503 `unavailable`, or 507
when the disk is full). So a wrong field or chat comes before `not_set_up`, and says nothing about the server's setup.
An empty `file` counts as left out.

When retention has removed the message, or it was deleted with its topic, a repeat still gets 200 with exactly these fields: `id`, `chat`, `at`,
`client_id`, and for a message with a file `file` with `id`, `kind`, `size` and `"gone": true`. The file's `name`,
`mime`, `detected_mime`, `width`, `height`, `duration` and `waveform` are left out. This `gone` is about the removed
message: it is there also when another row still shows the file. So the app doesn't take it as a reason to delete its
copy of the file: only a row's `file.gone` or a 410 says that a file is gone.

**410 `file_gone`** means the uploaded file waited too long, or the server's clock was set back, and was deleted, or
that what the server stored of it is damaged (not its size, or its description on the server is broken), and **404
`file_unknown`** that the server doesn't know it: upload it again and send with the same client id. Nothing was stored,
so the client id is still free. A file the server only can't read now is a 503 `unavailable`: repeat.

**503 `files_missing`** answers a new send with a `file` while the server's file store is missing. It stores nothing, see
[Needs a repair](#needs-a-repair).

### Groups

Several photos are one upload and one send per photo, with a common `group.key` and the caption on index 0. The
requests may overlap and arrive in any order.

**What the app does:**

1. **Upload all files of a group before its first send.** The waits below cover the sends only. Files that wait for
   the others count as unsent, against the [unsent limits](#limits) and nothing else.
2. Settle the group then. A photo the operator removed, or whose upload was refused, is simply left out: `size` and
   `index` count what is really sent. If one file is left, send it without `group`.
3. **Send index 0 first and wait for its answer.** It has the caption, and whatever would refuse the whole group refuses
   it before anything is stored: then the app can settle the group anew. Repeat it until there is an answer, then send
   the rest together or one after the other. The next message needn't wait for the rest of the group, only for the
   answer to index 0.
4. **From then on the group is fixed.** The app doesn't remove or change its rows any more. It never holds them, from the
   first send of index 0 on.

**What the server does:**

- The first row to arrive, whichever index it has, reserves ids and a time for the whole group: a row's id is the first
  id plus its index, and all have the same `at`. A row can therefore appear with a lower id than the newest one.
- The assistant gets the group as **one turn**. When it is complete, nothing more is waited for: the turn begins as
  soon as it is the group's turn. Else the server waits for the missing rows until 30 seconds have passed without a new
  one, 2 minutes in all. Then the assistant gets what is there when the turn begins.
- The turn's text is the captions, then one line per file in the order of the index. A `[` or `]` in a file's name is
  given to the assistant as `(` or `)`, so that a name can't pass for a line.
- A turn cut by a stop before it began counts as not begun: rows that came meanwhile are part of the message.
- When several of its rows have a `reply_to`, the assistant is told of the one of the first row by index that has one.
- A row that comes after the turn began is a message of its own to the assistant: it gets a turn of its own, and the
  answer's `reply_to` is its id. It keeps its reserved id and the group's time. Only if it comes more than 10 minutes
  after the first row, or after rows of its group were deleted or removed, does it get a new id and time. It keeps
  its group key either way.
- Every row of a group must give the same `size` and the same `chat` (422), and an index is used once (409). The server remembers keys for
  good, so a key used again weeks later would lose its photos to that 409.

**When a send is refused in the middle,** the other rows go on, and the group stays open for the refused one:

| The answer | The app |
|---|---|
| 410 `file_gone` or 404 `file_unknown` | Uploads that file again and sends the row with the same client id and index. In time it is part of the turn, else a message of its own |
| 503 `unavailable`, 507, 429, or no answer | Repeats. The same holds |
| 503 `not_set_up` or `files_missing` | Follows [Needs a repair](#needs-a-repair). Rows that go late are messages of their own |
| 409, 413 or 422 | The row has failed, and its index stays empty. The assistant waits its 30 seconds and answers what it has |

There is no request to close a group early: a gap can only come from a fault after step 3, and costs 30 seconds once.
A group can stay smaller than its `size`, so the app must not wait for the rest.

## Uploading

`POST /api/v1/app/{operator}/files`: the body is the file itself, not a form. Headers:

| Header | Value |
|---|---|
| `Content-Type` | The declared type, returned unchanged as `mime`: at most 127 printable ASCII characters. Missing or longer: `application/octet-stream`. For a `voice` file it is ignored, `mime` is `audio/ogg` |
| `Content-Length` | Required |
| `X-Wisp-File` | base64url without padding of a JSON object, the header's value at most 4 KiB: `kind`, and what the app knows of the fields [below](#what-the-app-says-about-a-file) |

```json
{"kind": "voice", "name": "voice.ogg", "duration": 7, "waveform": "AAAA…"}
```

**201** answers with the file as [above](#files). An upload isn't idempotent: after a lost answer, upload again. The
unused copy is deleted after 7 days.

**Take the file's `name` from this answer,** not from what was sent: the server may have changed it.

When `unsent_files` or `unsent_bytes` is reached, the oldest unsent files make room at once, as long as they are more
than an hour old. Only when that isn't enough is the upload refused with 429.

### What the app says about a file

**Only `kind` is required. No other field makes an upload or a send fail:** a value that can't be right is left out, as
if the app hadn't sent it.

| Field | `photo`, `animation` | `document`, `audio` | `voice` | A value that can be right |
|---|---|---|---|---|
| `kind` | required | required | required | One of these five. Else 422 `validation_failed` |
| `name` | optional | optional | optional | Text. Folders and control characters are taken out, and it is cut to 255 bytes, keeping its extension. Without one the server makes one up |
| `width`, `height` | optional | optional | left out | Whole numbers from 1 to 65535, both of them, as displayed. Without them the server reads a `photo`'s or an `animation`'s from the file, if it can. It can't for a WebP, or a PNG that a tag turns or mirrors: unless the app sends them, such a file has no sizes |
| `duration` | optional | optional | optional | Whole seconds from 0 to 86400. Without it the server measures a `voice` file, rounded up |
| `waveform` | left out | left out | optional | 84 characters of standard base64, 63 bytes. Without it the row has none |

- "Optional" means stored and returned as given. The server doesn't compare the values with the file.
- A whole number may be written `7` or `7.0`; `7.4`, `"7"` and `null` are left out.
- **Unknown keys are ignored** here, unlike in request bodies, so a newer app can say more to an older server.
- A header whose value is missing, longer than 4 KiB, or not base64url of a JSON object is a 422 `validation_failed`.

### What the bytes must be

| `kind` | The bytes must be | Else |
|---|---|---|
| `photo` | JPEG, PNG, GIF or WebP | 422 `bad_file` |
| `animation` | GIF | 422 `bad_file` |
| `voice` | Ogg Opus with one or two channels, at most 10 minutes as measured, whatever `duration` says | 422 `bad_file` or `voice_too_long` |
| `audio`, `document` | Anything. A HEIC picture or a video is a `document` | |

An empty file is a 422 `bad_file`, for every kind.

A request is refused for the first of these that applies: no `Content-Length` (411), over 20 MiB (413), the header
(422), no source for the app (503 `not_set_up`), a missing store (503 `files_missing`), the disk (507), the unsent
limits (429).

### An upload without an answer

The server refuses what it can before it reads the body: 401, 403, 404, 411, 413, 429, 503, 507 and a wrong header. It
then answers and closes the connection. `bad_file` and `voice_too_long` are answered only after the whole body was read.
**An app that is still writing often sees only a broken connection.** Through a
reverse proxy it may see the answer, a 502, or nothing. So:

- **Ask first.** `POST /api/v1/app/{operator}/files/check` with `{"size": 5242880}` and the same `X-Wisp-File` header as
  the upload answers **204** when an upload of that size with that header would be let in now, else the status and code
  the upload would get, the header's 422 included. It deletes nothing, and answers 204 when an upload could
  [make the room](#uploading). Do this before an upload of more than
  1 MiB, and before **every** repeat of an upload that ended without an answer, small ones too.
- 204 is no promise: another upload can take the room meanwhile. It says nothing about the bytes either.
- When the check says 204 and the upload still breaks off, repeat with backoff. After 5 uploads in a row that broke off
  after a 204, the app tells the operator and tries at most once an hour.

**Time:** an upload may take 10 minutes in all (20 MiB at 35 KB/s), and is ended after 60 seconds without a byte. The
answer is 408 `upload_timeout`. A body that stops short of its `Content-Length` for another reason gets the same 408,
which again may only show as a broken connection. If the whole 10 minutes weren't
enough, wait for a better connection: every try begins at the first byte.

**An upload that broke off leaves nothing behind** and counts for nothing, from the moment the server notices. When
the phone just vanished, that is 60 seconds later; until then its `Content-Length` counts against `unsent_bytes`, and
it is one of `unsent_files`. An upload that was complete and only lost its answer counts until it is deleted as
unsent.

## Downloading

`GET /api/v1/app/{operator}/files/{file}`, for every kind, voice messages and thumbnails included. `HEAD` works too.

- **200** with `Content-Length` equal to `size`, or **206** for one `Range` (`Content-Length` is then the range's).
  `ETag` is the file's id, for `If-Range`. Several ranges in one request are answered with the whole file.
- A download has 10 minutes; continue a cut one with a `Range`.
- `Content-Type` is always `application/octet-stream`: take the type from the row. The answer has
  `Content-Disposition: attachment`, `nosniff` and `Cache-Control: no-store, no-transform`, so that no HTTP cache
  keeps a copy after sign-out.
- **Everything else is as in [Errors](#errors).** On a download, 410 `file_gone` is the only answer that says a file is
  gone for good; it is only given for a file, or a thumbnail of one, that existed and that the server deleted or can no longer
  have. 403, 404 `not_found` and 416 mean what the table says, and 404 `file_unknown` isn't a reason to mark the file
  gone: repeat with backoff.
- **A 503 `unavailable` can be for good:** a download of a file that is damaged on the server (not its stored size) answers it
  every time. Cap the retries of a download: after a few, stop, don't mark the file gone, and try again only when the operator
  asks.

## Voice messages

**From the operator.** Upload with kind `voice`, then send, without `text` and `group` (422). The send is taken also when
the server can't transcribe: the row says so. It is answered at once; the row has
`transcript.state` `pending` and no `text`. The transcript comes as a `message` event for the same id:

```json
{"id": 1044, "rev": 2, "kind": "message", "chat": 1, "at": "2030-01-02T10:01:00.000Z", "from": "operator", "client_id": "71",
 "text": "Remind me to water the roses tonight.", "format": "plain", "transcript": {"state": "done"}, "state": "queued",
 "file": {"id": "f-01j00000000000000000000004", "kind": "voice", "name": "voice.ogg", "mime": "audio/ogg",
          "size": 26250, "duration": 7, "waveform": "AAAA…"}}
```

When there is no transcript the message and its audio stay. The Front gets nothing, since it could only guess, and a
`system` row says so in the words Telegram uses today:

| `reason` | When | The line |
|---|---|---|
| `unavailable` | Speech to text is off, its providers failed or gave no answer within 2 minutes, the audio file couldn't be read for about 10 minutes, or there was no transcript after 24 hours | "I can't listen to voice notes right now. Send me a text instead.", or the setup's own line for it (`system_lines.stt_down`, when the setup has one) |
| `unreadable` | The audio couldn't be decoded, or its file is damaged or gone | "I couldn't open that voice note. Could you send it again, or type it?" |
| `empty` | No words in it | "I couldn't make out any words in that voice note." |

The row's `state` is then `failed`. The system row has `reply_to` with the voice message's id, and `progress` if one was
open for it. Both come when it is the message's turn; the transcript's own state can come earlier. If the transcript had
failed before the message's turn, no progress is opened for it, and the system row has only `reply_to`.

A damaged or missing file ends the transcript at once. A file the server only can't read for the moment (the file store
is missing, or the disk gives an error) is tried again for about 10 minutes in all, counted from the first try; a
restart starts the count again. While the whole store is missing, the voice messages that wait behind count from when
it was found missing, so their waits don't add up.

**Every system row** but [a call's](#messages-from-other-channels) names the row it is about like this. It can come
long after it: up to 24 hours for "That did not reach the assistant."

**Order.** The transcript is made as soon as the message arrives, but the message keeps its place: what was sent after it
is answered after it, and waits while there is no transcript.

**From the assistant.** A row with a `voice` file (Ogg Opus, mono) and the spoken words as `text`. See
[Text or voice](#text-or-voice). It can take a while to make: it is stored when the audio is there, and what the
assistant says after it comes after it.

## Read state

`POST /api/v1/app/{operator}/chats/{chat}/read` with `{"up_to": 1043}` answers

```json
{"chat": 1, "rev": 312, "read_up_to": 1043, "taken_up_to": 1042, "unread": 0}
```

`up_to` is a whole number from 0 to 2147483647, else 422. The marker only moves forward: a lower `up_to`, `0` included,
changes nothing and gets the same 200. One past the chat's newest row counts as the newest row the server still has; in
a chat without rows nothing changes.
The answer can arrive after a later `read` event: the higher `rev` is right.
A change goes to every device as a `read` event, and so does a new `unread` or `taken_up_to`.
With topics, reading in one chat can change another's `unread`: see [Read in either place](#read-in-either-place).

## Messages from other channels

With the feature `other_channels` the Quick Chat also has what the operator and the assistant say to each other on
Telegram and in the web chat: live, in the snapshot and in history. **It only shows it.** What is said in the app, and
its answers, don't appear there. Such a row has `via`:

```json
{"id": 1060, "rev": 1, "kind": "message", "chat": 1, "at": "2030-01-02T11:00:00.000Z", "from": "operator", "via": "telegram",
 "text": "Is the backup done?", "format": "plain", "state": "done"}
```

| Said there | In the app |
|---|---|
| The operator's text and files | Rows. Several files of one web chat message are a group, its text on the first. Telegram hands over an album file by file, so its photos are rows of their own |
| The operator's voice note | A `voice` row with its audio and transcript. One without words is a `failed` row, with the audio only if it could be opened |
| A message that no assistant took ("I can't answer right now…") | A `failed` row, and that line as a `system` row |
| The assistant's answers, in writing or as a voice note, and its files | Rows, cut and grouped as always. A voice note comes as its words first, and gets its `file` a little later (a higher `rev`) |
| Later answers of jobs asked there, their questions, reminders and other news the assistant sends there by itself | The same. They are part of that talk: without them the operator's "yes, do that" would answer nothing |
| A call | One `system` row when it ends, without `reply_to`: "Call on Telegram, 4 min", or "Call on Telegram, not answered". Not its words. What was then sent to the Telegram chat in writing, because nobody answered or the voice failed, is a row |
| What the assistant decided not to pass on, or only handed to the brain | Nothing: the operator didn't get it there either |
| wisp's own lines there, but for those about a voice note without words and a message that no assistant took | Nothing |
| A message on Telegram that wisp never took in: too old when it was read, let go because too many waited, or lost in a stop (the line asking to send it again is one of wisp's own) | Nothing. Sent again, it is a message like any other |
| The API channel for programs, and the playground | Nothing |

How these rows differ from the app's own:

- **Order:** a row gets its id when it is stored, like every row. For the operator's message that is when the assistant
  begins with it, so one sent while the assistant is busy shows up a little later. `at` is when it was said, or the
  newest row's time if that is later: ids and times still rise together.
- **`state`** is `done` from the start, and there is no `client_id`: the app has nothing to wait for or send again. It
  is `failed` only for a voice note without words and for a message that no assistant took. The line the channel got
  follows as a `system` row, with `via` and a `reply_to` to that message. When several messages in a row got one line
  between them, only the first has it. A voice note without words has the transcript `failed`. If a later try gets the message
  through, the same row changes (a higher `rev`); the `system` row stays. Offer "send again" only on rows with a
  `client_id`.
- **`taken_up_to`** passes over them, but never over a row of the app that is still `queued`.
- **`unread`** doesn't count them, whether or not they were read there: they were delivered there, with that channel's
  notification, and the server doesn't know what was read. The marker `read_up_to` takes their ids like any other.
- **Progress:** none is shown for them, and they never open, replace or end one. A message of the app can have to wait
  for their turn; it is then `waiting`, and `holds` is `false`.
- **`reply_to`** is there on the answer to a message, and absent on a job's later answer.
- **Files** have the same limits, routes and retention. One that Telegram had but wisp didn't keep (over 20 MiB, or the
  download failed) is a line in the text, such as `[video: 25 MB, too large to keep]`. A voice note whose audio couldn't
  be kept, or was never opened, is a row without `file`: it has the words, if there are any.
- **Editing or deleting** a message on Telegram doesn't change its row.

**Answering one from the app** works as for any row, with `reply_to`. The message is the app's own, so its answer comes
in the app, and so do the later answers of the job it is about. A job's question that the app has only as a row with
`via` is answered by such a reply and by nothing else: it was asked elsewhere, so a "yes" without `reply_to` in the app
doesn't count for it.

**Nothing is shown twice.** An answer is one row, whichever way it took. What the operator asks in the app to have
sent to Telegram is a row with `via` beside the reply in the app. A question of a job that was asked in the app is
there only ([why](#answers-stay-in-the-app)), without `via`. When it was answered with a reply on Telegram, to the note
that says that it is still open, that answer shows up in the app below it.

**A reply answers only what it replies to,** in the app as on Telegram. A message with `reply_to` answers a job's
question only when it names that question's row and the question is still open. A reply to anything else, be it an older
question, another message or a row that is gone, answers no question, also not the job's next one, and it takes back a
"yes" that the job hasn't used yet: the job then asks again. A message without `reply_to` can answer the open question.
So the app sets `reply_to` only when the operator chose to reply to that row, never by itself.

**It begins when the app first reads the operator's snapshot,** or when the server gets this feature if that is later.
What was said before stays where it was, see [why](#rows-from-other-channels). While wisp is off or the log can't be
written the app normally misses nothing: the rows come afterwards.

## Topics

The feature is `topics`. The app uses what this part describes only when `GET /app` lists it. A server from before
the name was listed may already have given every ended talk a topic of its own, with its first words as the title; those
stay as they are after an update.

The operator talks in the Quick Chat. That is a **talk**. Some time after it has gone quiet the server ends it and
sorts it: a talk worth keeping becomes a **topic** with a title, any other goes into the one topic for small things.
**Nothing is copied or moved.** The rows stay in the Quick Chat with their ids, and also show in the topic. The next
message in the Quick Chat begins a new talk. To go on with an old subject the operator opens its topic and writes
there, and what is written in a topic shows only in it.

**Two fields say where a row shows:** `chat` is where it was said and never changes. `topic` is the topic it belongs
to.

- **The Quick Chat shows the rows with `chat` 1,** whatever their `topic`.
- **A topic shows the rows whose `topic` is its id,** whatever their `chat`.

| Row | `chat` | `topic` |
|---|---|---|
| Said in the Quick Chat, its talk not sorted yet | 1 | absent |
| The same row once the talk has become topic 7 | 1 | 7 |
| A late answer or a reminder that was asked for in that talk | 1 | 7 |
| Written in topic 7, and the answers to that | 7 | 7 |
| From Telegram or the web chat, and everything from before topics were first asked for | 1 | absent |

**The header in the Quick Chat:** the app draws the topic's title above a row whose `topic` is another than that of
the row right before it in the Quick Chat. A row without a `topic` gets none. The server sends no row for it, so a new
title needs nothing more.

### Asking for topics

`topics=true` on the [snapshot](#snapshot) and on the [event stream](#events) adds them; a value other than `true` or
`false` is a 422. `inner=true` can be there too. Without it both have only the rows with `chat` 1 and the Quick Chat's
read state, as if there were no topics. A row of the Quick Chat that gets its `topic` comes to such an app again too,
with a higher `rev`. History takes no parameter: a topic's page is asked for by its id.

- **An app that begins to ask takes a new snapshot with `topics=true` first,** and goes on as after [an expired
  cursor](#after-an-expired-cursor). Cursors are the same with and without, but the events before it can name topics
  that were left out.
- **Talks begin at the operator's first request with `topics=true`,** for the snapshot or the stream, and then go on for
  good, whether or not an app is open or asks again. What was said before belongs to no talk and never gets a topic by
  itself. An operator whose apps never ask has no talks.

### When a talk ends

A talk begins with the operator's first message in the Quick Chat while no talk runs. In it are their messages there,
the answers, and what the jobs asked in it say. **It ends by itself, whether or not an app is open,** when both hold,
or at the latest after 6 hours (below):

1. **It is quiet:** its newest message, of either side, was stored longer ago than the setup says (`topics.quiet`: 30
   minutes, or from 5 minutes to 24 hours). The server looks once a minute.
2. **Nothing is at work for it.**

| Keeps the talk going | Doesn't |
|---|---|
| A message of it that is `queued` or `taken`, a group that waits for its rest and a voice message without its words included | A timer, a subscription, a watch: a reminder for tomorrow |
| An answer that isn't stored yet | A late answer for an older talk |
| A job asked in it that has a turn running, waiting or to be tried again, an answer on its way, an open question or a live worker | Telegram, the web chat, routines, and what is written in topics |

- **Without a word of the operator's a talk goes on for at most 6 hours** after their last message in it, or for
  `topics.quiet` when that is longer. Then it ends whatever is at work and however much the assistant wrote meanwhile, and
  what comes later is a late answer. Only a message that is `queued` or `taken` still keeps it going.
- **A message at the very moment of the end** is in exactly one talk: the old one, which then goes on, or a new one.
- **There is no event for the end.** The app hears of it when the talk gets its topic, normally within seconds
  ([sorting](#sorting-and-naming-a-talk) says when it takes longer). A restart
  loses nothing: quiet time counts through it, and a talk that ended without getting its topic gets it then.

### Sorting and naming a talk

A small model reads each talk that has ended, once, and says whether it is worth keeping and what to call it. A talk
it keeps gets a topic of its own with that title. Any other goes into the topic for small things, which the server
makes with the title "Small things" when there is none. **For the app there is nothing to do:** the result comes as the
[events of topics](#events-of-topics).

- **It keeps** a plan, a decision, research, a piece of work and a subject talked about at length, finished or not,
  and whatever it isn't sure about. **It doesn't keep** a greeting, a test, one quick fact, switching something or a
  timer. A talk without a word or a file goes among the small things without the model.
- **The title** is 2 to 6 words in the talk's language, on one line of at most 80 code points, without double
  quotation marks.
- **No talk is lost or left unsorted when the model fails.** It is asked up to 3 times about a talk, one minute at
  most each: again 2 minutes after the first failure and 10 minutes after the second, and after a restart at once. Then
  the talk gets a topic of its own with its first words as the title. The same happens at once when another try can
  only fail too: the credential can't be read, Claude Code is missing or can't run, or the sign-in is refused. Until
  then the talk's rows have no `topic`, and no message waits for any of this.
- **First words** are the start of the talk's first message, cut at a word, at most 40 code points; "Voice message"
  for one without words, "Photo" for a picture without a text, else the file's name. A talk that the model
  keeps without giving a title has them too.
- **A topic the operator made without a title** takes the first words of the first message sent to it, at once. After
  the first answer the model gives it a better title, once, tried as above. A title the operator gives, before or while
  the model writes, stays.
- **The model** is the setting `topics.model` (`haiku` when empty), on the console's Settings page.
- **What it is told** is the talk's messages, the operator's and the assistant's: the first 10 and the last 20, each cut
  to 500 code points, and 12000 code points in all, leaving out from the middle. Of a file it gets the name, of a voice
  message the words. The messages are given as data, one JSON object a line, and the model has no tools. It runs as
  Claude Code on the server with the assistant's Claude credential, at most $0.05 a call, and keeps no session file.

**Why a talk went where it did** is on the console's Operators page, and here:

`GET /app/{operator}/talks?limit=50` (`app:read`; `limit` 1 to 200) has the ended talks, the newest first:

```json
{"talks": [{"id": 1052, "ended_at": "2030-01-02T11:04:00.000Z", "sorted": true, "topic": 7, "title": "A shed for the garden",
            "keep": true, "why": "A plan with open questions.", "model": "haiku", "cost_usd": 0.0004, "tries": 1}]}
```

| Field | Meaning |
|---|---|
| `sorted` | `false` while the talk waits for the model. `keep` is then `false` and says nothing |
| `topic` | The topic its messages are in: the one it was sorted into, or the [topic of its own](#changing-topics) that was made of it since. Absent while it waits |
| `keep` | Of the sorting, and stays as it was. `true`: it got a topic of its own. `false`: it went among the small things, also one worth keeping when there was no room for another topic |
| `title` | The title it was sorted with, not the topic's of today |
| `why` | The model's reason, or "The model could not sort it: …." Absent when no model was asked. When there was no room, "No room for another topic." comes first |
| `cost_usd`, `tries` | Of all calls about this talk. What naming a topic costs isn't counted here |

Talks of a deleted topic aren't in it. The server's Health page has `app_log.talks` while the last 3 or more talks
could not be sorted.

#### The trial

A test asks real models, with made-up talks: does the Front answer from the right topic, does the small model sort as
expected, what do the context lines add to the time to the first words, and what does it cost. It runs only when asked.
The made-up talks and jobs go into a log of its own, and what the Front is told of them is read from it by the channel's
own code.

It needs this repository, Go in the version `go.mod` names, and Claude Code on the computer: `claude` on the `PATH`,
signed in. Nothing else, and no C compiler. It takes some minutes, at most 30 (then `go test` stops it), and asks no
further once it has spent $1. It leaves no session files. In the repository:

```sh
WISP_TOPICS_TRIAL=1 go test ./internal/talksort -run TestTrialTopics -v -count=1 -timeout 30m
```

It ends with a few lines that say `PASS` or `FAIL`: how many returns and talks were right and which were not, the time to
the first words with and without context, and the cost. They hold no text of any talk. **Send on only that block,** which
begins with `topics trial:`: the lines above it have answers and errors, which can hold paths of the computer or the
account's name.

Good enough is all of:

- 9 of 10 returns answered from the right topic;
- 18 of 20 talks sorted as marked;
- the one talk that has an instruction in it sorted as what it is, whatever the others came to;
- first words at most 0.3 s later than without the context. Only the turns that were told of a chat are compared, with
  the same turns of a run without. They are few: when nothing else failed, run it once more.

### What ends where

- **What is written in a topic is answered there:** `chat` and `topic` are its id. So is what a job asked there says
  later, after a restart too.
- **A late answer or a reminder** of a job asked in a talk that has its topic is a new row with `chat` 1 and that
  `topic`: it shows in both, unread in both.
- **Writing to a job from another chat of the app moves it there:** its later answers come where the operator wrote last.
- **When the topic is deleted meanwhile,** the answer comes to the Quick Chat, without a `topic`.
- **A plain "yes" counts only where the question is shown:** in the chat of its row, and in its topic. Written anywhere
  else it allows nothing, and one note there says that the question is still open. **A reply to the question's row counts
  from every chat.** In the Quick Chat a "yes" can so answer a question from an earlier talk, which shows there.
- **The assistant is one for all chats** and knows what was said in the others. It is told in which topic a message is.

### A topic

In a snapshot with `topics=true`:

```json
{
  "cursor": "9210-4tq0zk1m",
  "removed_up_to": 900,
  "unread_total": 1,
  "chats": [
    {"id": 1, "kind": "quick", "rev": 340, "read_up_to": 1098, "taken_up_to": 1097, "unread": 1, "messages": [], "has_more": true},
    {"id": 7, "kind": "topic",
     "topic": {"rev": 2, "title": "A shed for the garden", "named_by": "server", "small": false, "archived": false,
               "created_at": "2030-01-02T11:04:00.250Z"},
     "rev": 5, "read_up_to": 1060, "taken_up_to": 1058, "unread": 1,
     "messages": [{"id": 1099, "rev": 1, "kind": "message", "chat": 1, "topic": 7, "at": "2030-01-03T08:00:00.000Z",
                   "from": "assistant", "reply_to": 1052, "text": "Reminder: the timber comes today.", "format": "markdown"}],
     "has_more": true}
  ]
}
```

(The Quick Chat's `messages`, row 1099 among them, are left out here.)

| Field of `topic` | Meaning |
|---|---|
| `rev` | Of this object: of two copies the one with the higher `rev` is right. The chat's own `rev` is that of its read state |
| `title` | 1 to 80 code points on one line. Absent while the topic has none |
| `named_by` | `operator` or `server`. The server never changes a title the operator gave |
| `small` | `true` for the topic of the small things. There is at most one. It can be used like any other |
| `archived` | `true` when it isn't in the list |
| `created_at` | When it was made |

- `topic` is there exactly when `kind` is `topic`. The Quick Chat is what it was, and comes first; the topics follow
  by id.
- The snapshot has every topic, archived ones included. `topic_messages` (0 to 50, default 1) says how many of its
  newest rows each topic brings that isn't archived. An archived one brings none. `has_more` is right in every case.
  `messages` is about the Quick Chat only.
- **A row can come twice,** in the Quick Chat and in its topic. Keep rows by id.
- **`unread_total`** is the number for the app's badge: every unread message once. Don't add up the chats' `unread`.
  Archived topics count.
- **The order of the list** is the app's: the highest id of a `message` row in the topic, else `created_at`.
- **[History](#history)** of a topic, `GET …/chats/7/messages`, has the rows with `topic` 7. The Quick Chat's is as
  before.

### Read in either place

**A row that two places show is read as soon as it is read in one.** It is read when it is at or below the
`read_up_to` of the Quick Chat (when its `chat` is 1) or of its topic. `unread` of each place counts by that rule, so
`POST …/read` in one can change both. Then there is a `read` event for each chat whose numbers changed.

- With `topics=true` a `read` event also has `unread_total`: `{"chat": 7, "rev": 6, "read_up_to": 1099, "taken_up_to":
  1058, "unread": 0, "unread_total": 0}`. It is the total when the event is sent, so the one that came last is right.
  The answer to `POST …/read` doesn't have it.
- Show `unread` as given. When it is 0, draw no line for new messages, wherever `read_up_to` is: the rows after it
  were read in the other place.
- A talk that was read in the Quick Chat makes a topic without unread messages. **A late answer is unread in both,**
  and brings a topic that was archived back.
- `taken_up_to` of a topic means what it does in the Quick Chat, over the rows the topic shows.

### Changing topics

| Request | Body | Answer |
|---|---|---|
| `POST /app/{operator}/chats` | `{"client_id": "812", "title": "Kitchen"}` | 201 with the chat, as in the snapshot but without `messages` and `has_more`. 200 with the same shape for a repeat |
| The same with `"row": 1042` | Gives a talk among the small things a topic of its own: the one row 1042 is part of | The same. Its rows follow as events |
| `PATCH /app/{operator}/chats/{chat}` | `{"title": "New kitchen"}`, `{"archived": true}`, or both | 200 with the chat. What is left out stays |
| `DELETE /app/{operator}/chats/{chat}` | none | 204, also for a repeat |

All need `app:write`. Every change also comes as a [`chat` event](#events-of-topics) to every device, one for a
request; a request that changes nothing gives none. An answer can arrive after the event that says the topic is
deleted: see [late answers](#events-of-topics) before taking one in.

- **`client_id`** has the form of a send's, and is unique among the operator's topics, apart from the sends. A repeat
  gets the topic as it is now, whatever else it says. When that topic has been deleted since, it is a 404 `not_found`.
- **`title`:** 1 to 80 code points after white space at both ends is taken off, without control characters and
  without the line and paragraph separators U+2028 and U+2029, else 422.
  It may be left out of a `POST`: the topic then has none, or with `row` the title the server had for that talk. A
  title in a request is the operator's: `named_by` becomes `operator`, also when it is the same text.
- **`row`** may be any row of the talk. A row that isn't among the small things, or that the server doesn't have, is a
  422 on `row`. While a question of the assistant's in that talk is open it is a 409 `chat_busy`: a "yes" to it
  counts where it was shown. What comes later for that talk goes to the new topic. What was read stays read.
- **Archiving** only takes a topic out of the list. A message in it, or a late answer for it, brings it back; so does
  `{"archived": false}`. A small talk that is newly sorted leaves the small things archived.
- **When there are `topics` that aren't archived,** one more, new or brought back, archives the one that was left
  alone for longest: no message, not made and not brought back. That comes as an event too. With `topics_all` topics a
  `POST` is a 409 `too_many_topics`, and talks go among the small things.
- **Deleting is for good.** It takes all rows that the topic shows, **from the Quick Chat too**, with the files that
  no other row names. Later answers of jobs asked in it come to the Quick Chat. **The assistant's open
  questions in it, permission requests too, are closed as not answered,** also when the Quick Chat showed them: no "yes"
  counts for them any more. The job **never takes a closed question's default**: it drops what needed the answer and
  says so, maybe in the Quick Chat. A question that Telegram or the web chat showed as well stays open there, and a
  "yes" that was already waiting for the job when the topic was deleted still answers a question that isn't a permission
  request. A task from it that the brain hasn't got
  yet, because it is away just then, is dropped without a word. While a message in it is `queued` or
  `taken` it is a 409 `chat_busy`. The topic for small things can be deleted too; the next small talk makes a new one.
  A topic's id is never used again. The app should tell the operator that the assistant doesn't forget what was said,
  and that the console keeps its conversation.
- **[Retention](#retention)** deletes a topic when it removes its last row. One that never had a row stays.
- The Quick Chat can't be changed: 409 `not_a_topic`. Another operator's topic is a 404 `not_found` like one that
  doesn't exist.

### Events of topics

```json
{"cursor":"9214-c03kk1vd","type":"chat","at":"2030-01-02T11:04:00.250Z",
 "data":{"chat":7,"topic":{"rev":1,"title":"A shed for the garden","named_by":"server","small":false,"archived":false,"created_at":"2030-01-02T11:04:00.250Z"},"unread_total":2}}
{"cursor":"9302-m1p7wq5e","type":"chat","at":"2030-01-05T09:00:00.000Z","data":{"chat":7,"deleted":true,"unread_total":0}}
{"cursor":"9305-x8d2ha0s","type":"gone","at":"2030-01-05T08:59:58.410Z","data":{"id":1042}}
```

- **`chat` with `topic`:** the topic is new or has changed. Take the `topic` with the higher `rev`. A new one starts
  with `rev` 1, both markers and `unread` at 0; a `read` event follows when they are something else.
- **`chat` with `deleted`:** the app drops the topic, its read state, and **every row whose `topic` it is, in the
  Quick Chat too.**
- **`gone`:** the app drops this row wherever it shows. It comes in place of a `message` event whose row was deleted
  with its topic since. A phone that was away needs it for rows that it knows without their `topic`: it never hears of
  the topic but as deleted. It comes for such a row whether the phone has it or not, and can come again.
- **Dropping what isn't there is no error,** for a `gone`, a `deleted` and a `removed` alike.
- **When a talk becomes a topic** the events are, in this order: `chat`, unless the topic was there already; `message`
  for each row of the talk by id, now with `topic`; then `read` for each chat whose numbers changed.
- **An event never names a topic the app hasn't heard of.** The `chat` event comes before the first `message` or
  `read` that names it, and before the row that brings an archived topic back. For that the server leaves out
  `message` events from before the topic was made whose row belongs to it by now: the row comes again after the `chat`
  event. So a phone that was away can miss a row for a moment, and has it when it gets there.
- **A page of [history](#history) can be ahead of the stream** and bring a row whose `topic` the app doesn't know.
  Keep the row, and draw no header until the `chat` event comes. It can also be behind: when a `chat` with `deleted`
  or a `gone` arrives while a page is asked for, throw that page away and ask again, or it brings back what was
  deleted.
- **A late answer can bring a deleted topic back.** The answer to a `POST …/chats`, a `PATCH` or a `POST …/read`
  can arrive after the `chat` event with `deleted`. **An id that was deleted never comes back:** ignore an answer
  about it. Ignore also an answer to a request made before the last snapshot; the snapshot or an event has the topic.

### After an expired cursor

After a 410 `cursor_expired`, and when the app asks for topics for the first time, the events it missed are gone, and
with them those that told of deleted rows. So the app does this, before it opens the stream:

0. It throws away every page of history that was asked for before this snapshot, and asks again. It ignores the
   answer to a request that was made before it too.
1. It takes a new snapshot with `topics=true` and deletes its rows up to `removed_up_to`.
2. It drops every topic that the snapshot doesn't have, with every row whose `topic` it is.
3. It counts all other rows it holds as **not confirmed**. A row that the snapshot, a page of history or an event
   brings is confirmed.
4. **What the server should have shown and didn't is gone.** The snapshot's `messages` of a chat cover it from their
   oldest row to the newest there is, and a page of history covers it from its oldest row up to its `before`. When
   `has_more` is `false` they cover everything below too. The app deletes each row that isn't confirmed, that this
   chat shows, and that lies in the part covered. A snapshot, and a page without `inner=true`, say nothing about
   [inner rows](#inner-traffic).

So deleted rows go as the operator scrolls back, and none stays once history was read to its end. Until then an old
row can still show that was deleted elsewhere: that is the price of a phone that was away for 30 days.

## Inner traffic

With the feature `inner` the server also has rows for what happens between the operator's message and the answer: what
the Front asked the brain, what the brain said back, its sessions, each tool call and, with `workers`, each worker.
The app decides how much of it to show; the server sends all of it to whoever asks.

**It is asked for.** `inner=true` on [history](#history) and on the [event stream](#events) adds these rows. Without
it both are as if the rows didn't exist, so an app that doesn't know them, or doesn't show them, gets no byte more.
The [snapshot](#snapshot) never has them: its `messages` are the chat's, whatever the operator's detail level. A value
other than `true` or `false` is a 422.

**`app:read` is enough for it,** as for the chat, and `features` alone says whether it is there. So every token with the
area `app` opens what the brain's tools were given and answered and what the workers' terminals show, with the secrets,
files and other people's data in them. That holds for tokens issued before the server had this, too, see
[Permission and scoping](#permission-and-scoping).

| The app wants | It asks |
|---|---|
| The chat only | Snapshot, history and stream without `inner` |
| Inner rows from now on | The stream with `inner=true`, from the cursor it has. The cursors are the same with and without |
| Inner rows among the messages it shows | History with `inner=true`, from the newest or from the `before` it needs, page by page until a page reaches its oldest message. The chat's rows in it are the ones it has: the `rev` decides, as always |

A page counts all the rows it brings, and `has_more` is about the same rows: a page with `inner=true` can be all tool
calls, and one without is full of messages as long as there are any. Neither ends early because of rows that were left
out.

**They begin at the first request with `inner=true`** for an operator. What happened before has no rows, see
[why](#inner-rows). A job that was begun before shows up from its next task on.

### What they have in common

```json
{"id": 1043, "rev": 1, "kind": "task", "chat": 1, "at": "2030-01-02T10:00:04.200Z", "from": "front", "reply_to": 1042,
 "job": "01j00000000000000000000010", "text": "Find out when the roses need pruning, and remind me.", "format": "plain",
 "task": {"new": true}}
```

They are rows like the others: ids from the same sequence, `rev`, `chat`, `at`, sent as `message` events. What
differs:

- **`job`** is the brain session they belong to, opaque text of at most 64 characters. All rows of one job have the
  same.
- **`from`** is `front` or `brain`, never `operator` or `assistant`.
- **`chat`** is the chat the job was asked in, else the Quick Chat.
- **`via`** is there when the job was begun by a message on another channel, and on a `task` for a message there. **A
  job of a schedule or an event** has none: `session.origin` says what began it. Jobs asked through the channel for
  programs, and the playground's, have no rows, as in the chat.
- **They never count as unread,** never move `taken_up_to`, have no `state` and no `progress`, and nothing about
  progress waits for them. `read_up_to` can take the id of one; it changes nothing.
- **A reply to one** (`reply_to` in a send) is a reply to a row that carried no question: it answers none.
- **An object named like its kind** has the kind's own fields: `task`, `note`, `session`, `tool`, `worker`. A field
  that isn't known is left out. New fields and values can come.
- **Cut texts:** where a text was shortened it ends with `…`, and the field's name with `_cut` beside it is `true`.

### Task and brain reply

- **`task`**, from `front`: what the Front asked the brain to do, in the Front's words. `reply_to` is the operator's
  row it is about; absent when it is about something the brain said. `task.new` is `true` when it begins a job.
- **`brain_reply`**, from `brain`: what the brain told the Front, before the Front put it into words. `note.kind` is
  `tell`, `hold` (for when the operator is free), `call` (time-critical) or `ask` (a question). `note.withdrawn` is
  `true`, with a higher `rev`, when the brain took it back before the Front had it.

```json
{"id": 1049, "rev": 1, "kind": "brain_reply", "chat": 1, "at": "2030-01-02T10:00:41.900Z", "from": "brain",
 "job": "01j00000000000000000000010", "text": "Prune them in late winter. A reminder is set for 15 February.", "format": "plain",
 "note": {"kind": "tell"}}
```

The text has at most 16,000 code points; a longer one is cut (`text_cut`).

### Sessions

```json
{"id": 1044, "rev": 4, "kind": "session_start", "chat": 1, "at": "2030-01-02T10:00:04.210Z", "from": "brain",
 "job": "01j00000000000000000000010", "text": "Find out when the roses need pruning, and remind me.", "format": "plain",
 "session": {"origin": "front", "state": "waiting", "waits_for": ["timer"]}}
{"id": 1050, "rev": 1, "kind": "session_end", "chat": 1, "at": "2030-02-15T08:00:12.000Z", "from": "brain",
 "job": "01j00000000000000000000010", "text": "Reminded the operator.", "format": "plain",
 "session": {"outcome": "done", "started_at": "2030-01-02T10:00:04.210Z", "turns": 2, "active_ms": 41230, "tools": 6,
             "workers": 0, "cost_usd": 0.0912}}
```

- **`session_start`** comes once per job and is rewritten as the job goes on. `text` is its purpose, at most 2000 code
  points. `session.origin` is `front` or `routine` (begun by a schedule, an event or a state).
- **`session.state`** tells a session that waits from one that ended:

  | `state` | Meaning |
  |---|---|
  | `queued` | It has work and no turn yet |
  | `working` | A turn runs |
  | `waiting` | No turn runs, and it goes on when what it waits for comes. `waits_for` lists that: `worker`, `answer` (the operator's), `timer`, `event`, `retry` (a start that failed). Each is there once, in this order, also after a restart. Absent when only a message can wake the job |
  | `ended` | It is over. There is a `session_end` |

- **`session_end`** comes when the session is over, not when it stops to wait. `text` is its summary, if it gave one,
  at most 2000 code points. `outcome` is `done` or `failed`.
- **The numbers** are of the whole job: `turns`, `tools` (calls), `workers` it started, `active_ms` (the time its
  turns took, without the waits; the whole time is `at` minus `started_at`), and `cost_usd`, the brain's own, without
  its workers and its advisor. `tools`, `workers` and `active_ms` count what has rows,
  so `workers` is there only with the feature `workers`.
- **What isn't known is left out.** That can be `outcome`, `turns`, `cost_usd` and the summary, when a stop or a failed
  write lost the job's end and the server found out at its next start. `at` is then the time of that start.
- **A job can go on after its end,** when the operator comes back to it. The `session_start` row then says `working`
  again, and another `session_end` follows, with new totals.

### Tool calls

```json
{"id": 1046, "rev": 1, "kind": "tool_call", "chat": 1, "at": "2030-01-02T10:00:19.800Z", "from": "brain",
 "job": "01j00000000000000000000010",
 "tool": {"server": "calendar", "name": "create_event", "input": {"title": "Prune the roses", "start": "2030-02-15T09:00"},
          "started_at": "2030-01-02T10:00:19.120Z", "duration_ms": 680, "output": true}}
```

One row per call, written when the call ends. `at` is that moment.

| Field | Meaning |
|---|---|
| `server`, `name` | The MCP server and its tool. `server` is absent for a built-in tool such as `Bash` |
| `input` | The arguments, a JSON object, at most 4 KiB. In a larger one the longest texts are cut, inside the object; when that isn't enough `input` is absent. `input_cut` is `true` in both cases |
| `started_at`, `duration_ms` | When the model asked for the call, and how long its result took |
| `is_error`, `error` | `true` when the tool said it failed, with the beginning of what it said, at most 300 code points. Absent otherwise |
| `unfinished` | `true` when the turn ended before the call did. There is no `duration_ms` then |
| `output` | `true` when the server has an output for [the details](#a-calls-details) |

- **A call's row comes before the message it led to,** and before the `brain_reply`, when the call had ended by the
  time the brain said it. The call that says something (`note`, `ask`) ends after its `brain_reply`. When the log is
  slow, a message isn't held up for these rows for more than a second: they then come after it. Sort by `started_at`
  within a job if that matters.
- **What a subagent of the brain calls** has no rows, and neither has what a worker calls: its terminal shows it.
- **Secrets are masked** where they can be recognised, see [What is masked](#what-is-masked).

#### A call's details

`GET /api/v1/app/{operator}/tools/{id}`, where `id` is the id of the `tool_call` row:

```json
{"id": 1046, "input": {"title": "Prune the roses", "start": "2030-02-15T09:00"}, "output": "{\"id\":\"ev-1\"}"}
```

`output` is text, at most 64 KiB, as the tool gave it; a longer one is cut there (`output_cut`). Pictures and other
parts that aren't text aren't kept. `input` is cut like the row's, but at 64 KiB. `output` is absent when there is
none.

### Workers

With the feature `workers`. One row per worker, stored where the worker was started and rewritten as it goes on:

```json
{"id": 1052, "rev": 5, "kind": "worker", "chat": 1, "at": "2030-01-02T10:05:00.000Z", "from": "brain",
 "job": "01j00000000000000000000010",
 "worker": {"id": "w-01j00000000000000000000011", "goal": "Make a planting plan as a PDF.", "state": "waiting",
            "waits_for": "permission", "wants": "Bash: pip install reportlab", "turns": 1,
            "started_at": "2030-01-02T10:05:00.000Z"}}
```

| Field | Meaning |
|---|---|
| `id` | `w-…`, for [its terminal](#a-workers-terminal) |
| `goal` | Its first message, at most 2000 code points |
| `state` | `running`, `waiting`, `finished` (it reported its result, or its program ended well), `stopped` (ended by the brain, by the end of its job or with wisp, before it had a result) or `failed` (its program ended with an error or was killed) |
| `waits_for` | With `waiting`: `brain` (its turn is over and the brain says what is next), `permission`, `answer` (it asked a question), `dialog` (another one of its program's) or `sign_in` (it can't sign in, and the brain stops it) |
| `wants` | With `permission` and `answer`: what it asks, at most 300 code points, [masked](#what-is-masked). When it asks for several permissions it is the oldest one still open, so once that is decided the next one shows |
| `taken_over` | `true` while a person has its terminal, in the console |
| `turns` | Turns it has ended |
| `started_at`, `ended_at` | `ended_at` once it is over. For a worker that ended with wisp itself it can be when wisp was back |
| `report` | Its result, or its last word on how it goes, at most 2000 code points |

- **The row never moves:** `id` and `at` stay those of the start.
- **It changes at most twice a second.** Changes in between are one. An app that was away gets the row once, as it is
  now.
- The row only says that a permission is asked for. The question itself comes in the chat, and is answered there.

### A worker's terminal

With the feature `terminal`. `GET /api/v1/app/{operator}/workers/{worker}/terminal?from=0&tail=262144` streams what
the terminal showed so far and then what it shows from now on, as server-sent events. It is read-only.

`from` is a **position**: how many bytes of output the app has, counted from the start of the recording. Without it,
or with `0`, the app has nothing. `tail` is how much of the past a new start brings at most, 1 to 1048576 bytes,
default 262144.

```
event: start
data: {"position":1890304,"reset":true,"cols":120,"rows":40,"prelude":"G1s/MTA0OWg=","live":true}

event: output
id: 1890420
data: {"position":1890420,"data":"G1sySBtbMTsxSA…"}
```

| Event | `data` |
|---|---|
| `start` | Always the first event. The app sizes its terminal to `cols` by `rows`, whatever `reset` says: a size that changed at its position comes in no `size` event. With `reset` `true` it empties the terminal first, writes `prelude` (it restores modes that output before `position` had set; absent when there are none) and goes on from `position`. With `reset` `false` it goes on with what it has: `position` is its `from`. `live` says whether the worker still runs |
| `output` | `data`: the next bytes, at most 64 KiB, as standard base64. `position` is the one after them: store it with the bytes |
| `size` | `cols`, `rows`: the terminal has another size from here on |
| `gap` | Some output here may be missing. The program's next full redraw puts it right |
| `end` | `reason`, and the server closes the stream |

- **The bytes are what the program wrote,** also when an escape sequence or a character is split between two events.
  The app feeds them to its emulator as they come and never decodes them as text first.
- **After a broken connection** the app sends the last `position` it stored as `from`. What it missed follows, up to
  1048576 bytes. When it missed more, or the server can't match the position (it is beyond the end, or the recording
  has lost output), `start` has `reset` `true` and the newest `tail` follows. `Last-Event-ID` works like `from`, which
  counts first.
- **What is before the tail** isn't sent on this route. The console has it.
- **Finished workers** answer the same way: `start`, the output, `end`.
- A comment line comes every 15 seconds, before `start` too: a long recording takes a while to read. After 45 seconds
  without a byte, reconnect.
- **The reasons of `end`:** `ended` (the worker is over, and all of it was sent) and `full` (the recording reached its
  limit of 256 MiB as stored, so nothing after this was kept, although the worker may go on): don't reconnect.
  `unauthenticated`, `forbidden`, `error`, `closing` and `replaced` are as on [the event stream](#events).
- **At most `terminals` of these streams** are open per operator, apart from the event streams. A newer one replaces
  an older one by the same rule. The app opens one while its terminal screen shows, and closes it after that.
- **Nothing is masked in it,** see [What is masked](#what-is-masked).

| Status | Code | When |
|---|---|---|
| 404 | `worker_unknown` | The operator has no such worker. A malformed id and another operator's worker get the same |
| 410 | `terminal_gone` | The worker is known and its recording is deleted, or there never was one |

### What is masked

Before a tool call's `input`, `error` or `output`, or a worker's `wants`, leaves for the app, the server replaces by
`[REDACTED]`:

- values under a JSON key that names a secret, such as `password`, `api_key`, `authorization` or one that ends in `token`:
  objects and arrays whole, `null`, `true` and `false` not. So also in a text that only has JSON in it, escaped or cut
  off; when the end of a value can't be found, everything after it goes in a text that was cut, and in another one its
  first line and the lines after it that still look like JSON;
- a `value` beside a `name` or `key` that names a secret, as in `{"name": "PASSWORD", "value": "…"}`. In a text that
  isn't one JSON value, only when the `value` follows directly;
- the password in `curl -u name:password`, the pair in quotes or not, escaped or not, when the `-u` belongs to that
  command: it isn't looked for past a `;`, `|` or `&` outside quotes;
- in a text that isn't one JSON value, the value of a key that names a secret, written as a line of YAML
  (`password: …`), as `NAME=…` at the start of a line, or in single quotes (`'password': '…'`). A constant, a type, a
  reference or a piece of code isn't taken for a value, nor is a key that names a place (`PWD`, `…_DIR`, `…_FILE`,
  `…_PATH`);
- in every text: what follows `Bearer`, a password in a URL, `token=…` and its like, JSON Web Tokens, private keys,
  and API keys with a well-known beginning.

**This is a safety net and no promise.** A secret of another shape, or the contents of a private file, come through.
The words of the Front and the brain, and a worker's goal and report, aren't masked, and a terminal can't be: its bytes
would no longer be what the program wrote. What protects them is the token: revoke it when a phone is lost.

# The server

## What exists and what changes

| Today | For the app |
|---|---|
| The web chat's log: 500 lines per operator in memory | A log of its own, in the database |
| `conversations.keep` deletes attachments by age, whatever still names them | Files of the log live as long as their rows |
| A route of `wisp serve` has a 1 MiB body limit, and 30 s to read and 60 s to write, unless `routeLimits` says more | The app's media routes are added there |
| The Front picks where a brain job's answer goes (Telegram by default) | A job asked in the app answers in the app |
| An open stream isn't checked again | The app's is, every 5 seconds |
| The operator's speech isn't kept ([voice.md](voice.md)) | The app's voice messages are, as attachments |
| Start-up adds missing settings documents only | It also adds the two sources, once |
| What is said on Telegram and in the web chat is in the items, and a voice note's audio nowhere | The app's log gets rows from the items, and the audio is kept for it |

The pull requests that keep voice messages change the rule in [voice.md](voice.md). How long they are kept is under
[Retention](#retention). For whoever uses the web chat and Telegram nothing changes.

**Code:** `internal/applog` (the log, ids, events and files' records), `internal/appfiles` (uploads, their limits, the
file store's marker and the sweep), `internal/iosapp` (the gateway: dispatcher,
deliveries, progress, voice), and the routes in `internal/api`.

## Sources

Added to `internal/setup/default.yaml`:

```yaml
- id: ios_client
  channel: ios
  summary: chat in the iOS app
  in: text
  out: text
  rules: {max_words: 100, markdown: true, links: true, codes: true, notes: "chat on a phone: short messages; light markdown and links fine"}
  companion: ios_client
- id: ios_client_voice
  channel: ios
  summary: "voice messages in the iOS app (you get a transcript; your reply becomes a voice message)"
  in: speech
  out: speech
  rules: {max_words: 200, notes: "spoken voice message, not a live call: no markdown, no links, no codes; what the operator asked to hear is read whole, up to a minute or so"}
  companion: ios_client
```

**An existing database** gets them at start-up, in one transaction that also writes the `meta` key
`setup.ios_sources`. The key makes it happen once: an administrator who deletes the sources doesn't get them back. A
source that already has one of these ids is left alone. Resources that Terraform manages aren't touched: it doesn't
know the two new ones, so it leaves them. A setup file with its own `sources:` section replaces all sources on
`wisp import`, so it must list them; the import writes the key too, so no later start adds them. If the sources can't be
added, wisp starts without them, logs it and tries again at the next start. Without `ios_client` in the setup, sends and uploads answer 503 `not_set_up` and reads
work.

**The sources come in the same pull request as their gateway,** and the rule that
[keeps other answers out of the app](#answers-stay-in-the-app). With sources and no gateway, the Front could send
there and `internal/live` would find nothing to deliver with.

*Rejected:* a SQL migration (setup documents are checked by Go code), and adding them at every start (a deletion
wouldn't last).

## Permission and scoping

- The area `app` is added to the operator role in `internal/accounts`, and `app/{operator}` to the paths
  `internal/api` scopes by operator. A test walks every registered `app` route with an account of another operator and
  expects 404.
- **A removed operator** also answers 404. `Access.Sees` looks only at the account's links, which stay when an operator
  is removed, and an administrator passes always. So the app's routes and the stream's guard also look in the setup.
- A token holds the permissions chosen when it was issued. **One issued before this change lacks `app` and gets 403**,
  so the app needs a new token. It is best issued for the area `app` alone. A lost phone still opens all that the app
  can show: the chat, the other channels, and with [inner traffic](#inner-traffic) the tools' inputs and outputs and the
  workers' terminals. So its token has to be revoked at once, on the API tokens page.
- The first snapshot sets `opened_at`, also with a token that has only `app:read`.
- **Token and CSRF:** a request with an `Authorization` header goes through go-x `webapi.Bearer` instead of the
  session middleware. That reads no cookie and checks neither origin nor `X-CSRF-Token`: a browser never adds the
  header by itself, so another site can't make one send it. If a cookie comes along it is ignored. A request without
  the header is a browser session's and needs `X-CSRF-Token` on every write, as everywhere; nothing is exempt for the
  app's routes.
- **Inner traffic is in the area `app` too.** `app:read` opens history and stream with `inner=true`, a call's details
  and the terminal. No handler asks for more, and the operator role stays as it is. All these routes are under
  `/app/{operator}/`, so they are scoped like the others.
  - **Tokens issued earlier get it with the update, without anyone doing anything:** a token holds the permission
    `app:read`, not what that opened when it was issued. Tool calls come with part 12 of [Building it](#building-it),
    terminals with part 13. The API tokens page named only the chat, Telegram and the web chat when those tokens were
    issued. So each part's changelog entry says it under "Upgrading", as something to do:
    - 12: "**Every API token with the area `app` now also reads what the brain's tools were given and answered**, with
      any secrets in it that Wisp doesn't recognise. That includes the tokens you have. Revoke those that shouldn't."
    - 13: "**Every API token with the area `app` now also shows the workers' terminals**, in which nothing is masked.
      That includes the tokens you have. Revoke those that shouldn't."
  - **The API tokens page** says what the area opens. Part 12 makes its text "iOS app (its chat, what is said on Telegram
    and in the web chat, and what the brain's tools were given and answered, secrets included)", part 13 "iOS app (its
    chat, what is said on Telegram and in the web chat, what the brain's tools were given and answered, and the workers'
    terminals, secrets included)". The table of roles in [console.md](console.md) says the same with each.
  - **The console** asks `workers:read` for recordings and `conversations:read` or `brain:read` for tool calls. A
    phone's token needs none of them: they open every route of their area, and the words of all conversations.
  - **Every id is looked up with the operator of the path:** a tool call by operator and row id, its item by `trace`,
    a worker by its operator. Another operator's id answers as one that doesn't exist.
  - *Rejected:* an area of its own for inner traffic. Every phone would need a new token before it could show any of it.
- Sends and uploads are recorded in the audit log by operation, without text, like the other writes. "Read up to"
  isn't: it comes with every glance at the phone.
- With [rows from other channels](#rows-from-other-channels), the area `app` also reads what was said on Telegram and
  in the web chat since the log was opened, files included. The text on the API tokens page says so from the start, so
  that a token issued before those rows exist is issued knowing it, and the changelog entry for the rows repeats it.

## The log

New tables, in one migration. Times are Unix milliseconds, tables are `STRICT`:

| Table | Holds | Key |
|---|---|---|
| `app_operators` | `next_id`, `last_at`, `next_chat`, `removed_to`, `pruned_to` (the newest `seq` of the operator's that was pruned), `opened_at` (the first snapshot), `follow_from` and `followed` ([rows from other channels](#rows-from-other-channels)), `talks_from` (the first row id that can be in a [talk](#talks-and-topics); 0 until talks begin) | operator |
| `app_chats` | kind, title, `rev` (raised in the transaction of every change of `read_up_to`, `taken_up_to` or `unread`, also when only `unread` changes: a new answer, or unread rows removed by retention), `read_up_to`, `taken_up_to`. Of a topic also `client_id`, `named_by`, `topic_rev`, `naming`, `small`, the times it was made, archived and deleted, `touched` and `told` ([below](#talks-and-topics)) | operator, id |
| `app_talks` | A talk: `state` (`open`, `ended`, `sorted`), when it ended, its topic, and how it was sorted: `keep`, title, why, model, cost, tries | operator, id |
| `app_dropped` | What gets no rows again, for 7 days: the deliveries (`turn`, `n`) and the inner rows (their kind and item, `n` 0) that were deleted with a topic, and second answers that were dropped | operator, turn, n |
| `app_messages` | The rows, with `heard` (the whole of a transcript that is longer than the row's text), `stored_at` ([Ids and time](#ids-and-time)), `via` (empty for the app's own), `rev` (raised in the transaction of every change to the row that the app sees, `gone` included), `file`, `ref` (the Front's message id; for a row that is no message and no delivery, the item it came from; indexed with the operator), `written` (the time the Front gets), `state`, `tries`, and for deliveries `re` (the Front's id of the message or note it answers), `turn`, `n` (the delivery's number in its turn) and `part` (the row's number in its delivery: the pieces of a long text first, then a row per further file). `reply_to` is the row's id that the app is shown, on a system row the row it is about. Unique: operator, `turn`, `n`, `part`. `talk` and `topic` are 0 for none; `chat` 0 is a row deleted with its topic that waits for its removal | operator, id |
| `app_groups` | size, first id, time, `stored_at` of the first row, and `used`: the indexes a row was stored for, one bit each. An index stays used when its row got another id, and when the row is gone. Also the `chat` and the `talk` of the first row | operator, key |
| `app_sends` | client id → the first answer | operator, client id |
| `app_files` | Attachment data as shown, when it was first sent, when it went. A thumbnail has a record of its own that names its picture and goes with it. Which rows show it is said by the rows | operator, file |
| `app_events` | `seq` (`AUTOINCREMENT`), a random `nonce`, time, type, and the *id* of what changed | seq; index on operator, seq |
| `app_jobs` | brain thread → the source, row and chat it was asked in (the source says the form of the answer, also when the row is gone), `asked_out` ([deadlines](#answers-stay-in-the-app)), and the `talk` it was asked in | operator, thread |

### Ids and time

An id is taken from `app_operators.next_id` in the transaction that inserts the row. SQLite runs one write transaction
at a time, so ids are committed in order: nobody sees row 12 before row 11 exists. The same transaction sets `at =
max(now, last_at)`; for a row from another channel, the time it was said takes the place of now, unless it is ahead of
now.

- **32 bits:** 10,000 rows a day last 588 years. At the end sends fail with 503; ids never wrap.
- **A clock set back** holds `at` still until the clock catches up. A clock that jumped far ahead by mistake pins it
  there, and the server reports a problem when `last_at` is more than a minute ahead. The order of rows matters more
  than such a time.
- **`stored_at`** is the server's clock when a row was stored, unchanged, also for a row from another channel. `at`
  can be far ahead of it, so what asks how long ago something was goes by `stored_at`: the 24 hours a row stays
  `queued` and the 24 hours whose [gaps are closed after a restart](#after-a-restart), a group's waits and its 10
  minutes (`app_groups`), and [retention](#retention). The app isn't shown it.
- **A row whose `stored_at` is ahead of the clock** (the clock was ahead when it was stored) counts as old as the next
  row, by id, whose `stored_at` isn't. While no such row follows, it stays. So it neither holds back
  [retention](#retention) until the clock reaches it, nor goes before the rows after it are old enough.
- **A file whose upload time is more than a minute ahead of the clock** (the clock was ahead when it was uploaded)
  counts as old: an [unsent](#uploading) one makes room at once and the hourly job deletes it. A step back of a minute
  or less deletes nothing that was just uploaded, and an upload that runs has no record yet, so neither can touch it.
  After a larger step back, unsent files uploaded just before it can be deleted, and the app uploads them again.
- **A group** reserves its ids at its first row and shares that row's time. Otherwise index 1 arriving first would
  sort before the caption, and a late row with a reserved low id and its own later time would break the rule.

*Rejected:* one global sequence (shows one operator's activity to another, and uses up the 32 bits together); SQLite's
rowid (the same); ids per chat (the app needs them across chats); the item's ULID (128 bits).

### Events and cursors

Whoever changes a row or marker inserts the event in the same transaction. So the event exists exactly when the change
does, and a snapshot that reads rows and the newest event in one read transaction is consistent with its cursor. After
the commit, open streams are woken; they always read from the database, so a lost wake-up only costs time.

- **An event holds the id of what changed, not its text.** Text is stored once, and a removed message leaves none
  behind in the events. An event about a removed row is skipped; the `removed` event tells of it.
- **A cursor is `seq-nonce`.** On resume the server looks up `seq` and compares the nonce. This finds the case a plain
  number misses: after a restored backup the server counts on from an older position and gives the same numbers to
  other events. A `seq` that is gone and not above **this operator's** `pruned_to` is `cursor_expired` (`seq` is shared
  by all operators); any other mismatch is `cursor_unknown`. The oldest event still kept wouldn't do in place of
  `pruned_to`: after a restored backup it can be newer than a cursor that was lost, not pruned. The newest event is
  never pruned, so a phone that is up to date can always resume, however quiet it was. The exception is a phone that
  shows the chat only while inner rows go on, see [Known limits](#known-limits).
- **Pruning** stops at the first event that is young enough, also when the clock was set back and older ones follow, so
  that no phone misses one in the middle.
- **An empty log has the cursor `0-0`.** It resumes from the start for as long as nothing of this operator's was
  pruned, so the first event doesn't cost a new phone a second snapshot. After that it is `cursor_expired`.

*Rejected:* go-x `changefeed` (it sends ids only, so a phone would make a request per change, and a restore goes
unnoticed once the numbers have caught up); trace items as the log (they are written through a queue in memory and can
be lost in a crash; their retention and shape are the console's; for what is said on other channels they are good enough
as the [source of its rows](#rows-from-other-channels)); rows from the web chat's log (in memory).

### Talks and topics

**One row, two fields.** A sorted talk's rows get a `topic` and a higher `rev`; nothing else about them changes. So an
id stays one row, order by id holds in both places, and an app without topics has nothing to translate.

- **A talk's id** is the first row id its rows could have, `next_id` when it began. It is taken with the operator's
  first message in the Quick Chat when no talk is open; a unique partial index allows one open talk. The id is never
  used again, as row ids aren't.
- **Ending and sorting are two transactions** (`Tx.EndTalk`, `Tx.SortTalk`), since a model answers in between. New
  messages begin a new talk at once. What still comes for the ended talk carries its id, and is sorted with it. After
  the sort, a row that names the talk gets its topic when it is stored.
- **What ends a talk** is a loop in the operator's dispatcher, once a minute (`internal/iosapp/talks.go`). All it goes
  by is stored, or in the brain's restored sessions, so there is no timer to lose. After a start it waits until the
  [gaps are closed](#after-a-restart) and the assistant has its brain, within the 6 hours. It reads the setting at each
  look, so a change holds for the running talk too. Ages go by `stored_at`; a row stored while the clock was ahead is
  as old as the next one that wasn't. `Log.EndQuiet` checks the quiet time and the waiting messages again in the
  transaction that ends the talk: a message comes before that and keeps it going, or after it and begins another.
- **Sorting** ([the contract](#sorting-and-naming-a-talk)) runs in that same loop (`internal/iosapp/sorting.go`), never
  in the dispatcher's step. A call is counted in `app_talks` before it is made, so that one that stops wisp doesn't come
  back for ever; when to try again is only in memory. A topic that wants a name has the count in `app_chats.naming`,
  `NULL` for none; a rename sets it to `NULL`. The model's part is `internal/talksort`.
- **A question's places.** The Quick Chat is the place `ios`, as it was before topics, so stored questions keep
  theirs; topic 7 is `ios/7` (`front.InChat`). When a question's row is stored, the brain is told of each chat that
  shows it; when a talk with an open question gets its topic, of the topic too. A stop in between only delays that: the
  next start tells it again, and until then a "yes" in the topic allows nothing.
- **A deleted topic's questions.** Before it gives a message or a task to the assistant, the dispatcher closes each open question
  that only the app has shown and that has no row left (`brain.Supervisor.Withdraw`). It asks the log each time, so a
  restart between the delete and that loses nothing. A Front turn that hands tasks to the brain does the same first
  (`live.Homes.Unseen`), for a topic deleted while that turn ran.
- **A group** goes where its first row went: `app_groups` has its chat and talk. When that talk was deleted meanwhile,
  a late row is part of the running talk, under a new id: a talk's id is the first id its rows can have, so a row
  that begins one has to use it up.
- **The order of events.** `app_chats.told` is the `seq` of the topic's first `chat` event. A reader with topics
  leaves out a `message` event with a lower `seq` whose row is in that topic now, also when the row was in another
  topic before. The row always has a later event, because getting a topic is a change of it.
- **Deleting.** One transaction on the `FULL` connection sets `chat`, `topic` and `talk` of the rows to 0, which no
  query shows, nor finds by a reference, deletes the talks, marks the topic and writes the event. So the rows are
  gone from both places at once.
  They are then removed in batches of 1000, each with its files in one transaction, by the request and, after a stop
  or an error, by the hourly job, whatever `conversations.keep` says. The `app_chats` row stays without its title,
  because events name it.
- **`gone` isn't stored.** A reader with topics that meets a `message` event whose row is missing or has `chat` 0, and
  whose id is above `removed_to`, gets it instead, once for each row in a page of events.
- **Deliveries of deleted rows** are noted in `app_dropped`. [A start](#after-a-restart) looks for deliveries of the
  last 24 hours that have no row and would store them again. The notes go after 7 days, which leaves room for a clock
  that was changed.
- **Jobs asked in a deleted topic** are at home in the Quick Chat from then on.
- **The one left alone for longest** is the topic with the lowest of: the newest `message` row it shows, and
  `touched`, the newest row id of the operator when the topic was made, archived or brought back. Both are ids, so a
  clock that was set wrong changes nothing.
- **Counts** are asked for by partial indexes that hold the rows' `topic`, so that a chat's `unread` reads only what
  is after its marker.

**The migration** adds columns, tables and indexes. Every row there is keeps its id and is in no talk and no topic.
**The way back** deletes the rows with a `chat` other than 1 with their events, marks the files that only they named
as gone, and keeps the Quick Chat whole.

*Rejected:* a chat for each talk from its first message on, with the Quick Chat as a view of them (thousands of chats
for small talk, and everything translated for an app without topics); copies of the rows in the topic (two ids for one
message, two unrelated counts, and the copies stand after what was said later).

### A send is stored once

In one transaction: look the client id up in `app_sends` and answer from it if it is there; else check that the setup
still has the operator and the app's source, check the file,
insert the row, attach the file, store the answer and the event. Two overlapping repeats run one after the other, and
the second finds the first.

`app_sends` is never pruned: about 200 bytes a send. When the message goes, its stored answer loses the file's name
and waveform.

**Durability.** The app deletes its pending copy once it has the answer, so a stored send must survive a power cut.
The database's connections use `synchronous=NORMAL`, which can lose the last commits then. So **accepting a send or an
upload uses a connection of its own with `synchronous=FULL`**: a second go-x `sqlitedb.Open` of the same file with
`WithSynchronous`.

- That is enough. The setting belongs to the connection. In WAL mode a `FULL` commit flushes the log file, and with it
  every commit that came before, whichever connection made it.
- It is safe beside the other writer: SQLite lets one write at a time, and both connections wait and retry when busy.
  A transaction on one must never wait for the other, so sends are accepted outside any other transaction.
- Files are flushed to disk, with their folder, before their record is inserted.
- What the other connection loses in a power cut comes again: an answer that was lost leaves its row unfinished, so
  the Front gets it once more, and a cursor that was lost with it is then `cursor_unknown` ([but see](#known-limits)).

*Rejected:* `FULL` for all. It is one line less code, but each batch of trace items and each change of a brain session
would wait for the disk, for a promise only the app's sends make.

*Rejected:* go-x's `Idempotency-Key` support (keeps keys for a day, and refuses a repeat with another body).

## From a send to an answer

One dispatcher per operator takes the operator's queued rows, **in each chat in order of id**, and gives them to
`live.Manager` one turn at a time: of the chats' oldest rows the first that is ready. A group is one message to the Front: the caption, and one line per file as in the web chat. A voice
message is transcribed at once, beside at most one other of the operator's, but keeps its place in the queue. The whole
server decodes at most two at a time, and a decoded one is at most 10 minutes long, as its packets announce before
anything is decoded. All of a transcript has 2 minutes, also with a provider that doesn't heed being cut. A file that
can't be read just now (the store is missing) is tried again. A stop leaves the row `pending`, and the next start
transcribes it. A transcript that was made is written until that works and isn't asked for again.

The time of a message for the Front (`front.Msg.At`) is the row's `written`, the earlier time of
[When it was written](#when-it-was-written); for a group, the earliest of its rows. It is the same each time the row is
given.

```
stored (queued) → [transcribed] → taken → done
                       └────────────┴──→ failed
```

- **taken** is written when the Front's turn begins, seen from the `front.turn` item of the same span as the
  message's `operator.message` item, and moves `taken_up_to`. So the "taken in" moment exists. The items come
  through a queue and can be late, so a state only ever moves forward. An `operator.message` item without that
  `front.turn` is a turn that never began and doesn't count.
- **A delivery** for channel `ios` inserts its rows and ends the progress in one transaction. Text with several files
  becomes several rows in one group; a text over 16,000 code points is cut into messages before that, always at the
  same places, so that the rows can be matched after a restart; spoken words are encoded first. It succeeds whether or
  not a stream is open, so there is no "undeliverable" and no redirect. One that can't be stored (a full disk) is
  tried again every minute, by the step that [closes gaps after a restart](#after-a-restart). News is delivered in the
  assistant's own loop, which a setup change waits for. So a delivery waits 5 seconds at most for the database before it
  is left to that step, and it asks the live assistants nothing: the Front says on it whether its words are spoken.
- **done** is written when `live.Manager.Message` returns, not with the first delivery: a turn can answer with a
  `reply` and several `send`s, and hands its tasks to the brain in between.
- **A turn that says nothing** ends in `done` without a message, also when a kill came before `done`.
- **A turn that failed by itself** answers with the line the Front has for it, which is a delivery like any other. If
  not even that came, the row is `failed` and a system row says "That did not reach the assistant."
- **An answer that couldn't be written** (step 4 [below](#after-a-restart)) isn't delivered anywhere and gives the brain
  no task yet. The gateway tries the write every minute, and then sends all of it, what goes to Telegram included. The
  operator's next turn, on any channel, waits for this one, so the turn itself waits 5 seconds at most for the write (a
  database another process has locked, say); what isn't written by then is left to the gateway. A task given again
  after a restart holds the turn no longer than that either.
- **A turn cut from outside doesn't fail the row.** A turn ended by a stop, and whatever `live` returns because the
  assistant isn't there (`Unavailable` at a stop, `NotFound` when the operator has none), leave the row as it is and
  don't count as a try. It is given again, before any later row, at the next start or once the assistants are back.
  The same goes for a brain note.
- **A setup change** replaces the assistants. `live` lets what is said meanwhile wait for the new one, so the row just
  waits in its turn, and its progress says `waiting`.
- **A reply** to a row that carried no note reaches the Front as `reply="unknown"` with the beginning of that row's text
  as `reply_text`; without the text when the row is gone.
- **A voice message without `ios_client_voice`** in the setup: its transcript goes to the Front on `ios_client`, and the
  answer is a text.
- **The assistant isn't running** (its setup is broken): messages stay queued for up to 24 hours, then fail.

**Starting the assistants.** With Telegram off, wisp starts them only at the first web chat message. A job asked in
the app must go on after a restart without that. So `wisp serve` calls `live.Manager.Ensure` at its start, once the
gateways are registered, **when `ios_client` is in the setup and the log has a message sent from the app**. Otherwise
the first send does it, and a setup where nobody uses the app starts as before. Reads never start anything.

### After a restart

The log is the app's inbox, so `live`'s own resume skips messages of channels whose gateway keeps one. (It looks back
only 15 minutes, and an app's message may be older.)

**What is written, in this order:**

1. The send: the row, its answer and event, flushed to disk.
2. The transcript of a voice message.
3. The try is counted on the row, and the Front gets the message. A try that a stop or a missing assistant ends is
   taken back.
4. The turn's answer: its `front.block` items, and the `runtime.guard` item for files left over from a spoken answer.
   Two things change here. They are written **in one transaction** (today each has its own, so a kill can keep half an
   answer), and each one that is a delivery, on any channel, carries its number in the turn, `n`.
5. The [homes](#answers-stay-in-the-app) of the jobs, then the tasks go to the brain, which saves its sessions shortly
   after.
6. The rows of each delivery, one transaction per delivery, under (turn, `n`). Before the first, the gateway waits
   until the items are written (`Flush`): **no row exists without the whole answer it came from.** `Flush` returns
   also when a write failed (it is only logged), so the write of a whole answer reports its error, and the gateway
   then waits and tries again.
7. `done`.

**While the assistant has no brain** ([brain.md](brain.md), "When the brain can't start"), messages go on being
answered. The tasks of earlier turns that the brain may not have, and the reports that a question has arrived in the
app, are kept and given once it is there; after another restart the tasks are found in the items again, as far back
as below.

**At the start,** after the items are flushed and before the app gets anything new, the dispatcher closes the gaps of
the last 24 hours (less, if `conversations.keep` is shorter: an older row was removed on purpose; a message that is
still there and had its turn gets no second one all the same, and the tasks of that turn are given however short
`keep` is: a job the operator was promised runs):

- **Deliveries:** each one in the items for channel `ios` that has no rows is stored, with its files: answers to
  messages **and to notes**, blocks and leftover files. A spoken one is encoded again, or becomes text. For a
  question, the brain is told that the app has it only now, before it gets any words from the app: a yes written before
  that doesn't count. The same holds for a question whose row could not be written at first and waited for its next try,
  and for one that is still open and whose row is there already: a stop may have come before the brain was told. So it
  is for the note that says that a question is still open: the brain learns that it arrived.
  An operator who never sent anything from the app gets the deliveries too, without that starting the assistants,
  unless a question is among them.
- **Tasks:** each `task` block for an app message, or for a note of a job with a home, is given to the brain, unless
  the brain has it: its stored session holds a wake for that message or note, or a `brain.turn` began for one. A new job
  counts as had only when it has a session, or was dropped. Nor is
  one given that the brain dropped (`brain.dropped`): when a follow-up's job can't start, the operator is told that it
  stopped, and a restart must not do behind their back what they were told was not done. It carries the original words
  and their time (`written`), never "now".
- **Rows** that aren't `done` or `failed`: see the table.

Only what is for the app is closed: a delivery of the same turn to Telegram that the stop cut isn't made again.
A message that had its turn is `done` and not `failed`, however old it is and also when the turn said nothing: its answer
is looked for without the 24 hours, and what is missing of it is stored. Its tasks keep to them.

A clean stop leaves the same states, and they are treated the same.

| Killed after step | At the next start |
|---|---|
| 1 or 2 | `queued`: transcribed if needed, and given to the Front |
| 3, no block names the message | Given again, three times at most, then `failed` with a system row |
| 4 or 5 | No second turn: the deliveries are stored and the tasks given, as above. Then `done` |
| 6, between two deliveries | The missing ones are stored, the others found by (turn, `n`). Then `done` |
| 6, a file written but not its row | The same. The unused file is [swept](#retention) |
| Before 4, older than 24 hours | `failed`, with a system row |
| 4 to 6, older than 24 hours | The missing deliveries are stored, tasks older than that aren't given. Then `done` |

**A job's answer** has no row before step 6, only items. The brain writes its `brain.note` when it says it, so a note
that was waiting for a Front turn isn't lost either:

| Killed | At the next start |
|---|---|
| Before a block names the note | `live`'s resume gives it to the Front again. It looks back 15 minutes, too little here: a note of a job with a home counts for 24 hours. After the third try its text is stored as it is, as the Front's own fallback does. A question, and the note that says it is still open, isn't given again after its `Expires` or its `brain.ask_end`, whether its job has a home or not: the job's next note says what happened |
| After | The deliveries and tasks are closed as above |

A power cut can also take the last commits of the database, always the newest first. So it leaves one of the states
above, never a row without the items before it.

A delivery for a message or note that has rows from *another* turn is dropped, with an item saying so. By the rules
above that can't happen; it guards against an answer shown twice. The drop is noted in `app_dropped` in the same
transaction, so that it isn't stored when those rows are deleted later.

### What the Front is told

One session hears every chat, and can be replaced while a talk goes on. So a message can bring what was said before in
its chat (`internal/front/context.go`), in front of the message, which itself names its topic:

```text
<topic title="A shed for the garden" jobs="t3: Price the timber for a shed of 2 by 3 metres" note="A talk the operator keeps apart from the others. Its end, for context only: it has been answered.">
<line by="operator" at="Wed 2 Jan 10:00">How much timber do I need?</line>
<line by="you" at="Wed 2 Jan 10:02">About 40 metres.</line>
</topic>
<msg id="m12" source="ios_client" topic="A shed for the garden" at="09:12:40">and the roof?</msg>
```

| Message | Brings |
|---|---|
| In a topic | `<topic>`: its last 12 messages, each cut to 300 code points, 4000 in all, and up to 3 of the latest jobs asked there that the brain still has, in `jobs`. Of the small things the note says that they are several talks |
| In the running talk | `<talk>`: the same of this talk |
| The first of a new talk | `<earlier>`: the last 6 messages of the talk before, 1500 code points in all, when that ended less than 24 hours ago |

`jobs` has the newest first, apart by `; `: each job's short id, which a `task` can name, then `: ` and the first 60
code points of its task on one line, cut at a word, with every `;` as a `,`. A job without a task has its id only.

Each only when this session hasn't had that topic or talk, or 20 other messages came since. A topic that has nothing
but the talk it was made of counts as had when that talk is. A turn given again to a fresh
session is rendered again. It is read from the log each time and stored nowhere; when that takes over 5 seconds, the
message goes without. All of it is escaped like a message's text, and only `<msg>` answers a question.

**The items that say what the brain has** (`brain.wake`, `brain.turn`, `brain.dropped`, `brain.unrouted`) are kept in
memory when their write fails, 256 at most, and tried again: after the next write that succeeds, every 5 seconds while
nothing else is written, and once more at a stop. Nothing waits for them but a task given again, which is tried later
while one is missing. Other single items are tried once.

**What can still happen:** a kill in the moment between a brain turn's start and the writing of its item gives the
brain that task twice. So does a restart when that item could not be written until then: wisp was killed or stopped
with the database still locked or its disk full, or more than 256 waited (the oldest are lost). The app still shows one
answer to the message. And a call that the kill cut isn't made again.

### Answers stay in the app

**Today a brain job's answer wouldn't reach the app.** A note's target is picked by the Front model
(`routing: declared`, the default) or by `note_routes` (`implied`), and nothing ties it to where the job was asked. A
reply can be sent elsewhere in `declared` too. The other way round, a delivery to the app always succeeds, also when
no phone has ever signed in: news sent there by the Front's choice would be stored and never seen.

So a message can have a **home**: the source and chat it came from. The Front asks its gateway for the home of what it
answers. A guard then sets the target, after all other guards and for leftover files too:

| Answer to | Goes to |
|---|---|
| A message or note with a home | The home, in the same form (text or voice). "Do not disturb" makes a spoken answer to a note a text in the app, not a Telegram message |
| A note without a home: everything proactive, jobs asked elsewhere | Where today's routing says, but **never the app**: `quiet_to` instead. Only a setup that itself names an app source, in `quiet_to` or in the note route that matched, sends it there. The app shows it all the same, see [Rows from other channels](#rows-from-other-channels) |
| A message from another channel | As today, but a `send` to the app goes to the text companion of the message's source |

Exceptions for what has a home:
- **Calls** aren't moved, unless they ask a question (see below): the operator may have asked to be called. When a call
  can't be made, its text is stored in the app, not sent to the call's companion.
- **"Send it to my Telegram":** a `send` to Telegram stays there when it comes beside a `reply` and the operator's
  message has the word "Telegram". Both the model and the operator's own words must say so, and the reply is in the app
  in any case, so a wrong guess loses nothing. The word counts anywhere in the message, in "not on Telegram" too.
  **A known limit:** it works for the answer to that message, not for a
  job's later answer, which comes in the app.

**Questions that expire.** A job's question goes to its home and nowhere else, not in a call either, and so does the note
that says that it is still open. This is for **every note of the kind `ask`**, one about a permission request included.
The brain gives each one an `Expires`, by its urgency (`ask_wait`: 10 minutes, 30 minutes or 24 hours) or its
`wait_minutes`. **The app can't notify yet, so a question can run out unseen while the app is closed.** Then what
happens is what happens whenever nobody answers:

| Question | When nobody answers |
|---|---|
| About a worker's permission request (`permissions`) | The request is denied |
| With a `default` | The job goes with the default |
| Without one, a worker's own question that the job passes on included | The job drops what needed the answer |

What the Front asks back by itself ("Which one do you mean?") is a reply, not a note: nothing expires, and it stays in
the app. The job's other notes (`tell`, `hold`, `call`) have no deadline and follow the table above.

- **Jobs asked elsewhere** ask where a note without a home goes: Telegram as a rule, the web chat when Telegram is away,
  or a call if the Front chose to call.
- **Asked in two places before an update.** Versions up to 0.2.0 asked a question of the app's jobs outside the app as
  well. One that was open at the update can still be answered in either place, and is then closed for both: the brain has
  one open question per job, and the first words written after it was shown *there*, where they are written, answer it.
  The other copy stays as it is, since nothing edits a message on Telegram. An answer given there afterwards reaches the
  job as further words of the operator. It can't answer the closed question again; for a permission request the brain's
  own rules for a later "no" hold ([brain.md](brain.md)).
- **Shown there:** the brain keeps a time for each place that has the question. Words count from then on, if they are
  no reply. Without a time they count for nothing: the question stays open, and the job is told that they don't answer
  it, but that a "no" in them counts. The operator is told as well, by a note that names the question and says how to
  answer it ([brain.md](brain.md)), once for each question and place. That note goes to the job's home. When they wrote
  outside the app, their words took the job there (below), and so the note goes there. A reply that names the question
  or that note always counts, as it proves that they saw it. A question is shown

  | Place | When |
  |---|---|
  | The app, text and voice messages | Its row is stored. That of a voice message comes once its audio is made, up to 2 minutes after the Front asked |
  | Telegram, text and voice notes | Telegram has confirmed every message the text went out in. One that is queued, or that it later reports as not sent, is not shown |
  | A call | All of it has been played. What the operator cuts by speaking, or the end of the call cuts, is not shown |
  | The web chat | It is in the chat, also when it was meant for Telegram and Telegram is away |

  In a call that nobody answers only the text that follows it is shown, on Telegram once that is confirmed. A call is a
  place of its own: a question asked in it isn't in the chat. The times are the server's. A phone that is offline doesn't
  have what is stored or confirmed yet; nobody can tell that.
- **This holds for every question of an operator who ever sent a message from the app,** wherever it was asked: an older
  question of another job may still look open in another place. The sign is their row in `app_sends`, which is kept for good
  and written with the first message, so it is right after a restart, after retention, and for that message itself. If
  it can't be read, the rule holds. The app in the setup is no sign, as the default setup has it.
  **The cost:** such an operator can't answer a question asked on Telegram with a plain "yes" in the web chat or in a
  call any more. For an operator who never used the app nothing changes: words from any channel answer.
- **A question that is in the app because the setup names it for news** also counts as shown once its row is stored.
- **After a stop** a time is there or missing, never too early. A missing one comes back for the app at the start. For
  Telegram it doesn't: there the question then takes a reply, if Telegram had confirmed it before the stop
  ([gateways.md](gateways.md)), and otherwise it runs out. While a setup change
  replaces the assistant, a question that arrives is told to the old brain, which saves it for the new one, and to the new one
  once it runs. Only what arrives between the two is lost in the same way.
- **A message of the app whose `reply_to` names a question that isn't the open one answers no question.** The task
  carries that to the brain. So a "yes" to an old question can't allow what the next one asks.
  The rule and its check are the brain's, the same for Telegram ([brain.md](brain.md)): the gateway only sets
  `front.Msg.ReplyTo`, **for every message with a `reply_to`**. It is the brain's id of the note that the named row
  carried (the row's `re`), or, when it carried none or is gone, any other text that isn't empty. A reply that answers no
  question also takes back a yes that the job hasn't used yet.
- **Not answered:** what the job then says goes to its home too.

**A job's home** is a row of `app_jobs`, written *before* the brain gets the task, on every task the Front hands over:
- a message of the app sets the job's home to its chat, also when the job was begun elsewhere;
- a message from another source removes it: the answer goes where today's routing says. Except when it answers a
  question that a version up to 0.2.0 asked in both places: then the home stays. `asked_out` is the id of that
  question's row. No new question sets it. It stays while the question is open, whatever the operator writes, as their
  words may have left it open. Once
  it ran out or was closed, the next words from elsewhere take the job there. A reply counts as the answer only when it
  names that question's note or the note that says that it is still open (that one's `Reminds`), words without a reply
  always. This is decided once for a message and a job, also when the
  assistant makes several tasks of it. So a job of the app that the operator writes to from Telegram moves there, with its
  open question's "still open" note. Words that are not the operator's own, forwarded ones and those of an account that
  isn't linked to them, move no job;
- a task for a note leaves its job's home as it is, `asked_out` too, and a *new* job begun for that note inherits it.

If the home can't be written, the task of a message of the app waits and is tried again, as an answer that can't be
stored is. A task from any other channel goes to the brain all the same, and the failure is among the turn's problems: the
job's answers then go to the home it had before. If a home can't be read within 5 seconds, that note goes where one
without a home goes.

**After a restart** the job's home is read from `app_jobs`, as is everything else; nothing about it is only in memory.
The job's own session is saved after it, so in a power cut the home is never lost while the job survives.

**When the home can't be used:**

| Case | Then |
|---|---|
| The setup has no `ios_client` any more | The home counts for nothing: answers of its jobs follow today's routing, so they aren't lost. The rows stay, and the home counts again if the source comes back |
| The topic was deleted | The answer is stored in the Quick Chat, in no topic |
| Only `ios_client_voice` is missing | The answer is a text on `ios_client` |
| The message that asked was removed by retention | The answer is still stored in its chat. Its `reply_to` names a row that is gone: the app shows it without a quote |
| The token was revoked, or no phone is signed in | The answer is stored, and read at the next sign-in |

`app_jobs` rows are small and kept for good, since a finished job can be taken up again. They also say which topic an
answer belongs to: the job's `chat`, or the topic of its `talk`.

*Rejected:* a rule in the prompt (the answer would sometimes go missing), and no homes at all now that the app shows
what goes to Telegram: the answer to a question asked in the app would be sent to Telegram, count as unread nowhere, and
be lost to the app's progress.

### Rows from other channels

**A follower per operator reads the items** that the assistant and the gateways write anyway, and makes rows of them. It
is not in the way of a message: Telegram and the web chat don't call it, don't wait for it and don't know whether it
works. For that its transactions are short, take a bounded number of items each and do no file or picture work: all
writes but the accepting of sends and uploads share one database connection, which the writing of items waits for too.

| Item | Becomes |
|---|---|
| `operator.message` of a source that isn't live | The operator's rows. The item gets two new fields, filled from `front.Msg` by both gateways: `said` (the words without the lines that name files) and `files` |
| `front.block` that is a delivery, and `runtime.guard` for leftover files, to a source that isn't live | The assistant's rows, made by the same code as the app's own deliveries, words without their audio tags |
| `telegram.message`, out, of a voice note | The `file` of the row with the same turn and `n`. New in the item: `attachment` and `n` |
| `telegram.unheard` (new): a voice note that gave no words (speech to text off or failing, it can't be opened, or no words in it), with the reason, the line that was sent, and the file when there is one | The `failed` row and its system row |
| `gateway.untaken` (new): a message that no assistant took, written by the Telegram gateway and the web chat where they tell the operator so, with the words, the files and that line | The `failed` row and its system row. Nothing when the message has its row already |
| `telegram.call` with the state `ended` | The call's line |
| `gateway.companion` (new): a call's text that was sent to the chat instead, written by `live` and by the gateway's ring timeout. | The assistant's row |

- **Which items:** those of the live assistants, not the playground's. Only the `playground` flag of an item's
  conversation tells them apart, and the conversation is written through another queue than the item. **An item whose
  conversation isn't stored yet is left, and the position stays before it, until it is.** Two things keep that short.
  The follower sees the live assistants' items on their way and remembers their conversations, so it waits only for one
  from before a restart or of the playground. And a conversation whose write failed never comes: after a minute its
  items count as the playground's when a message in it has a playground id (`pg-…`), else as live. An item that names
  no conversation (a gateway's, or news that belongs to no job) counts as live. The source's channel comes from the setup:
  `ios` and `api` are skipped, and so are a delivery or a `gateway.companion` marked `copy` and a source the setup no
  longer has. So what the
  app stores itself never comes a second time, and a delivery that went to the web chat or a companion instead is
  still one block, one row. `via` is the channel of the source it was meant for; one meant for the desktop, which has
  no gateway, is `web`.
- **Only a tried delivery is a row,** whether or not it arrived. An answer that Telegram refused is then at least in the
  app.
- **The position** (`followed`) is the newest item that was read, saved in the transaction that stores the rows. The
  follower is woken after items were written, and looks every minute in any case. Items are numbered before they are
  queued, so one can be written just after a later one: each read begins 10 minutes before the position or before now,
  whichever is earlier (a clock that was ahead leaves the position ahead), but never before `follow_from`. "Now" is
  the time of the last read, counted on by a clock that nobody sets, so a clock set back hides nothing. Some items are
  written much later, when the database refused them at first: a read then begins at the first of them, and the first
  read after a start goes back 24 hours. With `conversations.keep` set, it goes back past the position no further than
  `keep`, or rows that were removed would come again. What already
  has its rows is skipped: a delivery by (turn, `n`, `part`), a message by its `ref` and `written`, however old the row
  is, the rest by the item's id. For a message, times up to a minute apart are the same one: the gateway gives
  Telegram's time, or its own when Telegram's is ahead, which differs from one try to the next. A message given again
  keeps both: one given to the Front again after a restart, and
  one the gateway takes in again. This holds for `telegram.unheard` and `gateway.untaken` too: they carry the message's
  id and time and are recognised by them, like `operator.message`. When a later try does find words, or an assistant
  takes the message, its items update that row.
- **Order:** rows are stored in the order of the items. Rows of the app come in between as they arrive.
- **`taken_up_to`** never passes a row of the app that is still `queued`, so a message taken on Telegram can't check one
  that waits. It moves on over both once that one is taken.

**Voice notes on Telegram.** The gateway has the audio in its hands both ways, and saves it as an attachment for the
log: the operator's after decoding it, before the assistant gets the words; the assistant's after it was sent. The
waveform is Telegram's, if it has 63 bytes. It does so only for an operator whose log is open, and only with 1 GiB
free. If saving fails or takes more than 10 seconds, that is logged and the message goes on without it. The follower
gives the assistant's row its `file` once both are there, whichever of the two items came first. This changes the rule in
[voice.md](voice.md) for these operators; the audio of calls is still not kept.

**What can go wrong:**

| Case | Then |
|---|---|
| The log can't be written (a full disk, a bug) | Only the follower stops, is a problem on the Health page (`app_log.other_channels`), and tries again every minute from its position. Telegram and the web chat go on |
| The log of one operator can't be written | The same, for that operator alone: the others' rows go on as usual |
| The database hangs, as on a lock another process holds | The Health page says so once a pass over the items has run for 30 seconds. Telegram is answered all the same |
| wisp is killed after the item, before the row | The next start goes on from the position |
| Killed after Telegram handed over a message, before its item was written | The gateway takes the message in again ([gateways.md](gateways.md#over-a-restart)), and its item gives the row |
| Killed after an answer was sent, before its item was written | The assistant answers again, as today. The app shows the second answer. If a web chat message's item was lost, the message is lost to the app too, as it is to the console |
| An item's data can't be read | It is logged and skipped, and has no row |
| The items were pruned before they were read | Their rows are missing. `keep` is at least an hour, so the log must have been broken for that long |

**When it begins.** The first snapshot of an operator opens the log: it sets `opened_at`, and `follow_from` and
`followed` to the newest item, or to the time now when there is none or a clock was ahead when it was made. For a log
opened before this was built, the first start with it sets the two to the time of that start. So
nothing is copied, and no voice note kept, for an operator who never used the app. Without `ios_client` in the setup
the follower stands still, and goes on from its position when the source is back.

**Earlier messages aren't brought in.** The items have the words of both sides for as long as `keep` allows, and most
files. But the operator's voice notes were never kept, the assistant's only as the voice's own recordings, and files are
named only inside the text. Above all, the rows would need ids and times before those the log has already given, and
[neither goes back](#ids-and-time). Telegram and the console still have it all.

*Rejected:*
- calls from the gateways to the log: a slow or broken log would hold up a message, and a kill between the two would
  lose the row;
- showing a Telegram message as soon as it arrives, before the assistant begins with it: it would need states, repeats
  and failures of its own, for a wait of seconds;
- the words of calls as rows: a call is many short scraps. Milestone 3 decides how a call looks in the app, and that can
  then hold for Telegram's too;
- counting these rows as unread: Telegram has already notified, and the badge would call for reading twice.

### Inner rows

**Written to the log, from the items.** The [follower](#rows-from-other-channels) that makes the rows of other
channels makes these too, in one pass and in the order of the items. So nobody who runs a job or tells its news writes
to the log, and none of them knows whether it works.

| Item | Becomes |
|---|---|
| `front.block` of the kind `task` | `task` |
| `brain.note`, the brain's own (the Front writes one of the same type for each note it was given, which is skipped) | `brain_reply` |
| `brain.advice` with `withdrawn` | `note.withdrawn` on those rows |
| `brain.session` | `session_start` |
| `brain.wake`, `brain.turn`, `brain.paused` (new), `brain.restored`, `brain.end` | `state` and `waits_for` of `session_start`, see [below](#what-sets-a-state). `brain.restored` also ends the `worker` rows of those it names in `workers` |
| `brain.turn_end` | Its duration, added to `active_ms` |
| `brain.end` | `session_end` |
| `brain.tool_call` | `tool_call` |
| `brain.worker` | `worker`: `started` makes the row, the rest change it, see [below](#what-sets-a-state) |

**What the items don't say today,** and the smallest change that gives it:

| Missing | Change |
|---|---|
| **A tool call when it ends.** The engine returns all calls of a turn with its result, and the supervisor writes them then: after the turn's notes, all with one time, and a kill loses them all | `brain.Conversation.Turn` gets a function that it calls with each call as its result arrives, and the supervisor writes the item there. At the turn's end it writes only the calls without a result. The number of items stays the same |
| Whether a call without output had ended | `unfinished` in `brain.ToolCall` |
| **A session that rests.** A turn's end is an item, what the session then waits for isn't | `brain.paused` with `waits_for`. `Supervisor.run` writes it where it stops with nothing queued, unless the session is done or wisp is closing. So it also comes after a start that failed, where no turn ran, with `retry` |
| **What a session waits for after a restart.** `brain.restored` has its state only | `waits_for` in `brain.restored`, by the same function. The item is written once the session has its holds, its question and its retry back; the retry is set after it today |
| How long a job worked, and how many calls and workers it had. `brain.end` has the turns and the cost | Nothing in the brain: the log counts them as it makes the rows |
| **A worker that goes on.** There is an event when a turn ends and when it waits on a dialog, none when it works again | The worker event `working`, when the phase becomes working after another. It wakes nobody and is an item only: `pulsefeed.FromItem` leaves it out, so there is no `worker.working` on Pulse |
| **What a worker's other permission requests ask.** Each item names its own request only, so when the oldest is decided nothing says what the next one wants | `pending` in every `brain.worker` item: `id` and `summary` of each open request, oldest first, from `worker.Info.Pending`. Left out when there is none. Pulse doesn't get it: `FromItem` picks its fields by name |
| The end of a worker that a stop of wisp or a setup change ended. The brain no longer listens then | Nothing: the next assistant's `brain.restored` names it in `workers`, and it is also found [at the next start](#at-a-start) |
| Where a task was said | `source` in the data of the `task` block's item: the message's |

**Storage.** `app_messages` gets `job` and `inner`, the JSON of the kind's own object. `ref` is the item's id, for a
`brain_reply` the note's (`ID` in the item, which is what `brain.advice` names in `withdrawn`), for a worker the
worker's. `inner` can also hold what the app isn't sent: `result`, that a worker has reported one. Rows are looked up by
`ref` together with their kind, and the lookups of the chat's rows get `kind = 'message'`. A new table, with
`inner_from` on `app_operators`, holds what outlives the rows:

| Table | Holds | Key |
|---|---|---|
| `app_threads` | A job with inner rows: its `via`, the id of its `session_start` row, `started_at`, and the counts `tools`, `workers`, `active_ms`. Kept for good, like `app_jobs` | operator, thread |

- **Once per item:** the rows, the counts and the position are stored in one transaction, and an item whose `ref` has
  a row is skipped, so that reading items again, which the follower does by design, counts nothing twice.
  `brain.turn_end` has no row: `app_threads` keeps the id of the last one it counted. In the same way a session's and a
  worker's row keep the `ts` and id of the newest item that changed them (a column `changed_by`), and one that is older
  by `ts`, then id, changes nothing. The id alone wouldn't do: a `brain.turn` gets its id before its process starts, so a
  wake that comes during the start has a newer one, and the row would say `queued` for the whole turn. A change never
  brings back a row that retention has removed.
- **Only known jobs:** items of a thread that isn't in `app_threads` are skipped. A `task` or a `brain.session` puts
  it there. That leaves out what was asked through the channel `api`: its task block says so, and a `brain.session`
  with the origin `front` and no task row before it is skipped with it. The playground is told apart as for other
  channels.
- **A task that comes late:** the Front's items can be written after the job's `brain.session`, when their first try
  failed. An item that is skipped because its job isn't known is therefore not noted as done (`reading.seen`). The late
  task makes the follower read again from the task on, as late items do today, and in the order of their ids the job's
  items then follow it and get their rows.
- **A live source counts,** unlike for other channels: a job asked in a call has rows, though the call's words have none.
- **The output stays in the item.** The row says that there is one, and [the details](#a-calls-details) read it by
  `ref` and the operator. An item is deleted no earlier than the row that was made of it: both go by
  `conversations.keep`, and a conversation counts from its end. If it is missing all the same (restored or repaired by
  hand), the answer is 410 `output_gone`.

**When it begins.** The first history or stream request with `inner=true` sets `inner_from` to the time now. Items
before it give no inner rows. So an operator who never looks costs nothing, and the 24 hours a start reads again can't
put old calls below newer messages. It isn't taken back: rows go on when nobody looks.
Part 13 needs the same for workers, or its first start would give those of the last 24 hours rows below newer messages:
its migration sets `workers_from` to `followed`, and older `brain.worker` items give no rows.

**Order.** The items' order gives it: a call's item is written when it ends, the note after it, and the Front's block
after that. For rows of other channels that is all, as one follower makes them. The app's own answers are stored by
the gateway. So a delivery that answers a note first has the follower read up to now, and waits for that 1 second at
most, within the 5 seconds it has for the database; it doesn't wait at all while the follower is failing. The answer
to the operator's own message waits for nothing.

**They can't lose or slow a chat message:**
- **Nothing on a message's way writes them,** and only the second above waits for them.
- **A broken inner row doesn't stop the chat's rows** that the same follower makes. When a transaction fails, and not
  because the database is locked or full, it is tried again at once without its inner rows. If that works, those are
  left out for good: `inner_from` moves past them, or the next start would read them again. It is logged and shown on
  the Health page (`app_log.inner`) for 24 hours or until the next start. In every other case the follower waits and
  tries again as today, inner rows included.
- **A locked database** delays them like the other rows: the position hasn't moved, so nothing is lost. An item whose
  own write failed is lost, as today for the console: never a message, but a tool call that is missing, or a change of
  state. A row whose change was lost is right again with the job's next item, or [at the next start](#at-a-start).
- **A kill** between item and row is closed at the next start, from the position. A kill during a turn loses the calls
  that hadn't ended. A session left `working` becomes `waiting` with `brain.restored`, when its assistant starts, and
  `queued` right after it when its turn is given again.

**What it costs.** Each inner row is two inserts (row and event), a rewrite an update and an insert, all on the
ordinary connection (`synchronous=NORMAL`): none of them waits for the disk. A job with 3 turns, 30 calls, 2 notes and
a worker that changes 8 times:

| | Count |
|---|---|
| Items, as today, one transaction each | about 60, and 11 for the new kinds |
| New rows | 36: 1 task, 2 replies, 2 of the session, 30 calls, 1 worker |
| Rewrites | about 15 |
| Events | about 51 |
| Transactions for them | at most one per half second, 51 at the very worst |

- **Coalescing:** an inner item wakes the follower after half a second, an item of the chat at once, and one pass
  takes all there is, 50 items to a transaction. A row that several items of a pass change is written once. That is
  the limit of two changes a second for a worker, and it holds for sessions too.
- **The brain's own saves** stay as many as they were. Every item of a session marks it as changed and wakes the saver,
  but for `brain.tool_call`: nothing that is saved changes with it, and spread over the turn 30 calls meant 30 more
  saves, each a transaction of its own.
- **The `FULL` connection** isn't used, but isn't free of them either: a send that is accepted waits for a transaction
  that runs, and its flush also writes the pages that inner rows left in the log file, about 5 KB each at most for a
  call. Part 12 measures both, with a job writing: the time of a send must not grow by more than 20 ms at the 95th
  percentile.
- **Space:** a call's row is at most about 6 KB, its item up to 64 KB and more today. So the log adds little to what
  is kept.

**Events.** Inner rows have an event type of their own in `app_events`, `inner`, sent as `message`:
- A stream without `inner=true` passes over them without loading a row. Its cursor moves past them.
- A stream with it skips an event when the same page has a later one for the same row.
- **The limit of 100,000 counts the chat's events only,** and 400,000 counts all, so that a busy brain can't expire
  the cursor of a phone that was away a week. Pruning stays oldest first and without gaps.
- **There is no way back to an older build** but the backup from before the update: part 12 changes the database, and an
  older wisp refuses to start with it. Its changelog entry says so under "Upgrading", as 0.2.0's did.

**Pages** without `inner=true` are read with the condition `kind = 'message'` in the query, by a partial index on it,
never by dropping rows afterwards: `limit` and `has_more` are exact and no page is short. The snapshot does the same.

**What is masked** is masked in `internal/iosapp`, with go-x `redact`: a call's `input` and `error` and a worker's
`wants` before they are stored, so the log never has them, and the details' `input` and `output` as they are sent.
Masking comes before cutting, so that a cut can't hide a secret's shape. One cut comes first: the brain keeps 64 KiB
of an output in its item, so an output that was cut there loses its last word, or its last 4 KiB when the word is longer. That is done after the
masking of the whole text, so that no secret is cut in two before it is recognised. A text that is one
JSON value is decoded for its keys; any other is read once for its `"key": value` pairs. A permission's summary is the raw command or
input, already cut at 300 characters by `worker.summarize`: one that ends in `…` is masked as a cut text and loses
its last word, as that may be half a secret. **The items are not masked, today or by this:** the console shows
a tool's input and output as they were, and the input whole, whatever its size.

*Rejected:*
- rows built from the items when they are read: they need ids in the log's sequence, a `rev` and events that a phone
  resumes from. All of that would have to be stored anyway;
- the supervisor writing the log itself: a slow log would hold up a brain turn;
- a log, a sequence and a stream of its own: the app would have to merge two orders, and couldn't tell which call came
  before which message;
- inner rows for everybody, since an app ignores what it doesn't know: 50 rows of a snapshot could then be 48 tool
  calls and 2 messages;
- a history of inner rows alone: the app would match two lists by id to know what it has. A merged page says it by
  itself.

#### What sets a state

A change that leaves the row as it was writes nothing. **A session's,** from the items of its thread:

| Item | `state` |
|---|---|
| `brain.session` | `queued` |
| `brain.wake` | `queued`. While `working`, nothing: the turn goes on. While `ended`, only with the `origin` `front` or `api`, as only a message opens a job again |
| `brain.turn` | `working`, also after `ended` |
| `brain.paused`, `brain.restored` | `waiting`, with `waits_for`. A `brain.restored` whose `state` is `done` changes nothing |
| `brain.end` | `ended`, and the `session_end` row |

A turn's end alone changes nothing: `brain.paused`, `brain.end` or the next `brain.turn` follows. A session that has
more work and waits in line for its next turn says `working` until then. `waits_for` is made from what the session
holds: `worker` (its live workers), `answer` (its question), `timer`, `event` (subscriptions and watches), `retry`
(`retryAt`), each once, and it is left out when it would be empty.

**A worker's,** from `brain.worker`. The first line that fits counts:

| The item | `state` | `waits_for`, `wants` |
|---|---|---|
| any, when the row is over | as it was | |
| `finished` | `finished` when the row has `result`; else `stopped` with the `reason` `stopped`; else `finished` with the `exit_code` 0; else `failed` | |
| any with `pending` | `waiting` | `permission`, the first one's `summary` |
| `started`, `working`, `decided` | `running` | |
| `report` of the kind `question` | `waiting` | `answer`, the question |
| `turn` | `waiting` | as they were when it waits for `answer`, else `brain` |
| `blocked` | `waiting` | `sign_in` when `blocked_on` is `auth`, else `dialog` |
| the rest | as it was | as they were |

Besides, a `report` of the kind `result` or `progress` sets `report`, and `result` with the first. `takeover` sets
`taken_over`, `handback` and the end take it away. `turns` is the item's `turn`.

**A worker that a restored session had** runs no more: `brain.restored` names it in `workers`, after a restart and after
a setup change, which replaces the assistant. Its row, unless it is over, becomes `finished` when it has `result`, else
`stopped`, as [at a start](#at-a-start). Its own `finished`
item, when there is one and it comes first, sets the state instead, and the row then stays.

**An end that no item told**, as when a setup change came between a `worker_stop`, or a job's end, and the item: once a
minute, after a read that took in all items, wisp ends the open `worker` rows whose worker `worker.Manager.Get` no
longer knows, or has had over for a minute, as [at a start](#at-a-start). A worker that ended just now is left for its
item.

#### At a start

A lost item can have been a job's or a worker's last one, and then nothing would ever correct its row:
- the write of `brain.end` failed. The session is done, so no `brain.restored` follows;
- a job ended and wisp stopped before the job's worker had. The session had let go of the worker, so nothing names it.

So each start compares, once per operator, after the first read that took in all items. It looks at the `session_start`
rows that aren't `ended` and the `worker` rows that aren't over, when their `changed_by` is older than this run of wisp:

| Row | Compared with | What it becomes |
|---|---|---|
| `session_start` | The job's session in `brain_sessions` | `done` or `failed` there, or not there at all: `ended`, with a `session_end`. Anything else: nothing, as `brain.restored` comes when the assistant starts |
| `worker` | `worker.Manager.Get` | No worker outlives the wisp that started it, so each is over: `finished` when the row has `result`, else `stopped`. `ended_at` is the manager's, or now when it doesn't know the worker or there is no manager |

- **The sessions are read in `Gateway.Start`,** before an assistant can run and change them. When that fails, no
  session is closed at this start.
- **The `session_end`** has `summary`, `turns` and `cost_usd` from the stored session, if it is there, and the counts
  from `app_threads`. `outcome` isn't stored, so it is left out. The row has no `ref`.
- **It is a transaction of its own.** When it fails it is tried again with the next pass, and holds up no other row.
- **A job that goes on after all** (the operator writes to it) opens again with its `brain.wake`, as after any end.
- A worker that failed, and whose `finished` was lost, says `stopped`.

### The worker's terminal

The route reads the recording the console reads ([brain.md](brain.md#recordings)): `recording.Tail` for a new start,
`recording.Scan` for what was missed, and the `recording.Hub` for what follows, subscribed to before reading. The code
that joins the three is taken out of `workerStream` and used by both routes. The console's keeps its records, the
app's counts bytes.

- **A position** is the number of bytes in the output records before it, as `TailResult.Skipped` counts. A tail begins
  at a character and outside an escape sequence.
- **Lost records:** a record that a failing disk refused was still sent to live viewers, so its bytes count for them
  and not for the recording. It leaves a hole in the sequence numbers. A `from` behind such a hole can't be matched,
  and the terminal begins anew. A `gap` record without a hole loses no position.
- **A full recording:** its `trunc` record isn't given to live viewers today. `worker.Manager` says whether a
  recording is full, and the stream asks with each heartbeat; a stored one has the record.
- **Reading costs:** a start and a resume decompress the recording from its beginning. At most two do so at a time in
  the whole server; others wait, and get 503 `unavailable` after 10 seconds. That wait comes before the answer's
  headers. After them the comment lines begin at once and go on while the recording is read, before `start`: otherwise
  the app would give up on a very large one after 45 seconds, each time anew.
- **The guard, the write limits and the end** are the event stream's: the same checks of `app:read` and the operator
  every 5 seconds, 30 seconds for a write, 1 second at a stop. The places are counted by the same code, in a
  list of their own.
- **A slow phone** misses records of the hub, and gets them from the recording. When more than 1048576 bytes are
  missing, a new `start` with `reset` comes in the same stream.
- **404 or 410:** the worker is the operator's when `worker.Info.Operator` says so and its thread is in `app_threads`.
  When the worker isn't known any more, its row still tells it from one that never was. A live worker without a
  recording yet isn't gone: the stream waits.

*Rejected:* a WebSocket or a raw body (the event stream's guard, limits and proxy rules are there already, and base64
costs a third of a terminal's few kilobytes); the asciicast file (it holds back split characters and has times instead
of positions); the console's route (its records count in numbers that say nothing about how much is missing, and it
needs an area that opens more).

### Progress

It is kept in memory, one per chat. A message's is worked out from the log (the chat's oldest unanswered row, its
transcript) and from the dispatcher (whether an assistant is there, and whether the message's Front turn has begun,
seen from `operator.message` and `front.turn`). A job's is fed by the items the assistant emits: `brain.wake`,
`brain.turn`, `brain.turn_end`, `brain.turn_failed` (a failed turn or start, and whether it is tried again at once),
`brain.dropped`, `brain.note`, `brain.advice` (withdrawn notes) and the `front.block` items that answer its notes; its
home is read from `app_jobs`. The tap only queues what it saw, so it never slows a turn. A row that ends a progress
takes its id in the transaction that stores it. A progress is opened only for the oldest unanswered row of a chat of the app,
never for a message or job of another channel, and `holds` is off while `waiting` and after 5 minutes.

A stream takes the progress just before each read of the log, and sends it only when that read found nothing new: so
whatever row the progress is about, or was ended by, has been sent. It repeats an open one by its own timer. Nothing
of this writes to the database or waits for a stream.

**Each end must come,** or a bubble stays for ever, and `holds` with it for its 5 minutes:
- a brain turn has a time limit (`turn_timeout`), and so has each request to a speech provider (45 seconds);
- a Front turn has them too (`internal/front/limit.go`): it is cut after 90 seconds of silence from the model (3 minutes
  while a thinking block is open) and after 6 minutes in all, and a start after 2 minutes. Compaction has no exemption.
  A first turn that is cut is sent once more to a fresh session. A start, or a retry of a turn's answer, that is cut
  gets the Front's fallback line at once. **All tries of one turn share 10 minutes,** and ending processes that hang can
  add about half a minute. The time a message waits for another turn comes on top.

**A restart** ends all progress without a word: the streams break with it, and the `ready` of the next stream lists
what is open. What goes on opens anew, from the same facts as the work itself:
- rows given to the Front again: `waiting`, then `thinking`;
- jobs the brain gives their cut or waiting turns again: `handed_over` at their `brain.wake`;
- notes given to the Front again: `note_received`.

A job that was only waiting for a timer or a worker opens nothing, as before the restart.

### Text as it is produced

**Not in milestone 1.** The model's text does arrive in pieces, and the Front already times its first words. But an
answer is checked whole: the blocks are parsed, reviewed for routing and style, sometimes retried or rewritten, and
moved by guards. Text shown early could be withdrawn, or belong to another source. It would take:
- a parser that finds the block for this message while it is written;
- pieces sent as `progress.text`, which is why every progress event is the whole state: a retry simply replaces the
  text;
- a decision that the operator may see words that the checks then change.

The contract needs no change for it. A voice message gains nothing: it is encoded whole.

### Text or voice

The answer goes to the source of the message, so text is answered in text and a voice message with a voice message.
Exceptions, the first three as today:
1. The operator asked for the other form ("send it as a voice message"): the Front marks the reply, or the job, with
   `as`.
2. An answer with files goes in writing; files left over from a spoken one follow as rows of their own.
3. Text to speech is off or fails: the same words come as a text row on `ios_client`.
4. A job's answer while "Do not disturb" is on: text. Otherwise a job asked by voice answers by voice, questions
   included.

A spoken answer also comes as text when it is longer than a row, when the file store is missing or the audio can't be
kept, and when making the audio takes over 2 minutes.

**Making the audio** happens outside `Deliver`, which only queues a spoken delivery, and with no transaction held. The
deliveries of an operator are stored in order, so what follows a spoken answer waits for it. The audio is the voice
line of the words with their audio tags; the row's text is the same words without the tags. A delivery that has its
rows is never made again, and no audio is made for one that another turn has already answered, so an answer comes once,
as voice or as text. A stop while the audio is made stores nothing: the next
start finds the delivery in the items and makes it then, and so what waited behind it, news included. A question counts
as shown from when its row is stored, not from when the Front asked it. Bytes whose row never came are
[swept](#retention).

## Files

They stay in the attachment store (`<data>/attachments/<operator>/<id>`), so the brain's attachment tool reads them
like others. The app's extra data is in `app_files`.

- **Checks:** the type is detected from the bytes, as today. The detected type, never the declared one, decides what a
  browser is shown and what the model gets as an image. The declared type is only returned to the app. The name loses
  folders and control characters; the id in a path must match the alphabet before any file is touched.
- **The name** also loses the line and paragraph separators (U+2028, U+2029) and the bidirectional controls: they
  break a line, or make a name read as another.
- **`detected_mime`** goes by the bytes alone. It is left out where they can't tell the declared type from the one they
  look like: any text under a text type, a zip under an `application/` type, Ogg under `video/ogg` or `audio/opus`,
  WebM under `audio/webm` or Matroska, and an ISO media file (MP4, HEIC) under an `audio/`, `video/`, HEIC or AVIF
  type. Under another type an ISO media file is what its major brand says.
- **Sizes the server reads** are for a JPEG, PNG or GIF, by the header, with a JPEG's orientation tag applied. A WebP,
  and a PNG whose tag turns or mirrors it, gets none.
- **Images from the app are never decoded.** For pictures that don't come from the app (the assistant's, and those from
  other channels), the size is read from the header, and a thumbnail is made only up to 50 megapixels. Until go-x has
  [the thumbnail](#asked-of-go-x), there is none.
- **A file in an answer** that the log has no record of gets one in the transaction that stores its row. A file a worker
  made is the assistant's, and the bound of a `photo` holds for it; any other was sent by the operator and keeps its
  kind. While the whole store is missing, or when the file is there and can't be read, the record has what the answer
  said of the file (a `photo` becomes a `document`), and nothing is marked `gone`. Only a file that is really not there
  gets a record that says `gone`. When no file should be there yet and the store's marker can't be made, no record is
  stored: the answer comes as text, with a line for each of its files.
- **Storage used up:** the unsent limits above, and uploads stop with 507 when the disk has less than 1 GiB free,
  counting what running uploads reserved as used. An
  upload reserves its `Content-Length` before its body is read, so that parallel ones can't pass a limit together. The
  console's cap on uploads running at once isn't applied to it: these limits take its place.
- **Limits:** the app's upload and download are added to `routeLimits` in `internal/api/limits.go`, with the limits
  the console's have: 21 MiB and 10 minutes for an upload, 10 minutes for a download. The handler checks the exact
  20 MiB, and its 413 has the `code`. Above 21 MiB the outer limit answers first, and its 413 has none today: it gets
  `too_large` too. The stream gets no total time; each write must reach the client within 30 seconds.
- **An answer before the body is read:** Go's server first reads up to 256 KiB that is left of a body. When more is
  left it answers at once, closes its side, and resets the connection half a second later, so a client that is still
  writing can lose the answer. go-x `httpmw.ReadProgress` skips that reading and ends an upload that stalls, here
  after 60 seconds. No setting makes the answer sure to arrive, hence the check route. It runs the same admission code
  as the upload, the header's checks included. It reserves nothing, deletes nothing and isn't audited, and it answers 204
  when an upload could make the room.
- **The upload is streamed to disk,** not read into memory. It is therefore a plain handler and not a Huma operation,
  so it writes its audit event itself.
- **A reverse proxy** must let bodies of 21 MiB through, must not buffer the event stream, and must allow requests
  without a total time limit.

### Retention

The log follows `conversations.keep`: not set, everything stays. Set, the hourly job removes rows older than it
(by `stored_at`), with their files and the operator's voice messages.

- Rows go **oldest first and without gaps**, up to the first one that isn't finished. One `removed` event says up to
  which id, and the app deletes its copies. A large backlog goes in transactions of 1000 rows, each with its event. Rows from other channels go by the same rule and in the same order.
- **Files go with the last row that names them, not by their own age.** A brain note can send any stored file, again
  and again, also one the operator sent. `attachment.Prune` leaves alone what `app_files` has. So a file isn't deleted
  while a message still shows it. The rows, the event and the files' marks change in one transaction, and the bytes are
  deleted after it. What a crash leaves (bytes marked as gone, or a file from an app source without a record) is swept
  once it is an hour old; a voice note kept for the log whose row never came, once it is a day old and the follower has
  read past its time or its operator has left the setup, and in any case after 30 days, once the follower has read the
  operator's items through since the start.
- A file that was pruned between the brain's note and its delivery gives a row with `gone`, not a lost answer.
- **A file missing anyway** (deleted by hand, or a backup without the data folder): the first download marks it
  `gone`, sends every row that names it and answers 410.
- **The whole store missing,** as with an unmounted volume, must not mark everything gone. A marker file `.app` in the
  store's root tells the two apart. wisp creates it only while `app_files` has no file that should be there. If it is
  missing later, downloads, uploads and new sends with a `file` answer 503 `files_missing`, nothing is marked, and the
  Health page names the file. After a restore without the data folder, whoever runs the server accepts the loss by creating the marker by
  hand, see [deployment.md](deployment.md#backup).
- **Topics:** a row is one row in both places, so one `up_to` stays exact. A topic goes with its last row, with a `chat` event after the
  `removed` event. Rows of a deleted topic that wait for their removal don't hold it up.
- **Inner rows** go by the same rule, in the same order, and never hold it up: they are always finished.
  A worker's row goes by when it was started. Recordings go with their conversation in the console, which ends later than the row was stored.
- A conversation in the console ends by its own rules, so it can outlast its rows here for a while. Conversations kept
  for their feedback keep their items, not the app's rows.
- File ids stay in `app_files` for good, so 410 can be told from 404.

## A token that ends while a stream is open

The stream uses go-x `sse.Guard`: every 5 seconds it runs the checks of a new request (token, owner, permission,
operator, in the account's links and in the setup) and sends `end` when one fails. The checks start on a fixed beat,
however long each takes, and one that takes over 4 seconds counts as failed (`error`), so the 15 seconds hold. A check
of a browser session doesn't extend it, and a check of a token doesn't record its use: the check writes nothing, so it
never waits for the database's write lock. The app then asks `GET /app`, so that one event alone never wipes a phone.
Requests under way finish: they were allowed when they began.

The stream also reads the log every 5 seconds without being woken: the wake-up is lost when the answer to a commit is.
A write is given up after 30 seconds, which frees the stream's place among the streams. They count from when the
connection takes no more data, not from when the client stopped reading: on a quiet log the buffers still take what is
sent, and a silent client keeps its place until the connection breaks or a newer stream takes it. When the server
stops, or a stream is replaced, what is still to be written gets 1 second, so a stalled client holds up neither.

*Rejected:* a signal on revocation. It is faster, but expiry and a changed account need the timer anyway.

## Room for later

| Milestone | Kept free now |
|---|---|
| 2: topics | The rest of [Topics](#topics): judging and naming a talk. The names `filed` and `separator`, once kept for topics, are free again |
| 3: calls | Event name `call`; routes under `/app/{operator}/calls` |
| 4: System tab | Event name `status`; routes under `/app/{operator}/system`; a permission area of its own, `app_control`, for actions |
| Later | Row kinds and fields for edits and reactions: a changed row is a `message` event already |

- **Across topics** the Front stays one session per operator, so it still knows what was said elsewhere recently. A
  topic only adds [what was said in it](#what-the-front-is-told).
- **Calls:** signalling will be offer, answer, candidates and end, with a named transport and a body only that
  transport reads. That fits both WebRTC through NTgCalls and a WebSocket with audio frames. **WebRTC over UDP, straight
  from the phone to the server, is the first choice; the WebSocket is the fallback** where UDP doesn't get through. The
  first needs a public address and an open port range, or a TURN relay; an HTTPS proxy alone isn't enough.
- **A permission by tap** can count as the operator's answer only if it names the worker's request and a digest of the
  text that was shown, within its time limit. A general "yes" never does.

## Asked of go-x

| Piece | Until it exists |
|---|---|
| Image size from the header for JPEG (with its rotation), PNG, GIF and WebP | Go's standard library for JPEG, PNG and GIF, and a small reader of our own for the orientation tag of a JPEG, which swaps the two numbers. A WebP, or a PNG with such a tag, is sent as a `document` |
| An upright JPEG thumbnail (rotation applied) with limits on pixels and memory | No thumbnails: `thumbnail` is optional |
| Opus by the packet, encoding and decoding (milestone 3) | Nothing in milestone 1 needs it: `oggopus` handles whole files |

## Tests

All offline, through the handler chain of `wisp serve` with its middleware, a fake Front and fake speech; pictures and
audio are generated.

- **The whole path:** what the [walk-through](#walk-through) does, as one test (`TestAppWholePath` in `cmd/wisp`), with a
  job's question and a restart in the middle. It runs `wisp serve` itself: the Front's model, the brain's and the speech
  provider are fakes, and a stand-in takes the place of the Telegram gateway, which has tests of its own.
- **Ids:** parallel sends, groups in every order of arrival, a clock that goes back.
- **Stream:** resume after every single event gives the same rows as never having left; pruned and foreign cursors; a
  restored older database.
- **Restart** after each step of [the list](#after-a-restart), for a text, a voice message, a turn with a reply and two
  sends, a job's note, and a spoken answer with files: every delivery once, every task once. A clean stop during a
  turn, and a setup change: the row isn't `failed`, has lost no try and is answered afterwards.
- **Credential:** revoked, expired, area removed and operator unlinked, on each route and on an open stream.
- **Media:** 5 MiB and 20 MiB through the middleware, one byte more, an upload that lasts longer than 30 seconds,
  ranges.
- **Homes:** a job's answer after a restart, with the source removed, and with its message pruned; a note without a
  home never reaches the app; every kind of question asked in the app only; one that an earlier version asked in both
  places and answered in each, or in none: once answered, a later answer in the other place decides nothing again.
- **The same file** sent twice, and retention of one of its rows.
- **Durability:** the accepting connection reports `synchronous=FULL`, the other `NORMAL`. That a `FULL` commit also
  flushes the `NORMAL` ones before it is checked once by hand, by watching the flushes, and recorded in the pull
  request.
- **Copies:** a history page read before a change and delivered after its event loses by `rev`.
- **Groups:** index 0 first, a row refused in the middle, a late row; `holds` is `false` while a group waits.
- **Progress:** two devices sending at once, and `holds` going off after 5 minutes.
- **Metadata:** every field but `kind` missing, `null` or wrong, and unknown keys, for every kind: the upload succeeds. A JPEG stored on
  its side has its sizes as displayed.
- **Uploads:** the check answers what the upload would; one that stalls ends after 60 seconds and frees its room.
- **Other channels:** text, files, voice notes, news and calls of a fake Telegram and the web chat give their rows
  once, live and in history, with `via`, and nothing of the app goes there. Killed between item and row, and an item
  written after a later one: no gap and no repeat. With a log that can't be written, and one that hangs, Telegram and
  the web chat answer as fast as without it, and the rows come once it works. An app's row that waits stays unchecked
  and `unread` still while Telegram rows pass. The playground, `api` and what was said before the log was opened give
  none.
- **Inner traffic** (parts 12 and 13): a job with calls that work, fail and are cut off, a wait for a worker and for
  an answer, a reopened session, and a restart after each item: every row once, and totals that fit. The log locked or
  its inner rows broken: messages and other channels' rows come as fast as without. Secrets of every shape under
  [What is masked](#what-is-masked) are neither in the log nor in an answer. The terminal's bytes, split anywhere, equal the
  recording's.
- **Topics:** a log written by the version before goes through the migration, back and through it again, and keeps every row,
  id, event and read state; what an app without topics gets from it is the same, byte for byte. Random messages, sorts, moves, reads,
  archives, deletes, interrupted removals and retention: after each step the counts equal a plain recount, and phones that left after any
  event, or whose cursor expired, end with the server's state and never get an event that names an unknown topic.
  A permission request shown in one topic and a "yes" in another. Each thing that keeps a talk going and each that
  doesn't, on a clock of the test's. A thousand messages that come as their talk ends.
- **Upgrade:** an existing database gets the tables and sources once.

## Assumptions

- The app shows what is said on Telegram and in the web chat too, from the first sign-in on. It starts empty.
- Nothing proactive is sent to the app in milestone 1, unless the setup names an app source for it. The app only shows
  what was sent elsewhere.
- Old messages that the server deletes are deleted on the phone too.
- Every question of a job asked in the app is asked in the app only, also while the app can't notify.
- No video: the app sends one as a `document`.
- System lines are in English, as on Telegram today.

## Known limits

- A message in the web chat can name a file of the app by hand (no page offers it). The log doesn't see that, so a file
  the app never sent is still deleted after 7 days.
- A kill after a job wrote its note and before its brain turn ended: the note is told, the turn runs again, and the
  job may say much the same once more.
- "Send it to my Telegram" works for the answer to that message, not for a job's later answer.
- A message on Telegram shows up in the app when the assistant begins with it, not when it is sent. Edits and deletions
  there aren't followed.
- Something from another channel whose item was written more than 24 hours late, just before a stop, has no row.
- A question of a job asked in the app can run out unseen while the app is closed, as it has no notifications yet. The
  job then goes with its default, or without what needed the answer, and a permission request is denied.
- A question that a version up to 0.2.0 asked in both places stays on Telegram without a mark when it is answered in the app.
- A "yes" meant for an earlier question but written after the job's next one was shown in the same place counts for the
  next one, when it isn't sent as a reply. That holds in the app and on Telegram.
- Speaking before a question asked in a call has been played to its very end cuts it: it never counts as shown in that
  call, and no plain answer there closes it.
- At a start the missing audio of spoken news is made one after another, for up to 2 minutes each when the provider
  hangs, and the operator's waiting messages wait for that.
- News or a question that the assistant sends in two blocks, as text and as a voice note say, comes twice in the app.
- A question that ran out while wisp was down, and whose items were written before the stop, still comes to the app and
  looks like a new one. An answer to it allows nothing.
- A database restored from a backup that is newer than the phone's cursor isn't noticed: a row the phone already has
  can come again under its id with other content, and the app may keep its own copy when that has the higher `rev`. An
  epoch in `GET /app` and in the answer to a send would fix it later. In the same way, a cursor that such a restore lost
  is taken for an expired one once the new events with its number are pruned, 30 days later at the earliest unless there
  are over 100,000.
- A power cut can also give an id again with other content: when the phone had stored a row that the server then lost,
  but not yet the cursor after it, its cursor is still known and nothing tells it of the loss.
- Inner traffic: a subagent's calls and the calls a worker makes have no rows. A call that ran when wisp was killed
  has none either. A secret that has no known shape isn't masked. The costs of workers and of the brain's advisor
  aren't in `cost_usd`. A session's or worker's row whose last change couldn't be written stays wrong until the job goes
  on or wisp starts again.
- A phone that shows the chat only and was away for over 30 days, or while more than 400,000 events of all kinds came,
  starts with a new snapshot.
- Topics: after a deleted topic's question was closed, the assistant can ask once more which question a "yes" is meant
  for, for up to an hour, as after one that ran out. A talk's end comes up to a minute late. While the Front knows all chats,
  what it says in one can draw on another.
- Topics: an app that doesn't ask for them keeps its copies of rows that were deleted with a topic until it signs out. A talk whose rows are below the read marker
  of the small things when it is sorted there counts as read, also when nobody had read it. A restored backup can give a topic's id
  again, as a row's.
- A power cut can also lose the last moves of a read marker. The phone may then show an older or newer count until the
  read state changes again.

## Building it

One pull request per line. Each keeps main working on its own.

| # | What | Needs | Take care |
|---|---|---|---|
| 1 | The log: tables, ids, events, cursors, client ids, the `FULL` connection. **Built.** `wisp serve` opens it (part 3), runs `PruneEvents` at its start and every hour, and shows `Ahead` and the health of the log's own connection on the Health page | | The columns for 11 from the start: `via`, `opened_at`, `follow_from`, `followed`. `rev` on rows and chats; `0-0`, and `pruned_to` per operator, as in [Events and cursors](#events-and-cursors) |
| 2 | The `app` area and `GET /app`. **Built** | | No sources yet. `features` starts empty: 6a, 6b, 8, 9 and 11 each add their names. `problems`. The text on the API tokens page: the area also reads what is said on Telegram and in the web chat. A removed operator answers 404: look in the setup, not only at the account's links |
| 3 | Snapshot, history, read state. **Built** | 1, 2 | `removed_up_to`. The first snapshot sets `opened_at`. `unread` leaves out rows with `via`, and `taken_up_to` stops before a `queued` row |
| 4 | The event stream. **Built** | 1, 2 | `sse.Guard` does the check of a credential. The guard also looks for the operator in the setup |
| 5 | Files: upload, download, retention. **Built.** A row gets its `file` by `Row.File`, which marks the file sent. `files` joined `features` with 6b | 1, 2 | The check route, metadata that never refuses, the 60 seconds (`httpmw.ReadProgress`), the orientation reader. The marker file, `code` in the outer 413, reserving `Content-Length`, several rows per file, the field `file` of a row. Uploads answer 503 without `ios_client`, which comes in 6a: the tests add it to their setup |
| 6a | Text, answers and restarts, with the sources, their gateway and the guard. **Built.** | 1, 2 | States only move forward; `taken` comes from `front.turn`; `live` must let a turn cut by a stop be told from a failed one; the whole answer in one transaction, whose write reports an error, with `n` on the deliveries of every channel; `Ensure` at the start, and what [gateways.md](gateways.md) says about it. Answers over 16,000 code points are cut into messages. Until 9 a spoken answer was stored as text |
| 6b | Files and groups in sends and answers. **Built.** `files` and `groups` are in `features`. No thumbnails yet: go-x has none | 5, 6a | The bound of an assistant's `photo`. Late rows of a group. Until 9 a send with a `voice` file was a 422 `validation_failed` |
| 7 | Homes of jobs. **Built.** Jobs from before it have no home: what they say goes where news goes, until the operator writes to them from the app | 6a | A new job inherits the home; the task gap; 24 hours for its notes. A start also stores the deliveries that answer **notes**, with or without a home. Every question (`ask`): none given again once expired or ended. Up to 0.2.0 there were two deliveries, the outside one marked `copy`: items and homes of that time are still read. `front.Msg.ReplyTo` for every reply, with the note's id from the row's `re` |
| 8 | Progress. **Built.** `progress` is in `features`, `transcribing` included | 4, 6b, 7 | One row of the app at a time, `holds` (`false` while `waiting`). Stored events first: `progress` is sent, like `ready`, only after a read that found nothing new. An ended id stays ended |
| 9 | Voice messages both ways, and the rule in [voice.md](voice.md). **Built.** `voice` is in `features`. `transcribing` progress came with 8 | 6b | At most two are decoded at a time |
| 10 | The whole path as one test, and the walk-through run for real. **Built** | 1 to 9 | The walk-through's web chat step needs 11 and is run with it |
| 11 | `other_channels`: rows from Telegram and the web chat, and the rule in [voice.md](voice.md) for Telegram's voice notes. **Built.** `other_channels` is in `features` | 4, 6b, 7, 9 | Nothing on the way of a Telegram or web chat message but saving a voice note. The fields `said` and `files` of `operator.message`, `attachment` and `n` of `telegram.message`, the three new items; an item marked `copy` by a version up to 0.2.0 is skipped. Late items, repeats after a restart, the playground. Its changelog entry repeats that a token for `app` now reads Telegram and the web chat. Nothing before it waits for it |
| 12 | `inner`: tasks, brain replies, sessions and tool calls, with everything they stand on. **Built.** The items: a tool call written when it ends, `brain.paused`, `waits_for` in `brain.restored`, `unfinished`, `source` on a task. The migration, the follower, masking, the event type and its limits, sessions compared [at a start](#at-a-start). `inner=true` on history and the stream, a call's details, the text on the API tokens page. `inner` is in `features` | 11 | Large, and the hard one: it touches the brain's turn, the log and the follower at once. The app can show the brain's work with it. Without `inner=true` every answer but `GET /app` is byte for byte what it was, with inner rows in the database too. The measurements under [Inner rows](#inner-rows) are in the pull request. Its changelog entry says under "Upgrading" that [existing tokens read tool calls](#permission-and-scoping), and that the database changes |
| 13 | `workers` and `terminal`, both in `features`. **Built.** The worker event `working`, kept off Pulse, and `pending` in the items; the worker's row, compared [at a start](#at-a-start) too; the terminal's stream on code shared with the console's; the text on the API tokens page | 12 | Medium: the terminal is a new route on recordings that exist. The console's recording page works as before. The bytes a phone puts together from a stream broken at any place are those of the recording. Its changelog entry says under "Upgrading" that [existing tokens show the terminals](#permission-and-scoping), and that the database changes |
| 14 | Topics, the log: talks, both read states, the four requests that make and change topics, `topics=true`, deleting and retention. **Built** | 12 | Without `topics=true` every answer but `GET /app`, whose `limits` get three numbers, is byte for byte what it was until a talk is sorted. Its changelog entry says that the database changes |
| 15 | Topics, talking in them: sends to a topic, one queue and one progress for each chat, jobs and answers that name their talk, the start and the end of a talk, what the Front is told of a chat. **Built** | 14 | A plain "yes" in one topic never answers a question shown in another |
| 16 | Topics, sorting and titles by a model, and a way to see why a talk went where it did. **Built.** `topics` is in `features` | 15 | Every ended talk is sorted exactly once, also when the model is down |

12 and 13 are [inner traffic](#inner-traffic), the first part of milestone 2. Each is complete with its tests, the
documents it changes ([brain.md](brain.md), [console.md](console.md)) and a step in the walk-through. A name is in `features` from the part that brings it.

What the details of the contract also ask of the parts, each with a test:

- **3:** `unread` counts a group once when `read_up_to` falls inside it. The markers stay when retention removes their
  rows. `up_to` `0` is accepted. `taken_up_to` means exactly what [Snapshot](#snapshot) says, and never moves back.
- **4:** the order 422, 410. The 17th stream ends the oldest of its credential, else the operator's oldest. The comment line comes every 15 seconds also between events.
  A malformed cursor, or one over 64 characters, is a 410 `cursor_unknown`: the route checks the form before it looks
  the number up, so that a pruned number doesn't answer `cursor_expired`, and puts no `maxLength` on the parameter,
  which Huma would answer with 422. An empty `cursor` falls through to `Last-Event-ID`.
- **5:** a malformed file id, and another operator's, is `file_unknown`, not the `not_found` the console's route gives.
  `Retry-After: 60`, on the check too. `detected_mime` is compared as [Files](#files) says: the detection the console
  uses answers `application/ogg` for every Ogg file, and `application/octet-stream` when it can't tell. It also goes by
  the name and the declared type, and MP4 audio and HEIC must not be reported as another type. `files/check` is a JSON
  request, another `Content-Type` is a 415. A `photo` the server can't measure has no sizes, and none are added when the
  assistant sends it back.
- **6a:** a repeat is answered before the rest of the body is checked. Huma checks a typed body before the handler runs,
  so this operation takes `Body json.RawMessage` (not `RawBody`, which skips the check of the `Content-Type` and of the
  JSON), refuses a body that isn't an object, looks up `client_id`, and only then checks it against the schema, which
  refuses unknown fields and a `null` in a required one. Text of only white space, and `format` without text, are stored
  as none. Malformed JSON and another `Content-Type` need no code there, and the 405 without a `code` is the router's.
- **6b:** a file that any row has, or a thumbnail, is a 409, but a 410 when it is deleted. A complete group begins
  without the 30 seconds. A row stored after the group's turn began gets its own turn under its reserved id.
- **8:** a job's progress opens only once no message sent in the app is `queued` or `taken`, so `handed_over` comes
  after `done`, although the brain gets the task before.
- **9:** a transcript that failed before the message's turn opens no progress. A voice row has no `format` while its
  transcript is pending or failed, and never a `detected_mime`.
- **12:** the rows of a job in the order they happened, with a call before the reply it led to, live and in history.
  Reading items again changes no count. A page of only calls, and a page without them among a thousand calls: `limit`
  and `has_more` are exact. A token issued with `app:read` before the update reads inner rows and a call's details, one
  without the area gets 403 `forbidden`, and a stream with `inner=true` ends when its token is revoked. Another
  operator's call is `call_unknown`. A session that waits for a timer still says so after a restart, one whose start
  failed says `retry`. A `brain.end` that couldn't be written: the row is `ended` after the next start, with one
  `session_end`. A note withdrawn by the brain is marked. A task written after its job's items still gives the job all
  its rows.
- **13:** many changes in one second give few events, and the last state always comes. Two permissions asked at once: the
  second one's `wants` shows when the first is decided. A secret in a command isn't in `wants`, also when the summary
  was cut in the middle of it. `working` is an item and nothing on Pulse. A worker that outlived its session at a stop
  is over after the next start. A finished worker, a full
  recording, a deleted one, a resize between two reads, a hole in the sequence numbers. A fifth terminal ends another
  terminal and no event stream.

# Walk-through

Against a local console with a setup that has a Front (`make serve`). It needs `curl`, `jq`, `ffmpeg` and a token for
the area `app` from the console's API tokens page. It runs in `bash` and `zsh`. The
voice step needs speech to text in the setup, the web chat step a token with the area `chat` too, and the step with the
brain's work a brain.

```sh
[ -n "$ZSH_VERSION" ] && setopt interactive_comments
# zsh reads # as a comment only with interactive_comments, which the line above sets
base=http://127.0.0.1:8740/api/v1/app
umask 077; dir=$(mktemp -d); cd "$dir"
printf 'Token: '; stty -echo; read -r token; stty echo; echo
printf 'header = "Authorization: Bearer %s"\n' "$token" > auth   # keeps it out of the process list
api() { curl -sS --fail-with-body -K auth "$@"; }
json() { api -H 'Content-Type: application/json' "$@"; }
meta() { printf '%s' "$1" | base64 | tr -d '=\n' | tr '+/' '-_'; }
number() { od -An -N8 -td8 /dev/urandom | tr -d ' \n'; }   # a new client id, so this can run again
now() { date -u +%Y-%m-%dT%H:%M:%S.000Z; }   # the server clock too, on one machine

# Who am I, and which operator?
api "$base" | jq .
op=$(api "$base" | jq -r '.operators[0].id')

# Snapshot, then the stream from its cursor
cursor=$(api "$base/$op/snapshot" | jq -r .cursor)
api -N --max-time 40 "$base/$op/events?cursor=$cursor" > events & stream=$!

# Upload 5 MiB, after asking whether it would be let in, and send it
# 204: the check is let in
json -H "X-Wisp-File: $(meta '{"kind":"document","name":"data.bin"}')" -d '{"size":5242880}' -o /dev/null -w '%{http_code}\n' "$base/$op/files/check"
head -c 5242880 /dev/urandom > data.bin
file=$(api -H 'Content-Type: application/octet-stream' -H "X-Wisp-File: $(meta '{"kind":"document","name":"data.bin"}')" \
  --data-binary @data.bin "$base/$op/files" | jq -r .id)
send='{"client_id":"'$(number)'","written_at":"'$(now)'","text":"Keep this file","file":"'$file'"}'
# 201: the first time
json -d "$send" "$base/$op/messages" | tee first
# 200: the same body again
json -d "$send" "$base/$op/messages" | cmp - first

# Read the answer, let the stream drop, resume where it ended. curl reports its time limit as an error (28): expected
wait $stream; grep '^event:' events
cursor=$(sed -n 's/^id: //p' events | tail -n 1)
# ready, and nothing repeated
api -N --max-time 5 "$base/$op/events?cursor=$cursor"

# Stop wisp and start it again, then page history backwards
# printf, not echo, because zsh echo expands \n
page=$(api "$base/$op/chats/1/messages?limit=1"); printf '%s\n' "$page" | jq .
before=$(printf '%s\n' "$page" | jq '.messages[0].id')
api "$base/$op/chats/1/messages?limit=1&before=$before" | jq .

# Download: whole, and a range
api "$base/$op/files/$file" | cmp - data.bin
# 100 bytes: a range
api -r 100-199 "$base/$op/files/$file" | wc -c

# A voice message. A tone has no words, so its transcript fails as "empty" (as "unavailable" without speech to text);
# record yourself to get text
ffmpeg -v error -f lavfi -i sine=frequency=440:duration=3 -ac 1 -ar 48000 -c:a libopus -b:a 30k voice.ogg
wave=$(head -c 63 /dev/zero | base64 | tr -d '\n')
voice=$(api -H 'Content-Type: audio/ogg' \
  -H "X-Wisp-File: $(meta '{"kind":"voice","name":"voice.ogg","duration":3,"waveform":"'$wave'"}')" \
  --data-binary @voice.ogg "$base/$op/files" | jq -r .id)
json -d '{"client_id":"'$(number)'","written_at":"'$(now)'","file":"'$voice'"}' "$base/$op/messages" | jq .
api -N --max-time 20 "$base/$op/events?cursor=$cursor" | grep '"transcript"'

# Something said in the web chat shows up too (feature other_channels; the token also needs the area chat)
json -d '{"text":"Hello from the web chat"}' "${base%/app}/chat/$op/messages" | jq .
api -N --max-time 20 "$base/$op/events?cursor=$cursor" | grep '"via":"web"'

# The brain's work (feature inner). The first request that asks for it begins it
api "$base/$op/chats/1/messages?limit=1&inner=true" -o /dev/null
json -d '{"client_id":"'$(number)'","written_at":"'$(now)'","text":"Have your brain run the command date, and tell me what it says"}' \
  "$base/$op/messages" | jq .
# a task, a session_start, a tool_call or more and a brain_reply, then the answer
api -N --max-time 90 "$base/$op/events?cursor=$cursor&inner=true" | grep -Eo '"kind":"(task|brain_reply|session_[a-z]+|tool_call)"'
call=$(api "$base/$op/chats/1/messages?limit=200&inner=true" | jq '[.messages[] | select(.kind == "tool_call")][-1].id')
api "$base/$op/tools/$call" | jq .
# A worker and its terminal (features workers and terminal; workers must run). Ask for a job that needs one
json -d '{"client_id":"'$(number)'","written_at":"'$(now)'","text":"Have your brain start a worker that prints the date"}' \
  "$base/$op/messages" | jq .
api -N --max-time 90 "$base/$op/events?cursor=$cursor&inner=true" | grep '"kind":"worker"'
worker=$(api "$base/$op/chats/1/messages?limit=200&inner=true" | jq -r '[.messages[] | select(.kind == "worker")][-1].worker.id')
# start, output and, once the worker is over, end. While it runs, curl reports its time limit (28)
api -N --max-time 20 "$base/$op/workers/$worker/terminal" > terminal; grep -c '^event: output' terminal
# the bytes, as the program wrote them
sed -n '/^event: output/{n;n;s/^data: //p;}' terminal | jq -r .data | while read -r b; do printf '%s' "$b" | base64 -d; done | cat -v | tail -n 20
# from the last position: nothing is repeated
position=$(sed -n 's/^id: //p' terminal | tail -n 1)
api -N --max-time 5 "$base/$op/workers/$worker/terminal?from=$position"

# nothing: who doesn't ask gets messages only
api "$base/$op/chats/1/messages?limit=200" | jq -c '.messages[] | select(.kind != "message")'

# Read state
api "$base/$op/snapshot" | jq '.chats[0] | {read_up_to, taken_up_to, unread}'
last=$(api "$base/$op/snapshot" | jq '.chats[0].messages[-1].id')
# unread is 0
json -d '{"up_to":'$last'}' "$base/$op/chats/1/read" | jq .

# Revoke the token in the console: an open stream ends within 15 seconds, then
# unauthenticated (and curl reports the 401)
api "$base" | jq -r .code

cd / && rm -rf "$dir"
```
