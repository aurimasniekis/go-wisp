package migrations

// The tables of the go-x modules, as copies. A migration that already ran
// must not change with a module's version, so it never uses a module's own
// Schema: a new version of a module gets a new migration, with new copies.

// As of changefeed 0.1.0.
const changefeed010 = `CREATE TABLE IF NOT EXISTS changes (
    seq     INTEGER PRIMARY KEY AUTOINCREMENT,
    at      INTEGER NOT NULL,
    scope   TEXT    NOT NULL DEFAULT '',
    type    TEXT    NOT NULL,
    id      TEXT    NOT NULL,
    action  TEXT    NOT NULL,
    version INTEGER NOT NULL DEFAULT 0
)`

// As of sqlkeystore 0.1.0.
const keyring010 = `CREATE TABLE IF NOT EXISTS keyring_keys (
    purpose    TEXT    NOT NULL,
    version    INTEGER NOT NULL CHECK (version > 0),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB,
    created_at INTEGER NOT NULL,
    retired_at INTEGER,
    PRIMARY KEY (purpose, version)
);
CREATE TABLE IF NOT EXISTS keyring_canary (
    id         INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB    NOT NULL
);
`

// As of auth/sqlstore 0.1.0.
const auth010 = `CREATE TABLE IF NOT EXISTS sessions (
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
CREATE INDEX IF NOT EXISTS sessions_user ON sessions (user_id, created_us);
CREATE INDEX IF NOT EXISTS sessions_scope ON sessions (scope) WHERE scope <> '';
CREATE TABLE IF NOT EXISTS api_tokens (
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
CREATE INDEX IF NOT EXISTS api_tokens_owner ON api_tokens (owner_id, created_us);
CREATE INDEX IF NOT EXISTS api_tokens_parent ON api_tokens (parent_id);
CREATE TABLE IF NOT EXISTS oidc_states (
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
CREATE INDEX IF NOT EXISTS oidc_states_expires ON oidc_states (expires_us);
CREATE TABLE IF NOT EXISTS auth_backoff (
    key             TEXT    NOT NULL PRIMARY KEY,
    failures        INTEGER NOT NULL,
    last_failure_us INTEGER NOT NULL,
    pending         INTEGER NOT NULL,
    last_attempt_us INTEGER NOT NULL,
    started         INTEGER NOT NULL
);
`

// As of changefeed 0.2.1.
const changefeed021 = `CREATE TABLE changes (
    seq     INTEGER PRIMARY KEY AUTOINCREMENT,
    at      INTEGER NOT NULL,
    scope   TEXT    NOT NULL DEFAULT '',
    type    TEXT    NOT NULL,
    id      TEXT    NOT NULL,
    action  TEXT    NOT NULL,
    version INTEGER NOT NULL DEFAULT 0
) STRICT`

// As of sqlkeystore 0.2.0.
const keyring020 = `CREATE TABLE keyring_keys (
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
`

// As of auth/sqlstore 0.9.2.
const auth092 = `CREATE TABLE auth_sessions (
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
CREATE INDEX auth_sessions_user ON auth_sessions (user_id, created_at);
CREATE INDEX auth_sessions_scope ON auth_sessions (scope) WHERE scope <> '';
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
CREATE UNIQUE INDEX auth_api_tokens_public_id ON auth_api_tokens (public_id);
CREATE INDEX auth_api_tokens_owner ON auth_api_tokens (owner_id, created_at);
CREATE INDEX auth_api_tokens_parent ON auth_api_tokens (parent_id);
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
CREATE INDEX auth_oidc_states_expires ON auth_oidc_states (expires_at);
CREATE TABLE auth_login_throttle (
    key             TEXT    NOT NULL PRIMARY KEY,
    failures        INTEGER NOT NULL,
    last_failure_at INTEGER NOT NULL,
    pending         INTEGER NOT NULL,
    last_attempt_at INTEGER NOT NULL,
    started         INTEGER NOT NULL
) STRICT;
`

// As of llm/memory 0.4.1.
const memory041 = `CREATE TABLE memory_blobs (scope TEXT NOT NULL, sum TEXT NOT NULL, data BLOB NOT NULL, touched_at INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (scope, sum)) STRICT;
CREATE TABLE memory_heads (scope TEXT NOT NULL PRIMARY KEY, rev TEXT NOT NULL) STRICT;
`

// As of auditchain 0.5.0.
const audit050 = `CREATE TABLE audit_events (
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
CREATE INDEX audit_events_at ON audit_events (at);
CREATE INDEX audit_events_action ON audit_events (action, seq);
CREATE INDEX audit_events_actor ON audit_events (actor_id, seq);
CREATE INDEX audit_events_target ON audit_events (target_kind, target_id, seq);
`
