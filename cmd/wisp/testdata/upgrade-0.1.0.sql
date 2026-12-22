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
INSERT INTO schema_migrations VALUES(20261214000000000,'create_front','49a7327d3166223dd385ba1363a877b19cac30f6eb5cf24173180413c29ab63f',1797957377131086);
INSERT INTO schema_migrations VALUES(20261215000000000,'console','01890861ad1b68ae672633a6edf986ca8ed26672205e5fa767dfd10db7dd6733',1797957377132048);
INSERT INTO schema_migrations VALUES(20261215000000001,'changefeed','',1797957377132258);
INSERT INTO schema_migrations VALUES(20261215000000002,'keyring','',1797957377132441);
INSERT INTO schema_migrations VALUES(20261216000000000,'items_span','e3651bf245eb0866a7e0031dfdb2fe323bc9353c6c28ba709aeb85a92b084ddd',1797957377132565);
INSERT INTO schema_migrations VALUES(20261217000000000,'accounts','028657c7d5317d57862e5646092770574d532725dfa3c86f9d6ac82a3e9ea1f0',1797957377132796);
INSERT INTO schema_migrations VALUES(20261217000000001,'auth','',1797957377133203);
INSERT INTO schema_migrations VALUES(20261218000000000,'voice','1b35de1bc975925496243badf2da4ad1a2c149380f181fff72c34d3b128d9251',1797957377133492);
INSERT INTO schema_migrations VALUES(20261219000000000,'account_operators','8d25466f6e1ff895320784a41e799c642b1487e7c71f68561a0f3b1063a1223d',1797957377133637);
INSERT INTO schema_migrations VALUES(20261220000000000,'items_brain','5c1bbc910f581ad2c5d6898954a02e39b85f6432fdf76549845804a51e43981c',1797957377133739);
INSERT INTO schema_migrations VALUES(20261221000000000,'brain_sessions','3bb3fa4b06e89951e9f01a864e5de4e9f26a2c2a438c5f37167fd5fd0c1be494',1797957377133848);
INSERT INTO schema_migrations VALUES(20261222000000001,'mcp_for','',1797957377133933);
INSERT INTO schema_migrations VALUES(20261223000000000,'no_abilities','0139e4f8f4b77fa222f22c9cbb67a96936ac066b982f60bc5ae268e591d8af77',1797957377133963);
INSERT INTO schema_migrations VALUES(20261224000000000,'restored_conversations','9c46a79618dfc80cb3dda5af1f4ae24b58c73fc430c67d5d7d144479d3e42d6b',1797957377134066);
INSERT INTO schema_migrations VALUES(20261225000000000,'memory','0f2f60b2ffa0e0f51c4aef9e74827899f0cdcb7381028dbbc621742dbcfc3109',1797957377134192);
INSERT INTO meta VALUES('auth.recovery_key','AQAAAAF4VsLx0tvbyOYN+5CZoo+g73KgqZMyR3jnLV1RwJMJ/Ddni8dse/52VwgzWjMzN06eakIidU480icuOWs=',1797957377135683);
INSERT INTO secrets VALUES('EXAMPLE_KEY','',X'010000000191EF36DA56F5C06F77F5B6D4271197494F1442E42ECD865D4B3CB164332C4BF1DDA0013F06DF23B97C',1,1797957377316376,1,1797957377316376,1797957377316376,'sam');
INSERT INTO changes VALUES(1,1797957377316431,'','secret','EXAMPLE_KEY','created',1);
INSERT INTO keyring_keys VALUES('secret',1,'local:08cb933b9882a1c6',X'0155728731A1C5DB9F3C2142C32438EBE820DBB004CA65A88170FE51DEAED5A270039CA5B3832AA53FC80363A838BF4D4924DEE09F06BF31908E5808EF',1797957377134619,NULL);
INSERT INTO keyring_keys VALUES('session',1,'local:08cb933b9882a1c6',X'01930EB5D8E60BA9AFC5CEDD5D378A5DF8B3CF440C66DF3B8B484FE80D09DE5CD3789D03407A18CA75785DAC51A2C1D6F2F051F83CC7B04FBA92A70E76',1797957377134665,NULL);
INSERT INTO keyring_keys VALUES('token',1,'local:08cb933b9882a1c6',X'011CDEE99CD3F0F61862D65CB9F581BBC0A0805CE23283882145C4BF2361E45BB44F6D53C83F267E17862C92E09EBB1C0E650FE76DD4894021175881A0',1797957377134695,NULL);
INSERT INTO keyring_keys VALUES('totp',1,'local:08cb933b9882a1c6',X'017EB114591ACA3DC91510C55EC840BB050B088465F4CE4EDADBDBDB57830389285C6928FCEA291BC78B2E17D381643214F6DBD995E97904BE4331654D',1797957377134723,NULL);
INSERT INTO keyring_keys VALUES('auth',1,'local:08cb933b9882a1c6',X'0160CC7577441BFAEE33C62467DD1157779E42804565427A17063B8C191EF5EDAB16B94CD56CB93874439FA408F4BAD5C4F1D4ECB9CC3C28490185D5D9',1797957377134745,NULL);
INSERT INTO keyring_keys VALUES('telegram',1,'local:08cb933b9882a1c6',X'014B88F1A741C32317D9161A043B16DEC20B80E3B79D169F7C84BE956F1C9963FF7D0519857D7F62110CE8537C133A440622DB2A4C9DF8129A48157903',1797957377134774,NULL);
INSERT INTO keyring_keys VALUES('audit',1,'local:08cb933b9882a1c6',X'014B04A298D784DFA67396ECB2D0DC179A9B4625469C5EB8CA82B9F93975E6682741A23297B8C625060FEE1F98F65C9B7EB32EF65D4844A43D17414DC5',1797957377134799,NULL);
INSERT INTO keyring_canary VALUES(1,'local:08cb933b9882a1c6',X'0127F1DDD6328F8C65EB6618901A59B43B208EDEB548A64DCD467106591E55416898D1D06031DFE5A13771778FE353E2AADAA5BFA097463AD82A73FEC15C630186CCCE9CDEA79AAC543E0F70B72AE34D396D58C06809C2A3CF31BC990CC93B6B68');
INSERT INTO accounts VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','sam','Sam','$argon2id$v=19$m=65536,t=3,p=2$crv3xMx8ZXG5eQ3urq9h2A$QFPq3laSLIO6SDkbicOby2GAKP0eTs0EyZ0srbpGx6A',X'0100000001AD86932D24781EBD57157E1B3E3506909F86FFBF3B66F533828B68BA230362D204AB14B52FA13CE6E6BCCC06DA207114',1,59931360,'admin',1797957377225879,1797957377315962);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.0',X'2FB11846610826317320C575B3AE6620638845C38D3DC2622DF4A8A9CDACC6FE',0);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.1',X'72AA622B28102E66B6FFBB9FE258EA53DC5F1611B339321A4446CDCB65D38470',0);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.2',X'1826D39B4864A42895FF755F063BC50042F8AB501057459DC9FC1ADB23B7F576',0);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.3',X'9467B8B5CC8EE6483965F67A504471CCA8C8712B6CA3558B7DF7BB7E65138918',0);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.4',X'15FBA3E030ACBD9839EA3FEFB87C657B1CF13EFC7C2E67BD180375A637A825CC',0);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.5',X'8B71F516AC60B3F2358B5EBC879CA18AF3B3732D186935EFFA6BDA845D58FE41',0);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.6',X'DC7DAADD41038BCD67B51F57BE0766DD3A8BDC0DEEE21917E5BD2294C6F251D8',0);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.7',X'FC22DE488DC31A8910A751BEDB2AE269D604047376B23F9F14CFA26408A13797',0);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.8',X'6CD07AFE1CF135D19FB567700956B5643BFA8D3B84C9FF5C50225B7D0443E07E',0);
INSERT INTO account_recovery_codes VALUES('01MAF9RQ6993SPBYF8XAKBMW4Z','dnrep4hm4cyu.9',X'48A4B6454EFC9178493CF800172D026EEBE441D2E9DE2F99E0433B74B6D8E294',0);
INSERT INTO sessions VALUES('01maesytg041qxcyebdh20pem5',X'0100000001D82F1970AC5889F5F831159171C9C7AACB7AAA8CD3E2F3D831E9B56E4CC9EC43',X'38E8662E0BFFE71695A63195C260B5875EE6CE6707505474922F510FB981D9FB','01MAF9RQ6993SPBYF8XAKBMW4Z','password','','',1797940800000000,0,0,1797940800000000,1797940800000000,1797984000000000,'192.0.2.1','upgrade-test','null',1797940800000000,'rotated');
INSERT INTO sessions VALUES('01maesytg041qxcyebdh20peqp',X'010000000187344B67422231C8D147EF5681DB1679F03AA4F191C530CDE29645468FB0750F',X'3EBA135094761FA49BB3086CE1BC155AD937DED3F3BD5CEC03DF6556A87DBC30','01MAF9RQ6993SPBYF8XAKBMW4Z','password','','',1797940800000000,1797940800000000,0,1797940800000000,1797940800000000,1797984000000000,'192.0.2.1','upgrade-test','null',0,'');
INSERT INTO api_tokens VALUES('01maesytg0e0t11x1pfbb105rd',X'01000000011F7FA7FC1912E8AF0E0F4D1B74FE2D8094B416F4271CAE499C457C9EF71F7646','upgrade','01MAF9RQ6993SPBYF8XAKBMW4Z','','','VBGQ','{"permissions":[{"object":"*","action":"*"}]}','',1797940800000000,1800532800000000,0,'',0);
INSERT INTO auth_backoff VALUES('ip:192.0.2.1',0,1797940800000000,0,1797940800000000,2);
INSERT INTO auditchain_events VALUES(1,'01MAF9RQ933Y7NGYZ5SE1P4DMB',1797957377315180,'login','success','','user','01MAF9RQ6993SPBYF8XAKBMW4Z','sam','','','','','','','','','192.0.2.1','upgrade-test','http','{}',X'0100000001F256FE3319042E00C01CD4093A703B91FB869C8760ED579F4428289CFECCEAAD37A98BF50FD65BBDB9D3D93758C00D9AFF36B8509E2B22411B505B319C7FEB9980763FD2A2D9F852848C0F2E9CF79A',X'0000000000000000000000000000000000000000000000000000000000000000',X'F7BA89E9F308535A245E4B8DB63D3472BE41D4541C673B265459E6E3018ACDD0');
INSERT INTO auditchain_events VALUES(2,'01MAF9RQ933Y7NGYZ5SE1P4DN3',1797957377315604,'mfa.enroll_begin','success','','user','01MAF9RQ6993SPBYF8XAKBMW4Z','sam','','','','','','','','','192.0.2.1','upgrade-test','http','{}',X'',X'F7BA89E9F308535A245E4B8DB63D3472BE41D4541C673B265459E6E3018ACDD0',X'499110E3D559403A2899EE8B201CE99A58427FB9075E7C14A93A03D626F979DE');
INSERT INTO auditchain_events VALUES(3,'01MAF9RQ945KKX83RS1399V9P1',1797957377316145,'mfa.enable','success','','user','01MAF9RQ6993SPBYF8XAKBMW4Z','sam','','','','','','','','','192.0.2.1','upgrade-test','http','{}',X'',X'499110E3D559403A2899EE8B201CE99A58427FB9075E7C14A93A03D626F979DE',X'43D032186E0B5613D4FA8D134E1735CF0628940D68F8913085C6609A706A490E');
INSERT INTO sqlite_sequence VALUES('changes',1);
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
CREATE INDEX auditchain_events_at ON auditchain_events (at);
CREATE INDEX auditchain_events_action ON auditchain_events (action, seq);
CREATE INDEX auditchain_events_actor ON auditchain_events (actor_id, seq);
CREATE INDEX auditchain_events_target ON auditchain_events (target_kind, target_id, seq);
