package applog

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func addFile(t *testing.T, l *Log, id string) {
	t.Helper()
	if err := l.AddFile(t.Context(), "alice", File{ID: id, Kind: "voice", Name: id + ".ogg", MIME: "audio/ogg",
		Size: 3, Waveform: "AAAA", Duration: sql.NullInt64{Valid: true}}); err != nil {
		t.Fatal(err)
	}
}

func fileRow(id string) Row {
	r := answer("here")
	r.File = id
	return r
}

func mustFile(t *testing.T, l *Log, id string) File {
	t.Helper()
	f, err := l.File(t.Context(), "alice", id)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func mustRemove(t *testing.T, l *Log, cutoff time.Time) []Removed {
	t.Helper()
	r, err := l.RemoveBefore(t.Context(), cutoff)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func history(t *testing.T, l *Log) []Row {
	t.Helper()
	rows, _, err := l.History(t.Context(), "alice", QuickChat, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestRowsCarryTheirFile(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	addFile(t, l, "f-one")
	if u, err := l.Unsent(t.Context(), "alice"); err != nil || len(u) != 1 {
		t.Fatalf("unsent: %v %v", u, err)
	}
	l.mustInsert(t, "alice", fileRow("f-one"), fileRow("f-one"))
	if u, err := l.Unsent(t.Context(), "alice"); err != nil || len(u) != 0 {
		t.Errorf("a file in a row is still unsent: %v %v", u, err)
	}
	snap, err := l.Snapshot(t.Context(), "alice", 10)
	if err != nil {
		t.Fatal(err)
	}
	events := l.mustAfter(t, "alice", Start, 10).Events
	for name, r := range map[string]*Row{"history": &history(t, l)[1], "snapshot": &snap.Chats[0].Rows[0], "event": events[0].Message} {
		if r.Attachment == nil || r.Attachment.Name != "f-one.ogg" || !r.Attachment.Duration.Valid || r.Attachment.Gone() {
			t.Errorf("%s: file %+v", name, r.Attachment)
		}
	}
}

func TestLoseFile(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	addFile(t, l, "f-one")
	l.mustInsert(t, "alice", fileRow("f-one"), answer("no file"), fileRow("f-one"))
	cursor, err := l.Cursor(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time changes nothing
		if _, err := l.LoseFile(t.Context(), "alice", "f-one"); err != nil {
			t.Fatal(err)
		}
	}
	events := l.mustAfter(t, "alice", cursor, 10).Events
	if len(events) != 2 {
		t.Fatalf("%d events, want one per row that shows the file", len(events))
	}
	for i, id := range []int64{1, 3} {
		m := events[i].Message
		if m == nil || m.ID != id || m.Rev != 2 || !m.Attachment.Gone() || m.Attachment.Name != "f-one.ogg" || m.Attachment.Waveform != "AAAA" {
			t.Errorf("event %d: %+v", i, m)
		}
	}
}

func TestRemoveBefore(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	addFile(t, l, "f-shared")
	addFile(t, l, "f-alone")
	// Row 1 and 2 are old, row 3 is young: the shared file stays with it.
	first := fileRow("f-shared")
	first.ClientID = sql.NullInt64{Int64: 7, Valid: true}
	l.mustInsert(t, "alice", first)
	l.mustInsert(t, "alice", fileRow("f-alone"))
	if _, err := l.db.Write().ExecContext(t.Context(), `INSERT INTO app_sends (operator, client_id, id, chat, at, file)
		VALUES ('alice', 7, 1, 1, 0, '{"id":"f-shared","name":"secret.ogg","waveform":"AAAA"}')`); err != nil {
		t.Fatal(err)
	}
	c.add(10 * time.Hour)
	l.mustInsert(t, "alice", fileRow("f-shared"))

	got := mustRemove(t, l, c.now().Add(-time.Hour))
	if len(got) != 1 || got[0].Rows != 2 || !slices.Equal(got[0].Files, []string{"f-alone"}) {
		t.Fatalf("removed %+v", got)
	}
	if f := mustFile(t, l, "f-alone"); !f.Gone() || f.Name != "" || f.Waveform != "" {
		t.Errorf("the file of the last row: %+v", f)
	}
	if f := mustFile(t, l, "f-shared"); f.Gone() || f.Name == "" {
		t.Errorf("a file that a row still shows: %+v", f)
	}
	var stored string
	if err := l.db.Read().QueryRowContext(t.Context(), `SELECT file FROM app_sends WHERE client_id = 7`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != `{"id":"f-shared","kind":"voice","size":3,"gone":true}` {
		t.Errorf("stored answer: %s", stored)
	}
	snap, err := l.Snapshot(t.Context(), "alice", 10)
	if err != nil {
		t.Fatal(err)
	}
	if snap.RemovedUpTo != 2 || len(snap.Chats[0].Rows) != 1 || snap.Chats[0].Unread != 1 {
		t.Errorf("snapshot after: %+v", snap)
	}
	var removed []int64
	for _, e := range l.mustAfter(t, "alice", Start, 100).Events {
		if e.UpTo != 0 {
			removed = append(removed, e.UpTo)
		}
	}
	if !slices.Equal(removed, []int64{2}) {
		t.Errorf("removed events: %v, want one up to 2", removed)
	}
	if got := mustRemove(t, l, c.now().Add(-time.Hour)); len(got) != 0 {
		t.Errorf("again: %+v", got)
	}

	c.add(10 * time.Hour)
	if got := mustRemove(t, l, c.now().Add(-time.Hour)); len(got) != 1 || !slices.Equal(got[0].Files, []string{"f-shared"}) {
		t.Errorf("the last row: %+v", got)
	}
}

// What was removed before an error is returned, so that its bytes are deleted
// and it is counted.
func TestRemoveBeforeAfterError(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	addFile(t, l, "f-one")
	rows := []Row{fileRow("f-one")}
	for range removeBatch {
		rows = append(rows, answer("x"))
	}
	l.mustInsert(t, "alice", rows...)
	// The second batch fails.
	if _, err := l.db.Write().ExecContext(t.Context(), fmt.Sprintf(`CREATE TRIGGER fail BEFORE DELETE ON app_messages
		WHEN OLD.id > %d BEGIN SELECT RAISE(ABORT, 'no'); END`, removeBatch)); err != nil {
		t.Fatal(err)
	}
	c.add(10 * time.Hour)
	got, err := l.RemoveBefore(t.Context(), c.now().Add(-time.Hour))
	if err == nil {
		t.Fatal("no error")
	}
	if len(got) != 1 || got[0].Rows != removeBatch || !slices.Equal(got[0].Files, []string{"f-one"}) {
		t.Errorf("removed %+v", got)
	}
}

// Rows go oldest first and without gaps: an unfinished one holds back all after
// it, and one stamped ahead of the clock is as old as the next that isn't.
func TestRemoveBeforeStops(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		insert func(t *testing.T, l *Log, c *clock)
		left   []int64
	}{
		"unfinished": {func(t *testing.T, l *Log, c *clock) {
			l.mustInsert(t, "alice", answer("1"))
			l.mustSend(t, "alice", 1) // 2 is queued
			l.mustInsert(t, "alice", answer("3"))
			c.add(10 * time.Hour)
		}, []int64{2, 3}},
		"ahead, then old": {func(t *testing.T, l *Log, c *clock) {
			c.add(1000 * time.Hour)
			l.mustInsert(t, "alice", answer("1"))
			c.add(-1000 * time.Hour)
			l.mustInsert(t, "alice", answer("2"))
			c.add(10 * time.Hour)
		}, []int64{}},
		"ahead, then young": {func(t *testing.T, l *Log, c *clock) {
			l.mustInsert(t, "alice", answer("1"))
			c.add(1000 * time.Hour)
			l.mustInsert(t, "alice", answer("2"))
			c.add(-990 * time.Hour)
			l.mustInsert(t, "alice", answer("3"))
		}, []int64{2, 3}},
		"ahead at the end": {func(t *testing.T, l *Log, c *clock) {
			l.mustInsert(t, "alice", answer("1"))
			c.add(1000 * time.Hour)
			l.mustInsert(t, "alice", answer("2"))
			c.add(-990 * time.Hour)
		}, []int64{2}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, c := newLog(t)
			tc.insert(t, l, c)
			mustRemove(t, l, c.now().Add(-time.Hour))
			left := []int64{}
			for _, r := range history(t, l) {
				left = append(left, r.ID)
			}
			if !slices.Equal(left, tc.left) {
				t.Errorf("left %v, want %v", left, tc.left)
			}
		})
	}
}

func TestDropUnsent(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	addFile(t, l, "f-sent")
	addFile(t, l, "f-unsent")
	l.mustInsert(t, "alice", fileRow("f-sent"))
	gone, err := l.DropUnsent(t.Context(), "alice", []string{"f-sent", "f-unsent", "f-none"})
	if err != nil || !slices.Equal(gone, []string{"f-unsent"}) {
		t.Fatalf("dropped %v, %v", gone, err)
	}
	if _, err := l.File(t.Context(), "bob", "f-sent"); !errors.Is(err, ErrNoFile) {
		t.Errorf("another operator's file: %v", err)
	}
}

func TestFileLookupsUseIndexes(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	for name, q := range map[string]struct {
		query, index string
		args         []any
	}{
		"unsent":           {unsentQuery, "app_files_unsent", []any{"alice"}},
		"unsent operators": {unsentOperatorsQuery, "app_files_unsent", []any{0, 0}},
		"a file's rows":    {fileRowsQuery, "app_messages_file", []any{"alice", "f-x"}},
		"thumbnails":       {thumbnailsQuery, "app_files_picture", []any{"alice", "f-x"}},
	} {
		if plan := queryPlan(t, l.db, q.query, q.args); !strings.Contains(plan, q.index) {
			t.Errorf("%s: %s", name, plan)
		}
	}
}
