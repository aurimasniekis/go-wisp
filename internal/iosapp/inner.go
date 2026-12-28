package iosapp

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// Inner rows (docs/ios-app.md, "Inner rows"): the follower makes them of the
// brain's items, in one pass with the rows of other channels. Whoever runs a job
// or tells its news knows nothing of them.

const (
	// maxPurpose is the longest purpose and summary of a session, and maxError
	// the longest beginning of what a failed tool said, in code points.
	maxPurpose = 2000
	maxError   = 300
	// maxInput is the longest input of a call in its row, in bytes of JSON, and
	// maxDetail that of the input and the output in its details.
	maxInput  = 4 << 10
	maxDetail = 64 << 10
	// innerDelay is how long an inner item waits for more before they are read.
	innerDelay = 500 * time.Millisecond
	// innerWait is how long an answer to a note waits for the rows before it.
	innerWait = time.Second
	// innerShown is how long InnerProblem tells of rows that were left out.
	innerShown = 24 * time.Hour
)

const (
	itemNote     = "brain.note"
	itemAdvice   = "brain.advice"
	itemSession  = "brain.session"
	itemWake     = "brain.wake"
	itemTurn     = "brain.turn"
	itemPaused   = "brain.paused"
	itemRestored = "brain.restored"
	itemTurnEnd  = "brain.turn_end"
	itemEnd      = "brain.end"
	itemToolCall = "brain.tool_call"
	itemWorker   = "brain.worker"
)

// innerType says whether items of the type only make inner rows. A task's
// front.block does too, but its type doesn't say so.
func innerType(typ string) bool {
	switch typ {
	case itemNote, itemAdvice, itemSession, itemWake, itemTurn, itemPaused, itemRestored, itemTurnEnd, itemEnd, itemToolCall, itemWorker:
		return true
	}
	return false
}

// wants says whether the follower has something to make of an item.
func (f *follower) wants(typ, operator string) bool {
	return followed(typ) || innerType(typ) && f.g.cfg.App.InnerBegun(operator)
}

// lookSoon is look after a while, so that what comes until then is one pass.
func (f *follower) lookSoon() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.soon {
		return
	}
	f.soon = true
	time.AfterFunc(innerDelay, func() {
		f.mu.Lock()
		f.soon = false
		f.mu.Unlock()
		f.look()
	})
}

// caughtUp waits until what was written up to now is read, limit at most. It
// doesn't wait while the follower fails.
func (f *follower) caughtUp(ctx context.Context, limit time.Duration) {
	if f.g.FollowProblem() != nil {
		return
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	f.mu.Lock()
	next := f.passes + 1 // the one that runs may be past it
	running := f.running
	f.mu.Unlock()
	if !running {
		return
	}
	f.look()
	for {
		f.mu.Lock()
		done, ended := f.done, f.ended
		f.mu.Unlock()
		if done >= next {
			return
		}
		select {
		case <-ended:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		case <-f.g.ctx.Done():
			return
		}
	}
}

// InnerProblem is why inner rows were left out for good lately.
func (g *Gateway) InnerProblem() error {
	f := g.follower
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leftOut == nil || time.Since(f.leftAt) >= innerShown {
		return nil
	}
	return f.leftOut
}

// leave notes that n inner rows of an operator were left out, as err says.
func (f *follower) leave(operator string, n int, err error) {
	f.g.log.Error("iosapp: inner rows are left out of the app's log", "operator", operator, "items", n, "err", err)
	f.mu.Lock()
	f.leftOut, f.leftAt = fmt.Errorf("iosapp: %d items of operator %s have no inner rows: %w", n, operator, err), time.Now()
	f.mu.Unlock()
}

// broken says whether a transaction failed because of what it wrote, not because
// the database can't be written now.
func broken(err error) bool {
	return !sqlitedb.IsBusy(err) && !sqlitedb.IsFull(err) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
}

// jobs are the threads with inner rows that a read has met.
type jobs struct {
	f        *follower
	operator string
	known    map[string]bool
}

func (f *follower) jobs(operator string) jobs { return jobs{f, operator, map[string]bool{}} }

// has says whether the thread has inner rows. One that can't be looked up counts:
// the transaction meets the same failure, and can do without inner rows.
func (j jobs) has(ctx context.Context, thread string) bool {
	yes, ok := j.known[thread]
	if !ok {
		var err error
		if yes, err = j.f.g.cfg.App.HasThread(ctx, j.operator, thread); err != nil {
			return true
		}
		j.known[thread] = yes
	}
	return yes
}

// task is the item of what the Front asked the brain.
type task struct {
	Kind   string `json:"kind"`
	Re     string `json:"re"`
	Text   string `json:"text"`
	New    bool   `json:"new"`
	Source string `json:"source"` // the message's; empty about a note
	Job    string `json:"job"`    // the note's, when it has a home
}

// task returns what the item asks the brain, when it does.
func (it entry) task() (t task, ok bool) {
	if it.typ != itemBlock || it.thread == "" {
		return t, false
	}
	return t, it.read(&t) == nil && t.Kind == front.KindTask
}

// isInner says whether the item makes inner rows, if anything.
func (it entry) isInner() bool {
	if innerType(it.typ) {
		return true
	}
	_, ok := it.task()
	return ok
}

// inner is what an inner item changes. A job that isn't known leaves it to be
// looked at again: its task can be written late. known is false while the item's
// conversation isn't.
func (f *follower) inner(ctx context.Context, d setup.Data, l applog.Following, r *reading, j jobs, it entry) (c change, known bool) {
	skip := change{skip: true}
	switch {
	case l.Inner == "":
		return skip, true // from the next pass on, perhaps
	case it.id <= l.Inner, it.thread == "", it.typ == itemWorker && it.id <= l.Workers:
		return change{}, true
	}
	t, asks := it.task()
	src, _ := d.Catalog.Source(t.Source)
	if asks && src.Channel == "api" {
		return change{}, true // a program's: its job has no rows
	}
	var s session
	if it.typ == itemSession {
		if err := it.read(&s); err != nil {
			f.unreadable(l.Operator, it, err)
			return change{}, true
		}
	}
	begins := asks || it.typ == itemSession && s.Origin != brain.OriginFront
	if !j.has(ctx, it.thread) {
		if !begins {
			return skip, true
		}
		live, known := f.isLive(r, it)
		if !known {
			return change{}, false
		}
		if !live {
			return change{}, true
		}
	}
	var do func(*applog.Tx) (bool, error)
	var err error
	switch {
	case asks:
		channel, _ := via(d, t.Source)
		do = f.asked(it, t, channel)
	case it.typ == itemSession:
		do = f.begunSession(it, s)
	case it.typ == itemNote:
		do, err = f.note(it)
	case it.typ == itemAdvice:
		do, err = f.withdrawn(it)
	case it.typ == itemToolCall:
		do, err = f.toolCall(it)
	case it.typ == itemWorker:
		do, err = f.worker(it)
	case it.typ == itemTurnEnd:
		do, err = f.turnEnd(it)
	case it.typ == itemEnd:
		do, err = f.sessionEnd(it)
	default:
		do, err = f.state(it)
	}
	if err != nil {
		f.unreadable(l.Operator, it, err)
		return change{}, true
	}
	if begins && do != nil {
		j.known[it.thread] = true // to the items after it
	}
	return change{id: it.id, do: do, inner: true}, true
}

// innerRow is a row of a job, for what the item it was made of says.
func innerRow(tx *applog.Tx, th *applog.Thread, it entry, kind, from string) (applog.Row, error) {
	home, err := tx.Job(it.thread)
	if err != nil && !errors.Is(err, applog.ErrNoRow) {
		return applog.Row{}, err
	}
	r := applog.Row{Kind: kind, Chat: home.Chat, Talk: home.Talk, From: from, Via: th.Via, At: it.ts, Ref: it.id, Job: it.thread}
	if r.Chat == 0 {
		r.Chat = applog.QuickChat
	}
	return r, nil
}

// say gives the row a text of at most most code points.
func say(r *applog.Row, in *applog.Inner, text string, most int) {
	if r.Text, in.TextCut = short(text, most); r.Text != "" {
		r.Format = "plain"
	}
}

// ofJob runs do for an item of a known job, once: ref is what its row of the kind
// is made of. Without a kind do sees to that itself.
func ofJob(it entry, kind, ref string, do func(*applog.Tx, *applog.Thread) error) func(*applog.Tx) (bool, error) {
	return func(tx *applog.Tx) (bool, error) {
		th, err := tx.Thread(it.thread)
		if errors.Is(err, applog.ErrNoRow) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if kind != "" {
			if _, err := tx.InnerByRef(kind, ref); !errors.Is(err, applog.ErrNoRow) {
				return true, err
			}
		}
		return true, do(tx, th)
	}
}

// asked makes the row of a task. channel is the one it was said on, when that
// isn't the app.
func (f *follower) asked(it entry, t task, channel string) func(*applog.Tx) (bool, error) {
	add := ofJob(it, applog.KindTask, it.id, func(tx *applog.Tx, th *applog.Thread) error {
		r, err := innerRow(tx, th, it, applog.KindTask, applog.FromFront)
		if err != nil {
			return err
		}
		if channel != "" {
			r.Via = channel
		}
		asked, err := tx.Asked(t.Re) // no row for a note
		if err != nil && !errors.Is(err, applog.ErrNoRow) {
			return err
		}
		r.ReplyTo = asked.ID
		// The job may not have its home yet: that follows this item.
		if asked.ID != 0 && asked.Via == "" {
			r.Chat, r.Talk = asked.Chat, asked.Talk
		} else if home, err := tx.Job(cmp.Or(t.Job, it.thread)); err == nil {
			r.Chat, r.Talk = home.Chat, home.Talk
		} else if !errors.Is(err, applog.ErrNoRow) {
			return err
		}
		in := applog.Inner{Task: &applog.InnerTask{New: t.New}}
		say(&r, &in, t.Text, maxText)
		_, err = tx.InsertInner(r, in)
		return err
	})
	return func(tx *applog.Tx) (bool, error) {
		if _, err := tx.Thread(it.thread); errors.Is(err, applog.ErrNoRow) {
			if _, err := tx.AddThread(it.thread, channel); err != nil {
				return false, err
			}
		}
		return add(tx)
	}
}

// session is the item of a session that begins.
type session struct {
	Purpose string `json:"purpose"`
	Origin  string `json:"origin"`
}

// begunSession makes a session's row.
func (f *follower) begunSession(it entry, s session) func(*applog.Tx) (bool, error) {
	origin := "routine"
	if s.Origin == brain.OriginFront {
		origin = "front"
	}
	add := ofJob(it, applog.KindSessionStart, it.id, func(tx *applog.Tx, th *applog.Thread) error {
		if th.Session != 0 {
			return nil
		}
		r, err := innerRow(tx, th, it, applog.KindSessionStart, applog.FromBrain)
		if err != nil {
			return err
		}
		r.ChangedBy = applog.Stamp(it.ts, it.id)
		in := applog.Inner{Session: &applog.InnerSession{Origin: origin, State: applog.SessionQueued}}
		say(&r, &in, s.Purpose, maxPurpose)
		if r, err = tx.InsertInner(r, in); err != nil {
			return err
		}
		th.Session, th.StartedAt = r.ID, it.ts
		return nil
	})
	return func(tx *applog.Tx) (bool, error) {
		if _, err := tx.Thread(it.thread); errors.Is(err, applog.ErrNoRow) && origin != "front" {
			if _, err := tx.AddThread(it.thread, ""); err != nil {
				return false, err
			}
		}
		return add(tx)
	}
}

// note makes the row of what the brain told the Front. The Front writes an item
// of the same type for each note it was given, with names in lower case.
func (f *follower) note(it entry) (func(*applog.Tx) (bool, error), error) {
	var own map[string]json.RawMessage
	if err := it.read(&own); err != nil || own["ID"] == nil {
		return nil, err
	}
	var n struct{ ID, Kind, Text string }
	if err := it.read(&n); err != nil || n.ID == "" {
		return nil, err
	}
	return ofJob(it, applog.KindBrainReply, n.ID, func(tx *applog.Tx, th *applog.Thread) error {
		r, err := innerRow(tx, th, it, applog.KindBrainReply, applog.FromBrain)
		if err != nil {
			return err
		}
		r.Ref = n.ID
		in := applog.Inner{Note: &applog.InnerNote{Kind: n.Kind}}
		say(&r, &in, n.Text, maxText)
		_, err = tx.InsertInner(r, in)
		return err
	}), nil
}

// withdrawn marks the notes that the brain took back.
func (f *follower) withdrawn(it entry) (func(*applog.Tx) (bool, error), error) {
	var a struct {
		Withdrawn []string `json:"withdrawn"`
	}
	if err := it.read(&a); err != nil || len(a.Withdrawn) == 0 {
		return nil, err
	}
	return ofJob(it, "", "", func(tx *applog.Tx, _ *applog.Thread) error {
		for _, note := range a.Withdrawn {
			id, err := tx.InnerByRef(applog.KindBrainReply, note)
			if errors.Is(err, applog.ErrNoRow) {
				continue
			}
			if err == nil {
				_, err = tx.ChangeInner(id, "", func(in *applog.Inner) bool {
					in.Note.Withdrawn = true
					return true
				})
			}
			if err != nil {
				return err
			}
		}
		return nil
	}), nil
}

// toolCall makes the row of a call and counts it.
func (f *follower) toolCall(it entry) (func(*applog.Tx) (bool, error), error) {
	var c brain.ToolCall
	if err := it.read(&c); err != nil {
		return nil, err
	}
	t := &applog.InnerTool{Name: c.Name, IsError: c.IsError, Output: c.Output != ""}
	if rest, ok := strings.CutPrefix(c.Name, "mcp__"); ok {
		if server, name, ok := strings.Cut(rest, "__"); ok {
			t.Server, t.Name = server, name
		}
	}
	t.Input, t.InputCut = maskedInput(c.Input, maxInput)
	at := c.At
	if at.IsZero() {
		at = it.ts
	}
	t.StartedAt = stamp(at)
	if t.Unfinished = c.Unfinished; !c.Unfinished {
		ms := int64(c.DurationMS)
		t.DurationMS = &ms
	}
	if c.IsError {
		t.Error, t.ErrorCut = short(strings.TrimSpace(maskOutput(c.Output)), maxError)
	}
	return ofJob(it, applog.KindToolCall, it.id, func(tx *applog.Tx, th *applog.Thread) error {
		r, err := innerRow(tx, th, it, applog.KindToolCall, applog.FromBrain)
		if err != nil {
			return err
		}
		if _, err := tx.InsertInner(r, applog.Inner{Tool: t}); err != nil {
			return err
		}
		th.Tools++
		return nil
	}), nil
}

// turnEnd counts how long a turn took. It has no row, so the job remembers the
// last one it counted.
func (f *follower) turnEnd(it entry) (func(*applog.Tx) (bool, error), error) {
	var e struct {
		Result struct {
			Duration time.Duration `json:"duration"`
		} `json:"result"`
	}
	if err := it.read(&e); err != nil {
		return nil, err
	}
	return ofJob(it, "", "", func(_ *applog.Tx, th *applog.Thread) error {
		if it.id > th.TurnEnd {
			th.ActiveMS, th.TurnEnd = th.ActiveMS+e.Result.Duration.Milliseconds(), it.id
		}
		return nil
	}), nil
}

// state sets the state of a session ("What sets a state").
func (f *follower) state(it entry) (func(*applog.Tx) (bool, error), error) {
	var e struct {
		Origin   string   `json:"origin"`
		State    string   `json:"state"`
		WaitsFor []string `json:"waits_for"`
		// Workers are those that a restored session had: none runs any more.
		Workers []string `json:"workers"`
	}
	if err := it.read(&e); err != nil {
		return nil, err
	}
	var gone []goneWorker
	if it.typ == itemRestored {
		gone = f.gone(e.Workers, it.ts)
	}
	message := e.Origin == brain.OriginFront || e.Origin == brain.OriginAPI
	return ofJob(it, "", "", func(tx *applog.Tx, th *applog.Thread) error {
		if err := endWorkers(tx, gone); err != nil {
			return err
		}
		if th.Session == 0 {
			return nil
		}
		_, err := tx.ChangeInner(th.Session, applog.Stamp(it.ts, it.id), func(in *applog.Inner) bool {
			s := in.Session
			switch it.typ {
			case itemWake:
				if s.State == applog.SessionWorking || s.State == applog.SessionEnded && !message {
					return false
				}
				s.State, s.WaitsFor = applog.SessionQueued, nil
			case itemTurn:
				s.State, s.WaitsFor = applog.SessionWorking, nil
			default: // brain.paused, brain.restored
				if e.State == brain.StateDone {
					return false
				}
				s.State, s.WaitsFor = applog.SessionWaiting, e.WaitsFor
			}
			return true
		})
		return err
	}), nil
}

// sessionEnd ends a session: its row says so, and one of its own has the totals.
func (f *follower) sessionEnd(it entry) (func(*applog.Tx) (bool, error), error) {
	var e struct {
		Summary string   `json:"summary"`
		Outcome string   `json:"outcome"`
		Turns   *int     `json:"turns"`
		CostUSD *float64 `json:"cost_usd"`
	}
	if err := it.read(&e); err != nil {
		return nil, err
	}
	return ofJob(it, applog.KindSessionEnd, it.id, func(tx *applog.Tx, th *applog.Thread) error {
		_, err := endSession(tx, th, it, applog.Stamp(it.ts, it.id), e.Summary, applog.InnerSession{Outcome: cmp.Or(e.Outcome, brain.OutcomeDone), Turns: e.Turns, CostUSD: e.CostUSD})
		return err
	}), nil
}

// endSession ends the session of a job with the row s, to which it adds what the
// log has counted. It says whether the session's own row changed.
func endSession(tx *applog.Tx, th *applog.Thread, it entry, by, summary string, s applog.InnerSession) (changed bool, err error) {
	if th.Session != 0 {
		if changed, err = tx.ChangeInner(th.Session, by, func(in *applog.Inner) bool {
			if in.Session.State == applog.SessionEnded {
				return false
			}
			in.Session.State, in.Session.WaitsFor = applog.SessionEnded, nil
			return true
		}); err != nil {
			return false, err
		}
	}
	if it.id == "" && !changed {
		return false, nil
	}
	r, err := innerRow(tx, th, it, applog.KindSessionEnd, applog.FromBrain)
	if err != nil {
		return false, err
	}
	if !th.StartedAt.IsZero() {
		s.StartedAt = stamp(th.StartedAt)
	}
	tools, workers, active := th.Tools, th.Workers, th.ActiveMS
	s.Tools, s.Workers, s.ActiveMS = &tools, &workers, &active
	in := applog.Inner{Session: &s}
	say(&r, &in, summary, maxPurpose)
	_, err = tx.InsertInner(r, in)
	return changed, err
}

// stamp is a time as rows have it.
func stamp(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

// storedSession is a brain session as a start found it.
type storedSession struct {
	state, summary string
	turns          *int
	cost           *float64
}

// sessions reads the brain's stored sessions, per operator and thread.
func (g *Gateway) sessions(ctx context.Context) (map[[2]string]storedSession, error) {
	rows, err := g.cfg.DB.Read().QueryContext(ctx, `SELECT operator, thread, state, COALESCE(json_extract(doc, '$.summary'), ''),
		json_extract(doc, '$.turns'), json_extract(doc, '$.cost_usd') FROM brain_sessions`)
	if err != nil {
		return nil, fmt.Errorf("iosapp: %w", err)
	}
	defer rows.Close()
	out := map[[2]string]storedSession{}
	for rows.Next() {
		var key [2]string
		var s storedSession
		if err := rows.Scan(&key[0], &key[1], &s.state, &s.summary, &s.turns, &s.cost); err != nil {
			return nil, fmt.Errorf("iosapp: %w", err)
		}
		out[key] = s
	}
	return out, rows.Err()
}

// atStart is what a start compares the rows with.
type atStart struct {
	at string // the Stamp of the start
	// stored is nil when the sessions couldn't be read: none is closed then.
	stored map[[2]string]storedSession
}

// compare ends the rows of sessions and workers that are over.
func (f *follower) compare(ctx context.Context, operator string) error {
	if f.start.stored != nil {
		if err := f.compareSessions(ctx, operator); err != nil {
			return err
		}
	}
	return f.compareWorkers(ctx, operator)
}

// compareSessions ends the rows of sessions that are over: a start that finds
// them open has lost their brain.end.
func (f *follower) compareSessions(ctx context.Context, operator string) error {
	open, err := f.g.cfg.App.OpenSessions(ctx, operator, f.start.at)
	if err != nil {
		return err
	}
	for _, row := range open {
		s, ok := f.start.stored[[2]string{operator, row.Job}]
		if ok && s.state != brain.StateDone && s.state != brain.StateFailed {
			continue // brain.restored comes
		}
		now := time.Now()
		if err := f.g.cfg.App.Write(ctx, operator, func(tx *applog.Tx) error {
			th, err := tx.Thread(row.Job)
			if err != nil {
				return err
			}
			_, err = endSession(tx, th, entry{ts: now, thread: row.Job}, applog.Stamp(now, ""), s.summary, applog.InnerSession{Turns: s.turns, CostUSD: s.cost})
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// ErrCallUnknown says that the operator has no such call, and ErrOutputGone that
// its item is gone.
var (
	ErrCallUnknown = errors.New("iosapp: unknown tool call")
	ErrOutputGone  = errors.New("iosapp: the tool call's item is gone")
)

// ToolDetails are a call's input and output as the app gets them: masked, and
// longer than in its row.
type ToolDetails struct {
	Input     json.RawMessage
	InputCut  bool
	Output    string
	OutputCut bool
}

// ToolCall reads the details of the operator's call in the row id.
func (g *Gateway) ToolCall(ctx context.Context, operator string, id int64) (ToolDetails, error) {
	row, err := g.cfg.App.Row(ctx, operator, id)
	if errors.Is(err, applog.ErrNoRow) || err == nil && row.Kind != applog.KindToolCall {
		return ToolDetails{}, ErrCallUnknown
	}
	if err != nil {
		return ToolDetails{}, err
	}
	var data []byte
	err = g.cfg.DB.Read().QueryRowContext(ctx, `SELECT data FROM items WHERE id = ? AND trace = ? AND type = 'brain.tool_call'`, row.Ref, operator).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return ToolDetails{}, ErrOutputGone
	}
	if err != nil {
		return ToolDetails{}, fmt.Errorf("iosapp: %w", err)
	}
	var c brain.ToolCall
	if err := json.Unmarshal(data, &c); err != nil {
		return ToolDetails{}, fmt.Errorf("iosapp: item %s: %w", row.Ref, err)
	}
	var out ToolDetails
	out.Input, out.InputCut = maskedInput(c.Input, maxDetail)
	out.Output, out.OutputCut = shortBytes(maskOutput(c.Output), maxDetail)
	// The item's own can be cut, and is longer than this then.
	out.OutputCut = out.OutputCut || len(c.Output) > maxDetail
	return out, nil
}
