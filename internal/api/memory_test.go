package api_test

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

const onaNote = `---
name: Ona
description: Sam's sister
type: user
---
Ona is Sam's sister.
`

func TestMemory(t *testing.T) {
	t.Parallel()
	be := dreamertest.NewWorkspace()
	c := newServerWith(t, func(d *api.Deps) {
		svc, err := memory.New(memory.Config{DB: d.DB, Backend: func(memory.Settings) dreamer.Backend { return be }})
		if err != nil {
			t.Fatal(err)
		}
		d.Memory = svc
	})
	ctx := t.Context()

	st, _, v := c.do("GET", "/memory/me", nil)
	if st != 200 || v["enabled"] != false || len(v["notes"].([]any)) != 0 || v["revision"] != nil {
		t.Fatalf("empty memory: %d %v", st, v)
	}
	if st, _, _ := c.do("GET", "/memory/nobody", nil); st != 404 {
		t.Errorf("unknown operator: %d", st)
	}

	// Write, read, change, undo, delete.
	st, _, r := c.do("POST", "/memory/me/note", map[string]any{"path": "people/ona.md", "text": onaNote})
	if st != 200 || r["author"] != "tester (token)" || r["changes"].([]any)[0].(map[string]any)["op"] != "add" {
		t.Fatalf("write: %d %v", st, r)
	}
	first := r["revision"].(string)
	if st, _, n := c.do("GET", "/memory/me/note?path=people/ona.md", nil); st != 200 || n["text"] != onaNote || n["revision"] != first {
		t.Fatalf("read: %d %v", st, n)
	}
	if st, _, _ := c.do("GET", "/memory/me/note?path=people/tom.md", nil); st != 404 {
		t.Errorf("missing note: %d", st)
	}
	if st, _, _ := c.do("POST", "/memory/me/note", map[string]any{"path": "people/bad.md", "text": "---\nname: [oops\n---\n"}); st != 422 && st != 400 {
		t.Errorf("bad frontmatter: %d", st)
	}
	changed := strings.Replace(onaNote, "sister.", "sister. She lives in Kaunas.", 1)
	st, _, r = c.do("POST", "/memory/me/note", map[string]any{"path": "people/ona.md", "text": changed, "base": first})
	if st != 200 {
		t.Fatalf("change: %d %v", st, r)
	}
	ch := r["changes"].([]any)[0].(map[string]any)
	if ch["op"] != "modify" || ch["before"] != onaNote || ch["after"] != changed {
		t.Errorf("change diff: %v", ch)
	}
	st, _, l := c.do("GET", "/memory/me/log", nil)
	if st != 200 || len(l["items"].([]any)) != 2 || l["items"].([]any)[0].(map[string]any)["revision"] != r["revision"] {
		t.Fatalf("log: %d %v", st, l)
	}
	// An edit or a delete made from an older version, and undoing a change
	// that was changed again, write nothing; another note's edits don't matter.
	for name, in := range map[string]map[string]any{
		"edit":   {"path": "people/ona.md", "text": onaNote + "Mine.\n", "base": first},
		"delete": {"path": "people/ona.md", "delete": true, "base": first},
	} {
		if st, _, p := c.do("POST", "/memory/me/note", in); st != 412 || p["code"] != "precondition_failed" || p["detail"] != "people/ona.md changed in the meantime" {
			t.Errorf("stale %s: %d %v", name, st, p)
		}
	}
	// "Create only" never replaces a note; sending the same text again, as after
	// an answer that got lost, is fine.
	mine := strings.ReplaceAll(onaNote, "sister", "aunt")
	if st, _, p := c.do("POST", "/memory/me/note", map[string]any{"path": "people/ona.md", "text": mine, "create": true}); st != 412 || p["code"] != "precondition_failed" || p["detail"] != "there is already a note people/ona.md" {
		t.Errorf("create an existing note: %d %v", st, p)
	}
	for range 2 {
		if st, _, p := c.do("POST", "/memory/me/note", map[string]any{"path": "people/new.md", "text": mine, "create": true}); st != 200 {
			t.Errorf("create: %d %v", st, p)
		}
	}
	for name, in := range map[string]map[string]any{
		"base":   {"path": "people/new.md", "text": mine, "create": true, "base": first},
		"delete": {"path": "people/new.md", "delete": true, "create": true},
	} {
		if st, _, p := c.do("POST", "/memory/me/note", in); st != 422 {
			t.Errorf("create with %s: %d %v", name, st, p)
		}
	}
	if st, _, _ := c.do("POST", "/memory/me/note", map[string]any{"path": "people/new.md", "delete": true}); st != 200 {
		t.Errorf("delete: %d", st)
	}
	if st, _, p := c.do("POST", "/memory/me/undo", map[string]any{"revision": first}); st != 412 || p["code"] != "precondition_failed" {
		t.Errorf("stale undo: %d %v", st, p)
	}
	if _, _, n := c.do("GET", "/memory/me/note?path=people/ona.md", nil); n["text"] != changed {
		t.Errorf("after the stale writes: %v", n["text"])
	}
	if st, _, p := c.do("POST", "/memory/me/note", map[string]any{"path": "people/kim.md", "text": strings.ReplaceAll(onaNote, "Ona", "Kim"), "base": first}); st != 200 {
		t.Errorf("another note from an older revision: %d %v", st, p)
	}
	if st, _, _ := c.do("POST", "/memory/me/note", map[string]any{"path": "people/kim.md", "delete": true}); st != 200 {
		t.Errorf("delete: %d", st)
	}
	if st, _, u := c.do("POST", "/memory/me/undo", map[string]any{"revision": r["revision"]}); st != 200 || !strings.HasPrefix(u["reason"].(string), "undid ") {
		t.Fatalf("undo: %d %v", st, u)
	}
	if _, _, n := c.do("GET", "/memory/me/note?path=people/ona.md", nil); n["text"] != onaNote {
		t.Errorf("after undo: %v", n["text"])
	}
	if st, _, _ := c.do("POST", "/memory/me/note", map[string]any{"path": "people/ona.md", "delete": true}); st != 200 {
		t.Errorf("delete: %d", st)
	}
	if _, _, v := c.do("GET", "/memory/me", nil); len(v["notes"].([]any)) != 0 {
		t.Errorf("after delete: %v", v["notes"])
	}

	// A dream with a refused change waits for review; accepting merges it.
	if _, err := c.db.Write().ExecContext(ctx, `INSERT INTO conversations (id, operator, origin, started_at, last_at) VALUES ('c1', 'me', 'operator', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	id := trace.NewID(at)
	if err := trace.Insert(ctx, c.db, trace.Item{ID: id, TS: at, Trace: "me", Conversation: "c1", Type: "operator.message",
		Actor: trace.Actor{Kind: trace.ActorOperator}, Data: map[string]any{"text": "My sister Ona lives in Kaunas."}}); err != nil {
		t.Fatal(err)
	}
	be.Push(dreamertest.Step{
		Write: map[string]string{"people/ona.md": changed, "people/tom.md": strings.ReplaceAll(onaNote, "Ona", "Tom")},
		Report: dreamer.Report{Summary: "Ona lives in Kaunas", Ops: []dreamer.Op{
			{Kind: dreamer.OpCreate, Path: "people/ona.md", Reason: "said", Evidence: []dreamer.Ref{{ID: "chat:" + id, Quote: "lives in Kaunas"}}},
			{Kind: dreamer.OpCreate, Path: "people/tom.md", Reason: "made up", Evidence: []dreamer.Ref{{ID: "chat:nope"}}},
		}},
	})
	if st, _, s := c.do("POST", "/memory/me/dream", nil); st != 200 || s["started"] != true {
		t.Fatalf("dream: %d %v", st, s)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, _, v = c.do("GET", "/memory/me", nil)
		if v["dreaming"] == false && v["open"] != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no open dream: %v", v)
		}
		time.Sleep(20 * time.Millisecond)
	}
	open := v["open"].(string)
	if _, _, l := c.do("GET", "/memory/me/dreams", nil); len(l["items"].([]any)) != 1 {
		t.Fatalf("dreams: %v", l)
	}
	st, _, dd := c.do("GET", "/memory/me/dreams/"+open, nil)
	if st != 200 || dd["status"] != "open" || len(dd["accepted"].([]any)) != 1 || len(dd["refused"].([]any)) != 1 || len(dd["learned"].([]any)) != 1 {
		t.Fatalf("dream: %d %v", st, dd)
	}
	if ev := dd["learned"].([]any)[0].(map[string]any); ev["conversation"] != "c1" || !strings.Contains(ev["text"].(string), "Kaunas") {
		t.Errorf("evidence: %v", ev)
	}
	if st, _, _ := c.do("POST", "/memory/me/dreams/"+open+"/maybe", map[string]any{}); st != 422 && st != 400 && st != 404 {
		t.Errorf("bad verdict: %d", st)
	}
	st, _, dd = c.do("POST", "/memory/me/dreams/"+open+"/accept", map[string]any{"text": "good"})
	if st != 200 || dd["status"] != "merged" || len(dd["feedback"].([]any)) != 1 {
		t.Fatalf("accept: %d %v", st, dd)
	}
	if _, _, n := c.do("GET", "/memory/me/note?path=people/ona.md", nil); n["text"] != changed {
		t.Errorf("after accept: %v", n["text"])
	}
	if st, _, _ := c.do("POST", "/memory/me/dreams/"+open+"/reject", map[string]any{}); st != 409 {
		t.Errorf("reject a decided dream: %d", st)
	}

	// An operator account sees only its operators' memory.
	acc, err := c.sign.Accounts.Create(ctx, "olive", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, acc.ID, "operator", []string{"other"}); err != nil {
		t.Fatal(err)
	}
	_ = c.sign.Grants(ctx)
	tok, _ := c.sign.IssueToken(ctx, acc.ID, "olive", nil, 0)
	o := *c
	o.token = tok
	if st, _, _ := o.do("GET", "/memory/me", nil); st != 404 {
		t.Errorf("someone else's memory: %d", st)
	}
}
