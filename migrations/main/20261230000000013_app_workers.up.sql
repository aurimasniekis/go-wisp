-- The brain's workers in the iOS app's log (docs/ios-app.md, "Workers"): one
-- inner row per worker, rewritten as it goes on.

-- Items (ULIDs) up to it give no worker rows. What was followed before this
-- version has none: it would come below newer messages.
ALTER TABLE app_operators ADD COLUMN workers_from TEXT NOT NULL DEFAULT '';
UPDATE app_operators SET workers_from = followed;

-- The workers a start compares with what runs.
CREATE INDEX app_messages_workers ON app_messages (operator, id) WHERE kind = 'worker';
