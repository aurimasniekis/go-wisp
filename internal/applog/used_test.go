package applog

import (
	"testing"
	"time"
)

// TestUsed: a message from the app is known for good, also once retention has
// removed every row. Reading the log is no use of the app.
func TestUsed(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	used := func(operator string) bool {
		t.Helper()
		yes, err := l.Used(t.Context(), operator)
		if err != nil {
			t.Fatal(err)
		}
		return yes
	}
	if _, err := l.Snapshot(t.Context(), "alice", 10); err != nil {
		t.Fatal(err)
	}
	l.mustInsert(t, "alice", answer("news"))
	if used("alice") {
		t.Error("used before the first message")
	}
	a := l.mustSend(t, "alice", 1)
	if !used("alice") || used("bob") {
		t.Error("not used after the first message, or used by another")
	}
	l.mustWrite(t, "alice", func(tx *Tx) error {
		return tx.Change(a.ID, func(r *Row) { r.State = StateDone })
	})
	c.add(time.Hour)
	if got := mustRemove(t, l, c.now()); len(got) != 1 || got[0].Rows != 2 {
		t.Fatalf("removed %+v", got)
	}
	if !used("alice") {
		t.Error("not used once the rows are gone")
	}
}
