-- Inner traffic in the iOS app's log (docs/ios-app.md, "Inner rows"): what the
-- Front asked the brain, what it said back, its sessions and their tool calls.
-- They are rows like the messages, with a kind of their own.

-- Items (ULIDs) up to it give no inner rows; empty: nobody has asked for them.
ALTER TABLE app_operators ADD COLUMN inner_from TEXT NOT NULL DEFAULT '';

ALTER TABLE app_messages ADD COLUMN job TEXT NOT NULL DEFAULT '';         -- the brain's thread
ALTER TABLE app_messages ADD COLUMN "inner" TEXT NOT NULL DEFAULT '';     -- the object named like the kind, JSON
ALTER TABLE app_messages ADD COLUMN changed_by TEXT NOT NULL DEFAULT '';  -- a session's row: time and id of the item that changed it last

-- The chat's pages, which leave the inner rows out.
CREATE INDEX app_messages_talk ON app_messages (operator, chat, id) WHERE kind = 'message';
-- The sessions a start compares with what the brain has stored.
CREATE INDEX app_messages_sessions ON app_messages (operator, id) WHERE kind = 'session_start';
-- The events of a stream without inner rows. Those of inner rows have the type inner.
CREATE INDEX app_events_talk ON app_events (operator, seq) WHERE type <> 'inner';

-- A job with inner rows, and what is counted of it. Kept for good: the job can
-- go on after retention took its rows.
CREATE TABLE app_threads (
    operator   TEXT    NOT NULL,
    thread     TEXT    NOT NULL,
    via        TEXT    NOT NULL DEFAULT '',  -- the channel it was asked on, when that isn't the app
    session    INTEGER NOT NULL DEFAULT 0,   -- its session_start row; 0: it was begun before inner_from
    started_at INTEGER NOT NULL DEFAULT 0,
    tools      INTEGER NOT NULL DEFAULT 0,
    workers    INTEGER NOT NULL DEFAULT 0,
    active_ms  INTEGER NOT NULL DEFAULT 0,
    turn_end   TEXT    NOT NULL DEFAULT '',  -- the last brain.turn_end item that active_ms has
    PRIMARY KEY (operator, thread)
) STRICT;
