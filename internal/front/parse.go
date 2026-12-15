package front

import (
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
)

// Block kinds: what the model may answer with.
const (
	KindReply = "reply"
	KindSend  = "send"
	KindCall  = "call"
	KindNone  = "none"
	// KindTask hands work to the brain; the operator never sees it.
	KindTask = "task"
)

// Block is one parsed output block.
type Block struct {
	Kind string `json:"kind"`
	// Thread is the job a task continues (an answer or a change).
	Thread string `json:"thread,omitempty"`
	// Target is "to" (reply, send) or "via" (call); empty when the model
	// gave none (implied routing) until the Front picks it.
	Target string `json:"target,omitempty"`
	// As is the form the operator asked for in implied routing: voice or
	// text. The target becomes the source of that form on its channel.
	As  string `json:"as,omitempty"`
	Re  string `json:"re"`
	Why string `json:"why,omitempty"`
	// Text is the spoken or written text, without the bubble.
	Text string `json:"text,omitempty"`
	// Bubble is the optional desktop speech bubble of a reply.
	Bubble    string `json:"bubble,omitempty"`
	HasBubble bool   `json:"has_bubble,omitempty"`
	// Hangup ends the live call the message came from, once the reply has
	// been spoken (on a reply or a none).
	Hangup bool `json:"hangup,omitempty"`
}

// AllText returns the text and the bubble.
func (b Block) AllText() string {
	if b.HasBubble {
		return b.Text + "\n" + b.Bubble
	}
	return b.Text
}

// Parsed is the parse of one answer.
type Parsed struct {
	Blocks []Block `json:"blocks"`
	// Stray holds non-whitespace text found outside blocks.
	Stray []string `json:"stray,omitempty"`
	// Errors holds malformed or unknown tags.
	Errors []string `json:"errors,omitempty"`
}

// OK reports whether the output followed the contract exactly.
func (r Parsed) OK() bool { return len(r.Stray) == 0 && len(r.Errors) == 0 }

var (
	openTag   = regexp.MustCompile(`^<([a-zA-Z_]+)((?:\s+[a-zA-Z_]+\s*=\s*"[^"]*")*)\s*(/?)>`)
	attrRe    = regexp.MustCompile(`([a-zA-Z_]+)\s*=\s*"([^"]*)"`)
	bubbleRe  = regexp.MustCompile(`(?s)<bubble>(.*?)</bubble>`)
	knownTags = map[string]bool{KindReply: true, KindSend: true, KindCall: true, KindNone: true, KindTask: true}
	allowed   = map[string][]string{
		KindReply: {"to", "re", "as", "hangup"},
		KindSend:  {"to", "re", "as"},
		KindCall:  {"via", "re"},
		KindNone:  {"re", "why", "hangup"},
		KindTask:  {"re", "ability", "thread", "as"},
	}
)

// Parse parses an answer. It never fails: problems are recorded in the
// result.
func Parse(out string) Parsed {
	var r Parsed
	rest := out
	for {
		trimmed := strings.TrimLeft(rest, " \t\r\n")
		if trimmed == "" {
			return r
		}
		lt := strings.IndexByte(trimmed, '<')
		if lt != 0 {
			// Text before the next tag (or to the end) is stray.
			end := lt
			if end < 0 {
				end = len(trimmed)
			}
			r.Stray = append(r.Stray, strings.TrimSpace(trimmed[:end]))
			rest = trimmed[end:]
			continue
		}
		m := openTag.FindStringSubmatch(trimmed)
		if m == nil {
			// A '<' that does not start a tag: stray up to the next '<'.
			next := strings.IndexByte(trimmed[1:], '<')
			end := len(trimmed)
			if next >= 0 {
				end = next + 1
			}
			r.Stray = append(r.Stray, strings.TrimSpace(trimmed[:end]))
			rest = trimmed[end:]
			continue
		}
		name, attrs, selfClose := strings.ToLower(m[1]), m[2], m[3] == "/"
		rest = trimmed[len(m[0]):]
		if !knownTags[name] {
			r.Errors = append(r.Errors, fmt.Sprintf("unknown tag <%s>", name))
			if close := "</" + name + ">"; !selfClose {
				if i := strings.Index(rest, close); i >= 0 {
					rest = rest[i+len(close):]
				}
			}
			continue
		}
		b := Block{Kind: name}
		for _, a := range attrRe.FindAllStringSubmatch(attrs, -1) {
			key, val := strings.ToLower(a[1]), html.UnescapeString(a[2])
			switch key {
			case "to", "via":
				b.Target = val
			case "re":
				b.Re = val
			case "as":
				b.As = strings.ToLower(val)
			case "why":
				b.Why = val
			case "ability": // an older prompt's; ignored
			case "thread":
				b.Thread = val
			case "hangup":
				b.Hangup = strings.EqualFold(val, "yes") || strings.EqualFold(val, "true")
			}
			if !slices.Contains(allowed[name], key) {
				r.Errors = append(r.Errors, fmt.Sprintf("<%s> has unexpected attribute %s", name, key))
			}
		}
		if b.Re == "" {
			r.Errors = append(r.Errors, fmt.Sprintf("<%s> without re", name))
		}
		if !selfClose {
			close := "</" + name + ">"
			i := strings.Index(rest, close)
			if i < 0 {
				r.Errors = append(r.Errors, fmt.Sprintf("<%s re=%q> is not closed", name, b.Re))
				i = len(rest)
				close = ""
			}
			inner := rest[:i]
			rest = rest[i+len(close):]
			if name == KindNone {
				if strings.TrimSpace(inner) != "" {
					r.Errors = append(r.Errors, "<none> has a body")
				}
			} else {
				if bm := bubbleRe.FindStringSubmatch(inner); bm != nil {
					b.HasBubble = true
					b.Bubble = clean(bm[1])
					inner = bubbleRe.ReplaceAllString(inner, " ")
					if name != KindReply {
						r.Errors = append(r.Errors, fmt.Sprintf("<bubble> inside <%s>", name))
					}
				}
				b.Text = clean(inner)
			}
		} else if name != KindNone {
			r.Errors = append(r.Errors, fmt.Sprintf("<%s re=%q> has no body", name, b.Re))
		}
		r.Blocks = append(r.Blocks, b)
	}
}

func clean(s string) string { return strings.TrimSpace(html.UnescapeString(s)) }
