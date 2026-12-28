-- Topics in the iOS app's log (docs/ios-app.md, "Topics"): a talk in the Quick
-- Chat becomes a topic once it has ended. Its rows stay where they are and get
-- a second field. What is there already stays as it is: in no talk and no topic.

-- The first row that can be in a talk; 0: nobody has asked for topics yet.
ALTER TABLE app_operators ADD COLUMN talks_from INTEGER NOT NULL DEFAULT 0;

-- Of a chat of the kind topic. A deleted one keeps its row, without its title:
-- events name it, and its id never comes back.
ALTER TABLE app_chats ADD COLUMN client_id INTEGER;                       -- the app's number for making it
ALTER TABLE app_chats ADD COLUMN named_by TEXT NOT NULL DEFAULT '';       -- operator, server
ALTER TABLE app_chats ADD COLUMN topic_rev INTEGER NOT NULL DEFAULT 0;    -- of what a chat event tells
ALTER TABLE app_chats ADD COLUMN small INTEGER NOT NULL DEFAULT 0;        -- 1: the topic for small things
ALTER TABLE app_chats ADD COLUMN created_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE app_chats ADD COLUMN archived_at INTEGER;
ALTER TABLE app_chats ADD COLUMN deleted_at INTEGER;
ALTER TABLE app_chats ADD COLUMN touched INTEGER NOT NULL DEFAULT 0;      -- the newest row's id when it was made or brought back
ALTER TABLE app_chats ADD COLUMN told INTEGER NOT NULL DEFAULT 0;         -- the seq of its first chat event
CREATE UNIQUE INDEX app_chats_client ON app_chats (operator, client_id) WHERE client_id IS NOT NULL;
CREATE UNIQUE INDEX app_chats_small ON app_chats (operator) WHERE small = 1 AND deleted_at IS NULL;

-- One stretch of talk in the Quick Chat. Its id is the first one its rows could
-- have, so no id is given twice, also after a talk is deleted.
CREATE TABLE app_talks (
    operator TEXT    NOT NULL,
    id       INTEGER NOT NULL,
    state    TEXT    NOT NULL,             -- open, ended, sorted
    ended_at INTEGER,
    topic    INTEGER NOT NULL DEFAULT 0,   -- once sorted
    title    TEXT    NOT NULL DEFAULT '',  -- as it was sorted
    keep     INTEGER,                      -- 1: a topic of its own, 0: small things
    why      TEXT    NOT NULL DEFAULT '',
    model    TEXT    NOT NULL DEFAULT '',
    cost     REAL    NOT NULL DEFAULT 0,   -- US dollars
    tries    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (operator, id)
) STRICT;
CREATE UNIQUE INDEX app_talks_open ON app_talks (operator) WHERE state = 'open';

-- A row with chat 0 was deleted with its topic and waits for its removal.
ALTER TABLE app_messages ADD COLUMN talk INTEGER NOT NULL DEFAULT 0;
ALTER TABLE app_messages ADD COLUMN topic INTEGER NOT NULL DEFAULT 0;
CREATE INDEX app_messages_of_talk ON app_messages (operator, talk, id) WHERE talk <> 0;
-- What app_messages_chat, _talk, _unread and _taken are for the Quick Chat.
CREATE INDEX app_messages_topic ON app_messages (operator, topic, id) WHERE topic <> 0;
CREATE INDEX app_messages_topic_talk ON app_messages (operator, topic, id) WHERE topic <> 0 AND kind = 'message';
CREATE INDEX app_messages_topic_unread ON app_messages (operator, topic, id, group_key, chat)
    WHERE topic <> 0 AND kind = 'message' AND sender = 'assistant' AND via = '';
CREATE INDEX app_messages_topic_taken ON app_messages (operator, topic, id) WHERE topic <> 0 AND sender = 'operator';
-- With the topic, whose marker counts too.
DROP INDEX app_messages_unread;
CREATE INDEX app_messages_unread ON app_messages (operator, chat, id, group_key, topic)
    WHERE kind = 'message' AND sender = 'assistant' AND via = '';

-- Where a group's first row went: the others go there too.
ALTER TABLE app_groups ADD COLUMN chat INTEGER NOT NULL DEFAULT 1;
ALTER TABLE app_groups ADD COLUMN talk INTEGER NOT NULL DEFAULT 0;

-- The talk a job was asked in.
ALTER TABLE app_jobs ADD COLUMN talk INTEGER NOT NULL DEFAULT 0;

-- Deliveries whose rows were deleted with a topic: a start would store them
-- again. Kept for longer than a start looks back.
CREATE TABLE app_dropped (
    operator TEXT    NOT NULL,
    turn     TEXT    NOT NULL,
    n        INTEGER NOT NULL,
    at       INTEGER NOT NULL,
    PRIMARY KEY (operator, turn, n)
) STRICT;
