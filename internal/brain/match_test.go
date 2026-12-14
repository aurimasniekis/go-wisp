package brain

import "testing"

func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, subject string
		want             bool
	}{
		{"evt.backup.nas.failed", "evt.backup.nas.failed", true},
		{"evt.backup.*.failed", "evt.backup.nas.failed", true},
		{"evt.backup.*.failed", "evt.backup.nas.ok", false},
		{"evt.backup.>", "evt.backup.nas.ok", true},
		{"evt.backup.>", "evt.backup", false},
		{"evt.*", "evt.backup.nas", false},
		{"evt.backup.nas", "evt.backup.nas.failed", false},
	} {
		if got := Match(tc.pattern, tc.subject); got != tc.want {
			t.Errorf("Match(%q, %q) = %v", tc.pattern, tc.subject, got)
		}
	}
}

func TestFilter(t *testing.T) {
	e := Event{Data: map[string]any{"host": "nas", "size": 3, "disk": map[string]any{"name": "volume1"}}}
	for _, tc := range []struct {
		f    Filter
		want bool
	}{
		{nil, true},
		{Filter{"host": "nas"}, true},
		{Filter{"host": "pc"}, false},
		{Filter{"size": "3"}, true},
		{Filter{"disk.name": "volume1"}, true},
		{Filter{"missing": ""}, false},
	} {
		if got := tc.f.Matches(e); got != tc.want {
			t.Errorf("%v.Matches = %v", tc.f, got)
		}
	}
}

func TestCond(t *testing.T) {
	for _, tc := range []struct {
		cond, old, cur string
		want           bool
	}{
		{"changed", "a", "b", true},
		{"changed", "a", "a", false},
		{"= true", "false", "true", true},
		{"= true", "true", "true", false},
		{"true", "false", "true", true},
		{"!= home", "home", "work", true},
		{"!= home", "work", "shop", false},
	} {
		if got := condMatch(tc.cond, tc.old, tc.cur); got != tc.want {
			t.Errorf("condMatch(%q, %q, %q) = %v", tc.cond, tc.old, tc.cur, got)
		}
	}
	for _, bad := range []string{"!=", "=", " != "} {
		if checkCond(bad) == nil {
			t.Errorf("checkCond(%q) accepted", bad)
		}
	}
}
