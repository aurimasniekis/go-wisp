package iosapp

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCut(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("ą", 90)
	for _, tc := range []struct {
		name, text string
		limit      int
		want       []string
	}{
		{"short", "Hello.", 40, []string{"Hello."}},
		{"exactly", strings.Repeat("ą", 40), 40, []string{strings.Repeat("ą", 40)}},
		{"paragraphs", "First one.\n\nSecond one.\nIts line.\n\nThird.", 38, []string{"First one.\n\nSecond one.\nIts line.", "Third."}},
		{"lines", "First line.\nSecond line.\nThird line.", 26, []string{"First line.\nSecond line.", "Third line."}},
		{"words", "one two three four", 10, []string{"one two ", "three four"}},
		{"nowhere", long, 40, []string{long[:80], long[:80], long[:20]}},
		{"code", "```go\naaaa\nbbbb\ncccc\n```\nEnd.", 20, []string{"```go\naaaa\nbbbb\n```", "```go\ncccc\n```\nEnd."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := cut(tc.text, tc.limit)
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			for _, p := range got {
				if n := utf8.RuneCountInString(p); n > tc.limit || !utf8.ValidString(p) {
					t.Errorf("a part of %d code points: %q", n, p)
				}
			}
		})
	}
}
