package applog

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// clock is a clock that a test sets.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func openLog(t *testing.T, path string, now func() time.Time) *Log {
	t.Helper()
	storetest.Seed(t, path)
	db, err := store.Open(t.Context(), store.Options{Path: path, Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	l, err := Open(t.Context(), db, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func newLog(t *testing.T) (*Log, *clock) {
	t.Helper()
	c := newClock()
	return openLog(t, filepath.Join(t.TempDir(), "wisp.db"), c.now), c
}

func (l *Log) mustSend(t *testing.T, operator string, client int64) Accepted {
	t.Helper()
	a, _, err := l.Accept(t.Context(), operator, Send{ClientID: client, Chat: QuickChat, Written: l.now(),
		Text: fmt.Sprintf("message %d", client), Format: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (l *Log) mustWrite(t *testing.T, operator string, fn func(*Tx) error) {
	t.Helper()
	if err := l.Write(t.Context(), operator, fn); err != nil {
		t.Fatal(err)
	}
}

func (l *Log) mustInsert(t *testing.T, operator string, rows ...Row) (out []Row) {
	t.Helper()
	l.mustWrite(t, operator, func(tx *Tx) (err error) {
		out, err = tx.Insert(rows...)
		return err
	})
	return out
}

func (l *Log) mustAfter(t *testing.T, operator string, c Cursor, limit int) Page {
	t.Helper()
	p, err := l.After(t.Context(), operator, c, limit)
	if err != nil {
		t.Fatalf("after %s: %v", c, err)
	}
	return p
}

func answer(text string) Row {
	return Row{Chat: QuickChat, From: FromAssistant, Text: text, Format: "markdown"}
}

// phone is an app's copy of an operator's log, kept by the rules of the
// contract.
type phone struct {
	cursor Cursor
	rows   map[int64]Row
	chat   Chat
}

func newPhone() *phone { return &phone{cursor: Start, rows: map[int64]Row{}} }

func (p *phone) clone() *phone { return &phone{p.cursor, maps.Clone(p.rows), p.chat} }

func (p *phone) take(e Event) {
	switch {
	case e.Message != nil:
		if e.Message.Rev > p.rows[e.Message.ID].Rev {
			p.rows[e.Message.ID] = *e.Message
		}
	case e.Read != nil:
		if e.Read.Rev > p.chat.Rev {
			p.chat = *e.Read
		}
	default:
		maps.DeleteFunc(p.rows, func(id int64, _ Row) bool { return id <= e.UpTo })
	}
	p.cursor = e.Cursor
}

func (p *phone) catchUp(t *testing.T, l *Log, operator string, limit int) {
	t.Helper()
	for {
		page := l.mustAfter(t, operator, p.cursor, limit)
		for _, e := range page.Events {
			p.take(e)
		}
		p.cursor = page.Next
		if !page.More {
			return
		}
	}
}

func (p *phone) same(o *phone) bool {
	return p.cursor == o.cursor && p.chat == o.chat && maps.Equal(p.rows, o.rows)
}

func TestDurable(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	for _, c := range []struct {
		name string
		db   *store.DB
		want int
	}{{"accepting", l.accept, 2}, {"other", l.db, 1}} {
		var got int
		if err := c.db.Write().QueryRowContext(t.Context(), `PRAGMA synchronous`).Scan(&got); err != nil || got != c.want {
			t.Errorf("synchronous of the %s connection is %d, %v; want %d", c.name, got, err, c.want)
		}
	}
}

func TestParseClientID(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]int64{"0": 0, "71": 71, "-4611686018427387904": -4611686018427387904,
		"9223372036854775807": 9223372036854775807, "-9223372036854775808": -9223372036854775808} {
		if n, ok := ParseClientID(s); !ok || n != want {
			t.Errorf("%q: %d, %v", s, n, ok)
		}
	}
	for _, s := range []string{"", "+1", "01", "-0", "-01", "1.0", " 1", "1e3", "0x1", "9223372036854775808"} {
		if n, ok := ParseClientID(s); ok {
			t.Errorf("%q was read as %d", s, n)
		}
	}
}

func TestAcceptOnce(t *testing.T) {
	t.Parallel()
	c := newClock()
	path := filepath.Join(t.TempDir(), "wisp.db")
	l := openLog(t, path, c.now)
	written := c.now().Add(-time.Hour)
	first, repeat, err := l.Accept(t.Context(), "alice", Send{ClientID: -7, Chat: 1, Written: written, Text: "hello", Format: "plain", ReplyTo: 40})
	if err != nil || repeat {
		t.Fatalf("first send: repeat %v, %v", repeat, err)
	}
	if want := (Accepted{ID: 1, Chat: 1, At: c.now(), ClientID: -7}); first != want {
		t.Errorf("answer %+v, want %+v", first, want)
	}
	c.add(48 * time.Hour)
	l = openLog(t, path, c.now) // a restart
	// The other fields of a repeat aren't looked at, a chat that isn't there included.
	again, repeat, err := l.Accept(t.Context(), "alice", Send{ClientID: -7, Chat: 9, Written: c.now(), Text: "other"})
	if err != nil || !repeat || again != first {
		t.Errorf("repeat: %+v, %v, %v; want %+v", again, repeat, err, first)
	}
	p := newPhone()
	p.catchUp(t, l, "alice", 10)
	r := p.rows[1]
	if len(p.rows) != 1 || r.Text != "hello" || r.State != StateQueued || r.ReplyTo != 40 || !r.Written.Equal(written) ||
		!r.ClientID.Valid || r.ClientID.Int64 != -7 {
		t.Errorf("rows %+v", p.rows)
	}
	if a, repeat, err := l.Accept(t.Context(), "bob", Send{ClientID: -7, Chat: 1}); err != nil || repeat || a.ID != 1 {
		t.Errorf("another operator's send with that client id: %+v, %v, %v", a, repeat, err)
	}
	if _, _, err := l.Accept(t.Context(), "alice", Send{ClientID: 8, Chat: 2}); !errors.Is(err, ErrNoChat) {
		t.Errorf("a send to a chat that isn't there: %v", err)
	}
	if a := l.mustSend(t, "alice", 8); a.ID != 2 {
		t.Errorf("the client id of a refused send isn't free: %+v", a)
	}
}

// Sends of two operators, repeats of each and other writes at once.
func TestParallelSends(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	const sends = 12
	operators := []string{"alice", "bob"}
	answers := map[string][]Accepted{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	stop := make(chan struct{})
	seen := make(chan []int64, 1)
	go func() { // a stream that is open all the time
		p, order, last := newPhone(), []int64{}, false
		for {
			changed := l.Changed("alice")
			page, err := l.After(context.Background(), "alice", p.cursor, 3)
			if err != nil {
				t.Error(err)
				break
			}
			for _, e := range page.Events {
				if e.Message != nil {
					order = append(order, e.Message.ID)
				}
			}
			p.cursor = page.Next
			if len(page.Events) > 0 {
				continue
			}
			if last {
				break
			}
			select {
			case <-changed:
			case <-stop:
				last = true // read once more: what came before the stop
			}
		}
		seen <- order
	}()
	for _, operator := range operators {
		for i := range sends {
			for range 2 {
				wg.Go(func() {
					a, _, err := l.Accept(t.Context(), operator, Send{ClientID: int64(i), Chat: QuickChat, Text: "hi"})
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					defer mu.Unlock()
					answers[operator] = append(answers[operator], a)
				})
			}
			wg.Go(func() {
				if err := l.Write(t.Context(), operator, func(tx *Tx) error {
					_, err := tx.Insert(answer("one"), answer("two"))
					return err
				}); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	close(stop)
	if t.Failed() {
		t.FailNow()
	}
	for _, operator := range operators {
		byClient := map[int64]Accepted{}
		for _, a := range answers[operator] {
			if first, ok := byClient[a.ClientID]; ok && first != a {
				t.Errorf("%s: two answers to client id %d: %+v and %+v", operator, a.ClientID, first, a)
			}
			byClient[a.ClientID] = a
		}
		p := newPhone()
		p.catchUp(t, l, operator, 7)
		ids := slices.Sorted(maps.Keys(p.rows))
		if len(ids) != 3*sends || ids[0] != 1 || ids[len(ids)-1] != 3*sends {
			t.Errorf("%s: ids %v, want 1 to %d", operator, ids, 3*sends)
		}
		for _, id := range ids {
			if r := p.rows[id]; r.Text == "one" && p.rows[id+1].Text != "two" {
				t.Errorf("%s: row %d is parted from the one it was stored with", operator, id)
			}
		}
	}
	order := <-seen
	if len(order) != 3*sends || !slices.IsSorted(order) {
		t.Errorf("the open stream saw the rows %v", order)
	}
}

func TestClock(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	start := c.now()
	step := func(name string, move time.Duration, want time.Time) {
		t.Helper()
		c.add(move)
		if r := l.mustInsert(t, "alice", answer(name))[0]; !r.At.Equal(want) {
			t.Errorf("%s: at %v, want %v", name, r.At, want)
		}
	}
	step("first", 0, start)
	step("clock set back", -time.Hour, start)
	step("still behind", 30*time.Minute, start)
	step("caught up", 30*time.Minute+time.Second, start.Add(time.Second))

	// A row from another channel has the time it was said, within the same bounds.
	c.add(time.Minute)
	for _, tt := range []struct {
		name       string
		said, want time.Time
	}{
		{"said a little ago", c.now().Add(-10 * time.Second), c.now().Add(-10 * time.Second)},
		{"said before the newest row", start, c.now().Add(-10 * time.Second)},
		{"said in the future", c.now().Add(time.Hour), c.now()},
	} {
		r := answer(tt.name)
		r.At = tt.said
		if got := l.mustInsert(t, "alice", r)[0].At; !got.Equal(tt.want) {
			t.Errorf("%s: at %v, want %v", tt.name, got, tt.want)
		}
	}

	if ahead, err := l.Ahead(t.Context()); err != nil || len(ahead) != 0 {
		t.Errorf("ahead: %v, %v", ahead, err)
	}
	newest := c.now()
	c.add(-61 * time.Second)
	if ahead, err := l.Ahead(t.Context()); err != nil || !ahead["alice"].Equal(newest) {
		t.Errorf("ahead after the clock was set back: %v, %v", ahead, err)
	}
}

// At is held at the newest row's time, so ages are measured by StoredAt.
func TestStoredAt(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	now := c.now()
	const year = 365 * 24 * time.Hour
	c.add(year) // the clock is wrong for one message
	wrong := l.mustInsert(t, "alice", answer("a year ahead"))[0]
	c.add(-year)
	said := answer("said elsewhere a minute ago")
	said.At = now.Add(-time.Minute)
	for _, r := range append(l.mustInsert(t, "alice", answer("corrected")), l.mustInsert(t, "alice", said)...) {
		if !r.At.Equal(wrong.At) || !r.StoredAt.Equal(now) {
			t.Errorf("%s: at %v, stored at %v; want %v and %v", r.Text, r.At, r.StoredAt, wrong.At, now)
		}
	}
	p := newPhone()
	p.catchUp(t, l, "alice", 10)
	if !p.rows[1].StoredAt.Equal(now.Add(year)) || !p.rows[2].StoredAt.Equal(now) {
		t.Errorf("read back: %v and %v", p.rows[1].StoredAt, p.rows[2].StoredAt)
	}
}

// Only a change the app can see raises rev and gives an event.
func TestChange(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustSend(t, "alice", 1)
	p := newPhone()
	p.catchUp(t, l, "alice", 10)
	written := p.rows[1].Written
	change := func(fn func(*Row)) (events []Event, row Row) {
		t.Helper()
		l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Change(1, fn) })
		events = l.mustAfter(t, "alice", p.cursor, 10).Events
		p.catchUp(t, l, "alice", 10)
		l.mustWrite(t, "alice", func(tx *Tx) (err error) {
			row, err = loadRow(tx.ctx, tx.tx, "alice", 1)
			return err
		})
		return events, row
	}
	for name, fn := range map[string]func(*Row){
		"a fixed field":                 func(r *Row) { r.Re, r.ReplyTo, r.StoredAt = "m1", 9, time.Time{} },
		"the same time in another zone": func(r *Row) { r.Written = r.Written.In(time.FixedZone("east", 3600)) },
	} {
		if events, r := change(fn); len(events) != 0 || r.Rev != 1 || r.Re != "" {
			t.Errorf("%s: %d events, row %+v", name, len(events), r)
		}
	}
	events, r := change(func(r *Row) { r.Ref, r.Written, r.Tries = "m1", written.Add(-time.Second), 1 })
	if len(events) != 0 || r.Rev != 1 || r.Ref != "m1" || !r.Written.Equal(written.Add(-time.Second)) || r.Tries != 1 {
		t.Errorf("what the app isn't shown: %d events, row %+v", len(events), r)
	}
	// Each field that shown() lists is told to the app by itself. The state
	// comes last: it also moves taken_up_to, an event of its own.
	rev := int64(1)
	for _, tt := range []struct {
		name   string
		set    func(*Row)
		events int
	}{
		{"text", func(r *Row) { r.Text = "another" }, 1},
		{"format", func(r *Row) { r.Format = "markdown" }, 1},
		{"file", func(r *Row) { r.File = "f-1" }, 1},
		{"transcript", func(r *Row) { r.Transcript = "failed" }, 1},
		{"transcript reason", func(r *Row) { r.TranscriptReason = "empty" }, 1},
		{"progress", func(r *Row) { r.Progress = "p-1" }, 1},
		{"state", func(r *Row) { r.State, r.Tries = StateTaken, 2 }, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := r
			tt.set(&want)
			rev++
			events, got := change(tt.set)
			if len(events) != tt.events || got.Rev != rev || got.shown() != want.shown() || got.Tries != want.Tries {
				t.Errorf("%d events, row %+v", len(events), got)
			}
			r = got
		})
	}
}

// A later version's events don't end the stream of an earlier one.
func TestUnknownEventType(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustSend(t, "alice", 1)
	later := func() {
		t.Helper()
		l.mustWrite(t, "alice", func(tx *Tx) error { return tx.event("chat", 2) })
	}
	later()
	l.mustSend(t, "alice", 2)
	later()
	newest, err := l.Cursor(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{1, 10} {
		p := newPhone()
		p.catchUp(t, l, "alice", limit)
		if len(p.rows) != 2 || p.cursor != newest {
			t.Errorf("limit %d: rows %+v, cursor %s; want 2 rows and %s", limit, p.rows, p.cursor, newest)
		}
	}
}

// The lookups that would else read all of an operator's rows use their index.
func TestLookupsUseIndexes(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	const rows = `SELECT id FROM app_messages WHERE operator = ? AND `
	for _, tt := range []struct{ index, query string }{
		{"app_messages_unread", chatQuery},
		{"app_messages_topic_unread", chatQuery},
		{"app_messages_unread", unreadTotalQuery},
		{"app_messages_unread", readTopicsQuery},
		{"app_messages_topic", newestTopicRowQuery},
		{"app_messages_topic", dropQuery},
		{"app_messages_ref", shownInnerQuery},
		{"app_messages_chat", newestRowQuery},
		{"app_messages_topic_talk", topicPageQuery},
		{"app_messages_topic", allTopicPageQuery},
		{"app_messages_topic_talk", oldestTopicQuery},
		{"app_messages_topic_taken", topicTakenQuery},
		{"app_messages_open", topicOpenQuery},
		{"app_messages_open", busyQuery},
		{"app_messages_of_talk", talkRowsQuery},
		{"app_messages_chat", rows + `chat = 0`},
		{"app_messages_delivery", deliveredQuery},
		{"app_messages_ref", rows + `ref = ? AND ref <> ''`},
		{"app_messages_delivery", rows + `turn = ? AND n = ? AND part = ? AND turn <> ''`},
		{"app_messages_file", rows + `file = ? AND file <> ''`},
		{"app_messages_re", rows + `re = ? AND re <> ''`},
		{"app_messages_open", `SELECT MIN(id) FROM app_messages WHERE operator = ? AND state IN ('queued', 'taken')`},
		{"app_messages_open", openQuery},
		{"app_messages_taken", takenQuery},
		{"app_messages_ref", saidQuery},
		{"app_messages_ref", askedQuery},
		{"app_messages_ref", madeQuery},
		{"app_messages_delivery", firstQuery},
		{"app_messages_re", answeredQuery},
		{"app_messages_talk", pageQuery},
		{"app_messages_chat", allPageQuery},
		{"app_messages_ref", innerQuery},
		{"app_messages_sessions", sessionsQuery},
		{"app_events_talk", talkEventsQuery},
		{"app_events_operator", allEventsQuery},
		{"app_files_picture", `SELECT file FROM app_files WHERE operator = ? AND picture = ? AND picture <> ''`},
		{"app_files_unsent", `SELECT file FROM app_files WHERE operator = ? AND sent_at IS NULL AND gone_at IS NULL AND picture = '' ORDER BY created_at`},
	} {
		args := make([]any, strings.Count(tt.query, "?"))
		plan := queryPlan(t, l.db, tt.query, args)
		if !strings.Contains(plan+" ", "INDEX "+tt.index+" ") {
			t.Errorf("%s isn't used: %s", tt.index, plan)
		}
	}
}

// queryPlan returns how SQLite would run a query.
func queryPlan(t *testing.T, db *store.DB, query string, args []any) (plan string) {
	t.Helper()
	res, err := db.Read().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	for res.Next() {
		var id, parent, unused int
		var detail string
		if err := res.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "; "
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestIDsRunOut(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustSend(t, "alice", 1)
	if _, err := l.db.Write().ExecContext(t.Context(), `UPDATE app_operators SET next_id = ? WHERE operator = 'alice'`, maxID); err != nil {
		t.Fatal(err)
	}
	if err := l.Write(t.Context(), "alice", func(tx *Tx) error {
		_, err := tx.Insert(answer("a"), answer("b"))
		return err
	}); !errors.Is(err, ErrFull) {
		t.Errorf("two rows for one id: %v", err)
	}
	if a := l.mustSend(t, "alice", 2); a.ID != 2147483647 {
		t.Errorf("last id %d", a.ID)
	}
	if _, _, err := l.Accept(t.Context(), "alice", Send{ClientID: 3, Chat: 1}); !errors.Is(err, ErrFull) {
		t.Errorf("a send after the last id: %v", err)
	}
}

// remove deletes rows as retention will.
func remove(tx *Tx, upTo int64) error {
	if err := tx.touch(QuickChat); err != nil {
		return err
	}
	if _, err := tx.tx.ExecContext(tx.ctx, `DELETE FROM app_messages WHERE operator = ? AND id <= ?`, tx.operator, upTo); err != nil {
		return err
	}
	if _, err := tx.tx.ExecContext(tx.ctx, `UPDATE app_operators SET removed_to = ? WHERE operator = ?`, upTo, tx.operator); err != nil {
		return err
	}
	return tx.event(eventRemoved, upTo)
}

// A phone that left after any event and comes back has what one has that never
// left.
func TestResumeAfterEveryEvent(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	grouped := func(i int) Row {
		r := answer("chart")
		r.Group = Group{Key: "k", Index: i, Size: 2}
		return r
	}
	steps := []func(*Tx) error{
		func(tx *Tx) error { return tx.Change(1, func(r *Row) { r.State = StateTaken }) },
		func(tx *Tx) error { _, err := tx.Insert(answer("first"), grouped(0), grouped(1)); return err },
		func(tx *Tx) error { return tx.Change(1, func(r *Row) { r.State = StateDone }) },
		func(tx *Tx) error { return tx.Change(1, func(r *Row) { r.State = StateDone }) }, // no change, no event
		func(tx *Tx) error { return remove(tx, 2) },
		func(tx *Tx) error { return tx.Change(4, func(r *Row) { r.Text = "chart, corrected" }) },
	}
	stayed := newPhone()
	left := []*phone{stayed.clone()} // the phones that left, one after each event
	stay := func() {
		t.Helper()
		for _, e := range l.mustAfter(t, "alice", stayed.cursor, 100).Events {
			stayed.take(e)
			left = append(left, stayed.clone())
		}
	}
	l.mustSend(t, "alice", 1)
	stay()
	for i, fn := range steps {
		c.add(time.Second)
		l.mustSend(t, "bob", int64(i)) // others' events lie in between
		l.mustWrite(t, "alice", fn)
		stay()
	}
	if len(stayed.rows) != 2 || stayed.rows[4].Rev != 2 || stayed.rows[4].Text != "chart, corrected" ||
		stayed.chat.Unread != 1 || stayed.chat.Rev != 4 || stayed.chat.TakenUpTo != 1 {
		t.Fatalf("the phone that stayed has %+v, chat %+v", stayed.rows, stayed.chat)
	}
	// sent, taken and taken_up_to, three rows and unread, done, removed and
	// unread, corrected
	if len(left) != 1+1+2+4+1+2+1 {
		t.Errorf("%d phones left", len(left))
	}
	for _, limit := range []int{1, 2, 100} {
		for i, p := range left {
			p = p.clone()
			p.catchUp(t, l, "alice", limit)
			if !p.same(stayed) {
				t.Errorf("limit %d: the phone that left after event %d has %+v, want %+v", limit, i, p, stayed)
			}
		}
	}
}

func TestUnread(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	other := answer("said on Telegram")
	other.Via = "telegram"
	l.mustSend(t, "alice", 1)
	l.mustInsert(t, "alice", other, Row{Chat: QuickChat, From: FromSystem, Text: "a line"})
	if p := l.mustAfter(t, "alice", Start, 100); len(p.Events) != 3 {
		t.Errorf("rows that don't count gave %d events, want their own 3", len(p.Events))
	}
	l.mustInsert(t, "alice", answer("one"))
	p := l.mustAfter(t, "alice", Start, 100)
	if e := p.Events[len(p.Events)-1]; e.Read == nil || e.Read.Unread != 1 || e.Read.Rev != 2 {
		t.Errorf("last event %+v, want a read event with 1 unread and rev 2", e)
	}
}

func TestWriteIsWhole(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	broken := errors.New("broken")
	err := l.Write(t.Context(), "alice", func(tx *Tx) error {
		if _, err := tx.Insert(answer("half")); err != nil {
			t.Error(err)
		}
		return broken
	})
	if !errors.Is(err, broken) {
		t.Errorf("err = %v", err)
	}
	if c, err := l.Cursor(t.Context(), "alice"); err != nil || c != Start {
		t.Errorf("cursor %s, %v after a write that failed", c, err)
	}
	if err := l.Write(t.Context(), "alice", func(tx *Tx) error { return tx.Change(1, func(*Row) {}) }); !errors.Is(err, ErrNoRow) {
		t.Errorf("change of no row: %v", err)
	}
}

func TestCursors(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	for i := range 3 {
		l.mustSend(t, "alice", int64(i))
		l.mustSend(t, "bob", int64(i))
	}
	mine := l.mustAfter(t, "alice", Start, 10).Events
	theirs := l.mustAfter(t, "bob", Start, 10).Events
	if c, err := l.Cursor(t.Context(), "alice"); err != nil || c != mine[2].Cursor {
		t.Errorf("newest cursor %s, %v; want %s", c, err, mine[2].Cursor)
	}
	seq := mine[1].Cursor[:1]
	for name, c := range map[string]Cursor{
		"empty": "", "no nonce": seq, "empty nonce": seq + "-", "wrong nonce": seq + "-zzzzzzzz", "zero": "0-zzzzzzzz",
		"negative": "-1-zzzzzzzz", "leading zero": "0" + mine[1].Cursor, "plus sign": "+" + mine[1].Cursor,
		"too large": "99999999999999999999-zzzzzzzz", "not given yet": "1000-zzzzzzzz", "words": "newest",
		"another operator's": theirs[1].Cursor,
	} {
		if _, err := l.After(t.Context(), "alice", c, 10); !errors.Is(err, ErrCursorUnknown) {
			t.Errorf("%s (%q): %v, want unknown", name, c, err)
		}
	}
}

func TestPrune(t *testing.T) {
	t.Parallel()
	prune := func(t *testing.T, l *Log) {
		t.Helper()
		if err := l.PruneEvents(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// check says how many of the events' cursors have expired; the rest resume.
	check := func(t *testing.T, l *Log, events []Event, expired int) {
		t.Helper()
		for i, e := range events {
			p, err := l.After(t.Context(), "alice", e.Cursor, 100)
			if i < expired {
				if !errors.Is(err, ErrCursorExpired) {
					t.Errorf("cursor %d of %d: %v, want expired", i, len(events), err)
				}
			} else if err != nil || len(p.Events) != len(events)-1-i {
				t.Errorf("cursor %d of %d: %d events, %v", i, len(events), len(p.Events), err)
			}
		}
	}

	t.Run("age", func(t *testing.T) {
		t.Parallel()
		l, c := newLog(t)
		l.batch = 2
		for i := range 5 {
			l.mustSend(t, "alice", int64(i))
		}
		c.add(20 * 24 * time.Hour)
		l.mustSend(t, "alice", 5)
		l.mustSend(t, "alice", 6)
		l.mustSend(t, "bob", 1) // no event of bob's is pruned
		events := l.mustAfter(t, "alice", Start, 100).Events
		c.add(11 * 24 * time.Hour)
		prune(t, l)
		check(t, l, events, 5)
		if _, err := l.After(t.Context(), "alice", Start, 10); !errors.Is(err, ErrCursorExpired) {
			t.Errorf("0-0 after pruning: %v, want expired", err)
		}
		if p := l.mustAfter(t, "bob", Start, 10); len(p.Events) != 1 {
			t.Errorf("bob's 0-0 gives %d events, want 1", len(p.Events))
		}
		// However old it is, the newest stays, so a phone that has it resumes.
		c.add(365 * 24 * time.Hour)
		prune(t, l)
		check(t, l, events, 6)
		if p := l.mustAfter(t, "bob", Start, 10); len(p.Events) != 1 {
			t.Errorf("bob's 0-0 gives %d events after a year, want 1", len(p.Events))
		}
	})
	t.Run("number", func(t *testing.T) {
		t.Parallel()
		l, _ := newLog(t)
		l.most, l.batch = 3, 1
		for i := range 5 {
			l.mustSend(t, "bob", int64(i))
			l.mustSend(t, "alice", int64(i))
		}
		events := l.mustAfter(t, "alice", Start, 100).Events
		prune(t, l)
		check(t, l, events, 2)
	})
	t.Run("clock set back", func(t *testing.T) {
		t.Parallel()
		l, c := newLog(t)
		l.mustSend(t, "alice", 1)
		c.add(-60 * 24 * time.Hour)
		l.mustSend(t, "alice", 2)
		l.mustSend(t, "alice", 3)
		c.add(60 * 24 * time.Hour)
		events := l.mustAfter(t, "alice", Start, 100).Events
		prune(t, l)
		check(t, l, events, 0)
	})
}

// Two operators share the events' numbers, but neither the position 0-0 nor
// what is the oldest.
func TestStartWithTwoOperators(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	for i := range 4 {
		l.mustSend(t, "bob", int64(i))
	}
	if got, err := l.Cursor(t.Context(), "alice"); err != nil || got != Start {
		t.Fatalf("cursor of an empty log: %s, %v", got, err)
	}
	if p := l.mustAfter(t, "alice", Start, 10); len(p.Events) != 0 || p.Next != Start || p.More {
		t.Errorf("an empty log gave %+v", p)
	}
	c.add(31 * 24 * time.Hour)
	l.mustSend(t, "bob", 9)
	if err := l.PruneEvents(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.mustSend(t, "alice", 1)
	if p := l.mustAfter(t, "alice", Start, 10); len(p.Events) != 1 || p.Events[0].Message.ID != 1 {
		t.Errorf("alice's first event after bob's were pruned: %+v", p)
	}
	if _, err := l.After(t.Context(), "bob", Start, 10); !errors.Is(err, ErrCursorExpired) {
		t.Errorf("bob's 0-0: %v, want expired", err)
	}
}

func TestRestoredBackup(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	l.mustSend(t, "alice", 1)
	kept, err := l.Cursor(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup.db")
	if err := l.db.Snapshot(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	l.mustSend(t, "alice", 2)
	l.mustSend(t, "carol", 1)
	lost := map[string]Cursor{}
	for _, operator := range []string{"alice", "carol"} {
		if lost[operator], err = l.Cursor(t.Context(), operator); err != nil {
			t.Fatal(err)
		}
	}

	l = openLog(t, backup, c.now)
	unknown := func(when string) {
		t.Helper()
		for operator, cur := range lost {
			if _, err := l.After(t.Context(), operator, cur, 10); !errors.Is(err, ErrCursorUnknown) {
				t.Errorf("%s: %s's lost cursor: %v, want unknown", when, operator, err)
			}
		}
		if p := l.mustAfter(t, "alice", kept, 10); p.Next == lost["alice"] {
			t.Errorf("%s: the lost cursor was given again", when)
		}
	}
	unknown("at once")
	for i := range 3 { // the numbers are given again, the first two to another operator
		l.mustSend(t, "bob", int64(i))
	}
	unknown("after bob's events")
	l.mustSend(t, "alice", 2)
	// Carol's lost cursor is below the oldest of carol's events now, and yet not expired.
	l.mustSend(t, "carol", 1)
	unknown("once the numbers have caught up")
	var number int64
	if err := l.db.Read().QueryRowContext(t.Context(), `SELECT MIN(seq) FROM app_events WHERE operator = 'carol'`).Scan(&number); err != nil {
		t.Fatal(err)
	}
	if n, _ := strconv.ParseInt(string(lost["carol"][:1]), 10, 64); n >= number {
		t.Errorf("carol's lost cursor %d isn't below carol's oldest event %d", n, number)
	}
}
