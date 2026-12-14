package front_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

func TestStyleProblems(t *testing.T) {
	t.Parallel()
	call := front.Source{ID: "call", Out: front.Speech, Rules: front.Rules{MaxWords: 10, MaxSentences: 2}}
	chat := front.Source{ID: "chat", Out: front.Text, Rules: front.Rules{MaxWords: 40, Markdown: true, Links: true, Codes: true}}
	desk := front.Source{ID: "desk", Out: front.Speech, BubbleMaxWords: 3}
	for _, c := range []struct {
		name string
		b    front.Block
		src  front.Source
		want []string
	}{
		{"fine", front.Block{Text: "[laughs] Sure. On it."}, call, nil},
		{"too long", front.Block{Text: "one two three four five six seven eight nine ten eleven"}, call, []string{"11 words, at most 10"}},
		{"sentences", front.Block{Text: "One. Two. Three."}, call, []string{"3 sentences, at most 2"}},
		{"Dr. is one", front.Block{Text: "Dr. Lee is in. Okay."}, call, nil},
		{"markdown", front.Block{Text: "**done**"}, call, []string{`markdown "**done**"`}},
		{"link", front.Block{Text: "see example.com"}, call, []string{`a link "example.com"`}},
		{"code", front.Block{Text: "use AB12CD"}, call, []string{`a code "AB12CD"`}},
		{"times and dates are fine", front.Block{Text: "at 10:30 on 12/14, 3rd"}, call, nil},
		{"tags on text", front.Block{Text: "[laughs] hi"}, chat, []string{"audio tag [laughs] on a text source"}},
		{"two tags", front.Block{Text: "[sighs] [laughs] fine"}, call, []string{"2 audio tags in one sentence"}},
		{"chat allows it", front.Block{Text: "**see** https://example.com AB12CD"}, chat, nil},
		{"bubble", front.Block{Text: "hi", HasBubble: true, Bubble: "one two three four"}, desk, []string{"bubble: 4 words, at most 3"}},
		{"no bubbles", front.Block{Text: "hi", HasBubble: true, Bubble: "x"}, call, []string{"a bubble on a source without bubbles"}},
	} {
		if got := front.StyleProblems(c.b, c.src); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLeaks(t *testing.T) {
	t.Parallel()
	ids := map[string]bool{"m1": true, "t1": true}
	note := "the nightly backup to the NAS failed at three because the disk is full again"
	for text, want := range map[string]string{
		"All good, the backup finished.": "",
		"I'll send you a voice note.":    "",
		"Got a note from the brain.":     `machinery term "note"`,
		"The brain says hi.":             `machinery term "the brain"`,
		"Re m1: done.":                   `a short id "m1"`,
		"My M3 laptop is fine.":          "",
		"I was told to wait.":            `machinery term "i was told to"`,
		"Low urgency, no rush.":          `machinery term "low urgency"`,
		"The operator is away.":          `machinery term "the operator"`,
		"Heads up: the nightly backup to the NAS failed at three because the disk is full.": "14 words copied from a note",
	} {
		got := front.Leaks(text, []string{note}, ids)
		switch {
		case want == "" && len(got) > 0:
			t.Errorf("%q: %q, want none", text, got)
		case want != "" && !slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, want) }):
			t.Errorf("%q: %q, want %s", text, got, want)
		}
	}
}

func TestLiveChecks(t *testing.T) {
	t.Parallel()
	// A leak is sent back; the corrected answer goes out.
	f, s, mem := newFront(t, front.Declared,
		`<reply to="web_chat" re="m1">The brain is on it.</reply>`,
		`<reply to="web_chat" re="m1">On it.</reply>`)
	out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("a", "web_chat", "fix it")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Text != "On it." || !strings.Contains(s.last(), "the brain") {
		t.Fatalf("leak: %+v, sent back:\n%s", out.Deliveries, s.last())
	}
	if !slices.Contains(mem.Types(), "front.rejected") {
		t.Error("the leak was not sent back")
	}

	// A style problem is reported, and the answer goes out.
	f, _, mem = newFront(t, front.Declared, `<reply to="telegram_call" re="m1">One. Two. Three. Four.</reply>`)
	if _, err := f.Handle(t.Context(), front.Input{Live: map[string]bool{"telegram_call": true}}); err != nil {
		t.Fatal(err)
	}
	out, err = f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("b", "telegram_call", "count")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Deliveries) != 1 || !slices.Contains(mem.Types(), "front.check") || slices.Contains(mem.Types(), "front.rejected") {
		t.Fatalf("style: %+v, items %v", out.Deliveries, mem.Types())
	}
}
