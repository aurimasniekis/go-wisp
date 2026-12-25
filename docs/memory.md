# Memory

What the assistant remembers about its operator. It is built on two go-x modules:

- `llm/memory`: a versioned store of Markdown notes;
- `llm/dreamer`: consolidation. A model reads what happened and proposes changes to the notes, and code checks every
  change.

Memory is off until `settings/memory` turns it on.

## The shape

```
 conversations (items) ──┐
 brain `remember` calls ─┼─▶ dream (per operator: after a quiet spell, nightly, or by hand)
                         │      claude -p in a throwaway workspace, file tools only
                         │                      │
                         │                      ▼
                         │      proposal ──▶ guardrails ──▶ merged, or open for review
                         │                                          │
 the operator (console) ──────────────────────────────────▶ collection operators/<id>
                                                             (notes, history, undo)
                                                  ┌─────────────────┴────────────────┐
                                                  ▼                                  ▼
                                   Front: <memory> before a turn     brain: <memory> before a turn,
                                                                     memory_search, memory_read, remember
```

**The live models never edit memory.**
- The Front only reads it.
- A brain session reads it. It can also leave a `remember` note, which is evidence for the next dream and not an edit.
- Only dreams and the operator write notes. A dream must cite its evidence for every change, and the operator can
  edit, undo and review everything.

**Where this comes from.** The earlier version kept one Markdown profile per person and rewrote it whole on every
dream. That part worked: the talker never wrote memory, and a background pass did the consolidation. Here two things change:
- the profile becomes a collection of small notes, one per subject (a person, a place, a preference, a project),
  with history, where a write to a note that changed meanwhile is refused instead of losing the other change;
- edits become ops checked in code. Each must cite what it rests on, the caps hold, and pinned notes are read-only.
  The model's rewrite is no longer simply trusted.

## Store

- **One collection per operator,** scope `operators/<id>`, kept in wisp's own SQLite database.
  - It uses `llm/memory`'s SQL backend on the write connection.
  - Its tables are `memory_blobs` and `memory_heads`.
  - The dreamer keeps its proposals, feedback and evidence cursors in the `dreamer` collection of the same store.
- **Secrets are refused.** A note that looks like it holds a secret is not stored (`SecretReject`).
- **Notes** are Claude Code auto-memory notes:
  - frontmatter: `name`, `description`, `type` (user, feedback, project, reference, insight), `tags`, `pinned`,
    `expires`;
  - `[[links]]` between notes;
  - a Markdown body.
- **Pinned notes** are the operator's own. The models see them whole, and a dream never changes them. A note written
  in the console starts pinned.
- **The operator settings' `about` and `prefs`** stay as they are: written by hand and in the Front's prompt. Memory
  is what is learned.

## Reading

**The Front** gets a `<memory>` block before a session's first turn, and again whenever the memory changed since.
- It holds the pinned notes in full, then one line per note (`- [name](path) — description`).
- It is capped at 6 KB.
- The prompt says to use it the way a friend who remembers would:
  - naturally, when it fits, without reciting it;
  - what the operator says now wins;
  - say so when unsure about something old;
  - never claim to remember what isn't there.
- The Front has no tools, so anything deeper becomes a task.

**The brain** gets the same block before a session's turn, again only when it changed. It also has three tools:

| Tool | |
|---|---|
| `memory_search(words)` | Notes whose name or path, description and tags, or body share the words, best first. A word in the name counts most. go-x has no search; a collection is small. |
| `memory_read(path)` | One note's file. |
| `remember(text)` | One lasting fact as evidence for the next dream ("The operator's sister Ona's birthday is 3 May"): something the operator asked to remember, or that a job turned up. It is the item `brain.remember`, not a note, and is capped at 2,000 characters. |

The prompt says what memory is for: resolving what a task leaves implicit ("my sister", "home"). A service's current
data wins over it.

**Workers** get nothing: the brain gives them what the job needs.

**The playground** reads the operator's memory but never writes it. Its conversations and `remember` calls are not
evidence.

## Writing: dreams

**Evidence.** A dream learns from the operator's items in id order. The cursor is the last item id read. The items
are:
- what the operator said (`operator.message`);
- what the Front said, called with or handed to the brain (`front.block` reply, send, call, task);
- `brain.remember`.

Each piece of evidence keeps its time, source and conversation. The dream leaves out:
- tool calls, envelopes and thinking;
- the playground's conversations;
- items younger than a minute, so that items written slightly out of order are not skipped.

**The model.** `dreamer.Headless` runs `claude -p` on this host, with the same credential as the Front ([console.md](console.md)).
- It works in a throwaway workspace holding the collection, the evidence and `DREAM.md`.
- It has only Read, Glob, Grep, Edit and Write inside that workspace: no MCP servers, no settings, no shell.
- The model comes from `memory.model` (sonnet by default), and `max_cost_usd` caps each dream.

**The instructions** (`memory.Instructions`) say what is worth keeping for a personal assistant:
- people and how they relate;
- places;
- preferences and dislikes, routines;
- plans and promises with absolute dates, dropped once past and done;
- how the operator likes to be answered.

They also say what to leave out: small talk, one-off results, guesses and secrets. A dream must never invent
anything that was not said. Notes are one per subject (`people/ona.md`, `places/home.md`, `preferences/food.md`),
short, and merged rather than appended to.

**The guardrails** are the dreamer's defaults:
- at most 50 changes, 5 deletes and 20 new notes;
- every change cites evidence that was given to the dream, with a quote that is really in it;
- deleting, moving, merging or a large cut needs evidence other than the note itself;
- pinned notes are left alone.

A dream whose changes all passed is merged at once. One with a refused change stays open for review, and no other
dream runs until it is decided. When every change was refused there is nothing to review: the dream is `refused`, and
the next one reads the same evidence again. `review: true` keeps every dream for review.

**When a note changed meanwhile.** A dream is merged whole or not at all. When a note it changes was edited after the
dream read it, nothing is merged:
- with `review: true`, or for a dream that waited for a review, accepting it answers 409: reject it, and dream again;
- otherwise wisp rejects it by itself, so it doesn't keep the next one waiting. If wisp stops at that very moment, the
  dream stays open for review.

The next dream starts from the current notes, but does not read the rejected dream's evidence again: say or write down
what is still missing.

**When a dream runs.** `wisp serve` checks each operator every minute and starts a dream (one per operator at a time):
- **Quiet spell:** new evidence arrived since the last dream, and the operator has been quiet for `idle` (20 minutes).
- **Nightly:** at `nightly` (04:00 in the operator's zone), once a night, within 6 hours of that time. It tidies the
  notes even when nothing new was said. A memory that never dreamt has no nightly dream.
- **By hand:** "Dream now" in the console, or `POST /memory/{operator}/dream`.

**Findings** (contradictions, stale notes, questions) are kept with the dream and shown in the console. Nothing acts
on them.

## Console and API

The **Memory** page has a tab per view, for one operator at a time:

- **Notes:** the notes by folder with their problems, a note's file, editing, new notes and deleting.
- **History:** each revision with who made it (a dream or an account) and why, a line diff of each file it
  changed, and undo.
- **Dreams:** each dream with:
  - its outcome and cost;
  - the changes it proposed, each with its reason and the quotes it rests on (linked to their conversations);
  - what the guardrails refused and why;
  - its findings and what it learned from.

  A dream waiting for review can be accepted, rejected or commented on. Later dreams read what the reviewer wrote.

The API is under `/api/v1/memory/{operator}`:

| | |
|---|---|
| `GET /memory/{operator}` | The notes (no bodies), their problems, the revision, whether memory is on, whether a dream runs, the dream open for review, the last dream. |
| `GET /memory/{operator}/note?path=&revision=` | One note's file. |
| `POST /memory/{operator}/note` | Write (`path`, `text`, `base`) or delete (`delete: true`) one note. When the note changed since `base`, nothing is written and the answer is 412; changes to other notes don't matter. With `create: true` (not with `base`) only a new note is written: when the path already holds another text, the answer is 412. Without either the note is replaced. A note that fails to parse or holds a secret is refused. |
| `GET /memory/{operator}/log?path=&limit=` | The history, newest first, with both versions of each changed file. |
| `POST /memory/{operator}/undo` | Puts a revision's files back as they were before it, as a new revision on top. 412 when one of them changed again since. |
| `GET /memory/{operator}/dreams`, `GET …/dreams/{id}` | The dreams; one in full. |
| `POST …/dreams/{id}/accept\|reject\|comment` | Reviews an open dream (`text`; `ops` accepts only some of its changes). Accepting answers 409 when a note it changes has changed since. |
| `POST /memory/{operator}/dream` | Starts a dream now, in the background. |

Operator accounts read and edit their own operators' memory (`memory` read and write).

## Settings

`settings/memory`:

```yaml
enabled: true          # off by default: nothing reads or writes it (the notes are kept)
model: sonnet          # the dreams' model
idle: 20m              # dream after this long without new evidence
nightly: "04:00"       # the nightly dream, the operator's local time; "off" for none
max_cost_usd: 0.5      # per dream
review: false          # true: every dream waits for review
```

## Trying a dream

`TestSmokeDream` in `internal/memory` runs one real dream (`claude -p` on this host, at most $0.50) for the operator
`me`, and logs its changes, refusals, findings and the resulting prompt block. It writes the database it is given, so
give it a copy:

```sh
sqlite3 data/wisp.db ".backup /tmp/copy.db"
WISP_MEMORY_SMOKE=/tmp/copy.db go test ./internal/memory/ -run TestSmokeDream -v
```

## Conflict notes

Wisp 0.3.0 and earlier merged two edits of the same note, and kept the second one as a note of its own when they didn't fit
together (`people/ona~c2df21077.md` beside `people/ona.md`). Such a note stays, as an ordinary note; the problems list
shows it as `duplicate-name`. Move what is missing into the real note and delete the other.

## Not done yet

- **Forgetting what was said.** Deleting a note or undoing a revision removes it from memory at once, but the
  conversation items it came from stay, so a later dream may learn it again. Two things are still missing:
  - purging that evidence;
  - stopping a dream already running from writing a forgotten fact back (the earlier version's forget epoch).
- **Retention of history.** `Collection.Maintain` (keep N days or revisions) is not run yet.
- **Items for dreams.** Dreams and hand edits are recorded in the memory's own history and the dreamer's proposals,
  not as items.
