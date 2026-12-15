-- Every restart restored each saved brain session with a brain.restored item,
-- and a thread whose conversation had ended got a new, empty one for it. Those
-- conversations go; the items stay in their thread's history.
DELETE FROM conversations
 WHERE origin = 'brain'
   AND NOT EXISTS (SELECT 1 FROM items WHERE items.conversation = conversations.id AND items.type <> 'brain.restored')
   AND NOT EXISTS (SELECT 1 FROM feedback WHERE feedback.conversation_id = conversations.id);
UPDATE items SET conversation = ''
 WHERE type = 'brain.restored' AND conversation <> ''
   AND conversation NOT IN (SELECT id FROM conversations);
UPDATE conversations SET follows = ''
 WHERE follows <> '' AND follows NOT IN (SELECT id FROM conversations);
