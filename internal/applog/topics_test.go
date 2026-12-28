package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/sqlmigrate"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

const topicsVersion = 20270102000000016

// oldDB is a database of the version before topics, filled by that version's
// own code (testdata/log-0.4.0.sql, all made up; don't make it again with newer
// code).
func oldDB(t *testing.T) string {
	t.Helper()
	before := fstest.MapFS{}
	files, err := fs.Glob(migrations.Main(), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if name < fmt.Sprint(topicsVersion) {
			b, err := fs.ReadFile(migrations.Main(), name)
			if err != nil {
				t.Fatal(err)
			}
			before[name] = &fstest.MapFile{Data: b}
		}
	}
	extra := slices.DeleteFunc(migrations.Go(), func(m sqlmigrate.Migration) bool { return m.Version >= topicsVersion })
	path := filepath.Join(t.TempDir(), "wisp.db")
	db, err := store.Open(t.Context(), store.Options{Path: path, Migrations: before, Extra: extra})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dump, err := os.ReadFile(filepath.Join("testdata", "log-0.4.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), string(dump)); err != nil {
		t.Fatal(err)
	}
	return path
}

// table returns a table's rows as text, with only the columns named, or all.
func table(t *testing.T, path, name string, columns []string) (rows, cols []string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	what := "*"
	if columns != nil {
		what = `"` + strings.Join(columns, `", "`) + `"`
	}
	res, err := db.QueryContext(t.Context(), "SELECT "+what+" FROM "+name+" ORDER BY 1, 2, 3")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	if cols, err = res.Columns(); err != nil {
		t.Fatal(err)
	}
	for res.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := res.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, fmt.Sprintf("%#v", vals))
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	return rows, cols
}

var logTables = []string{"app_operators", "app_chats", "app_messages", "app_groups", "app_sends", "app_files", "app_events", "app_jobs", "app_threads"}

func migrationSQL(t *testing.T, suffix string) string {
	t.Helper()
	names, err := fs.Glob(migrations.Main(), "*_app_topics."+suffix+".sql")
	if err != nil || len(names) != 1 {
		t.Fatalf("%v, %v", names, err)
	}
	b, err := fs.ReadFile(migrations.Main(), names[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func schema(t *testing.T, path string) []string {
	t.Helper()
	rows, _ := table(t, path, "sqlite_master", []string{"type", "name", "tbl_name"})
	var out []string
	for _, r := range rows {
		if strings.Contains(r, "app_") {
			out = append(out, r)
		}
	}
	return out
}

// The log of the version before keeps every row, id, event and read state, also
// after the way down and up again.
func TestTopicsMigration(t *testing.T) {
	t.Parallel()
	path := oldDB(t)
	before, columns := map[string][]string{}, map[string][]string{}
	for _, name := range logTables {
		before[name], columns[name] = table(t, path, name, nil)
		if len(before[name]) == 0 && name != "app_threads" {
			t.Errorf("the fixture has nothing in %s", name)
		}
	}
	oldSchema := schema(t, path)
	same := func(when string) {
		t.Helper()
		for _, name := range logTables {
			if got, _ := table(t, path, name, columns[name]); !slices.Equal(got, before[name]) {
				t.Errorf("%s: %s changed", when, name)
			}
		}
	}
	c := newClock()
	c.add(24 * time.Hour)
	l := openLog(t, path, c.now)
	same("up")
	for _, operator := range []string{"alice", "me"} {
		var marked int
		if err := l.db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM app_messages WHERE operator = ? AND (talk <> 0 OR topic <> 0 OR chat <> 1)`,
			operator).Scan(&marked); err != nil || marked != 0 {
			t.Errorf("%s: %d old rows are in a talk or a topic, %v", operator, marked, err)
		}
		// The unread count is the one the old rule gives.
		var want int
		if err := l.db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FILTER (WHERE group_key = '') + COUNT(DISTINCT NULLIF(group_key, '')) FROM app_messages m
			WHERE operator = ? AND id > (SELECT read_up_to FROM app_chats WHERE operator = m.operator) AND kind = 'message' AND sender = 'assistant' AND via = ''`,
			operator).Scan(&want); err != nil {
			t.Fatal(err)
		}
		if got := l.mustSnapshot(t, operator, 1).Chats[0].Unread; got != want || want == 0 {
			t.Errorf("%s: %d unread, want %d", operator, got, want)
		}
	}
	exec := func(query string) {
		t.Helper()
		if err := l.db.Tx(t.Context(), "test", func(tx *store.Tx) error {
			_, err := tx.ExecContext(t.Context(), query)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	exec(migrationSQL(t, "down"))
	same("down")
	if got := schema(t, path); !slices.Equal(got, oldSchema) {
		t.Errorf("schema after the way down\n%v\nwant\n%v", got, oldSchema)
	}
	exec(migrationSQL(t, "up"))
	same("up again")
	// And it goes on.
	if a := l.mustSend(t, "me", 900); a.ID != 80 {
		t.Errorf("the next row is %d", a.ID)
	}
}

// The way down from a log with topics leaves the Quick Chat whole.
func TestTopicsMigrationBack(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.topicsOn(t)
	talk := l.said(t, "hello")
	addFile(t, l, "f-one")
	addFile(t, l, "f-two")
	shared, only := fileRow("f-one"), fileRow("f-two")
	shared.Talk = talk
	l.mustInsert(t, "alice", shared)
	topic := l.sorted(t, talk, true)
	again := fileRow("f-one")
	only.Chat, again.Chat = topic, topic
	l.mustInsert(t, "alice", only, again)
	gone := l.mustTopic(t, 7, "Kitchen")
	l.mustInsert(t, "alice", Row{Chat: gone.ID, From: FromAssistant, Text: "a tap", Format: "plain"})
	l.mustDelete(t, gone.ID)
	if err := l.Write(t.Context(), "alice", func(tx *Tx) error { return tx.SetJob("job", Job{Source: "ios_client", Chat: topic}) }); err != nil {
		t.Fatal(err)
	}
	if _, err := l.MarkRead(t.Context(), "alice", topic, maxID); err != nil {
		t.Fatal(err)
	}
	rev := l.quick(t).Rev
	if _, err := l.db.Write().ExecContext(t.Context(), migrationSQL(t, "down")); err != nil {
		t.Fatal(err)
	}
	var rows, elsewhere, chats, chat, events, newRev int
	var one, two sql.NullInt64
	if err := l.db.Read().QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM app_messages), (SELECT COUNT(*) FROM app_messages WHERE chat <> 1),
		(SELECT COUNT(*) FROM app_chats), (SELECT chat FROM app_jobs), (SELECT COUNT(*) FROM app_events WHERE type = 'chat' OR type = 'read' AND ref <> 1),
		(SELECT rev FROM app_chats), (SELECT gone_at FROM app_files WHERE file = 'f-one'), (SELECT gone_at FROM app_files WHERE file = 'f-two')`).
		Scan(&rows, &elsewhere, &chats, &chat, &events, &newRev, &one, &two); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || elsewhere != 0 || chats != 1 || chat != 1 || events != 0 || newRev != int(rev)+1 || one.Valid || !two.Valid {
		t.Errorf("%d rows (%d elsewhere), %d chats, job in %d, %d events, rev %d after %d, files gone %v %v", rows, elsewhere, chats, chat, events, newRev, rev, one, two)
	}
	// Up again: an id of a topic never returns, and the cursor of the read event works.
	if _, err := l.db.Write().ExecContext(t.Context(), migrationSQL(t, "up")); err != nil {
		t.Fatal(err)
	}
	if c := l.mustTopic(t, 8, "Again"); c.ID != gone.ID+1 {
		t.Errorf("topic %d after %d", c.ID, gone.ID)
	}
	if cur, err := l.Cursor(t.Context(), "alice"); err != nil || !cur.WellFormed() {
		t.Errorf("cursor %q, %v", cur, err)
	}
}

func (l *Log) topicsOn(t *testing.T) {
	t.Helper()
	if err := l.BeginTalks(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
}

// said stores a finished message of the operator in the Quick Chat and returns
// its talk.
func (l *Log) said(t *testing.T, text string) int64 {
	t.Helper()
	var id int64
	if err := l.db.Read().QueryRowContext(t.Context(), `SELECT COALESCE(MAX(client_id), 1000) + 1 FROM app_sends`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	a, _, err := l.Accept(t.Context(), "alice", Send{ClientID: id, Chat: QuickChat, Written: l.now(), Text: text, Format: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Change(a.ID, func(r *Row) { r.State = StateDone }) })
	return l.mustRow(t, a.ID).Talk
}

func (l *Log) mustRow(t *testing.T, id int64) Row {
	t.Helper()
	r, err := l.Row(t.Context(), "alice", id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// sorted ends the open talk and sorts it.
func (l *Log) sorted(t *testing.T, talk int64, keep bool) (topic int64) {
	t.Helper()
	l.mustWrite(t, "alice", func(tx *Tx) error { return tx.EndTalk(talk) })
	l.mustWrite(t, "alice", func(tx *Tx) (err error) {
		topic, err = tx.SortTalk(talk, Sorting{Keep: keep, Title: fmt.Sprintf("Talk %d", talk), Why: "a test"})
		return err
	})
	return topic
}

func (l *Log) mustTopic(t *testing.T, client int64, title string) Chat {
	t.Helper()
	c, repeat, err := l.CreateTopic(t.Context(), "alice", client, title, 0, nil)
	if err != nil || repeat {
		t.Fatalf("repeat %v, %v", repeat, err)
	}
	return c
}

func (l *Log) mustDelete(t *testing.T, id int64) {
	t.Helper()
	if err := l.DeleteTopic(t.Context(), "alice", id); err != nil {
		t.Fatal(err)
	}
}

func (l *Log) quick(t *testing.T) Chat { t.Helper(); return l.mustChat(t, QuickChat) }

func (l *Log) mustChat(t *testing.T, id int64) Chat {
	t.Helper()
	c, err := l.chatNow(t.Context(), "alice", id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (l *Log) inTalk(t *testing.T, talk int64, text string) Row {
	t.Helper()
	r := answer(text)
	r.Talk = talk
	return l.mustInsert(t, "alice", r)[0]
}

func (l *Log) allAfter(t *testing.T, c Cursor, limit int) Page {
	t.Helper()
	p, err := l.AfterFor(t.Context(), "alice", c, limit, Want{Inner: true, Topics: true})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTalks(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	if talk := l.said(t, "before anybody asked"); talk != 0 {
		t.Errorf("talk %d before topics", talk)
	}
	l.topicsOn(t)
	l.topicsOn(t)
	one := l.said(t, "one")
	if two := l.said(t, "two"); one != 2 || two != one {
		t.Errorf("talks %d and %d, want 2 twice", one, two)
	}
	l.mustWrite(t, "alice", func(tx *Tx) error {
		if _, err := tx.SortTalk(one, Sorting{Keep: true}); !errors.Is(err, ErrTalkState) {
			t.Errorf("sort of an open talk: %v", err)
		}
		return tx.EndTalk(one)
	})
	next := l.said(t, "a new talk")
	if next == one {
		t.Error("the ended talk goes on")
	}
	late := l.inTalk(t, one, "came late") // while it isn't sorted
	var topic int64
	l.mustWrite(t, "alice", func(tx *Tx) (err error) {
		topic, err = tx.SortTalk(one, Sorting{Keep: true, Title: "Lisbon"})
		return err
	})
	for _, fn := range []func(*Tx) error{
		func(tx *Tx) error { return tx.EndTalk(one) },
		func(tx *Tx) error { _, err := tx.SortTalk(one, Sorting{}); return err },
		func(tx *Tx) error { return tx.EndTalk(99) },
	} {
		if err := l.Write(t.Context(), "alice", fn); !errors.Is(err, ErrTalkState) {
			t.Errorf("a talk ended or sorted twice: %v", err)
		}
	}
	later := l.inTalk(t, one, "a reminder")
	if r := l.mustRow(t, late.ID); r.Topic != topic || r.Chat != QuickChat || r.Rev != 2 {
		t.Errorf("late row %+v", r)
	}
	if later.Topic != topic || later.Chat != QuickChat || later.Rev != 1 {
		t.Errorf("row after the sort %+v", later)
	}
	if r := l.mustRow(t, next); r.Topic != 0 || r.Talk != next {
		t.Errorf("row of the next talk %+v", r)
	}
	// The topic, its rows by id, then the read states.
	var got []string
	for _, e := range l.allAfter(t, Start, 100).Events {
		switch {
		case e.Topic != nil:
			got = append(got, fmt.Sprintf("chat %d", e.Topic.ID))
		case e.Message != nil:
			got = append(got, fmt.Sprintf("row %d %d", e.Message.ID, e.Message.Topic))
		case e.Read != nil:
			got = append(got, fmt.Sprintf("read %d", e.Read.ID))
		}
	}
	i := slices.Index(got, "chat 2")
	if want := []string{"chat 2", "row 2 2", "row 3 2", "row 5 2", "read 2", "row 6 2", "read 1", "read 2"}; i < 0 || !slices.Equal(got[i:], want) {
		t.Errorf("events %v, want them to end with %v", got, want)
	}
	// Before it, no row names it: the old events of those rows are left out.
	for _, s := range got[:max(i, 0)] {
		if strings.HasSuffix(s, " 2") && strings.HasPrefix(s, "row") {
			t.Errorf("%s comes before its topic: %v", s, got)
		}
	}
}

func TestGroupStaysTogether(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.topicsOn(t)
	topic := l.mustTopic(t, 1, "Kitchen").ID
	part := func(client, chat int64, key string, index int) (Row, error) {
		a, _, err := l.Accept(t.Context(), "alice", Send{ClientID: client, Chat: chat, Text: "x", Format: "plain", Group: Group{Key: key, Index: index, Size: 3}})
		if err != nil {
			return Row{}, err
		}
		l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Change(a.ID, func(r *Row) { r.State = StateDone }) })
		return l.mustRow(t, a.ID), nil
	}
	first, err := part(1, QuickChat, "one", 1)
	if err != nil || first.Talk != 1 || first.ID != 2 {
		t.Fatalf("%+v, %v", first, err)
	}
	if _, err := part(2, topic, "one", 0); !errors.Is(err, ErrGroupChat) {
		t.Errorf("a group in two chats: %v", err)
	}
	if r, err := part(3, topic, "two", 0); err != nil || r.Topic != topic || r.Talk != 0 {
		t.Errorf("a group in a topic: %+v, %v", r, err)
	}
	if _, err := part(4, QuickChat, "two", 1); !errors.Is(err, ErrGroupChat) {
		t.Errorf("a group in two chats: %v", err)
	}
	// A late row goes where the first went, also when another talk runs.
	own := l.sorted(t, first.Talk, true)
	l.said(t, "another talk")
	if r, err := part(5, QuickChat, "one", 0); err != nil || r.Talk != first.Talk || r.Topic != own {
		t.Errorf("late row %+v, %v", r, err)
	}
	l.mustDelete(t, own)
	if r, err := part(6, QuickChat, "one", 2); err != nil || r.Topic != 0 || r.Talk == 0 || r.Talk == first.Talk {
		t.Errorf("a row after its group's topic was deleted: %+v, %v", r, err)
	}
}

func TestReadInEitherPlace(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.topicsOn(t)
	talk := l.said(t, "hotels?")
	l.inTalk(t, talk, "one is by the river")
	topic := l.sorted(t, talk, true)
	want := func(what string, quick, own, total int) {
		t.Helper()
		s, err := l.TopicSnapshot(t.Context(), "alice", 10, 1)
		if err != nil {
			t.Fatal(err)
		}
		if q, o := s.Chats[0].Unread, s.Chats[1].Unread; q != quick || o != own || s.UnreadTotal != total {
			t.Errorf("%s: unread %d, %d, total %d; want %d, %d, %d", what, q, o, s.UnreadTotal, quick, own, total)
		}
	}
	want("sorted", 1, 1, 1)
	if _, err := l.MarkRead(t.Context(), "alice", QuickChat, 2); err != nil {
		t.Fatal(err)
	}
	want("read in the Quick Chat", 0, 0, 0)
	cur, err := l.Cursor(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	late := l.inTalk(t, talk, "a reminder")
	written := l.mustInsert(t, "alice", Row{Chat: topic, From: FromAssistant, Text: "in the topic", Format: "plain"})[0]
	want("a late answer and one in the topic", 1, 2, 2)
	if _, err := l.MarkRead(t.Context(), "alice", topic, late.ID); err != nil {
		t.Fatal(err)
	}
	want("the late answer read in the topic", 0, 1, 1)
	reads := map[int64]Chat{}
	for _, e := range l.allAfter(t, cur, 100).Events {
		if e.Read != nil {
			reads[e.Read.ID] = *e.Read
			if e.UnreadTotal != 1 {
				t.Errorf("total %d in an event", e.UnreadTotal)
			}
		}
	}
	if len(reads) != 2 || reads[QuickChat] != l.quick(t) || reads[topic] != l.mustChat(t, topic) {
		t.Errorf("read events %+v", reads)
	}
	// The Quick Chat's marker says nothing of what only the topic shows.
	l.inTalk(t, 0, "news")
	if _, err := l.MarkRead(t.Context(), "alice", QuickChat, maxID); err != nil {
		t.Fatal(err)
	}
	if c := l.quick(t); c.ReadUpTo != written.ID+1 {
		t.Errorf("marker %d", c.ReadUpTo)
	}
	want("everything in the Quick Chat read", 0, 1, 1)
}

func TestSmallThings(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.topicsOn(t)
	first := l.said(t, "lights off")
	small := l.sorted(t, first, false)
	second := l.said(t, "how far is it to Porto?")
	l.inTalk(t, second, "three hundred kilometres")
	if s := l.sorted(t, second, false); s != small {
		t.Fatalf("two topics for small things: %d and %d", small, s)
	}
	c := l.mustChat(t, small)
	if !c.Topic.Small || c.Topic.Title != "Small things" || c.Topic.NamedBy != NamedByServer || c.Unread != 1 {
		t.Errorf("small things: %+v", c)
	}
	yes, name := true, "Bits"
	if _, err := l.ChangeTopic(t.Context(), "alice", small, &name, &yes); err != nil {
		t.Fatal(err)
	}
	third := l.said(t, "thanks")
	l.sorted(t, third, false)
	if c := l.mustChat(t, small); !c.Topic.Archived || c.Topic.Title != "Bits" {
		t.Errorf("a small talk changed the archived topic: %+v", c)
	}
	if _, err := l.MarkRead(t.Context(), "alice", small, maxID); err != nil {
		t.Fatal(err)
	}
	// The second talk gets its own topic, and stays read.
	if _, _, err := l.CreateTopic(t.Context(), "alice", 5, "", 99, nil); !errors.Is(err, ErrNotSmall) {
		t.Errorf("no such row: %v", err)
	}
	own, repeat, err := l.CreateTopic(t.Context(), "alice", 5, "", second, nil)
	if err != nil || repeat || own.Topic.Title != fmt.Sprintf("Talk %d", second) || own.Topic.NamedBy != NamedByServer || own.Unread != 0 {
		t.Errorf("own topic %+v, %v, %v", own, repeat, err)
	}
	if again, repeat, err := l.CreateTopic(t.Context(), "alice", 5, "", second, nil); err != nil || !repeat || again != own {
		t.Errorf("repeat %+v, %v, %v", again, repeat, err)
	}
	if _, _, err := l.CreateTopic(t.Context(), "alice", 6, "", second, nil); !errors.Is(err, ErrNotSmall) {
		t.Errorf("the talk has its own topic already: %v", err)
	}
	// What comes later goes along, and counts.
	if r := l.inTalk(t, second, "and three hours by train"); r.Topic != own.ID || l.mustChat(t, own.ID).Unread != 1 {
		t.Errorf("late row %+v", r)
	}
	// Late words bring it back; deleted, the next small talk makes a new one.
	l.inTalk(t, first, "the lights are off")
	if l.mustChat(t, small).Topic.Archived {
		t.Error("a late answer doesn't bring the topic back")
	}
	l.mustDelete(t, small)
	if s := l.sorted(t, l.said(t, "hi"), false); s <= own.ID || l.mustChat(t, s).Topic.Title != "Small things" {
		t.Errorf("new small things: %d", s)
	}
}

func TestTopicLimits(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.topics, l.topicsAll = 2, 4
	l.topicsOn(t)
	archived := func() (out []int64) {
		t.Helper()
		s, err := l.TopicSnapshot(t.Context(), "alice", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range s.Chats {
			if c.Topic.Archived {
				out = append(out, c.ID)
			}
		}
		return out
	}
	one, two := l.mustTopic(t, 1, "one").ID, l.mustTopic(t, 2, "two").ID
	l.mustInsert(t, "alice", Row{Chat: one, From: FromAssistant, Text: "touched", Format: "plain"})
	three := l.mustTopic(t, 3, "three").ID
	if got := archived(); !slices.Equal(got, []int64{two}) {
		t.Errorf("archived %v, want the one left alone: %d", got, two)
	}
	// A message brings it back, and the one alone for longest goes.
	cur, _ := l.Cursor(t.Context(), "alice")
	l.mustInsert(t, "alice", Row{Chat: two, From: FromAssistant, Text: "back", Format: "plain"})
	if got := archived(); !slices.Equal(got, []int64{one}) {
		t.Errorf("archived %v, want %d", got, one)
	}
	if e := l.allAfter(t, cur, 100).Events; len(e) < 3 || e[0].Topic == nil || e[0].Topic.ID != two || e[0].Topic.Topic.Archived {
		t.Errorf("the topic isn't told of before its row: %+v", e)
	}
	no := false
	if _, err := l.ChangeTopic(t.Context(), "alice", one, nil, &no); err != nil {
		t.Fatal(err)
	}
	if got := archived(); !slices.Equal(got, []int64{three}) {
		t.Errorf("archived %v, want %d", got, three)
	}
	l.mustTopic(t, 4, "four")
	if _, _, err := l.CreateTopic(t.Context(), "alice", 5, "five", 0, nil); !errors.Is(err, ErrTooManyTopics) {
		t.Errorf("one too many: %v", err)
	}
	// A talk still has a place.
	s := l.sorted(t, l.said(t, "a plan"), true)
	if !l.mustChat(t, s).Topic.Small {
		t.Error("a talk without room isn't among the small things")
	}
	if k, err := l.Talks(t.Context(), "alice", 1); err != nil || len(k) != 1 || k[0].Keep || k[0].Why != "No room for another topic. a test" {
		t.Errorf("the talk without room says %+v, %v", k, err)
	}
	l.mustDelete(t, one)
	l.mustDelete(t, three)
	if c := l.mustTopic(t, 5, "five"); c.ID != s+1 {
		t.Errorf("topic %d, want an id that was never given", c.ID)
	}
}

func TestChangeTopic(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	c := l.mustTopic(t, 1, "Kitchen")
	same, no := "Kitchen", false
	cur, _ := l.Cursor(t.Context(), "alice")
	if got, err := l.ChangeTopic(t.Context(), "alice", c.ID, &same, &no); err != nil || got != c {
		t.Errorf("no change: %+v, %v", got, err)
	}
	if now, _ := l.Cursor(t.Context(), "alice"); now != cur {
		t.Error("no change gives an event")
	}
	name, yes := "New kitchen", true
	if got, err := l.ChangeTopic(t.Context(), "alice", c.ID, &name, &yes); err != nil || got.Topic.Rev != 2 || got.Topic.Title != name || !got.Topic.Archived {
		t.Errorf("changed: %+v, %v", got, err)
	}
	for _, id := range []int64{QuickChat, 99} {
		want := ErrNoChat
		if id == QuickChat {
			want = ErrNotTopic
		}
		if _, err := l.ChangeTopic(t.Context(), "alice", id, &name, nil); !errors.Is(err, want) {
			t.Errorf("change of %d: %v", id, err)
		}
		if err := l.DeleteTopic(t.Context(), "alice", id); !errors.Is(err, want) {
			t.Errorf("delete of %d: %v", id, err)
		}
	}
	if _, err := l.ChangeTopic(t.Context(), "bob", c.ID, &name, nil); !errors.Is(err, ErrNoChat) {
		t.Errorf("another operator's topic: %v", err)
	}
	if err := l.DeleteTopic(t.Context(), "bob", c.ID); !errors.Is(err, ErrNoChat) {
		t.Errorf("another operator's topic: %v", err)
	}
}

// A deleted topic is gone from both places at once, also when its rows can't be
// removed yet, and nothing of it comes back.
func TestDeleteTopic(t *testing.T) {
	t.Parallel()
	c := newClock()
	path := filepath.Join(t.TempDir(), "wisp.db")
	l := openLog(t, path, c.now)
	l.purge = 2
	l.topicsOn(t)
	addFile(t, l, "f-one")
	addFile(t, l, "f-two")
	addFile(t, l, "f-three")
	talk := l.said(t, "a plan")
	shared, only, twice := fileRow("f-one"), fileRow("f-two"), fileRow("f-three")
	shared.Talk, only.Talk, twice.Talk = talk, talk, talk
	shared.Turn, shared.N, shared.Part, shared.Re = "turn-1", 1, 1, "app-1"
	l.mustInsert(t, "alice", shared, only, twice, twice)
	l.mustInsert(t, "alice", fileRow("f-one")) // in the Quick Chat, of no talk
	topic := l.sorted(t, talk, true)
	waiting, _, err := l.Accept(t.Context(), "alice", Send{ClientID: 1, Chat: topic, Text: "and now?", Format: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.DeleteTopic(t.Context(), "alice", topic); !errors.Is(err, ErrChatBusy) {
		t.Fatalf("delete with a queued message: %v", err)
	}
	l.mustWrite(t, "alice", func(tx *Tx) error {
		if err := tx.SetJob("asked in the talk", Job{Source: "ios_client", Chat: QuickChat, Talk: talk}); err != nil {
			return err
		}
		if err := tx.SetJob("asked in the topic", Job{Source: "ios_client", Chat: topic}); err != nil {
			return err
		}
		return tx.Change(waiting.ID, func(r *Row) { r.State = StateFailed })
	})
	l.mustDelete(t, topic)

	gone := func(when string) {
		t.Helper()
		for _, inner := range []bool{false, true} {
			if rows, _, err := l.history(t.Context(), "alice", QuickChat, 0, 100, inner); err != nil || len(rows) != 1 || rows[0].ID != 6 {
				t.Errorf("%s: the Quick Chat has %v, %v", when, ids(rows), err)
			}
		}
		if _, _, err := l.History(t.Context(), "alice", topic, 0, 10); !errors.Is(err, ErrNoChat) {
			t.Errorf("%s: history: %v", when, err)
		}
		if _, err := l.MarkRead(t.Context(), "alice", topic, 1); !errors.Is(err, ErrNoChat) {
			t.Errorf("%s: read: %v", when, err)
		}
		if s, err := l.TopicSnapshot(t.Context(), "alice", 10, 1); err != nil || len(s.Chats) != 1 || s.UnreadTotal != 1 {
			t.Errorf("%s: snapshot %+v, %v", when, s, err)
		}
		if _, err := l.Row(t.Context(), "alice", 2); !errors.Is(err, ErrNoRow) {
			t.Errorf("%s: a row: %v", when, err)
		}
		// A start asks this before it stores a delivery again.
		if has, err := l.HasDelivery(t.Context(), "alice", "turn-1", 1); err != nil || !has {
			t.Errorf("%s: the delivery would be stored again: %v", when, err)
		}
		told := map[int64]bool{}
		for _, e := range l.allAfter(t, Start, 1000).Events {
			if e.Gone != 0 {
				if told[e.Gone] {
					t.Errorf("%s: row %d is told gone twice in a page", when, e.Gone)
				}
				told[e.Gone] = true
			}
		}
		if got := slices.Sorted(maps.Keys(told)); !slices.Equal(got, []int64{1, 2, 3, 4, 5, waiting.ID}) {
			t.Errorf("%s: told gone: %v", when, got)
		}
		for _, job := range []string{"asked in the talk", "asked in the topic"} {
			if j, err := l.Job(t.Context(), "alice", job); err != nil || j.Chat != QuickChat || j.Talk != 0 {
				t.Errorf("%s: the job %s is at home in %+v, %v", when, job, j, err)
			}
		}
	}
	gone("marked")
	l.mustDelete(t, topic) // a repeat
	killed := errors.New("killed")
	l.afterBatch = func() error { return killed }
	if r, err := l.PurgeOf(t.Context(), "alice"); !errors.Is(err, killed) || r.Rows != 2 {
		t.Fatalf("first batch: %+v, %v", r, err)
	}
	gone("after a batch")

	l = openLog(t, path, c.now) // a restart
	l.purge = 2
	removed, err := l.Purge(t.Context())
	if err != nil || len(removed) != 1 || removed[0].Rows != 4 {
		t.Fatalf("purge: %+v, %v", removed, err)
	}
	gone("purged")
	for id, want := range map[string]bool{"f-one": false, "f-two": true, "f-three": true} {
		if mustFile(t, l, id).Gone() != want {
			t.Errorf("%s gone: %v", id, !want)
		}
	}
	var left int
	if err := l.db.Read().QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM app_messages) + (SELECT COUNT(*) FROM app_talks)
		+ (SELECT COUNT(*) FROM app_chats WHERE id = ? AND title <> '')`, topic).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d left of it and the one row, %v", left, err)
	}
	if removed, err := l.Purge(t.Context()); err != nil || removed != nil {
		t.Errorf("nothing left, but %+v, %v", removed, err)
	}
	c.add(droppedFor + time.Second)
	if _, err := l.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if has, err := l.HasDelivery(t.Context(), "alice", "turn-1", 1); err != nil || has {
		t.Errorf("the note of the delivery is kept: %v", err)
	}
	if next := l.mustTopic(t, 9, "next"); next.ID != topic+1 {
		t.Errorf("topic %d after %d", next.ID, topic)
	}
}

// Rows of a deleted topic that wait don't hold up retention, and a topic goes
// with its last row.
func TestRetentionWithTopics(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	l.topicsOn(t)
	deleted := l.sorted(t, l.said(t, "first"), true)
	kept := l.sorted(t, l.said(t, "second"), true)
	old := l.sorted(t, l.said(t, "third"), true)
	unused := l.mustTopic(t, 1, "unused")
	l.mustDelete(t, deleted)
	c.add(time.Hour)
	l.mustInsert(t, "alice", Row{Chat: kept, From: FromAssistant, Text: "young", Format: "plain"})
	cur, _ := l.Cursor(t.Context(), "alice")
	if r := mustRemove(t, l, c.now().Add(-time.Minute)); len(r) != 1 || r[0].Rows != 3 {
		t.Fatalf("removed %+v", r)
	}
	s, err := l.TopicSnapshot(t.Context(), "alice", 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	var have []int64
	for _, ch := range s.Chats {
		have = append(have, ch.ID)
	}
	if !slices.Equal(have, []int64{QuickChat, kept, unused.ID}) {
		t.Errorf("chats %v", have)
	}
	e := l.allAfter(t, cur, 100).Events
	if len(e) < 2 || e[0].UpTo != 3 || e[1].Topic == nil || e[1].Topic.ID != old || !e[1].Topic.Topic.Deleted {
		t.Errorf("events %+v", e)
	}
}

// A topic asked for by nobody changes nothing for who doesn't ask.
func TestStreamWithoutTopics(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.topicsOn(t)
	talk := l.said(t, "hello")
	topic := l.sorted(t, talk, true)
	l.mustInsert(t, "alice", Row{Chat: topic, From: FromAssistant, Text: "only there", Format: "plain"})
	l.mustInner(t, "alice", Row{Chat: topic, Kind: KindTask, From: FromFront}, Inner{Task: &InnerTask{}})
	other := l.mustTopic(t, 3, "other")
	l.mustDelete(t, other.ID)
	for _, want := range []Want{{}, {Inner: true}} {
		p, err := l.AfterFor(t.Context(), "alice", Start, 1000, want)
		if err != nil {
			t.Fatal(err)
		}
		row := 0
		for _, e := range p.Events {
			switch {
			case e.Topic != nil, e.Gone != 0, e.Message != nil && e.Message.Chat != QuickChat, e.Read != nil && e.Read.ID != QuickChat:
				t.Errorf("%+v: %+v", want, e)
			case e.Message != nil:
				row = int(e.Message.Rev)
			}
		}
		if now, _ := l.Cursor(t.Context(), "alice"); row != 3 || p.Next != now {
			t.Errorf("rev %d, next %s, newest %s", row, p.Next, now)
		}
	}
	if s := l.mustSnapshot(t, "alice", 10); len(s.Chats) != 1 || len(s.Chats[0].Rows) != 1 {
		t.Errorf("snapshot %+v", s)
	}
}

// What was deleted with its topic is nobody's home, before it is removed too.
func TestDeletedRowsAreNotFound(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.topicsOn(t)
	ctx := t.Context()
	a, _, err := l.Accept(ctx, "alice", Send{ClientID: 1, Chat: QuickChat, Written: l.now(), Text: "plan", Format: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	ref := "app-1"
	l.mustWrite(t, "alice", func(tx *Tx) error {
		return tx.Change(a.ID, func(r *Row) { r.State, r.Ref = StateDone, ref })
	})
	l.mustInner(t, "alice", Row{Chat: QuickChat, Kind: KindWorker, From: FromBrain, Ref: "w1", Talk: l.mustRow(t, a.ID).Talk}, Inner{Worker: &InnerWorker{ID: "w1"}})
	l.mustDelete(t, l.sorted(t, l.mustRow(t, a.ID).Talk, true))

	if r, err := l.ByRef(ctx, "alice", ref); !errors.Is(err, ErrNoRow) {
		t.Errorf("ByRef: row %d in chat %d, %v", r.ID, r.Chat, err)
	}
	if rows, err := l.AllByRef(ctx, "alice", ref); err != nil || len(rows) != 0 {
		t.Errorf("AllByRef: %v, %v", rows, err)
	}
	l.mustWrite(t, "alice", func(tx *Tx) error {
		if r, err := tx.Asked(ref); !errors.Is(err, ErrNoRow) {
			t.Errorf("Asked: row %d in chat %d, %v", r.ID, r.Chat, err)
		}
		// It was made all the same, and isn't made again.
		if _, err := tx.InnerByRef(KindWorker, "w1"); err != nil {
			t.Errorf("InnerByRef: %v", err)
		}
		return nil
	})
	if yes, err := l.HasInner(ctx, "alice", KindWorker, "w1"); err != nil || yes {
		t.Errorf("HasInner: %v, %v", yes, err)
	}
}

// A late row of a group whose talk was deleted gets a new id, which the talk
// it begins uses up.
func TestLateRowOfADeletedTalk(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.topicsOn(t)
	ctx := t.Context()
	group := func(client int64, index int) (Accepted, error) {
		a, _, err := l.Accept(ctx, "alice", Send{ClientID: client, Chat: QuickChat, Written: l.now(), Text: "photo", Format: "plain",
			Group: Group{Key: "g", Index: index, Size: 3}})
		return a, err
	}
	first, err := group(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Change(first.ID, func(r *Row) { r.State = StateDone }) })
	l.mustDelete(t, l.sorted(t, l.mustRow(t, first.ID).Talk, true))
	second, err := group(2, 1)
	if err != nil {
		t.Fatal(err)
	}
	talk := l.mustRow(t, second.ID).Talk
	if second.ID < first.ID+3 || talk != second.ID {
		t.Errorf("row %d in the talk %d, the group's ids end at %d", second.ID, talk, first.ID+2)
	}
	// Sorted before anything else is stored: the next send begins another talk.
	l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Change(second.ID, func(r *Row) { r.State = StateDone }) })
	l.sorted(t, talk, true)
	if next := l.said(t, "and then"); next <= talk {
		t.Errorf("talk %d after %d", next, talk)
	}
}

// topicPhone is an app's copy with topics, kept by the rules of the contract.
type topicPhone struct {
	cursor Cursor
	rows   map[int64]Row
	chats  map[int64]Chat
	total  int

	// What it needs for what arrives late: the highest up_to it was told, the
	// ids that were deleted, and how often it took a snapshot and was told of
	// something deleted, a snapshot counted too.
	removed         int64
	deleted         map[int64]bool
	snapshots, lost int
}

func (p *topicPhone) clone() *topicPhone {
	c := *p
	c.rows, c.chats, c.deleted = maps.Clone(p.rows), maps.Clone(p.chats), maps.Clone(p.deleted)
	return &c
}

// page takes in a page of history that was asked for when lost was at.
func (p *topicPhone) page(rows []Row, at int) {
	if p.lost != at {
		return // something was deleted, or a snapshot taken, since
	}
	for _, r := range rows {
		if r.ID > p.removed && r.Rev > p.rows[r.ID].Rev {
			p.rows[r.ID] = r
		}
	}
}

// answer takes in the answer to a request that was made when snapshots was at.
func (p *topicPhone) answer(a Chat, at int) {
	if p.snapshots != at || p.deleted[a.ID] {
		return
	}
	c, known := p.chats[a.ID]
	if !known {
		p.chats[a.ID] = a
		return
	}
	if a.Topic.Rev > c.Topic.Rev {
		c.Topic = a.Topic
	}
	if a.Rev > c.Rev {
		c.Rev, c.ReadState = a.Rev, a.ReadState
	}
	p.chats[a.ID] = c
}

func (p *topicPhone) take(t *testing.T, e Event) {
	t.Helper()
	switch {
	case e.Message != nil:
		r := *e.Message
		if r.Rev > p.rows[r.ID].Rev {
			if _, known := p.chats[r.Topic]; r.Topic != 0 && !known {
				t.Fatalf("row %d (chat %d) names the topic %d before its event, at %s", r.ID, r.Chat, r.Topic, e.Cursor)
			}
			p.rows[r.ID] = r
		}
	case e.Read != nil:
		c, known := p.chats[e.Read.ID]
		if !known {
			t.Fatalf("read state of the unknown chat %d", e.Read.ID)
		}
		if e.Read.Rev > c.Rev || c.ID == QuickChat && c.Rev == 0 {
			topic := c.Topic
			c = *e.Read
			c.Topic = topic
			p.chats[c.ID] = c
		}
		p.total = e.UnreadTotal
	case e.Topic != nil && e.Topic.Topic.Deleted:
		delete(p.chats, e.Topic.ID)
		p.deleted[e.Topic.ID] = true
		p.lost++
		maps.DeleteFunc(p.rows, func(_ int64, r Row) bool { return r.Topic == e.Topic.ID })
		p.total = e.UnreadTotal
	case e.Topic != nil:
		c, known := p.chats[e.Topic.ID]
		if !known {
			c = Chat{ID: e.Topic.ID, Kind: ChatTopic, Rev: 1}
		}
		if e.Topic.Topic.Rev > c.Topic.Rev {
			c.Topic = e.Topic.Topic
		}
		p.chats[c.ID] = c
		p.total = e.UnreadTotal
	case e.Gone != 0:
		delete(p.rows, e.Gone)
		p.lost++
	default:
		p.removed = max(p.removed, e.UpTo)
		maps.DeleteFunc(p.rows, func(id int64, _ Row) bool { return id <= e.UpTo })
	}
	p.cursor = e.Cursor
}

// renew is what the contract asks for after an expired cursor, with history read
// to its end.
func (p *topicPhone) renew(t *testing.T, l *Log) {
	t.Helper()
	s, err := l.TopicSnapshot(t.Context(), "alice", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	p.cursor, p.total, p.chats = s.Cursor, s.UnreadTotal, map[int64]Chat{}
	p.snapshots++
	p.lost++
	p.removed = max(p.removed, s.RemovedUpTo)
	for _, c := range s.Chats {
		p.chats[c.ID] = c.Chat
	}
	maps.DeleteFunc(p.rows, func(id int64, r Row) bool {
		_, known := p.chats[r.Topic]
		return id <= s.RemovedUpTo || r.Topic != 0 && !known
	})
	confirmed := map[int64]bool{}
	cover := func(chat, before int64, rows []Row, more, inner bool) {
		for _, r := range rows {
			confirmed[r.ID] = true
			if r.Rev > p.rows[r.ID].Rev {
				p.rows[r.ID] = r
			}
		}
		var from int64
		switch {
		case more && len(rows) == 0:
			return
		case more:
			from = rows[0].ID
		}
		maps.DeleteFunc(p.rows, func(id int64, r Row) bool {
			shown := r.Topic == chat || chat == QuickChat && r.Chat == QuickChat
			return shown && !confirmed[id] && id >= from && id < before && (inner || r.Kind == KindMessage)
		})
	}
	for _, c := range s.Chats {
		cover(c.ID, maxID+1, c.Rows, c.HasMore, false)
	}
	for _, c := range s.Chats {
		for before, more := int64(maxID+1), true; more; {
			var rows []Row
			if rows, more, err = l.AllHistory(t.Context(), "alice", c.ID, before, 7); err != nil {
				t.Fatal(err)
			}
			cover(c.ID, before, rows, more, true)
			if more {
				before = rows[0].ID
			}
		}
	}
}

// catchUp follows the stream; an expired cursor leads to a new snapshot.
func (p *topicPhone) catchUp(t *testing.T, l *Log, limit int, seen func()) {
	t.Helper()
	for {
		page, err := l.AfterFor(t.Context(), "alice", p.cursor, limit, Want{Inner: true, Topics: true})
		if errors.Is(err, ErrCursorExpired) {
			p.renew(t, l)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Events {
			p.take(t, e)
			if seen != nil {
				seen()
			}
		}
		p.cursor = page.Next
		if !page.More {
			return
		}
	}
}

func (p *topicPhone) differs(o *topicPhone) string {
	switch {
	case p.cursor != o.cursor:
		return fmt.Sprintf("cursor %s, want %s", p.cursor, o.cursor)
	case p.total != o.total:
		return fmt.Sprintf("total %d, want %d", p.total, o.total)
	case !maps.Equal(p.chats, o.chats):
		return fmt.Sprintf("chats %+v, want %+v", p.chats, o.chats)
	case !maps.Equal(p.rows, o.rows):
		return fmt.Sprintf("rows %v, want %v", slices.Sorted(maps.Keys(p.rows)), slices.Sorted(maps.Keys(o.rows)))
	}
	return ""
}

// serverState is a new snapshot with every page of history.
func serverState(t *testing.T, l *Log) *topicPhone {
	t.Helper()
	s, err := l.TopicSnapshot(t.Context(), "alice", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	p := &topicPhone{cursor: s.Cursor, rows: map[int64]Row{}, deleted: map[int64]bool{}, chats: map[int64]Chat{}, total: s.UnreadTotal}
	for _, c := range s.Chats {
		p.chats[c.ID] = c.Chat
		for before := int64(0); ; {
			rows, more, err := l.AllHistory(t.Context(), "alice", c.ID, before, 7)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				p.rows[r.ID] = r
			}
			if !more {
				break
			}
			before = rows[0].ID
		}
	}
	return p
}

// recount counts the unread messages of each place by the rule in words.
func recount(t *testing.T, l *Log) (unread map[int64]int, total int) {
	t.Helper()
	markers := map[int64]int64{}
	chats, err := l.db.Read().QueryContext(t.Context(), `SELECT id, read_up_to FROM app_chats WHERE operator = 'alice' AND deleted_at IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer chats.Close()
	unread = map[int64]int{}
	for chats.Next() {
		var id, to int64
		if err := chats.Scan(&id, &to); err != nil {
			t.Fatal(err)
		}
		markers[id], unread[id] = to, 0
	}
	if err := chats.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err := l.db.Read().QueryContext(t.Context(), `SELECT id, chat, topic, group_key FROM app_messages
		WHERE operator = 'alice' AND kind = 'message' AND sender = 'assistant' AND via = '' AND chat <> 0`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type counted struct {
		chat  int64
		group string
	}
	seen := map[counted]bool{}
	for rows.Next() {
		var id, chat, topic int64
		var group string
		if err := rows.Scan(&id, &chat, &topic, &group); err != nil {
			t.Fatal(err)
		}
		places := []int64{chat}
		if topic != 0 && topic != chat {
			places = append(places, topic)
		}
		read := false
		for _, p := range places {
			read = read || id <= markers[p]
		}
		if read {
			continue
		}
		for _, p := range append(places, -1) {
			if group != "" {
				if seen[counted{p, group}] {
					continue
				}
				seen[counted{p, group}] = true
			}
			if p == -1 {
				total++
			} else {
				unread[p]++
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return unread, total
}

// slowPhone is a phone whose requests are answered late.
type slowPhone struct {
	*topicPhone
	wait int      // one in this many of what is waited for arrives at each step
	keep bool     // its cursor never expires
	late []func() // what was asked for and hasn't arrived
}

func (p *slowPhone) askPage(t *testing.T, l *Log, r *rand.Rand) {
	t.Helper()
	ids := slices.Sorted(maps.Keys(p.chats))
	rows, _, err := l.AllHistory(t.Context(), "alice", ids[r.Intn(len(ids))], int64(r.Intn(2)*r.Intn(200)), 7)
	if errors.Is(err, ErrNoChat) {
		return // deleted, and the phone doesn't know yet
	}
	if err != nil {
		t.Fatal(err)
	}
	at := p.lost
	p.late = append(p.late, func() { p.page(rows, at) })
}

// arrive takes in some of what was asked for, or all of it.
func (p *slowPhone) arrive(r *rand.Rand, all bool) {
	kept := p.late[:0]
	for _, f := range p.late {
		if all || r.Intn(p.wait) == 0 {
			f()
		} else {
			kept = append(kept, f)
		}
	}
	p.late = kept
}

// Random messages, sorts, moves, reads, archives, deletes and removals. After
// each, the counts are what a recount says. A phone that left after any event,
// however it catches up, has what the server has; so has one that lags behind,
// loses its cursor, and gets pages of history and answers late.
func TestTopicsAtRandom(t *testing.T) {
	t.Parallel()
	seeds := []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	if raceEnabled {
		// Each seed is slow under race. Between them these catch a phone that
		// keeps a stale page, after an event or after a new snapshot, one that
		// takes an answer from before a snapshot (only 6 does), and one that
		// takes an answer about a deleted topic.
		seeds = []int64{6, 9, 10}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			topicsAtRandom(t, rand.New(rand.NewSource(seed))) //nolint:gosec // repeats exactly
		})
	}
}

func topicsAtRandom(t *testing.T, r *rand.Rand) {
	l, c := newLog(t)
	l.topics, l.topicsAll, l.purge = 3, 6, 2
	l.topicsOn(t)
	ctx := t.Context()
	client := int64(1)
	var talks []int64
	stayed := &topicPhone{cursor: Start, rows: map[int64]Row{}, deleted: map[int64]bool{}, chats: map[int64]Chat{QuickChat: {ID: QuickChat, Kind: ChatQuick, Rev: 1}}}
	left := []*topicPhone{stayed.clone()}
	did := map[string]int{}
	var slow []*slowPhone
	for i := range 4 {
		slow = append(slow, &slowPhone{topicPhone: stayed.clone(), wait: 5 << (i / 2), keep: i%2 == 1})
	}
	var answered []Chat
	anyTopic := func() int64 { // 0: none
		s, err := l.TopicSnapshot(ctx, "alice", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(s.Chats) == 1 {
			return 0
		}
		return s.Chats[1+r.Intn(len(s.Chats)-1)].ID
	}
	ok := func(err error, allowed ...error) bool {
		t.Helper()
		if err != nil && !slices.ContainsFunc(allowed, func(a error) bool { return errors.Is(err, a) }) {
			t.Fatal(err)
		}
		return err == nil
	}
	steps := []struct {
		name string
		run  func() bool
	}{
		{"say", func() bool {
			chat := int64(QuickChat)
			if topic := anyTopic(); topic != 0 && r.Intn(3) == 0 {
				chat = topic
			}
			s := Send{ClientID: client, Chat: chat, Text: "said", Format: "plain"}
			if r.Intn(4) == 0 {
				s.Group = Group{Key: fmt.Sprintf("group-%d", client), Index: r.Intn(2), Size: 2}
			}
			client++
			a, _, err := l.Accept(ctx, "alice", s)
			ok(err)
			if talk := l.mustRow(t, a.ID).Talk; talk != 0 && !slices.Contains(talks, talk) {
				talks = append(talks, talk)
			}
			return true
		}},
		{"answer", func() bool {
			a := answer("answered")
			if topic := anyTopic(); topic != 0 && r.Intn(3) == 0 {
				a.Chat = topic
			} else if len(talks) > 0 && r.Intn(5) > 0 {
				a.Talk = talks[len(talks)-1-r.Intn(min(4, len(talks)))]
			}
			rows := []Row{a}
			if r.Intn(4) == 0 {
				rows = []Row{a, a}
				for i := range rows {
					rows[i].Group = Group{Key: fmt.Sprintf("files-%d-%d", client, r.Int()), Index: i, Size: 2}
				}
				rows[1].Group.Key = rows[0].Group.Key
			}
			l.mustInsert(t, "alice", rows...)
			return true
		}},
		{"work", func() bool {
			row := Row{Kind: KindTask, Chat: QuickChat, From: FromFront}
			if len(talks) > 0 {
				row.Talk = talks[len(talks)-1]
			}
			l.mustInner(t, "alice", row, Inner{Task: &InnerTask{New: true}})
			return true
		}},
		{"elsewhere", func() bool {
			a := answer("on another channel")
			a.Via = "telegram"
			l.mustInsert(t, "alice", a)
			return true
		}},
		{"finish", func() bool {
			open, err := l.Open(ctx, "alice")
			if ok(err); len(open) == 0 {
				return false
			}
			row := open[r.Intn(len(open))]
			l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Change(row.ID, func(r *Row) { r.State = StateDone }) })
			return true
		}},
		{"end", func() bool {
			return ok(l.Write(ctx, "alice", func(tx *Tx) error {
				k, err := tx.OpenTalk()
				if err != nil {
					return err
				}
				return tx.EndTalk(k.ID)
			}), ErrNoRow)
		}},
		{"sort", func() bool {
			if len(talks) == 0 {
				return false
			}
			talk := talks[r.Intn(len(talks))]
			return ok(l.Write(ctx, "alice", func(tx *Tx) error {
				_, err := tx.SortTalk(talk, Sorting{Keep: r.Intn(2) == 0, Title: "a talk"})
				return err
			}), ErrTalkState)
		}},
		{"move", func() bool {
			if len(talks) == 0 {
				return false
			}
			client++
			a, _, err := l.CreateTopic(ctx, "alice", client, "", talks[r.Intn(len(talks))], nil)
			if !ok(err, ErrNotSmall, ErrTooManyTopics) {
				return false
			}
			answered = append(answered, a)
			return true
		}},
		{"new", func() bool {
			client++
			a, _, err := l.CreateTopic(ctx, "alice", client, "by hand", 0, nil)
			if !ok(err, ErrTooManyTopics) {
				return false
			}
			answered = append(answered, a)
			return true
		}},
		{"read", func() bool {
			chat := int64(QuickChat)
			if topic := anyTopic(); topic != 0 && r.Intn(2) == 0 {
				chat = topic
			}
			rows, _, err := l.History(ctx, "alice", chat, 0, 6)
			ok(err)
			if len(rows) == 0 {
				return false
			}
			a, err := l.MarkRead(ctx, "alice", chat, rows[r.Intn(len(rows))].ID)
			answered = append(answered, a)
			return ok(err)
		}},
		{"change", func() bool {
			topic := anyTopic()
			if topic == 0 {
				return false
			}
			archive := r.Intn(2) == 0
			name := fmt.Sprintf("name %d", r.Intn(3))
			a, err := l.ChangeTopic(ctx, "alice", topic, &name, &archive)
			answered = append(answered, a)
			return ok(err)
		}},
		{"delete", func() bool {
			topic := anyTopic()
			return topic != 0 && ok(l.DeleteTopic(ctx, "alice", topic), ErrChatBusy)
		}},
		{"purge", func() bool {
			killed := errors.New("killed")
			l.afterBatch = nil
			if r.Intn(2) == 0 {
				l.afterBatch = func() error { return killed }
			}
			_, err := l.PurgeOf(ctx, "alice")
			ok(err, killed)
			return true
		}},
		{"retention", func() bool {
			if r.Intn(4) > 0 {
				return false
			}
			return len(mustRemove(t, l, c.now().Add(-25*time.Minute))) > 0
		}},
	}
	for range 110 {
		c.add(time.Minute)
		s := steps[r.Intn(len(steps))]
		if r.Intn(3) == 0 {
			s = steps[r.Intn(5)] // more talk than the rest
		}
		for _, p := range slow {
			p.askPage(t, l, r)
		}
		answered = answered[:0]
		if !s.run() {
			continue
		}
		did[s.name]++
		for _, p := range slow {
			// The request was made before what it did.
			for _, a := range answered {
				asked := p.snapshots
				p.late = append(p.late, func() { p.answer(a, asked) })
			}
			// A cursor that expires just after a delete tells nothing of it.
			switch n := r.Intn(8); {
			case n == 0:
				p.catchUp(t, l, 100, nil)
			case !p.keep && (n == 1 || n < 5 && s.name == "delete"):
				p.renew(t, l) // its cursor expired
			}
			p.arrive(r, false)
		}
		stayed.catchUp(t, l, 100, func() {
			if r.Intn(10) == 0 {
				left = append(left, stayed.clone())
			}
		})
		want := serverState(t, l)
		if d := stayed.differs(want); d != "" {
			t.Fatalf("after %s the phone that stayed has other %s", s.name, d)
		}
		unread, total := recount(t, l)
		got := map[int64]int{}
		for id, chat := range want.chats {
			got[id] = chat.Unread
		}
		if !maps.Equal(got, unread) || want.total != total {
			t.Fatalf("after %s: unread %v, total %d; a recount says %v, %d", s.name, got, want.total, unread, total)
		}
		if r.Intn(20) == 0 { // a phone that starts with a snapshot now
			left = append(left, want.clone())
		}
	}
	want := serverState(t, l)
	for i, p := range slow {
		p.catchUp(t, l, 100, nil)
		p.arrive(r, true)
		if d := p.differs(want); d != "" {
			t.Fatalf("phone %d with late pages and answers has other %s", i, d)
		}
	}
	for i, p := range left {
		for _, limit := range []int{1, 100} {
			p := p.clone()
			p.catchUp(t, l, limit, nil)
			if d := p.differs(want); d != "" {
				t.Fatalf("limit %d: the phone %d that left at %s has other %s", limit, i, left[i].cursor, d)
			}
		}
	}
	// An app that begins to ask for topics.
	page, err := l.AllAfter(ctx, "alice", Start, 100000)
	ok(err)
	old := &topicPhone{rows: map[int64]Row{}, deleted: map[int64]bool{}}
	for _, e := range page.Events {
		if e.Message != nil && e.Message.Rev > old.rows[e.Message.ID].Rev {
			old.rows[e.Message.ID] = *e.Message
		}
	}
	old.rows[maxID] = Row{ID: maxID, Rev: 1, Kind: KindMessage, Chat: QuickChat} // deleted, and never told
	old.renew(t, l)
	if d := old.differs(want); d != "" {
		t.Fatalf("the app that begins to ask has other %s", d)
	}
	// Some cursors expire.
	l.most, l.all, l.batch = 40, 40, 7
	if err := l.PruneEvents(context.WithoutCancel(ctx)); err != nil {
		t.Fatal(err)
	}
	expired := 0
	for _, p := range left {
		if _, err := l.AfterFor(ctx, "alice", p.cursor, 1, Want{Topics: true}); errors.Is(err, ErrCursorExpired) {
			expired++
		}
		p.catchUp(t, l, 5, nil)
		if d := p.differs(want); d != "" {
			t.Fatalf("after the events were pruned: other %s", d)
		}
	}
	if expired == 0 {
		t.Error("no cursor expired")
	}
	t.Logf("%d phones, %d expired, steps %v", len(left), expired, did)
}
