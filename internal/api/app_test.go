package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"

	"github.com/aurimasniekis/go-wisp/internal/api"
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
	req, err := http.NewRequestWithContext(c.t.Context(), http.MethodGet, c.srv.URL+api.Prefix+path, nil)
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
	if f, ok := info["features"].([]any); !ok || len(f) != 0 {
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

	// The id is made once and kept.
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
