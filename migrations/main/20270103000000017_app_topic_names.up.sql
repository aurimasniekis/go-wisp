-- A topic that the operator made without a title gets one from the model, once
-- (docs/ios-app.md, "Sorting and naming a talk"): how often it was asked; NULL:
-- no name is wanted of it.
ALTER TABLE app_chats ADD COLUMN naming INTEGER;
