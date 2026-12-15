# Memory

What the assistant remembers about its operator, built on go-x `llm/memory` (a versioned store of Markdown notes)
and `llm/dreamer` (consolidation: a model reads what happened and proposes changes to the notes, checked in code).

Status: being built on the `feat/memory` branch. This page is the plan; parts marked *(later)* are not built yet.

## The shape

```
 conversations (items) ──┐
 brain `remember` notes ─┼─▶ dreamer (per operator, idle or nightly) ──▶ proposal ──▶ auto-merge or review
                         │        claude -p, tools only on its workspace        │
                         │                                                      ▼
 operator edits (console) ─────────────────────────────────────────────▶ memory collection  operators/<id>
                                                                                │  (notes, history, revert)
                                         ┌──────────────────────────────────────┤
                                         ▼                                      ▼
                              Front: <memory> in the envelope       brain: <memory> index + memory_read,
                              (pinned notes whole, the index)       memory_search, remember tools
```

It follows rust-wisp's split, which worked: **the live models never edit memory**. The Front only reads it. A brain
session reads it and can leave a `remember` note (evidence) when the operator says "remember…" or it learns
something worth keeping. Only the dreamer writes notes, from evidence it must cite, and the operator can edit,
revert and review everything.

What changes from rust-wisp: one Markdown profile rewritten whole on every dream becomes a **collection of small
notes** (one per person, place, preference, project…) with frontmatter, history and three-way merges. Edits are
**ops checked in code** (citations, caps, pinned notes are read-only) instead of trusting a rewrite.

## Store

- One collection per operator, scope `operators/<id>`, in wisp's own SQLite database: `memory.NewSQL` over the
  write pool, tables `memory_blobs` and `memory_heads` (a migration), the dreamer's state in its own `dreamer`
  collection.
- Secrets are refused (`SecretReject`) and evidence is redacted before any model sees it.
- Notes are Claude Code auto-memory notes: `name`, `description`, `type` (user, feedback, project, reference,
  insight), `tags`, `pinned`, `expires`, `[[links]]`, a Markdown body. **Pinned** notes are the operator's own:
  shown whole to the models and never changed by a dream.
- The operator settings' `about` and `prefs` stay as they are (written by hand, in the Front's prompt); memory is
  what is learned.
- Retention: `Maintain` keeps 90 days or the last 200 revisions, run daily. *(later)*

## Reading

- **Front.** A `<memory>` block in the envelope on a Front session's first turn and whenever the collection's
  revision changed since: the pinned notes whole, then one line per note (`name — description`), capped at 6 KB.
  The prompt says to use it like a friend who remembers: naturally, never reciting it, saying so when unsure about
  something old, never claiming to remember what isn't there. The Front has no tools, so anything deeper is a task.
- **Brain.** The same index in the envelope (first turn and on change), and tools:
  - `memory_read(path)`: a note whole;
  - `memory_search(words)`: notes whose name, description, tags or body share the words, best first (go-x has no
    search; a collection is small);
  - `remember(text)`: evidence for the next dream ("the operator's sister is Ona; her birthday is 3 May"), when
    the operator asks to remember something or a job learns something lasting. It does not edit notes.
- **Workers** get nothing: the brain gives them what the job needs.
- **Playground** reads the operator's memory but never writes: its conversations and `remember` calls are not
  evidence.

## Writing: the dreamer

- A `Source` over wisp's items for one operator, in id order (the cursor is the last item id): the operator's
  messages, what the Front delivered, the brain's notes and `remember` notes, each with its time, source and
  conversation. Not tool calls, envelopes or thinking; not the playground.
- Backend: `dreamer.Headless`, `claude -p` on this host in a throwaway workspace (only Read/Glob/Grep/Edit/Write
  inside it, no MCP, no settings), with the brain's credential. Model `sonnet` by default (`memory.model`),
  `max_cost_usd` per dream.
- Instructions (`WithInstructions`) say what is worth keeping for a personal assistant: people and how they relate,
  places, preferences and dislikes, routines, plans and promises with absolute dates, how the operator likes to be
  answered; not small talk, not one-off results, nothing that was only guessed.
- `AutoMerge`: a proposal whose ops all passed the guards is merged at once; one with a rejected op stays open for
  review. Default guards (at most 50 ops, 5 deletes, 20 new notes; pinned notes read-only).
- **When:** after the operator has been quiet for 20 minutes with new evidence, nightly at 04:00 (local), and on
  "Dream now". One dream per operator at a time. A ticker in `serve` checks each minute (`dreamer.Due`).
- Findings (contradictions, stale notes, questions) are kept with the proposal and shown in the console.
- Each dream is an item, `memory.dream` (status, ops, rejected, findings, cost, proposal id); a hand edit is
  `memory.commit`.

## Console and API

A **Memory** page per operator:

- the notes (the index with its problems) and a note view and editor (a commit as the signed-in account);
- the history: revisions with who and why, a diff, revert;
- dreams: proposals with their ops (each with its citations, linked to the items they quote), findings, and accept,
  reject or comment on an open one; "Dream now".

API under `/api/v1/memory/{operator}`: `GET` (index, head, problems), `GET|PUT|DELETE /notes/{path}`, `GET /log`,
`GET /diff`, `POST /revert`, `GET /proposals`, `GET /proposals/{id}`, `POST /proposals/{id}/accept|reject|comment`,
`POST /dream`. Operator accounts see and edit their own operators' memory (`memory:read`, `memory:write`).

## Settings

In the brain settings:

```yaml
memory:
  enabled: true          # off: no reading, no dreams
  model: sonnet          # the dreamer's model
  idle: 20m              # dream after this long without new evidence
  nightly: "04:00"       # and once a night, local time ("" turns it off)
  max_cost_usd: 0.5      # per dream
```

## Forgetting *(later)*

Deleting a note or reverting a revision removes it from memory at once. Purging the evidence (the conversation
items a forgotten fact came from) and stopping an in-flight dream from writing it back (rust-wisp's forget epoch)
come later.
