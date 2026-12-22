package webchat

import (
	"testing"
	"time"
)

// A page that was open over a restart resumes after the last number it saw.
func TestResumeAcrossRestart(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		restart time.Duration // the second gateway's clock, against the first's
	}{
		{"restart", time.Minute},
		{"clock jumped back", -time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := New("web")
			before.now = func() time.Time { return start }
			var last int64
			for _, text := range []string{"one", "two", "three", "four"} {
				last = before.Said("me", "sam", text, nil).Seq
			}

			after := New("web")
			after.now = func() time.Time { return start.Add(tc.restart) }
			if got, _ := after.Messages("me", last); len(got) != 0 {
				t.Fatalf("an empty log sent %d lines", len(got))
			}
			after.Said("me", "sam", "hello", nil)
			after.Said("me", "sam", "again", nil)
			got, _ := after.Messages("me", last)
			if len(got) != 2 || got[0].Text != "hello" || got[1].Text != "again" {
				t.Fatalf("after %d: got %+v, want both new lines", last, got)
			}
			// From there on it follows as usual.
			if got, _ := after.Messages("me", got[0].Seq); len(got) != 1 || got[0].Text != "again" {
				t.Fatalf("after the first new line: got %+v", got)
			}
		})
	}
}

// The numbers must survive JSON into a JavaScript number.
func TestSeqFitsJavaScript(t *testing.T) {
	g := New("web")
	g.now = func() time.Time { return time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC) }
	first := g.Said("me", "sam", "one", nil).Seq
	second := g.Said("me", "sam", "two", nil).Seq
	if second != first+1 || second >= 1<<53 {
		t.Fatalf("seqs %d, %d", first, second)
	}
}
