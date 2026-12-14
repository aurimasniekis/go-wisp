-- A conversation's page shows the sessions its turns ran in, which are found by span.
CREATE INDEX items_span ON items (span) WHERE span <> '';
