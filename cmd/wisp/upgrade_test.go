package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/auditlog"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/signin"
)

// TestOpen010Database opens a database that wisp 0.1.0 wrote and uses what it
// holds: an account with a second factor, a browser session, an API token, a
// stored secret, the change feed and the audit log.
//
// testdata/upgrade-0.1.0.sql is a dump of a database made with the code and
// modules of v0.1.0, with the made-up values below; do not regenerate it with
// newer modules.
func TestOpen010Database(t *testing.T) {
	const (
		kek          = "wisp-upgrade-test-key-0123456789"
		password     = "correct horse battery"
		sessionValue = "kN39tOWyi6j8CZyyMVxi3b7UwVJAcqFOcaU4K18AbXw"
		apiToken     = "wisp_at_GuvK-ar_NPp3Cxqo7KZO6glBLMtQFwrrZNaqPcIVBGQ"
		totpSecret   = "LRDRZQ7QKQSFXEN4FUDW54FQ3KF5QZOX"
		recoveryCode = "72hh-mzqn-gpbd-5s8d"
	)
	ctx := t.Context()
	// The fixture was made at noon; its session is still alive just after.
	now := time.Date(2026, 12, 22, 12, 2, 0, 0, time.UTC)

	dump, err := os.ReadFile(filepath.Join("testdata", "upgrade-0.1.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "wisp.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, string(dump)); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := openDB(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	kr, err := secrets.OpenKeyring(ctx, db, []byte(kek))
	if err != nil {
		t.Fatal(err)
	}
	al, err := auditlog.Open(ctx, db, kr.Sealer(secrets.PurposeAudit), nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := signin.New(ctx, signin.Config{DB: db, Keyring: kr, PublicURL: "https://wisp.example.com", Prefix: "/api/v1/auth",
		Audit: al.Recorder(), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}

	// call sends one request and returns the status, the body and the cookies.
	call := func(h http.Handler, method, url, body string, header http.Header, cookies ...*http.Cookie) (int, map[string]any, []*http.Cookie) {
		t.Helper()
		r := httptest.NewRequest(method, "https://wisp.example.com"+url, strings.NewReader(body))
		for k, v := range header {
			r.Header[k] = v
		}
		r.Header.Set("Origin", "https://wisp.example.com")
		r.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m, w.Result().Cookies()
	}

	// The browser session from before is still signed in.
	old := &http.Cookie{Name: "__Host-wisp_session", Value: sessionValue}
	if st, me, _ := call(s.Handler(), "GET", "/api/v1/auth/me", "", nil, old); st != 200 || me["authenticated"] != true || me["two_factor_enabled"] != true {
		t.Errorf("the old session: %d %v", st, me)
	}

	// The API token still works.
	guarded := s.Guard(signin.AreaPermission("/api/v1"))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	if st, p, _ := call(guarded, "GET", "/api/v1/system", "", http.Header{"Authorization": {"Bearer " + apiToken}}); st != 200 {
		t.Errorf("the old API token: %d %v", st, p)
	}

	// Signing in asks for the second factor; the authenticator and a recovery
	// code from before both pass it.
	key, err := otp.DecodeSecret(totpSecret)
	if err != nil {
		t.Fatal(err)
	}
	totp := otp.TOTP{}
	for field, code := range map[string]string{"code": totp.Code(key, totp.Step(now)), "recovery_code": recoveryCode} {
		st, me, cookies := call(s.Handler(), "POST", "/api/v1/auth/login", `{"username":"sam","password":"`+password+`"}`, nil)
		if st != 200 || me["mfa_required"] != true {
			t.Fatalf("sign-in: %d %v", st, me)
		}
		csrf, _ := me["csrf_token"].(string)
		st, me, _ = call(s.Handler(), "POST", "/api/v1/auth/login/2fa", `{"`+field+`":"`+code+`"}`, http.Header{"X-Csrf-Token": {csrf}}, cookies...)
		if st != 200 {
			t.Errorf("second factor %q: %d %v", code, st, me)
		}
		// The cookie the login answer set is refused after the second factor,
		// and /me sets no cookie, neither a new one nor a clearing one.
		if st, me, set := call(s.Handler(), "GET", "/api/v1/auth/me", "", nil, cookies...); st != 200 || me["authenticated"] != false || len(set) != 0 {
			t.Errorf("/me with the cookie from before the second factor %q: %d %v, set-cookie %v", code, st, me, set)
		}
	}

	// New session IDs have the same form as the stored ones.
	var id string
	if err := db.Read().QueryRowContext(ctx, `SELECT id FROM auth_sessions ORDER BY created_at DESC LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := ulid.Parse(id); err != nil {
		t.Errorf("new session ID %q: %v", id, err)
	}

	// A token issued now has the same ID form.
	var owner string
	if err := db.Read().QueryRowContext(ctx, `SELECT owner_id FROM auth_api_tokens LIMIT 1`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueToken(ctx, owner, "upgrade", nil, 0); err != nil {
		t.Fatal(err)
	}
	var tokenID string
	if err := db.Read().QueryRowContext(ctx, `SELECT id FROM auth_api_tokens ORDER BY created_at DESC LIMIT 1`).Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	if _, err := ulid.Parse(tokenID); err != nil {
		t.Errorf("new token ID %q: %v", tokenID, err)
	}

	feed := changefeed.NewRecorder(pubsub.New[changefeed.Change]())
	if v, ok, err := secrets.New(db, kr, feed).Value(ctx, "EXAMPLE_KEY"); err != nil || !ok || v != "example value" {
		t.Errorf("the stored secret: %q %v %v", v, ok, err)
	}
	changes, err := changefeed.Since(ctx, db.Read(), 0, 10)
	if err != nil || len(changes) == 0 || changes[0].Type != "secret" {
		t.Errorf("the change feed: %v %v", changes, err)
	}
	if res, err := al.Chain.Verify(ctx); err != nil || !res.OK || res.Events < 3 {
		t.Errorf("the audit chain: %+v %v", res, err)
	}
}
