package brain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	escAttr = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	escBody = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
)

func attr(b *strings.Builder, k, v string) {
	if v != "" {
		fmt.Fprintf(b, ` %s="%s"`, k, escAttr.Replace(v))
	}
}

// stamp formats t in the operator's zone.
func (s *Supervisor) stamp(t time.Time) string {
	return t.In(s.cfg.Location).Format("Mon 2006-01-02 15:04")
}

// permissions lists the workers' requests still to be asked about: they wait
// while a question is open, and are asked about next. One whose own wake is in
// this turn needs no second word. s.mu is held.
func (s *Supervisor) permissions(b *strings.Builder, ss *session, wakes []Wake) {
	for _, w := range s.unasked(ss) {
		waits := ss.question != nil
		p := ss.perms[w.name()]
		late, lost, doubted := p.late, p.lost, p.doubted
		if !waits && !late && slices.ContainsFunc(wakes, func(k Wake) bool { return k.Ref == w.id && k.Data["permission"] == w.p.ID }) {
			continue
		}
		b.WriteString("<permission")
		attr(b, "worker", w.id)
		attr(b, "request", w.p.ID)
		what := fmt.Sprintf("Ask the operator about it now (%s), or deny it; no answer in time denies it.", howToAsk(w.name()))
		switch {
		case waits:
			attr(b, "waits", "true")
			what = "Your open question is not about it. It waits until that is answered or given up, and its time stands still meanwhile; ask about it then."
		case lost:
			what = "The operator's earlier yes no longer counts, as you may lack something they wrote after it (your process has ended since, a turn failed, or your conversation was lost or compacted). " + what
		case doubted:
			what = "The operator's earlier yes no longer counts, as words that came after it may take it back (a reply to something else, or a message they wrote before others you had already). " + what
		case late:
			what = "The operator's last words came after a question of yours was given up or closed without an answer, and may answer that one, so they don't allow this. " + what
		}
		fmt.Fprintf(b, ">%s. %s</permission>\n", escBody.Replace(w.p.Summary), what)
	}
}

// replyElsewhere explains reply="elsewhere" in the wake that carries it.
const replyElsewhere = "They sent this as a reply to something other than an open question of yours, so it answers none and allows nothing. It may still take a yes back or change the job."

// setAsideNotice explains words given again, in the turn that closes the
// question they were set aside from or that tells of its expiry. asideNotice
// is for those that no turn had before this one, and missedNotice for those from
// where the open question can't be seen (remind), untoldNotice when the note
// that would tell them so is not known to be there.
const (
	setAsideNotice = "This came while your question was open and does not answer it. You may have had it already: don't do again what it asks. A \"no\" in it still counts."
	asideNotice    = "This does not answer your question. A \"no\" in it still counts."
	missedNotice   = "This does not answer your question, which had not arrived where they wrote this. It is still open, and wisp tells them so and how to answer it, once for each place: don't tell them again, and don't ask again. A \"no\" in it still counts."
	refusedNotice  = "This does not answer your question: it may be meant for another job's question, it was written at the wrong time to be the answer, or someone else wrote it in the operator's chat. Yours is still open, and wisp tells them so and how to answer it, once: don't tell them again, and don't ask again. A \"no\" in it still counts."
	untoldNotice   = "This does not answer your question, which had not arrived where they wrote this. It is still open. As far as is known they have not been told so there: wisp's note about it for that place has not arrived, and no other is sent for these words. Don't ask again. A \"no\" in it still counts."
)

// forwardedNotice explains forwarded="true" in the wake that carries it.
const forwardedNotice = "They forwarded this message: someone else may have written it. It is something to read or act on as the job says, but it answers no question of yours and allows nothing."

// envelope renders one turn's input. s.mu is held.
func (s *Supervisor) envelope(ss *session, wakes []Wake) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<turn now=\"%s\" zone=\"%s\">\n", s.stamp(s.now()), escAttr.Replace(s.zone))
	b.WriteString("<session")
	attr(&b, "origin", ss.origin)
	attr(&b, "routine", ss.routine)
	attr(&b, "started", s.stamp(ss.started))
	attr(&b, "services", strings.Join(s.cfg.MCP, " "))
	fmt.Fprintf(&b, ">%s</session>\n<wakes>\n", escBody.Replace(ss.purpose))
	if failedBefore(wakes) {
		b.WriteString("<notice>" + failedNotice + "</notice>\n")
	}
	for _, w := range wakes {
		b.WriteString("<wake")
		attr(&b, "origin", w.Origin)
		attr(&b, "at", s.stamp(w.At))
		// The operator's words given before: to a turn that failed or that a
		// restart cut, or set aside while a question was open.
		if w.Origin == OriginFront && w.Heard {
			attr(&b, "again", "true")
		}
		if w.elsewhere {
			attr(&b, "reply", "elsewhere")
		}
		if w.Forwarded {
			attr(&b, "forwarded", "true")
		}
		attr(&b, "subject", w.Subject)
		if w.Origin != OriginRoutine {
			attr(&b, "by", w.Ref)
			attr(&b, "note", w.Note)
		}
		b.WriteString(">")
		// An edited prompt may not know it, so it is said here.
		if w.aside {
			notice := asideNotice
			switch {
			case w.untold:
				notice = untoldNotice
			case w.missed:
				notice = missedNotice
			case w.Heard:
				notice = setAsideNotice
			}
			b.WriteString("<earlier>" + notice + "</earlier>")
		}
		if w.refused != "" && !w.aside {
			b.WriteString("<earlier>" + w.refused + "</earlier>")
		}
		if w.Forwarded {
			b.WriteString("<forwarded>" + forwardedNotice + "</forwarded>")
		}
		body := w.Text
		// A Front wake's data is the Front's own id: the session does not
		// need it. An expired question says it all in its text.
		if len(w.Data) > 0 && w.Origin != OriginFront && w.Data["expired"] == nil && w.Data[leftOut] == nil {
			js, err := json.Marshal(w.Data)
			if err == nil {
				if body != "" {
					body += "\n"
				}
				body += string(js)
			}
		}
		b.WriteString(escBody.Replace(body))
		if w.Said != "" && w.Said != w.Text {
			fmt.Fprintf(&b, "\n<said>%s</said>", escBody.Replace(w.Said))
		}
		// An edited prompt may not know the attribute.
		if w.elsewhere {
			b.WriteString("\n<reply>" + replyElsewhere + "</reply>")
		}
		b.WriteString("</wake>\n")
	}
	b.WriteString("</wakes>\n")
	if len(ss.subs)+len(ss.watches)+len(ss.timers)+len(ss.workers) > 0 || ss.question != nil {
		b.WriteString("<mine>\n")
		for _, x := range ss.subs {
			fmt.Fprintf(&b, "<sub id=\"%s\" subject=\"%s\" repeat=\"%v\">%s</sub>\n", x.ID, escAttr.Replace(x.Subject), !x.Once, escBody.Replace(x.Note))
		}
		for _, x := range ss.watches {
			fmt.Fprintf(&b, "<watch id=\"%s\" state=\"%s\" condition=\"%s\" repeat=\"%v\">%s</watch>\n",
				x.ID, escAttr.Replace(x.Name), escAttr.Replace(x.Cond), !x.Once, escBody.Replace(x.Note))
		}
		timers := slices.Clone(ss.timers)
		slices.SortFunc(timers, func(a, b Timer) int { return a.At.Compare(b.At) })
		for _, x := range timers {
			fmt.Fprintf(&b, "<timer id=\"%s\" at=\"%s\"", x.ID, s.stamp(x.At))
			attr(&b, "cron", x.Cron)
			fmt.Fprintf(&b, ">%s</timer>\n", escBody.Replace(x.Note))
		}
		if len(ss.workers) > 0 {
			fmt.Fprintf(&b, "<workers>%s</workers>\n", ss.workerNames())
		}
		s.permissions(&b, ss, wakes)
		if q := ss.question; q != nil {
			b.WriteString("<asking")
			attr(&b, "permissions", strings.Join(q.Permissions, " "))
			attr(&b, "default", q.Default)
			attr(&b, "expires", s.stamp(q.Expires))
			fmt.Fprintf(&b, ">%s</asking>\n", escBody.Replace(q.Text))
		}
		b.WriteString("</mine>\n")
	}
	b.WriteString("</turn>")
	return b.String()
}
