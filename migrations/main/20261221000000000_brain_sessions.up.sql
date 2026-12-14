-- The brain's sessions, so a restart picks up where it was (docs/brain.md,
-- "Stored state"): doc is the session as brain.SessionView (purpose, state,
-- holds, open question, claude session id, counts).
CREATE TABLE brain_sessions (
    operator TEXT    NOT NULL,
    thread   TEXT    NOT NULL,
    state    TEXT    NOT NULL,
    started  INTEGER NOT NULL, -- unix microseconds
    updated  INTEGER NOT NULL, -- unix microseconds
    doc      TEXT    NOT NULL,
    PRIMARY KEY (operator, thread)
) STRICT;
