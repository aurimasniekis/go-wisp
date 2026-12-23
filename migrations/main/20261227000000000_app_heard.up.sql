-- A transcript over the row's limit, whole: the row's text has its beginning
-- and the Front gets it all, also after a restart (docs/ios-app.md, "Text").
ALTER TABLE app_messages ADD COLUMN heard TEXT NOT NULL DEFAULT '';
