package brain

import (
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// The line of sessions whose turn waits for a free one, and what the operator
// hears of it (docs/brain.md, "Turns at once").

const (
	// maxPassed is how many turns of jobs the operator waits for can start
	// ahead of another job in line before that one runs.
	maxPassed = 3
	// waitNotice is how long a job the operator waits for is in line before
	// they are told.
	waitNotice = 10 * time.Second
)

// waitedFor says the operator waits for ss's next turn: it has a message of
// theirs to take, or still owes them an answer. s.mu is held.
func (ss *session) waitedFor() bool {
	theirs := func(w Wake) bool { return w.Origin == OriginFront }
	return ss.owed || slices.ContainsFunc(ss.queue, theirs) || slices.ContainsFunc(ss.unseen, theirs)
}

// nextInLine picks who starts next: the first the operator waits for, else the
// first. Once maxPassed of those have gone ahead of another, the first of the
// others is next. s.mu is held, and the line is not empty.
func (s *Supervisor) nextInLine() int {
	theirs := slices.IndexFunc(s.line, (*session).waitedFor)
	other := slices.IndexFunc(s.line, func(ss *session) bool { return !ss.waitedFor() })
	switch {
	case other < 0:
		s.passed = 0
		return theirs
	case theirs < 0 || s.passed >= maxPassed:
		s.passed = 0
		return other
	case other < theirs:
		s.passed++
	}
	return theirs
}

// await starts the time after which the operator hears that ss, which is in
// line, waits; when they don't wait for it, or it runs already, nothing. s.mu
// is held.
func (s *Supervisor) await(ss *session) {
	if ss.waitSince.IsZero() && ss.waitedFor() {
		ss.waitSince = s.now()
		s.wakeRun()
	}
}

// waited ends ss's wait in line, and withdraws the word of it that has not gone
// out yet. s.mu is held.
func (ss *session) waited() {
	if ss.notice != nil {
		ss.notice.Store(true)
	}
	ss.waitSince, ss.notice, ss.joined = time.Time{}, nil, false
}

// toTell says the operator is still to hear that ss waits. s.mu is held.
func (s *Supervisor) toTell(ss *session) bool {
	return !s.closed && !ss.waitSince.IsZero() && ss.notice == nil
}

// waitNotices are the notes that are due for jobs in line: once for each wait.
// Such a note is not the job's answer: the job still owes it, and it doesn't
// count among its notes. s.mu is held.
func (s *Supervisor) waitNotices(now time.Time) []front.Note {
	var out []front.Note
	for _, ss := range s.line {
		if !s.toTell(ss) || now.Before(ss.waitSince.Add(waitNotice)) {
			continue
		}
		gone := &atomic.Bool{}
		ss.notice = gone
		what := "has not started yet"
		if ss.turns > 0 {
			what = "has not gone on yet"
		}
		// Named: a Front started anew knows nothing of the thread.
		text := fmt.Sprintf("The job %s: it waits because other work is running, and starts by itself. The job: %s.", what, clip(ss.purpose, 300))
		if ss.joined {
			text += " What you added is read then."
		}
		n := front.Note{ID: trace.NewID(now), Thread: ss.thread, Kind: front.NoteTell, Urgency: UrgencyNormal, At: now,
			Waiting: true, Withdrawn: gone.Load,
			Text: text}
		s.emit(ss, "brain.note", n)
		out = append(out, n)
	}
	return out
}
