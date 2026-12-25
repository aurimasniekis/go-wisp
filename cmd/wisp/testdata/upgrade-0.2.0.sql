CREATE TABLE schema_migrations (version BIGINT NOT NULL PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, applied_at BIGINT NOT NULL);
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
CREATE TABLE changes (
    seq     INTEGER PRIMARY KEY AUTOINCREMENT,
    at      INTEGER NOT NULL,
    scope   TEXT    NOT NULL DEFAULT '',
    type    TEXT    NOT NULL,
    id      TEXT    NOT NULL,
    action  TEXT    NOT NULL,
    version INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE keyring_keys (
    purpose    TEXT    NOT NULL,
    version    INTEGER NOT NULL CHECK (version > 0),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB,
    created_at INTEGER NOT NULL,
    retired_at INTEGER,
    PRIMARY KEY (purpose, version)
);
CREATE TABLE keyring_canary (
    id         INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB    NOT NULL
);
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
CREATE TABLE sessions (
    id            TEXT    NOT NULL PRIMARY KEY,
    digest        BLOB    NOT NULL UNIQUE,
    csrf_secret   BLOB    NOT NULL,
    user_id       TEXT    NOT NULL,
    method        TEXT    NOT NULL,
    provider      TEXT    NOT NULL,
    scope         TEXT    NOT NULL,
    auth_us       INTEGER NOT NULL,
    mfa_us        INTEGER NOT NULL,
    limited       INTEGER NOT NULL,
    created_us    INTEGER NOT NULL,
    last_seen_us  INTEGER NOT NULL,
    expires_us    INTEGER NOT NULL,
    ip            TEXT    NOT NULL,
    user_agent    TEXT    NOT NULL,
    data          TEXT    NOT NULL,
    revoked_us    INTEGER NOT NULL,
    revoke_reason TEXT    NOT NULL
);
CREATE TABLE api_tokens (
    id           TEXT    NOT NULL PRIMARY KEY,
    digest       BLOB    UNIQUE,
    name         TEXT    NOT NULL,
    owner_id     TEXT    NOT NULL,
    parent_id    TEXT    NOT NULL,
    purpose      TEXT    NOT NULL,
    hint         TEXT    NOT NULL,
    scope        TEXT    NOT NULL,
    cidrs        TEXT    NOT NULL,
    created_us   INTEGER NOT NULL,
    expires_us   INTEGER NOT NULL,
    last_used_us INTEGER NOT NULL,
    last_used_ip TEXT    NOT NULL,
    revoked_us   INTEGER NOT NULL
);
CREATE TABLE oidc_states (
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
    reauth         INTEGER NOT NULL,
    started_us     INTEGER NOT NULL,
    expires_us     INTEGER NOT NULL
);
CREATE TABLE auth_backoff (
    key             TEXT    NOT NULL PRIMARY KEY,
    failures        INTEGER NOT NULL,
    last_failure_us INTEGER NOT NULL,
    pending         INTEGER NOT NULL,
    last_attempt_us INTEGER NOT NULL,
    started         INTEGER NOT NULL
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
CREATE TABLE memory_blobs (scope TEXT NOT NULL, sum TEXT NOT NULL, data BLOB NOT NULL, touched BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (scope, sum));
CREATE TABLE memory_heads (scope TEXT NOT NULL PRIMARY KEY, rev TEXT NOT NULL);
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
) STRICT;
CREATE TABLE app_chats (
    operator    TEXT    NOT NULL,
    id          INTEGER NOT NULL,
    kind        TEXT    NOT NULL,            -- quick
    title       TEXT    NOT NULL DEFAULT '',
    rev         INTEGER NOT NULL DEFAULT 1,  -- of read_up_to, taken_up_to and the unread count
    read_up_to  INTEGER NOT NULL DEFAULT 0,
    taken_up_to INTEGER NOT NULL DEFAULT 0,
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
    part              INTEGER NOT NULL DEFAULT 0, heard TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (operator, id)
) STRICT;
CREATE TABLE app_groups (
    operator  TEXT    NOT NULL,
    key       TEXT    NOT NULL,
    size      INTEGER NOT NULL,
    first_id  INTEGER NOT NULL,
    at        INTEGER NOT NULL,
    stored_at INTEGER NOT NULL,            -- the clock when the first row was stored
    used      INTEGER NOT NULL DEFAULT 0,  -- the indexes a row was stored for, one bit each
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
    asked_out INTEGER NOT NULL DEFAULT 0,  -- its open question was asked outside the app too
    PRIMARY KEY (operator, thread)
) STRICT;
CREATE TABLE auditchain_events (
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
);
CREATE TABLE auditchain_prune (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	through_seq INTEGER NOT NULL,
	through_hash BLOB NOT NULL,
	through_at INTEGER NOT NULL,
	pruned INTEGER NOT NULL
);
INSERT INTO schema_migrations VALUES(20261214000000000,'create_front','49a7327d3166223dd385ba1363a877b19cac30f6eb5cf24173180413c29ab63f',1798115950561365);
INSERT INTO schema_migrations VALUES(20261215000000000,'console','01890861ad1b68ae672633a6edf986ca8ed26672205e5fa767dfd10db7dd6733',1798115950562381);
INSERT INTO schema_migrations VALUES(20261215000000001,'changefeed','',1798115950562586);
INSERT INTO schema_migrations VALUES(20261215000000002,'keyring','',1798115950562702);
INSERT INTO schema_migrations VALUES(20261216000000000,'items_span','e3651bf245eb0866a7e0031dfdb2fe323bc9353c6c28ba709aeb85a92b084ddd',1798115950562883);
INSERT INTO schema_migrations VALUES(20261217000000000,'accounts','028657c7d5317d57862e5646092770574d532725dfa3c86f9d6ac82a3e9ea1f0',1798115950563163);
INSERT INTO schema_migrations VALUES(20261217000000001,'auth','',1798115950563600);
INSERT INTO schema_migrations VALUES(20261218000000000,'voice','1b35de1bc975925496243badf2da4ad1a2c149380f181fff72c34d3b128d9251',1798115950563882);
INSERT INTO schema_migrations VALUES(20261219000000000,'account_operators','8d25466f6e1ff895320784a41e799c642b1487e7c71f68561a0f3b1063a1223d',1798115950563999);
INSERT INTO schema_migrations VALUES(20261220000000000,'items_brain','5c1bbc910f581ad2c5d6898954a02e39b85f6432fdf76549845804a51e43981c',1798115950564121);
INSERT INTO schema_migrations VALUES(20261221000000000,'brain_sessions','3bb3fa4b06e89951e9f01a864e5de4e9f26a2c2a438c5f37167fd5fd0c1be494',1798115950564222);
INSERT INTO schema_migrations VALUES(20261222000000001,'mcp_for','',1798115950564368);
INSERT INTO schema_migrations VALUES(20261223000000000,'no_abilities','0139e4f8f4b77fa222f22c9cbb67a96936ac066b982f60bc5ae268e591d8af77',1798115950564400);
INSERT INTO schema_migrations VALUES(20261224000000000,'restored_conversations','9c46a79618dfc80cb3dda5af1f4ae24b58c73fc430c67d5d7d144479d3e42d6b',1798115950564494);
INSERT INTO schema_migrations VALUES(20261225000000000,'memory','0f2f60b2ffa0e0f51c4aef9e74827899f0cdcb7381028dbbc621742dbcfc3109',1798115950564632);
INSERT INTO schema_migrations VALUES(20261226000000000,'app_log','a78d082b18303ba45e832789bc30fa9a934f0d7ef5facc41f5c53eca458fcd27',1798115950565489);
INSERT INTO schema_migrations VALUES(20261227000000000,'app_heard','40cd6ce26c69e75e9e23fa2ed5e47f5233881cb5942610057f13040d6b9bcbbf',1798115950566138);
INSERT INTO schema_migrations VALUES(20261228000000011,'app_taken','6bb3df60fb6f16ad39f4b0bdee9a9a04a4429a486a87c57a8490e4d11faf7fbf',1798115950566237);
INSERT INTO meta VALUES('auth.recovery_key','AQAAAAH8PIWdS3DKTz/90kZQ6GbKetzeeOPu/C7A3V1VxOZafhZyFVcBoBUQ1xUcPLnvh6yGFdrxxOdluAgq6k0=',1798115950580903);
INSERT INTO secrets VALUES('EXAMPLE_KEY','',X'0100000001F0235729E09BED2C70C4E25F7CAD1D2297AEFFD9C20096917A0688D57A4DC8A63DA456D647B64CDBAD',3,1798115950741492,3,1798115950741368,1798115950741492,'sam');
INSERT INTO keyring_keys VALUES('secret',1,'local:08cb933b9882a1c6',X'01EDCF1072EE8845D6F1E73ABE41A824B98F90601A149A3425729F95B6314311AA03C9BEEAA08D64E5786844EFB0944C1E8AB6D50E0AB12C1682725D09',1798115950566723,NULL);
INSERT INTO keyring_keys VALUES('session',1,'local:08cb933b9882a1c6',X'011F29AE5F247978BD8C4CAB43CFEA45459E25E0FE003C6A38D656AED42BB3EA3A5B5563A400A6C6B5294EF7AAA8730C5285D7BC64BC7291F8B9634576',1798115950566782,NULL);
INSERT INTO keyring_keys VALUES('token',1,'local:08cb933b9882a1c6',X'01AAC55185B6585322619EB312A898094211818431BD9F4D3C76C1ADF28EB777C9AA1A9B5D1FF1CDD00EE3A92CB48C61F6215CCE3239832E570B1E7DF1',1798115950566809,NULL);
INSERT INTO keyring_keys VALUES('totp',1,'local:08cb933b9882a1c6',X'01099ABD29BA94E10EA25E670E8B5E28552F9CEB0A59327DE64269B38614D7EB07AC617DA072C37A3D7F6758D6E506214C226A6C8598A9E1925B60A91A',1798115950566827,NULL);
INSERT INTO keyring_keys VALUES('auth',1,'local:08cb933b9882a1c6',X'014761F939C0687C0656E95223030D2F02DD82D493B9FA1B6BA1312C7A9B9CDEB73FF28E0A20E7A88352D09E3700F31D91A1C7C0F2C1DC6FAF6E062571',1798115950566877,NULL);
INSERT INTO keyring_keys VALUES('telegram',1,'local:08cb933b9882a1c6',X'01A0A4E885FD062AADF8605AC644E9C084577B0E47217B043E82442F57D9EFC172A4020ED7401E7A1BB51CB81C4FC53EC8844DE3D874F3B74BABF35A2A',1798115950566902,NULL);
INSERT INTO keyring_keys VALUES('audit',1,'local:08cb933b9882a1c6',X'0105426F2ACB78B7965BC697CB622A4C9A48CB10181F83400F09FEEC652790F32845A9ED7865AEB982324EA4C9B65458C837B106E28DF3FB2023AE2938',1798115950566927,NULL);
INSERT INTO keyring_canary VALUES(1,'local:08cb933b9882a1c6',X'013642CAC63A6B333F6C80DA35FCF3AB7D5F1AF7526C462740A8249580EDB79E3B275C54FED205461C279BE81800D652F28E9399B4CD26352A3F2FA6CBE43197DFF0CFB0A6512A489B153B5401A2E27F4719F75790F36897035E63BAD9431A1F6D');
INSERT INTO accounts VALUES('01MAM10025ENB4WNB14H8B8JGP','sam','Sam','$argon2id$v=19$m=65536,t=3,p=2$pbq7SAZTnTeJifCHsD+2Ew$z09M1Jt95nAepPbSgEnnF+DQ1Kgdx2AdOZDjyrteNvY',X'0100000001B6DCBE6288EAF7E603184282BCFCF252EFB4E19825D5F5DD4E08C4848F72FF469F96EAB2842CF1F038804B0C075F6462',1,59937120,'admin',1798115950661341,1798115950740980);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.0',X'A2C1002D89A87ABFE512138207F45C02FBBD3559136FEA7BC870502BD25858F3',0);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.1',X'91CD23C8945E2BDAE11265DE6A9BC6B25E0D733900285C265BAF934C3BE7F2F5',0);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.2',X'A751C6502A1EA03EE3517470BFC23259A3C460E3365C85CF521DD53B567E13CB',0);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.3',X'E31CA3EC3BAEDC38A3F0F9D55A0DB293246CC77CE7645080EDF5F076CD3C6129',0);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.4',X'EA10F5B0290F59ADCD80AB1EA655B28FFA1736A48583544E98071F3BAED58420',0);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.5',X'039D61A6C154170594B7BD3E3CDDF866B7201E7C85CFF616104D6C4365DFF2DB',0);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.6',X'8006CC5DA09F9B48160D6E1D81C5DDACBB3DC5FBF204A2E722BA5FE6B7BAAEB3',0);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.7',X'AF733DE66759B667DF3CB04B81F49E2B32B0F14554D3752F3BF6A20B7DF65AC3',0);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.8',X'6DC924099E44F1CEBB0FE36203E36250F7CCC3A8FEE22E519C71DB001FE8CCFD',0);
INSERT INTO account_recovery_codes VALUES('01MAM10025ENB4WNB14H8B8JGP','dnsywo454tga.9',X'F4C4E4D93342623C4B0ED9C8350EFF004A6101D7C06A4E715AB3E82572C2B46E',0);
INSERT INTO sessions VALUES('01makyr8kvbg3zzzmmqgmv8fgq',X'0100000001DF2A9F20E32C4C2A342ACBD864716E37EC06421FCA411D2C928E375AF76ECC6F',X'B87F87A533E3A0433EF07E7A1AA868A879B1A51EBE08E355EE9465F73B2C8AD8','01MAM10025ENB4WNB14H8B8JGP','password','','',1798113600123456,0,0,1798113600123456,1798113600123456,1798156800123456,'192.0.2.1','upgrade-test','null',1798113600123456,'rotated');
INSERT INTO sessions VALUES('01makyr8kvbg3zzzmmqgmv8fn8',X'0100000001CB4E05F1343B7B12D2BE73DCC65E3B0376F99067545D1BABF9468F17B9A96A00',X'0E9B1ABD9DFD996DFBB0629E94ACE7A658587C72B01AB97755AA27099D682CE9','01MAM10025ENB4WNB14H8B8JGP','password','','',1798113600123456,1798113600123456,0,1798113600123456,1798113600123456,1798156800123456,'192.0.2.1','upgrade-test','null',0,'');
INSERT INTO api_tokens VALUES('01makyr8kw4tgz9qjfkc8kn1f1',X'0100000001F6D0DA076F2FBE830E3B3DA939A615676E2B024C03A8AC842EEEEDD05972F69C','upgrade','01MAM10025ENB4WNB14H8B8JGP','','','OqBM','{"permissions":[{"object":"*","action":"*"}]}','',1798113600124956,1800705600124956,0,'',0);
INSERT INTO auth_backoff VALUES('ip:192.0.2.1',0,1798113600123456,0,1798113600123456,2);
INSERT INTO memory_blobs VALUES('operators/me','124195e89202058714831d4b77d914b85374faba5338bc8239b8ff1edfba17a4',X'2D2D2D0A6E616D653A204F6E610A6465736372697074696F6E3A20546865206F70657261746F722773207369737465720A747970653A20757365720A2D2D2D0A4F6E6120697320746865206F70657261746F722773207369737465722E20536865206C6976657320696E2056696C6E6975732E0A',1798113664828657000);
INSERT INTO memory_blobs VALUES('operators/me','5be0bfd33a94c5d624c89430fded53e9538c9367ed8e1de65beff0324289f908',X'7B2274223A22736E617073686F74222C2276223A312C2266696C6573223A5B7B2270617468223A2270656F706C652F6F6E612E6D64222C22626C6F62223A2231323431393565383932303230353837313438333164346237376439313462383533373466616261353333386263383233396238666631656466626131376134222C2273697A65223A3131367D5D7D',1798113664828657000);
INSERT INTO memory_blobs VALUES('operators/me','575f3825e381564b65ae0ca6df5a18c8271a5ad292330b70d28b738f64b3be08',X'7B2274223A227265766973696F6E222C2276223A312C22736E617073686F74223A2235626530626664333361393463356436323463383934333066646564353365393533386339333637656438653164653635626566663033323432383966393038222C22617574686F72223A2273616D222C22726561736F6E223A2265646974656420696E2074686520636F6E736F6C65222C226174223A22323032362D31322D32345431323A30313A30342E3832383635375A222C226368616E676573223A5B7B226F70223A22707574222C2270617468223A2270656F706C652F6F6E612E6D64227D5D7D',1798113664828657000);
INSERT INTO memory_heads VALUES('operators/me','575f3825e381564b65ae0ca6df5a18c8271a5ad292330b70d28b738f64b3be08');
INSERT INTO auditchain_events VALUES(1,'01MAM1004M52FY143AEP138KBB',1798115950740238,'login','success','','user','01MAM10025ENB4WNB14H8B8JGP','sam','','','','','','','','','192.0.2.1','upgrade-test','http','{}',X'0100000001788022EBA6692E1DF26F5A04BC128D26143CDAE54F674F6FF4E2885802FFD1B8E7F23A8D04A06BB9FA1DA1E21FBD4DEBE6460C9431FAA0CAED18DBA56F65FB3791F0D7859355FC5423AA87628BC93E',X'0000000000000000000000000000000000000000000000000000000000000000',X'F15A78BE3AA4745570FBCCAFB0191BD1BB5886EB71F0A93787EA79B78F543B29');
INSERT INTO auditchain_events VALUES(2,'01MAM1004M52FY143AEP138KFX',1798115950740617,'mfa.enroll_begin','success','','user','01MAM10025ENB4WNB14H8B8JGP','sam','','','','','','','','','192.0.2.1','upgrade-test','http','{}',X'',X'F15A78BE3AA4745570FBCCAFB0191BD1BB5886EB71F0A93787EA79B78F543B29',X'B0A43FD5B074A20CEF0EEA7231C2C683D47AEBD7AD307273BFDD52609C396041');
INSERT INTO auditchain_events VALUES(3,'01MAM1004NCPR8VRV37ZJBKRT2',1798115950741141,'mfa.enable','success','','user','01MAM10025ENB4WNB14H8B8JGP','sam','','','','','','','','','192.0.2.1','upgrade-test','http','{}',X'',X'B0A43FD5B074A20CEF0EEA7231C2C683D47AEBD7AD307273BFDD52609C396041',X'48421546E327B4787481A32DA93351CCC7E39C3526998C6E6E9DE7E1737605A4');
INSERT INTO auditchain_events VALUES(4,'01MAM1004P5TJ12W4JFPER18RB',1798115950742062,'api.example','success','','user','01MAM10025ENB4WNB14H8B8JGP','sam','','','','config','operator/me','','','','','','','{}',X'010000000104CC8E26C200EE05B41CE704C93BEC7F7E50AF44F52E8CA81D83E97797DE87FFC92A4128E9E1F481EA0DEBBF466302E671518B3D6CF92E85B6328FBCC0F4A109A5DB0A5F268D3A60E9D8F4A7A3CE',X'48421546E327B4787481A32DA93351CCC7E39C3526998C6E6E9DE7E1737605A4',X'B23E489F743E54C412B1614502AEABEFC4C80932A06317CDA21206A56F4DB4B3');
DELETE FROM sqlite_sequence;
INSERT INTO sqlite_sequence VALUES('changes',3);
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
CREATE INDEX sessions_user ON sessions (user_id, created_us);
CREATE INDEX sessions_scope ON sessions (scope) WHERE scope <> '';
CREATE INDEX api_tokens_owner ON api_tokens (owner_id, created_us);
CREATE INDEX api_tokens_parent ON api_tokens (parent_id);
CREATE INDEX oidc_states_expires ON oidc_states (expires_us);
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
CREATE INDEX app_messages_unread ON app_messages (operator, chat, id, group_key)
    WHERE kind = 'message' AND sender = 'assistant' AND via = '';
CREATE INDEX app_files_picture ON app_files (operator, picture) WHERE picture <> '';
CREATE INDEX app_files_unsent ON app_files (operator, created_at) WHERE sent_at IS NULL AND gone_at IS NULL AND picture = '';
CREATE INDEX app_events_operator ON app_events (operator, seq);
CREATE INDEX app_messages_taken ON app_messages (operator, chat, id) WHERE sender = 'operator';
CREATE INDEX auditchain_events_at ON auditchain_events (at);
CREATE INDEX auditchain_events_action ON auditchain_events (action, seq);
CREATE INDEX auditchain_events_actor ON auditchain_events (actor_id, seq);
CREATE INDEX auditchain_events_target ON auditchain_events (target_kind, target_id, seq);
