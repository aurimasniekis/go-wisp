// Package conversation groups items into conversations: one interaction,
// started by the operator on a source, by a call, or by the brain, so that
// everything in it can be found, read and reviewed together
// ("Conversations" in docs/console.md).
//
// A Tracker sits in front of the item sink. It gives each item its
// conversation id from what the item is (an operator message, a call going
// live, a brain note), from its turn's span and from its thread, and keeps
// the conversations table up to date. It needs no model and nothing from the
// Front or the brain but their items.
package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Origins of a conversation.
const (
	OriginOperator = "operator" // the operator wrote or spoke on a source
	OriginCall     = "call"     // a live source went live
	OriginBrain    = "brain"    // a routine, a timer, or a late note of the brain
	OriginEvent    = "event"    // a Pulse event or state
	OriginAPI      = "api"      // an outside call
)

// DefaultIdle is how long a quiet conversation stays open.
const DefaultIdle = 30 * time.Minute

// Settings are the settings/conversations document.
type Settings struct {
	// Idle ends a conversation after this long without an item; DefaultIdle
	// when zero.
	Idle time.Duration `yaml:"idle" json:"idle,omitempty"`
	// Sources overrides Idle per source id. Live sources end with the call.
	Sources map[string]time.Duration `yaml:"sources" json:"sources,omitempty"`
	// Keep deletes conversations this long after they end, with their
	// items and their workers' recordings and directories; those with
	// feedback are kept. Zero keeps everything.
	Keep time.Duration `yaml:"keep" json:"keep,omitempty"`
}

// Validate reports negative durations.
func (s Settings) Validate() error {
	if s.Idle < 0 {
		return fmt.Errorf("conversations: idle %v is negative", s.Idle)
	}
	if s.Keep < 0 || s.Keep > 0 && s.Keep < time.Hour {
		return fmt.Errorf("conversations: keep %v: use at least 1h, or 0 to keep everything", s.Keep)
	}
	for src, d := range s.Sources {
		if d <= 0 {
			return fmt.Errorf("conversations: source %s: idle %v is not positive", src, d)
		}
	}
	return nil
}

func (s Settings) idle(source string) time.Duration {
	if d := s.Sources[source]; d > 0 {
		return d
	}
	if s.Idle > 0 {
		return s.Idle
	}
	return DefaultIdle
}

type conv struct {
	id, trace, origin, source, follows string
	chat                               int64 // the app's topic it is in; 0 for none
	started, last                      time.Time
	live, ended                        bool
	sum                                Summary
}

// Summary is what the conversation list shows of a conversation, counted
// from its items as they pass.
type Summary struct {
	// First is the first message, note or wake, cut to 200 characters.
	First    string  `json:"first,omitempty"`
	Items    int     `json:"items"`
	Turns    int     `json:"turns"`
	Sessions int     `json:"sessions"`
	CostUSD  float64 `json:"cost_usd"`
	Problems int     `json:"problems"`
}

func (s *Summary) add(it trace.Item) {
	s.Items++
	switch it.Type {
	case "operator.message", "brain.note", "brain.wake":
		if s.First == "" {
			txt, _ := field(it.Data, "text").(string)
			if r := []rune(txt); len(r) > 200 {
				txt = string(r[:199]) + "…"
			}
			s.First = txt
		}
	case "front.turn":
		s.Turns++
	case "brain.session":
		s.Sessions++
	case "front.output":
		c, _ := field(it.Data, "cost_usd").(float64)
		s.CostUSD += c
	case "brain.turn_end":
		if r, ok := field(it.Data, "result").(map[string]any); ok {
			c, _ := r["cost_usd"].(float64)
			s.CostUSD += c
		}
	case "front.problem", "brain.problem", "front.rejected":
		s.Problems++
	}
}

func (c *conv) idleAt(s Settings) time.Time {
	if c.live {
		return time.Time{} // a call ends when it ends
	}
	return c.last.Add(s.idle(c.source))
}

// Config configures a Tracker.
type Config struct {
	DB       *store.DB
	Next     trace.Sink
	Settings Settings
	Feed     *changefeed.Recorder // may be nil
	Log      *slog.Logger
	// Playground marks the conversations this tracker starts as playground
	// ones (wisp serve's playground runs its own operators).
	Playground bool
	// Changed is told when a conversation starts or ends. It must not
	// block or call the tracker.
	Changed func(Change)
}

// Change is a conversation that started or ended.
type Change struct {
	ID, Operator, Origin, Source, Follows string
	Started, Last                         time.Time
	Live, Ended                           bool
	Summary                               Summary
}

// Tracker assigns conversations to items and forwards them to Next.
type Tracker struct {
	cfg Config
	log *slog.Logger

	mu       sync.Mutex
	open     map[string]*conv // by id, until ended
	bySource map[string]*conv // by sourceKey: the open operator or call conversation
	bySpan   map[string]string
	byThread map[string]*conv
	spans    []string // bySpan keys in order, to bound the map
	closed   bool

	ops  chan op
	done chan struct{}
}

type op struct {
	c     conv
	isNew bool
}

const maxSpans = 4096

// New returns a Tracker that has loaded the open conversations from the
// database and whose writer runs until Close.
func New(ctx context.Context, cfg Config) (*Tracker, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Next == nil {
		cfg.Next = trace.Discard
	}
	t := &Tracker{cfg: cfg, log: cfg.Log, open: map[string]*conv{}, bySource: map[string]*conv{}, bySpan: map[string]string{},
		byThread: map[string]*conv{}, ops: make(chan op, 1024), done: make(chan struct{})}
	if err := t.load(ctx); err != nil {
		return nil, err
	}
	go t.write()
	return t, nil
}

func (t *Tracker) load(ctx context.Context) error {
	rows, err := t.cfg.DB.Read().QueryContext(ctx, `SELECT id, operator, origin, source, started_at, last_at, follows, live, summary,
			COALESCE((SELECT json_extract(i.data, '$.chat') FROM items i WHERE i.conversation = conversations.id AND i.type = 'operator.message' LIMIT 1), 0)
		FROM conversations WHERE ended_at IS NULL AND playground = ?`, t.cfg.Playground)
	if err != nil {
		return fmt.Errorf("conversation: load: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		c := &conv{}
		var started, last int64
		var sum string
		if err := rows.Scan(&c.id, &c.trace, &c.origin, &c.source, &started, &last, &c.follows, &c.live, &sum, &c.chat); err != nil {
			return fmt.Errorf("conversation: load: %w", err)
		}
		_ = json.Unmarshal([]byte(sum), &c.sum) // a bad summary starts again
		c.started, c.last = time.UnixMicro(started), time.UnixMicro(last)
		t.open[c.id] = c
		if c.source != "" && (c.origin == OriginOperator || c.origin == OriginCall) {
			t.bySource[sourceKey(c.trace, c.source, c.chat)] = c
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// The threads of open conversations.
	trows, err := t.cfg.DB.Read().QueryContext(ctx, `SELECT i.thread, i.conversation, MAX(i.id) FROM items i
		JOIN conversations c ON c.id = i.conversation AND c.ended_at IS NULL AND c.playground = ? WHERE i.thread != '' GROUP BY i.thread`,
		t.cfg.Playground)
	if err != nil {
		return fmt.Errorf("conversation: load threads: %w", err)
	}
	defer trows.Close()
	for trows.Next() {
		var thread, id, last string
		if err := trows.Scan(&thread, &id, &last); err != nil {
			return err
		}
		if c := t.open[id]; c != nil {
			t.byThread[thread] = c
		}
	}
	return trows.Err()
}

// Emit assigns the item's conversation and passes it on.
func (t *Tracker) Emit(it trace.Item) {
	t.cfg.Next.Emit(t.placed(it))
}

// EmitAll assigns the items' conversations and passes them on together.
func (t *Tracker) EmitAll(items []trace.Item) (stored func(context.Context) error) {
	out := make([]trace.Item, len(items))
	for i, it := range items {
		out[i] = t.placed(it)
	}
	return trace.EmitAll(t.cfg.Next, out)
}

// placed is the item with its conversation.
func (t *Tracker) placed(it trace.Item) trace.Item {
	if it.Conversation == "" {
		t.mu.Lock()
		if c := t.assignOpen(&it); c != nil {
			it.Conversation = c.id
			c.sum.add(it)
			if it.TS.After(c.last) {
				c.last = it.TS
			}
			t.push(*c, false)
		}
		t.mu.Unlock()
	}
	return it
}

// assignOpen assigns while the tracker is open. t.mu is held.
func (t *Tracker) assignOpen(it *trace.Item) *conv {
	if t.closed {
		return nil
	}
	return t.assign(it)
}

// assign picks the item's conversation, starting or ending conversations as
// the item says. t.mu is held.
func (t *Tracker) assign(it *trace.Item) *conv {
	t.expire(it.TS)
	key := sourceKey(it.Trace, it.Source, 0)
	switch it.Type {
	case "operator.message":
		chat, _ := field(it.Data, "chat").(float64)
		if n, ok := field(it.Data, "chat").(int64); ok {
			chat = float64(n)
		}
		key = sourceKey(it.Trace, it.Source, int64(chat))
		c := t.bySource[key]
		if c == nil {
			c = t.startIn(it, OriginOperator, it.Source, "", int64(chat))
		}
		t.spanOf(it.Span, c)
		return c
	case "source.status":
		active, _ := field(it.Data, "active").(bool)
		c := t.bySource[key]
		switch {
		case active && c == nil:
			c = t.start(it, OriginCall, it.Source, "")
			c.live = true
		case active:
			c.live = true
		case c != nil && c.live:
			c.last = it.TS
			t.end(c)
		}
		if c != nil {
			t.spanOf(it.Span, c)
		}
		return c
	case "brain.note":
		c := t.thread(it, OriginBrain)
		t.spanOf(it.Span, c)
		return c
	case "front.block":
		c := t.open[t.bySpan[it.Span]]
		if c != nil && it.Thread != "" {
			// A task: the thread's work belongs where it was asked for.
			t.byThread[it.Thread] = c
		}
		return c
	case "brain.session":
		origin, _ := field(it.Data, "origin").(string)
		return t.thread(it, originOf(origin))
	case "brain.wake":
		origin, _ := field(it.Data, "origin").(string)
		return t.thread(it, originOf(origin))
	}
	if it.Thread != "" {
		if c := t.byThread[it.Thread]; c != nil {
			return c
		}
	}
	if it.Span != "" {
		if c := t.open[t.bySpan[it.Span]]; c != nil {
			return c
		}
	}
	// The runtime's items on a live source (a call's state, what the
	// recognizer heard, a greeting) belong to its open conversation.
	if it.Source != "" && it.Thread == "" {
		if c := t.bySource[key]; c != nil && c.live && !c.ended {
			return c
		}
	}
	// A turn is the brain at work and starts its thread's conversation;
	// bookkeeping (a session restored at startup, a hold, a session's end)
	// only joins an open one.
	if it.Thread != "" && it.Actor.Kind == trace.ActorBrain && it.Type == "brain.turn" {
		return t.thread(it, OriginBrain)
	}
	return nil
}

// thread returns the open conversation of the item's thread, starting one
// (that follows the thread's ended one, if any) when there is none.
func (t *Tracker) thread(it *trace.Item, origin string) *conv {
	if it.Thread == "" {
		return nil
	}
	c := t.byThread[it.Thread]
	if c != nil && !c.ended {
		return c
	}
	follows := ""
	if c != nil {
		follows = c.id
	}
	c = t.start(it, origin, "", follows)
	t.byThread[it.Thread] = c
	return c
}

func (t *Tracker) spanOf(span string, c *conv) {
	if span == "" || c == nil {
		return
	}
	if _, ok := t.bySpan[span]; ok {
		return // a turn belongs to the conversation of its first input
	}
	t.bySpan[span] = c.id
	t.spans = append(t.spans, span)
	if len(t.spans) > maxSpans {
		delete(t.bySpan, t.spans[0])
		t.spans = t.spans[1:]
	}
}

// sourceKey names the conversation the operator has on a source, and in one of
// the app's topics: each has its own.
func sourceKey(operator, source string, chat int64) string {
	return fmt.Sprintf("%s/%s/%d", operator, source, chat)
}

func (t *Tracker) start(it *trace.Item, origin, source, follows string) *conv {
	return t.startIn(it, origin, source, follows, 0)
}

func (t *Tracker) startIn(it *trace.Item, origin, source, follows string, chat int64) *conv {
	at := it.TS
	if at.IsZero() {
		at = time.Now()
	}
	c := &conv{id: trace.NewID(at), trace: it.Trace, origin: origin, source: source, follows: follows, chat: chat, started: at, last: at}
	t.open[c.id] = c
	if source != "" {
		t.bySource[sourceKey(c.trace, source, chat)] = c
	}
	t.push(*c, true)
	return c
}

func (t *Tracker) end(c *conv) {
	if c.ended {
		return
	}
	c.ended = true
	delete(t.open, c.id)
	if k := sourceKey(c.trace, c.source, c.chat); t.bySource[k] == c {
		delete(t.bySource, k)
	}
	t.push(*c, false)
}

// expire ends the conversations idle at now. t.mu is held.
func (t *Tracker) expire(now time.Time) {
	if now.IsZero() {
		return
	}
	for _, c := range t.open {
		if at := c.idleAt(t.cfg.Settings); !at.IsZero() && now.After(at) {
			t.end(c)
		}
	}
	for th, c := range t.byThread {
		if c.ended && now.Sub(c.last) > 7*24*time.Hour {
			delete(t.byThread, th) // a week-old thread starts afresh
		}
	}
}

// Sweep ends the conversations idle at now; run it every minute or so, so
// that quiet conversations are marked ended without a new item.
func (t *Tracker) Sweep(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expire(now)
}

// Run sweeps every interval until ctx ends.
func (t *Tracker) Run(ctx context.Context, interval time.Duration) {
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tk.C:
			t.Sweep(now)
		}
	}
}

func originOf(wakeOrigin string) string {
	switch wakeOrigin {
	case "event":
		return OriginEvent
	case "api":
		return OriginAPI
	default:
		return OriginBrain
	}
}

func field(data any, key string) any {
	switch d := data.(type) {
	case map[string]any:
		return d[key]
	case json.RawMessage:
		var m map[string]any
		if json.Unmarshal(d, &m) == nil {
			return m[key]
		}
	}
	// Typed data (a wake): through JSON.
	b, err := json.Marshal(data)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m[key]
}

// --- the writer ---

// push queues a write. t.mu is held.
func (t *Tracker) push(c conv, isNew bool) {
	if t.closed {
		return
	}
	if t.cfg.Changed != nil && (isNew || c.ended) {
		t.cfg.Changed(Change{ID: c.id, Operator: c.trace, Origin: c.origin, Source: c.source, Follows: c.follows,
			Started: c.started, Last: c.last, Live: c.live, Ended: c.ended, Summary: c.sum})
	}
	select {
	case t.ops <- op{c: c, isNew: isNew}:
	default:
		// Never block the Front: a full queue loses a last_at update, never
		// a new or ended conversation (those wait).
		if isNew || c.ended {
			t.ops <- op{c: c, isNew: isNew}
		}
	}
}

// EndAll ends an operator's open conversations, calls included, and
// returns their ids; the playground's Clear saves its conversations so.
func (t *Tracker) EndAll(operator string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var ids []string
	for _, c := range t.open {
		if c.trace != operator {
			continue
		}
		ids = append(ids, c.id)
		t.end(c)
	}
	slices.Sort(ids)
	return ids
}

// Close writes what is queued and stops the writer. Items emitted after
// Close are passed on without a conversation.
func (t *Tracker) Close() {
	t.mu.Lock()
	if !t.closed {
		t.closed = true
		close(t.ops)
	}
	t.mu.Unlock()
	<-t.done
}

func (t *Tracker) write() {
	defer close(t.done)
	for o := range t.ops {
		batch := []op{o}
	drain:
		for len(batch) < 256 {
			select {
			case o, ok := <-t.ops:
				if !ok {
					break drain
				}
				batch = append(batch, o)
			default:
				break drain
			}
		}
		if err := t.flush(batch); err != nil {
			t.log.Error("conversation.write", "err", err)
		}
	}
}

func (t *Tracker) flush(batch []op) error {
	ctx := context.Background()
	err := t.cfg.DB.Tx(ctx, "conversation.write", func(tx *store.Tx) error {
		for _, o := range batch {
			c := o.c
			sum, err := json.Marshal(c.sum)
			if err != nil {
				return err
			}
			if o.isNew {
				_, err = tx.ExecContext(ctx, `INSERT INTO conversations (id, operator, origin, source, started_at, last_at, follows, playground, live, summary)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.id, c.trace, c.origin, c.source, c.started.UnixMicro(), c.last.UnixMicro(),
					c.follows, t.cfg.Playground, c.live, string(sum))
				if err == nil {
					err = t.record(ctx, tx, c.id, changefeed.Created)
				}
				if err != nil {
					return err
				}
				continue
			}
			var ended any
			if c.ended {
				ended = c.idleEnd(t.cfg.Settings).UnixMicro()
			}
			res, err := tx.ExecContext(ctx, `UPDATE conversations SET last_at = MAX(last_at, ?), live = ?, summary = ?,
				ended_at = COALESCE(ended_at, ?) WHERE id = ? AND (ended_at IS NULL OR ? IS NULL)`,
				c.last.UnixMicro(), c.live, string(sum), ended, c.id, ended)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 && c.ended {
				if err := t.record(ctx, tx, c.id, changefeed.Updated); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return err
}

// idleEnd is when an ended conversation ended: its last item for a call,
// or when it went idle.
func (c conv) idleEnd(s Settings) time.Time {
	if c.live {
		return c.last
	}
	return c.last.Add(s.idle(c.source))
}

func (t *Tracker) record(ctx context.Context, tx *store.Tx, id, action string) error {
	if t.cfg.Feed == nil {
		return nil
	}
	_, err := t.cfg.Feed.Record(ctx, tx, changefeed.Change{Type: "conversation", ID: id, Action: action})
	return err
}
