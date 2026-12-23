-- The operator's own rows of a chat, for taken_up_to: it is looked up in every
-- write that touches a chat, and rows of other channels would all be walked over.
CREATE INDEX app_messages_taken ON app_messages (operator, chat, id) WHERE sender = 'operator';
