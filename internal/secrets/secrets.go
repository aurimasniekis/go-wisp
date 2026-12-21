// Package secrets keeps named secrets (tokens MCP servers refer to as
// ${NAME}, the brain's credential, ...) sealed in the database with a go-x
// keyring, as go-spaceman and go-hallpass do ("Secrets" in docs/console.md).
// A value is sealed for its own row, never returned by the API, and opened
// only when it is handed to what uses it.
package secrets

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlkeystore"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Purpose is the keyring purpose of secret values.
const Purpose keyring.Purpose = "secret"

// The keyring's other purposes: sign-in (docs/console.md, "Accounts and
// sign-in") digests session and API tokens, seals TOTP secrets, and seals its
// own keys (the recovery-code key).
const (
	PurposeSession keyring.Purpose = "session"
	PurposeToken   keyring.Purpose = "token"
	PurposeTOTP    keyring.Purpose = "totp"
	PurposeAuth    keyring.Purpose = "auth"
	// PurposeTelegram seals the Telegram account's database key.
	PurposeTelegram keyring.Purpose = "telegram"
	// PurposeAudit seals the audit log's event details.
	PurposeAudit keyring.Purpose = "audit"
)

// MaxValue bounds a secret's value.
const MaxValue = 64 << 10

// Secret is what the API shows of a secret: never its value.
type Secret struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Version     int64     `json:"version"`
	RotatedAt   time.Time `json:"rotated_at"`
	Revision    int64     `json:"revision"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	UpdatedBy   string    `json:"updated_by,omitempty"`
	// Source is file for a secret in the secrets folder, which the
	// console reads but can't change; empty for a stored one.
	Source string `json:"source,omitempty" enum:"file," doc:"file: a file in the deployment's secrets folder, read-only here; empty: stored in the console"`
}

// KEK sources, in the order LoadKEK tries them.
const (
	EnvKEKFile = "WISP_KEK_FILE"
	EnvKEK     = "WISP_KEK"
)

// LoadKEK returns the key-encryption key: from the file WISP_KEK_FILE names,
// else from WISP_KEK, else, when devFile is not empty, from that file,
// creating it (development only: it sits next to the data). Errors never
// hold the key.
func LoadKEK(devFile string) ([]byte, error) {
	if p := kekEnv(EnvKEKFile); p != "" {
		return keyring.LoadKEK(p)
	}
	if v := kekEnv(EnvKEK); v != "" {
		kek, err := keyring.ParseKEK(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvKEK, err)
		}
		return kek, nil
	}
	if devFile != "" {
		return keyring.DevKEKFile(devFile)
	}
	return nil, fmt.Errorf("secrets: no key-encryption key: set %s (a file, mode 0400) or %s", EnvKEKFile, EnvKEK)
}

// OpenKeyring loads the keyring from db with kek, making the keys of the
// purposes it doesn't have yet.
func OpenKeyring(ctx context.Context, db *store.DB, kek []byte) (*keyring.Keyring, error) {
	w, err := keyring.NewLocalWrapper(kek)
	if err != nil {
		return nil, fmt.Errorf("secrets: %w", err)
	}
	kr, err := keyring.Load(ctx, sqlkeystore.New(db.DB), w, []keyring.Purpose{Purpose, PurposeSession, PurposeToken, PurposeTOTP, PurposeAuth, PurposeTelegram, PurposeAudit})
	if err != nil {
		return nil, fmt.Errorf("secrets: keyring: %w", err)
	}
	return kr, nil
}

// Store reads and writes secrets.
type Store struct {
	db   *store.DB
	kr   *keyring.Keyring
	feed *changefeed.Recorder
}

// New returns a Store; feed may be nil.
func New(db *store.DB, kr *keyring.Keyring, feed *changefeed.Recorder) *Store {
	return &Store{db: db, kr: kr, feed: feed}
}

var namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// ValidName reports whether name can name a secret: an environment variable
// name.
func ValidName(name string) bool { return namePattern.MatchString(name) }

func aad(name string) []byte { return keyring.AAD("secrets", "value_enc", name) }

const cols = `name, description, version, rotated_at, revision, created_at, updated_at, updated_by`

func scan(scan func(...any) error) (Secret, error) {
	var s Secret
	var rotated, created, updated int64
	err := scan(&s.Name, &s.Description, &s.Version, &rotated, &s.Revision, &created, &updated, &s.UpdatedBy)
	s.RotatedAt, s.CreatedAt, s.UpdatedAt = sqlitedb.FromMicros(rotated), sqlitedb.FromMicros(created), sqlitedb.FromMicros(updated)
	return s, err
}

// List returns every secret, by name.
func (s *Store) List(ctx context.Context) ([]Secret, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+cols+` FROM secrets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Secret
	for rows.Next() {
		sec, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, sec)
	}
	return out, rows.Err()
}

// Get returns one secret, without its value.
func (s *Store) Get(ctx context.Context, name string) (Secret, error) {
	sec, err := scan(s.db.Read().QueryRowContext(ctx, `SELECT `+cols+` FROM secrets WHERE name = ?`, name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return sec, apperr.New(apperr.CodeNotFound, "secret %q not found", name)
	}
	return sec, err
}

// Put is a write of a secret.
type Put struct {
	Name        string
	Description string
	// Value, when not nil, sets the value: required on create, a rotation
	// on update. Nil keeps the stored value.
	Value *string
	// IfMatch is the revision the caller last saw; 0 creates (or, with
	// Upsert, writes unconditionally).
	IfMatch int64
	Upsert  bool
}

// Put creates or updates a secret.
func (s *Store) Put(ctx context.Context, by string, p Put) (Secret, error) {
	if !ValidName(p.Name) {
		return Secret{}, apperr.New(apperr.CodeInvalid, "secret name %q: use an environment variable name (letters, digits, '_')", p.Name)
	}
	if p.Value != nil && len(*p.Value) > MaxValue {
		return Secret{}, apperr.New(apperr.CodeInvalid, "secret %q is longer than %d bytes", p.Name, MaxValue)
	}
	var out Secret
	err := s.db.Tx(ctx, "secrets.put", func(tx *store.Tx) error {
		cur, err := scan(tx.QueryRowContext(ctx, `SELECT `+cols+` FROM secrets WHERE name = ?`, p.Name).Scan)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		switch {
		case exists && p.IfMatch == 0 && !p.Upsert:
			return apperr.New(apperr.CodeAlreadyExists, "secret %q already exists", p.Name)
		case !exists && p.IfMatch != 0:
			return apperr.New(apperr.CodeNotFound, "secret %q not found", p.Name)
		case exists && p.IfMatch != 0 && p.IfMatch != cur.Revision:
			return apperr.New(apperr.CodePrecondition, "secret %q changed: revision %d, not %d", p.Name, cur.Revision, p.IfMatch)
		case !exists && p.Value == nil:
			return apperr.New(apperr.CodeInvalid, "secret %q needs a value", p.Name)
		}
		now := tx.NowMicros()
		var sealed []byte
		if p.Value != nil {
			if sealed, err = s.kr.Seal(Purpose, aad(p.Name), []byte(*p.Value)); err != nil {
				return fmt.Errorf("secrets: seal: %w", err)
			}
		}
		action := changefeed.Updated
		switch {
		case !exists:
			action = changefeed.Created
			_, err = tx.ExecContext(ctx, `INSERT INTO secrets (name, description, value_enc, version, rotated_at, revision, created_at, updated_at, updated_by)
				VALUES (?, ?, ?, 1, ?, 1, ?, ?, ?)`, p.Name, p.Description, sealed, now, now, now, by)
		case sealed != nil:
			_, err = tx.ExecContext(ctx, `UPDATE secrets SET description = ?, value_enc = ?, version = version + 1, rotated_at = ?,
				revision = revision + 1, updated_at = ?, updated_by = ? WHERE name = ?`, p.Description, sealed, now, now, by, p.Name)
		default:
			_, err = tx.ExecContext(ctx, `UPDATE secrets SET description = ?, revision = revision + 1, updated_at = ?, updated_by = ?
				WHERE name = ?`, p.Description, now, by, p.Name)
		}
		if err != nil {
			return err
		}
		if out, err = scan(tx.QueryRowContext(ctx, `SELECT `+cols+` FROM secrets WHERE name = ?`, p.Name).Scan); err != nil {
			return err
		}
		return s.record(ctx, tx, p.Name, action, out.Revision)
	})
	return out, err
}

// Delete removes a secret. ifMatch 0 skips the revision check.
func (s *Store) Delete(ctx context.Context, name string, ifMatch int64) error {
	return s.db.Tx(ctx, "secrets.delete", func(tx *store.Tx) error {
		var rev int64
		err := tx.QueryRowContext(ctx, `SELECT revision FROM secrets WHERE name = ?`, name).Scan(&rev)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.New(apperr.CodeNotFound, "secret %q not found", name)
		}
		if err != nil {
			return err
		}
		if ifMatch != 0 && ifMatch != rev {
			return apperr.New(apperr.CodePrecondition, "secret %q changed: revision %d, not %d", name, rev, ifMatch)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM secrets WHERE name = ?`, name); err != nil {
			return err
		}
		return s.record(ctx, tx, name, changefeed.Deleted, rev+1)
	})
}

func (s *Store) record(ctx context.Context, tx *store.Tx, name, action string, rev int64) error {
	if s.feed == nil {
		return nil
	}
	_, err := s.feed.Record(ctx, tx, changefeed.Change{Type: "secret", ID: name, Action: action, Version: rev})
	return err
}

// ErrRead is Value failing to read a stored secret (the database, a cancelled
// context), which says nothing about whether it opens.
var ErrRead = errors.New("secrets: read")

// Value opens a secret's value, to hand it to what uses it. It returns
// ok false when there is no such secret.
func (s *Store) Value(ctx context.Context, name string) (string, bool, error) {
	var sealed []byte
	err := s.db.Read().QueryRowContext(ctx, `SELECT value_enc FROM secrets WHERE name = ?`, name).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("%w %s: %w", ErrRead, name, err)
	}
	v, err := s.kr.Open(Purpose, aad(name), sealed)
	if err != nil {
		return "", false, fmt.Errorf("secrets: open %s: %w", name, err)
	}
	return string(v), true, nil
}

// Lookup returns a function for tools.Set.Profile and the like: a name's
// value from the store, else from the process environment (development and
// bootstrap). A store error makes the name look unset, and is kept for Err.
func (s *Store) Lookup(ctx context.Context) *Lookup {
	return &Lookup{ctx: ctx, s: s}
}

// Lookup resolves secret names; see Store.Lookup.
type Lookup struct {
	ctx context.Context
	s   *Store
	err error
	// FromEnv lists the names that came from the environment.
	FromEnv []string
}

// Get returns name's value.
func (l *Lookup) Get(name string) string {
	if l.s != nil {
		v, ok, err := l.s.Value(l.ctx, name)
		if err != nil {
			l.err = errors.Join(l.err, err)
			return ""
		}
		if ok {
			return v
		}
	}
	if Hidden(name) {
		return ""
	}
	v := os.Getenv(name)
	if v != "" {
		l.FromEnv = append(l.FromEnv, name)
	}
	return v
}

// Err returns the store errors Get met.
func (l *Lookup) Err() error { return l.err }
