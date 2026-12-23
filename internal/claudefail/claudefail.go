// Package claudefail says why a Claude Code session failed, from what claude
// reports about it (never from the text of an error), and says it in words fit
// for the operator.
package claudefail

import (
	"errors"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
)

// Cause is why a session could not do its turn.
type Cause string

// The causes.
const (
	UsageLimit Cause = "usage_limit" // the account's usage limit is reached
	SignIn     Cause = "sign_in"     // no credential, or one Claude refuses
	NoCredit   Cause = "no_credit"   // the API key's account has no credit left
	Service    Cause = "service"     // Claude's service is overloaded, limiting requests or unreachable
	// NotInstalled: there is no Claude Code to run, or it can't run.
	NotInstalled Cause = "not_installed"
	// NoAnswer: the turn was cut for taking too long, and nothing said why.
	NoAnswer Cause = "no_answer"
	Other    Cause = "other"
)

// Lasting reports whether another try right away can only fail too: claude
// retries an overloaded service itself before it reports it.
func (c Cause) Lasting() bool {
	return c == UsageLimit || c == SignIn || c == NoCredit || c == Service
}

// Error is a failure with a known cause. It reads as the error it wraps.
type Error struct {
	Cause Cause
	// ResetsAt is when the usage limit resets; zero when claude didn't say.
	ResetsAt time.Time
	Err      error
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }

// Of returns why err happened, and when the usage limit resets when it is
// that and claude said.
func Of(err error) (Cause, time.Time) {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Cause, e.ResetsAt
	}
	if errors.Is(err, headless.ErrNotFound) {
		return NotInstalled, time.Time{}
	}
	return Other, time.Time{}
}

// Watch collects what a session's messages say about a failure.
type Watch struct {
	apiError string // the running turn's
	limit    headless.RateLimitInfo
}

// Begin starts a turn.
func (w *Watch) Begin() { w.apiError = "" }

// See takes in one of the turn's messages.
func (w *Watch) See(m headless.Message) {
	switch m := m.(type) {
	case *headless.AssistantMessage:
		if m.ParentToolUseID == "" && m.Error != "" {
			w.apiError = m.Error
		}
	case *headless.RateLimitEvent:
		w.limit = m.Info
	}
}

// Fail returns the turn's error with its cause, when it is a known one, and
// as it is otherwise.
func (w *Watch) Fail(err error) error {
	status := 0
	if re, ok := errors.AsType[*headless.ResultError](err); ok {
		status = re.APIErrorStatus
	}
	e := &Error{Err: err}
	switch {
	case w.apiError == "authentication_failed" || w.apiError == "oauth_org_not_allowed" || status == 401:
		e.Cause = SignIn
	case w.apiError == "billing_error":
		e.Cause = NoCredit
	case (w.apiError == "rate_limit" || status == 429) && w.atLimit():
		e.Cause = UsageLimit
		if w.limit.ResetsAt > 0 {
			e.ResetsAt = time.Unix(w.limit.ResetsAt, 0)
		}
	case w.apiError == "rate_limit" || w.apiError == "overloaded" || w.apiError == "server_error" || status == 429 || status >= 500:
		e.Cause = Service
	default:
		return err
	}
	return e
}

// atLimit reports whether claude said a usage limit is reached. A request the
// service only turns away for a moment is "rejected" too, with no limit and
// no time it resets.
func (w *Watch) atLimit() bool {
	return w.limit.Status == "rejected" && (w.limit.ResetsAt > 0 || w.limit.RateLimitType != "")
}

// Reason says in plain words why err happened, as a clause. The reset time is
// in loc, and left out when it has passed.
func Reason(err error, now time.Time, loc *time.Location) string {
	cause, resets := Of(err)
	switch cause {
	case UsageLimit:
		if at := when(resets, now, loc); at != "" {
			return "Claude's usage limit is reached and resets " + at
		}
		return "Claude's usage limit is reached"
	case SignIn:
		return "the Claude sign-in is missing or has expired"
	case NoCredit:
		return "the Claude account has no credit left"
	case Service:
		return "Claude's service is overloaded or can't be reached"
	case NoAnswer:
		return "Claude didn't answer in time"
	case NotInstalled:
		return "Claude Code is not installed or can't run on the server"
	}
	return "something went wrong"
}

// when names the time t as seen at now; empty unless t is still to come.
func when(t, now time.Time, loc *time.Location) string {
	if !t.After(now) {
		return ""
	}
	t, now = t.In(loc), now.In(loc)
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	clock := "at " + t.Format("15:04")
	switch days := int(day(t).Sub(day(now)).Hours() / 24); {
	case days == 0:
		return clock
	case days == 1:
		return "tomorrow " + clock
	case days < 7:
		return "on " + t.Format("Monday") + " " + clock
	}
	return "on " + t.Format("2 January") + " " + clock
}
