-- The console's brain page lists sessions (brain.session items) and reads
-- each one's turns and end by thread.
CREATE INDEX items_type ON items (type, id);
CREATE INDEX items_thread ON items (thread, type) WHERE thread <> '';
