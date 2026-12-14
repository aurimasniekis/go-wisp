package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
)

func TestAudit(t *testing.T) {
	t.Parallel()
	var log *auditlog.Log
	c := newServerWith(t, func(d *api.Deps) {
		var err error
		if log, err = auditlog.Open(t.Context(), d.DB, nil); err != nil {
			t.Fatal(err)
		}
		d.Audit = log
	})
	ctx := t.Context()
	// A refused write and a good one; reads are not recorded.
	if st, _, _ := c.do("PUT", "/config/operator/me", map[string]any{"doc": map[string]any{"id": "me"}}, "If-Match", `"9"`); st != http.StatusPreconditionFailed {
		t.Fatalf("stale write: %d", st)
	}
	for i := range 3 {
		if st, _, _ := c.do("PUT", fmt.Sprintf("/secrets/AUDIT_%d", i), map[string]any{"value": "s3cret-value"}); st != http.StatusOK && st != http.StatusCreated {
			t.Fatalf("secret %d: %d", i, st)
		}
	}
	c.do("GET", "/system", nil)

	st, _, l := c.do("GET", "/audit", nil)
	if st != 200 {
		t.Fatalf("audit: %d %v", st, l)
	}
	items := l["items"].([]any)
	if len(items) != 4 {
		t.Fatalf("%d events, want 4: %v", len(items), items)
	}
	newest, oldest := items[0].(map[string]any), items[3].(map[string]any)
	if newest["action"] != "api.put-secret" || newest["outcome"] != "success" || newest["target"].(map[string]any)["id"] != "AUDIT_2" {
		t.Errorf("newest: %v", newest)
	}
	actor := newest["actor"].(map[string]any)
	if actor["kind"] != "token" || actor["name"] != "tester" || newest["via"] != "api" {
		t.Errorf("actor: %v", newest)
	}
	if oldest["action"] != "api.put-resource" || oldest["outcome"] != "failure" || oldest["reason"] != "Precondition Failed" {
		t.Errorf("the refused write: %v", oldest)
	}
	for _, it := range items {
		if fmt.Sprint(it) != "" && containsValue(it, "s3cret-value") {
			t.Fatalf("an event holds the secret's value: %v", it)
		}
	}

	// Pages, newest first, without gaps or repeats.
	seen := map[float64]bool{}
	before := ""
	for range 5 {
		q := "/audit?limit=1"
		if before != "" {
			q += "&before=" + before
		}
		_, _, p := c.do("GET", q, nil)
		for _, it := range p["items"].([]any) {
			seq := it.(map[string]any)["seq"].(float64)
			if seen[seq] {
				t.Fatalf("seq %v twice", seq)
			}
			seen[seq] = true
		}
		next, _ := p["next_before"].(string)
		if next == "" {
			break
		}
		before = next
	}
	if len(seen) != 4 {
		t.Errorf("paged through %d events, want 4", len(seen))
	}
	if _, _, l := c.do("GET", "/audit?outcome=failure", nil); len(l["items"].([]any)) != 1 {
		t.Errorf("failures: %v", l)
	}
	if st, _, v := c.do("GET", "/audit/verify", nil); st != 200 || v["ok"] != true || v["events"] != 4.0 {
		t.Errorf("verify: %d %v", st, v)
	}

	// Operator accounts can't read it.
	acc, _ := c.sign.Accounts.Create(ctx, "olive", "", "")
	_ = c.sign.Accounts.SetAccess(ctx, acc.ID, "operator", nil)
	_ = c.sign.Grants(ctx)
	tok, _ := c.sign.IssueToken(ctx, acc.ID, "olive", nil, 0)
	o := *c
	o.token = tok
	if st, _, _ := o.do("GET", "/audit", nil); st != http.StatusForbidden {
		t.Errorf("operator account reading the audit log: %d", st)
	}
}

func containsValue(v any, s string) bool {
	switch x := v.(type) {
	case string:
		return x == s
	case map[string]any:
		for _, e := range x {
			if containsValue(e, s) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if containsValue(e, s) {
				return true
			}
		}
	}
	return false
}
