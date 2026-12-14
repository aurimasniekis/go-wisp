-- The console's data (docs/console.md): configuration resources, prompts with
-- versions, secrets, conversations and feedback. Times are Unix microseconds.
-- The change feed's and the keyring's tables come from their go-x modules
-- (migrations/go.go). The setup, personas and operators tables are replaced by
-- resources; databases made before this migration are seeded again.

DROP TABLE operators;
DROP TABLE personas;
DROP TABLE setup;

-- Small facts about the database, such as where the setup was seeded from.
CREATE TABLE meta (
    key        TEXT PRIMARY KEY,
    value      TEXT    NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

-- One row per configuration resource: an operator, a persona, a source, an
-- MCP server, a routine, a settings document... doc is its JSON document,
-- revision its version (the API's ETag), position its place in its kind's
-- list where order matters (status fields, sources).
CREATE TABLE resources (
    kind       TEXT    NOT NULL,
    id         TEXT    NOT NULL,
    position   INTEGER NOT NULL DEFAULT 0,
    doc        TEXT    NOT NULL,
    revision   INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    updated_by TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (kind, id)
) STRICT;

-- Prompts keep at most one draft and immutable numbered versions.
CREATE TABLE prompts (
    id          TEXT PRIMARY KEY,
    name        TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    revision    INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
) STRICT;

CREATE TABLE prompt_versions (
    id           TEXT PRIMARY KEY,
    prompt_id    TEXT    NOT NULL REFERENCES prompts (id) ON DELETE CASCADE,
    number       INTEGER NOT NULL,          -- 0 while a draft
    state        TEXT    NOT NULL CHECK (state IN ('draft', 'published')),
    body         TEXT    NOT NULL,
    notes        TEXT    NOT NULL DEFAULT '',
    sha256       TEXT    NOT NULL,
    revision     INTEGER NOT NULL DEFAULT 1,
    created_at   INTEGER NOT NULL,
    created_by   TEXT    NOT NULL DEFAULT '',
    published_at INTEGER,
    published_by TEXT    NOT NULL DEFAULT ''
) STRICT;

CREATE UNIQUE INDEX prompt_versions_draft ON prompt_versions (prompt_id) WHERE state = 'draft';
CREATE UNIQUE INDEX prompt_versions_number ON prompt_versions (prompt_id, number) WHERE state = 'published';

-- Secrets, sealed with the keyring (purpose "secret", bound to the row).
-- The value is never returned by the API.
CREATE TABLE secrets (
    name        TEXT PRIMARY KEY,
    description TEXT    NOT NULL DEFAULT '',
    value_enc   BLOB    NOT NULL,
    version     INTEGER NOT NULL DEFAULT 1,
    rotated_at  INTEGER NOT NULL,
    revision    INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    NOT NULL DEFAULT ''
) STRICT;

-- A conversation groups one interaction (docs/console.md, "Conversations").
CREATE TABLE conversations (
    id         TEXT PRIMARY KEY,
    operator   TEXT    NOT NULL,
    origin     TEXT    NOT NULL,           -- operator, call, brain, event, api
    source     TEXT    NOT NULL DEFAULT '', -- the first source
    started_at INTEGER NOT NULL,
    last_at    INTEGER NOT NULL,
    ended_at   INTEGER,
    follows    TEXT    NOT NULL DEFAULT '',
    live       INTEGER NOT NULL DEFAULT 0,  -- a call: it ends when the call ends
    playground INTEGER NOT NULL DEFAULT 0,
    summary    TEXT    NOT NULL DEFAULT '{}'
) STRICT;

CREATE INDEX conversations_operator ON conversations (operator, started_at DESC);
CREATE INDEX conversations_open ON conversations (operator, source) WHERE ended_at IS NULL;

ALTER TABLE items ADD COLUMN conversation TEXT NOT NULL DEFAULT '';
CREATE INDEX items_conversation ON items (conversation, id) WHERE conversation <> '';

-- Feedback on a conversation or one of its items, with replies (parent_id).
CREATE TABLE feedback (
    id              TEXT PRIMARY KEY,
    conversation_id TEXT    NOT NULL REFERENCES conversations (id),
    item_id         TEXT    NOT NULL DEFAULT '',
    parent_id       TEXT    NOT NULL DEFAULT '',
    author          TEXT    NOT NULL,
    rating          TEXT    NOT NULL DEFAULT '' CHECK (rating IN ('', 'good', 'bad')),
    labels          TEXT    NOT NULL DEFAULT '[]',
    body            TEXT    NOT NULL DEFAULT '',
    state           TEXT    NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'acknowledged', 'resolved', 'wont_fix')),
    resolution      TEXT    NOT NULL DEFAULT '',
    revision        INTEGER NOT NULL DEFAULT 1,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
) STRICT;

CREATE INDEX feedback_conversation ON feedback (conversation_id, id);
CREATE INDEX feedback_state ON feedback (state, id);
