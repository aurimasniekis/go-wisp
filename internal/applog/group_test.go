package applog

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// part sends the row index of a group of size, with a file of its own.
func (l *Log) part(t *testing.T, client int64, key string, index, size int) (Accepted, error) {
	t.Helper()
	id := "f-" + key + string(rune('a'+client))
	if _, err := l.File(t.Context(), "me", id); errors.Is(err, ErrNoFile) {
		if err := l.AddFile(t.Context(), "me", File{ID: id, Kind: "document", Size: 1}); err != nil {
			t.Fatal(err)
		}
	}
	a, _, err := l.Accept(t.Context(), "me", Send{ClientID: client, Chat: QuickChat, Written: l.now(), File: id,
		Group: Group{Key: key, Index: index, Size: size}})
	return a, err
}

// The first row of a group to arrive reserves ids and a time for all, so that
// ids are in the order of the index and no time goes back.
func TestGroupIDs(t *testing.T) {
	t.Parallel()
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		l, c := newLog(t)
		l.mustSend(t, "me", 1)
		got := map[int]Accepted{}
		for n, i := range order {
			c.add(time.Second)
			a, err := l.part(t, int64(10+i), "k", i, 3)
			if err != nil {
				t.Fatal(err)
			}
			got[i] = a
			if n == 0 {
				// A message in between comes after the whole group.
				if b := l.mustSend(t, "me", 2); b.ID != 5 || b.At.Before(a.At) {
					t.Errorf("%v: in between: %+v", order, b)
				}
			}
		}
		for i, a := range got {
			if a.ID != int64(2+i) || !a.At.Equal(got[0].At) {
				t.Errorf("%v: index %d: %+v", order, i, a)
			}
		}
	}
}

func TestGroupRefuses(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	if _, err := l.part(t, 1, "k", 0, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := l.part(t, 2, "k", 1, 2); !errors.Is(err, ErrGroupSize) {
		t.Errorf("another size: %v", err)
	}
	if _, err := l.part(t, 3, "k", 0, 3); !errors.Is(err, ErrGroupIndex) {
		t.Errorf("an index twice: %v", err)
	}
	// A refused send stored nothing: its file is still unsent.
	if u, err := l.Unsent(t.Context(), "me"); err != nil || len(u) != 2 {
		t.Errorf("unsent: %v %v", u, err)
	}
}

// A row that comes more than 10 minutes after the first gets an id and time of
// its own, and so does one whose reserved id the app was told is gone.
func TestGroupVeryLate(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	first, err := l.part(t, 1, "k", 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	c.add(10 * time.Minute)
	if a, err := l.part(t, 2, "k", 1, 4); err != nil || a.ID != 2 || !a.At.Equal(first.At) {
		t.Errorf("late: %+v %v", a, err)
	}
	c.add(time.Second)
	a, err := l.part(t, 3, "k", 2, 4)
	if err != nil || a.ID != 5 || !a.At.After(first.At) {
		t.Errorf("very late: %+v %v", a, err)
	}
	g, err := l.Gather(t.Context(), "me", "k")
	if err != nil || len(g.Open) != 3 || g.Begun || g.Complete {
		t.Fatalf("%+v %v", g, err)
	}
	var index []int
	for _, r := range g.Open {
		index = append(index, r.Group.Index)
	}
	if !slices.Equal(index, []int{0, 1, 2}) {
		t.Errorf("indexes %v", index)
	}

	l, _ = newLog(t)
	if _, err := l.part(t, 1, "k", 1, 3); err != nil {
		t.Fatal(err)
	}
	l.mustWrite(t, "me", func(tx *Tx) error {
		_, err := tx.tx.ExecContext(t.Context(), `UPDATE app_operators SET removed_to = 2`)
		return err
	})
	if a, err := l.part(t, 2, "k", 0, 3); err != nil || a.ID != 4 {
		t.Errorf("under removed_to: %+v %v", a, err)
	}
}

// Rows of a group that come after its first ones were answered and removed are
// late ones all the same: each is a message of its own.
func TestGroupLateAfterRemoval(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	for i := range 2 {
		a, err := l.part(t, int64(i+1), "k", i, 4)
		if err != nil {
			t.Fatal(err)
		}
		l.mustWrite(t, "me", func(tx *Tx) error { return tx.Change(a.ID, func(r *Row) { r.State = StateDone }) })
	}
	l.mustWrite(t, "me", func(tx *Tx) error { return remove(tx, 4) })
	for i := range 2 {
		if _, err := l.part(t, int64(i+3), "k", i+2, 4); err != nil {
			t.Fatal(err)
		}
	}
	if g, err := l.Gather(t.Context(), "me", "k"); err != nil || !g.Begun || len(g.Open) != 2 {
		t.Errorf("%+v, %v", g, err)
	}
}
