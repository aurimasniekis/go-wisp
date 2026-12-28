package applog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Inner rows (docs/ios-app.md, "Inner rows"): what happens between a message and
// its answer. They share the messages' ids and events, and only who asks for
// them sees them.

// The kinds of inner rows.
const (
	KindTask         = "task"
	KindBrainReply   = "brain_reply"
	KindSessionStart = "session_start"
	KindSessionEnd   = "session_end"
	KindToolCall     = "tool_call"
	KindWorker       = "worker"
)

// The states of a worker. The last three say that it is over.
const (
	WorkerRunning  = "running"
	WorkerWaiting  = "waiting"
	WorkerFinished = "finished"
	WorkerStopped  = "stopped"
	WorkerFailed   = "failed"
)

// What a waiting worker waits for.
const (
	WaitsBrain      = "brain"
	WaitsPermission = "permission"
	WaitsAnswer     = "answer"
	WaitsDialog     = "dialog"
	WaitsSignIn     = "sign_in"
)

// Who an inner row is from.
const (
	FromFront = "front"
	FromBrain = "brain"
)

// The states of a session.
const (
	SessionQueued  = "queued"
	SessionWorking = "working"
	SessionWaiting = "waiting"
	SessionEnded   = "ended"
)

// Inner is what an inner row has besides its text: the object named like its
// kind, as the app gets it.
type Inner struct {
	TextCut bool          `json:"text_cut,omitempty"`
	Task    *InnerTask    `json:"task,omitempty"`
	Note    *InnerNote    `json:"note,omitempty"`
	Session *InnerSession `json:"session,omitempty"`
	Tool    *InnerTool    `json:"tool,omitempty"`
	Worker  *InnerWorker  `json:"worker,omitempty"`
	// Result says that a worker has reported one. The app isn't sent it.
	Result bool `json:"result,omitempty"`
}

// InnerWorker is a worker, as it is now.
type InnerWorker struct {
	ID        string `json:"id" doc:"w-…, for its terminal"`
	Goal      string `json:"goal,omitempty" doc:"Its first message"`
	GoalCut   bool   `json:"goal_cut,omitempty"`
	State     string `json:"state" doc:"running, waiting, finished, stopped or failed"`
	WaitsFor  string `json:"waits_for,omitempty" doc:"With waiting: brain, permission, answer, dialog or sign_in"`
	Wants     string `json:"wants,omitempty" doc:"With permission and answer: what it asks, masked"`
	WantsCut  bool   `json:"wants_cut,omitempty"`
	TakenOver bool   `json:"taken_over,omitempty" doc:"A person has its terminal, in the console"`
	Turns     uint64 `json:"turns" doc:"Turns it has ended"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at,omitempty"`
	Report    string `json:"report,omitempty" doc:"Its result, or its last word on how it goes"`
	ReportCut bool   `json:"report_cut,omitempty"`
}

// Over says whether the worker no longer runs.
func (w InnerWorker) Over() bool {
	return w.State == WorkerFinished || w.State == WorkerStopped || w.State == WorkerFailed
}

// InnerTask is what the Front asked the brain to do.
type InnerTask struct {
	New bool `json:"new" doc:"Whether it begins a job"`
}

// InnerNote is what the brain told the Front.
type InnerNote struct {
	Kind      string `json:"kind" doc:"tell, hold, call or ask"`
	Withdrawn bool   `json:"withdrawn,omitempty" doc:"The brain took it back before the Front had it"`
}

// InnerSession is a session's state (session_start) or its end (session_end).
type InnerSession struct {
	Origin    string   `json:"origin,omitempty" doc:"Of a session_start: front or routine"`
	State     string   `json:"state,omitempty" doc:"Of a session_start: queued, working, waiting or ended"`
	WaitsFor  []string `json:"waits_for,omitempty" doc:"With waiting: worker, answer, timer, event, retry"`
	Outcome   string   `json:"outcome,omitempty" doc:"Of a session_end: done or failed"`
	StartedAt string   `json:"started_at,omitempty"`
	Turns     *int     `json:"turns,omitempty"`
	ActiveMS  *int64   `json:"active_ms,omitempty" doc:"The time its turns took"`
	Tools     *int     `json:"tools,omitempty" doc:"Its tool calls"`
	Workers   *int     `json:"workers,omitempty" doc:"The workers it started"`
	CostUSD   *float64 `json:"cost_usd,omitempty" doc:"The brain's own, without its workers and its advisor"`
}

// InnerTool is a tool call.
type InnerTool struct {
	Server     string          `json:"server,omitempty" doc:"The MCP server; absent for a built-in tool"`
	Name       string          `json:"name"`
	Input      json.RawMessage `json:"input,omitempty" doc:"The arguments, a JSON object"`
	InputCut   bool            `json:"input_cut,omitempty"`
	StartedAt  string          `json:"started_at"`
	DurationMS *int64          `json:"duration_ms,omitempty"`
	IsError    bool            `json:"is_error,omitempty"`
	Error      string          `json:"error,omitempty" doc:"The beginning of what a failed tool said"`
	ErrorCut   bool            `json:"error_cut,omitempty"`
	Unfinished bool            `json:"unfinished,omitempty" doc:"The turn ended before the call did"`
	Output     bool            `json:"output,omitempty" doc:"The server has an output for the details"`
}

// Thread is a job with inner rows. It outlives them.
type Thread struct {
	Via       string    // the channel it was asked on, when that isn't the app
	Session   int64     // its session_start row; 0 when it was begun before there were any
	StartedAt time.Time // with Session
	Tools     int
	Workers   int
	ActiveMS  int64
	TurnEnd   string // the last brain.turn_end item that ActiveMS has
}

// held is an inner row that a transaction changes. It is written once, at its
// end, however often it changes.
type held struct {
	row, was Row
	in       Inner
	fresh    bool // inserted by this transaction: nobody has seen it
}

// heldThread is the same of a job.
type heldThread struct{ now, was Thread }

// Stamp is what a session's row keeps of the item that changed it: they order
// by time, then id. The id alone wouldn't do, as a brain.turn gets its id before
// its process starts.
func Stamp(at time.Time, id string) string {
	return fmt.Sprintf("%013d-%s", max(at.UnixMilli(), 0), id)
}

// BeginInner has inner rows made for the operator from now on, unless they are
// already: somebody asked for them.
func (l *Log) BeginInner(ctx context.Context, operator string) error {
	if l.InnerBegun(operator) {
		return nil
	}
	if _, err := l.transact(ctx, l.db, "applog.inner", operator, func(t *Tx) error {
		_, err := t.tx.ExecContext(t.ctx, `UPDATE app_operators SET inner_from = ? WHERE operator = ? AND inner_from = ''`,
			trace.NewID(t.now), t.operator)
		return err
	}); err != nil {
		return err
	}
	l.mu.Lock()
	l.inner[operator] = true
	l.mu.Unlock()
	return nil
}

// InnerBegun says whether inner rows are made for the operator. It reads no
// database: it is asked with every item.
func (l *Log) InnerBegun(operator string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inner[operator]
}

func (l *Log) loadInner(ctx context.Context) error {
	rows, err := l.db.Read().QueryContext(ctx, `SELECT operator FROM app_operators WHERE inner_from <> ''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var operator string
		if err := rows.Scan(&operator); err != nil {
			return err
		}
		l.inner[operator] = true
	}
	return rows.Err()
}

// innerQuery names its index, since the ORDER BY makes the primary key look good.
const (
	innerQuery = `SELECT id FROM app_messages INDEXED BY app_messages_ref
		WHERE operator = ? AND ref = ? AND ref <> '' AND kind = ? ORDER BY id LIMIT 1`
	// shownInnerQuery leaves out a row that was deleted with its topic. innerQuery
	// doesn't: such a row isn't made again.
	shownInnerQuery = `SELECT 1 FROM app_messages INDEXED BY app_messages_ref
		WHERE operator = ? AND ref = ? AND ref <> '' AND kind = ? AND chat <> 0`
	threadQuery = `SELECT via, session, started_at, tools, workers, active_ms, turn_end FROM app_threads WHERE operator = ? AND thread = ?`
	// sessionsQuery repeats the condition of app_messages_sessions.
	sessionsQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_sessions
		WHERE operator = ? AND kind = 'session_start' AND changed_by < ?
		AND json_extract("inner", '$.session.state') <> 'ended' ORDER BY id`
	// workersQuery repeats the condition of app_messages_workers.
	workersQuery = `SELECT ` + rowColumns + ` FROM app_messages INDEXED BY app_messages_workers
		WHERE operator = ? AND kind = 'worker' AND changed_by < ?
		AND json_extract("inner", '$.worker.state') IN ('running', 'waiting') ORDER BY id`
)

// HasInner says whether the log shows an inner row of this kind made from the
// item ref.
func (l *Log) HasInner(ctx context.Context, operator, kind, ref string) (yes bool, err error) {
	if err := l.db.Read().QueryRowContext(ctx, `SELECT EXISTS (`+shownInnerQuery+`)`, operator, ref, kind).Scan(&yes); err != nil {
		return false, fmt.Errorf("applog: %w", err)
	}
	return yes, nil
}

// HasThread says whether the job has inner rows.
func (l *Log) HasThread(ctx context.Context, operator, thread string) (yes bool, err error) {
	if err := l.db.Read().QueryRowContext(ctx, `SELECT EXISTS (`+threadQuery+`)`, operator, thread).Scan(&yes); err != nil {
		return false, fmt.Errorf("applog: %w", err)
	}
	return yes, nil
}

// OpenSessions are the operator's session_start rows that aren't ended and that
// nothing has changed since the stamp before.
func (l *Log) OpenSessions(ctx context.Context, operator, before string) (rows []Row, err error) {
	err = l.db.ReadTx(ctx, "applog.sessions", func(tx *store.Tx) error {
		rows, err = queryRows(ctx, tx, sessionsQuery, operator, before)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return rows, nil
}

// OpenWorkers are the operator's worker rows that aren't over and that nothing
// has changed since the stamp before.
func (l *Log) OpenWorkers(ctx context.Context, operator, before string) (rows []Row, err error) {
	err = l.db.ReadTx(ctx, "applog.workers", func(tx *store.Tx) error {
		rows, err = queryRows(ctx, tx, workersQuery, operator, before)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return rows, nil
}

// InnerByRef returns the id of the inner row of this kind that was made from the
// item ref; ErrNoRow when there is none. One that was deleted with its topic
// counts, so that it isn't made again: its id is of no row once it is purged.
func (t *Tx) InnerByRef(kind, ref string) (id int64, err error) {
	err = noRow(t.tx.QueryRowContext(t.ctx, innerQuery, t.operator, ref, kind).Scan(&id))
	if !errors.Is(err, ErrNoRow) {
		return id, err
	}
	var dropped bool
	if err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS (SELECT 1 FROM app_dropped WHERE operator = ? AND turn = ? AND n = 0)`,
		t.operator, droppedInner(kind, ref)).Scan(&dropped); err != nil {
		return 0, err
	}
	if dropped {
		return 0, nil
	}
	return 0, ErrNoRow
}

// droppedInner names an inner row in app_dropped, where deliveries have their
// turn. dropQuery writes it too.
func droppedInner(kind, ref string) string { return kind + ":" + ref }

// SkipInner has the items up to the id at give no inner rows any more.
func (t *Tx) SkipInner(at string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE app_operators SET inner_from = MAX(inner_from, ?) WHERE operator = ? AND inner_from <> ''`,
		at, t.operator)
	return err
}

// InsertInner adds an inner row with what it has besides its text.
func (t *Tx) InsertInner(r Row, in Inner) (Row, error) {
	doc, err := json.Marshal(in)
	if err != nil {
		return Row{}, err
	}
	r.Inner = string(doc)
	out, err := t.Insert(r)
	if err != nil {
		return Row{}, err
	}
	t.held[out[0].ID] = &held{row: out[0], was: out[0], in: in, fresh: true}
	return out[0], nil
}

// ChangeInner lets fn change what an inner row has besides its text, and says
// whether it did. by is the Stamp of the item that says so, empty when the order
// doesn't matter: one no newer than the last that changed the row changes
// nothing. fn returns false to leave the row alone. A row that retention removed
// doesn't come back. A change that leaves the row as it was gives no rev and no
// event.
func (t *Tx) ChangeInner(id int64, by string, fn func(*Inner) bool) (bool, error) {
	h := t.held[id]
	if h == nil {
		r, err := loadRow(t.ctx, t.tx, t.operator, id)
		if errors.Is(err, ErrNoRow) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		h = &held{row: r, was: r}
		if err := json.Unmarshal([]byte(r.Inner), &h.in); err != nil {
			return false, fmt.Errorf("row %d: %w", id, err)
		}
		t.held[id] = h
	}
	if by != "" && by <= h.row.ChangedBy || !fn(&h.in) {
		return false, nil
	}
	h.row.ChangedBy = max(by, h.row.ChangedBy)
	return true, nil
}

// Thread returns the job for reading and changing; ErrNoRow when it has no inner
// rows.
func (t *Tx) Thread(thread string) (*Thread, error) {
	if h := t.threads[thread]; h != nil {
		return &h.now, nil
	}
	var th Thread
	var started int64
	err := t.tx.QueryRowContext(t.ctx, threadQuery, t.operator, thread).
		Scan(&th.Via, &th.Session, &started, &th.Tools, &th.Workers, &th.ActiveMS, &th.TurnEnd)
	if err != nil {
		return nil, noRow(err)
	}
	if started != 0 {
		th.StartedAt = fromMillis(started)
	}
	h := &heldThread{now: th, was: th}
	t.threads[thread] = h
	return &h.now, nil
}

// AddThread has the job have inner rows from now on.
func (t *Tx) AddThread(thread, via string) (*Thread, error) {
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO app_threads (operator, thread, via) VALUES (?, ?, ?)`, t.operator, thread, via); err != nil {
		return nil, err
	}
	th := Thread{Via: via}
	h := &heldThread{now: th, was: th}
	t.threads[thread] = h
	return &h.now, nil
}

// flush writes the inner rows and jobs that the transaction changed.
func (t *Tx) flush() error {
	for _, id := range slices.Sorted(maps.Keys(t.held)) {
		h := t.held[id]
		doc, err := json.Marshal(h.in)
		if err != nil {
			return err
		}
		h.row.Inner = string(doc)
		shown := h.row.Inner != h.was.Inner
		if !shown && h.row.ChangedBy == h.was.ChangedBy {
			continue
		}
		tell := shown && !h.fresh
		rev := 0
		if tell {
			rev = 1
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_messages SET rev = rev + ?, "inner" = ?, changed_by = ? WHERE operator = ? AND id = ?`,
			rev, h.row.Inner, h.row.ChangedBy, t.operator, id); err != nil {
			return err
		}
		if tell {
			if err := t.event(eventInner, id); err != nil {
				return err
			}
		}
	}
	for _, thread := range slices.Sorted(maps.Keys(t.threads)) {
		h := t.threads[thread]
		if h.now == h.was {
			continue
		}
		var started int64
		if !h.now.StartedAt.IsZero() {
			started = h.now.StartedAt.UnixMilli()
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_threads SET session = ?, started_at = ?, tools = ?, workers = ?, active_ms = ?, turn_end = ?
			WHERE operator = ? AND thread = ?`,
			h.now.Session, started, h.now.Tools, h.now.Workers, h.now.ActiveMS, h.now.TurnEnd, t.operator, thread); err != nil {
			return err
		}
	}
	return nil
}
