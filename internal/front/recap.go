package front

import (
	"fmt"
	"strings"
	"time"
)

// recapLines is how much of the conversation a restarted session is told.
const recapLines = 12

// recapLine is a line of the conversation: what the operator said, a brain
// note, or what the persona delivered.
type recapLine struct {
	at     time.Time
	by     string // operator, brain or you
	source string // where it was said or delivered
	kind   string // a delivery's or a note's kind
	thread string // a note's short thread id
	text   string
}

// remember keeps a turn's messages, notes and deliveries for a recap.
func (f *Front) remember(t *turn, out Output) {
	now := f.cfg.Now().In(f.loc)
	for _, id := range t.order {
		if m, ok := t.msgs[id]; ok {
			f.recent = append(f.recent, recapLine{at: m.At, by: "operator", source: m.Source, text: m.Text})
		} else if n, ok := t.notes[id]; ok {
			thread := ""
			if n.Thread != "" && f.threadShort != nil { // nil: no session ever started
				thread = f.shortThread(n.Thread)
			}
			f.recent = append(f.recent, recapLine{at: n.At, by: "brain", kind: n.Kind, thread: thread, text: n.Text})
		}
	}
	for _, d := range out.Deliveries {
		if d.Copy {
			continue // said once
		}
		f.recent = append(f.recent, recapLine{at: now, by: "you", source: d.Target, kind: d.Kind, text: d.Text})
	}
	if len(f.recent) > recapLines {
		f.recent = append([]recapLine(nil), f.recent[len(f.recent)-recapLines:]...)
	}
}

// takeRecap renders the recap for a restarted session's first turn, once.
func (f *Front) takeRecap() string {
	if !f.recap {
		return ""
	}
	f.recap = false
	var b strings.Builder
	b.WriteString("<recap note=\"Your session restarted. The end of the conversation so far, for context only: it has been answered.\">\n")
	for _, l := range f.recent {
		attrs := fmt.Sprintf(" by=%q", l.by)
		if l.source != "" {
			attrs += fmt.Sprintf(" source=%q", attr(l.source))
		}
		if l.kind != "" {
			attrs += fmt.Sprintf(" kind=%q", attr(l.kind))
		}
		if l.thread != "" {
			attrs += fmt.Sprintf(" thread=%q", attr(l.thread))
		}
		fmt.Fprintf(&b, "<line%s at=%q>%s</line>\n", attrs, l.at.In(f.loc).Format(time.TimeOnly), body(l.text))
	}
	b.WriteString("</recap>\n")
	return b.String()
}
