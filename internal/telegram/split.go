package telegram

import (
	"strings"
	"unicode/utf16"
)

// maxTextUnits is the longest text message sent in one piece, in UTF-16
// code units as Telegram counts them (its limit is 4096), with room for
// Markdown that parses longer than it reads.
const maxTextUnits = 4000

// splitText cuts text into pieces of at most max UTF-16 units: at a
// paragraph break if there is one in the second half of the piece, else at
// a line break, else at a space, else anywhere. Short text is one piece.
func splitText(text string, max int) []string {
	var out []string
	for units(text) > max {
		cut := cutAt(text, max)
		if p := strings.TrimSpace(text[:cut]); p != "" {
			out = append(out, p)
		}
		text = strings.TrimLeft(text[cut:], " \n")
	}
	if t := strings.TrimSpace(text); t != "" || len(out) == 0 {
		out = append(out, t)
	}
	return out
}

// cutAt is the byte offset to cut text at so that text[:cut] has at most
// max units, preferring a break in its second half.
func cutAt(text string, max int) int {
	limit, n := 0, 0
	for i, r := range text {
		n += len(utf16.Encode([]rune{r}))
		if n > max {
			break
		}
		limit = i + len(string(r))
	}
	head := text[:limit]
	for _, sep := range []string{"\n\n", "\n", " "} {
		if i := strings.LastIndex(head, sep); i >= limit/2 {
			return i + len(sep)
		}
	}
	return limit
}

func units(s string) int {
	n := 0
	for _, r := range s {
		n += len(utf16.Encode([]rune{r}))
	}
	return n
}
