-- The iOS app's log (docs/ios-app.md, "The log"): one row per message or
-- attachment, the events its phones resume from, and the answers to its
-- sends. Times are Unix milliseconds. An empty text or a NULL is "none".
--
-- Many indexes here are partial. SQLite uses one only when the query repeats
-- its condition, written the same way: "operator = ? AND ref = ?" does not use
-- app_messages_ref, with "AND ref <> ''" it does. A bound parameter doesn't
-- prove a condition. Check a new lookup's query plan.

CREATE TABLE app_operators (
    operator    TEXT    NOT NULL PRIMARY KEY,
    next_id     INTEGER NOT NULL DEFAULT 1,  -- the next row's id, over all chats
    last_at     INTEGER NOT NULL DEFAULT 0,  -- the newest row's time: none is earlier than the one before it
    next_chat   INTEGER NOT NULL DEFAULT 2,  -- 1 is the Quick Chat
    removed_to  INTEGER NOT NULL DEFAULT 0,  -- rows up to this id are gone
    pruned_to   INTEGER NOT NULL DEFAULT 0,  -- the operator's events up to this seq are gone
    opened_at   INTEGER,                     -- the first snapshot
    follow_from TEXT    NOT NULL DEFAULT '', -- items (ULIDs) before it give no rows
    followed    TEXT    NOT NULL DEFAULT ''  -- the newest item that was read
) STRICT;

CREATE TABLE app_chats (
    operator    TEXT    NOT NULL,
    id          INTEGER NOT NULL,
    kind        TEXT    NOT NULL,            -- quick
    title       TEXT    NOT NULL DEFAULT '',
    rev         INTEGER NOT NULL DEFAULT 1,  -- of read_up_to, taken_up_to and the unread count
    read_up_to  INTEGER NOT NULL DEFAULT 0,
    taken_up_to INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (operator, id)
) STRICT;

CREATE TABLE app_messages (
    operator          TEXT    NOT NULL,
    id                INTEGER NOT NULL CHECK (id BETWEEN 1 AND 2147483647),
    chat              INTEGER NOT NULL,
    kind              TEXT    NOT NULL,             -- message
    rev               INTEGER NOT NULL DEFAULT 1,
    at                INTEGER NOT NULL,             -- held no earlier than the row before it
    stored_at         INTEGER NOT NULL,             -- the clock when it was stored, for ages
    sender            TEXT    NOT NULL,             -- operator, assistant, system
    via               TEXT    NOT NULL DEFAULT '',  -- telegram, web; empty: said in the app
    client_id         INTEGER,
    reply_to          INTEGER,                      -- a row's id, which may be gone
    text              TEXT    NOT NULL DEFAULT '',
    format            TEXT    NOT NULL DEFAULT '',  -- plain, markdown
    group_key         TEXT    NOT NULL DEFAULT '',
    group_index       INTEGER NOT NULL DEFAULT 0,
    group_size        INTEGER NOT NULL DEFAULT 0,
    file              TEXT    NOT NULL DEFAULT '',  -- app_files
    transcript        TEXT    NOT NULL DEFAULT '',  -- pending, done, failed
    transcript_reason TEXT    NOT NULL DEFAULT '',
    state             TEXT    NOT NULL DEFAULT '',  -- queued, taken, done, failed; the operator's rows only
    progress          TEXT    NOT NULL DEFAULT '',
    ref               TEXT    NOT NULL DEFAULT '',  -- the Front's message id, or the item a row was made from
    written           INTEGER,                      -- the time the Front gets
    tries             INTEGER NOT NULL DEFAULT 0,   -- how often the Front got it
    re                TEXT    NOT NULL DEFAULT '',  -- a delivery: the Front's id of the message or note it answers
    turn              TEXT    NOT NULL DEFAULT '',  -- a delivery: its Front turn, its number in it,
    n                 INTEGER NOT NULL DEFAULT 0,   -- and the row's number in the delivery
    part              INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (operator, id)
) STRICT;

CREATE INDEX app_messages_chat ON app_messages (operator, chat, id);
CREATE INDEX app_messages_ref ON app_messages (operator, ref) WHERE ref <> '';
CREATE UNIQUE INDEX app_messages_delivery ON app_messages (operator, turn, n, part) WHERE turn <> '';
CREATE INDEX app_messages_file ON app_messages (operator, file) WHERE file <> '';
CREATE INDEX app_messages_re ON app_messages (operator, re) WHERE re <> '';
CREATE INDEX app_messages_open ON app_messages (operator, id) WHERE state IN ('queued', 'taken');
-- The unread count runs in every write that touches a chat.
CREATE INDEX app_messages_unread ON app_messages (operator, chat, id, group_key)
    WHERE kind = 'message' AND sender = 'assistant' AND via = '';

-- A group's ids and time are reserved by its first row. Kept for good: a row
-- that is late has another id, and after retention the rows are gone.
CREATE TABLE app_groups (
    operator  TEXT    NOT NULL,
    key       TEXT    NOT NULL,
    size      INTEGER NOT NULL,
    first_id  INTEGER NOT NULL,
    at        INTEGER NOT NULL,
    stored_at INTEGER NOT NULL,            -- the clock when the first row was stored
    used      INTEGER NOT NULL DEFAULT 0,  -- the indexes a row was stored for, one bit each
    PRIMARY KEY (operator, key)
) STRICT;

-- The first answer to each send, for its repeats. Kept for good.
CREATE TABLE app_sends (
    operator  TEXT    NOT NULL,
    client_id INTEGER NOT NULL,
    id        INTEGER NOT NULL,
    chat      INTEGER NOT NULL,
    at        INTEGER NOT NULL,
    file      TEXT    NOT NULL DEFAULT '',  -- the file as it was answered, JSON
    PRIMARY KEY (operator, client_id)
) STRICT;

-- Attachments as the app shows them. The bytes are in the attachment store;
-- which rows show a file is said by the rows. Kept for good, so that a deleted
-- file is told from an unknown one.
CREATE TABLE app_files (
    operator      TEXT    NOT NULL,
    file          TEXT    NOT NULL,             -- the attachment's id
    kind          TEXT    NOT NULL,             -- photo, document, audio, animation, voice, video, thumbnail
    name          TEXT    NOT NULL DEFAULT '',
    mime          TEXT    NOT NULL DEFAULT '',
    detected_mime TEXT    NOT NULL DEFAULT '',
    size          INTEGER NOT NULL,
    width         INTEGER,
    height        INTEGER,
    duration      INTEGER,                      -- whole seconds; 0 is valid
    waveform      TEXT    NOT NULL DEFAULT '',  -- base64
    picture       TEXT    NOT NULL DEFAULT '',  -- a thumbnail: the file it shows
    created_at    INTEGER NOT NULL,
    sent_at       INTEGER,                      -- when a row first named it
    gone_at       INTEGER,                      -- when its bytes were deleted
    PRIMARY KEY (operator, file)
) STRICT;

CREATE INDEX app_files_picture ON app_files (operator, picture) WHERE picture <> '';
-- Uploads nothing has sent. A thumbnail goes with its picture.
CREATE INDEX app_files_unsent ON app_files (operator, created_at) WHERE sent_at IS NULL AND gone_at IS NULL AND picture = '';

-- What changed, in the order it was committed. An event names what changed,
-- never its text. seq is never given out twice within one database; the nonce
-- tells a cursor of a database that was restored since.
CREATE TABLE app_events (
    seq      INTEGER PRIMARY KEY AUTOINCREMENT,
    operator TEXT    NOT NULL,
    nonce    TEXT    NOT NULL,
    at       INTEGER NOT NULL,
    type     TEXT    NOT NULL,  -- message, read, removed
    ref      INTEGER NOT NULL   -- the row's id, the chat's id, or up to which row all are gone
) STRICT;

CREATE INDEX app_events_operator ON app_events (operator, seq);

-- The home of a brain job: the source, row and chat it was asked in. Kept for good.
CREATE TABLE app_jobs (
    operator  TEXT    NOT NULL,
    thread    TEXT    NOT NULL,
    source    TEXT    NOT NULL,            -- answered there, in the same form (text or voice)
    message   INTEGER NOT NULL,
    chat      INTEGER NOT NULL,
    asked_out INTEGER NOT NULL DEFAULT 0,  -- its open question was asked outside the app too
    PRIMARY KEY (operator, thread)
) STRICT;
