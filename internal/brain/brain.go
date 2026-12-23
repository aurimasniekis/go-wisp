// Package brain does the assistant's work: several sessions per operator,
// each one job with its own thread, woken by the Front, schedules, Pulse
// events and states, and API calls. A deterministic router sends every wake
// to the session it belongs to, or starts a new one. A session's turn runs
// in a headless Claude Code session whose tools are served from this
// process. Sessions reach the operator only through notes, which the Front
// turns into replies, messages, voice or calls. docs/brain.md describes the
// design.
package brain

import "time"

// Origins of wakes.
const (
	OriginFront    = "front"
	OriginSchedule = "schedule"
	OriginEvent    = "event"
	OriginState    = "state"
	OriginAPI      = "api"
	OriginRoutine  = "routine"
	// OriginRestart wakes a session cut short by a restart.
	OriginRestart = "restart"
	// OriginRescue wakes a session whose turn failed, or ended leaving the
	// operator without an answer, with the advisor's advice.
	OriginRescue = "rescue"
)

// Wake is one reason to run a session.
type Wake struct {
	ID string `json:"id"`
	// At is when it came; with Said, when the operator wrote that.
	At     time.Time `json:"at"`
	Origin string    `json:"origin"`
	// Thread names the session it belongs to; empty lets the router decide.
	Thread string `json:"thread,omitempty"`
	// Subject is an event's subject or a state's name.
	Subject string `json:"subject,omitempty"`
	Text    string `json:"text,omitempty"`
	// Said is the operator's own words behind a Front wake (front.Task.Said).
	Said string `json:"said,omitempty"`
	// ReplyTo is front.Task.ReplyTo: what Said was sent as a reply to.
	ReplyTo string `json:"reply_to,omitempty"`
	// Place is where they said it (Config.Place).
	Place string `json:"place,omitempty"`
	// Forwarded says they forwarded Said, so it isn't their own words: it
	// answers no question and allows nothing.
	Forwarded bool `json:"forwarded,omitempty"`
	// ByOther says someone else than the operator wrote Said, in their chat: it
	// answers no question about a request and allows nothing.
	ByOther bool `json:"by_other,omitempty"`
	// refused says why the words don't answer the open question, for the turn's
	// envelope (hear).
	refused string
	// elsewhere says the envelope marks it as a reply to something else than
	// what was asked (session.repliesElsewhere).
	elsewhere bool
	// aside says the wake is one the closing turn of a question gets again, as
	// it was set aside while the question was open, or one from where the open
	// question can't be seen (Question.missed).
	aside bool
	// missed says aside is for that reason, and that the operator is told.
	missed bool
	// untold says of a missed one that the note to them about it is not known
	// to have arrived, or was not written for its place.
	untold bool
	// expired are the words set aside from the question whose expiry this
	// wake tells of: its turn gets them again.
	expired []Wake
	// past marks a word given again with an expiry: it is not saved, as a
	// restart forgets taken and would hear it as new.
	past bool
	Data map[string]any `json:"data,omitempty"`
	// Ref is what caused it: a subscription, watch, timer or routine id.
	Ref string `json:"ref,omitempty"`
	// Note is the note that subscription, watch or timer carried.
	Note string `json:"note,omitempty"`
	// Heard says a turn that failed, or that a restart cut, had this wake and
	// it is given again.
	Heard bool `json:"heard,omitempty"`
	// taken says hear took it in for a turn that failed or whose start did: the
	// next turn gives it again as it was, and it changes nothing twice.
	taken bool
}

// Urgencies of notes and questions.
const (
	UrgencyLow    = "low"
	UrgencyNormal = "normal"
	UrgencyHigh   = "high"
)

// Session states.
const (
	StateActive = "active"
	// StateQueued is a turn that waits for others to end
	// (Config.ParallelTurns).
	StateQueued  = "queued"
	StateIdle    = "idle"
	StateWaiting = "waiting"
	StateDone    = "done"
	StateFailed  = "failed"
)

// Routine starts a new session when its trigger fires: a cron schedule, an
// event subject (with a filter) or a state condition. Exactly one trigger
// is set.
type Routine struct {
	ID          string `json:"id" yaml:"id"`
	Description string `json:"description" yaml:"description"`
	Cron        string `json:"cron,omitempty" yaml:"cron"`
	Subject     string `json:"subject,omitempty" yaml:"subject"`
	Filter      Filter `json:"filter,omitempty" yaml:"filter"`
	State       string `json:"state,omitempty" yaml:"state"`
	Cond        string `json:"cond,omitempty" yaml:"cond"`
}

// Hold kinds.
const (
	HoldSub   = "sub"
	HoldWatch = "watch"
	HoldTimer = "timer"
)

// Sub is an event subscription a session holds.
type Sub struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Filter  Filter `json:"filter,omitempty"`
	Note    string `json:"note"`
	Once    bool   `json:"once"`
}

// Watch is a state condition a session holds.
type Watch struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Cond string `json:"cond"`
	Note string `json:"note"`
	Once bool   `json:"once"`
}

// Timer is a wake-up a session scheduled. A cron timer repeats.
type Timer struct {
	ID   string    `json:"id"`
	At   time.Time `json:"at"`
	Cron string    `json:"cron,omitempty"`
	Note string    `json:"note"`
}

// Question is a session's open question to the operator.
type Question struct {
	Text    string    `json:"text"`
	Urgency string    `json:"urgency"`
	Default string    `json:"default,omitempty"`
	Asked   time.Time `json:"asked"`
	Expires time.Time `json:"expires"`
	// Note is the id of the note that asked it.
	Note string `json:"note"`
	// Permissions are the workers' requests it is about, as
	// "worker/request". Not stored: a restart stops the workers.
	Permissions []string `json:"-"`
	// Shown is when the Front passed it on (Supervisor.Shown); zero until
	// then. The operator can't answer it before.
	Shown time.Time `json:"shown,omitzero"`
	// ByPlace says that words that aren't a reply to it answer it only where the
	// operator could see it (Config.ByPlace). Not stored: each turn asks again.
	ByPlace bool `json:"-"`
	// Reminders are the notes that said it is still open (Supervisor.remind): a
	// reply to one is a reply to the question. The slice isn't changed: views
	// share it.
	Reminders []string `json:"reminders,omitempty"`
	// Reminded are the places whose words got such a note: one for each, not
	// changed in place either.
	Reminded []string `json:"reminded,omitempty"`
	// Unarrived are those of Reminders that are not known to have arrived, each
	// with the place of the words it was written for.
	Unarrived map[string]string `json:"unarrived,omitempty"`
	// Seen is when it arrived in each place, as far as known (Supervisor.Seen).
	// The map isn't changed: views share it.
	Seen map[string]time.Time `json:"seen,omitempty"`
	// RemindedAt is when it was last told again in each place, by one of
	// Reminders; "" stands for a place that isn't known. The map isn't
	// changed either.
	RemindedAt map[string]time.Time `json:"reminded_at,omitempty"`
	// aside are the operator's words that came while it was open and don't
	// answer it (setAside).
	aside []Wake
	// always says that a yes to it allows the kind of call for the rest of the
	// job.
	always bool
	// check stands for the note that asked them which question they meant
	// (Supervisor.rival): from then on only words written after it arrived
	// answer this question, or replies. Its Text is the other question, its
	// Reminders and Reminded are the notes that asked once more, and for where.
	check *Question
	// mistimed says they were told once that words didn't count because of when
	// they were written.
	mistimed bool
	// byOther says they were told once that someone else's words don't count.
	byOther bool
}

// Event is a Pulse event.
type Event struct {
	ID      string         `json:"id,omitempty"`
	Subject string         `json:"subject"`
	At      time.Time      `json:"at"`
	Data    map[string]any `json:"data,omitempty"`
}

// State is a named Pulse state's value.
type State struct {
	Name  string    `json:"name"`
	Value string    `json:"value"`
	Since time.Time `json:"since"`
}
