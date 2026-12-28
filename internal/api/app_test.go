package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// appTimePattern is the layout of the app's times: UTC with milliseconds.
var appTimePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

// withToken is the client signed in with another token.
func withToken(c *client, tok string) *client {
	o := *c
	o.token = tok
	return &o
}

// rawGet sends a GET with the client's token. It returns the status, the
// content type and the body, which do() would not decode when it isn't JSON.
func rawGet(c *client, path string) (int, string, []byte) {
	c.t.Helper()
	return rawGetURL(c, c.srv.URL+api.Prefix+path)
}

// rawGetURL is rawGet for a whole URL.
func rawGetURL(c *client, u string) (int, string, []byte) {
	c.t.Helper()
	req, err := http.NewRequestWithContext(c.t.Context(), http.MethodGet, u, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), b
}

// assertOperatorNotFound checks the 404 that an operator the caller may not
// use gets: a problem with the same text as one that doesn't exist.
func assertOperatorNotFound(t *testing.T, operator string, st int, ct string, body []byte) {
	t.Helper()
	var p map[string]any
	_ = json.Unmarshal(body, &p)
	want := fmt.Sprintf("operator %q not found", operator)
	if st != http.StatusNotFound || !strings.HasPrefix(ct, "application/problem+json") || p["code"] != "not_found" || p["detail"] != want {
		t.Errorf("%s: %d %s %s, want 404 problem %q", operator, st, ct, body, want)
	}
}

func TestAppWhoAmI(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	olive, err := c.sign.Accounts.Create(ctx, "olive", "Olive", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, olive.ID, "operator", []string{"me"}); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := c.sign.IssueToken(ctx, olive.ID, "phone", nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	o := withToken(c, tok)

	st, _, info := o.do("GET", "/app", nil)
	if st != http.StatusOK {
		t.Fatalf("GET /app: %d %v", st, info)
	}
	if info["contract"] != float64(1) {
		t.Errorf("contract: %v", info["contract"])
	}
	if f, ok := info["features"].([]any); !ok || !slices.Equal(f, []any{"messages", "progress", "other_channels", "inner", "topics"}) {
		t.Errorf("features: %v", info["features"])
	}
	acct := info["account"].(map[string]any)
	if acct["name"] != "olive" || acct["display_name"] != "Olive" || acct["role"] != "operator" {
		t.Errorf("account: %v", acct)
	}
	cred := info["credential"].(map[string]any)
	if cred["kind"] != "token" {
		t.Errorf("credential kind: %v", cred)
	}
	if exp, _ := cred["expires_at"].(string); !appTimePattern.MatchString(exp) {
		t.Errorf("credential expires_at: %v", cred)
	}
	ops := info["operators"].([]any)
	if len(ops) != 1 {
		t.Fatalf("operators: %v, want only me", ops)
	}
	op := ops[0].(map[string]any)
	if op["id"] != "me" || op["name"] != "Sam Example" || op["assistant"].(map[string]any)["name"] == "" {
		t.Errorf("operator: %v", op)
	}
	if p, ok := op["problems"].([]any); !ok || len(p) != 0 {
		t.Errorf("problems: %v", op["problems"])
	}
	srv := info["server"].(map[string]any)
	id, _ := srv["id"].(string)
	if !strings.HasPrefix(id, "s-") || len(id) < 10 {
		t.Errorf("server id: %q", id)
	}
	if ts, _ := srv["time"].(string); !appTimePattern.MatchString(ts) {
		t.Errorf("server time: %q", ts)
	}
	if srv["version"] != "test" {
		t.Errorf("server version: %v", srv["version"])
	}
	limits := info["limits"].(map[string]any)
	if limits["file_bytes"] != float64(20971520) || limits["text_chars"] != float64(8000) || limits["streams"] != float64(16) {
		t.Errorf("limits: %v", limits)
	}

	// The id is kept.
	_, _, again := o.do("GET", "/app", nil)
	if got := again["server"].(map[string]any)["id"]; got != id {
		t.Errorf("server id changed: %v, was %q", got, id)
	}

	// An account's admin sees every operator the setup has.
	_, _, admin := c.do("GET", "/app", nil)
	if admin["account"].(map[string]any)["role"] != "admin" || len(admin["operators"].([]any)) != 1 {
		t.Errorf("admin: %v", admin)
	}

	// The app's area alone is enough for it.
	area, err := c.sign.IssueToken(ctx, olive.ID, "area", []rbac.Permission{{Object: "app", Action: "read"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if st, _, body := withToken(c, area).do("GET", "/app", nil); st != http.StatusOK {
		t.Errorf("area token: %d %v", st, body)
	}
}

func TestAppNeedsTheArea(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	kim, err := c.sign.Accounts.Create(ctx, "kim", "Kim", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := c.sign.IssueToken(ctx, kim.ID, "system only", []rbac.Permission{{Object: "system", Action: "read"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if st, _, body := withToken(c, tok).do("GET", "/app", nil); st != http.StatusForbidden || body["code"] != "forbidden" {
		t.Errorf("without the area: %d %v, want 403 forbidden", st, body)
	}
	if st, _, body := withToken(c, "wisp_at_not-a-token").do("GET", "/app", nil); st != http.StatusUnauthorized || body["code"] != "unauthenticated" {
		t.Errorf("bad token: %d %v, want 401 unauthenticated", st, body)
	}
}

func TestAppOperatorScope(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	olive, err := c.sign.Accounts.Create(ctx, "olive", "Olive", "")
	if err != nil {
		t.Fatal(err)
	}
	// "gone" was an operator once: the account is still linked to it, but the
	// setup doesn't have it any more.
	if err := c.sign.Accounts.SetAccess(ctx, olive.ID, "operator", []string{"me", "gone"}); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := c.sign.IssueToken(ctx, olive.ID, "phone", nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	o := withToken(c, tok)

	// Another operator's app routes, and a removed one's, answer as for an
	// operator that doesn't exist.
	for _, op := range []string{"other", "gone"} {
		st, ct, body := rawGet(o, "/app/"+op+"/snapshot")
		assertOperatorNotFound(t, op, st, ct, body)
	}
	// An operator the account is linked to and the setup has gets past the
	// scope. No route answers under it yet, so the 404 is the router's.
	if st, ct, _ := rawGet(o, "/app/me/nothing-here"); strings.HasPrefix(ct, "application/problem+json") {
		t.Errorf("linked operator refused: %d %s", st, ct)
	}
	// The list leaves the removed operator out.
	_, _, info := o.do("GET", "/app", nil)
	ops := info["operators"].([]any)
	if len(ops) != 1 || ops[0].(map[string]any)["id"] != "me" {
		t.Errorf("operators: %v, want only me", ops)
	}
	// An administrator sees every operator, but not one the setup doesn't have.
	st, ct, body := rawGet(c, "/app/gone/snapshot")
	assertOperatorNotFound(t, "gone", st, ct, body)
}

// The scope reads a path as the router does, so nothing encoded gets past it
// under another operator's id.
func TestAppEncodedOperator(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	olive, err := c.sign.Accounts.Create(ctx, "olive", "Olive", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, olive.ID, "operator", []string{"me"}); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := c.sign.IssueToken(ctx, olive.ID, "phone", nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	o := withToken(c, tok)

	for _, tc := range []struct {
		name, path, operator string // operator is what the scope reads
	}{
		{"app, encoded slash", "/app/me%2Fabe/x", "me/abe"},
		{"app, encoded dots", "/app/%2E%2E/x", ".."},
		{"app, double encoding", "/app/me%252Fabe/x", "me%2Fabe"},
		{"app, encoded area", "/%61pp/other/x", "other"},
		{"playground, encoded slash", "/playground/me%2Fother/prompts", "me/other"},
		{"chat, encoded slash", "/chat/me%2Fother/messages", "me/other"},
		{"chat, encoded dot", "/chat/me%2E/messages", "me."},
		{"chat, double encoding", "/chat/me%252Fother/messages", "me%2Fother"},
		{"chat, encoded area", "/%63hat/other/messages", "other"},
		{"attachments, encoded slash", "/attachments/me%2F..%2Fother/f-abcd", "me/../other"},
		{"attachments, encoded dots", "/attachments/%2E%2E/f-abcd", ".."},
		{"attachments, double encoding", "/attachments/me%252Fother/f-abcd", "me%2Fother"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, ct, body := rawGet(o, tc.path)
			assertOperatorNotFound(t, tc.operator, st, ct, body)
		})
	}
	// The prefix may be encoded too: the router takes it, so the scope must.
	st, ct, body := rawGetURL(o, c.srv.URL+"/%61pi/v%31/chat/other/messages")
	assertOperatorNotFound(t, "other", st, ct, body)
	// Nobody's id has a slash, an administrator's operators included.
	for _, path := range []string{"/app/me%2Fabe/x", "/chat/me%2Fabe/messages", "/attachments/me%2Fabe/f-abcd"} {
		st, ct, body := rawGet(c, path)
		assertOperatorNotFound(t, "me/abe", st, ct, body)
	}
}

func TestAppSetupUnreadable(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	if _, err := c.db.Write().ExecContext(t.Context(), `DELETE FROM meta WHERE key = 'seeded'`); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/app", "/app/me/x"} {
		if st, _, body := c.do("GET", path, nil); st != http.StatusServiceUnavailable || body["code"] != "unavailable" {
			t.Errorf("%s: %d %v, want 503 unavailable", path, st, body)
		}
	}
}

func TestAppSession(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	h, err := c.sign.Hasher.Hash(ctx, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	sam, err := c.sign.Accounts.Create(ctx, "sam", "Sam", h)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, sam.ID, "operator", []string{"me"}); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, c: c, http: &http.Client{Jar: jar}}
	if st, me := b.do("POST", "/auth/login", map[string]any{"username": "sam", "password": "correct horse battery"}); st != http.StatusOK {
		t.Fatalf("sign-in: %d %v", st, me)
	}
	st, info := b.do("GET", "/app", nil)
	if st != http.StatusOK {
		t.Fatalf("GET /app: %d %v", st, info)
	}
	cred := info["credential"].(map[string]any)
	if _, has := cred["expires_at"]; has || cred["kind"] != "session" {
		t.Errorf("credential: %v, want a session without expires_at", cred)
	}
	// A browser session writes only with the CSRF token, on the app's routes too.
	csrf := b.csrf
	b.csrf = ""
	if st, body := b.do("POST", "/app/me/chats/1/read", map[string]any{"up_to": 1}); st != http.StatusForbidden || body["code"] != "csrf_failed" {
		t.Errorf("read without the CSRF token: %d %v", st, body)
	}
	b.csrf = csrf
	if st, body := b.do("POST", "/app/me/chats/1/read", map[string]any{"up_to": 1}); st != http.StatusOK || body["chat"] != float64(1) {
		t.Errorf("read: %d %v", st, body)
	}
}

// A start with the id in place only reads, so a database that another process
// holds locked doesn't stop it.
func TestAppServerIDWithoutWriting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := storetest.Path(t)
	open := func() *store.DB {
		db, err := store.Open(ctx, store.Options{Path: path, Migrations: migrations.Main(), Extra: migrations.Go()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	db, other := open(), open()
	if err := api.EnsureAppServerID(ctx, db); err != nil {
		t.Fatal(err)
	}
	tx, err := other.Write().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET updated_at = updated_at`); err != nil {
		t.Fatal(err)
	}
	if err := api.EnsureAppServerID(ctx, db); err != nil {
		t.Errorf("with the database locked: %v", err)
	}
}

func TestAppOperatorOrder(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	for _, o := range [][2]string{{"zed", "Aaron"}, {"abe", "Zoe"}} {
		doc := map[string]any{"id": o[0], "name": o[1]}
		if st, _, body := c.do("PUT", "/config/operator/"+o[0], map[string]any{"doc": doc}); st != http.StatusOK {
			t.Fatalf("add %s: %d %v", o[0], st, body)
		}
	}
	sd, err := setup.Load(t.Context(), c.db)
	if err != nil {
		t.Fatal(err)
	}
	var want, got []string
	for _, o := range sd.Operators {
		want = append(want, o.ID)
	}
	_, _, info := c.do("GET", "/app", nil)
	for _, o := range info["operators"].([]any) {
		got = append(got, o.(map[string]any)["id"].(string))
	}
	if len(got) != 3 || !slices.Equal(got, want) {
		t.Errorf("operators: %v, want the setup's order %v", got, want)
	}
}

func TestAppServerIDAtOnce(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	if _, err := c.db.Write().ExecContext(ctx, `DELETE FROM meta WHERE key = 'app.server_id'`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	ids := make([]any, 8)
	for i := range ids {
		wg.Go(func() {
			if err := api.EnsureAppServerID(ctx, c.db); err != nil {
				t.Error(err)
				return
			}
			var id string
			if err := c.db.Read().QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'app.server_id'`).Scan(&id); err != nil {
				t.Error(err)
			}
			ids[i] = id
		})
	}
	wg.Wait()
	_, _, info := c.do("GET", "/app", nil)
	for _, id := range ids {
		if id != info["server"].(map[string]any)["id"] {
			t.Errorf("server ids: %v, GET /app: %v", ids, info["server"])
		}
	}
}
