package api_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
)

func TestAudit(t *testing.T) {
	t.Parallel()
	var log *auditlog.Log
	c := newServerWith(t, func(d *api.Deps) {
		var err error
		if log, err = auditlog.Open(t.Context(), d.DB, nil, nil); err != nil {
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
	for _, bad := range []string{"4", "4:1796115600000000", "%21"} {
		if st, _, p := c.do("GET", "/audit?before="+bad, nil); st != http.StatusUnprocessableEntity || p["detail"] != "before: not a page cursor" {
			t.Errorf("before=%s: %d %v", bad, st, p)
		}
	}
	if _, _, l := c.do("GET", "/audit?outcome=failure", nil); len(l["items"].([]any)) != 1 {
		t.Errorf("failures: %v", l)
	}
	if st, _, v := c.do("GET", "/audit/verify", nil); st != 200 || v["ok"] != true || v["events"] != 4.0 || v["before_upgrade"] != nil {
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

// TestAuditSameMillisecond: pages show every event once, also when more than
// a page of them share a millisecond.
func TestAuditSameMillisecond(t *testing.T) {
	t.Parallel()
	const events = 25
	c := newServerWith(t, func(d *api.Deps) {
		log, err := auditlog.Open(t.Context(), d.DB, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		at := time.UnixMilli(1796115600000)
		for i := range events {
			if i == 3 || i == 20 {
				at = at.Add(time.Millisecond)
			}
			if err := log.Chain.Write(t.Context(), audit.Event{Action: "api.example", Time: at}); err != nil {
				t.Fatal(err)
			}
		}
		d.Audit = log
	})
	var got []float64
	before := ""
	for range events {
		_, _, p := c.do("GET", "/audit?limit=5&before="+before, nil)
		for _, it := range p["items"].([]any) {
			got = append(got, it.(map[string]any)["seq"].(float64))
		}
		if before, _ = p["next_before"].(string); before == "" {
			break
		}
	}
	for i, seq := range got {
		if seq != float64(events-i) {
			t.Fatalf("listed %v", got)
		}
	}
	if len(got) != events {
		t.Errorf("listed %d of %d events", len(got), events)
	}
}

// TestAuditBeforeUpgrade: what was wrong with the old log comes with every
// check of the new one, which is intact.
func TestAuditBeforeUpgrade(t *testing.T) {
	t.Parallel()
	old, err := os.ReadFile("../auditlog/testdata/log.sql")
	if err != nil {
		t.Fatal(err)
	}
	var db *sql.DB
	c := newServerWith(t, func(d *api.Deps) {
		db = d.DB.Write()
		if _, err := db.ExecContext(t.Context(), string(old)+"UPDATE auditchain_events SET action = 'user.logout' WHERE seq = 7"); err != nil {
			t.Fatal(err)
		}
		if d.Audit, err = auditlog.Open(t.Context(), d.DB, nil, nil); err != nil {
			t.Fatal(err)
		}
	})
	for range 2 {
		st, _, v := c.do("GET", "/audit/verify", nil)
		b, _ := v["before_upgrade"].(map[string]any)
		if st != 200 || v["ok"] != true || v["events"] != 13.0 || b["ok"] != false || b["events"] != 12.0 || b["head_seq"] != 12.0 || b["head_hash"] == nil ||
			!strings.HasPrefix(fmt.Sprint(b["problem"]), "event 7: hash mismatch (event modified)") {
			t.Errorf("verify: %d %v", st, v)
		}
		if b["archive_problem"] != nil {
			t.Errorf("an unchanged old log: %v", b["archive_problem"])
		}
	}

	for _, tt := range []struct{ change, want string }{
		{"UPDATE auditchain_events_v1 SET action = 'x' WHERE seq = 3", "event 3: hash mismatch (event modified)"},
		{"ALTER TABLE auditchain_events_v1 DROP COLUMN reason", ""},
		{"DROP TABLE auditchain_events_v1", "the table auditchain_events_v1 is missing"},
	} {
		if _, err := db.ExecContext(t.Context(), tt.change); err != nil {
			t.Fatal(err)
		}
		st, _, v := c.do("GET", "/audit/verify", nil)
		b, _ := v["before_upgrade"].(map[string]any)
		problem, _ := b["archive_problem"].(string)
		unchecked, _ := b["archive_unchecked"].(string)
		// A log that can't be read is not called changed.
		if st != 200 || v["ok"] != true || problem != tt.want || (unchecked != "") != (tt.want == "") {
			t.Errorf("after %s: %d %v", tt.change, st, v)
		}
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
