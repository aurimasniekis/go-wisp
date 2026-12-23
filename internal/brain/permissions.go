package brain

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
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
	// answered says the operator's words answered that question, always that
	// the question said it was for the rest of the job.
	answered, always bool
	// late says their last words may have answered a question given up
	// before, so it is to be asked about once more.
	late bool
	// lost says late is because words of theirs may be lost to the session:
	// with its earlier process or conversation, or a turn that failed.
	lost bool
	// doubted says late is because words of theirs came after their yes that
	// may take it back: a reply to something other than the open question, or
	// words they wrote before others that had come already.
	doubted bool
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

// sameMessage says two wakes carry one message of the operator's, as when the
// Front makes two tasks of it: the gateway's id of it, what it replied to, its
// words and the time it was written are all the same. Another message with the
// same words has its own id.
func sameMessage(a, b Wake) bool {
	id, _ := a.Data["re"].(string)
	was, _ := b.Data["re"].(string)
	return id != "" && id == was && a.ReplyTo == b.ReplyTo && a.Said == b.Said && a.At.Equal(b.At)
}

// repliesTo is what w replies to, where a reply to a reminder of the question
// that was open as its turn began is one to that question. The same message
// heard again stays so after the question is closed, as when the Front makes two
// tasks of it: else it would take back its own yes. s.mu is held.
func (ss *session) repliesTo(w Wake, asked *Question) string {
	switch {
	case asked != nil && slices.Contains(asked.Reminders, w.ReplyTo):
		ss.viaReminder, ss.viaQuestion = w, asked.Note
	case w.ReplyTo == "" || !sameMessage(w, ss.viaReminder):
		return w.ReplyTo
	}
	return ss.viaQuestion
}

// answeredWith says w is the reply that answered the last question, heard
// again while it is still the operator's latest message: after other words the
// session would read it as their last.
func (ss *session) answeredWith(w Wake) bool {
	return w.ReplyTo != "" && sameMessage(w, ss.answer) && sameMessage(w, ss.latest)
}

// later says a is after b, in whole seconds: Telegram gives the time of a
// message in those, so within one second nobody can tell which was first.
func later(a, b time.Time) bool { return a.Unix() > b.Unix() }

// setAside keeps words that leave a question about a request open: the turn
// that closes it, or that tells of its expiry, gets them again. The start or
// turn that had them may fail and claude can fail to write its transcript, and
// then a later yes would be all the session has. Not stored: a restart ends the requests.
func (q *Question) setAside(w Wake) {
	if len(q.Permissions) == 0 || w.Said == "" || q.hasAside(w) {
		return
	}
	w.Heard = true
	q.aside = append(q.aside, w)
}

func (q *Question) hasAside(w Wake) bool {
	return q != nil && slices.ContainsFunc(q.aside, func(x Wake) bool { return x.ID == w.ID })
}

// givenAgain returns the words set aside from q as a turn gets them again.
func (q *Question) givenAgain() []Wake {
	out := slices.Clone(q.aside)
	for i := range out {
		out[i].aside = true
		out[i].elsewhere = out[i].ReplyTo != "" && out[i].ReplyTo != q.Note
	}
	return out
}

// missed says that w can't answer q, which counts by place: it is no reply, and
// q had not arrived where they wrote it by then. They may answer what
// they do see there. In a call both times are the clock's own, elsewhere only
// whole seconds count (later).
func (q *Question) missed(w Wake) bool {
	if q == nil || !q.ByPlace || w.Said == "" || w.ReplyTo != "" || w.Forwarded || w.ByOther && len(q.Permissions) > 0 {
		return false
	}
	at, ok := q.Seen[w.Place]
	if ok && w.Place == front.PlaceCall {
		return !w.At.After(at)
	}
	return !ok || !later(w.At, at)
}

// hear takes what a wake from the Front means for the open question and the
// requests. It returns what the session is to be told of words that don't
// answer its question although they are no reply to another. s.mu is held.
func (s *Supervisor) hear(ss *session, w Wake) string {
	// It was taken when first heard: it takes none of its own yes back.
	if ss.answeredWith(w) {
		return ""
	}
	rival := s.rival(ss, w)
	s.wrote(w)
	q := ss.question
	// Words sent as a reply answer what they reply to: no other question, and
	// no request. Forwarded ones are not the operator's own, and someone
	// else's allow nothing.
	elsewhere := w.Said != "" && (w.Forwarded || w.ByOther && (q == nil || len(q.Permissions) > 0) || w.ReplyTo != "" && (q == nil || w.ReplyTo != q.Note))
	// Words can arrive after others they wrote later.
	overtaken := w.Said != "" && !later(w.At, ss.latest.At) && !sameMessage(w, ss.latest)
	if w.Said != "" && later(w.At, ss.latest.At) {
		ss.latest = w
	}
	if elsewhere || overtaken {
		// A reply may say no to the question just answered too, and after
		// overtaken words the session can't tell which were their last: no yes
		// stands.
		for k, p := range ss.perms {
			if p.answered {
				ss.perms[k] = permission{late: true, doubted: true}
			}
		}
	}
	if elsewhere {
		if q != nil {
			q.setAside(w)
			if w.ByOther && !w.Forwarded && len(q.Permissions) > 0 {
				if !q.byOther {
					q.byOther = true
					s.stillOpen(ss, q, w, "it was written in your chat by an account that isn't linked to you, and only you can allow this",
						"If it is your own account, link it to yourself on the console's Accounts page, then say the answer again. Or answer on Telegram or in the app.")
				}
				return refusedNotice
			}
		}
		return ""
	}
	if q.missed(w) {
		q.setAside(w)
		return "" // it stays open
	}
	// Not the operator's words, or words from before they saw the question,
	// don't answer it.
	var shown time.Time
	if q != nil {
		shown = q.Shown
		// Stored by an earlier version, which didn't say, or never passed on:
		// they can't be told apart, so the words written after it was asked
		// still answer a plain one. Shown stays zero until it is passed on. Not
		// from the iOS app: its gateway tells of every question the app has.
		if shown.IsZero() && q == ss.stored && len(q.Permissions) == 0 && w.Place != front.ChannelApp {
			shown = q.Asked
		}
		// What they reply to has arrived, whatever was reported of the question
		// since: a send refused later, or the second half of a long one.
		if shown.IsZero() && w.ReplyTo != "" && w.ReplyTo == q.Note {
			shown = q.Asked
		}
	}
	// By place it is known by now that they saw it (missed).
	answers := w.Said != "" && (q == nil || q.ByPlace || !shown.IsZero() && later(w.At, shown))
	if q != nil {
		// What overtook them while it is open was a reply to something else,
		// which may be their "no".
		if len(q.Permissions) > 0 && (!answers || overtaken) {
			q.setAside(w)
			switch { // it stays open
			case w.Said == "" || q.Shown.IsZero():
				return ""
			case !answers:
				return s.mistimed(ss, q, w, "you wrote it before the question arrived")
			}
			return s.mistimed(ss, q, w, "it came in after a message you wrote later, or at the same time")
		}
		if len(q.Permissions) > 0 && w.ReplyTo == "" && (q.check != nil && !q.checked(w) || rival != "") {
			q.setAside(w)
			return s.whichQuestion(ss, q, w, rival)
		}
		ss.question = nil
		ss.closed, ss.closedAt = q, s.now()
		if answers {
			ss.answer, ss.answerTo = w, q.Text
			ss.closedAt = w.At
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
		return ""
	}
	switch {
	// A reply that answers here is one to the open question. It says what it
	// answers, so it counts at once, and a question given up before still
	// waits for its answer.
	case q != nil && (w.ReplyTo != "" || ss.givenUp.IsZero()):
		for k := range ss.perms {
			named := slices.Contains(q.Permissions, k)
			ss.perms[k] = permission{asked: named, answered: named, always: named && q.always}
		}
	case !ss.givenUp.IsZero():
		// They may answer the question that was given up, whatever was asked
		// since. Words from before it was shown don't: its answer may still
		// come.
		if later(w.At, ss.givenUp) && !w.ByOther {
			ss.givenUp = time.Time{}
		} else if q == nil {
			return ""
		}
		for k, p := range ss.perms {
			ss.perms[k] = permission{late: p.asked}
		}
	}
	return ""
}

// rivalAge is how long plain words can still be meant for a question after it
// was last shown where they are written, or after it ran out.
const rivalAge = time.Hour

// times say when q was first and last shown in place, a reminder of
// it included; zero when it wasn't. byPlace is as Question.ByPlace: then it is
// so only where it is known to have arrived.
func (q *Question) times(place string, byPlace bool) (first, last time.Time) {
	first, seen := q.Seen[place]
	last = q.RemindedAt[place]
	switch {
	case seen:
	case !byPlace && len(q.Seen) == 0: // nobody knows where it arrived
		first = q.Shown
		for _, t := range q.RemindedAt {
			if t.After(last) {
				last = t
			}
		}
	default:
		first = last
	}
	if last.Before(first) {
		last = first
	}
	return first, last
}

// shownTo says when q was first shown where w was written, and whether w may be
// meant for it: that was before w, and the last time at most an hour before.
func (q *Question) shownTo(w Wake, byPlace bool) (at time.Time, ok bool) {
	at, last := q.times(w.Place, byPlace)
	return at, !at.IsZero() && !later(at, w.At) && w.At.Unix()-last.Unix() <= int64(rivalAge/time.Second)
}

// rival returns a question of another job that plain words may be meant for:
// one shown where they were written (shownTo) that is open or was when they
// were, or one closed without an answer in the last hour with no words of
// theirs since. Once the operator was asked which question they mean, only one
// shown after that counts. The Front chooses the job words go to, and can choose
// the wrong one. Empty: there is none. s.mu is held.
func (s *Supervisor) rival(ss *session, w Wake) string {
	if w.Said == "" || w.ReplyTo != "" || w.Forwarded || w.ByOther {
		return ""
	}
	byPlace := false
	var asked time.Time // which question they mean
	if ss != nil && ss.question != nil {
		byPlace = ss.question.ByPlace
		if c := ss.question.check; c != nil && ss.question.checked(w) {
			if asked = c.Shown; byPlace {
				asked = c.Seen[w.Place]
			}
		}
	}
	since := func(shown time.Time) bool { return !later(asked, shown) }
	for _, th := range s.order {
		x := s.sessions[th]
		if x == ss {
			continue
		}
		if q := x.question; q != nil {
			if at, ok := q.shownTo(w, byPlace); ok && since(at) {
				return q.Text
			}
		}
		if q := x.closed; q != nil && !later(w.At, x.closedAt) {
			if at, ok := q.shownTo(w, byPlace); ok && since(at) {
				return q.Text
			}
		}
		if r := x.ranOut; r.text != "" && s.now().Sub(r.at) <= rivalAge && (r.since.ID == "" || sameMessage(w, r.since)) {
			text, at := r.text, r.at
			switch {
			case r.q != nil:
				if at, _ = r.q.times(w.Place, byPlace); at.IsZero() && !byPlace {
					at = r.q.Shown
				}
			case byPlace: // it may never have arrived there
				text = "one of another job that ran out"
			}
			if !at.IsZero() && since(at) {
				return text
			}
		}
		if asked.IsZero() && x.answer.ReplyTo == "" && sameMessage(w, x.answer) {
			return x.answerTo // the Front gave the message to both
		}
	}
	return ""
}

// wrote notes the operator's own words: a question that ran out before them no
// longer waits for its answer. s.mu is held.
func (s *Supervisor) wrote(w Wake) {
	if w.Said == "" || w.Forwarded || w.ByOther {
		return
	}
	for _, x := range s.sessions {
		if x.ranOut.text != "" && x.ranOut.since.ID == "" && later(w.At, x.ranOut.at) {
			x.ranOut.since = w
			s.markDirty(x)
		}
	}
}

// checked says w was written after the note that asked which question they
// meant arrived, by the rules of the question itself.
func (q *Question) checked(w Wake) bool {
	c := *q.check
	if c.ByPlace = q.ByPlace; c.ByPlace {
		return !c.missed(w)
	}
	return !c.Shown.IsZero() && later(w.At, c.Shown)
}

// whichQuestion tells the operator, naming the open question, that w does not
// answer it as it may be meant for rival: once, and again only for a question
// shown after they were told, or once more for a place when the note is known to
// have arrived in others only. It returns what the session is told. s.mu is held.
func (s *Supervisor) whichQuestion(ss *session, q *Question, w Wake, rival string) string {
	first := q.check == nil || q.checked(w)
	if !first && !q.checkedElsewhere(w.Place) {
		return refusedNotice
	}
	if rival == "" { // no longer in the way
		rival = q.check.Text
	}
	id := s.stillOpen(ss, q, w, fmt.Sprintf("it may be meant for another question: %s", rival),
		"To answer the first one, say the answer again now, or reply to this message or to the question.")
	if first {
		q.check = &Question{Text: rival, Note: id}
		return refusedNotice
	}
	q.check.Reminders = append(q.check.Reminders, id)
	q.check.Reminded = append(q.check.Reminded, w.Place)
	return refusedNotice
}

// checkedElsewhere says the note that asked which question they meant has
// arrived, but not in place, for which it wasn't written again yet.
func (q *Question) checkedElsewhere(place string) bool {
	c := q.check
	_, here := c.Seen[place]
	return q.ByPlace && len(c.Seen) > 0 && !here && !slices.Contains(c.Reminded, place)
}

// checkedBy says one of notes asked them which question they meant.
func (q *Question) checkedBy(notes []string) bool {
	return q.check != nil && slices.ContainsFunc(notes, func(n string) bool {
		return n == q.check.Note || slices.Contains(q.check.Reminders, n)
	})
}

// mistimed tells the operator once that w does not answer q because of when it
// was written. It returns what the session is told. s.mu is held.
func (s *Supervisor) mistimed(ss *session, q *Question, w Wake, why string) string {
	if !q.mistimed && w.ReplyTo == "" {
		q.mistimed = true
		s.stillOpen(ss, q, w, why, "If that was your answer, say it again, or reply to this message or to the question.")
	}
	return refusedNotice
}

// stillOpen notes for the operator that q is still open, why w doesn't answer
// it and what does, and records it. A reply to the note is one to q. It returns
// the note's id. s.mu is held.
func (s *Supervisor) stillOpen(ss *session, q *Question, w Wake, why, how string) string {
	now := s.now()
	// The Front passes it on as it is when it can't say it itself.
	n := front.Note{ID: trace.NewID(now), Thread: ss.thread, Kind: front.NoteTell, Urgency: q.Urgency, At: now, Reminds: q.Note,
		Text: fmt.Sprintf("This question is still open: %s\nThe message %q doesn't count as its answer, because %s.\n%s", q.Text, clip(w.Said, 100), strings.TrimRight(why, "."), how)}
	q.Reminders = append(slices.Clip(q.Reminders), n.ID)
	ss.notes++
	s.emit(ss, "brain.problem", map[string]any{"error": "the operator's words don't answer the open question: " + why, "question": q.Text, "wake": w.ID}, w.ID)
	s.emit(ss, "brain.note", n, w.ID)
	ss.outbox = append(ss.outbox, n)
	return n.ID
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
		if p.answered || p.doubted {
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
	if !q.Shown.IsZero() {
		ss.setRanOut(q.Text, s.now(), q)
	}
	at := q.Shown
	if at.IsZero() {
		at = s.now()
		ss.unshown = append(ss.unshown, q.Note)
	}
	if at.After(ss.givenUp) {
		ss.givenUp = at
	}
}

func (ss *session) setRanOut(text string, at time.Time, q *Question) {
	ss.ranOut.text, ss.ranOut.at, ss.ranOut.since, ss.ranOut.q = text, at, Wake{}, q
}

// Unshown takes Shown back for notes whose delivery failed: the operator can't
// answer a question that has arrived nowhere. A lost note that asked which
// question they meant is written again when it is needed.
func (s *Supervisor) Unshown(notes ...string) {
	s.questions(notes, func(q *Question) {
		if len(q.Seen) == 0 {
			q.Shown = time.Time{}
		}
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.sessions {
		if q := ss.question; q != nil && q.checkedBy(notes) && len(q.check.Seen) == 0 {
			q.check = nil
		}
	}
}

// Shown tells the brain that the Front has passed these notes on to the
// operator: a question among them can be answered from now on, also one that
// was closed meanwhile.
func (s *Supervisor) Shown(notes ...string) {
	s.reminded("", notes)
	s.shown(notes, false)
}

// ShownLate is Shown for notes that arrived on source only now, although Shown
// may have said so before: words written there until now answer none of them.
func (s *Supervisor) ShownLate(source string, notes ...string) {
	s.Seen(source, notes...)
	s.shown(notes, true)
}

// Seen tells the brain that these notes have arrived on source: a question among
// them can be answered from there by words written from now on. For that the
// first time counts. A question that arrives there once more was told again.
func (s *Supervisor) Seen(source string, notes ...string) { s.seen(source, true, notes) }

// Reported is Seen for notes that may have been there before the brain heard of
// it, as the app reports them at a start: nobody was told anew.
func (s *Supervisor) Reported(source string, notes ...string) { s.seen(source, false, notes) }

func (s *Supervisor) seen(source string, told bool, notes []string) {
	at, now := s.place(source), s.now()
	s.arrived(notes)
	s.questions(notes, func(q *Question) {
		if _, ok := q.Seen[at]; ok {
			if told {
				q.again(at, now)
			}
			return
		}
		seen := map[string]time.Time{at: now}
		maps.Copy(seen, q.Seen)
		q.Seen = seen
	})
	s.reminded(at, notes)
	s.shown(notes, false)
}

// again notes that q was told again in place.
func (q *Question) again(place string, now time.Time) {
	at := map[string]time.Time{}
	maps.Copy(at, q.RemindedAt)
	at[place] = now
	q.RemindedAt = at
}

// reminded notes when the open questions that notes remind of were told again.
// Such a note has the question in it, so in a known place it is shown by it too.
func (s *Supervisor) reminded(place string, notes []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.sessions {
		if q := ss.question; q != nil && slices.ContainsFunc(notes, func(n string) bool { return slices.Contains(q.Reminders, n) }) {
			q.again(place, s.now())
			if q.Shown.IsZero() && place != "" {
				q.Shown = s.now()
			}
			s.markDirty(ss)
		}
	}
}

// arrived notes which of the reminders (remind) are among notes.
func (s *Supervisor) arrived(notes []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.sessions {
		q := ss.question
		if q == nil || !slices.ContainsFunc(notes, func(n string) bool { return q.Unarrived[n] != "" }) {
			continue
		}
		left := maps.Clone(q.Unarrived)
		maps.DeleteFunc(left, func(n, _ string) bool { return slices.Contains(notes, n) })
		q.Unarrived = left
		s.markDirty(ss)
	}
}

func (s *Supervisor) questions(notes []string, change func(*Question)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.sessions {
		q := ss.question
		if q == nil {
			continue
		}
		if slices.Contains(notes, q.Note) {
			change(q)
			s.markDirty(ss)
		}
		if q.checkedBy(notes) {
			change(q.check)
		}
	}
}

func (s *Supervisor) place(source string) string {
	if s.cfg.Place == nil {
		return source
	}
	return s.cfg.Place(source)
}

// byPlace says whether questions count only where they have arrived. It is read
// anew before each turn until it is so: the operator's first message from the iOS
// app may have come since. s.mu is not held.
func (s *Supervisor) byPlace() bool {
	if s.cfg.ByPlace == nil || s.placed.Load() {
		return s.placed.Load()
	}
	ctx, cancel := context.WithTimeout(s.ctx, front.StoreWait)
	defer cancel()
	yes, err := s.cfg.ByPlace(ctx)
	if err != nil {
		if s.ctx.Err() == nil {
			s.cfg.Log.Warn("brain: whether the operator uses the iOS app; questions count by place", "err", err)
		}
		return true
	}
	if yes {
		s.placed.Store(true)
	}
	return yes
}

// remind tells the operator that the open question still is, when words among
// wakes can't answer it only because of where they were written (missed): they
// may take it for answered. It does so once for each place, or they would get
// it for every word there, also while that note is on its way or when it is
// lost: then the session hears that they were not told. A note of the
// session's own could be left out. s.mu is held.
func (s *Supervisor) remind(ss *session, wakes []Wake) {
	q, last := ss.question, -1
	for i, w := range wakes {
		if w.Origin == OriginFront && !w.taken && q.missed(w) {
			wakes[i].missed = true
			if !slices.Contains(q.Reminded, w.Place) {
				last = i
			}
		}
	}
	// The session is told when wisp's note is neither there already nor goes
	// out now.
	for i, w := range wakes {
		if wakes[i].missed && (last < 0 || w.Place != wakes[last].Place) {
			wakes[i].untold = !slices.Contains(q.Reminded, w.Place) || slices.Contains(slices.Collect(maps.Values(q.Unarrived)), w.Place)
		}
	}
	if last < 0 {
		return
	}
	w, now := wakes[last], s.now()
	// The Front passes it on as it is when it can't say it itself.
	n := front.Note{ID: trace.NewID(now), Thread: ss.thread, Kind: front.NoteTell, Urgency: q.Urgency, At: now, Reminds: q.Note,
		Text: fmt.Sprintf("This question is still open: %s\nThe message %q doesn't count as its answer, because the question had not arrived yet where it came from. "+
			"%s", q.Text, clip(w.Said, 100), q.howToAnswer(w.Place))}
	q.Reminders = append(slices.Clip(q.Reminders), n.ID)
	q.Reminded = append(slices.Clip(q.Reminded), w.Place)
	unarrived := map[string]string{n.ID: w.Place}
	maps.Copy(unarrived, q.Unarrived)
	q.Unarrived = unarrived
	ss.notes++
	s.emit(ss, "brain.note", n, w.ID)
	ss.outbox = append(ss.outbox, n)
}

// howToAnswer says what answers q, after words from place did not. Nobody can
// reply to a message in a call, and where a question arrived nowhere only a
// reply counts.
func (q *Question) howToAnswer(place string) string {
	_, here := q.Seen[place] // it came there after those words
	switch {
	case place == front.PlaceCall && here:
		return "To answer it, say the answer again."
	case place == front.PlaceCall && len(q.Seen) > 0:
		return "A call can't reply to a message: to answer it, write the answer where the question was asked, or reply in writing to the question or to this message."
	case place == front.PlaceCall:
		return "As far as is known it has arrived nowhere, and a call can't reply to a message: to answer it, reply in writing to the question or to this message, where you have one of them."
	case len(q.Seen) == 0:
		return "As far as is known it has arrived nowhere, so only a reply counts: reply to this message or to the question."
	}
	return "To answer it, reply to this message or to the question, or write the answer again where the question was asked."
}

func (s *Supervisor) shown(notes []string, late bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, ss := range s.sessions {
		if q := ss.question; q != nil && q.checkedBy(notes) && (late || q.check.Shown.IsZero()) {
			q.check.Shown = now
		}
		if q := ss.question; q != nil && (late && len(q.Seen) < 2 || q.Shown.IsZero()) && slices.Contains(notes, q.Note) {
			q.Shown = now
			if ss.givenUp.After(now) { // the clock was set back
				ss.givenUp = now
			}
			s.markDirty(ss)
		}
		left := slices.DeleteFunc(ss.unshown, func(n string) bool { return slices.Contains(notes, n) })
		if len(left) < len(ss.unshown) {
			ss.givenUp = now
			ss.setRanOut("one that was closed before you saw it", now, nil)
			s.markDirty(ss)
		}
		ss.unshown = left
	}
}

// howToAsk says how to ask about a request, by its "worker/request".
func howToAsk(name string) string {
	return fmt.Sprintf("ask with permissions [%q], urgency high, no default", name)
}

const doubtedYes = "their yes no longer counts, as words that came after it may take it back: a reply to something else, or a message they wrote before others you had already"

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
		if q.check != nil || q.mistimed || q.byOther {
			early = " Words that may be meant for another job's question, that were written before yours arrived or before their latest reply to something else, or that someone else wrote in their chat, don't count: wisp has told them so, and how to answer."
		} else if q.missed(ss.latest) {
			early = " Words from where it had not arrived don't count: if such words just came, wisp tells them so, and how to answer, once for each place."
		} else if !q.Shown.IsZero() && later(ss.latest.At, q.Shown) {
			early = " Words they wrote before their latest reply to something else don't count either: if such words just came, tell them so with note, so that they answer again, as a message of its own or as a reply to the question."
		}
		return "you asked, and they have not answered yet. Only their own words count, written after your question." + early + " It is still open, so don't ask again: end your turn, their answer wakes you"
	case p.doubted && q != nil:
		return fmt.Sprintf("%s. Your open question is not about this request: end your turn, and once that question is closed, ask about this one (%s)", doubtedYes, howToAsk(name))
	case p.doubted:
		return fmt.Sprintf("%s. Ask about this request once more (%s); their next words count", doubtedYes, howToAsk(name))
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
