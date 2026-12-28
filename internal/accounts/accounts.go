// Package accounts keeps the console's accounts (docs/console.md, "Accounts and
// sign-in"): who signs in, with their password hash, second factor, recovery
// codes and SSO identities. Store is go-x auth/webapi's UserStore over the
// database, and the rbac grant loader of the console's roles.
package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/webapi"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Domain is the rbac domain of the console's accounts.
const Domain = "wisp"

// The console's roles: an admin may do everything; an operator account sees
// its own operators' conversations, feedback, playground, workers, memory and iOS app (the
// API narrows each to the account's operators).
const (
	RoleAdmin    rbac.Role = "admin"
	RoleOperator rbac.Role = "operator"
)

// Policy is the console's roles and their permissions.
var Policy = rbac.Policy{
	Roles: map[rbac.Role][]rbac.Permission{
		RoleAdmin: {{Object: rbac.Wildcard, Action: rbac.Wildcard}},
		RoleOperator: {
			{Object: "system", Action: "read"},
			{Object: "conversations", Action: "read"},
			{Object: "feedback", Action: "read"}, {Object: "feedback", Action: "write"},
			{Object: "playground", Action: "read"}, {Object: "playground", Action: "write"},
			{Object: "chat", Action: "read"}, {Object: "chat", Action: "write"},
			{Object: "app", Action: "read"}, {Object: "app", Action: "write"},
			{Object: "attachments", Action: "read"}, {Object: "attachments", Action: "write"},
			{Object: "workers", Action: "read"},
			{Object: "brain", Action: "read"},
			{Object: "memory", Action: "read"}, {Object: "memory", Action: "write"},
			{Object: "audio", Action: "read"},
			{Object: "watch", Action: "read"}, // ids and types only, for live updates
		},
	},
	Order: []rbac.Role{RoleAdmin, RoleOperator},
}

// ValidRole reports whether r is one of the roles.
func ValidRole(r string) bool { _, ok := Policy.Roles[rbac.Role(r)]; return ok }

var usernameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// Normalize trims and lower-cases a username, as webapi does with what a
// client sends.
func Normalize(username string) string { return strings.ToLower(strings.TrimSpace(username)) }

// ValidUsername reports whether u (normalized) is a username an account may have.
func ValidUsername(u string) bool { return usernameRE.MatchString(u) }

// Account is an account as the console shows it: never its credentials.
type Account struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	HasPassword bool   `json:"has_password"`
	TwoFactor   bool   `json:"two_factor"`
	Identities  int    `json:"identities" doc:"How many SSO identities are linked"`
	// Operators are those it is linked to: the ones an operator account sees,
	// and the ones an admin speaks for.
	Operators []string  `json:"operators"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Identity is an SSO identity linked to an account.
type Identity struct {
	Issuer    string    `json:"issuer"`
	Subject   string    `json:"subject"`
	Email     string    `json:"email,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Store is the accounts table. It is safe for concurrent use.
type Store struct {
	db  *store.DB
	now func() time.Time
}

// New returns the store over db.
func New(db *store.DB) *Store { return &Store{db: db, now: time.Now} }

var _ webapi.UserStore = (*Store)(nil)

const userCols = `id, username, display_name, password_hash, totp_secret, totp_enabled, totp_last_step`

func scanUser(row interface{ Scan(...any) error }) (webapi.User, error) {
	var u webapi.User
	var secret []byte
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &secret, &u.TOTPEnabled, &u.TOTPLastStep)
	if errors.Is(err, sql.ErrNoRows) {
		return webapi.User{}, fmt.Errorf("accounts: %w", webapi.ErrNotFound)
	}
	if err != nil {
		return webapi.User{}, fmt.Errorf("accounts: %w", err)
	}
	u.TOTPSecret = secret
	return u, nil
}

// UserByUsername implements webapi.UserStore.
func (s *Store) UserByUsername(ctx context.Context, username string) (webapi.User, error) {
	if err := ctx.Err(); err != nil {
		return webapi.User{}, err
	}
	return scanUser(s.db.Read().QueryRowContext(ctx, `SELECT `+userCols+` FROM accounts WHERE username = ?`, username))
}

// UserByID implements webapi.UserStore.
func (s *Store) UserByID(ctx context.Context, id string) (webapi.User, error) {
	if err := ctx.Err(); err != nil {
		return webapi.User{}, err
	}
	return scanUser(s.db.Read().QueryRowContext(ctx, `SELECT `+userCols+` FROM accounts WHERE id = ?`, id))
}

// UserByIdentity implements webapi.UserStore.
func (s *Store) UserByIdentity(ctx context.Context, issuer, subject string) (webapi.User, error) {
	if err := ctx.Err(); err != nil {
		return webapi.User{}, err
	}
	return scanUser(s.db.Read().QueryRowContext(ctx, `SELECT `+prefixed("a.")+` FROM accounts a
		JOIN account_identities i ON i.account_id = a.id WHERE i.issuer = ? AND i.subject = ?`, issuer, subject))
}

func prefixed(p string) string {
	cols := strings.Split(userCols, ", ")
	for i, c := range cols {
		cols[i] = p + c
	}
	return strings.Join(cols, ", ")
}

// CreateFederated implements webapi.UserStore: an admin account for a first
// SSO sign-in the JIT rules allowed, named after the identity's preferred
// username or e-mail.
func (s *Store) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	if err := ctx.Err(); err != nil {
		return webapi.User{}, err
	}
	var u webapi.User
	err := s.db.Tx(ctx, "accounts.create_federated", func(tx *store.Tx) error {
		var linked string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM account_identities WHERE issuer = ? AND subject = ?`, c.Issuer, c.Subject).Scan(&linked)
		if err == nil {
			u, err = scanUser(tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM accounts WHERE id = ?`, linked))
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		base := usernameFrom(c)
		name := base
		for i := 2; ; i++ {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE username = ?`, name).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				break
			}
			name = base + "-" + strconv.Itoa(i)
		}
		now := s.now()
		u = webapi.User{ID: trace.NewID(now), Username: name, DisplayName: c.Name}
		// Least privilege: an operator account with no operators, until an
		// admin links some. Only the very first account is an admin.
		role := RoleOperator
		var admins int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE role = ?`, string(RoleAdmin)).Scan(&admins); err != nil {
			return err
		}
		if admins == 0 {
			role = RoleAdmin
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO accounts (id, username, display_name, role, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)`, u.ID, u.Username, u.DisplayName, string(role), now.UnixMicro(), now.UnixMicro()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO account_identities (issuer, subject, account_id, email, created_at) VALUES (?, ?, ?, ?, ?)`,
			c.Issuer, c.Subject, u.ID, c.Email, now.UnixMicro())
		return err
	})
	if err != nil {
		return webapi.User{}, fmt.Errorf("accounts: create for SSO: %w", err)
	}
	return u, nil
}

// usernameFrom picks a username from SSO claims: the preferred username, the
// e-mail's local part, or "user".
func usernameFrom(c oidc.Claims) string {
	for _, cand := range []string{c.PreferredUsername, strings.SplitN(c.Email, "@", 2)[0]} {
		var b strings.Builder
		for _, r := range Normalize(cand) {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
				b.WriteRune(r)
			}
		}
		u := strings.TrimLeft(b.String(), "._-")
		if len(u) > 56 {
			u = u[:56]
		}
		if ValidUsername(u) {
			return u
		}
	}
	return "user"
}

// MayChange runs the check that ctx carries for a change of an account, if it
// carries one: that the session asking for the change is live and the account
// is as the request relied on. It goes first in the transaction of the change.
func MayChange(ctx context.Context, tx *store.Tx, userID string) error {
	check, ok := webapi.ChangeCheckFrom(ctx)
	if !ok {
		return nil
	}
	// The zero User for an account that is gone.
	now, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM accounts WHERE id = ?`, userID))
	if err != nil && !errors.Is(err, webapi.ErrNotFound) {
		return err
	}
	return check(ctx, tx, now)
}

// change runs fn in a write transaction, once the account may be changed.
func (s *Store) change(ctx context.Context, name, userID string, fn func(*store.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.db.Tx(ctx, name, func(tx *store.Tx) error {
		if err := MayChange(ctx, tx, userID); err != nil {
			return err
		}
		return fn(tx)
	})
}

// administer runs an administrator's change in a write transaction, once its
// caller is found signed in and an admin still. then runs in the same
// transaction, after the change. The command line has no caller to check.
func (s *Store) administer(ctx context.Context, name string, fn func(*store.Tx) error, then ...func(*store.Tx) error) error {
	return s.db.Tx(ctx, name, func(tx *store.Tx) error {
		if err := callerStands(ctx, tx); err != nil {
			return err
		}
		for _, f := range append([]func(*store.Tx) error{fn}, then...) {
			if err := f(tx); err != nil {
				return err
			}
		}
		return nil
	})
}

func callerStands(ctx context.Context, tx *store.Tx) error {
	check, ok := webapi.CallerCheckFrom(ctx)
	if !ok {
		return nil
	}
	err := check(ctx, tx)
	if errors.Is(err, webapi.ErrSessionEnded) {
		return apperr.Wrap(apperr.CodeUnauthenticated, err, "sign in required")
	}
	if err != nil {
		return fmt.Errorf("accounts: caller: %w", err)
	}
	p, _ := webapi.PrincipalFrom(ctx)
	var role string
	err = tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = ?`, p.UserID).Scan(&role)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return apperr.New(apperr.CodeUnauthenticated, "sign in required")
	case err != nil:
		return fmt.Errorf("accounts: caller: %w", err)
	case rbac.Role(role) != RoleAdmin:
		return apperr.New(apperr.CodeForbidden, "you do not have permission for this")
	}
	return nil
}

// ReplacePasswordHash implements webapi.UserStore.
func (s *Store) ReplacePasswordHash(ctx context.Context, userID, oldHash, newHash string) (bool, error) {
	ok := false
	err := s.change(ctx, "accounts.password", userID, func(tx *store.Tx) (err error) {
		ok, err = changed(tx.ExecContext(ctx, `UPDATE accounts SET password_hash = ?, updated_at = ? WHERE id = ? AND password_hash = ?`,
			newHash, s.now().UnixMicro(), userID, oldHash))
		return err
	})
	return ok && err == nil, err
}

// BeginTOTP implements webapi.UserStore.
func (s *Store) BeginTOTP(ctx context.Context, userID string, secret []byte) error {
	return s.change(ctx, "accounts.begin_totp", userID, func(tx *store.Tx) error {
		var on bool
		err := tx.QueryRowContext(ctx, `SELECT totp_enabled FROM accounts WHERE id = ?`, userID).Scan(&on)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("accounts: %w", webapi.ErrNotFound)
		case err != nil:
			return err
		case on:
			return webapi.ErrTOTPEnabled
		}
		_, err = tx.ExecContext(ctx, `UPDATE accounts SET totp_secret = ?, updated_at = ? WHERE id = ?`, secret, s.now().UnixMicro(), userID)
		return err
	})
}

// EnableTOTP implements webapi.UserStore.
func (s *Store) EnableTOTP(ctx context.Context, userID string, secret []byte, step int64, recovery [][]byte) (bool, error) {
	ok := false
	err := s.change(ctx, "accounts.enable_totp", userID, func(tx *store.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE accounts SET totp_enabled = 1, totp_last_step = ?, updated_at = ?
			WHERE id = ? AND totp_enabled = 0 AND totp_secret = ?`, step, s.now().UnixMicro(), userID, secret)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil
		}
		ok = true
		return replaceCodes(ctx, tx, userID, recovery)
	})
	return ok && err == nil, err
}

func replaceCodes(ctx context.Context, tx *store.Tx, userID string, digests [][]byte) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_recovery_codes WHERE account_id = ?`, userID); err != nil {
		return err
	}
	// IDs never repeat for an account: the time of the replacement and the position.
	gen := strconv.FormatInt(time.Now().UnixNano(), 36)
	for i, d := range digests {
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_recovery_codes (account_id, id, digest) VALUES (?, ?, ?)`,
			userID, gen+"."+strconv.Itoa(i), d); err != nil {
			return err
		}
	}
	return nil
}

// DisableTOTP implements webapi.UserStore.
func (s *Store) DisableTOTP(ctx context.Context, userID string) error {
	return s.change(ctx, "accounts.disable_totp", userID, func(tx *store.Tx) error {
		_, err := s.disableTOTP(ctx, tx, userID)
		return err
	})
}

// disableTOTP reports whether there is such an account.
func (s *Store) disableTOTP(ctx context.Context, tx *store.Tx, id string) (bool, error) {
	ok, err := changed(tx.ExecContext(ctx, `UPDATE accounts SET totp_enabled = 0, totp_secret = NULL, totp_last_step = 0, updated_at = ?
		WHERE id = ?`, s.now().UnixMicro(), id))
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM account_recovery_codes WHERE account_id = ?`, id)
	return ok, err
}

// AdvanceTOTPStep implements webapi.UserStore.
func (s *Store) AdvanceTOTPStep(ctx context.Context, userID string, prev, next int64) (bool, error) {
	return s.cas(ctx, `UPDATE accounts SET totp_last_step = ? WHERE id = ? AND totp_last_step = ?`, next, userID, prev)
}

// UnusedRecoveryCodes implements webapi.UserStore.
func (s *Store) UnusedRecoveryCodes(ctx context.Context, userID string) ([]webapi.RecoveryCode, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id, digest FROM account_recovery_codes WHERE account_id = ? AND used_at = 0 ORDER BY id`, userID)
	if err != nil {
		return nil, fmt.Errorf("accounts: %w", err)
	}
	defer rows.Close()
	var out []webapi.RecoveryCode
	for rows.Next() {
		var c webapi.RecoveryCode
		if err := rows.Scan(&c.ID, &c.Digest); err != nil {
			return nil, fmt.Errorf("accounts: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UseRecoveryCode implements webapi.UserStore.
func (s *Store) UseRecoveryCode(ctx context.Context, userID, codeID string, digest []byte) (bool, error) {
	return s.cas(ctx, `UPDATE account_recovery_codes SET used_at = ? WHERE account_id = ? AND id = ? AND digest = ? AND used_at = 0`,
		s.now().UnixMicro(), userID, codeID, digest)
}

// ReplaceRecoveryCodes implements webapi.UserStore.
func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID string, digests [][]byte) error {
	return s.change(ctx, "accounts.recovery_codes", userID, func(tx *store.Tx) error { return replaceCodes(ctx, tx, userID, digests) })
}

// cas runs one compare-and-swap statement and reports whether it changed a row.
func (s *Store) cas(ctx context.Context, q string, args ...any) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return changed(s.db.Write().ExecContext(ctx, q, args...))
}

// changed reports whether a statement changed its one row.
func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("accounts: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// --- grants ---

// LoadGrants implements rbac.GrantLoader: every account holds its role.
func (s *Store) LoadGrants(ctx context.Context) ([]rbac.Grant, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id, role FROM accounts`)
	if err != nil {
		return nil, fmt.Errorf("accounts: grants: %w", err)
	}
	defer rows.Close()
	var out []rbac.Grant
	for rows.Next() {
		var id, role string
		if err := rows.Scan(&id, &role); err != nil {
			return nil, err
		}
		out = append(out, rbac.Grant{Subject: id, Role: rbac.Role(role), Domain: Domain})
	}
	return out, rows.Err()
}

// --- administration ---

// List returns every account, by username.
func (s *Store) List(ctx context.Context) ([]Account, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT a.id, a.username, a.display_name, a.role, a.password_hash <> '', a.totp_enabled,
		(SELECT count(*) FROM account_identities i WHERE i.account_id = a.id), a.created_at, a.updated_at
		FROM accounts a ORDER BY a.username`)
	if err != nil {
		return nil, fmt.Errorf("accounts: list: %w", err)
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		var a Account
		var created, updated int64
		if err := rows.Scan(&a.ID, &a.Username, &a.DisplayName, &a.Role, &a.HasPassword, &a.TwoFactor, &a.Identities, &created, &updated); err != nil {
			return nil, err
		}
		a.CreatedAt, a.UpdatedAt = time.UnixMicro(created), time.UnixMicro(updated)
		a.Operators = []string{}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	links, err := s.links(ctx)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if ops := links[out[i].ID]; ops != nil {
			out[i].Operators = ops
		}
	}
	return out, nil
}

func (s *Store) links(ctx context.Context) (map[string][]string, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT account_id, operator FROM account_operators ORDER BY account_id, operator`)
	if err != nil {
		return nil, fmt.Errorf("accounts: operators: %w", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var id, op string
		if err := rows.Scan(&id, &op); err != nil {
			return nil, err
		}
		out[id] = append(out[id], op)
	}
	return out, rows.Err()
}

// Access is what an account may see: every operator, or the listed ones.
type Access struct {
	All       bool
	Operators []string
}

// Sees reports whether the access covers an operator.
func (a Access) Sees(operator string) bool { return a.All || slices.Contains(a.Operators, operator) }

// AccessOf returns an account's access, by id: an admin sees every operator,
// an operator account its linked ones, an unknown account none.
func (s *Store) AccessOf(ctx context.Context, id string) (Access, error) {
	var role string
	err := s.db.Read().QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = ?`, id).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return Access{}, nil
	}
	if err != nil {
		return Access{}, fmt.Errorf("accounts: access: %w", err)
	}
	if rbac.Role(role) == RoleAdmin {
		return Access{All: true}, nil
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT operator FROM account_operators WHERE account_id = ? ORDER BY operator`, id)
	if err != nil {
		return Access{}, fmt.Errorf("accounts: access: %w", err)
	}
	defer rows.Close()
	a := Access{Operators: []string{}}
	for rows.Next() {
		var op string
		if err := rows.Scan(&op); err != nil {
			return Access{}, err
		}
		a.Operators = append(a.Operators, op)
	}
	return a, rows.Err()
}

// Linked reports whether an account is linked to an operator. An admin sees
// every operator, but is only taken for one they are linked to.
func (s *Store) Linked(ctx context.Context, id, operator string) (bool, error) {
	var ok bool
	err := s.db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM account_operators WHERE account_id = ? AND operator = ?)`, id, operator).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("accounts: linked: %w", err)
	}
	return ok, nil
}

// SetAccess sets an account's role and linked operators. The last admin
// keeps the admin role.
func (s *Store) SetAccess(ctx context.Context, id, role string, operators []string) error {
	if !ValidRole(role) {
		return apperr.New(apperr.CodeInvalid, "role %q: admin or operator", role)
	}
	return s.administer(ctx, "accounts.access", func(tx *store.Tx) error {
		var cur string
		err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = ?`, id).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.New(apperr.CodeNotFound, "no account %q", id)
		}
		if err != nil {
			return err
		}
		if cur == string(RoleAdmin) && role != string(RoleAdmin) {
			if err := otherAdmin(ctx, tx, id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET role = ?, updated_at = ? WHERE id = ?`, role, s.now().UnixMicro(), id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_operators WHERE account_id = ?`, id); err != nil {
			return err
		}
		for _, op := range operators {
			if op = strings.TrimSpace(op); op == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO account_operators (account_id, operator) VALUES (?, ?)`, id, op); err != nil {
				return err
			}
		}
		return nil
	})
}

// otherAdmin refuses when id is the only admin.
func otherAdmin(ctx context.Context, tx *store.Tx, id string) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE id <> ? AND role = ?`, id, string(RoleAdmin)).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return apperr.New(apperr.CodeConflict, "this is the last admin: make another account an admin first")
	}
	return nil
}

// Get returns one account, by id or username.
func (s *Store) Get(ctx context.Context, idOrName string) (Account, error) {
	all, err := s.List(ctx)
	if err != nil {
		return Account{}, err
	}
	n := Normalize(idOrName)
	for _, a := range all {
		if a.ID == idOrName || a.Username == n {
			return a, nil
		}
	}
	return Account{}, apperr.New(apperr.CodeNotFound, "no account %q", idOrName)
}

// Create adds an admin account with a password hash (empty: SSO only).
func (s *Store) Create(ctx context.Context, username, displayName, passwordHash string) (Account, error) {
	u := Normalize(username)
	if !ValidUsername(u) {
		return Account{}, apperr.New(apperr.CodeInvalid, "username %q: lower-case letters, digits, '.', '_' and '-', starting with a letter or digit", username)
	}
	now := s.now()
	id := trace.NewID(now)
	err := s.administer(ctx, "accounts.create", func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE username = ?`, u).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return apperr.New(apperr.CodeConflict, "there is already an account %q", u)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO accounts (id, username, display_name, password_hash, role, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, id, u, strings.TrimSpace(displayName), passwordHash, string(RoleAdmin), now.UnixMicro(), now.UnixMicro())
		return err
	})
	if err != nil {
		return Account{}, err
	}
	return s.Get(ctx, id)
}

// Rename sets an account's display name.
func (s *Store) Rename(ctx context.Context, id, displayName string) error {
	return s.administer(ctx, "accounts.rename", func(tx *store.Tx) error {
		return found(id)(changed(tx.ExecContext(ctx, `UPDATE accounts SET display_name = ?, updated_at = ? WHERE id = ?`,
			strings.TrimSpace(displayName), s.now().UnixMicro(), id)))
	})
}

// found turns a change of no row into the error that there is no account id.
func found(id string) func(bool, error) error {
	return func(ok bool, err error) error {
		if err == nil && !ok {
			err = apperr.New(apperr.CodeNotFound, "no account %q", id)
		}
		return err
	}
}

// SetPasswordHash replaces an account's password hash, whatever it was (an
// administrator's reset). then runs in the same transaction: what ends the
// account's sessions, see signin.Service.
func (s *Store) SetPasswordHash(ctx context.Context, id, hash string, then ...func(*store.Tx) error) error {
	return s.administer(ctx, "accounts.set_password", func(tx *store.Tx) error {
		return found(id)(changed(tx.ExecContext(ctx, `UPDATE accounts SET password_hash = ?, updated_at = ? WHERE id = ?`, hash, s.now().UnixMicro(), id)))
	}, then...)
}

// ResetTOTP turns an account's second factor off (an administrator's reset),
// with then in the same transaction.
func (s *Store) ResetTOTP(ctx context.Context, id string, then ...func(*store.Tx) error) error {
	return s.administer(ctx, "accounts.reset_totp", func(tx *store.Tx) error {
		return found(id)(s.disableTOTP(ctx, tx, id))
	}, then...)
}

// Delete removes an account with its codes and identities. The last account
// that can sign in is never deleted. then runs in the same transaction.
func (s *Store) Delete(ctx context.Context, id string, then ...func(*store.Tx) error) error {
	return s.administer(ctx, "accounts.delete", func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE id <> ?`, id).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return apperr.New(apperr.CodeConflict, "this is the last account: add another one first")
		}
		var role string
		if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = ?`, id).Scan(&role); err == nil && role == string(RoleAdmin) {
			if err := otherAdmin(ctx, tx, id); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if k, _ := res.RowsAffected(); k == 0 {
			return apperr.New(apperr.CodeNotFound, "no account %q", id)
		}
		return nil
	}, then...)
}

// Count returns how many accounts there are.
func (s *Store) Count(ctx context.Context) (int, error) {
	var n int
	err := s.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM accounts`).Scan(&n)
	return n, err
}

// AccountIdentities returns an account's SSO identities, for administrators.
func (s *Store) AccountIdentities(ctx context.Context, id string) ([]Identity, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT issuer, subject, email, created_at FROM account_identities WHERE account_id = ? ORDER BY created_at`, id)
	if err != nil {
		return nil, fmt.Errorf("accounts: identities: %w", err)
	}
	defer rows.Close()
	out := []Identity{}
	for rows.Next() {
		var i Identity
		var at int64
		if err := rows.Scan(&i.Issuer, &i.Subject, &i.Email, &at); err != nil {
			return nil, err
		}
		i.CreatedAt = time.UnixMicro(at)
		out = append(out, i)
	}
	return out, rows.Err()
}

// --- webapi.IdentityLinker: a signed-in user's own identities ---

// Identities returns the user's SSO identities, oldest first.
func (s *Store) Identities(ctx context.Context, userID string) ([]webapi.Identity, error) {
	list, err := s.AccountIdentities(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]webapi.Identity, 0, len(list))
	for _, i := range list {
		out = append(out, webapi.Identity{Issuer: i.Issuer, Subject: i.Subject, LinkedAt: i.CreatedAt})
	}
	return out, nil
}

// LinkIdentity links (issuer, subject) to the user: idempotent for the same
// user, webapi.ErrIdentityLinked when another user holds it.
func (s *Store) LinkIdentity(ctx context.Context, userID, issuer, subject string) error {
	return s.change(ctx, "accounts.link", userID, func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE id = ?`, userID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("account %q: %w", userID, webapi.ErrNotFound)
		}
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM account_identities WHERE issuer = ? AND subject = ?`, issuer, subject).Scan(&owner)
		switch {
		case err == nil && owner == userID:
			return nil
		case err == nil:
			return webapi.ErrIdentityLinked
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO account_identities (issuer, subject, account_id, email, created_at) VALUES (?, ?, ?, '', ?)`,
			issuer, subject, userID, s.now().UnixMicro())
		return err
	})
}

// UnlinkIdentity removes (issuer, subject) from the user: idempotent, and
// webapi.ErrLastSignInMethod when it is a passwordless user's only identity.
// SQLite runs one write transaction at a time, so the check and the delete
// are one step.
func (s *Store) UnlinkIdentity(ctx context.Context, userID, issuer, subject string) error {
	return s.change(ctx, "accounts.unlink-own", userID, func(tx *store.Tx) error {
		var hasPassword bool
		var held, others int
		err := tx.QueryRowContext(ctx, `SELECT password_hash <> '',
			(SELECT count(*) FROM account_identities WHERE account_id = a.id AND issuer = ? AND subject = ?),
			(SELECT count(*) FROM account_identities WHERE account_id = a.id AND NOT (issuer = ? AND subject = ?))
			FROM accounts a WHERE a.id = ?`, issuer, subject, issuer, subject, userID).Scan(&hasPassword, &held, &others)
		if errors.Is(err, sql.ErrNoRows) || err == nil && held == 0 {
			return nil
		}
		if err != nil {
			return err
		}
		if !hasPassword && others == 0 {
			return webapi.ErrLastSignInMethod
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM account_identities WHERE account_id = ? AND issuer = ? AND subject = ?`, userID, issuer, subject)
		return err
	})
}

// Unlink removes an SSO identity from an account, unless it is the account's
// only way to sign in (an administrator's change). then runs in the same
// transaction.
func (s *Store) Unlink(ctx context.Context, id, issuer, subject string, then ...func(*store.Tx) error) error {
	return s.administer(ctx, "accounts.unlink", func(tx *store.Tx) error {
		var hasPassword bool
		var others int
		if err := tx.QueryRowContext(ctx, `SELECT password_hash <> '', (SELECT count(*) FROM account_identities WHERE account_id = ? AND NOT (issuer = ? AND subject = ?))
			FROM accounts WHERE id = ?`, id, issuer, subject, id).Scan(&hasPassword, &others); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return apperr.New(apperr.CodeNotFound, "no account %q", id)
			}
			return err
		}
		if !hasPassword && others == 0 {
			return apperr.New(apperr.CodeConflict, "this identity is the account's only way to sign in: set a password first")
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM account_identities WHERE account_id = ? AND issuer = ? AND subject = ?`, id, issuer, subject)
		if err != nil {
			return err
		}
		if k, _ := res.RowsAffected(); k == 0 {
			return apperr.New(apperr.CodeNotFound, "no such identity on this account")
		}
		return nil
	}, then...)
}
