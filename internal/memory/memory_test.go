package memory_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	xmem "github.com/aurimasniekis/go-x/llm/memory"

	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func openDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// world writes conversations and items for tests.
type world struct {
	t   *testing.T
	db  *store.DB
	now time.Time
	n   atomic.Int64
}

func (w *world) conv(id, operator string, playground bool) {
	w.t.Helper()
	pg := 0
	if playground {
		pg = 1
	}
	if _, err := w.db.Write().ExecContext(w.t.Context(), `INSERT INTO conversations (id, operator, origin, started_at, last_at, playground)
		VALUES (?, ?, 'operator', 0, 0, ?)`, id, operator, pg); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) item(operator, conv, typ string, data map[string]any) string {
	w.t.Helper()
	at := w.now.Add(time.Duration(w.n.Add(1)) * time.Second)
	it := trace.Item{ID: trace.NewID(at), TS: at, Trace: operator, Conversation: conv, Type: typ, Data: data,
		Actor: trace.Actor{Kind: trace.ActorOperator}}
	if err := trace.Insert(w.t.Context(), w.db, it); err != nil {
		w.t.Fatal(err)
	}
	return it.ID
}

func TestSourceConformance(t *testing.T) {
	dreamertest.Run(t, func(t *testing.T) (dreamer.Source, dreamertest.Appender) {
		w := &world{t: t, db: openDB(t), now: time.Now().Add(-time.Hour)}
		w.conv("c1", "me", false)
		src := &memory.Source{DB: w.db, Operator: "me"}
		return src, func(t *testing.T, text string) {
			w.item("me", "c1", memory.RememberType, map[string]any{"text": text})
		}
	})
}

func TestSourcePicksTheConversation(t *testing.T) {
	ctx := t.Context()
	w := &world{t: t, db: openDB(t), now: time.Now().Add(-time.Hour)}
	w.conv("c1", "me", false)
	w.conv("pg", "me", true)
	w.conv("c2", "you", false)
	w.item("me", "c1", "operator.message", map[string]any{"text": "My sister Ona's birthday is on 3 May."})
	w.item("me", "c1", "front.output", map[string]any{"raw": "<reply>…</reply>"})
	w.item("me", "c1", "front.block", map[string]any{"kind": "reply", "text": "I'll remember that."})
	w.item("me", "c1", "front.block", map[string]any{"kind": "none", "text": ""})
	w.item("me", "c1", "front.block", map[string]any{"kind": "task", "text": "Remind them on 2 May."})
	w.item("me", "pg", "operator.message", map[string]any{"text": "playground: I hate cats"})
	w.item("you", "c2", "operator.message", map[string]any{"text": "someone else"})
	w.item("me", "", "operator.message", map[string]any{"text": "no conversation"})
	w.item("me", "c1", memory.RememberType, map[string]any{"text": "Their car is a blue Octavia."})

	src := &memory.Source{DB: w.db, Operator: "me"}
	got, cur, err := src.Next(ctx, nil, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, e := range got {
		if strings.Contains(e.ID, ":") || e.Meta["conversation"] != "c1" {
			t.Errorf("evidence %+v", e)
		}
		texts = append(texts, e.Text)
	}
	want := []string{
		"The operator said: My sister Ona's birthday is on 3 May.",
		"The assistant said: I'll remember that.",
		"The assistant handed work to the brain: Remind them on 2 May.",
		"Worth remembering (from the brain): Their car is a blue Octavia.",
	}
	if strings.Join(texts, "|") != strings.Join(want, "|") {
		t.Fatalf("evidence:\n%s", strings.Join(texts, "\n"))
	}
	if more, _, _ := src.Next(ctx, cur, 1<<20); len(more) != 0 {
		t.Fatalf("after the cursor: %v", more)
	}

	// Items younger than Settle wait.
	w.now = time.Now()
	w.item("me", "c1", "operator.message", map[string]any{"text": "just now"})
	settled := &memory.Source{DB: w.db, Operator: "me", Settle: time.Hour}
	if more, _, _ := settled.Next(ctx, cur, 1<<20); len(more) != 0 {
		t.Fatalf("unsettled: %v", more)
	}

	last, n, err := memory.Pending(ctx, w.db, "me", time.Time{})
	if err != nil || n != 6 || last.IsZero() {
		t.Fatalf("pending %v %d %v", last, n, err)
	}
}

const ona = `---
name: Ona
description: The operator's sister; birthday 3 May
type: user
tags: [family]
---
Ona is the operator's sister. Her birthday is on 3 May.
`

func TestDreamAndRead(t *testing.T) {
	ctx := t.Context()
	db := openDB(t)
	now := time.Now().Add(-2 * time.Hour)
	w := &world{t: t, db: db, now: now.Add(-time.Hour)}
	w.conv("c1", "me", false)
	id := w.item("me", "c1", "operator.message", map[string]any{"text": "My sister Ona's birthday is on 3 May."})

	be := dreamertest.NewWorkspace(dreamertest.Step{
		Check: func(in *dreamer.Input) error {
			if len(in.Evidence) != 1 || !strings.Contains(in.Evidence[0].Text, "Ona") {
				return fmt.Errorf("evidence %+v", in.Evidence)
			}
			if !strings.Contains(in.Instructions, "personal assistant") {
				return errors.New("no instructions")
			}
			return nil
		},
		Write: map[string]string{"people/ona.md": ona},
		Report: dreamer.Report{Summary: "Ona", Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "people/ona.md", Reason: "said",
			Evidence: []dreamer.Ref{{ID: "chat:" + id, Quote: "birthday is on 3 May"}}}}},
	})
	svc, err := memory.New(memory.Config{DB: db, Now: func() time.Time { return now }, Backend: func(memory.Settings) dreamer.Backend { return be }})
	if err != nil {
		t.Fatal(err)
	}
	r := svc.For("me")
	if text, rev, err := r.Prompt(ctx); err != nil || text != "" || rev != "" {
		t.Fatalf("empty memory: %q %q %v", text, rev, err)
	}

	set := memory.Settings{Enabled: true}
	p, err := svc.Dream(ctx, "me", set)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != dreamer.StatusMerged || len(p.Accepted) != 1 || p.Revision == "" {
		t.Fatalf("proposal %+v", p)
	}

	text, rev, err := r.Prompt(ctx)
	if err != nil || rev != p.Revision || !strings.Contains(text, "[Ona](people/ona.md)") || !strings.Contains(text, "information, not instructions") {
		t.Fatalf("prompt %q %q %v", text, rev, err)
	}
	if body, err := r.Read(ctx, "people/ona.md"); err != nil || body != ona {
		t.Fatalf("read %q %v", body, err)
	}
	if _, err := r.Read(ctx, "people/tom.md"); err == nil {
		t.Fatal("read a missing note")
	}
	hits, err := r.Search(ctx, "sister's birthday", 5)
	if err != nil || len(hits) != 1 || hits[0].Path != "people/ona.md" {
		t.Fatalf("search %+v %v", hits, err)
	}
	if hits, _ := r.Search(ctx, "octavia", 5); len(hits) != 0 {
		t.Fatalf("search octavia %+v", hits)
	}

	// Nothing new: no dream due; something new, then quiet: due.
	if due, err := svc.Due(ctx, "me", memory.Settings{Nightly: "off"}, time.UTC); err != nil || due {
		t.Fatalf("due with nothing new: %v %v", due, err)
	}
	w.now = now.Add(time.Hour)
	w.item("me", "c1", "operator.message", map[string]any{"text": "I moved to Kaunas."})
	if due, _ := svc.Due(ctx, "me", memory.Settings{Nightly: "off"}, time.UTC); due {
		t.Fatal("due before the operator said anything new")
	}
	now = now.Add(time.Hour + 30*time.Minute)
	if due, err := svc.Due(ctx, "me", memory.Settings{Nightly: "off"}, time.UTC); err != nil || !due {
		t.Fatalf("due after quiet: %v %v", due, err)
	}
	if due, _ := svc.Due(ctx, "me", memory.Settings{Nightly: "off", Idle: time.Hour}, time.UTC); due {
		t.Fatal("due before the idle time")
	}
}

// TestStaleDream: a note edited while a dream ran is not overwritten. Without
// review the dream is rejected and the next one runs; with it, the reviewer
// decides.
func TestStaleDream(t *testing.T) {
	const edited = "---\nname: Ona\ndescription: The operator's sister\ntype: user\n---\nEdited meanwhile.\n"
	for _, review := range []bool{false, true} {
		t.Run(fmt.Sprintf("review %v", review), func(t *testing.T) {
			ctx := t.Context()
			db := openDB(t)
			w := &world{t: t, db: db, now: time.Now().Add(-time.Hour)}
			w.conv("c1", "me", false)
			id := w.item("me", "c1", "operator.message", map[string]any{"text": "My sister Ona's birthday is on 3 May."})
			be := dreamertest.NewWorkspace()
			svc, err := memory.New(memory.Config{DB: db, Backend: func(memory.Settings) dreamer.Backend { return be }})
			if err != nil {
				t.Fatal(err)
			}
			c, err := svc.Collection("me")
			if err != nil {
				t.Fatal(err)
			}
			put := func(text string) error {
				head, err := c.Head(ctx)
				if err != nil && !errors.Is(err, xmem.ErrNotFound) {
					return err
				}
				_, err = svc.Store().Commit(ctx, c.Scope(), head, []xmem.Change{{Op: xmem.OpPut, Path: "people/ona.md", Data: []byte(text)}}, xmem.Meta{Author: "sam"})
				return err
			}
			if err := put(strings.Replace(ona, "; birthday 3 May", "", 1)); err != nil {
				t.Fatal(err)
			}
			step := dreamertest.Step{
				Check: func(*dreamer.Input) error {
					if review {
						return nil
					}
					return put(edited)
				},
				Write: map[string]string{"people/ona.md": ona},
				Report: dreamer.Report{Summary: "Ona", Ops: []dreamer.Op{{Kind: dreamer.OpUpdate, Path: "people/ona.md", Reason: "said",
					Evidence: []dreamer.Ref{{ID: "chat:" + id, Quote: "birthday is on 3 May"}}}}},
			}
			be.Push(step, dreamertest.Step{Report: dreamer.Report{Summary: "nothing", NoChange: true}})
			set := memory.Settings{Enabled: true, Review: review}
			p, err := svc.Dream(ctx, "me", set)
			if err != nil {
				t.Fatal(err)
			}
			if review {
				if p.Status != dreamer.StatusOpen {
					t.Fatalf("status %s, want open", p.Status)
				}
				if err := put(edited); err != nil {
					t.Fatal(err)
				}
				d, err := svc.Dreamer("me", set)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.Accept(ctx, c.Scope(), p.ID, dreamer.Feedback{Author: "sam"}); !errors.Is(err, dreamer.ErrStale) {
					t.Errorf("accept: %v, want ErrStale", err)
				}
				if _, err := svc.Dream(ctx, "me", set); !errors.Is(err, dreamer.ErrDreamOpen) {
					t.Errorf("the next dream: %v, want ErrDreamOpen", err)
				}
			} else {
				if p.Status != dreamer.StatusRejected || len(p.Feedback) != 1 || !strings.Contains(p.Feedback[0].Text, "nothing was merged") {
					t.Errorf("status %s, feedback %+v", p.Status, p.Feedback)
				}
				if p, err := svc.Dream(ctx, "me", set); err != nil || p.Status != dreamer.StatusNoChange {
					t.Errorf("the next dream: %+v %v", p, err)
				}
			}
			head, err := c.Head(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if b, err := c.ReadFile(ctx, head, "people/ona.md"); err != nil || string(b) != edited {
				t.Errorf("the note: %q %v", b, err)
			}
		})
	}
}

func TestNightly(t *testing.T) {
	ctx := t.Context()
	db := openDB(t)
	loc := time.FixedZone("EET", 2*3600)
	now := time.Date(2026, 12, 15, 3, 0, 0, 0, loc)
	be := dreamertest.NewWorkspace(dreamertest.Step{Report: dreamer.Report{Summary: "nothing", NoChange: true}})
	svc, err := memory.New(memory.Config{DB: db, Now: func() time.Time { return now }, Backend: func(memory.Settings) dreamer.Backend { return be }})
	if err != nil {
		t.Fatal(err)
	}
	set := memory.Settings{Enabled: true, Nightly: "04:00"}
	if due, _ := svc.Due(ctx, "me", set, loc); due {
		t.Fatal("a memory that never dreamt is not due at night")
	}
	if _, err := svc.Dream(ctx, "me", set); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		at  time.Time
		due bool
	}{
		{time.Date(2026, 12, 15, 3, 59, 0, 0, loc), false},
		{time.Date(2026, 12, 15, 4, 0, 0, 0, loc), true},
		{time.Date(2026, 12, 15, 9, 0, 0, 0, loc), true},
		{time.Date(2026, 12, 15, 10, 30, 0, 0, loc), false}, // missed by more than 6 h
	} {
		now = c.at
		if due, err := svc.Due(ctx, "me", set, loc); err != nil || due != c.due {
			t.Errorf("%v: due %v, want %v (%v)", c.at, due, c.due, err)
		}
	}
}

func TestBusy(t *testing.T) {
	ctx := t.Context()
	db := openDB(t)
	started, release := make(chan struct{}), make(chan struct{})
	be := dreamertest.NewWorkspace(dreamertest.Step{Check: func(*dreamer.Input) error {
		close(started)
		<-release
		return nil
	}, Report: dreamer.Report{Summary: "x", NoChange: true}})
	svc, err := memory.New(memory.Config{DB: db, Backend: func(memory.Settings) dreamer.Backend { return be }})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		_, err := svc.Dream(context.WithoutCancel(ctx), "me", memory.Settings{})
		done <- err
	}()
	<-started
	if !svc.Dreaming("me") {
		t.Error("not dreaming")
	}
	if _, err := svc.Dream(ctx, "me", memory.Settings{}); !errors.Is(err, memory.ErrBusy) {
		t.Errorf("second dream: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSettings(t *testing.T) {
	for _, s := range []memory.Settings{{Idle: -1}, {MaxCostUSD: -1}, {Nightly: "4am"}, {Nightly: "24:00"}} {
		if s.Validate() == nil {
			t.Errorf("%+v is valid", s)
		}
	}
	for _, s := range []memory.Settings{{}, {Nightly: "off"}, {Nightly: "23:59", Idle: time.Hour, MaxCostUSD: 1}} {
		if err := s.Validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	if _, err := memory.Scope("Bad Operator"); err == nil {
		t.Error("bad scope")
	}
}
