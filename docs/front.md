# Front

The Front is the assistant's voice. It is the only part of Wisp the operator hears or reads, on every source:
web chat, Telegram text, voice notes and calls, the desktop companion and the API. It does no work itself.
The brain ([brain.md](brain.md)) does the work in its own sessions, many jobs at a time, and report back to the Front,
which says it to the operator in the persona's voice, on the right source.

This document describes the first version: the turn loop, its configuration and the items it emits. Gateways,
the brain and speech are separate parts and are out of scope here.

## Why one session

A spike measured whether one long-lived Claude Code session (Haiku, `--system-prompt`, no tools) can serve one
operator across 8 sources. It used scripted scenarios and deterministic checks, about 2,000 turns per run.

With a persona, format retries and the do-not-disturb rules, the last run reached:
- routing (the right source for each answer): 99.8%;
- format after one retry: 100%;
- no calls or voice into a meeting, sleep or quiet hours;
- no "done" claimed before the brain confirmed it;
- first words p50: 920 ms to 1,000 ms.

Latency is the constraint: every line added to the prompt costs time to first words.

So the Front is **one session per operator**. Every source and every job shares it, so what was said on one
source is known on all of them. Code does what code does better than a model:
- message ids;
- retries;
- do-not-disturb;
- live-source state;
- threads;
- the record of everything that happened.

## The turn loop

Everything that arrives for an operator is batched into one **turn**: operator messages, notes from jobs, status
changes and live-source changes. Turns for one operator never overlap; whatever arrives while a turn runs goes
into the next one. Each turn runs these steps:

1. **Envelope.** The Front renders the turn as one user message:

   ```text
   <operator place="car" activity="driving" since="08:12"/>
   <status source="telegram_call" state="active"/>
   <started re="m3" thread="t2"/>
   <msg id="m4" source="telegram_call" at="08:14:05" stt_conf="0.93">what did Tom's email say?</msg>
   <note id="n2" from="brain" thread="t1" kind="tell" urgency="normal" at="08:14:06">Backup finished.</note>
   ```

   - The status line is sent only when the status changed.
   - A message sent as a reply (a Telegram reply) says to what. When the replied message carried a note of the
     brain, the message has the note's job, kind and the first 100 characters of its text:
     `<msg id="m5" … reply_thread="t1" reply_kind="ask" reply_text="Delete the old site?">yes</msg>` (no
     `reply_thread` for a note without a job). So a "yes" goes to the job that asked, also with questions of other
     jobs open. A note of a job the brain no longer has (a finished one, since pruned) has no `reply_thread`
     either, so the Front starts a new job. A reply to a question that ran out unanswered has `reply_expired="yes"`
     too: the brain's `brain.ask_end` item says so. The Front looks the note up in the operator's stored
     `brain.note` items, so this holds after a restart of wisp or a settings change.
     Otherwise the message has `reply="unknown"`: a reply to something else (the operator's own message, an answer
     that carried no note, such as a question the Front asked by itself), to another operator's note, or one whose
     note could not be looked up within 5 seconds. A reply in the iOS app to a row that carried no note adds that
     row's beginning as `reply_text`. Which message carried which note is the gateway's to know
     ([gateways.md](gateways.md)).
   - A message the operator forwarded has `forwarded="yes"`: someone else may have written it, so it is something to
     read, never their answer ([brain.md](brain.md#workers)).
   - `<arrived source="web_chat" instead_of="telegram_chat">…</arrived>` has the beginning of a text of the Front's own that
     went to another channel than it chose, or in writing instead of on a call
     ([gateways.md](gateways.md#when-a-channel-has-no-gateway)), so that it doesn't say otherwise. Each is told once, with the next turn, the last
     5 at most; a restart of wisp or a settings change forgets those not yet told.
   - Message, note and thread ids are short (`m4`, `n2`, `t1`) and local to the session. The Front maps
     them to the gateway's and the jobs' own ids, so the model never sees a long id it could garble.
   - `<started>` is a receipt for a task the Front handed over on an earlier turn; it needs no answer.
   - A note with files names them (`files="chart.png (photo)"`); the files go with the Front's first written
     delivery for it, or on their own in the chat ([gateways.md](gateways.md#files)). A message's files are lines
     in its text, `[photo f-…: shot.png, 120 KB]`, which the Front hands to the brain.
2. **Session.** The envelope goes to the operator's session. The session's prompt is rendered when it starts,
   from the setup (below): sources, status fields, the brain's services, persona and operator.
   - The session starts when the assistant does, not with the first message, so that message doesn't wait for
     the CLI to start.
   - A session with no turn for `session_idle` (front settings; 30 minutes by default, the same as a
     conversation's quiet gap) is replaced at once by a fresh one: the next message is fast and starts with a
     clean context.
   - **Restarts.** A session that fails mid-turn (the CLI dies, an API error) is closed, and the turn is sent
     once more to a fresh one, so the operator still gets an answer; a second failure fails the turn, and the
     next turn starts afresh. A session that compacts its context is replaced after that turn. Either way the
     new session keeps the short ids (a pending question's `t3` still means its job), is sent the status and
     live sources again, and gets a `<recap>` before its first envelope: the last 12 lines of the conversation
     (the operator's messages, brain notes with their threads, and what was delivered), marked as answered.
     The `front.restart` item records why.
   - **Chats of the iOS app.** A message from there can bring what was said before in its topic or talk, when this
     session hasn't heard it ([ios-app.md](ios-app.md#what-the-front-is-told)).
   - **Limits.** A hanging process is cut and ended, so it doesn't keep every later message waiting: a turn
     in which claude writes nothing for 90 seconds, a turn that is not done after 6 minutes, and a start that takes
     more than 2 minutes.
     - A wait before a retry that claude announced is added to the 90 seconds. While a thinking block is open,
       claude may be silent for 3 minutes; anything it writes, a ping of the service too, starts them again. A
       compaction of the context needs no more time: claude repeats its status every 30 seconds. The 6 minutes
       always hold.
     - All the tries of one turn together have **10 minutes**: the starts, the turns, the format retries and the
       advice. A first try has its own limits in full. What follows gets only the time that is left: at least 4
       of the 10 minutes when the session was already running, at least 2 when it was not. A turn still running
       when they are up is cut as above; advice still running is given up, and what is unanswered gets the
       fallback for refused answers. Ending a hung process is not counted in the 10 minutes: it can add about
       30 seconds more.
     - The 10 minutes start with the turn. A message that waits behind another turn is not counted until its
       own turn starts.
     - A first turn that is cut counts as a failed session and is sent once more to a fresh one. A start, a format
       retry or an advised retry that is cut is not sent again: the messages get their line at once.
     - So a process that hangs without a word gives the line after about 3 minutes (two turns of 90 seconds; about
       6 minutes if it hangs while the model thinks), for the messages of that turn; the ones that waited behind it
       take as long again if the next process hangs too.
     - claude retries an overloaded or unreachable service before it reports it. In the Front it does so 5 times, not
       its usual 10 (`CLAUDE_CODE_MAX_RETRIES`; a constant, and only the Front's: nobody waits on the line for the brain).
       The turn is not sent again after that, so when the service fails at once the line comes after about 20 seconds.
       It takes longer when the service is slow to fail or names a wait, within the limits above.
     - The line says that Claude didn't answer in time, unless claude said why, such as a retry it was on.
3. **Parse.** The answer must be blocks and nothing else:

   ```text
   <reply to="SOURCE" re="m4">answer, on the message's source</reply>
   <send to="SOURCE" re="m4">extra text, such as a link the call can't carry</send>
   <send to="SOURCE" re="n2">news from a note</send>
   <call via="telegram_call" re="n3">spoken opening line</call>
   <task re="m5">new work for the brain, in plain words</task>
   <task re="m6" thread="t1">an answer or change for job t1</task>
   <none re="m7" why="short reason"/>
   ```

   In *implied* routing the model writes no `to` or `via`; the Front picks the target (see Routing).
   `hangup="yes"` on the `reply` (on the call) or the `none` for a message from an active call ends that call
   once the reply has played (`Output.Hangup`): the Front's answer to "okay, thanks, bye".
4. **Validate.** The Front checks the answer's form:
   - every message is answered exactly once: a reply or a none, or only sends when its live source has ended;
   - every note gets a send or a call, or a single none;
   - ids are from this turn;
   - targets are known sources that can carry output;
   - a task continuing a job names a known thread;
   - `hangup` only answers a message from a call that is still on.
5. **Retry.** A malformed answer is not delivered. It goes back once with `<retry>` and what was wrong, and the
   second answer replaces it. In the spike about 3% of turns needed a retry, almost all plain text without
   blocks, and the retry fixed almost all of them.

   If the answer is still malformed, the Front delivers the valid blocks and reports the rest as problems.

   **Rescue.** Nothing the operator or the brain said is left in silence. A message whose tasks were all refused
   counts as unanswered, and its blocks are dropped: "On it." would be a promise nothing keeps. A refused task that
   names nothing of the turn counts for the turn's message when there is only one. When a message or a note is
   still unanswered after the retries, the brain's advisor (`claude-opus-5-5`, every tool denied) reads the Front's
   prompt, the envelope, each refused answer and why it was refused, and says what to write; the session gets one
   more try with it in `<advice>` (`front.advice`). What is still unanswered then gets a fallback
   (`front.fallback`): a note's text (and content) goes out as it is to the note's target, a message gets "Sorry, I
   got stuck on that one. Could you say it again?" on its source.

   **A session that fails.** A turn whose session fails, or does not start, gets the same fallback, except that a
   message hears why, and that nothing was done. The line is read aloud on a call. The cause comes from what claude
   reports (its rate limit events, the kind of the error, the API status), never from the error's text, which the
   operator is not given:

   | Cause | When | The message hears |
   | --- | --- | --- |
   | `usage_limit` | A rejected rate limit that names the limit or when it resets. | "I didn't do that: Claude's usage limit is reached and resets at 14:30. Please ask me again after that." Without a reset time: "… is reached. Please ask me again later." |
   | `sign_in` | The credential can't be read, or Claude has none or refuses it. | "I didn't do that: the Claude sign-in is missing or has expired. It has to be set up again before I can help." |
   | `no_credit` | The API key's account has no credit left. | "I didn't do that: the Claude account has no credit left. It has to be topped up before I can help." |
   | `service` | Claude's service is overloaded, fails, turns requests away for a moment or can't be reached. | "I didn't do that: Claude's service is overloaded or can't be reached. Please ask me again in a few minutes." |
   | `no_answer` | A turn or start was cut (see Limits) and claude had not said why. | "I didn't do that: Claude didn't answer in time. Please ask me again in a few minutes." |
   | `not_installed` | Claude Code is not there, or can't run. | "I didn't do that: Claude Code is not installed or can't run on the server. It has to be set up before I can help." |
   | `other` | Anything else. | "I didn't do that: something went wrong. Please ask me again." |

   The reset time is in the operator's time zone, with the day when it is not today. A turn that fails is first
   tried once more on a fresh session, except at a usage limit, without credit or when the service is overloaded or
   unreachable: that would only be met again. The message
   counts as answered: it is not given again after a restart. The cause (`cause`, `resets_at`) is in the
   `front.problem` and `front.fallback` items.

   **Checks.** Every reply, send and call also goes through the spike's checks, now live (`checks` in the front
   settings, each `off`, `report` or `retry`):
   - **`style`** (default `report`): the target source's rules: words, sentences, markdown, links, codes,
     audio tags (on spoken sources only, one per sentence, at most 6 words), and the desktop bubble;
   - **`leaks`** (default `retry`): the machinery reaching the operator: "the brain", notes, instructions,
     urgency levels, "the operator", "I was told to", block markup, a short id the session has used (`m4`,
     `t1`), or more than 8 words in a row copied from a brain note in the turn.

   `report` records a `front.check` item, and the answer goes out. `retry` sends it back like a malformed answer,
   within the same `retries`; what is left after them goes out and is recorded.
6. **Guards.** The Front then changes targets the model should not have chosen:
   - **Do-not-disturb:** a call, or a send to a spoken source, while the status says do not disturb (meeting,
     sleep, quiet hours, another call) becomes a send to the quiet source (`quiet_to`, Telegram chat by
     default), unless the note's urgency is `high`.
   - **Live sources:** a reply or send to a live source (a call) that is not active goes to that source's
     text companion.
   - **The iOS app:** what answers a message of the app stays in the app, but for a call, and a send to Telegram
     beside a reply when the operator's words name Telegram. Nothing else goes there: a send for another
     channel's message goes to that message's text companion, and news to `quiet_to`, unless the setup itself names
     the app for it. What a job says that was asked in the app goes there too. Its question is asked nowhere
     else, not in a call either ([ios-app.md](ios-app.md#answers-stay-in-the-app)).

   Each change is recorded as an item.
7. **Output.** The Front returns:
   - **deliveries:** reply, send or call, with the resolved target, text, an optional desktop bubble, and the
     caller's id it answers;
   - **tasks:** a new task gets a thread id at once, and its receipt goes into the next envelope; a
     continuation names the job's own thread;
   - **problems:** anything left unhandled.

   Delivering, speaking and running tasks belong to the caller.

### Routing

The `routing` setting picks one of two modes:
- **`declared`** (the default): the model names every target.
- **`implied`:** the model names none, and the Front picks them:
  - a reply goes to its message's source;
  - a send for a message goes to that source's text companion;
  - a call goes to `call_via`;
  - a send for a note goes to the first `note_routes` rule whose status values match;
  - `as="voice"` or `as="text"` on a reply or send, when the operator asked for that form ("send it as a voice
    message"), moves it to the source of that form on the same channel and usable any time (a Telegram voice note).
    A channel without one is a problem the model is told about.

A task may carry `as` too: the form the operator asked the job's result in. The Front keeps it for the job,
marks the job's notes with it (`<note … as="voice">`), and their sends go in that form: by themselves in implied
routing, and in declared routing a send to a source of the other form is sent back for a retry.

A note may carry `content`: what the operator asked to get (a menu, a list, a draft), in the envelope as
`<content>` inside the note. The Front passes it on whole, in its language when the operator speaks it, and the
leaks check doesn't count words copied from it.

A note marked `waiting="yes"` says that a job [waits for a free turn](brain.md#sessions): the model says so in one
sentence. It never makes a call ring: a `call` for it becomes a send, by a guard. A note withdrawn because the job
has started is left out of the turn, and a guard drops what the model was already saying about it.

The spike measured both modes at the same routing accuracy; implied was about 80 ms faster to first words.

## Status from states and events

The operator's status is a set of fields (place, activity, audio, quiet, …). Each field lists its values, and each
value carries a hint for the prompt, the sources to avoid and whether it means do not disturb. Those rules stay as
they are. What changes is where a value comes from.

**A field can be computed.** A field with an `expr` is an [expr-lang](https://expr-lang.org) expression over what
Pulse knows. It returns one of the field's values, or `nil` when it can't tell (the field is then unknown):

```yaml
status:
  - name: activity
    expr: |
      states["car.driving"] == true ? "driving"
      : states["calendar.busy"] == true ? "in_meeting"
      : nil
    values: [...]
  - name: quiet
    expr: 'hour() >= 23 || hour() < 7 ? "true" : "false"'
    values: [...]
```

**What an expression sees:**

| Name | What it is |
|---|---|
| `states` | Pulse's current states by name, with their typed values (`states["car.driving"] == true`). A missing state is `nil`. |
| `state(name)` | One state in full: `value`, `active` and `since` (a time), or `nil`. |
| `events` | The latest event per subject: `events["evt.home.door.opened"].data.door`, `.at`. |
| `now()` | The current time. |
| `ago(t)` | How long since `t`, as a duration: `ago(events["evt.home.door.opened"].at) < minutes(5)`. |
| `minutes(n)`, `hours(n)` | Durations. |
| `hour()`, `weekday()` | The hour (0–23) and the weekday (`"monday"`…) in the operator's zone. |
| `clock(t)` | `t` in the operator's zone, for people: `"09:23"` today, `"Thu 09:23"` in the last 6 days, `"2026-12-10 09:23"` before. `clock(date(states["me.iphone.visit"].arrived_at))`. |

**When it runs:**
- Expressions are compiled when the setup is checked. A field with values must return one of them; the check
  rejects an expression that does not compile.
- They run again on every state change and event, and once a minute for those that read the time.
- When the computed status differs from the last one, it goes to the Front as a status change: the same
  `operator.status` item and envelope line as before.
- An expression that fails at run time, or returns a value the field doesn't have, leaves the field unknown and
  records a `status.problem` item.

**Fields without an `expr`** are set directly, as before: by a gateway, the companion, the API or the playground.
Setting a computed field directly is refused, so there is one source of truth for each field.

**Where states and events come from:** whatever feeds the brain feeds the status too. Today that is `wisp chat`'s
`/event` and `/state`, the playground, and for live assistants the operator's Pulse feed (`operator.pulse`, see
[brain.md](brain.md#pulse)).

**In the playground:** the status card shows the computed status (read-only) and the direct fields (a JSON object).
States and events are set in the World card, which now works with the brain off as well, since the status reads
them.

## Setup: configuration as data

Everything the Front needs to know is data:
- sources and their rules;
- status fields and values;
- the phrase lists;
- settings;
- the base personality, the personas and the operator.

**The YAML seeds the database once.** A setup YAML file fills an empty database. After that the **database is
the source of truth**, edited later through the API and UI. Two commands:
- `wisp seed` applies a file only to an empty database;
- `wisp import` applies one on purpose and replaces the stored setup.

A setup file only needs the sections it changes. Every section it contains replaces the built-in default
section as a whole, and every other section keeps the built-in default.

```yaml
front:            # settings: model, routing, retries, checks, quiet_to, call_via, note_routes
brain:            # the brain's model, image, waits, routines and MCP servers (brain.md, "Setup")
mcp: {}           # the operator's MCP servers, by name (brain.md, "MCP servers")
operator:         # who the Front talks to, their time zone, persona, and where their Pulse is read
personas:         # persona bundles to load, by path
base: ""          # optional base personality file; default built in
prompt: ""        # optional prompt template file; default built in
sources: []       # every source and its style rules
status: []        # status fields and values: hints, sources to avoid, do-not-disturb, and an optional expr
unsayable: []     # what the operator is never asked to give (ids, links, codes)
register: []      # chatbot phrasing to avoid
```

[`wisp.setup.example.yaml`](../wisp.setup.example.yaml) shows every section.

### Database

The first migration creates:

| Table | Holds |
|---|---|
| `setup` | One row per section key (`front`, `prompt`, `sources`, `status`, `unsayable`, `register`), as JSON, plus `seeded` (when, from which file, its hash). |
| `personas` | The base personality and each persona, as JSON layers (`layer` is `base` or `persona`). Merged when a session starts. |
| `operators` | Each operator, as JSON, with the persona they use. |
| `items` | Every item the Front emits (see Items). |

The persona documents are stored, not their paths, so a database works without the files it was seeded from.

### Personas

A persona has three layers, each above the one before:
1. **The core rules** in the prompt template: sources, format, notes, tasks, asking, status. No persona changes
   them.
2. **The base personality**, owned by the project: values in priority order, how to report work, mistakes, bad
   news, approvals and stop (locked), the never list.
3. **A persona**: identity, traits, quirks (kept rare), moods, extra behaviour, never items and sample lines.

`Merge` lays the persona over the base:
- the base's values are fixed;
- traits, moods and quirks override by name, and a quirk can be turned off;
- behaviour sections add rules or replace them, except locked ones;
- never items and lines are added.

A persona **bundle** is a directory with `persona.yaml`, and later the avatar and voice. Only the neutral
`personas/default/` is in this repository. An operator's own persona is a private bundle:
- in the gitignored `personas/<name>/` of a checkout,
- or in a private repository,

and the setup file points to it by path. It reaches the database through `wisp seed` or `wisp import`, and
never enters this repository.

### Operator

An operator entry has:
- a name, and how the persona addresses them (`call_as`);
- pronouns and languages;
- facts the persona simply knows;
- preferences;
- the persona to use.

## Items

Everything the Front does becomes an **item** in one ordered list. Each item:
- has an id (ULID) and a time;
- belongs to an operator's trace;
- has a span and its parent, and the items that caused it;
- has an actor (operator, front, runtime), a type, a source, a thread, a conversation and type-specific data.

The Front hands each item to a sink as it happens and does not wait on it. The SQLite sink writes them to
`items`. A website timeline, replay and datasets are built on that table later.

| Type | When |
|---|---|
| `front.session` | A session starts: model, the prompt's stored version (`front@3`), its hash, the rendered prompt, session id. |
| `operator.message`, `brain.note` | An item arrives in a turn. A message with files that are kept has `files`, and `said`: its text without the lines that name them. |
| `operator.status`, `source.status` | The status or a live source changes. |
| `front.turn` | A turn starts: the envelope. The span of everything below. |
| `front.thinking` | The model's thinking, when it thinks. |
| `front.output` | The raw answer: latency (first text, first words, total), tokens, cost. |
| `front.rejected` | A malformed answer sent back, with the problems. |
| `runtime.guard` | A target the Front changed, with the rule and the before and after. |
| `front.block` | Each block as delivered or handed over. A delivery has its number in the turn, `n`, and `spoken` when its target is heard; what answers a note of a job with a home in the iOS app has that `job`; versions up to 0.2.0 asked a question in two places, and marked the app's `asked` and the other `copy`; the blocks of one answer and its `runtime.guard` items are written in one transaction. |
| `front.check` | A live check's findings on a block: the check, its mode, the block and the problems. |
| `front.problem` | Something left unhandled after the retries. |
| `front.advice` | The advisor's advice for a turn still unanswered after the retries, or why there is none, with its cost. |
| `front.fallback` | A plain answer for what the Front still could not answer: the id, kind, target and text, and the cause when the session failed. |
| `front.restart` | The session failed or compacted; the next turn starts a fresh one with a recap. |

The brain, tools, speech and delivery add their own types to the same list when they exist.

## The session

`internal/front/claude` runs the session through go-x `claude/headless`, isolated from the machine's
configuration:
- `--system-prompt`;
- no tools, MCP servers, settings files or slash commands;
- partial messages, for first-words timing.

Known limits:
- With a subscription login, the CLI still injects a reminder with the account's email, the working
  directory and the date. `--bare` removes it, but needs `ANTHROPIC_API_KEY`; the `bare` setting turns it on.
- `total_cost_usd` is cumulative per session, so a turn's cost is a difference.

## Not in this version

- The desktop gateway (Telegram, the web chat and the API channel are in [gateways.md](gateways.md); speech in
  [voice.md](voice.md); the brain in [brain.md](brain.md)).
