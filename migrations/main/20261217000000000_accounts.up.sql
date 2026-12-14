-- Console accounts (docs/console.md, "Accounts and sign-in"): who signs in, with
-- their second factor, recovery codes and SSO identities. Sessions, API tokens,
-- SSO flows and sign-in backoff are go-x auth/sqlstore's tables (migrations/go.go).
-- Times are Unix microseconds.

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

-- An SSO identity, matched on issuer and subject, never by e-mail.
CREATE TABLE account_identities (
    issuer     TEXT    NOT NULL,
    subject    TEXT    NOT NULL,
    account_id TEXT    NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    email      TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    PRIMARY KEY (issuer, subject)
);
CREATE INDEX account_identities_account ON account_identities (account_id);
