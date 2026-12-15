package pulsefeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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

func (t *target) SeedState(_ context.Context, name string, v any, active bool, _ time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seeded[name] = v
	if !active {
		t.seeded[name] = fmt.Sprintf("ended %v", v)
	}
	return nil
}

func (t *target) FeedState(_ context.Context, name string, v any, active bool, _ time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := fmt.Sprintf("%s=%v", name, v)
	if !active {
		s += " (ended)"
	}
	t.states = append(t.states, s)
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

	mu        sync.Mutex
	published []string
	refuse    string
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

func (s *fakeSource) Publish(_ context.Context, subject, _ string, _ any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse != "" && strings.HasPrefix(subject, s.refuse) {
		return errors.New("permissions violation")
	}
	s.published = append(s.published, subject)
	return nil
}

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

// TestPublish: wisp's events wait for the connection, a refusal drops one
// and counts it, and the feed skips its own events coming back.
func TestPublish(t *testing.T) {
	tg := &target{seeded: map[string]any{}}
	src := &fakeSource{sent: make(chan struct{}), refuse: "evt.wisp.refused",
		live: []Event{{ID: "e1", Subject: "evt.wisp.message.sent"}, {ID: "e2", Subject: "evt.home.door.opened"}}}
	f := New(Config{Target: tg, Publish: true, Connect: func(context.Context) (Source, error) { return src, nil }})
	f.Publish(Out{Subject: "evt.wisp.session.started", Type: "wisp.session.started.v1"})
	f.Publish(Out{Subject: "evt.wisp.refused.x", Type: "wisp.refused.x.v1"})
	f.Publish(Out{Subject: "evt.wisp.session.finished", Type: "wisp.session.finished.v1"})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := f.Status()
		if st.Published+st.Dropped == 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	<-src.sent
	cancel()
	<-done
	st := f.Status()
	if st.Published != 2 || st.Dropped != 1 || !strings.Contains(st.PublishError, "permissions violation") {
		t.Errorf("status %+v", st)
	}
	src.mu.Lock()
	if fmt.Sprint(src.published) != "[evt.wisp.session.started evt.wisp.session.finished]" {
		t.Errorf("published %v", src.published)
	}
	src.mu.Unlock()
	tg.mu.Lock()
	if fmt.Sprint(tg.events) != "[evt.home.door.opened]" {
		t.Errorf("events %v: its own should be skipped", tg.events)
	}
	tg.mu.Unlock()

	off := New(Config{Target: tg})
	off.Publish(Out{Subject: "evt.wisp.x.y"})
	if len(off.out) != 0 {
		t.Error("a feed that doesn't publish queued an event")
	}
	full := New(Config{Target: tg, Publish: true})
	for range queueSize + 3 {
		full.Publish(Out{Subject: "evt.wisp.x.y"})
	}
	if st := full.Status(); st.Dropped != 3 {
		t.Errorf("a full queue dropped %d", st.Dropped)
	}
}
