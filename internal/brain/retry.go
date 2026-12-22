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
	var lost []string
	for _, w := range ss.unseen {
		if d := describeLost(w); d != "" && !slices.Contains(lost, d) {
			lost = append(lost, d)
		}
	}
	if more := len(lost) - maxLost; more > 0 {
		lost = append(lost[:maxLost], fmt.Sprintf("%d more", more))
	}
	if len(lost) == 0 {
		lost = []string{"going on with the job after a restart"}
	}
	tries := ss.tries
	ss.unseen, ss.tries = nil, 0
	now := s.now()
	n := front.Note{ID: trace.NewID(now), Thread: ss.thread, Kind: front.NoteTell, Urgency: UrgencyNormal, At: now,
		Text: fmt.Sprintf("Something was not done: the brain did not start, and %d retries failed too, because %s. Not done: %s. The job was: %s. It can be asked for again.",
			tries, claudefail.Reason(err, now, s.cfg.Location), strings.Join(lost, "; "), clip(ss.purpose, 300))}
	ss.notes++
	s.emit(ss, "brain.note", n)
	ss.outbox = append(ss.outbox, n)
	if ss.question == nil && len(ss.subs) == 0 && len(ss.watches) == 0 && len(ss.timers) == 0 && len(ss.workers) == 0 && len(ss.queue) == 0 {
		ss.finished, ss.summary, ss.outcome = true, "did not start", OutcomeFailed
		s.endSession(ss)
	}
}

// describeLost says what a wake that was never delivered asked for; empty
// for the notice of a restart, which asks for nothing of its own.
func describeLost(w Wake) string {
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
