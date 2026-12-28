package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	xmem "github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/sqlkeystore"
	"github.com/aurimasniekis/go-x/sqlmigrate"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// The databases of earlier versions. Each testdata/upgrade-<version>.sql is a
// dump of a database that a throwaway test wrote inside a checkout of that
// version's tag, with its own code and go-x modules: signing in over the
// sign-in handler, SSO against a provider on loopback, dreams with a scripted
// backend. Every name, password, token and key in them is made up. Do not
// make them again with newer code.
var upgrades = []upgrade{
	{version: "0.1.0", auditHead: 3, auditHash: "Q9AyGG4LVhPU+o0TThc1zwYolA1o+JEwhcZgmnBqSQ4="},
	{version: "0.2.0", now: "2026-12-24T12:01:04.828657Z", feed: 0,
		session: "v72CR0oDZJd8E-Vk93EiJc2HuSOFBWT4Y4KSKgZtwvU", token: "wisp_at_Xy19lmpR76obTdifF1A79LZLpPeaolwAQ53eVZ6OqBM",
		totp: "OAGTCCVF6ASFNOWEHKBF4YAS2UVQVEF3", recovery: "9pey-3n53-dsbe-ztde", auditHead: 4, auditHash: "sj5In3Q+VMQSsWFFAq6r78TICTKgYxfNohIGpW9NtLM="},
	{version: "0.3.0", now: "2026-12-24T17:59:08.654321Z", feed: 2,
		session: "qaVUI4g0zkEahBkn8EUJItWtAaPhbZ7rRGyAlP3DzmQ", token: "wisp_at_43fEMJy7DwjDeXYTNOj6FzyFGZkCUQjhKIuCuxp3dxw",
		totp: "V7N7JQDMZCT4CNVVH2NTEKONDRU2OEYL", recovery: "5emw-ppb6-mry3-6km1", auditHead: 6, auditHash: "OC1SbZRmI/0zv0ESM6z0h73I2u6qZznhe1lV1SGxQRw="},
}

const (
	upgradeKEK      = "wisp-upgrade-test-key-0123456789"
	upgradePassword = "correct horse battery"
)

type upgrade struct {
	version string
	// now is when the fixture was finished; empty for 0.1.0, which
	// TestOpen010Database covers.
	now                            string
	session, token, totp, recovery string
	// feed is how many changes were left of the three the feed counted.
	feed int
	// auditHead and auditHash are the audit log's head, as the check of the
	// tag's own auditchain gave it.
	auditHead int64
	auditHash string
}

// load writes the fixture's database, still in its old form.
func (u upgrade) load(t *testing.T) (path string) {
	t.Helper()
	dump, err := os.ReadFile(filepath.Join("testdata", "upgrade-"+u.version+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "wisp.db")
	rawExec(t, path, "BEGIN;\n"+string(dump)+"COMMIT;")
	return path
}

func rawExec(t *testing.T, path, query string) {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

func mustOpen(t *testing.T, path string) *store.DB {
	t.Helper()
	db, err := openDB(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// contents returns a database's schema, sorted, and the rows of each table.
func contents(t *testing.T, path string) (schema []string, rows map[string][]map[string]any) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	query := func(q string) []map[string]any {
		rs, err := db.QueryContext(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		cols, _ := rs.Columns()
		out := []map[string]any{}
		for rs.Next() {
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rs.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			m := map[string]any{}
			for i, c := range cols {
				m[c] = vals[i]
			}
			out = append(out, m)
		}
		if err := rs.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	rows = map[string][]map[string]any{"sqlite_sequence": query("SELECT * FROM sqlite_sequence ORDER BY name")}
	for _, m := range query("SELECT type, name, tbl_name, sql FROM sqlite_schema") {
		schema = append(schema, fmt.Sprintf("%v %v on %v: %v", m["type"], m["name"], m["tbl_name"], m["sql"]))
		if name := m["name"].(string); m["type"] == "table" && !strings.HasPrefix(name, "sqlite_") {
			rows[name] = query(`SELECT * FROM "` + name + `" ORDER BY 1, 2`)
		}
	}
	slices.Sort(schema)
	return schema, rows
}

func diffLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	for _, l := range got {
		if !slices.Contains(want, l) {
			t.Errorf("%s: unexpected %s", what, l)
		}
	}
	for _, l := range want {
		if !slices.Contains(got, l) {
			t.Errorf("%s: missing %s", what, l)
		}
	}
}

// renamed are the sign-in tables' new names.
var renamed = map[string]string{"sessions": "auth_sessions", "api_tokens": "auth_api_tokens", "oidc_states": "auth_oidc_states", "auth_backoff": "auth_login_throttle"}

// converted is what a row must be after the upgrade.
func converted(table string, row map[string]any) map[string]any {
	out := map[string]any{}
	for c, v := range row {
		n, isInt := v.(int64)
		switch {
		case strings.HasSuffix(c, "_us"):
			out[strings.TrimSuffix(c, "_us")+"_at"] = n / 1000
		case table == "changes" && c == "at", table == "schema_migrations" && c == "applied_at",
			strings.HasPrefix(table, "keyring_") && strings.HasSuffix(c, "_at") && isInt:
			out[c] = n / 1000
		case table == "memory_blobs" && c == "touched":
			out["touched_at"] = n / 1_000_000
		default:
			out[c] = v
		}
	}
	if table == "api_tokens" {
		out["public_id"] = nil
	}
	return out
}

// TestUpgradeRows: an upgraded database has the schema of a new one, and
// every row it had, with the times in milliseconds.
func TestUpgradeRows(t *testing.T) {
	fresh := filepath.Join(t.TempDir(), "new.db")
	db := mustOpen(t, fresh)
	kr, err := secrets.OpenKeyring(t.Context(), db, []byte(upgradeKEK))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auditlog.Open(t.Context(), db, kr.Sealer(secrets.PurposeAudit), nil); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	wantSchema, freshRows := contents(t, fresh)
	for _, u := range upgrades {
		t.Run(u.version, func(t *testing.T) {
			path := u.load(t)
			_, before := contents(t, path)
			var log bytes.Buffer
			db, err := openDBLog(t.Context(), path, slog.New(slog.NewTextHandler(&log, nil)))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if !strings.Contains(log.String(), "go_x_data") || !strings.Contains(log.String(), "converted the table of applied migrations") {
				t.Errorf("log: %s", log.String())
			}
			// The old audit log waits for wisp serve; then it is the archive.
			notOldAudit := func(schema []string) []string {
				return slices.DeleteFunc(schema, func(l string) bool { return strings.Contains(l, " on auditchain_") })
			}
			schema, after := contents(t, path)
			diffLines(t, "schema", notOldAudit(schema), wantSchema)
			for _, table := range []string{"sessions", "api_tokens", "oidc_states", "auth_backoff", "changes", "keyring_keys", "keyring_canary",
				"memory_blobs", "memory_heads", "auditchain_events", "accounts", "secrets", "items", "meta"} {
				old, ok := before[table]
				if !ok { // the memory came after 0.1.0
					continue
				}
				name := table
				if n := renamed[table]; n != "" {
					name = n
				}
				if len(old) != len(after[name]) {
					t.Errorf("%s: %d rows, had %d", table, len(after[name]), len(old))
					continue
				}
				for i, row := range old {
					if want := converted(table, row); fmt.Sprint(after[name][i]) != fmt.Sprint(want) {
						t.Errorf("%s:\n got %v\nwant %v", table, after[name][i], want)
					}
				}
			}
			counter := before["sqlite_sequence"]
			if got := after["sqlite_sequence"]; len(got) != 1 || fmt.Sprint(got[0]) != fmt.Sprint(counter[len(counter)-1]) {
				t.Errorf("the feed's counter: %v, was %v", got, counter)
			}
			// Migrations: the old rows as they were, then the new ones.
			applied := after["schema_migrations"]
			for i, row := range before["schema_migrations"] {
				if want := converted("schema_migrations", row); fmt.Sprint(applied[slices.IndexFunc(applied, func(m map[string]any) bool { return m["version"] == row["version"] })]) != fmt.Sprint(want) {
					t.Errorf("migration %d: want %v", i, want)
				}
			}
			for i, row := range freshRows["schema_migrations"] {
				if i >= len(applied) || applied[i]["version"] != row["version"] || applied[i]["checksum"] != row["checksum"] {
					t.Fatalf("migrations: %d applied, a new database has %d", len(applied), len(freshRows["schema_migrations"]))
				}
			}
			verifyModules(t, db)
			_ = db.Close()
			db = mustOpen(t, path) // a second start finds nothing to do

			convertAudit(t, db, u.auditHead, u.auditHash)
			schema, after = contents(t, path)
			diffLines(t, "schema after serve", notOldAudit(schema), wantSchema)
			for _, table := range []string{"auditchain_events", "auditchain_prune"} {
				if after[table] != nil || fmt.Sprint(after[table+"_v1"]) != fmt.Sprint(before[table]) {
					t.Errorf("the archive of %s differs", table)
				}
			}
			for i, row := range before["auditchain_events"] {
				got := after["audit_events"][i]
				row["at"] = row["at"].(int64) / 1000
				for _, c := range []string{"sealed", "prev_hash", "hash"} { // new ones, which the chain's check covers
					delete(row, c)
					delete(got, c)
				}
				if fmt.Sprint(got) != fmt.Sprint(row) {
					t.Errorf("event %d:\n got %v\nwant %v", i+1, got, row)
				}
			}
		})
	}
	t.Run("new", func(t *testing.T) { verifyModules(t, mustOpen(t, fresh)) })
}

// convertAudit opens the audit log as wisp serve does and checks that it is
// whole, and that it says what the old one's head was.
func convertAudit(t *testing.T, db *store.DB, head int64, hash string) *auditlog.Log {
	t.Helper()
	kr, err := secrets.OpenKeyring(t.Context(), db, []byte(upgradeKEK))
	if err != nil {
		t.Fatal(err)
	}
	al, err := auditlog.Open(t.Context(), db, kr.Sealer(secrets.PurposeAudit), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := al.Chain.Verify(t.Context()); err != nil || !res.OK || res.Events != head+1 {
		t.Errorf("the audit log: %+v %v, want %d events", res, err, head+1)
	}
	b, err := al.BeforeUpgrade(t.Context())
	if err != nil || b == nil || !b.OK || b.Problem != "" || b.Events != head || b.HeadSeq != head || base64.StdEncoding.EncodeToString(b.HeadHash) != hash {
		t.Errorf("before the upgrade: %+v %v, want the head %d %s", b, err, head, hash)
	}
	return al
}

func verifyModules(t *testing.T, db *store.DB) {
	t.Helper()
	ctx := t.Context()
	mem, err := xmem.NewSQL(db.Write())
	if err != nil {
		t.Fatal(err)
	}
	mig, err := sqlmigrate.New(migrations.Go())
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sqlstore.Verify(ctx, db.DB), auditchain.Verify(ctx, db.Write()), changefeed.Verify(ctx, db.Read()), sqlkeystore.Verify(ctx, db.DB), mem.Verify(ctx), mig.Verify(ctx, db.Write())); err != nil {
		t.Error(err)
	}
}

// upgraded is an opened fixture with the services over it.
type upgraded struct {
	db  *store.DB
	al  *auditlog.Log
	s   *signin.Service
	st  *secrets.Store
	tm  *token.Manager[webapi.TokenScope]
	now time.Time
}

func openUpgrade(t *testing.T, u upgrade, sso signin.SSO, lookup func(string) string) *upgraded {
	t.Helper()
	ctx := t.Context()
	now, err := time.Parse(time.RFC3339Nano, u.now)
	if err != nil {
		t.Fatal(err)
	}
	up := &upgraded{db: mustOpen(t, u.load(t)), now: now.Add(time.Second)}
	clock := func() time.Time { return up.now }
	kr, err := secrets.OpenKeyring(ctx, up.db, []byte(upgradeKEK))
	if err != nil {
		t.Fatal(err)
	}
	if up.al, err = auditlog.Open(ctx, up.db, kr.Sealer(secrets.PurposeAudit), nil); err != nil {
		t.Fatal(err)
	}
	if up.s, err = signin.New(ctx, signin.Config{DB: up.db, Keyring: kr, PublicURL: "https://wisp.example.com", Prefix: "/api/v1/auth",
		Audit: up.al.Recorder(), Now: clock, Lookup: lookup, SSO: func(context.Context) (signin.SSO, error) { return sso, nil }}); err != nil {
		t.Fatal(err)
	}
	if p := up.s.SSOProblem(); p != "" {
		t.Fatal(p)
	}
	if up.tm, err = token.NewManager[webapi.TokenScope](signin.TokenFormat, sqlstore.Tokens[webapi.TokenScope](up.db.DB),
		token.WithHasher(kr.Hasher(secrets.PurposeToken)), token.WithClock(clock)); err != nil {
		t.Fatal(err)
	}
	up.st = secrets.New(up.db, kr, changefeed.NewRecorder(pubsub.New[changefeed.Change](), changefeed.WithClock(clock)))
	return up
}

func (up *upgraded) call(t *testing.T, method, uri, body, csrf string, cookies ...*http.Cookie) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, "https://wisp.example.com"+uri, strings.NewReader(body))
	r.Header.Set("Origin", "https://wisp.example.com")
	r.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	up.s.Handler().ServeHTTP(w, r)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w, m
}

func (up *upgraded) signedIn(t *testing.T, session string) bool {
	t.Helper()
	_, me := up.call(t, "GET", "/api/v1/auth/me", "", "", &http.Cookie{Name: "__Host-wisp_session", Value: session})
	return me["authenticated"] == true
}

// TestUpgradeUse uses what the 0.2.0 and 0.3.0 databases hold.
func TestUpgradeUse(t *testing.T) {
	for _, u := range upgrades[1:] {
		t.Run(u.version, func(t *testing.T) {
			ctx := t.Context()
			up := openUpgrade(t, u, signin.SSO{}, nil)
			// Last used at noon, and good for half an hour without use.
			now := up.now
			up.now = time.Date(2026, 12, 24, 12, 2, 0, 0, time.UTC)
			if !up.signedIn(t, u.session) {
				t.Error("the browser session is gone")
			}
			up.now = now
			if _, err := up.tm.Authenticate(ctx, u.token, netip.MustParseAddr("192.0.2.1")); err != nil {
				t.Errorf("the API token: %v", err)
			}
			key, err := otp.DecodeSecret(u.totp)
			if err != nil {
				t.Fatal(err)
			}
			up.now = up.now.Add(time.Minute) // past the code used to turn it on
			totp := otp.TOTP{}
			for field, code := range map[string]string{"code": totp.Code(key, totp.Step(up.now)), "recovery_code": u.recovery} {
				w, me := up.call(t, "POST", "/api/v1/auth/login", `{"username":"sam","password":"`+upgradePassword+`"}`, "")
				if w.Code != 200 || me["mfa_required"] != true {
					t.Fatalf("sign-in: %d %v", w.Code, me)
				}
				csrf, _ := me["csrf_token"].(string)
				if w, me := up.call(t, "POST", "/api/v1/auth/login/2fa", `{"`+field+`":"`+code+`"}`, csrf, w.Result().Cookies()...); w.Code != 200 {
					t.Errorf("second factor (%s): %d %v", field, w.Code, me)
				}
			}
			if v, ok, err := up.st.Value(ctx, "EXAMPLE_KEY"); err != nil || !ok || v != "example value" {
				t.Errorf("the stored secret: %q %v %v", v, ok, err)
			}

			// The audit log goes on in its new chain.
			res, err := up.al.Chain.Verify(ctx)
			if err != nil || !res.OK || res.HeadSeq <= u.auditHead+1 {
				t.Errorf("the audit log: %+v %v", res, err)
			}
			recs, err := up.al.Chain.Query(ctx, auditchain.Filter{Action: "api.example", Limit: 1})
			if err != nil || len(recs) != 1 || recs[0].Err != nil || recs[0].Event.Details["note"] != "sealed example" ||
				recs[0].Event.Details["count"] != json.Number("9007199254740993") {
				t.Errorf("the sealed audit event: %+v %v", recs, err)
			}

			// The feed goes on after 3, also from an empty table, and a client
			// that saw change 3 gets the next one, without a gap.
			if got, err := changefeed.Since(ctx, up.db.Read(), 0, 10); err != nil || len(got) != u.feed {
				t.Errorf("the feed: %v %v", got, err)
			}
			v := "next value"
			if _, err := up.st.Put(ctx, "sam", secrets.Put{Name: "EXAMPLE_KEY", Value: &v, Upsert: true}); err != nil {
				t.Fatal(err)
			}
			if n, err := changefeed.Latest(ctx, up.db.Read()); err != nil || n != 4 {
				t.Errorf("the feed's next number: %d %v, want 4", n, err)
			}
			srv := httptest.NewServer(changefeed.Handler(up.db.Read(), pubsub.New[changefeed.Change]()))
			defer srv.Close()
			rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			r, _ := http.NewRequestWithContext(rctx, "GET", srv.URL, nil)
			r.Header.Set("Last-Event-ID", "3")
			resp, err := srv.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var event string
			for sc := bufio.NewScanner(resp.Body); sc.Scan(); {
				if data, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
					var c changefeed.Change
					if err := json.Unmarshal([]byte(data), &c); err != nil || c.Seq != 4 || event != "change" {
						t.Errorf("resumed with %q %s", event, data)
					}
					break
				} else if e, ok := strings.CutPrefix(sc.Text(), "event:"); ok {
					event = strings.TrimSpace(e)
				}
			}
			if event == "" {
				t.Error("nothing after Last-Event-ID 3")
			}
		})
	}
}

// TestUpgradeTimes: what ends at a time in the 0.3.0 database still ends then,
// to the millisecond.
func TestUpgradeTimes(t *testing.T) {
	const (
		tokenHour    = "wisp_at_eoWD4WDKkz-fi5aaotvuLCol0T2ev8xnUx4yI5sHrl8"
		tokenRevoked = "wisp_at_Hrl_cxBAMfHjIdLdcY3Xz6rSweuIcN0Q6BPfXi_qQdI"
		ssoSession   = "W2ksCJJMECLS5E7SkcGuWIC-ZGaeY5_YwFfeNfHofSs"
	)
	ctx := t.Context()
	u := upgrades[2]
	up := openUpgrade(t, u, signin.SSO{}, nil)
	ip := netip.MustParseAddr("192.0.2.1")

	at := time.Date(2026, 12, 24, 13, 0, 0, 124_000_000, time.UTC) // issued at 12:00:00.124956 for an hour
	for _, tt := range []struct {
		at   time.Time
		want bool
	}{{at.Add(-time.Millisecond), true}, {at, false}} {
		up.now = tt.at
		if _, err := up.tm.Authenticate(ctx, tokenHour, ip); (err == nil) != tt.want {
			t.Errorf("the hour's token at %v: %v", tt.at, err)
		}
	}
	up.now = at.Add(-time.Hour)
	if _, err := up.tm.Authenticate(ctx, tokenRevoked, ip); err == nil {
		t.Error("a revoked token works again")
	}

	// Eight failures, the last at 17:59:08.654321, block an address for 16 s.
	last := time.Date(2026, 12, 24, 17, 59, 8, 654_000_000, time.UTC)
	bo := ratelimit.NewBackoff(sqlstore.Backoff(up.db.DB), ratelimit.WithClock(func() time.Time { return up.now }))
	up.now = last.Add(time.Millisecond)
	if blocked, wait, err := bo.Blocked(ctx, "ip:198.51.100.7"); err != nil || !blocked || wait != 16*time.Second-time.Millisecond {
		t.Errorf("throttled: %v %v %v", blocked, wait, err)
	}
	up.now = last.Add(16 * time.Second)
	if blocked, _, err := bo.Blocked(ctx, "ip:198.51.100.7"); err != nil || blocked {
		t.Errorf("still throttled after 16 s: %v %v", blocked, err)
	}

	// A session lasts twelve hours at most.
	ends := time.Date(2026, 12, 25, 5, 59, 0, 654_000_000, time.UTC)
	var expires int64
	if err := up.db.Read().QueryRowContext(ctx, `SELECT expires_at FROM auth_sessions WHERE method = 'oidc'`).Scan(&expires); err != nil || expires != ends.UnixMilli() {
		t.Errorf("the SSO session ends at %v, want %v (%v)", time.UnixMilli(expires).UTC(), ends, err)
	}
	up.now = last
	if !up.signedIn(t, ssoSession) {
		t.Error("the SSO session is gone")
	}
	up.now = ends
	if up.signedIn(t, ssoSession) {
		t.Error("the SSO session outlived its end")
	}
}

// TestUpgradePendingSSO: a sign-in that was at the provider during the
// upgrade comes back and passes.
func TestUpgradePendingSSO(t *testing.T) {
	const (
		query   = "client_id=test-client&code_challenge=ZNw-PNE9yxf5yi5zP1rPAfBb5iLRbn_1KCvnO5FTsuA&code_challenge_method=S256&nonce=lD4vDPa0A8XxUnbE4aEjtzC1FTeFuc1sRMHv_wK4HLw&redirect_uri=https%3A%2F%2Fwisp.example.com%2Fapi%2Fv1%2Fauth%2Fsso%2Fcorp%2Fcallback&response_mode=query&response_type=code&scope=openid+email+profile&state=oKRxkpMNKNnZ3m8wauAqRv06fx775fzoIqgnqBCnmos"
		binding = "6lscXp3A9syXFAYIhWiNHkcBiMWQ50_oAE37_Frh05o"
	)
	u := upgrades[2]
	var up *upgraded
	idp := oidctest.New(t, oidctest.WithClock(func() time.Time { return up.now }))
	up = openUpgrade(t, u, signin.SSO{
		Providers: []signin.SSOProvider{{ID: "corp", Issuer: idp.Issuer(), ClientID: idp.ClientID(), ClientSecret: "${CORP_SECRET}"}},
		Settings:  signin.Settings{JIT: &signin.JIT{EmailDomains: []string{"example.com"}}},
	}, func(string) string { return idp.ClientSecret() })
	w, _ := up.call(t, "GET", "/api/v1/auth/sso/corp/start", "", "")
	at, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusSeeOther && w.Code != http.StatusFound {
		t.Fatalf("start: %d %v", w.Code, err)
	}
	at.RawQuery = query
	cb := idp.Authorize(t.Context(), at.String())
	w, _ = up.call(t, "GET", cb.RequestURI(), "", "", &http.Cookie{Name: "webapi_sso_binding", Value: binding})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || strings.Contains(loc, "sso_error") {
		t.Fatalf("callback: %d %q %s", w.Code, loc, w.Body)
	}
	i := slices.IndexFunc(w.Result().Cookies(), func(c *http.Cookie) bool { return strings.HasSuffix(c.Name, "wisp_session") && c.Value != "" })
	if i < 0 || !up.signedIn(t, w.Result().Cookies()[i].Value) {
		t.Error("not signed in")
	}
}

// TestUpgradeMemory reads and reviews the 0.3.0 database's memory over the
// API: a conflict note, the history, a dream that can be merged and one
// whose note has changed since.
func TestUpgradeMemory(t *testing.T) {
	const dreamOK, dreamStale = "20261224t140306-41790108", "20261224t150407-904e2ce1"
	ctx := t.Context()
	up := openUpgrade(t, upgrades[2], signin.SSO{}, nil)
	sd := setup.Default()
	sd.Operators = []persona.Operator{{ID: "me", Name: "Sam"}, {ID: "you", Name: "Kim"}}
	if _, err := setup.Seed(ctx, setup.NewStores(up.db), sd, "test"); err != nil {
		t.Fatal(err)
	}
	svc, err := memory.New(memory.Config{DB: up.db, Now: func() time.Time { return up.now }, Backend: func(memory.Settings) dreamer.Backend { return dreamertest.NewWorkspace() }})
	if err != nil {
		t.Fatal(err)
	}
	h, _ := api.Handler(&api.Deps{DB: up.db, Bus: pubsub.New[changefeed.Change](), Log: slog.New(slog.DiscardHandler), SignIn: up.s, Kinds: setup.Kinds, Memory: svc})
	do := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, api.Prefix+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+upgrades[2].token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m
	}

	st, v := do("GET", "/memory/me", "")
	if st != 200 {
		t.Fatalf("memory: %d %v", st, v)
	}
	var conflict string
	for _, n := range v["notes"].([]any) {
		if p := n.(map[string]any)["path"].(string); strings.HasPrefix(p, "people/ona~") {
			conflict = p
		}
	}
	if len(v["notes"].([]any)) != 3 || conflict == "" || v["open"] != dreamOK {
		t.Errorf("notes %v, open %v", v["notes"], v["open"])
	}
	if !strings.Contains(fmt.Sprint(v["problems"]), "duplicate-name") {
		t.Errorf("problems: %v", v["problems"])
	}
	if st, n := do("GET", "/memory/me/note?path="+url.QueryEscape(conflict), ""); st != 200 || !strings.Contains(fmt.Sprint(n["text"]), "Klaipeda") {
		t.Errorf("the conflict note: %d %v", st, n)
	}
	if st, l := do("GET", "/memory/me/log", ""); st != 200 || len(l["items"].([]any)) != 4 {
		t.Errorf("the history: %d %v", st, l)
	}
	if st, d := do("POST", "/memory/me/dreams/"+dreamOK+"/accept", "{}"); st != 200 || d["status"] != "merged" {
		t.Errorf("accept: %d %v", st, d)
	}
	if st, p := do("POST", "/memory/you/dreams/"+dreamStale+"/accept", "{}"); st != 409 || p["detail"] != "the notes changed since this dream; reject it and dream again" {
		t.Errorf("accept a stale dream: %d %v", st, p)
	}
	if st, d := do("POST", "/memory/you/dreams/"+dreamStale+"/reject", "{}"); st != 200 || d["status"] != "rejected" {
		t.Errorf("reject it: %d %v", st, d)
	}
	if st, v := do("GET", "/memory/you", ""); st != 200 || v["open"] != nil {
		t.Errorf("still open: %d %v", st, v)
	}
	// Deleting the conflict note settles it.
	if st, r := do("POST", "/memory/me/note", `{"delete":true,"path":"`+conflict+`"}`); st != 200 {
		t.Errorf("delete the conflict note: %d %v", st, r)
	}
}

// TestUpgradeFails: a conversion that fails anywhere stops the start, says
// where, and leaves the database as it was; the next start completes it.
func TestUpgradeFails(t *testing.T) {
	const blob = "x'00'"
	failLate := func() []sqlmigrate.Migration {
		ms := migrations.Go()
		last := slices.IndexFunc(ms, func(m sqlmigrate.Migration) bool { return m.Name == "go_x_data" })
		run := ms[last].Func
		ms[last].Func = func(ctx context.Context, tx *sql.Tx) error {
			if err := run(ctx, tx); err != nil {
				return err
			}
			return errors.New("disk full")
		}
		return ms
	}
	for _, tt := range []struct {
		name string
		// breaks and mends the old database around the failing start.
		breaks, mends string
		extra         func() []sqlmigrate.Migration
		// versions says that schema_migrations was already converted, in a
		// transaction of its own.
		versions bool
		want     string
	}{
		{name: "versions, at the start", breaks: "CREATE TABLE schema_migrations_old (x, y)", mends: "DROP TABLE schema_migrations_old",
			want: "convert schema_migrations"},
		{name: "versions, while copying", breaks: "UPDATE schema_migrations SET name = " + blob + " WHERE name = 'keyring'",
			mends: "UPDATE schema_migrations SET name = 'keyring' WHERE name = " + blob, want: "convert schema_migrations"},
		{name: "sign-in, at the start", breaks: "CREATE TABLE auth_sessions (x, y)", mends: "DROP TABLE auth_sessions", versions: true, want: "sign-in"},
		{name: "sign-in, while copying", breaks: "UPDATE sessions SET limited = 2 WHERE method = 'oidc'",
			mends: "UPDATE sessions SET limited = 0 WHERE method = 'oidc'", versions: true, want: "sign-in"},
		{name: "change feed", breaks: "CREATE TABLE changes_old (x, y)", mends: "DROP TABLE changes_old", versions: true, want: "change feed"},
		{name: "keyring", breaks: "CREATE TABLE keyring_canary_old (x, y)", mends: "DROP TABLE keyring_canary_old", versions: true, want: "keyring"},
		{name: "memory, while copying", breaks: "UPDATE memory_heads SET rev = CAST(rev AS BLOB)", mends: "UPDATE memory_heads SET rev = CAST(rev AS TEXT)",
			versions: true, want: "memory"},
		{name: "after everything", extra: failLate, versions: true, want: "disk full"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := upgrades[2].load(t)
			if tt.breaks != "" {
				rawExec(t, path, tt.breaks)
			}
			schema, rows := contents(t, path)
			extra := migrations.Go()
			if tt.extra != nil {
				extra = tt.extra()
			}
			db, err := store.Open(t.Context(), store.Options{Path: path, Migrations: migrations.Main(), Extra: extra})
			if err == nil {
				_ = db.Close()
				t.Fatal("the start went on")
			}
			if !strings.Contains(err.Error(), tt.want) || tt.versions && !strings.Contains(err.Error(), "go_x_data") {
				t.Errorf("error %q does not name %q", err, tt.want)
			}
			gotSchema, gotRows := contents(t, path)
			if tt.versions {
				for i, r := range rows["schema_migrations"] {
					rows["schema_migrations"][i] = converted("schema_migrations", r)
				}
				other := func(l string) bool { return strings.Contains(l, " on schema_migrations: ") }
				schema, gotSchema = slices.DeleteFunc(schema, other), slices.DeleteFunc(gotSchema, other)
			}
			diffLines(t, "schema after the failure", gotSchema, schema)
			if fmt.Sprint(gotRows) != fmt.Sprint(rows) {
				t.Error("the failed start changed rows")
			}

			if tt.mends != "" {
				rawExec(t, path, tt.mends)
			}
			verifyModules(t, mustOpen(t, path))
			_, after := contents(t, path)
			if len(after["auth_sessions"]) != len(rows["sessions"]) || len(after["memory_blobs"]) != len(rows["memory_blobs"]) || len(after["changes"]) != len(rows["changes"]) {
				t.Error("the second start lost rows")
			}
		})
	}
}

// TestUpgradeAtOnce: commands started at the same moment on an old database
// all open it.
func TestUpgradeAtOnce(t *testing.T) {
	path := upgrades[2].load(t)
	errs := make(chan error)
	for range 5 {
		go func() {
			db, err := openDB(t.Context(), path)
			if err == nil {
				err = db.Close()
			}
			errs <- err
		}()
	}
	for range 5 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	verifyModules(t, mustOpen(t, path))
}

// TestUpgradeFindsEditedMigration: the conversion keeps the checksums, so a
// migration that was changed after it ran is still refused.
func TestUpgradeFindsEditedMigration(t *testing.T) {
	path := upgrades[2].load(t)
	rawExec(t, path, "UPDATE schema_migrations SET checksum = 'other' WHERE name = 'memory'")
	if db, err := openDB(t.Context(), path); !errors.Is(err, sqlmigrate.ErrChecksum) {
		if err == nil {
			_ = db.Close()
		}
		t.Errorf("err = %v, want ErrChecksum", err)
	}
}

// TestUpgradeAuditTablesFail: when the migration for the audit log's new
// tables fails, the old log stays as it is and the next start goes on.
func TestUpgradeAuditTablesFail(t *testing.T) {
	u := upgrades[2]
	path := u.load(t)
	_, before := contents(t, path)
	rawExec(t, path, "CREATE TABLE audit_prune (x, y)")
	if db, err := openDB(t.Context(), path); err == nil || !strings.Contains(err.Error(), "audit") {
		if err == nil {
			_ = db.Close()
		}
		t.Fatalf("err = %v", err)
	}
	if _, after := contents(t, path); after["audit_events"] != nil || fmt.Sprint(after["auditchain_events"]) != fmt.Sprint(before["auditchain_events"]) {
		t.Error("the failed start changed the audit log")
	}
	rawExec(t, path, "DROP TABLE audit_prune")
	convertAudit(t, mustOpen(t, path), u.auditHead, u.auditHash)
}

// serveTestDB makes this test binary run wisp serve on a database.
const serveTestDB = "WISP_TEST_SERVE_DB"

func TestServeProcess(t *testing.T) {
	db := os.Getenv(serveTestDB)
	if db == "" {
		t.Skip("run by TestUpgradeKilled")
	}
	os.Args = []string{"wisp", "serve", "--db", db, "--addr", "127.0.0.1:0"}
	main()
}

// TestUpgradeKilled stops a wisp serve that is converting the audit log. The
// old log is as it was, and the next start converts every event once.
func TestUpgradeKilled(t *testing.T) {
	t.Parallel()
	// The conversion logs its progress every 10,000 events, which is where it is
	// stopped: the rest is what is left to do when the signal arrives.
	const events = 12_000
	kek := filepath.Join(t.TempDir(), "kek")
	if err := os.WriteFile(kek, []byte(base64.StdEncoding.EncodeToString([]byte(upgradeKEK))), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			path := upgrades[2].load(t)
			db := mustOpen(t, path)
			sd := setup.Default()
			sd.Operators = []persona.Operator{{ID: "me", Name: "Sam"}}
			if _, err := setup.Seed(ctx, setup.NewStores(db), sd, "test"); err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
			// Many more events; that their hashes are wrong doesn't matter.
			rawExec(t, path, fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 7 UNION ALL SELECT i + 1 FROM n WHERE i < %d)
				INSERT INTO auditchain_events SELECT i, printf('EV%%08d', i), at + i, action, outcome, reason, actor_kind, actor_id, actor_name, actor_via,
					actor_run, actor_channel, target_kind, target_id, target_name, request_id, correlation_id, ip, user_agent, via, '{"n":1}', X'', hash, hash
				FROM n, auditchain_events WHERE seq = 4`, events))
			_, before := contents(t, path)

			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestServeProcess$") //nolint:gosec // this test itself
			cmd.Env = []string{serveTestDB + "=" + path, secrets.EnvKEKFile + "=" + kek, "PATH=" + t.TempDir(), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir()}
			stderr, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			for sc := bufio.NewScanner(stderr); sc.Scan(); {
				out.WriteString(sc.Text() + "\n")
				if strings.Contains(sc.Text(), "done=10000") {
					_ = cmd.Process.Signal(sig)
				}
			}
			err = cmd.Wait()
			if !strings.Contains(out.String(), "done=10000") || strings.Contains(out.String(), "audit log: converted") || err == nil {
				t.Fatalf("not stopped halfway (%v): %s", err, out.String())
			}
			if sig == syscall.SIGTERM && (cmd.ProcessState.ExitCode() != 1 || !strings.Contains(out.String(), "it is unchanged, the next start tries again")) {
				t.Errorf("exit %d: %s", cmd.ProcessState.ExitCode(), out.String())
			}

			_, stopped := contents(t, path)
			// reflect.DeepEqual, as printing tables this long is slow under race.
			if !reflect.DeepEqual(stopped["auditchain_events"], before["auditchain_events"]) || len(stopped["audit_events"]) != 0 || stopped["auditchain_events_v1"] != nil {
				t.Error("the stopped conversion changed the log")
			}

			db = mustOpen(t, path)
			kr, err := secrets.OpenKeyring(ctx, db, []byte(upgradeKEK))
			if err != nil {
				t.Fatal(err)
			}
			var done []map[string]any
			for range 2 { // the second start changes nothing
				al, err := auditlog.Open(ctx, db, kr.Sealer(secrets.PurposeAudit), nil)
				if err != nil {
					t.Fatal(err)
				}
				if res, err := al.Chain.Verify(ctx); err != nil || !res.OK || res.Events != events+1 {
					t.Errorf("the new chain: %+v %v", res, err)
				}
				_, after := contents(t, path)
				if !reflect.DeepEqual(after["auditchain_events_v1"], before["auditchain_events"]) {
					t.Error("the archive is not the old log")
				}
				if done != nil && !reflect.DeepEqual(done, after["audit_events"]) {
					t.Error("the second start changed the log")
				}
				done = after["audit_events"]
			}
			for i, row := range before["auditchain_events"] {
				if done[i]["seq"] != row["seq"] || done[i]["id"] != row["id"] {
					t.Fatalf("event %d is %v", i+1, done[i])
				}
			}
		})
	}
}
