package pulsefeed

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"
)

// target records what the feed passes on.
type target struct {
	mu     sync.Mutex
	seeded map[string]any
	states []string
	events []string
}

func (t *target) SeedState(_ context.Context, name string, v any, _ time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seeded[name] = v
	return nil
}

func (t *target) State(_ context.Context, name string, v any, _ time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.states = append(t.states, fmt.Sprintf("%s=%v", name, v))
	return nil
}

func (t *target) Event(_ context.Context, _, subject string, _ map[string]any, _ time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, subject)
	return nil
}

func change(name string, rev uint64, v any) Change {
	b, _ := json.Marshal(v)
	return Change{Name: name, Active: true, Value: b, Revision: rev, ChangedAt: time.Now()}
}

func stateEvent(c Change) Event {
	b, _ := json.Marshal(c)
	return Event{ID: fmt.Sprintf("%s-%d", c.Name, c.Revision), Subject: StatePrefix + c.Name, Data: b, Change: &c}
}

// fakeSource sends the live events first, then answers the states read: the
// order a real subscription can see while the states are read.
type fakeSource struct {
	live   []Event
	states []Change
	sent   chan struct{}
}

func (s *fakeSource) Follow(ctx context.Context, _ string, fn func(Event)) error {
	for _, e := range s.live {
		fn(e)
	}
	close(s.sent)
	<-ctx.Done()
	return nil
}

func (s *fakeSource) States(context.Context) ([]Change, error) {
	<-s.sent
	return s.states, nil
}

func (s *fakeSource) Connected() bool { return true }
func (s *fakeSource) Close()          {}

func TestFeed(t *testing.T) {
	tg := &target{seeded: map[string]any{}}
	src := &fakeSource{sent: make(chan struct{}),
		// car.driving changed to true (rev 8) while the states read still had rev 7.
		live:   []Event{stateEvent(change("car.driving", 8, true)), {ID: "e1", Subject: "evt.home.door.opened", Data: []byte(`{"door":"front"}`)}},
		states: []Change{change("car.driving", 7, false), change("me.location", 3, map[string]any{"place": "home"})}}
	f := New(Config{Target: tg, Connect: func(context.Context) (Source, error) { return src, nil }})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tg.mu.Lock()
		n := len(tg.events)
		tg.mu.Unlock()
		if n == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	tg.mu.Lock()
	defer tg.mu.Unlock()
	// The live change (rev 8) and the starting read (rev 7) were both seen;
	// whichever came first, the newer one wins and the older is skipped.
	if fmt.Sprint(tg.states) != "[car.driving=true]" && tg.seeded["car.driving"] != true {
		t.Errorf("car.driving: states %v, seeded %v", tg.states, tg.seeded["car.driving"])
	}
	if tg.seeded["car.driving"] == false && len(tg.states) == 0 {
		t.Error("the older starting value won")
	}
	if m, _ := tg.seeded["me.location"].(map[string]any); m["place"] != "home" {
		t.Errorf("me.location seeded %v", tg.seeded["me.location"])
	}
	if fmt.Sprint(tg.events) != "[evt.pulse.state.changed.car.driving evt.home.door.opened]" {
		t.Errorf("events %v", tg.events)
	}
	if st := f.Status(); st.Events != 2 || st.Error != "" {
		t.Errorf("status %+v", st)
	}
}

func TestApplyKeepsNewest(t *testing.T) {
	tg := &target{seeded: map[string]any{}}
	f := New(Config{Target: tg})
	ctx := t.Context()
	_ = f.apply(ctx, change("x", 5, "new"), false)
	_ = f.apply(ctx, change("x", 4, "old"), true)
	_ = f.apply(ctx, change("x", 5, "again"), false)
	_ = f.apply(ctx, change("x", 6, "newer"), false)
	if fmt.Sprint(tg.states) != "[x=new x=newer]" || len(tg.seeded) != 0 {
		t.Errorf("states %v, seeded %v", tg.states, tg.seeded)
	}
}
