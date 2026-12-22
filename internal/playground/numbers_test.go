package playground

import (
	"testing"
	"time"
)

// The page follows an operator's events by number, across restarts of wisp.
func TestEventNumbers(t *testing.T) {
	before := time.Now().UnixMilli()
	m := New(Config{})
	start := m.Since("me")
	if start < before {
		t.Fatalf("the log starts at %d, before %d", start, before)
	}
	m.mu.Lock()
	l := m.logFor("me")
	m.mu.Unlock()
	first := l.add(Event{})
	l.reset() // a clear
	second := l.add(Event{})
	if first.Seq != start+1 || second.Seq != first.Seq+1 || m.Since("me") != start {
		t.Errorf("numbers %d and %d from %d, now %d", first.Seq, second.Seq, start, m.Since("me"))
	}
	for _, tc := range []struct {
		name  string
		after int64
		want  int
	}{
		{"all", 0, 1},
		{"after the last", second.Seq, 0},
		{"a number not given yet, from before the clock was set back", second.Seq + 1000, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if evs, _ := m.Events("me", tc.after); len(evs) != tc.want {
				t.Errorf("after %d: %d events, want %d", tc.after, len(evs), tc.want)
			}
		})
	}

	time.Sleep(5 * time.Millisecond)
	if restarted := New(Config{}).Since("me"); restarted <= second.Seq {
		t.Errorf("after a restart the numbers start at %d, not above %d", restarted, second.Seq)
	}
}
