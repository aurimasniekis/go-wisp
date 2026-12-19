// Package status computes the operator's status from what Pulse knows: each
// status field with an expr is an expr-lang expression over the current
// states and the latest event per subject (docs/front.md, "Status from
// states and events").
package status

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// State is one Pulse state.
type State struct {
	Value  any
	Active bool
	Since  time.Time
}

// Event is the latest event on a subject.
type Event struct {
	Data map[string]any
	At   time.Time
}

type field struct {
	name   string
	prog   *vm.Program
	values []string
}

// Mapper keeps the states and events it was told about and computes the
// fields that have an expr. It is safe for concurrent use.
type Mapper struct {
	fields []field
	loc    *time.Location
	now    func() time.Time

	mu     sync.Mutex
	states map[string]State
	events map[string]Event
}

// env is what an expression sees; its functions are bound per evaluation.
type env struct {
	States  map[string]any                  `expr:"states"`
	Events  map[string]any                  `expr:"events"`
	State   func(name string) any           `expr:"state"`
	Now     func() time.Time                `expr:"now"`
	Ago     func(t time.Time) time.Duration `expr:"ago"`
	Minutes func(n int) time.Duration       `expr:"minutes"`
	Hours   func(n int) time.Duration       `expr:"hours"`
	Hour    func() int                      `expr:"hour"`
	Weekday func() string                   `expr:"weekday"`
	Clock   func(t time.Time) string        `expr:"clock"`
}

// Compile checks the fields' expressions; the setup check calls it.
func Compile(fields []front.StatusField) error {
	_, err := compile(fields)
	return err
}

func compile(fields []front.StatusField) ([]field, error) {
	var out []field
	for _, f := range fields {
		if strings.TrimSpace(f.Expr) == "" {
			continue
		}
		p, err := expr.Compile(f.Expr, expr.Env(env{}))
		if err != nil {
			return nil, fmt.Errorf("status field %q: expr: %w", f.Name, err)
		}
		fl := field{name: f.Name, prog: p}
		for _, v := range f.Values {
			fl.values = append(fl.values, v.Name)
		}
		out = append(out, fl)
	}
	return out, nil
}

// New compiles the fields' expressions. now is the clock (time.Now when nil);
// loc is the operator's zone, for hour() and weekday().
func New(fields []front.StatusField, loc *time.Location, now func() time.Time) (*Mapper, error) {
	fs, err := compile(fields)
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	if loc == nil {
		loc = time.UTC
	}
	return &Mapper{fields: fs, loc: loc, now: now, states: map[string]State{}, events: map[string]Event{}}, nil
}

// Computed reports whether any field has an expr.
func (m *Mapper) Computed() bool { return len(m.fields) > 0 }

// Has reports whether the field is computed (and so cannot be set directly).
func (m *Mapper) Has(name string) bool {
	return slices.ContainsFunc(m.fields, func(f field) bool { return f.name == name })
}

// Fields returns the computed fields' names, in setup order.
func (m *Mapper) Fields() []string {
	out := make([]string, len(m.fields))
	for i, f := range m.fields {
		out[i] = f.name
	}
	return out
}

// SetState records a state's new value.
func (m *Mapper) SetState(name string, s State) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.states[name] = s
}

// AddEvent records the latest event on a subject.
func (m *Mapper) AddEvent(subject string, e Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events[subject] = e
}

// States returns the states recorded, by name.
func (m *Mapper) States() map[string]State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.states)
}

// Events returns the latest event of each subject.
func (m *Mapper) Events() map[string]Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.events)
}

// Status computes the fields with an expr. A field whose expression fails or
// returns a value it doesn't have is left out, and its problem is returned,
// by field.
func (m *Mapper) Status() (front.Status, map[string]string) {
	m.mu.Lock()
	states := make(map[string]any, len(m.states))
	full := maps.Clone(m.states)
	for k, s := range m.states {
		states[k] = s.Value
	}
	events := make(map[string]any, len(m.events))
	for k, e := range m.events {
		events[k] = map[string]any{"data": e.Data, "at": e.At}
	}
	m.mu.Unlock()

	now := m.now()
	e := env{
		States: states,
		Events: events,
		State: func(name string) any {
			s, ok := full[name]
			if !ok {
				return nil
			}
			return map[string]any{"value": s.Value, "active": s.Active, "since": s.Since}
		},
		Now:     func() time.Time { return now },
		Ago:     func(t time.Time) time.Duration { return now.Sub(t) },
		Minutes: func(n int) time.Duration { return time.Duration(n) * time.Minute },
		Hours:   func(n int) time.Duration { return time.Duration(n) * time.Hour },
		Hour:    func() int { return now.In(m.loc).Hour() },
		Weekday: func() string { return strings.ToLower(now.In(m.loc).Weekday().String()) },
		Clock:   func(t time.Time) string { return clock(t, now, m.loc) },
	}
	st := front.Status{}
	problems := map[string]string{}
	for _, f := range m.fields {
		out, err := expr.Run(f.prog, e)
		if err != nil {
			problems[f.name] = err.Error()
			continue
		}
		v, ok, err := valueOf(out)
		if err != nil {
			problems[f.name] = err.Error()
			continue
		}
		if !ok {
			continue
		}
		if len(f.values) > 0 && !slices.Contains(f.values, v) {
			problems[f.name] = fmt.Sprintf("returned %q, which is not one of its values (%s)", v, strings.Join(f.values, ", "))
			continue
		}
		st[f.name] = v
	}
	return st, problems
}

// valueOf turns an expression's result into a field value; nil and "" mean
// unknown.
func valueOf(v any) (string, bool, error) {
	switch x := v.(type) {
	case nil:
		return "", false, nil
	case string:
		return x, x != "", nil
	case bool:
		return strconv.FormatBool(x), true, nil
	case int:
		return strconv.Itoa(x), true, nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true, nil
	default:
		return "", false, fmt.Errorf("returned %T, not a value", v)
	}
}

// Parse reads a value typed as text (a chat command, a form) as JSON when it
// is JSON (true, 12, "x", {…}) and as a string otherwise.
func Parse(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err == nil {
		return v
	}
	return s
}

// Text is a value as a brain state carries it.
func Text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// clock writes t in the operator's zone for a person: "09:23" today,
// "Thu 09:23" within the last 6 days, "2026-12-10 09:23" before that (or
// ahead of today).
func clock(t, now time.Time, loc *time.Location) string {
	t, now = t.In(loc), now.In(loc)
	day := func(x time.Time) time.Time { return time.Date(x.Year(), x.Month(), x.Day(), 0, 0, 0, 0, loc) }
	switch d := day(now).Sub(day(t)); {
	case d == 0:
		return t.Format("15:04")
	case d > 0 && d < 7*24*time.Hour:
		return t.Format("Mon 15:04")
	default:
		return t.Format("2006-01-02 15:04")
	}
}
