-- An older version would show inner rows in the chat.
DELETE FROM app_events WHERE type = 'inner';
DELETE FROM app_messages WHERE kind <> 'message';
DROP TABLE app_threads;
DROP INDEX app_events_talk;
DROP INDEX app_messages_sessions;
DROP INDEX app_messages_talk;
ALTER TABLE app_messages DROP COLUMN changed_by;
ALTER TABLE app_messages DROP COLUMN "inner";
ALTER TABLE app_messages DROP COLUMN job;
ALTER TABLE app_operators DROP COLUMN inner_from;
