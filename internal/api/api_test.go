package api_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/pubsub"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/feedback"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

type client struct {
	t     *testing.T
	srv   *httptest.Server
	db    *store.DB
	token string // an API token of the account "tester"
	sign  *signin.Service
}

func newServer(t *testing.T) *client { t.Helper(); return newServerWith(t, nil) }

// newServerWith is newServer with mod changing the API's dependencies.
func newServerWith(t *testing.T, mod func(*api.Deps)) *client {
	t.Helper()
	return newServerSignIn(t, nil, mod)
}

// newServerSignIn is newServerWith with cfg changing the sign-in service's
// configuration.
func newServerSignIn(t *testing.T, cfg func(*signin.Config), mod func(*api.Deps)) *client {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	storetest.Seed(t, filepath.Join(dir, "wisp.db"))
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	appLog, err := applog.Open(ctx, db, applog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = appLog.Close() })
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	if err := api.EnsureAppServerID(ctx, db); err != nil {
		t.Fatal(err)
	}
	kek := make([]byte, keyring.KEKSize)
	_, _ = rand.Read(kek)
	kr, err := secrets.OpenKeyring(ctx, db, kek)
	if err != nil {
		t.Fatal(err)
	}
	bus := pubsub.New[changefeed.Change]()
	feed := changefeed.NewRecorder(bus)
	signCfg := signin.Config{DB: db, Keyring: kr, PublicURL: "http://127.0.0.1", Prefix: api.Prefix + "/auth"}
	if cfg != nil {
		cfg(&signCfg)
	}
	sign, err := signin.New(ctx, signCfg)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := sign.Accounts.Create(ctx, "tester", "Tester", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := sign.IssueToken(ctx, acc.ID, "tests", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	deps := &api.Deps{DB: db, Config: config.New(db, feed, setup.Checker()), Prompts: prompts.New(db, feed),
		Secrets: secrets.New(db, kr, feed), Feedback: feedback.NewStore(db, feed), Bus: bus, Version: "test", SignIn: sign, Kinds: setup.Kinds, AppLog: appLog,
		IOSApp: iosapp.New(iosapp.Config{DB: db, App: appLog, Flush: func() {}})}
	if mod != nil {
		mod(deps)
	}
	h, _ := api.Handler(deps)
	mux := http.NewServeMux()
	mux.Handle(api.Prefix+"/auth/", sign.Handler())
	mux.Handle(api.Prefix+"/", h)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &client{t: t, srv: srv, db: db, token: tok, sign: sign}
}

// do sends a request with the token and returns the status, the ETag and
// the decoded body.
func (c *client) do(method, path string, body any, header ...string) (int, string, map[string]any) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(c.t.Context(), method, c.srv.URL+api.Prefix+path, r)
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, res.Header.Get("ETag"), out
}

func TestAuth(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	res, err := http.Get(c.srv.URL + api.Prefix + "/system")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") {
		t.Errorf("no token: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	st, _, sys := c.do("GET", "/system", nil)
	if st != 200 || sys["actor"] != "tester (token)" || sys["secrets"] != true {
		t.Errorf("system: %d %v", st, sys)
	}
}

func TestResources(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	st, tag, op := c.do("GET", "/config/operator/me", nil)
	if st != 200 || tag != `"1"` {
		t.Fatalf("get: %d %s %v", st, tag, op)
	}
	if st, _, _ := c.do("GET", "/config/nonsense", nil); st != 404 {
		t.Errorf("unknown kind: %d", st)
	}
	doc := op["doc"].(map[string]any)
	doc["call_as"] = "Sammy"
	// Without If-Match it is a create, and the operator exists.
	if st, _, _ := c.do("PUT", "/config/operator/me", map[string]any{"doc": doc}); st != http.StatusConflict {
		t.Errorf("create over existing: %d", st)
	}
	if st, _, _ := c.do("PUT", "/config/operator/me", map[string]any{"doc": doc}, "If-Match", `"9"`); st != http.StatusPreconditionFailed {
		t.Errorf("stale: %d", st)
	}
	st, tag, got := c.do("PUT", "/config/operator/me", map[string]any{"doc": doc}, "If-Match", `"1"`)
	if st != 200 || tag != `"2"` || got["doc"].(map[string]any)["call_as"] != "Sammy" || got["updated_by"] != "tester (token)" {
		t.Errorf("update: %d %s %v", st, tag, got)
	}
	// A change that breaks the setup is refused, with the reason.
	bad := map[string]any{"id": "me", "name": "Sam", "persona": "nobody"}
	st, _, prob := c.do("PUT", "/config/operator/me", map[string]any{"doc": bad}, "If-Match", `"2"`)
	if st != http.StatusUnprocessableEntity || !strings.Contains(prob["detail"].(string), "nobody") {
		t.Errorf("invalid: %d %v", st, prob)
	}
	if st, _, _ := c.do("DELETE", "/config/operator/me", nil); st != http.StatusPreconditionRequired {
		t.Errorf("delete without If-Match: %d", st)
	}
	if st, _, _ := c.do("DELETE", "/config/operator/me", nil, "If-Match", `"2"`); st != http.StatusUnprocessableEntity {
		t.Errorf("deleting the only operator: %d", st)
	}
	st, _, l := c.do("GET", "/config/source", nil)
	if st != 200 || len(l["items"].([]any)) == 0 {
		t.Errorf("list sources: %d", st)
	}
}

func TestPrompts(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	st, tag, p := c.do("GET", "/prompts/brain", nil)
	if st != 200 || p["latest"].(map[string]any)["number"] != 1.0 {
		t.Fatalf("get: %d %v", st, p)
	}
	_ = tag
	st, dtag, _ := c.do("PUT", "/prompts/brain/draft", map[string]any{"body": "Do the work.\n", "notes": "shorter"})
	if st != 200 || dtag != `"1"` {
		t.Fatalf("draft: %d %s", st, dtag)
	}
	if st, _, _ := c.do("POST", "/prompts/brain/publish", nil); st != http.StatusPreconditionRequired {
		t.Errorf("publish without If-Match: %d", st)
	}
	st, _, v := c.do("POST", "/prompts/brain/publish", nil, "If-Match", dtag)
	if st != 200 || v["number"] != 2.0 {
		t.Fatalf("publish: %d %v", st, v)
	}
	_, _, p = c.do("GET", "/prompts/brain", nil)
	vs := p["versions"].([]any)
	from, to := vs[1].(map[string]any)["id"].(string), vs[0].(map[string]any)["id"].(string)
	st, _, diff := c.do("GET", "/prompts/brain/diff?from="+from+"&to="+to, nil)
	if st != 200 || len(diff["lines"].([]any)) == 0 {
		t.Errorf("diff: %d %v", st, diff)
	}
	// The setup now runs with it.
	d, err := setup.Load(t.Context(), c.db)
	if err != nil || d.BrainPrompt != "Do the work.\n" || d.Prompts["brain"] != "brain@2" {
		t.Errorf("setup after publish: %v %v", d.Prompts, err)
	}
}

func TestSecrets(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	st, tag, s := c.do("PUT", "/secrets/ORBIT_TOKEN", map[string]any{"description": "reminders", "value": "very-secret-value"})
	if st != 200 || tag != `"1"` {
		t.Fatalf("create: %d %v", st, s)
	}
	_, _, l := c.do("GET", "/secrets", nil)
	raw, _ := json.Marshal(l)
	if strings.Contains(string(raw), "very-secret-value") || !strings.Contains(string(raw), "ORBIT_TOKEN") {
		t.Errorf("list: %s", raw)
	}
	if st, _, _ := c.do("PUT", "/secrets/ORBIT_TOKEN", map[string]any{"value": "x"}); st != http.StatusConflict {
		t.Errorf("create twice: %d", st)
	}
	if st, _, _ := c.do("DELETE", "/secrets/ORBIT_TOKEN", nil, "If-Match", tag); st != http.StatusNoContent {
		t.Errorf("delete: %d", st)
	}
}

func TestConversationsAndFeedback(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	items := trace.NewDBSink(c.db, nil)
	tr, err := conversation.New(t.Context(), conversation.Config{DB: c.db, Next: items})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// The Front session starts before any message: it belongs to no conversation, and the page gets it with the
	// turns that ran in it.
	tr.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Span: "s1", Type: "front.session", Actor: trace.Actor{Kind: trace.ActorFront},
		Data: map[string]any{"prompt": "You are the Front."}})
	msg := trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Span: "t1", Type: "operator.message", Source: "telegram_chat",
		Actor: trace.Actor{Kind: trace.ActorOperator}, Data: map[string]any{"text": "hello"}}
	tr.Emit(msg)
	tr.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Span: "t1", Parent: "s1", Type: "front.turn", Actor: trace.Actor{Kind: trace.ActorFront}})
	tr.Close()
	items.Close()

	st, _, l := c.do("GET", "/conversations?state=open", nil)
	if st != 200 || len(l["items"].([]any)) != 1 {
		t.Fatalf("list: %d %v", st, l)
	}
	conv := l["items"].([]any)[0].(map[string]any)
	id := conv["id"].(string)
	st, _, full := c.do("GET", "/conversations/"+id, nil)
	if st != 200 || len(full["items"].([]any)) != 2 || full["summary"].(map[string]any)["first"] != "hello" {
		t.Fatalf("get: %d %v", st, full)
	}
	if s := full["sessions"].([]any); len(s) != 1 || s[0].(map[string]any)["data"].(map[string]any)["prompt"] != "You are the Front." {
		t.Errorf("sessions: %v", full["sessions"])
	}
	itemID := full["items"].([]any)[1].(map[string]any)["id"].(string)
	first := full["items"].([]any)[0].(map[string]any)["id"].(string)
	if st, _, after := c.do("GET", "/conversations/"+id+"?after="+first, nil); st != 200 || len(after["items"].([]any)) != 1 ||
		after["items"].([]any)[0].(map[string]any)["id"] != itemID {
		t.Errorf("after the first item: %d %v", st, after["items"])
	}
	if st, _, _ := c.do("POST", "/feedback", map[string]any{"conversation": id}); st != http.StatusUnprocessableEntity {
		t.Errorf("empty feedback: %d", st)
	}
	st, tag, fb := c.do("POST", "/feedback", map[string]any{"conversation": id, "item": itemID, "rating": "bad",
		"labels": []string{"Too long", "too long"}, "body": "The answer rambles."})
	if st != 200 || fb["state"] != "open" || len(fb["labels"].([]any)) != 1 {
		t.Fatalf("add: %d %v", st, fb)
	}
	fid := fb["id"].(string)
	if st, _, _ := c.do("POST", "/feedback", map[string]any{"conversation": id, "parent": fid, "body": "Agreed."}); st != 200 {
		t.Errorf("reply: %d", st)
	}
	_, _, l = c.do("GET", "/feedback?state=unresolved", nil)
	th := l["items"].([]any)
	if len(th) != 1 || len(th[0].(map[string]any)["replies"].([]any)) != 1 {
		t.Errorf("threads: %v", l)
	}
	st, _, fb = c.do("PATCH", "/feedback/"+fid, map[string]any{"state": "resolved", "resolution": "front@2 asks for one sentence"}, "If-Match", tag)
	if st != 200 || fb["state"] != "resolved" {
		t.Errorf("resolve: %d %v", st, fb)
	}
	if _, _, l = c.do("GET", "/feedback?state=unresolved", nil); len(l["items"].([]any)) != 0 {
		t.Errorf("unresolved after resolving: %v", l)
	}
	if _, _, l = c.do("GET", "/conversations?feedback=true", nil); len(l["items"].([]any)) != 0 {
		t.Errorf("conversations with open feedback: %v", l)
	}
}
