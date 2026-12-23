package live_test

import (
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/live"
)

// A stop removes the brains' containers at once: with a Docker that hangs, one
// after another would outlast it.
func TestCloseRemovesBrainsTogether(t *testing.T) {
	db := startDB(t, "kim", "me", "sam")
	var here sync.WaitGroup
	here.Add(3)
	all := make(chan struct{})
	go func() { here.Wait(); close(all) }()
	b := &brains{stopping: func() {
		here.Done()
		select {
		case <-all:
		case <-time.After(5 * time.Second):
			t.Error("a removal waits for another to end")
		}
	}}
	m := live.New(live.Config{DB: db, Start: b.start()})
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	within(t, "Close", func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	b.check(t, 0, "kim", "me", "sam")
}
