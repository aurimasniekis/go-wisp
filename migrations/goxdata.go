package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// goXData moves the tables of the go-x modules to the schemas of the
// versions that keep times in milliseconds, in STRICT tables: sign-in
// (whose tables also have new names), the change feed, the keyring and the
// memory. Each table is made anew, filled from the old one and the old one
// dropped, so an upgraded database has the same schema as a new one. All of
// it is one transaction, with the row that records the migration.
//
// Times of 0 mean "not set" and stay 0, a retired_at of NULL stays NULL.
func goXData(ctx context.Context, tx *sql.Tx) error {
	// The feed's numbers go on where they were, also when every change was
	// pruned: clients resume from the last number they saw. SQLite drops
	// the counter with the old table.
	var seq sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = 'changes'`).Scan(&seq); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read the change feed's counter: %w", err)
	}
	steps := []struct{ what, sql string }{
		{"sign-in", auth092 + authCopy},
		{"change feed", `ALTER TABLE changes RENAME TO changes_old;
` + changefeed021 + `;
INSERT INTO changes (seq, at, scope, type, id, action, version)
	SELECT seq, at / 1000, scope, type, id, action, version FROM changes_old ORDER BY seq;
DROP TABLE changes_old;
DELETE FROM sqlite_sequence WHERE name = 'changes';`},
		{"keyring", `ALTER TABLE keyring_keys RENAME TO keyring_keys_old;
ALTER TABLE keyring_canary RENAME TO keyring_canary_old;
` + keyring020 + `INSERT INTO keyring_keys (purpose, version, wrapper_id, wrapped, created_at, retired_at)
	SELECT purpose, version, wrapper_id, wrapped, created_at / 1000, retired_at / 1000 FROM keyring_keys_old;
INSERT INTO keyring_canary (id, wrapper_id, wrapped) SELECT id, wrapper_id, wrapped FROM keyring_canary_old;
DROP TABLE keyring_keys_old;
DROP TABLE keyring_canary_old;`},
		{"memory", `ALTER TABLE memory_blobs RENAME TO memory_blobs_old;
ALTER TABLE memory_heads RENAME TO memory_heads_old;
` + memory041 + `INSERT INTO memory_blobs (scope, sum, data, touched_at)
	SELECT scope, sum, data, touched / 1000000 FROM memory_blobs_old; -- nanoseconds
INSERT INTO memory_heads (scope, rev) SELECT scope, rev FROM memory_heads_old;
DROP TABLE memory_blobs_old;
DROP TABLE memory_heads_old;`},
	}
	for _, s := range steps {
		if _, err := tx.ExecContext(ctx, s.sql); err != nil {
			return fmt.Errorf("convert the %s tables: %w", s.what, err)
		}
	}
	if seq.Valid {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sqlite_sequence (name, seq) VALUES ('changes', ?)`, seq.Int64); err != nil {
			return fmt.Errorf("set the change feed's counter: %w", err)
		}
	}
	return nil
}

// authCopy fills the new sign-in tables. auth_backoff's started counts
// attempts: it is no time.
const authCopy = `INSERT INTO auth_sessions (id, digest, csrf_secret, user_id, method, provider, scope, auth_at, mfa_at, limited,
		created_at, last_seen_at, expires_at, ip, user_agent, data, revoked_at, revoke_reason)
	SELECT id, digest, csrf_secret, user_id, method, provider, scope, auth_us / 1000, mfa_us / 1000, limited,
		created_us / 1000, last_seen_us / 1000, expires_us / 1000, ip, user_agent, data, revoked_us / 1000, revoke_reason FROM sessions;
INSERT INTO auth_api_tokens (id, digest, name, owner_id, parent_id, purpose, hint, scope, cidrs,
		created_at, expires_at, last_used_at, last_used_ip, revoked_at)
	SELECT id, digest, name, owner_id, parent_id, purpose, hint, scope, cidrs,
		created_us / 1000, expires_us / 1000, last_used_us / 1000, last_used_ip, revoked_us / 1000 FROM api_tokens;
INSERT INTO auth_oidc_states (state_digest, nonce_digest, binding_digest, verifier, provider_id, purpose, return_to,
		user_id, session_id, redirect_uri, reauth, started_at, expires_at)
	SELECT state_digest, nonce_digest, binding_digest, verifier, provider_id, purpose, return_to,
		user_id, session_id, redirect_uri, reauth, started_us / 1000, expires_us / 1000 FROM oidc_states;
INSERT INTO auth_login_throttle (key, failures, last_failure_at, pending, last_attempt_at, started)
	SELECT key, failures, last_failure_us / 1000, pending, last_attempt_us / 1000, started FROM auth_backoff;
DROP TABLE sessions;
DROP TABLE api_tokens;
DROP TABLE oidc_states;
DROP TABLE auth_backoff;`
