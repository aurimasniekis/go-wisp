CREATE TABLE schema_migrations (
    version INTEGER NOT NULL PRIMARY KEY,
    name TEXT NOT NULL,
    checksum TEXT NOT NULL,
    applied_at INTEGER NOT NULL
) STRICT;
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
, conversation TEXT NOT NULL DEFAULT '') STRICT;
CREATE TABLE meta (
    key        TEXT PRIMARY KEY,
    value      TEXT    NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;
CREATE TABLE resources (
    kind       TEXT    NOT NULL,
    id         TEXT    NOT NULL,
    position   INTEGER NOT NULL DEFAULT 0,
    doc        TEXT    NOT NULL,
    revision   INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    updated_by TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (kind, id)
) STRICT;
CREATE TABLE prompts (
    id          TEXT PRIMARY KEY,
    name        TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    revision    INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
) STRICT;
CREATE TABLE prompt_versions (
    id           TEXT PRIMARY KEY,
    prompt_id    TEXT    NOT NULL REFERENCES prompts (id) ON DELETE CASCADE,
    number       INTEGER NOT NULL,          -- 0 while a draft
    state        TEXT    NOT NULL CHECK (state IN ('draft', 'published')),
    body         TEXT    NOT NULL,
    notes        TEXT    NOT NULL DEFAULT '',
    sha256       TEXT    NOT NULL,
    revision     INTEGER NOT NULL DEFAULT 1,
    created_at   INTEGER NOT NULL,
    created_by   TEXT    NOT NULL DEFAULT '',
    published_at INTEGER,
    published_by TEXT    NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE secrets (
    name        TEXT PRIMARY KEY,
    description TEXT    NOT NULL DEFAULT '',
    value_enc   BLOB    NOT NULL,
    version     INTEGER NOT NULL DEFAULT 1,
    rotated_at  INTEGER NOT NULL,
    revision    INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    updated_by  TEXT    NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE conversations (
    id         TEXT PRIMARY KEY,
    operator   TEXT    NOT NULL,
    origin     TEXT    NOT NULL,           -- operator, call, brain, event, api
    source     TEXT    NOT NULL DEFAULT '', -- the first source
    started_at INTEGER NOT NULL,
    last_at    INTEGER NOT NULL,
    ended_at   INTEGER,
    follows    TEXT    NOT NULL DEFAULT '',
    live       INTEGER NOT NULL DEFAULT 0,  -- a call: it ends when the call ends
    playground INTEGER NOT NULL DEFAULT 0,
    summary    TEXT    NOT NULL DEFAULT '{}'
) STRICT;
CREATE TABLE feedback (
    id              TEXT PRIMARY KEY,
    conversation_id TEXT    NOT NULL REFERENCES conversations (id),
    item_id         TEXT    NOT NULL DEFAULT '',
    parent_id       TEXT    NOT NULL DEFAULT '',
    author          TEXT    NOT NULL,
    rating          TEXT    NOT NULL DEFAULT '' CHECK (rating IN ('', 'good', 'bad')),
    labels          TEXT    NOT NULL DEFAULT '[]',
    body            TEXT    NOT NULL DEFAULT '',
    state           TEXT    NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'acknowledged', 'resolved', 'wont_fix')),
    resolution      TEXT    NOT NULL DEFAULT '',
    revision        INTEGER NOT NULL DEFAULT 1,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
) STRICT;
CREATE TABLE accounts (
    id             TEXT    NOT NULL PRIMARY KEY,
    username       TEXT    NOT NULL UNIQUE,      -- lower-case
    display_name   TEXT    NOT NULL DEFAULT '',
    password_hash  TEXT    NOT NULL DEFAULT '',  -- PHC string; empty: SSO only
    totp_secret    BLOB,                         -- sealed (keyring purpose totp)
    totp_enabled   INTEGER NOT NULL DEFAULT 0,
    totp_last_step INTEGER NOT NULL DEFAULT 0,
    role           TEXT    NOT NULL DEFAULT 'admin',
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
);
CREATE TABLE account_recovery_codes (
    account_id TEXT    NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    id         TEXT    NOT NULL,
    digest     BLOB    NOT NULL,
    used_at    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, id)
);
CREATE TABLE account_identities (
    issuer     TEXT    NOT NULL,
    subject    TEXT    NOT NULL,
    account_id TEXT    NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    email      TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    PRIMARY KEY (issuer, subject)
);
CREATE TABLE audio (
    id          TEXT    NOT NULL PRIMARY KEY,
    sha256      TEXT    NOT NULL,             -- the CAS key
    format      TEXT    NOT NULL,             -- wav, ogg
    rate        INTEGER NOT NULL,             -- samples per second
    duration_ms INTEGER NOT NULL,
    size        INTEGER NOT NULL,             -- bytes
    created_at  INTEGER NOT NULL
);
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
CREATE TABLE account_operators (
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    operator   TEXT NOT NULL,
    PRIMARY KEY (account_id, operator)
) STRICT;
CREATE TABLE brain_sessions (
    operator TEXT    NOT NULL,
    thread   TEXT    NOT NULL,
    state    TEXT    NOT NULL,
    started  INTEGER NOT NULL, -- unix microseconds
    updated  INTEGER NOT NULL, -- unix microseconds
    doc      TEXT    NOT NULL,
    PRIMARY KEY (operator, thread)
) STRICT;
CREATE TABLE app_operators (
    operator    TEXT    NOT NULL PRIMARY KEY,
    next_id     INTEGER NOT NULL DEFAULT 1,  -- the next row's id, over all chats
    last_at     INTEGER NOT NULL DEFAULT 0,  -- the newest row's time: none is earlier than the one before it
    next_chat   INTEGER NOT NULL DEFAULT 2,  -- 1 is the Quick Chat
    removed_to  INTEGER NOT NULL DEFAULT 0,  -- rows up to this id are gone
    pruned_to   INTEGER NOT NULL DEFAULT 0,  -- the operator's events up to this seq are gone
    opened_at   INTEGER,                     -- the first snapshot
    follow_from TEXT    NOT NULL DEFAULT '', -- items (ULIDs) before it give no rows
    followed    TEXT    NOT NULL DEFAULT ''  -- the newest item that was read
, inner_from TEXT NOT NULL DEFAULT '', workers_from TEXT NOT NULL DEFAULT '', talks_from INTEGER NOT NULL DEFAULT 0) STRICT;
CREATE TABLE app_chats (
    operator    TEXT    NOT NULL,
    id          INTEGER NOT NULL,
    kind        TEXT    NOT NULL,            -- quick
    title       TEXT    NOT NULL DEFAULT '',
    rev         INTEGER NOT NULL DEFAULT 1,  -- of read_up_to, taken_up_to and the unread count
    read_up_to  INTEGER NOT NULL DEFAULT 0,
    taken_up_to INTEGER NOT NULL DEFAULT 0, client_id INTEGER, named_by TEXT NOT NULL DEFAULT '', topic_rev INTEGER NOT NULL DEFAULT 0, small INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL DEFAULT 0, archived_at INTEGER, deleted_at INTEGER, touched INTEGER NOT NULL DEFAULT 0, told INTEGER NOT NULL DEFAULT 0, naming INTEGER,
    PRIMARY KEY (operator, id)
) STRICT;
CREATE TABLE app_messages (
    operator          TEXT    NOT NULL,
    id                INTEGER NOT NULL CHECK (id BETWEEN 1 AND 2147483647),
    chat              INTEGER NOT NULL,
    kind              TEXT    NOT NULL,             -- message
    rev               INTEGER NOT NULL DEFAULT 1,
    at                INTEGER NOT NULL,             -- held no earlier than the row before it
    stored_at         INTEGER NOT NULL,             -- the clock when it was stored, for ages
    sender            TEXT    NOT NULL,             -- operator, assistant, system
    via               TEXT    NOT NULL DEFAULT '',  -- telegram, web; empty: said in the app
    client_id         INTEGER,
    reply_to          INTEGER,                      -- a row's id, which may be gone
    text              TEXT    NOT NULL DEFAULT '',
    format            TEXT    NOT NULL DEFAULT '',  -- plain, markdown
    group_key         TEXT    NOT NULL DEFAULT '',
    group_index       INTEGER NOT NULL DEFAULT 0,
    group_size        INTEGER NOT NULL DEFAULT 0,
    file              TEXT    NOT NULL DEFAULT '',  -- app_files
    transcript        TEXT    NOT NULL DEFAULT '',  -- pending, done, failed
    transcript_reason TEXT    NOT NULL DEFAULT '',
    state             TEXT    NOT NULL DEFAULT '',  -- queued, taken, done, failed; the operator's rows only
    progress          TEXT    NOT NULL DEFAULT '',
    ref               TEXT    NOT NULL DEFAULT '',  -- the Front's message id, or the item a row was made from
    written           INTEGER,                      -- the time the Front gets
    tries             INTEGER NOT NULL DEFAULT 0,   -- how often the Front got it
    re                TEXT    NOT NULL DEFAULT '',  -- a delivery: the Front's id of the message or note it answers
    turn              TEXT    NOT NULL DEFAULT '',  -- a delivery: its Front turn, its number in it,
    n                 INTEGER NOT NULL DEFAULT 0,   -- and the row's number in the delivery
    part              INTEGER NOT NULL DEFAULT 0, heard TEXT NOT NULL DEFAULT '', job TEXT NOT NULL DEFAULT '', "inner" TEXT NOT NULL DEFAULT '', changed_by TEXT NOT NULL DEFAULT '', talk INTEGER NOT NULL DEFAULT 0, topic INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (operator, id)
) STRICT;
CREATE TABLE app_groups (
    operator  TEXT    NOT NULL,
    key       TEXT    NOT NULL,
    size      INTEGER NOT NULL,
    first_id  INTEGER NOT NULL,
    at        INTEGER NOT NULL,
    stored_at INTEGER NOT NULL,            -- the clock when the first row was stored
    used      INTEGER NOT NULL DEFAULT 0, chat INTEGER NOT NULL DEFAULT 1, talk INTEGER NOT NULL DEFAULT 0,  -- the indexes a row was stored for, one bit each
    PRIMARY KEY (operator, key)
) STRICT;
CREATE TABLE app_sends (
    operator  TEXT    NOT NULL,
    client_id INTEGER NOT NULL,
    id        INTEGER NOT NULL,
    chat      INTEGER NOT NULL,
    at        INTEGER NOT NULL,
    file      TEXT    NOT NULL DEFAULT '',  -- the file as it was answered, JSON
    PRIMARY KEY (operator, client_id)
) STRICT;
CREATE TABLE app_files (
    operator      TEXT    NOT NULL,
    file          TEXT    NOT NULL,             -- the attachment's id
    kind          TEXT    NOT NULL,             -- photo, document, audio, animation, voice, video, thumbnail
    name          TEXT    NOT NULL DEFAULT '',
    mime          TEXT    NOT NULL DEFAULT '',
    detected_mime TEXT    NOT NULL DEFAULT '',
    size          INTEGER NOT NULL,
    width         INTEGER,
    height        INTEGER,
    duration      INTEGER,                      -- whole seconds; 0 is valid
    waveform      TEXT    NOT NULL DEFAULT '',  -- base64
    picture       TEXT    NOT NULL DEFAULT '',  -- a thumbnail: the file it shows
    created_at    INTEGER NOT NULL,
    sent_at       INTEGER,                      -- when a row first named it
    gone_at       INTEGER,                      -- when its bytes were deleted
    PRIMARY KEY (operator, file)
) STRICT;
CREATE TABLE app_events (
    seq      INTEGER PRIMARY KEY AUTOINCREMENT,
    operator TEXT    NOT NULL,
    nonce    TEXT    NOT NULL,
    at       INTEGER NOT NULL,
    type     TEXT    NOT NULL,  -- message, read, removed
    ref      INTEGER NOT NULL   -- the row's id, the chat's id, or up to which row all are gone
) STRICT;
CREATE TABLE app_jobs (
    operator  TEXT    NOT NULL,
    thread    TEXT    NOT NULL,
    source    TEXT    NOT NULL,            -- answered there, in the same form (text or voice)
    message   INTEGER NOT NULL,
    chat      INTEGER NOT NULL,
    asked_out INTEGER NOT NULL DEFAULT 0, talk INTEGER NOT NULL DEFAULT 0,  -- its open question was asked outside the app too
    PRIMARY KEY (operator, thread)
) STRICT;
CREATE TABLE app_threads (
    operator   TEXT    NOT NULL,
    thread     TEXT    NOT NULL,
    via        TEXT    NOT NULL DEFAULT '',  -- the channel it was asked on, when that isn't the app
    session    INTEGER NOT NULL DEFAULT 0,   -- its session_start row; 0: it was begun before inner_from
    started_at INTEGER NOT NULL DEFAULT 0,
    tools      INTEGER NOT NULL DEFAULT 0,
    workers    INTEGER NOT NULL DEFAULT 0,
    active_ms  INTEGER NOT NULL DEFAULT 0,
    turn_end   TEXT    NOT NULL DEFAULT '',  -- the last brain.turn_end item that active_ms has
    PRIMARY KEY (operator, thread)
) STRICT;
CREATE TABLE auth_sessions (
    id            TEXT    NOT NULL PRIMARY KEY,
    digest        BLOB    NOT NULL UNIQUE,
    csrf_secret   BLOB    NOT NULL,
    user_id       TEXT    NOT NULL,
    method        TEXT    NOT NULL,
    provider      TEXT    NOT NULL,
    scope         TEXT    NOT NULL,
    auth_at       INTEGER NOT NULL,
    mfa_at        INTEGER NOT NULL,
    limited       INTEGER NOT NULL CHECK (limited IN (0, 1)),
    created_at    INTEGER NOT NULL,
    last_seen_at  INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    ip            TEXT    NOT NULL,
    user_agent    TEXT    NOT NULL,
    data          TEXT    NOT NULL,
    revoked_at    INTEGER NOT NULL,
    revoke_reason TEXT    NOT NULL
) STRICT;
CREATE TABLE auth_api_tokens (
    id           TEXT    NOT NULL PRIMARY KEY,
    digest       BLOB    UNIQUE,
    name         TEXT    NOT NULL,
    owner_id     TEXT    NOT NULL,
    parent_id    TEXT    NOT NULL,
    purpose      TEXT    NOT NULL,
    hint         TEXT    NOT NULL,
    scope        TEXT    NOT NULL,
    cidrs        TEXT    NOT NULL,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL,
    last_used_ip TEXT    NOT NULL,
    revoked_at   INTEGER NOT NULL,
    public_id    TEXT
) STRICT;
CREATE TABLE auth_oidc_states (
    state_digest   BLOB    NOT NULL PRIMARY KEY,
    nonce_digest   BLOB    NOT NULL,
    binding_digest BLOB    NOT NULL,
    verifier       BLOB    NOT NULL,
    provider_id    TEXT    NOT NULL,
    purpose        TEXT    NOT NULL,
    return_to      TEXT    NOT NULL,
    user_id        TEXT    NOT NULL,
    session_id     TEXT    NOT NULL,
    redirect_uri   TEXT    NOT NULL,
    reauth         INTEGER NOT NULL CHECK (reauth IN (0, 1)),
    started_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL
) STRICT;
CREATE TABLE auth_login_throttle (
    key             TEXT    NOT NULL PRIMARY KEY,
    failures        INTEGER NOT NULL,
    last_failure_at INTEGER NOT NULL,
    pending         INTEGER NOT NULL,
    last_attempt_at INTEGER NOT NULL,
    started         INTEGER NOT NULL
) STRICT;
CREATE TABLE changes (
    seq     INTEGER PRIMARY KEY AUTOINCREMENT,
    at      INTEGER NOT NULL,
    scope   TEXT    NOT NULL DEFAULT '',
    type    TEXT    NOT NULL,
    id      TEXT    NOT NULL,
    action  TEXT    NOT NULL,
    version INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE TABLE keyring_keys (
    purpose    TEXT    NOT NULL,
    version    INTEGER NOT NULL CHECK (version > 0),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB,
    created_at INTEGER NOT NULL,
    retired_at INTEGER,
    PRIMARY KEY (purpose, version)
) STRICT;
CREATE TABLE keyring_canary (
    id         INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB    NOT NULL
) STRICT;
CREATE TABLE memory_blobs (scope TEXT NOT NULL, sum TEXT NOT NULL, data BLOB NOT NULL, touched_at INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (scope, sum)) STRICT;
CREATE TABLE memory_heads (scope TEXT NOT NULL PRIMARY KEY, rev TEXT NOT NULL) STRICT;
CREATE TABLE audit_events (
	seq INTEGER PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	at INTEGER NOT NULL,
	action TEXT NOT NULL,
	outcome TEXT NOT NULL,
	reason TEXT NOT NULL,
	actor_kind TEXT NOT NULL,
	actor_id TEXT NOT NULL,
	actor_name TEXT NOT NULL,
	actor_via TEXT NOT NULL,
	actor_run TEXT NOT NULL,
	actor_channel TEXT NOT NULL,
	target_kind TEXT NOT NULL,
	target_id TEXT NOT NULL,
	target_name TEXT NOT NULL,
	request_id TEXT NOT NULL,
	correlation_id TEXT NOT NULL,
	ip TEXT NOT NULL,
	user_agent TEXT NOT NULL,
	via TEXT NOT NULL,
	details TEXT NOT NULL,
	sealed BLOB NOT NULL,
	prev_hash BLOB NOT NULL,
	hash BLOB NOT NULL
) STRICT;
CREATE TABLE audit_prune (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	through_seq INTEGER NOT NULL,
	through_hash BLOB NOT NULL,
	through_at INTEGER NOT NULL,
	pruned INTEGER NOT NULL
) STRICT;
CREATE TABLE app_talks (
    operator TEXT    NOT NULL,
    id       INTEGER NOT NULL,
    state    TEXT    NOT NULL,             -- open, ended, sorted
    ended_at INTEGER,
    topic    INTEGER NOT NULL DEFAULT 0,   -- once sorted
    title    TEXT    NOT NULL DEFAULT '',  -- as it was sorted
    keep     INTEGER,                      -- 1: a topic of its own, 0: small things
    why      TEXT    NOT NULL DEFAULT '',
    model    TEXT    NOT NULL DEFAULT '',
    cost     REAL    NOT NULL DEFAULT 0,   -- US dollars
    tries    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (operator, id)
) STRICT;
CREATE TABLE app_dropped (
    operator TEXT    NOT NULL,
    turn     TEXT    NOT NULL,
    n        INTEGER NOT NULL,
    at       INTEGER NOT NULL,
    PRIMARY KEY (operator, turn, n)
) STRICT;
INSERT INTO "schema_migrations" VALUES(20261214000000000,'create_front','49a7327d3166223dd385ba1363a877b19cac30f6eb5cf24173180413c29ab63f',1798488201364);
INSERT INTO "schema_migrations" VALUES(20261215000000000,'console','01890861ad1b68ae672633a6edf986ca8ed26672205e5fa767dfd10db7dd6733',1798488201365);
INSERT INTO "schema_migrations" VALUES(20261215000000001,'changefeed','',1798488201365);
INSERT INTO "schema_migrations" VALUES(20261215000000002,'keyring','',1798488201365);
INSERT INTO "schema_migrations" VALUES(20261216000000000,'items_span','e3651bf245eb0866a7e0031dfdb2fe323bc9353c6c28ba709aeb85a92b084ddd',1798488201365);
INSERT INTO "schema_migrations" VALUES(20261217000000000,'accounts','028657c7d5317d57862e5646092770574d532725dfa3c86f9d6ac82a3e9ea1f0',1798488201366);
INSERT INTO "schema_migrations" VALUES(20261217000000001,'auth','',1798488201366);
INSERT INTO "schema_migrations" VALUES(20261218000000000,'voice','1b35de1bc975925496243badf2da4ad1a2c149380f181fff72c34d3b128d9251',1798488201366);
INSERT INTO "schema_migrations" VALUES(20261219000000000,'account_operators','8d25466f6e1ff895320784a41e799c642b1487e7c71f68561a0f3b1063a1223d',1798488201367);
INSERT INTO "schema_migrations" VALUES(20261220000000000,'items_brain','5c1bbc910f581ad2c5d6898954a02e39b85f6432fdf76549845804a51e43981c',1798488201367);
INSERT INTO "schema_migrations" VALUES(20261221000000000,'brain_sessions','3bb3fa4b06e89951e9f01a864e5de4e9f26a2c2a438c5f37167fd5fd0c1be494',1798488201367);
INSERT INTO "schema_migrations" VALUES(20261222000000001,'mcp_for','',1798488201367);
INSERT INTO "schema_migrations" VALUES(20261223000000000,'no_abilities','0139e4f8f4b77fa222f22c9cbb67a96936ac066b982f60bc5ae268e591d8af77',1798488201367);
INSERT INTO "schema_migrations" VALUES(20261224000000000,'restored_conversations','9c46a79618dfc80cb3dda5af1f4ae24b58c73fc430c67d5d7d144479d3e42d6b',1798488201367);
INSERT INTO "schema_migrations" VALUES(20261225000000000,'memory','0f2f60b2ffa0e0f51c4aef9e74827899f0cdcb7381028dbbc621742dbcfc3109',1798488201367);
INSERT INTO "schema_migrations" VALUES(20261226000000000,'app_log','a78d082b18303ba45e832789bc30fa9a934f0d7ef5facc41f5c53eca458fcd27',1798488201368);
INSERT INTO "schema_migrations" VALUES(20261227000000000,'app_heard','40cd6ce26c69e75e9e23fa2ed5e47f5233881cb5942610057f13040d6b9bcbbf',1798488201368);
INSERT INTO "schema_migrations" VALUES(20261228000000011,'app_taken','6bb3df60fb6f16ad39f4b0bdee9a9a04a4429a486a87c57a8490e4d11faf7fbf',1798488201369);
INSERT INTO "schema_migrations" VALUES(20261229000000012,'app_inner','c456441be9f6c88cbd3901957d5d8570cec503824ed81e806e228a1b794cb635',1798488201370);
INSERT INTO "schema_migrations" VALUES(20261230000000013,'app_workers','b1cdde80a69c845a28e57e0b9e15cba416a97ff6bc8af4cdfe3990276eceb259',1798488201371);
INSERT INTO "schema_migrations" VALUES(20261231000000014,'go_x_data','',1798488201378);
INSERT INTO "schema_migrations" VALUES(20270101000000015,'audit','',1798488201378);
INSERT INTO "schema_migrations" VALUES(20270102000000016,'app_topics','4bcf712b545e38d7c3d65cb2107f734b1c5acad3e2d335acccd461c6a7a10066',1798488201385);
INSERT INTO "schema_migrations" VALUES(20270103000000017,'app_topic_names','553341bc19f5a896b348219a6e64bc234ed046263840acc72b490728e3a23a88',1798488201386);
INSERT INTO "meta" VALUES('auth.recovery_key','AQAAAAFkaAojm/jyu4Ov9QMpQ/HNhM0c0bY0kmtuW9S7CG0m16oU6coo2Wc14YUnuARCITG1SkbUuLO8SpqpsGg=',1798488201413852);
INSERT INTO "accounts" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','sam','Sam Example','$argon2id$v=19$m=65536,t=3,p=2$V8xr6FaCmF9jRa4RYb9LSQ$9stLpzMLadShGTcJH4piMb/nSsX4KonIn8VP4b1ksqs',X'010000000182C6797848E4023441F7DAB26D1F37A79070B09B359EB3079F4223E4B112AAFE61323DF659A28B6B055D1BDB9FCADF6E',1,59949606,'admin',1798488201505957,1798488201599037);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.0',X'2CD7CDCD073098950C19DEF91E2B5E81AFE3DB22ADB5A25170141974FEF2F64E',0);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.1',X'659D59E38CFED2C956E2B79164A858A960A786AB7E0EA544504009544FBFCA7E',0);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.2',X'AA993DC760E95BEDB1F9DD30C45BE6D0A19A36680CA5B5341045A3FE70AB6FB6',0);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.3',X'FD21B9D1541EC73A006BFE0258C01B52D5643C536853ADC27F2E547E2C031607',0);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.4',X'895D8BB7C122E7D3DE39231A5CA0861B81FC9E8BE69427ED8CD0CBB03C61E668',0);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.5',X'A36CED405F352F14D9A3EAB7A8E6888D6803E0FB2754569A3C0804A3B49F6913',0);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.6',X'BCF30AD9172CE9D360D54024B5672E0A413CB660EECBBB35C175B3AB80469646',0);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.7',X'C1BF853FB907618F4ACE9876CB6826F390281E0BDD94A42740767EC058A98ED7',0);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.8',X'A67E0EC77A4D1126634038E544914B7CA8508E4CA976CAB90B8511573BB0507F',0);
INSERT INTO "account_recovery_codes" VALUES('01MAZ40691AJ7X1ZE6TQ6MG7GK','dnwmuxsqscdk.9',X'4DF8EC506A5668E34BC0AD5F100C1D5D9E71FA06515B965461D706A11D33A1E6',0);
INSERT INTO "account_identities" VALUES('http://127.0.0.1:38403','user-1','01MAZ40691AJ7X1ZE6TQ6MG7GK','',1798488201598222);
INSERT INTO "auth_sessions" VALUES('01maz4065a8zvghcpf01ac8zev',X'0100000001EEB9BA18A78B38468A50D396B63172FC6FA8A7B058C75AB6C8C8ED48BF502056',X'772CDAD71C9391196F7A92C840F2B8230CD1A9D91EBA27A503DB51C0057C60C8','01MAZ40691AJ7X1ZE6TQ6MG7GK','password','','',1798488201386,0,0,1798488201386,1798488201386,1798531401386,'192.0.2.1','','null',1798488201386,'rotated');
INSERT INTO "auth_sessions" VALUES('01maz4065a8zvghcpf01ac8zfp',X'01000000012BEB4766B2AD3406EAED908505714820D62D897837A779A5DF6F2BDD895DFF61',X'90E1687F8578FA216A62E0E361970934CC03ECD8124DE877556B9158E7476B72','01MAZ40691AJ7X1ZE6TQ6MG7GK','password','','',1798488201386,1798488201386,0,1798488201386,1798488201386,1798531401386,'192.0.2.1','','null',0,'');
INSERT INTO "auth_api_tokens" VALUES('01maz4065a8zvghcpf01ac8zp7',X'010000000149537BB5D2CB6200769EB0379079497D19499215318F74CAC1731B6E4817B3DE','phone','01MAZ40691AJ7X1ZE6TQ6MG7GK','','','RAUM','{"permissions":[{"object":"*","action":"*"}]}','',1798488201386,1801080201386,1798488201386,'192.0.2.1',0,NULL);
INSERT INTO "auth_login_throttle" VALUES('ip:192.0.2.1',0,1798488201386,0,1798488201386,2);
INSERT INTO "keyring_keys" VALUES('secret',1,'local:08cb933b9882a1c6',X'012E7D4CDB1A577DEFCBA260289BA64684115FDD3F9F654AC06BE156CB6493F8EF54E21A9A312870A936ADEE26F34398C1C196B7F1DBC3D34434AA403D',1798488201386,NULL);
INSERT INTO "keyring_keys" VALUES('session',1,'local:08cb933b9882a1c6',X'01C82F685FF3FFD123974C4E364797EEA1B14A04DE85ECCAFB07C6BB2A64FA88FDD53BA77D30BF5C57EC7F102BC060675359F695EE8500647F2BC3BFDE',1798488201386,NULL);
INSERT INTO "keyring_keys" VALUES('token',1,'local:08cb933b9882a1c6',X'017F3EEACAC40FF62A5A49A13F59C07189637206B8A29D2165DAB59C3A721E32967354F47D176315E048EA253FC814F2AEA95C29FBBC4702BF3365F49F',1798488201386,NULL);
INSERT INTO "keyring_keys" VALUES('totp',1,'local:08cb933b9882a1c6',X'01B0E652EC7808DD9E5E21764ADD1B469AE7F50D1B22535D5080E647CCE8E04319C751AE4037E8DDD6CDBB4A86B6C626559C7459FB55A2ABAB0641C895',1798488201386,NULL);
INSERT INTO "keyring_keys" VALUES('auth',1,'local:08cb933b9882a1c6',X'01317C739BAD6A4253370FA704FBC1F98D86297D0DAFCBA1D76D69307C632ADB2EDAACE1639FBD757A20E3C5A2790D29A15EB57997B0CEC5817A799F42',1798488201387,NULL);
INSERT INTO "keyring_keys" VALUES('telegram',1,'local:08cb933b9882a1c6',X'01F221B85F6FC4FA04CFC99808161D43AF196F0B0AA78A7EF2D2B51666A192F81F221C85D6B21C12DD7BFF91F9A1EDD9DAF57CA2C2F407ADF64A405CDE',1798488201387,NULL);
INSERT INTO "keyring_keys" VALUES('audit',1,'local:08cb933b9882a1c6',X'017049C5401D19436BBC07A6DB5D65C5FA039497691C672FCA116FE0E085B15C094C777B325909C6C60CBE07AE5C0168650422F91EC5840B311B488AAC',1798488201387,NULL);
INSERT INTO "keyring_canary" VALUES(1,'local:08cb933b9882a1c6',X'0164173BDAF01C2253382F39DB7E699B06AD1C667B63D765D705E39B01697D40347DDC7D2A3A3F4901A46E013052A84BAAF60AE02DBF022B81267E4713E64504A93C9F81E651BEC8A579C983BAEFE39BB4C9D330219D6E34B911F290FCB0C6C0B6');
INSERT INTO "audit_events" VALUES(1,'01MAZ406BV7HSV72E30X5T3F1F',1798488201595,'login','success','','user','01MAZ40691AJ7X1ZE6TQ6MG7GK','sam','','','','','','','','','192.0.2.1','','http','{}',X'010000000125658FC4696AD63457BBF1BF3D4C6EC0D337DD51F22245B15C588FCF5332670CB77533B10BD96AE4D171B811BCD2FFDAD9A3E1CFAD147756AAD6670A27453722F684542BFE53F676798CE39C767434',X'0000000000000000000000000000000000000000000000000000000000000000',X'8649BB1AD91CDD3F8BD94B090B8DBCE69FB2BB5EDB2AC37B8D222E7ABF083636');
INSERT INTO "audit_events" VALUES(2,'01MAZ406BY67J08VVDF32KMSV0',1798488201598,'identity.link','success','','user','01MAZ40691AJ7X1ZE6TQ6MG7GK','sam','','','','identity','06723e5fb3d7c5c6bbace0272442f669','','','','192.0.2.1','','http','{}',X'01000000013F0829F6FBE5F64716B01FCC26332CC1464BF67C4B2B010A0FF06DAD18BDCCEE3795C7AB6E46CC800B90B0A20CF5C84530BEFE5D760B8DE56EAB94934C158496F6AEDBE2112B98591E274B2BA13A3EC2AB',X'8649BB1AD91CDD3F8BD94B090B8DBCE69FB2BB5EDB2AC37B8D222E7ABF083636',X'0961EEFA1A5F4C31821D19E6A87C035687C98E92BEB887CCC9FAE2CF48ED7FC6');
INSERT INTO "audit_events" VALUES(3,'01MAZ406BY67J08VVDF32KMSWB',1798488201598,'mfa.enroll_begin','success','','user','01MAZ40691AJ7X1ZE6TQ6MG7GK','sam','','','','','','','','','192.0.2.1','','http','{}',X'',X'0961EEFA1A5F4C31821D19E6A87C035687C98E92BEB887CCC9FAE2CF48ED7FC6',X'9439C783BFCEC37CECB187FDED5CD1A6E5BBE37B97FC25E4EF5FC502DDDB1C98');
INSERT INTO "audit_events" VALUES(4,'01MAZ406BZ401YFGM2ZV4QAFC8',1798488201599,'mfa.enable','success','','user','01MAZ40691AJ7X1ZE6TQ6MG7GK','sam','','','','','','','','','192.0.2.1','','http','{}',X'',X'9439C783BFCEC37CECB187FDED5CD1A6E5BBE37B97FC25E4EF5FC502DDDB1C98',X'CAECFC98787D5A6039273CA9126B5E49C9A40830601CF28F709DBBDBD34C840B');
CREATE INDEX items_trace_id ON items (trace, id);
CREATE UNIQUE INDEX prompt_versions_draft ON prompt_versions (prompt_id) WHERE state = 'draft';
CREATE UNIQUE INDEX prompt_versions_number ON prompt_versions (prompt_id, number) WHERE state = 'published';
CREATE INDEX conversations_operator ON conversations (operator, started_at DESC);
CREATE INDEX conversations_open ON conversations (operator, source) WHERE ended_at IS NULL;
CREATE INDEX items_conversation ON items (conversation, id) WHERE conversation <> '';
CREATE INDEX feedback_conversation ON feedback (conversation_id, id);
CREATE INDEX feedback_state ON feedback (state, id);
CREATE INDEX items_span ON items (span) WHERE span <> '';
CREATE INDEX account_identities_account ON account_identities (account_id);
CREATE INDEX audio_sha256 ON audio (sha256);
CREATE INDEX voice_lines_key ON voice_lines (voice, key);
CREATE INDEX voice_lines_category ON voice_lines (voice, category) WHERE category <> '';
CREATE INDEX items_type ON items (type, id);
CREATE INDEX items_thread ON items (thread, type) WHERE thread <> '';
CREATE INDEX app_messages_chat ON app_messages (operator, chat, id);
CREATE INDEX app_messages_ref ON app_messages (operator, ref) WHERE ref <> '';
CREATE UNIQUE INDEX app_messages_delivery ON app_messages (operator, turn, n, part) WHERE turn <> '';
CREATE INDEX app_messages_file ON app_messages (operator, file) WHERE file <> '';
CREATE INDEX app_messages_re ON app_messages (operator, re) WHERE re <> '';
CREATE INDEX app_messages_open ON app_messages (operator, id) WHERE state IN ('queued', 'taken');
CREATE INDEX app_files_picture ON app_files (operator, picture) WHERE picture <> '';
CREATE INDEX app_files_unsent ON app_files (operator, created_at) WHERE sent_at IS NULL AND gone_at IS NULL AND picture = '';
CREATE INDEX app_events_operator ON app_events (operator, seq);
CREATE INDEX app_messages_taken ON app_messages (operator, chat, id) WHERE sender = 'operator';
CREATE INDEX app_messages_talk ON app_messages (operator, chat, id) WHERE kind = 'message';
CREATE INDEX app_messages_sessions ON app_messages (operator, id) WHERE kind = 'session_start';
CREATE INDEX app_events_talk ON app_events (operator, seq) WHERE type <> 'inner';
CREATE INDEX app_messages_workers ON app_messages (operator, id) WHERE kind = 'worker';
CREATE INDEX auth_sessions_user ON auth_sessions (user_id, created_at);
CREATE INDEX auth_sessions_scope ON auth_sessions (scope) WHERE scope <> '';
CREATE UNIQUE INDEX auth_api_tokens_public_id ON auth_api_tokens (public_id);
CREATE INDEX auth_api_tokens_owner ON auth_api_tokens (owner_id, created_at);
CREATE INDEX auth_api_tokens_parent ON auth_api_tokens (parent_id);
CREATE INDEX auth_oidc_states_expires ON auth_oidc_states (expires_at);
CREATE INDEX audit_events_at ON audit_events (at);
CREATE INDEX audit_events_action ON audit_events (action, seq);
CREATE INDEX audit_events_actor ON audit_events (actor_id, seq);
CREATE INDEX audit_events_target ON audit_events (target_kind, target_id, seq);
CREATE UNIQUE INDEX app_chats_client ON app_chats (operator, client_id) WHERE client_id IS NOT NULL;
CREATE UNIQUE INDEX app_chats_small ON app_chats (operator) WHERE small = 1 AND deleted_at IS NULL;
CREATE UNIQUE INDEX app_talks_open ON app_talks (operator) WHERE state = 'open';
CREATE INDEX app_messages_of_talk ON app_messages (operator, talk, id) WHERE talk <> 0;
CREATE INDEX app_messages_topic ON app_messages (operator, topic, id) WHERE topic <> 0;
CREATE INDEX app_messages_topic_talk ON app_messages (operator, topic, id) WHERE topic <> 0 AND kind = 'message';
CREATE INDEX app_messages_topic_unread ON app_messages (operator, topic, id, group_key, chat)
    WHERE topic <> 0 AND kind = 'message' AND sender = 'assistant' AND via = '';
CREATE INDEX app_messages_topic_taken ON app_messages (operator, topic, id) WHERE topic <> 0 AND sender = 'operator';
CREATE INDEX app_messages_unread ON app_messages (operator, chat, id, group_key, topic)
    WHERE kind = 'message' AND sender = 'assistant' AND via = '';
