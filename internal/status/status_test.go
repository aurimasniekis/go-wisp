package status

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

func vals(names ...string) []front.StatusValue {
	out := make([]front.StatusValue, len(names))
	for i, n := range names {
		out[i] = front.StatusValue{Name: n}
	}
	return out
}

func TestStatus(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 22, 30, 0, 0, time.UTC) // 23:30 in Berlin, a Monday
	fields := []front.StatusField{
		{Name: "activity", Values: vals("driving", "idle"),
			Expr: `states["car.driving"] == true ? "driving" : nil`},
		{Name: "quiet", Values: vals("true", "false"), Expr: `hour() >= 23 || hour() < 7`},
		{Name: "door", Expr: `events["evt.home.door.opened"] != nil && ago(events["evt.home.door.opened"].at) < minutes(5) ? events["evt.home.door.opened"].data.door : nil`},
		{Name: "day", Expr: `weekday()`},
		{Name: "when", Expr: `clock(now()) + ", " + clock(now() - hours(25)) + ", " + clock(date("2026-12-01T08:00:00Z"))`},
		{Name: "place", Values: vals("home", "away"), Expr: `"moon"`},
		{Name: "since", Doc: "set directly"},
	}
	m, err := New(fields, berlin, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if !m.Computed() || !m.Has("activity") || m.Has("since") {
		t.Errorf("computed fields: %v", m.Fields())
	}
	st, problems := m.Status()
	if st["when"] != "23:30, Sun 22:30, 2026-12-01 09:00" {
		t.Errorf("clock: %q", st["when"])
	}
	if st["quiet"] != "true" || st["day"] != "monday" || st["activity"] != "" || st["door"] != "" {
		t.Errorf("before any state: %v", st)
	}
	if !strings.Contains(problems["place"], `"moon"`) || len(problems) != 1 {
		t.Errorf("problems: %v", problems)
	}

	m.SetState("car.driving", State{Value: Parse("true"), Active: true, Since: now})
	m.AddEvent("evt.home.door.opened", Event{Data: map[string]any{"door": "front"}, At: now.Add(-2 * time.Minute)})
	st, _ = m.Status()
	if st["activity"] != "driving" || st["door"] != "front" {
		t.Errorf("after a state and an event: %v", st)
	}
	m.AddEvent("evt.home.door.opened", Event{Data: map[string]any{"door": "back"}, At: now.Add(-time.Hour)})
	if st, _ = m.Status(); st["door"] != "" {
		t.Errorf("an old event still counts: %v", st)
	}
}

func TestCompile(t *testing.T) {
	if err := Compile([]front.StatusField{{Name: "x", Expr: `states[`}}); err == nil || !strings.Contains(err.Error(), `"x"`) {
		t.Errorf("a broken expression: %v", err)
	}
	if err := Compile([]front.StatusField{{Name: "x", Expr: `nosuch()`}}); err == nil {
		t.Error("an unknown function compiled")
	}
}

func TestParse(t *testing.T) {
	if Parse("true") != true || Parse("12") != float64(12) || Parse("home") != "home" || Text(true) != "true" || Text("home") != "home" {
		t.Error("parse and text")
	}
}
