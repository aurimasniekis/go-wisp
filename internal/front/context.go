package front

import (
	"fmt"
	"strings"
	"time"
)

// Context is what the iOS app's chat a message is written in was about: a topic,
// or the running talk of the Quick Chat (docs/ios-app.md, "What the Front is
// told"). One session hears every chat, so it is told where it hasn't been.
type Context struct {
	// Key names the topic or the talk: a session gets each once, and again after
	// contextAge messages of others.
	Key string
	// Talk is the key of the talk that all of Lines are from: a session that was
	// told of that, or heard it, has them.
	Talk  string
	Topic bool // a topic, with its Title
	Title string
	Small bool // the topic for small things: many short talks
	Lines []ContextLine
	Jobs  []ContextJob // the brain's jobs asked there, the last one first
	// Before is the talk before, for the first message of a new one.
	Before *Context
}

// ContextJob is one of the brain's jobs asked in a chat.
type ContextJob struct {
	Thread string
	// Is says what the job is, in a few words on one line; "" when not known.
	Is string
}

// ContextLine is a message of it that was dealt with.
type ContextLine struct {
	Own  bool // the assistant's
	At   time.Time
	Text string
}

// contextAge is after how many messages of other chats a session is told again.
const contextAge = 20

// context renders what the session has to be told of where m was written. f.mu is
// held.
func (f *Front) context(m Msg) string {
	c := m.Context
	if c == nil {
		return ""
	}
	had := func(key string) bool {
		n, ok := f.told[key]
		return ok && f.nMsg-n <= contextAge
	}
	out := ""
	if !had(c.Key) && !had(c.Talk) {
		if out = f.renderContext(c); out == "" && c.Before != nil && !had(c.Before.Key) {
			out = f.renderEarlier(c.Before) // only its end: its topic is told of in full
		}
	}
	f.told[c.Key] = f.nMsg
	return out
}

func (f *Front) renderContext(c *Context) string {
	if len(c.Lines)+len(c.Jobs) == 0 {
		return ""
	}
	tag, attrs, note := "talk", "", "The end of the talk this message goes on with"
	if c.Topic {
		tag, attrs, note = "topic", fmt.Sprintf(" title=%q", attr(topicTitle(c.Title))), "A talk the operator keeps apart from the others. Its end"
		if c.Small {
			note = "Short talks about different things, kept in one place. Their end"
		}
	}
	if len(c.Jobs) > 0 {
		jobs := make([]string, len(c.Jobs))
		for i, j := range c.Jobs {
			jobs[i] = f.shortThread(j.Thread)
			if j.Is != "" {
				// ";" keeps the jobs apart, so none has one of its own: it goes
				// before the escaping, which writes some.
				jobs[i] += ": " + attr(strings.ReplaceAll(j.Is, ";", ","))
			}
		}
		attrs += fmt.Sprintf(" jobs=%q", strings.Join(jobs, "; "))
	}
	return f.contextBlock(tag, attrs, note+", for context only: it has been answered.", c.Lines)
}

func (f *Front) renderEarlier(c *Context) string {
	attrs := ""
	if c.Topic {
		attrs = fmt.Sprintf(" title=%q", attr(topicTitle(c.Title)))
	}
	return f.contextBlock("earlier", attrs, "The end of another talk, which is over. Use it only if they refer to it.", c.Lines)
}

func (f *Front) contextBlock(tag, attrs, note string, lines []ContextLine) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<%s%s note=%q>\n", tag, attrs, note)
	for _, l := range lines {
		by := "operator"
		if l.Own {
			by = "you"
		}
		fmt.Fprintf(&b, "<line by=%q at=%q>%s</line>\n", by, l.At.In(f.loc).Format("Mon 2 Jan 15:04"), body(l.Text))
	}
	fmt.Fprintf(&b, "</%s>\n", tag)
	return b.String()
}

// topicOf is the title of the topic m was written in; "" for none.
func topicOf(m Msg) string {
	if m.Context == nil || !m.Context.Topic {
		return ""
	}
	return topicTitle(m.Context.Title)
}

func topicTitle(title string) string {
	if title == "" {
		return "no title yet"
	}
	return title
}
