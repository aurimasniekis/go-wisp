package applog

import (
	"errors"
	"testing"
)

func TestJobs(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	a, b := Job{Source: "app", Row: 3, Chat: 1}, Job{Source: "voice", Row: 9, Chat: 2, AskedOut: 7}
	l.mustWrite(t, "alice", func(tx *Tx) error {
		return errors.Join(tx.SetJob("j", a), tx.SetJob("j", b), tx.SetJob("gone", a), tx.DropJob("gone"), tx.DropJob("never"))
	})
	l.mustWrite(t, "bob", func(tx *Tx) error { return tx.SetJob("j", a) })
	for operator, want := range map[string]Job{"alice": b, "bob": a} {
		if got, err := l.Job(t.Context(), operator, "j"); err != nil || got != want {
			t.Errorf("%s: %+v, %v", operator, got, err)
		}
	}
	for _, tc := range [][2]string{{"alice", "gone"}, {"carol", "j"}} {
		if _, err := l.Job(t.Context(), tc[0], tc[1]); !errors.Is(err, ErrNoRow) {
			t.Errorf("%v: %v", tc, err)
		}
	}
	failed := errors.New("no")
	if err := l.Write(t.Context(), "bob", func(tx *Tx) error { return errors.Join(tx.DropJob("j"), failed) }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if _, err := l.Job(t.Context(), "bob", "j"); err != nil {
		t.Errorf("a failed write dropped it: %v", err)
	}
}
