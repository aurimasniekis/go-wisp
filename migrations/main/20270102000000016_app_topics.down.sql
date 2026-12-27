-- The Quick Chat stays whole. What was only in a topic goes: an older version
-- would show it nowhere.

-- Files that only such rows name, their thumbnails, and the stored answers.
UPDATE app_files SET gone_at = COALESCE(gone_at, CAST(unixepoch('subsec') * 1000 AS INTEGER)), name = '', waveform = ''
    WHERE EXISTS (SELECT 1 FROM app_messages m WHERE m.operator = app_files.operator AND m.file = app_files.file AND m.file <> '' AND m.chat <> 1)
    AND NOT EXISTS (SELECT 1 FROM app_messages m WHERE m.operator = app_files.operator AND m.file = app_files.file AND m.file <> '' AND m.chat = 1);
UPDATE app_files SET gone_at = COALESCE(gone_at, CAST(unixepoch('subsec') * 1000 AS INTEGER))
    WHERE picture <> '' AND EXISTS (SELECT 1 FROM app_files p WHERE p.operator = app_files.operator AND p.file = app_files.picture AND p.gone_at IS NOT NULL)
    AND EXISTS (SELECT 1 FROM app_messages m WHERE m.operator = app_files.operator AND m.file = app_files.picture AND m.file <> '' AND m.chat <> 1);
UPDATE app_sends SET file = COALESCE((SELECT json_object('id', f.file, 'kind', f.kind, 'size', f.size, 'gone', json('true'))
        FROM app_files f JOIN app_messages m ON m.operator = f.operator AND m.file = f.file
        WHERE m.operator = app_sends.operator AND m.id = app_sends.id), '')
    WHERE file <> '' AND EXISTS (SELECT 1 FROM app_messages m WHERE m.operator = app_sends.operator AND m.id = app_sends.id AND m.chat <> 1);

DELETE FROM app_events WHERE type = 'chat' OR type = 'read' AND ref <> 1;
DELETE FROM app_events WHERE type IN ('message', 'inner') AND EXISTS (SELECT 1 FROM app_messages m
    WHERE m.operator = app_events.operator AND m.id = app_events.ref AND m.chat <> 1);
DELETE FROM app_messages WHERE chat <> 1;
UPDATE app_jobs SET chat = 1 WHERE chat <> 1;

-- What was read in a topic counts in the Quick Chat again.
UPDATE app_chats SET rev = rev + 1 WHERE id = 1 AND EXISTS (SELECT 1 FROM app_chats t WHERE t.operator = app_chats.operator AND t.id <> 1);
INSERT INTO app_events (operator, nonce, at, type, ref)
    SELECT operator, lower(hex(randomblob(4))), CAST(unixepoch('subsec') * 1000 AS INTEGER), 'read', 1 FROM app_chats WHERE id <> 1 GROUP BY operator;
DELETE FROM app_chats WHERE id <> 1;

DROP TABLE app_dropped;
DROP TABLE app_talks;
DROP INDEX app_messages_unread;
DROP INDEX app_messages_topic_taken;
DROP INDEX app_messages_topic_unread;
DROP INDEX app_messages_topic_talk;
DROP INDEX app_messages_topic;
DROP INDEX app_messages_of_talk;
CREATE INDEX app_messages_unread ON app_messages (operator, chat, id, group_key)
    WHERE kind = 'message' AND sender = 'assistant' AND via = '';
ALTER TABLE app_jobs DROP COLUMN talk;
ALTER TABLE app_groups DROP COLUMN talk;
ALTER TABLE app_groups DROP COLUMN chat;
ALTER TABLE app_messages DROP COLUMN topic;
ALTER TABLE app_messages DROP COLUMN talk;
DROP INDEX app_chats_small;
DROP INDEX app_chats_client;
ALTER TABLE app_chats DROP COLUMN told;
ALTER TABLE app_chats DROP COLUMN touched;
ALTER TABLE app_chats DROP COLUMN deleted_at;
ALTER TABLE app_chats DROP COLUMN archived_at;
ALTER TABLE app_chats DROP COLUMN created_at;
ALTER TABLE app_chats DROP COLUMN small;
ALTER TABLE app_chats DROP COLUMN topic_rev;
ALTER TABLE app_chats DROP COLUMN named_by;
ALTER TABLE app_chats DROP COLUMN client_id;
ALTER TABLE app_operators DROP COLUMN talks_from;
