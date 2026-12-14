-- Voice (docs/voice.md): stored audio and the voice-line store. The audio's
-- bytes are content-addressed files under <data>/audio (go-x objstore CAS);
-- this table holds what points at them. Times are Unix microseconds.

CREATE TABLE audio (
    id          TEXT    NOT NULL PRIMARY KEY,
    sha256      TEXT    NOT NULL,             -- the CAS key
    format      TEXT    NOT NULL,             -- wav, ogg
    rate        INTEGER NOT NULL,             -- samples per second
    duration_ms INTEGER NOT NULL,
    size        INTEGER NOT NULL,             -- bytes
    created_at  INTEGER NOT NULL
);

CREATE INDEX audio_sha256 ON audio (sha256);

CREATE TABLE voice_lines (
    id             TEXT    NOT NULL PRIMARY KEY,
    voice          TEXT    NOT NULL,          -- the provider's voice id
    key            TEXT    NOT NULL,          -- lower-case words and audio tags
    text           TEXT    NOT NULL,          -- as written, with audio tags
    category       TEXT    NOT NULL DEFAULT '',
    name           TEXT    NOT NULL DEFAULT '', -- a system line's name (stt_down, tts_down)
    provider       TEXT    NOT NULL DEFAULT '',
    model          TEXT    NOT NULL DEFAULT '',
    audio_id       TEXT    NOT NULL REFERENCES audio (id),
    align          TEXT    NOT NULL DEFAULT '[]', -- JSON: [[rune, start_ms, end_ms], …]
    duration_ms    INTEGER NOT NULL,
    plays          INTEGER NOT NULL DEFAULT 0,
    last_played_at INTEGER,
    created_at     INTEGER NOT NULL
);

CREATE INDEX voice_lines_key ON voice_lines (voice, key);
CREATE INDEX voice_lines_category ON voice_lines (voice, category) WHERE category <> '';
