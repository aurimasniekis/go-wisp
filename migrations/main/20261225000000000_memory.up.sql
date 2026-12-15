-- What the assistant remembers about its operators (docs/memory.md): the
-- go-x llm/memory SQL backend's tables (memory.SQL.Schema), one collection
-- per operator plus the dreamer's state.
CREATE TABLE memory_blobs (scope TEXT NOT NULL, sum TEXT NOT NULL, data BLOB NOT NULL, touched BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (scope, sum));
CREATE TABLE memory_heads (scope TEXT NOT NULL PRIMARY KEY, rev TEXT NOT NULL);
