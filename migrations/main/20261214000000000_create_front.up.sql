-- The Front's setup (configuration as data), personas, operators and items.
-- JSON documents are stored as TEXT; docs/front.md describes their shape.

-- One row per setup section: front, prompt, sources, status, abilities,
-- unsayable, register, and seeded (when and from what the setup came).
CREATE TABLE setup (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

-- The base personality and the personas, unmerged.
CREATE TABLE personas (
    id         TEXT PRIMARY KEY,
    layer      TEXT NOT NULL CHECK (layer IN ('base', 'persona')),
    doc        TEXT NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE operators (
    id         TEXT PRIMARY KEY,
    persona_id TEXT NOT NULL REFERENCES personas (id),
    doc        TEXT NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

-- Everything the Front does, in order (see "Items" in docs/front.md).
CREATE TABLE items (
    id        TEXT PRIMARY KEY,
    ts        INTEGER NOT NULL,
    trace     TEXT NOT NULL,
    span      TEXT NOT NULL DEFAULT '',
    parent    TEXT NOT NULL DEFAULT '',
    caused_by TEXT NOT NULL DEFAULT '[]',
    actor     TEXT NOT NULL,
    type      TEXT NOT NULL,
    source    TEXT NOT NULL DEFAULT '',
    thread    TEXT NOT NULL DEFAULT '',
    data      TEXT NOT NULL DEFAULT '{}'
) STRICT;

CREATE INDEX items_trace_id ON items (trace, id);
