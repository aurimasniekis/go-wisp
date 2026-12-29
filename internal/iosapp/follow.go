package iosapp

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/telegram"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Rows of what is said on Telegram and in the web chat (docs/ios-app.md, "Rows
// from other channels"). The follower reads the items that the assistants and
// the gateways write anyway. Nothing on the way of a message waits for it.

const (
	// followBatch is how many items one transaction makes rows of.
	followBatch = 50
	// overlap is how far before its position a read begins: an item can be
	// written after a later one. The first read of a start goes back further,
	// as nobody remembers what was written late before it.
	overlap      = 10 * time.Minute
	firstOverlap = 24 * time.Hour
	// convLook is how often an item's conversation is looked for that isn't
	// stored yet.
	convLook = 100 * time.Millisecond
	// followLimit bounds the transaction that stores rows, waiting included.
	followLimit = time.Minute
	// keepVoiceLimit is how long keeping a voice note may hold up its message.
	keepVoiceLimit = 10 * time.Second
	// slowFollow is how long a pass runs before the rows count as behind.
	slowFollow = 30 * time.Second
	// maxLive bounds the conversations remembered as the live assistants'.
	maxLive = 10_000
)

const itemMessage, itemBlock, itemGuard = "operator.message", "front.block", "runtime.guard"

const itemSent, itemCall = "telegram.message", "telegram.call"

// followedQuery takes the types it reads, those of inner rows only after ?4: the
// item from which on there are any. Last it says that the operator spoke
// in the item's conversation on the playground, whose messages have such ids,
// when the conversation itself isn't there to say so.
const followedQuery = `SELECT i.id, i.ts, i.span, i.type, i.source, i.thread, i.conversation, i.data, c.playground,
	c.id IS NULL AND EXISTS (SELECT 1 FROM items m WHERE m.conversation = i.conversation AND m.conversation <> ''
		AND m.type = 'operator.message' AND json_extract(m.data, '$.id') LIKE 'pg-%')
	FROM items i LEFT JOIN conversations c ON c.id = i.conversation
	WHERE i.trace = ?1 AND i.id > ?2 AND i.id <= ?3 AND (i.type IN ('operator.message', 'front.block', 'telegram.unheard',
		'gateway.untaken', 'gateway.companion')
		OR i.type = 'runtime.guard' AND json_extract(i.data, '$.n') IS NOT NULL
		OR i.type = 'telegram.message' AND json_extract(i.data, '$.attachment') IS NOT NULL
			AND json_extract(i.data, '$.direction') = 'out' AND json_extract(i.data, '$.kind') = 'voice'
		OR i.type = 'telegram.call' AND json_extract(i.data, '$.state') = 'ended'
		OR ?4 <> '' AND i.id > ?4 AND i.type IN ('brain.note', 'brain.advice', 'brain.session', 'brain.wake', 'brain.turn',
			'brain.paused', 'brain.restored', 'brain.turn_end', 'brain.end', 'brain.tool_call', 'brain.worker'))
	ORDER BY i.id LIMIT ?5`

// followed are the types of the items the follower looks at.
func followed(typ string) bool {
	switch typ {
	case itemMessage, itemBlock, itemGuard, itemSent, itemCall, front.ItemUnheard, front.ItemUntaken, front.ItemCompanion:
		return true
	}
	return false
}

// follower makes the rows of other channels, for every operator whose log is
// open.
type follower struct {
	g *Gateway
	// made is the id from which on logs are followed that were opened before.
	made  string
	begun bool
	wake  chan struct{}
	logs  map[string]*reading

	mu   sync.Mutex
	live map[string]bool   // conversations of the live assistants
	late map[string]string // per operator the oldest item written late
	err  error
	// passing is when the pass that runs now began; zero between passes.
	passing time.Time
	// running says that there are passes, passes how many have begun and done
	// how many have ended; ended is closed with the next that does.
	running      bool
	passes, done int
	ended        chan struct{}
	soon         bool // lookSoon has a look on its way
	// leftOut is why inner rows were left out last, at leftAt.
	leftOut error
	leftAt  time.Time

	start *atStart // nil: this start closes no session
}

// reading is what the follower remembers of an operator's items.
type reading struct {
	begun  string          // the position this run of wisp began with
	at     string          // the newest item read
	stored string          // at, as the log has it
	saved  time.Time       // when that was stored
	whole  time.Time       // when the last read began that read all there was
	late   string          // the oldest item written late that wasn't read yet
	seen   map[string]bool // the items done with that the next read meets again
	// waits is since when a conversation isn't stored.
	waits map[string]time.Time
	// failed is why the last read didn't work, and next when it is tried again.
	failed error
	next   time.Time
	// compared says that the sessions' rows were compared with the brain's.
	compared bool
	// swept is when the workers' rows were last compared with their manager.
	swept time.Time
}

func newFollower(g *Gateway) *follower {
	return &follower{g: g, made: trace.NewID(time.Now()), wake: make(chan struct{}, 1), logs: map[string]*reading{},
		live: map[string]bool{}, late: map[string]string{}, ended: make(chan struct{})}
}

// saw notes an item of the live assistants. It must not block.
func (f *follower) saw(it trace.Item) {
	if !f.wants(it.Type, it.Trace) {
		return
	}
	if it.Conversation != "" {
		f.mu.Lock()
		if len(f.live) >= maxLive {
			clear(f.live) // then the database says it
		}
		f.live[it.Conversation] = true
		f.mu.Unlock()
	}
	if innerType(it.Type) {
		f.lookSoon()
		return
	}
	f.look()
}

func (f *follower) look() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// sawAll is saw for items written together. They can be written long after they
// were made, when the write is tried again: they are read from the first on then.
func (f *follower) sawAll(items []trace.Item, stored func(context.Context) error) func(context.Context) error {
	first := map[string]string{}
	for _, it := range items {
		f.saw(it)
		if id, ok := first[it.Trace]; f.wants(it.Type, it.Trace) && (!ok || it.ID < id) {
			first[it.Trace] = it.ID
		}
	}
	if len(first) == 0 {
		return stored
	}
	return func(ctx context.Context) error {
		if err := stored(ctx); err != nil {
			return err
		}
		f.mu.Lock()
		for operator, id := range first {
			if old, ok := f.late[operator]; !ok || id < old {
				f.late[operator] = id
			}
		}
		f.mu.Unlock()
		f.look()
		return nil
	}
}

// FollowProblem is why rows of other channels don't come at the moment: what
// failed, or that a pass is taking long, as on a database that hangs.
func (g *Gateway) FollowProblem() error {
	f := g.follower
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil && !f.passing.IsZero() {
		if took := time.Since(f.passing); took > g.cfg.SlowFollow {
			return fmt.Errorf("iosapp: behind: a pass has run for %s", took.Round(time.Second))
		}
	}
	return f.err
}

func (f *follower) run() {
	ctx := f.g.ctx
	f.mu.Lock()
	f.running = true
	f.mu.Unlock()
	for ctx.Err() == nil {
		f.mu.Lock()
		f.passing = time.Now()
		f.passes++
		f.mu.Unlock()
		p, err := f.pass(ctx)
		if ctx.Err() != nil {
			return
		}
		f.mu.Lock()
		f.err, f.passing = cmp.Or(err, errors.Join(p.failed...)), time.Time{}
		f.done = f.passes
		close(f.ended)
		f.ended = make(chan struct{})
		f.mu.Unlock()
		wake, wait := f.wake, f.g.cfg.Retry
		switch {
		case err != nil:
			f.warn(err)
			wake = nil // more items don't make it work
		case p.waits:
			wait = min(wait, convLook)
		}
		if !p.again.IsZero() {
			wait = max(0, min(wait, time.Until(p.again)))
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-time.After(wait):
		}
	}
}

func (f *follower) warn(err error) {
	f.g.log.Warn("iosapp: messages of other channels aren't shown in the app; trying again", "in", f.g.cfg.Retry, "err", err)
}

// passed is what came of a pass.
type passed struct {
	waits  bool      // an item waits for its conversation
	failed []error   // of the operators whose items can't be read
	again  time.Time // when the first of them is tried again; zero without
}

// pass reads what is new of every operator. One whose read failed is left out
// until it is tried again, the others are read all the same. err is what stops
// all of them.
func (f *follower) pass(ctx context.Context) (p passed, err error) {
	if !f.begun {
		if err := f.g.cfg.App.BeginFollowing(ctx, f.made); err != nil {
			return p, err
		}
		f.begun = true
	}
	logs, err := f.g.cfg.App.Following(ctx)
	if err != nil || len(logs) == 0 {
		return p, err
	}
	// Without the app's source nobody reads the log. It goes on from its
	// position when the source is back.
	if has, err := setup.HasApp(ctx, f.g.cfg.DB.Read()); err != nil || !has {
		return p, err
	}
	d, err := setup.FromResources(ctx, f.g.cfg.DB.Read())
	if err != nil {
		return p, err
	}
	f.g.cfg.Flush() // the items that woke it are on their way
	for _, l := range logs {
		r := f.reading(l)
		if r.failed == nil || !time.Now().Before(r.next) {
			w, err := f.read(ctx, d, l, r)
			p.waits = p.waits || w
			r.failed = nil
			if err != nil && ctx.Err() == nil {
				r.failed = fmt.Errorf("operator %s: %w", l.Operator, err)
				r.next = time.Now().Add(f.g.cfg.Retry)
				f.warn(r.failed)
			}
		}
		if r.failed != nil {
			p.failed = append(p.failed, r.failed)
			if p.again.IsZero() || r.next.Before(p.again) {
				p.again = r.next
			}
		}
	}
	return p, nil
}

// reading is what is remembered of the items of l's operator.
func (f *follower) reading(l applog.Following) *reading {
	r := f.logs[l.Operator]
	if r == nil {
		r = &reading{begun: l.At, at: l.At, stored: l.At, seen: map[string]bool{}, waits: map[string]time.Time{}}
		f.logs[l.Operator] = r
	}
	return r
}

// from is where a read begins, some way before the position: what has its rows
// is met again and skipped.
func (r *reading) from(l applog.Following, keep time.Duration, now time.Time) string {
	back, last := firstOverlap, now
	if !r.whole.IsZero() {
		// By the running clock, so that nothing written since the last read is
		// missed when the clock was set back meanwhile.
		back, last = overlap, now.Add(-time.Since(r.whole))
	}
	if at := trace.TimeOf(r.at); at.Before(last) {
		last = at
	}
	id := trace.NewID(last.Add(-back))
	if r.late != "" {
		id = min(id, trace.NewID(trace.TimeOf(r.late).Add(-time.Millisecond)))
	}
	if keep > 0 {
		// The rows of what is older and was read may have been removed.
		id = max(id, min(r.at, trace.NewID(now.Add(-keep))))
	}
	return max(id, l.From)
}

// read makes the rows of an operator's new items.
func (f *follower) read(ctx context.Context, d setup.Data, l applog.Following, r *reading) (waits bool, err error) {
	f.mu.Lock()
	if late, ok := f.late[l.Operator]; ok && (r.late == "" || late < r.late) {
		r.late = late
	}
	delete(f.late, l.Operator) // what is written from now on is noted anew
	f.mu.Unlock()
	began := time.Now()
	var newest string
	if err := f.g.cfg.DB.Read().QueryRowContext(ctx, `SELECT COALESCE(MAX(id), '') FROM items WHERE trace = ?`, l.Operator).Scan(&newest); err != nil {
		return false, fmt.Errorf("iosapp: %w", err)
	}
	first, j := r.from(l, d.Conversations.Keep, began), f.jobs(l.Operator)
	for from, more := first, true; more; {
		items, err := f.items(ctx, l, from, newest)
		if err != nil {
			return false, err
		}
		more = len(items) == followBatch
		upTo := newest
		if more {
			upTo = items[len(items)-1].id
		}
		var changes []change
		var done []string
		read := from
		for _, it := range items {
			if !r.seen[it.id] {
				var c change
				var live, known bool
				if it.isInner() {
					c, known = f.inner(ctx, d, l, r, j, it)
				} else if live, known = f.isLive(r, it); live && known {
					if c, err = f.change(ctx, d, l.Operator, it); err != nil {
						return false, err
					}
				}
				if !known {
					// Its rows come before those of later items.
					waits, more, upTo = true, false, read
					break
				}
				switch {
				case c.skip:
				case c.do == nil:
					done = append(done, it.id)
				default:
					changes = append(changes, c)
				}
			}
			read = it.id
		}
		made, err := f.store(ctx, l.Operator, r, j, upTo, changes)
		if err != nil {
			return false, err
		}
		for _, id := range append(done, made...) {
			r.seen[id] = true
		}
		from = upTo
	}
	if waits {
		return true, nil
	}
	r.whole, r.late = began, ""
	if f.g.cfg.Files != nil {
		f.g.cfg.Files.SetCaughtUp(l.Operator)
	}
	maps.DeleteFunc(r.seen, func(id string, _ bool) bool { return id < first })
	if !r.compared && f.start != nil && l.Inner != "" {
		// It holds up no other row.
		if err := f.compare(ctx, l.Operator); err != nil {
			f.g.log.Warn("iosapp: sessions that ended aren't closed in the app's log; trying again", "operator", l.Operator, "err", err)
			return false, nil
		}
	}
	r.compared = true
	// After the items, so that a worker's end that was written is seen first.
	if l.Inner != "" && time.Since(r.swept) >= f.g.cfg.LostWorkers {
		if !r.swept.IsZero() {
			if err := f.endLostWorkers(ctx, l.Operator); err != nil {
				f.g.log.Warn("iosapp: workers that ended aren't closed in the app's log; trying again", "operator", l.Operator, "err", err)
			}
		}
		r.swept = time.Now()
	}
	return false, nil
}

// entry is an item the follower reads.
type entry struct {
	id, span, typ, source, thread, conversation string

	ts         time.Time
	data       []byte
	playground sql.NullBool // its conversation's, when that is stored
	tried      bool         // a message of the playground is in its conversation
}

func (f *follower) items(ctx context.Context, l applog.Following, from, to string) ([]entry, error) {
	rows, err := f.g.cfg.DB.Read().QueryContext(ctx, followedQuery, l.Operator, from, to, l.Inner, followBatch)
	if err != nil {
		return nil, fmt.Errorf("iosapp: %w", err)
	}
	defer rows.Close()
	var out []entry
	for rows.Next() {
		var it entry
		var ts int64
		if err := rows.Scan(&it.id, &ts, &it.span, &it.typ, &it.source, &it.thread, &it.conversation, &it.data, &it.playground, &it.tried); err != nil {
			return nil, fmt.Errorf("iosapp: %w", err)
		}
		it.ts = time.UnixMilli(ts)
		out = append(out, it)
	}
	return out, rows.Err()
}

// isLive says whether an item is of the live assistants, not the playground's,
// and whether that is known. Only the conversation tells it, which is written
// through a queue of its own. When that write failed the conversation never
// comes: after a while the item counts as live, unless the playground's operator
// spoke in it.
func (f *follower) isLive(r *reading, it entry) (live, known bool) {
	f.mu.Lock()
	here := f.live[it.conversation]
	f.mu.Unlock()
	switch {
	case it.conversation == "" || here:
		return true, true
	case it.playground.Valid:
		delete(r.waits, it.conversation)
		return !it.playground.Bool, true
	case r.whole.IsZero() && it.id <= r.begun:
		return !it.tried, true // decided by the run before
	}
	since, ok := r.waits[it.conversation]
	if !ok {
		r.waits[it.conversation] = time.Now()
	}
	return !it.tried, ok && time.Since(since) >= f.g.cfg.ConversationWait
}

// change is what an item changes in the log. do says whether it did it, or found
// it done: else the item is looked at again.
type change struct {
	id string
	do func(*applog.Tx) (bool, error)
	// inner says that it makes or changes inner rows only, and skip that there is
	// nothing to do yet but may be later.
	inner, skip bool
}

// store makes the rows of some items in one transaction, which stores the
// position too, and returns the items that are done with. Without rows to make
// the position is stored only now and then. Inner rows that break the
// transaction are left out for good, so that the others come.
func (f *follower) store(ctx context.Context, operator string, r *reading, j jobs, upTo string, changes []change) ([]string, error) {
	at := max(r.at, upTo)
	if len(changes) == 0 && (at == r.stored || time.Since(r.saved) < f.g.cfg.Retry) {
		r.at = at
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, followLimit)
	defer cancel()
	var made []string
	write := func(inner bool) error {
		return f.g.cfg.App.Follow(ctx, operator, at, func(tx *applog.Tx) error {
			made = nil
			for _, c := range changes {
				if c.inner && !inner {
					made = append(made, c.id)
					continue
				}
				ok, err := c.do(tx)
				if err != nil {
					return fmt.Errorf("item %s: %w", c.id, err)
				}
				if ok {
					made = append(made, c.id)
				}
			}
			if !inner {
				return tx.SkipInner(at) // the next start doesn't try them either
			}
			return nil
		})
	}
	err := write(true)
	if n := count(changes, func(c change) bool { return c.inner }); err != nil && n > 0 && broken(err) && write(false) == nil {
		f.leave(operator, n, err)
		clear(j.known)
		err = nil
	}
	if err != nil {
		return nil, err
	}
	r.at, r.stored, r.saved = at, at, time.Now()
	return made, nil
}

// via is the channel of a source as rows name it; empty when what is said on it
// isn't shown.
func via(d setup.Data, source string) (via string, src front.Source) {
	src, _ = d.Catalog.Source(source)
	switch src.Channel {
	case "telegram", "web":
		return src.Channel, src
	case "desktop": // it has no gateway: the web chat stands in for it
		return "web", src
	}
	return "", src
}

// change is what an item changes; without a do it changes nothing. Files are
// read here, outside any transaction.
func (f *follower) change(ctx context.Context, d setup.Data, operator string, it entry) (change, error) {
	channel, src := via(d, it.source)
	if channel == "" || src.Live && it.typ != itemCall && it.typ != front.ItemCompanion {
		return change{}, nil
	}
	var do func(*applog.Tx) (bool, error)
	var err error
	switch it.typ {
	case itemMessage, front.ItemUnheard, front.ItemUntaken:
		do, err = f.message(ctx, operator, channel, src, it)
	case itemBlock, itemGuard, front.ItemCompanion:
		do, err = f.delivery(ctx, d, operator, channel, it)
	case itemSent:
		do, err = f.voiceFile(ctx, operator, it)
	case itemCall:
		do, err = callLine(channel, it)
	}
	if errors.Is(err, errUnreadable) {
		f.unreadable(operator, it, err)
		return change{}, nil
	}
	return change{id: it.id, do: do}, err
}

// unreadable notes an item that will never read: it must not stand in the way of
// the others.
func (f *follower) unreadable(operator string, it entry, err error) {
	f.g.log.Warn("iosapp: an item can't be shown in the app", "operator", operator, "item", it.id, "type", it.typ, "err", err)
}

func count[T any](all []T, is func(T) bool) (n int) {
	for _, x := range all {
		if is(x) {
			n++
		}
	}
	return n
}

var errUnreadable = errors.New("its data can't be read")

func (it entry) read(v any) error {
	if err := json.Unmarshal(it.data, v); err != nil {
		return fmt.Errorf("%w: %w", errUnreadable, err)
	}
	return nil
}

// spoke is an item of the operator's message.
type spoke struct {
	ID     string       `json:"id"`
	Text   string       `json:"text"`
	Said   string       `json:"said"`
	Files  []front.File `json:"files"`
	At     time.Time    `json:"at"`
	Reason string       `json:"reason"`
	Line   string       `json:"line"`
}

// message makes the rows of an operator's message. One that no assistant took,
// or a voice note without words, is failed, and the line the operator got
// follows. A later try that gets further changes those rows.
func (f *follower) message(ctx context.Context, operator, channel string, src front.Source, it entry) (func(*applog.Tx) (bool, error), error) {
	var m spoke
	if err := it.read(&m); err != nil || m.ID == "" {
		return nil, err
	}
	if m.At.IsZero() {
		m.At = it.ts
	}
	failed := it.typ != itemMessage
	old, err := f.g.cfg.App.Said(ctx, operator, m.ID, m.At)
	if err != nil || len(old) > 0 && old[0].State != applog.StateFailed {
		return nil, err
	}
	spoken := src.In == front.Speech
	var files []applog.File
	for _, file := range m.Files {
		rec, err := f.g.fileOf(ctx, operator, file)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			files = append(files, *rec)
		}
	}
	text := m.Text
	if len(files) > 0 && !spoken {
		text = m.Said
	}
	rows := rowsOf(delivery{Delivery: front.Delivery{Text: text}}, files)
	if spoken {
		rows = []applog.Row{{Transcript: applog.TranscriptDone}}
		if strings.TrimSpace(text) == "" {
			rows[0].Transcript, rows[0].TranscriptReason = applog.TranscriptFailed, m.Reason
		} else {
			rows[0].Text = cut(text, maxText)[0]
		}
		if len(files) > 0 {
			rows[0].File = files[0].ID
		}
	}
	if len(rows) == 0 {
		return nil, nil
	}
	for i := range rows {
		r := &rows[i]
		r.Chat, r.From, r.Via, r.At, r.Ref, r.Written = applog.QuickChat, applog.FromOperator, channel, m.At, m.ID, m.At
		r.Part, r.State = 0, applog.StateDone
		if failed {
			r.State = applog.StateFailed
		}
		if r.Text != "" {
			r.Format = "plain"
		}
	}
	return func(tx *applog.Tx) (bool, error) {
		old, err := tx.Said(m.ID, m.At)
		if err != nil {
			return false, err
		}
		if len(old) > 0 {
			return true, further(tx, old, rows, files)
		}
		for _, file := range files {
			if err := tx.ShowFile(file); err != nil {
				return false, err
			}
		}
		out, err := tx.Insert(rows...)
		if err != nil || m.Line == "" || !failed {
			return true, err
		}
		_, err = tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromSystem, Via: channel, At: it.ts, ReplyTo: out[0].ID,
			Text: m.Line, Format: "plain"})
		return true, err
	}, nil
}

// further brings the rows of a message on to where a later try got it. Nothing
// ever goes back.
func further(tx *applog.Tx, old, rows []applog.Row, files []applog.File) error {
	if old[0].State != applog.StateFailed {
		return nil
	}
	words := old[0].Transcript == applog.TranscriptFailed && rows[0].Transcript == applog.TranscriptDone
	file := words && old[0].File == "" && rows[0].File != ""
	if file {
		if err := tx.ShowFile(files[0]); err != nil {
			return err
		}
	}
	for i, o := range old {
		if err := tx.Change(o.ID, func(r *applog.Row) {
			r.State = rows[0].State
			if i == 0 && words {
				r.Text, r.Format, r.Transcript, r.TranscriptReason = rows[0].Text, rows[0].Format, applog.TranscriptDone, ""
			}
			if i == 0 && file {
				r.File = rows[0].File
			}
		}); err != nil {
			return err
		}
	}
	return nil
}

// delivery makes the rows of what the assistant sent: a block, files left over
// from a spoken one, or a call's text that went to the chat.
func (f *follower) delivery(ctx context.Context, d setup.Data, operator, channel string, it entry) (func(*applog.Tx) (bool, error), error) {
	a := answer{turn: it.span}
	if err := it.read(&a); err != nil {
		return nil, err
	}
	if it.typ == itemGuard {
		a.Kind, a.Target = a.After.Kind, a.After.Target
	}
	if a.Kind == front.KindNone || a.Kind == front.KindTask || a.N == 0 || a.turn == "" || a.Copy {
		return nil, nil // nothing was sent, or the app has its own copy
	}
	if it.typ == front.ItemCompanion {
		a.Spoken = true // it was written to be heard
		if to, _ := via(d, a.Target); to == "" {
			return nil, nil // the app's own
		}
	}
	if has, err := f.g.cfg.App.HasDelivery(ctx, operator, a.turn, a.N); err != nil || has {
		return nil, err
	}
	v := a.delivery()
	files, err := f.g.shown(ctx, operator, v)
	if err != nil {
		return nil, err
	}
	rows := rowsOf(v, files)
	if len(rows) == 0 {
		return nil, nil
	}
	return func(tx *applog.Tx) (bool, error) {
		if has, _, err := tx.Delivered(a.turn, a.N, ""); err != nil || has {
			return true, err
		}
		asked, err := tx.Asked(a.Re) // no row for a note
		if err != nil && !errors.Is(err, applog.ErrNoRow) {
			return false, err
		}
		for i := range rows {
			rows[i].Chat, rows[i].Via, rows[i].At, rows[i].ReplyTo = applog.QuickChat, channel, it.ts, asked.ID
		}
		for _, file := range files {
			if err := tx.ShowFile(file); err != nil {
				return false, err
			}
		}
		_, err = tx.Insert(rows...)
		return true, err
	}, nil
}

// voiceFile gives the row of a spoken answer the voice note it was sent as.
func (f *follower) voiceFile(ctx context.Context, operator string, it entry) (func(*applog.Tx) (bool, error), error) {
	var m struct {
		N          int    `json:"n"`
		Attachment string `json:"attachment"`
		Size       int64  `json:"size"`
		Seconds    int    `json:"duration_s"`
		Waveform   string `json:"waveform"`
	}
	if err := it.read(&m); err != nil || it.span == "" || m.N == 0 {
		return nil, err
	}
	rec, err := f.g.fileOf(ctx, operator, front.File{ID: m.Attachment, Kind: appfiles.KindVoice, Name: "voice.ogg", MIME: "audio/ogg",
		Size: m.Size, Duration: m.Seconds, Waveform: m.Waveform})
	if err != nil || rec == nil {
		return nil, err
	}
	return func(tx *applog.Tx) (bool, error) {
		row, err := tx.First(it.span, m.N)
		if errors.Is(err, applog.ErrNoRow) {
			return false, nil // its block can still be written
		}
		if err != nil || row.File != "" || row.Via == "" {
			return true, err
		}
		if err := tx.ShowFile(*rec); err != nil {
			return false, err
		}
		return true, tx.Change(row.ID, func(r *applog.Row) { r.File = rec.ID })
	}, nil
}

// callLine makes the one row of a call that has ended.
func callLine(channel string, it entry) (func(*applog.Tx) (bool, error), error) {
	var m struct {
		Seconds int `json:"duration_s"`
	}
	if err := it.read(&m); err != nil {
		return nil, err
	}
	text := "Call on Telegram, not answered"
	if m.Seconds > 0 {
		text = fmt.Sprintf("Call on Telegram, %d min", max(1, (m.Seconds+30)/60))
	}
	return func(tx *applog.Tx) (bool, error) {
		if made, err := tx.Made(it.id); err != nil || made {
			return true, err
		}
		_, err := tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromSystem, Via: channel, At: it.ts, Text: text, Format: "plain", Ref: it.id})
		return true, err
	}, nil
}

// fileOf is the record of a file that an item names; nil when the app can't have
// one.
func (g *Gateway) fileOf(ctx context.Context, operator string, f front.File) (*applog.File, error) {
	if g.cfg.Files == nil {
		return nil, nil
	}
	rec, err := g.cfg.Files.Shown(ctx, operator, attachment.Attachment{ID: f.ID, Operator: operator, Kind: f.Kind, Name: f.Name, MIME: f.MIME, Size: f.Size})
	if appfiles.Unmarked(err) {
		g.log.Warn("iosapp: a file isn't shown in the app", "operator", operator, "file", f.ID, "err", err)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if f.Kind == appfiles.KindVoice {
		rec.Kind, rec.Waveform = f.Kind, f.Waveform
		rec.Duration = sql.NullInt64{Int64: int64(f.Duration), Valid: true}
	}
	return &rec, nil
}

// await takes what comes on ch, or gives ctx's error. What is there already
// wins over a ctx that has ended: select alone would pick one at random.
func await[T any](ctx context.Context, ch <-chan T) (T, error) {
	select {
	case v := <-ch:
		return v, nil
	case <-ctx.Done():
	}
	select {
	case v := <-ch:
		return v, nil
	default:
		var zero T
		return zero, ctx.Err()
	}
}

// KeepVoice keeps a voice note of Telegram, sent or got, for the operator's log,
// and says how its item names it: nil when nobody would see it, or it can't be
// kept, and then the message goes on without. It takes at most keepVoiceLimit.
func (g *Gateway) KeepVoice(ctx context.Context, operator string, v telegram.VoiceNote) *front.File {
	if g.cfg.Files == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, g.keepVoiceLimit)
	defer cancel()
	type result struct {
		file *front.File
		err  error
	}
	kept := make(chan result, 1)
	go func() {
		file, err := g.keepVoice(ctx, operator, v)
		kept <- result{file, err}
	}()
	if g.onKeepWait != nil {
		g.onKeepWait(func() bool { return len(kept) > 0 })
	}
	r, err := await(ctx, kept)
	if err != nil {
		r.err = err
	}
	if r.err != nil {
		g.log.Warn("iosapp: a voice note isn't kept for the app", "operator", operator, "err", r.err)
	}
	return r.file
}

func (g *Gateway) keepVoice(ctx context.Context, operator string, v telegram.VoiceNote) (*front.File, error) {
	if to, err := g.cfg.App.FollowedTo(ctx, operator); err != nil || to.IsZero() {
		return nil, err // the app was never used
	}
	if has, err := setup.HasApp(ctx, g.cfg.DB.Read()); err != nil || !has {
		return nil, err
	}
	rec, err := g.cfg.Files.KeepVoice(ctx, operator, v.Message, v.OGG, v.Seconds, v.Waveform)
	if err != nil {
		return nil, err
	}
	return &front.File{ID: rec.ID, Kind: rec.Kind, Name: rec.Name, MIME: rec.MIME, Size: rec.Size, Duration: v.Seconds, Waveform: rec.Waveform}, nil
}
