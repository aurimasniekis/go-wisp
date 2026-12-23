DELETE FROM app_events WHERE type = 'inner' AND EXISTS (SELECT 1 FROM app_messages m
    WHERE m.operator = app_events.operator AND m.id = app_events.ref AND m.kind = 'worker');
DELETE FROM app_messages WHERE kind = 'worker';
DROP INDEX app_messages_workers;
ALTER TABLE app_operators DROP COLUMN workers_from;
