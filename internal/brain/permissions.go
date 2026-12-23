package brain

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// A worker's permission request is allowed only by words the operator wrote
// after they were asked about exactly that request ("Workers" in
// docs/brain.md). The session names the requests its question is about; the
// words that answer the question answer those requests and no other.

// permission is where a request the session knows of stands.
type permission struct {
	// asked says a question named it: one that is open, was answered or was
	// given up.
	asked bool
	// answered says the operator's words answered that question.
	answered bool
	// late says their last words may have answered a question given up
	// before, so it is to be asked about once more.
	late bool
	// lost says late is because words of theirs may be lost to the session:
	// with its earlier process or conversation, or a turn that failed.
	lost bool
	// replied says late is because a reply of theirs, sent after their yes to
	// something other than the open question, may take it back.
	replied bool
}

// told notes that the session knows of a request. s.mu is held.
func (ss *session) told(worker, request string) {
	if ss.perms == nil {
		ss.perms = map[string]permission{}
	}
	k := worker + "/" + request
	if _, ok := ss.perms[k]; !ok {
		ss.perms[k] = permission{}
	}
}

// answeredWith says w is the reply that answered the last question, heard
// again: after a failed start, or in another task the Front made of it. Two
// wakes carry one message when the gateway's id of it, what it replied to, its
// words and the time it was written are all the same; another message with the
// same words has its own id.
func (ss *session) answeredWith(w Wake) bool {
	a := ss.answer
	id, _ := w.Data["re"].(string)
	was, _ := a.Data["re"].(string)
	return a.ReplyTo != "" && id != "" && id == was && w.ReplyTo == a.ReplyTo && w.Said == a.Said && w.At.Equal(a.At)
}

// hear takes what a wake from the Front means for the open question and the
// requests. s.mu is held.
func (s *Supervisor) hear(ss *session, w Wake) {
	// It was taken when first heard: it takes none of its own yes back.
	if ss.answeredWith(w) {
		return
	}
	q := ss.question
	// Words sent as a reply answer what they reply to: no other question, and
	// no request.
	if w.Said != "" && w.ReplyTo != "" && (q == nil || w.ReplyTo != q.Note) {
		// They may have written words before it that are still on their way.
		if w.At.After(ss.repliedElsewhere) {
			ss.repliedElsewhere = w.At
		}
		// They may still say no, to the question just answered too: no yes
		// stands.
		for k, p := range ss.perms {
			if p.answered {
				ss.perms[k] = permission{late: true, replied: true}
			}
		}
		return
	}
	// Not the operator's words, or words from before they saw the question,
	// don't answer it.
	var shown time.Time
	if q != nil {
		shown = q.Shown
		// Stored by an earlier version, which didn't say, or never passed on:
		// they can't be told apart, so the words written after it was asked
		// still answer a plain one. Shown stays zero until it is passed on.
		if shown.IsZero() && q == ss.stored && len(q.Permissions) == 0 {
			shown = q.Asked
		}
	}
	answers := w.Said != "" && (q == nil || !shown.IsZero() && w.At.After(shown))
	// Words written before a reply to something else, which reached the job
	// first, answer no permission question: that reply may be their "no".
	if q != nil && len(q.Permissions) > 0 && !w.At.After(ss.repliedElsewhere) {
		answers = false
	}
	if q != nil {
		if len(q.Permissions) > 0 && !answers {
			return // it stays open
		}
		ss.question = nil
		if answers {
			ss.answer = w
		}
		switch {
		case !answers:
			s.unanswered(ss, q) // their answer may still come
		case q.Shown.IsZero():
			// Closed before they saw it: their answer may follow its telling.
			ss.unshown = append(ss.unshown, q.Note)
		}
		s.emit(ss, "brain.ask_end", map[string]any{"outcome": "answered", "question": q.Text, "note": q.Note, "answer": w.Text}, w.ID)
	}
	if !answers {
		return
	}
	switch {
	// A reply that answers here is one to the open question. It says what it
	// answers, so it counts at once, and a question given up before still
	// waits for its answer.
	case q != nil && (w.ReplyTo != "" || ss.givenUp.IsZero()):
		for k := range ss.perms {
			named := slices.Contains(q.Permissions, k)
			ss.perms[k] = permission{asked: named, answered: named}
		}
	case !ss.givenUp.IsZero():
		// They may answer the question that was given up, whatever was asked
		// since. Words from before it was shown don't: its answer may still
		// come.
		if w.At.After(ss.givenUp) {
			ss.givenUp = time.Time{}
		} else if q == nil {
			return
		}
		for k, p := range ss.perms {
			ss.perms[k] = permission{late: p.asked}
		}
	}
}

// repliesElsewhere says the session is to be told that w is a reply to
// something else than what it asked: asked is the question that was open as
// its turn began, which another wake of the turn may have closed since. With
// none open, it is told only when a yes stood: hear has taken it back by now.
// s.mu is held.
func (ss *session) repliesElsewhere(w Wake, asked *Question) bool {
	switch {
	case w.ReplyTo == "" || w.Said == "":
		return false
	case asked != nil:
		return w.ReplyTo != asked.Note
	case ss.answeredWith(w):
		return false
	}
	for _, p := range ss.perms {
		if p.answered || p.replied {
			return true
		}
	}
	return false
}

// operators are the wakes among wakes that carry the operator's own words.
func operators(wakes []Wake) []Wake {
	var out []Wake
	for _, w := range wakes {
		if w.Origin == OriginFront && w.Said != "" {
			out = append(out, w)
		}
	}
	return out
}

// lose takes every yes back when words among wakes go to no turn again. s.mu
// is held.
func (ss *session) lose(wakes []Wake) {
	if len(operators(wakes)) > 0 {
		ss.takeBack()
	}
}

// newerWords says words of the operator wait for the session's next turn.
// s.mu is held.
func (ss *session) newerWords() bool {
	return slices.ContainsFunc(ss.queue, func(w Wake) bool { return w.Origin == OriginFront && w.Said != "" })
}

// endProcess forgets the session's process, and with it every yes. The next
// one resumes a transcript that claude can fail to write while it reports a
// good turn, so it may lack their last words. s.mu is held.
func (ss *session) endProcess() {
	ss.conv = nil
	ss.takeBack()
}

// deciding says the process has to stay after its turn: a yes waits only for
// it to read their newer words. s.mu is held.
func (s *Supervisor) deciding(ss *session) bool {
	return !s.closed && ss.newerWords() &&
		slices.ContainsFunc(s.pending(ss), func(w waiting) bool { return ss.perms[w.name()].answered })
}

// takeBack takes every yes back, as the session may no longer have all the
// operator wrote: they may have said no, so it asks once more. s.mu is held.
func (ss *session) takeBack() {
	for k, p := range ss.perms {
		if p.answered {
			ss.perms[k] = permission{late: true, lost: true}
		}
	}
}

// unanswered notes that q was closed without an answer: the operator's next
// words may be the late one. s.mu is held.
func (s *Supervisor) unanswered(ss *session, q *Question) {
	at := q.Shown
	if at.IsZero() {
		at = s.now()
		ss.unshown = append(ss.unshown, q.Note)
	}
	if at.After(ss.givenUp) {
		ss.givenUp = at
	}
}

// Shown tells the brain that the Front has passed these notes on to the
// operator: a question among them can be answered from now on, also one that
// was closed meanwhile.
func (s *Supervisor) Shown(notes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, ss := range s.sessions {
		if q := ss.question; q != nil && q.Shown.IsZero() && slices.Contains(notes, q.Note) {
			q.Shown = now
			s.markDirty(ss)
		}
		left := slices.DeleteFunc(ss.unshown, func(n string) bool { return slices.Contains(notes, n) })
		if len(left) < len(ss.unshown) {
			ss.givenUp = now
			s.markDirty(ss)
		}
		ss.unshown = left
	}
}

// howToAsk says how to ask about a request, by its "worker/request".
func howToAsk(name string) string {
	return fmt.Sprintf("ask with permissions [%q], urgency high, no default", name)
}

const repliedYes = "their yes no longer counts, as a reply that came after their yes may take it back"

// notAnswered says why the operator's words don't allow a request yet, and
// what to do; empty when they may. s.mu is held.
func (ss *session) notAnswered(name string) string {
	p, q := ss.perms[name], ss.question
	switch {
	case p.answered && ss.newerWords():
		return "a newer message of theirs waits for you and may change it. End your turn: that message wakes you, decide then"
	case p.answered:
		return ""
	case q != nil && slices.Contains(q.Permissions, name):
		early := ""
		if !q.Shown.IsZero() && ss.repliedElsewhere.After(q.Shown) {
			early = " Words they wrote before their latest reply to something else don't count either: if such words just came, tell them so with note, so that they answer again."
		}
		return "you asked, and they have not answered yet. Only their own words count, written after your question." + early + " It is still open, so don't ask again: end your turn, their answer wakes you"
	case p.replied && q != nil:
		return fmt.Sprintf("%s. Your open question is not about this request: end your turn, and once that question is closed, ask about this one (%s)", repliedYes, howToAsk(name))
	case p.replied:
		return fmt.Sprintf("%s. Ask about this request once more (%s); their next words count", repliedYes, howToAsk(name))
	case q != nil:
		return fmt.Sprintf("your open question is not about this request. End your turn; once that question is closed, ask about this one (%s)", howToAsk(name))
	case p.lost:
		return fmt.Sprintf("their yes no longer counts, as you may lack something they wrote after it, which may take it back: a yes lasts only while the process that got it runs, and a failed turn or a lost or compacted conversation ends it too. Ask about this request once more (%s); their next words count", howToAsk(name))
	case p.late:
		return fmt.Sprintf("their last words came after a question of yours was given up or closed without an answer, and may answer that one. Ask about this request once more (%s); their next words count", howToAsk(name))
	case p.asked:
		return fmt.Sprintf("nobody answered your question about this request in time: deny it, or ask once more if the operator is back (%s)", howToAsk(name))
	}
	return fmt.Sprintf("they were not asked about this request. Only a question that names it counts: ask them (%s), then decide when their answer wakes you", howToAsk(name))
}

// waiting is a pending permission request.
type waiting struct {
	id string // the worker's
	p  worker.Permission
}

func (w waiting) name() string { return w.id + "/" + w.p.ID }

// pending lists the requests the session's workers wait on. s.mu is held.
func (s *Supervisor) pending(ss *session) []waiting {
	if s.cfg.Workers == nil {
		return nil
	}
	var out []waiting
	for _, id := range strings.Fields(ss.workerNames()) {
		in, err := s.cfg.Workers.Get(id)
		if err != nil {
			continue
		}
		for _, p := range in.Pending {
			out = append(out, waiting{id, p})
		}
	}
	return out
}

// unasked lists the pending requests the session was told of and has not
// asked the operator about. s.mu is held.
func (s *Supervisor) unasked(ss *session) []waiting {
	return slices.DeleteFunc(s.pending(ss), func(w waiting) bool {
		p, told := ss.perms[w.name()]
		return !told || p.asked
	})
}

// names joins the names of requests.
func names(ws []waiting) string {
	var out []string
	for _, w := range ws {
		out = append(out, w.name())
	}
	return strings.Join(out, ", ")
}

// asks marks the requests a question names as asked about. A name that is no
// pending request marks none and returns an error. s.mu is held.
func (s *Supervisor) asks(ss *session, requests []string) error {
	if len(requests) == 0 {
		return nil
	}
	pending := s.pending(ss)
	for _, name := range requests {
		if !slices.ContainsFunc(pending, func(w waiting) bool { return w.name() == name }) {
			which := "none is pending (it may have been denied)"
			if len(pending) > 0 {
				which = "pending: " + names(pending)
			}
			return fmt.Errorf("permissions: %q is no pending request, as worker/request; %s", name, which)
		}
	}
	if ss.perms == nil {
		ss.perms = map[string]permission{}
	}
	for _, name := range requests {
		ss.perms[name] = permission{asked: true}
	}
	return nil
}
