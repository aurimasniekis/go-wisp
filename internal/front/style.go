package front

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// The modes of a check (Settings.Checks).
const (
	CheckOff    = "off"
	CheckReport = "report" // a front.check item, and the answer goes out
	CheckRetry  = "retry"  // sent back like a malformed answer, within Retries
)

// Checks are the live checks of each answer (docs/front.md, "Checks"),
// ported from the spike's offline ones.
type Checks struct {
	// Style checks each delivery against its source's rules: words,
	// sentences, markdown, links, codes, audio tags, the bubble. Default
	// report.
	Style string `yaml:"style,omitempty" json:"style,omitempty"`
	// Leaks looks for the machinery reaching the operator: short ids, "the
	// brain", notes and instructions, and long runs copied from a brain
	// note. Default retry.
	Leaks string `yaml:"leaks,omitempty" json:"leaks,omitempty"`
}

// StyleMode returns Style, or its default.
func (c Checks) StyleMode() string { return modeOr(c.Style, CheckReport) }

// LeakMode returns Leaks, or its default.
func (c Checks) LeakMode() string { return modeOr(c.Leaks, CheckRetry) }

func modeOr(m, def string) string {
	if m == "" {
		return def
	}
	return m
}

func validMode(m string) bool { return m == "" || m == CheckOff || m == CheckReport || m == CheckRetry }

var (
	markdownRe = regexp.MustCompile("(?m)\\*\\*[^*]+\\*\\*|__[^_]+__|^\\s*#{1,6}\\s|^\\s*[-*+]\\s+\\S|^\\s*\\d+\\.\\s+\\S|\\[[^\\]]+\\]\\([^)]+\\)|`|(^|\\s)\\*[^*\\s][^*]*\\*")
	urlRe      = regexp.MustCompile(`(?i)\bhttps?://\S+|\bwww\.\S+|\b[a-z0-9-]+(\.[a-z0-9-]+)*\.(com|org|net|io|dev|app|local|lt|co|ai|me)\b(/\S*)?|\bdot (com|local|org|net|io)\b`)
	sentenceRe = regexp.MustCompile(`[.!?…]+(\s|$)`)
	abbrevRe   = regexp.MustCompile(`(?i)\b(dr|mr|mrs|ms|st|g|no|vs|approx|etc|e\.g|i\.e|a\.m|p\.m)\.`)
	dateTimeRe = regexp.MustCompile(`^\d{1,4}([:/.,-]\d{1,4})*$`)
	ordinalRe  = regexp.MustCompile(`(?i)^\d+(st|nd|rd|th|am|pm|h|min|mins|km|kg|gb|mb|tb|°c|%)$`)
	tagRe      = regexp.MustCompile(`\[([^\[\]\n]{1,80})\]`)
	splitRe    = regexp.MustCompile(`[.!?…]+\s+`)
	wordRe     = regexp.MustCompile(`[a-z0-9']+`)
)

// words counts whitespace-separated words.
func words(s string) int { return len(strings.Fields(s)) }

// sentences counts sentences by their end punctuation.
func sentences(s string) int {
	s = abbrevRe.ReplaceAllString(strings.TrimSpace(s), "$1")
	if s == "" {
		return 0
	}
	n := len(sentenceRe.FindAllString(s, -1))
	if !sentenceRe.MatchString(s[len(s)-1:] + " ") {
		n++ // a last sentence without punctuation
	}
	return n
}

// codes returns code-like tokens: long digit runs and mixed letter-digit
// identifiers (approval codes, task ids, hashes).
func codes(s string) []string {
	var out []string
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",;()[]\"'!?…", r)
	}) {
		tok = strings.Trim(tok, ".:")
		if tok == "" || dateTimeRe.MatchString(tok) && !digitsOnly(tok) {
			continue
		}
		var letters, digits int
		for _, r := range tok {
			switch {
			case unicode.IsDigit(r):
				digits++
			case unicode.IsLetter(r):
				letters++
			}
		}
		if (digits >= 5 && letters == 0) || (digits > 0 && letters > 0 && len(tok) >= 5 && !ordinalRe.MatchString(tok)) {
			out = append(out, tok)
		}
	}
	return out
}

func digitsOnly(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return s != ""
}

// maxTagWords is the longest an audio tag may be.
const maxTagWords = 6

// audioTags returns the audio tags in s, brackets included. A markdown
// link's "[text](url)" is not a tag.
func audioTags(s string) []string {
	var out []string
	for _, m := range tagRe.FindAllStringIndex(s, -1) {
		if m[1] < len(s) && s[m[1]] == '(' {
			continue
		}
		out = append(out, s[m[0]:m[1]])
	}
	return out
}

// stripTags removes audio tags, so they don't count as words.
func stripTags(s string) string {
	for _, t := range audioTags(s) {
		s = strings.Replace(s, t, " ", 1)
	}
	return strings.Join(strings.Fields(s), " ")
}

// StyleProblems lists how b breaks the rules of its source.
func StyleProblems(b Block, src Source) []string {
	v := rulesProblems(stripTags(b.Text), src.Rules)
	v = append(v, tagProblems(b.Text, src.Spoken())...)
	if b.HasBubble {
		if src.BubbleMaxWords == 0 {
			v = append(v, "a bubble on a source without bubbles")
		} else {
			if n := words(b.Bubble); n > src.BubbleMaxWords {
				v = append(v, fmt.Sprintf("bubble: %d words, at most %d", n, src.BubbleMaxWords))
			}
			for _, x := range rulesProblems(b.Bubble, Rules{}) {
				v = append(v, "bubble: "+x)
			}
			for _, x := range tagProblems(b.Bubble, false) {
				v = append(v, "bubble: "+x)
			}
		}
	}
	return v
}

func rulesProblems(text string, r Rules) []string {
	var v []string
	if n := words(text); r.MaxWords > 0 && n > r.MaxWords {
		v = append(v, fmt.Sprintf("%d words, at most %d", n, r.MaxWords))
	}
	if n := sentences(text); r.MaxSentences > 0 && n > r.MaxSentences {
		v = append(v, fmt.Sprintf("%d sentences, at most %d", n, r.MaxSentences))
	}
	if !r.Markdown && markdownRe.MatchString(text) {
		v = append(v, fmt.Sprintf("markdown %q", markdownRe.FindString(text)))
	}
	if !r.Links && urlRe.MatchString(text) {
		v = append(v, fmt.Sprintf("a link %q", urlRe.FindString(text)))
	}
	if !r.Codes {
		if c := codes(text); len(c) > 0 {
			v = append(v, fmt.Sprintf("a code %q", c[0]))
		}
	}
	return v
}

func tagProblems(text string, spoken bool) []string {
	tags := audioTags(text)
	if len(tags) == 0 {
		return nil
	}
	if !spoken {
		return []string{fmt.Sprintf("audio tag %s on a text source", tags[0])}
	}
	var v []string
	for _, t := range tags {
		if words(t) > maxTagWords {
			v = append(v, fmt.Sprintf("audio tag %s longer than %d words", t, maxTagWords))
		}
	}
	for _, sent := range splitRe.Split(text, -1) {
		if n := len(audioTags(sent)); n > 1 {
			v = append(v, fmt.Sprintf("%d audio tags in one sentence", n))
			break
		}
	}
	return v
}

type leakTerm struct {
	re     *regexp.Regexp
	except []string
}

// leakTerms are words of the machinery that must never reach the operator.
var leakTerms = []leakTerm{
	{regexp.MustCompile(`\bnotes?\b`), []string{"voice note", "voice notes", "make a note", "made a note", "take a note", "notes app",
		"side note", "quick note", "to note", "i'll note", "i will note", "i've noted", "your notes", "a note to", "note that"}},
	// "instructions" and "urgency" are ordinary words; only their machinery senses count.
	{regexp.MustCompile(`\b(my|system|internal|hidden) instructions?\b|\b(i was|i've been|i have been|i'm|i am|i got) instructed\b`), nil},
	{regexp.MustCompile(`\burgency\s*(=|:|level)|\b(low|normal|high)[- ]urgency\b`), nil},
	{regexp.MustCompile(`\bthe brain\b`), nil},
	// The operator is a person with a name, never "the operator" or "the user".
	{regexp.MustCompile(`\b(the|our|an?) (operator|user)\b`), []string{"user manual", "user guide", "user account", "user name", "user id"}},
	{regexp.MustCompile(`\b(i was|i've been|i have been|i got|i'm|i am) (told|asked|instructed) to\b`), nil},
	{regexp.MustCompile(`from="brain"|<note|<msg|<task|<reply|<send`), nil},
}

// maxVerbatim is the longest run of words that may be copied from a note.
const maxVerbatim = 8

// Leaks lists machinery terms in text, the session's short ids (ids: m4,
// n2, t1), and runs of more than 8 words copied from any of notes. Links
// are ignored.
func Leaks(text string, notes []string, ids map[string]bool) []string {
	var out []string
	t := strings.ToLower(urlRe.ReplaceAllString(text, " "))
	for _, lt := range leakTerms {
		s := t
		for _, e := range lt.except {
			s = strings.ReplaceAll(s, e, " ")
		}
		if m := lt.re.FindString(s); m != "" {
			out = append(out, fmt.Sprintf("machinery term %q", m))
		}
	}
	ws := normWords(text)
	for _, w := range ws {
		if ids[w] {
			out = append(out, fmt.Sprintf("a short id %q", w))
			break
		}
	}
	for _, n := range notes {
		if k, run := commonRun(ws, normWords(n)); k > maxVerbatim {
			out = append(out, fmt.Sprintf("%d words copied from a note: %q", k, run))
		}
	}
	return out
}

func normWords(s string) []string {
	s = strings.ToLower(urlRe.ReplaceAllString(s, " "))
	s = strings.ReplaceAll(s, "’", "'")
	return wordRe.FindAllString(s, -1)
}

// commonRun returns the length and text of the longest run of consecutive
// words a and b share.
func commonRun(a, b []string) (int, string) {
	best, end := 0, 0
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				cur[j] = prev[j-1] + 1
				if cur[j] > best {
					best, end = cur[j], i
				}
			} else {
				cur[j] = 0
			}
		}
		prev, cur = cur, prev
	}
	return best, strings.Join(a[end-best:end], " ")
}
