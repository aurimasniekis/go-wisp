package front

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// envelope is one turn as the model sees it: the operator's status (when it
// changed), live-source lines, receipts for started tasks, then messages and
// notes, oldest first. Ids are the session's short ones.
type envelope struct {
	status  Status   // nil when unchanged
	fields  []string // status field order
	live    []liveLine
	started []receipt
	// diverted is what arrived somewhere else than the session sent it.
	diverted []divertedLine
	msgs     []envMsg
	notes    []envNote
}

type liveLine struct {
	source string
	active bool
	said   string // already said on it without a turn (a call's greeting)
}

// receipt tells the model which thread a task it handed over runs on.
type receipt struct {
	re, thread string
}

// divertedLine is the start of a text sent to meant that arrived on source.
type divertedLine struct {
	text, meant, source string
}

// maxDiverted bounds how many of them wait for the next turn.
const maxDiverted = 5

// Elsewhere tells the session with its next turn that a text it sent to meant
// arrived on source instead. It waits for no turn.
func (f *Front) Elsewhere(text, meant, source string) {
	f.divertedMu.Lock()
	defer f.divertedMu.Unlock()
	d := divertedLine{text: excerpt(text), meant: meant, source: source}
	if n := len(f.diverted); n > 0 && f.diverted[n-1] == d {
		return // it is shown in two chats of the app
	}
	f.diverted = append(f.diverted, d)
	f.diverted = f.diverted[max(0, len(f.diverted)-maxDiverted):]
}

func (f *Front) takeDiverted() []divertedLine {
	f.divertedMu.Lock()
	defer f.divertedMu.Unlock()
	out := f.diverted
	f.diverted = nil
	return out
}

type envMsg struct {
	id, source, text string
	topic            string // the title of the app's topic it was written in
	at               time.Time
	sttConf          float64
	reply            *envReply // nil when not a reply
	forwarded        bool
}

// envReply is the note a message was sent as a reply to; without a kind it is a
// reply to something no note is known for, with its text when that is known.
type envReply struct {
	thread, kind, text string
	expired            bool // the question ran out unanswered
}

func (r *envReply) attrs() string {
	switch {
	case r == nil:
		return ""
	case r.kind == "" && r.text == "":
		return ` reply="unknown"`
	case r.kind == "":
		return fmt.Sprintf(` reply="unknown" reply_text=%q`, attr(r.text))
	}
	s := ""
	if r.thread != "" {
		s = fmt.Sprintf(" reply_thread=%q", attr(r.thread))
	}
	s += fmt.Sprintf(" reply_kind=%q reply_text=%q", attr(r.kind), attr(r.text))
	if r.expired {
		s += ` reply_expired="yes"`
	}
	return s
}

type envNote struct {
	id, thread, kind, urgency, via, as, text, content, def, files string
	at, expires                                                   time.Time
	waiting                                                       bool
}

func (e envelope) render() string {
	var b strings.Builder
	if e.status != nil {
		b.WriteString("<operator")
		for _, f := range e.fields {
			if v, ok := e.status[f]; ok {
				fmt.Fprintf(&b, " %s=%q", f, attr(v))
			}
		}
		b.WriteString("/>\n")
	}
	for _, l := range e.live {
		state := "ended"
		if l.active {
			state = "active"
		}
		if l.said != "" {
			fmt.Fprintf(&b, "<status source=%q state=%q said=%q/>\n", attr(l.source), state, attr(l.said))
			continue
		}
		fmt.Fprintf(&b, "<status source=%q state=%q/>\n", attr(l.source), state)
	}
	for _, r := range e.started {
		fmt.Fprintf(&b, "<started re=%q thread=%q/>\n", attr(r.re), attr(r.thread))
	}
	for _, d := range e.diverted {
		fmt.Fprintf(&b, "<arrived source=%q instead_of=%q>%s</arrived>\n", attr(d.source), attr(d.meant), body(d.text))
	}
	type line struct {
		at    time.Time
		order int
		text  string
	}
	var lines []line
	for _, m := range e.msgs {
		conf := ""
		if m.sttConf > 0 {
			conf = fmt.Sprintf(` stt_conf="%.2f"`, m.sttConf)
		}
		if m.forwarded {
			conf += ` forwarded="yes"`
		}
		topic := ""
		if m.topic != "" {
			topic = fmt.Sprintf(" topic=%q", attr(m.topic))
		}
		lines = append(lines, line{m.at, len(lines), fmt.Sprintf("<msg id=%q source=%q%s at=%q%s%s>%s</msg>",
			attr(m.id), attr(m.source), topic, m.at.Format(time.TimeOnly), conf, m.reply.attrs(), body(m.text))})
	}
	for _, n := range e.notes {
		thread := ""
		if n.thread != "" {
			thread = fmt.Sprintf(" thread=%q", attr(n.thread))
		}
		extra := ""
		if n.via != "" {
			extra += fmt.Sprintf(" via=%q", attr(n.via))
		}
		if n.as != "" {
			extra += fmt.Sprintf(" as=%q", attr(n.as))
		}
		if n.waiting {
			extra += ` waiting="yes"`
		}
		if n.def != "" {
			extra += fmt.Sprintf(" default=%q", attr(n.def))
		}
		if n.files != "" {
			extra += fmt.Sprintf(" files=%q", attr(n.files))
		}
		if !n.expires.IsZero() {
			extra += fmt.Sprintf(" expires=%q", expiry(n.expires, n.at))
		}
		text := body(n.text)
		if n.content != "" {
			text += "\n<content>" + body(n.content) + "</content>"
		}
		lines = append(lines, line{n.at, len(lines), fmt.Sprintf("<note id=%q from=\"brain\"%s kind=%q urgency=%q%s at=%q>%s</note>",
			attr(n.id), thread, attr(n.kind), attr(n.urgency), extra, n.at.Format(time.TimeOnly), text)})
	}
	slices.SortStableFunc(lines, func(a, b line) int {
		return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.order, b.order))
	})
	for _, l := range lines {
		b.WriteString(l.text)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

var (
	bodyEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	attrEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "'")
)

func body(s string) string { return bodyEscaper.Replace(strings.TrimSpace(s)) }

func attr(s string) string { return attrEscaper.Replace(s) }

// retryText sends a malformed answer back with what was wrong.
func retryText(problems []string) string {
	return "<retry>Your last answer was not delivered: " + bodyEscaper.Replace(strings.Join(problems, "; ")) +
		". Answer the same messages and notes again, complete, in blocks only.</retry>"
}

// expiry renders when a question expires: the time on the note's day, or
// the weekday and time on a later day.
func expiry(t, at time.Time) string {
	t = t.In(at.Location())
	if y, m, d := t.Date(); y == at.Year() && m == at.Month() && d == at.Day() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}
