package brain

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/claudefail"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// retryDelays are the waits before each retry of a start that nobody is
// waiting on ("A start that fails" in docs/brain.md).
var retryDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// retrySpacing is the least time between two retries of different sessions,
// so sessions that failed together don't all start at once.
const retrySpacing = 5 * time.Second

// retryLater schedules the next try of a session whose start failed and left
// wakes it was not given, or gives up after the last one. A start that fails
// while a retry is already scheduled (another wake started it) changes
// nothing. s.mu is held.
func (s *Supervisor) retryLater(ss *session, err error) {
	switch {
	case len(ss.unseen) == 0:
		ss.tries, ss.retryAt = 0, time.Time{}
	case !ss.retryAt.IsZero():
	case ss.tries < len(retryDelays):
		ss.retryAt = s.now().Add(retryDelays[ss.tries])
		ss.tries++
	default:
		s.giveUp(ss, err)
	}
	s.markDirty(ss)
}

// retryTurn gives the wakes of a turn that failed again later, when nobody was
// told anything about them. at is when a retry was due already, as another
// wake started the turn: it stays. s.mu is held.
func (s *Supervisor) retryTurn(ss *session, wakes []Wake, at time.Time, err error) {
	var again []Wake
	for _, w := range wakes {
		if w.Origin == OriginRescue || w.past {
			continue
		}
		w.Heard, w.taken = true, true
		again = append(again, w)
	}
	ss.unseen = append(again, ss.unseen...)
	s.leaveOut(ss)
	if at.After(s.now()) {
		ss.retryAt = at
	}
	s.retryLater(ss, err)
}

// failedNotice goes before the wakes of a turn that failed, given again.
const failedNotice = "Your last turn on this failed. Check what it already did before you do it again."

// failedBefore says wakes has some that a failed turn had, which nothing else
// in the turn says.
func failedBefore(wakes []Wake) bool {
	said := func(w Wake) bool { return w.Origin == OriginRescue || w.Origin == OriginRestart }
	return !slices.ContainsFunc(wakes, said) &&
		slices.ContainsFunc(wakes, func(w Wake) bool { return w.Heard && w.Origin != OriginFront })
}

// waitingRun returns the routine's run that waits for a retry with nothing
// done yet, or nil. s.mu is held.
func (s *Supervisor) waitingRun(routine string) *session {
	for _, th := range slices.Backward(s.order) {
		ss := s.sessions[th]
		if ss.routine == routine && !ss.running && !ss.finished && ss.tries > 0 &&
			slices.ContainsFunc(slices.Concat(ss.unseen, ss.queue), func(w Wake) bool { return w.Origin == OriginRoutine }) {
			return ss
		}
	}
	return nil
}

// leftOut is the key in the data of the wake that names what leaveOut dropped;
// leftMore counts those it does not name.
const (
	leftOut  = "left_out"
	leftMore = "left_out_more"
)

// maxLeftOut bounds the names in that wake.
const maxLeftOut = 20

// leaveOut keeps maxUnseen of the wakes no turn has had, the Front's not
// counted. What came again since goes first, then the oldest. One wake names
// what was dropped, for the session or for the note when it gives up. s.mu is
// held.
func (s *Supervisor) leaveOut(ss *session) {
	kept := func(w Wake) bool { return w.Origin == OriginFront || w.Data[leftOut] != nil }
	more := -maxUnseen
	for _, w := range ss.unseen {
		if !kept(w) {
			more++
		}
	}
	if more <= 0 {
		return
	}
	var gone []Wake
	drop := func(which func(i int, w Wake) bool) {
		var keep []Wake
		for i, w := range ss.unseen {
			if len(gone) < more && !kept(w) && which(i, w) {
				gone = append(gone, w)
			} else {
				keep = append(keep, w)
			}
		}
		ss.unseen = keep
	}
	drop(func(i int, w Wake) bool {
		return slices.ContainsFunc(ss.unseen[i+1:], func(x Wake) bool {
			return x.Origin == w.Origin && x.Ref == w.Ref && x.Subject == w.Subject && x.Text == w.Text && x.Note == w.Note
		})
	})
	repeated := len(gone)
	drop(func(int, Wake) bool { return true })
	s.dropped(ss, gone, tooMany)

	i := slices.IndexFunc(ss.unseen, func(w Wake) bool { return w.Data[leftOut] != nil })
	var names []string
	n := 0
	if i >= 0 {
		names, n = ss.unseen[i].leftOut()
		ss.unseen = slices.Delete(ss.unseen, i, i+1)
	}
	for _, w := range gone[repeated:] {
		switch d := describeLost(w); {
		case d == "" || slices.Contains(names, d):
		case len(names) == maxLeftOut:
			n++
		default:
			names = append(names, d)
		}
	}
	if len(names) == 0 {
		return
	}
	text := "More came while you could not start than is kept. Left out: " + strings.Join(names, "; ")
	if n > 0 {
		text += fmt.Sprintf("; and %d more", n)
	}
	w := Wake{ID: trace.NewID(s.now()), At: s.now(), Origin: OriginSchedule, Thread: ss.thread, taken: true,
		Text: text + ". Tell the operator if one of them matters to them.", Data: map[string]any{leftOut: names, leftMore: n}}
	s.emit(ss, "brain.wake", w)
	ss.unseen = slices.Insert(ss.unseen, 0, w)
}

// leftOut returns what a wake of leaveOut names, and how many it does not.
func (w Wake) leftOut() (names []string, more int) {
	switch v := w.Data[leftOut].(type) {
	case []string:
		names = slices.Clone(v)
	case []any: // saved and loaded
		for _, x := range v {
			if s, ok := x.(string); ok {
				names = append(names, s)
			}
		}
	}
	switch v := w.Data[leftMore].(type) {
	case int:
		more = v
	case float64:
		more = int(v)
	}
	return names, more
}

// retryDue starts a session whose retry is due, one session per
// retrySpacing. s.mu is held and a batch is open.
func (s *Supervisor) retryDue(ss *session, now time.Time) {
	switch {
	case s.closed || ss.retryAt.IsZero() || ss.retryAt.After(now): // closing: it stays saved
	case ss.starting: // the start in flight is the try
		ss.retryAt = time.Time{}
	default:
		if free := s.lastRetry.Add(retrySpacing); len(ss.queue) == 0 && free.After(now) {
			ss.retryAt = free
			return
		}
		s.lastRetry, ss.retryAt = now, time.Time{}
		ss.queue, ss.unseen = append(ss.unseen, ss.queue...), nil
	}
}

// maxLost bounds the things the note of a given-up session lists.
const maxLost = 5

// giveUp drops the wakes no model saw and tells the operator, once, what was
// not done. A session left with nothing to wait for ends. s.mu is held.
func (s *Supervisor) giveUp(ss *session, err error) {
	var lost, dropped []string
	more := 0
	for _, w := range ss.unseen {
		names, n := w.leftOut()
		dropped, more = append(dropped, names...), more+n
		if d := describeLost(w); d != "" && !slices.Contains(lost, d) {
			lost = append(lost, d)
		}
	}
	for _, d := range dropped {
		if !slices.Contains(lost, d) {
			lost = append(lost, d)
		}
	}
	if len(lost) > maxLost {
		lost, more = lost[:maxLost], more+len(lost)-maxLost
	}
	if more > 0 {
		lost = append(lost, fmt.Sprintf("%d more", more))
	}
	if len(lost) == 0 {
		lost = []string{"going on with the job after a restart"}
	}
	what, end, summary := "the brain did not start", "It can be asked for again.", didNotStart
	if slices.ContainsFunc(ss.unseen, func(w Wake) bool { return w.Heard }) {
		what, end, summary = "the brain failed", "Part of it may already be done: check before asking for it again.", keptFailing
	}
	run := slices.ContainsFunc(ss.unseen, func(w Wake) bool { return w.Origin == OriginRoutine })
	if run {
		end += " When its next runs fail too, you are not told again until one works."
	}
	tries := ss.tries
	ss.unseen, ss.tries = nil, 0
	now := s.now()
	if !run || !s.toldOutage(ss) {
		n := front.Note{ID: trace.NewID(now), Thread: ss.thread, Kind: front.NoteTell, Urgency: UrgencyNormal, At: now,
			Text: fmt.Sprintf("Something was not done: %s, and %d retries failed too, because %s. Not done: %s. The job was: %s. %s",
				what, tries, claudefail.Reason(err, now, s.cfg.Location), strings.Join(lost, "; "), clip(ss.purpose, 300), end)}
		ss.notes++
		s.emit(ss, "brain.note", n)
		ss.outbox = append(ss.outbox, n)
	}
	if ss.question == nil && len(ss.subs) == 0 && len(ss.watches) == 0 && len(ss.timers) == 0 && len(ss.workers) == 0 && len(ss.queue) == 0 {
		ss.finished, ss.summary, ss.outcome = true, summary, OutcomeFailed
		s.endSession(ss)
	}
}

// Summaries of a session that ended because its retries failed.
const (
	didNotStart = "did not start"
	keptFailing = "kept failing"
)

func gaveUp(summary string) bool { return summary == didNotStart || summary == keptFailing }

// toldOutage says an earlier run of ss's routine gave up, and none worked
// since: the operator knows. The stored sessions say so after a restart too.
// s.mu is held.
func (s *Supervisor) toldOutage(ss *session) bool {
	for _, th := range slices.Backward(s.order) {
		x := s.sessions[th]
		switch {
		case x == ss || x.routine != ss.routine:
		case x.finished && gaveUp(x.summary):
			return true
		case x.turns > 0 && len(x.unseen) == 0 && !x.running:
			return false // it worked
		}
	}
	return false
}

// describeLost says what a wake that was never delivered asked for; empty
// for the notice of a restart, which asks for nothing of its own.
func describeLost(w Wake) string {
	if w.Data[leftOut] != nil {
		return "" // giveUp names what it does
	}
	if q, ok := w.Data["question"].(string); ok {
		return fmt.Sprintf("going on after the question %q got no answer", clip(q, 200))
	}
	what := w.Note
	if what == "" {
		what = w.Text
	}
	if what == "" {
		what = w.Subject
	}
	switch w.Origin {
	case OriginRestart:
		return ""
	case OriginWorker:
		return "handling a worker's report: " + clip(what, 200)
	}
	return clip(what, 200)
}
