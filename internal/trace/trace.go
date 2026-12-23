// Package trace is the record of everything the assistant does: one ordered
// list of items per operator. Parts emit items to a Sink as things happen;
// the SQLite sink keeps them in the items table. "Items" in docs/front.md
// lists the item types.
package trace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// ids makes item ids: ULIDs that sort in the order they were made, even
// within one millisecond.
var ids ulid.Generator

// NewID returns a new id for time t.
func NewID(t time.Time) string { return ids.NewAt(t).String() }

// TimeOf returns the time an id was made for; zero when id is none.
func TimeOf(id string) time.Time {
	u, err := ulid.Parse(id)
	if err != nil {
		return time.Time{}
	}
	return u.Time()
}

// Actor kinds.
const (
	ActorOperator = "operator"
	ActorFront    = "front"
	ActorRuntime  = "runtime"
	ActorBrain    = "brain"
)

// Actor is who did what an item records.
type Actor struct {
	Kind    string `json:"kind"`
	ID      string `json:"id,omitempty"`
	Model   string `json:"model,omitempty"`
	Session string `json:"session,omitempty"`
}

// Item is one thing that happened.
type Item struct {
	ID string    `json:"id"`
	TS time.Time `json:"ts"`
	// Trace is the operator's id: one operator, one conversation.
	Trace string `json:"trace"`
	// Span is the unit of work the item belongs to (a turn); Parent is the
	// span that started it.
	Span     string   `json:"span,omitempty"`
	Parent   string   `json:"parent,omitempty"`
	CausedBy []string `json:"caused_by,omitempty"`
	Actor    Actor    `json:"actor"`
	Type     string   `json:"type"`
	Source   string   `json:"source,omitempty"`
	Thread   string   `json:"thread,omitempty"`
	// Conversation groups the item with the rest of its interaction
	// (internal/conversation gives it).
	Conversation string `json:"conversation,omitempty"`
	// Data is type-specific. Items read back from the database hold it as
	// json.RawMessage.
	Data any `json:"data,omitempty"`
}

// Sink receives items. Emit must not block for long: the Front calls it
// while the operator waits.
type Sink interface {
	Emit(Item)
}

// BatchSink is a sink that can write items together.
type BatchSink interface {
	Sink
	// EmitAll queues items to be written in one transaction, all or none. The
	// function it returns waits until that was tried and returns its error.
	// Called again after a failure, it tries again.
	EmitAll(items []Item) (stored func(context.Context) error)
}

// EmitAll gives s the items together when it can take them so, else one by
// one: stored then knows of no failure.
func EmitAll(s Sink, items []Item) (stored func(context.Context) error) {
	if b, ok := s.(BatchSink); ok {
		return b.EmitAll(items)
	}
	for _, it := range items {
		s.Emit(it)
	}
	return func(context.Context) error { return nil }
}

// Discard drops every item.
var Discard Sink = discard{}

type discard struct{}

func (discard) Emit(Item) {}

// Mem keeps items in memory, for tests and tools.
type Mem struct {
	mu    sync.Mutex
	items []Item
}

// Emit appends it.
func (m *Mem) Emit(it Item) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = append(m.items, it)
}

// Items returns a copy of the items so far.
func (m *Mem) Items() []Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Item(nil), m.items...)
}

// Types returns the type of every item so far, in order.
func (m *Mem) Types() []string {
	var out []string
	for _, it := range m.Items() {
		out = append(out, it.Type)
	}
	return out
}

// DBSink writes items to the items table from a background goroutine, in
// the order they were emitted. Emit only blocks when its buffer is full.
type DBSink struct {
	db   *store.DB
	log  *slog.Logger
	ch   chan queued
	done chan struct{}
	// mu keeps Close from closing ch under an Emit.
	mu     sync.RWMutex
	closed bool
	// kept are the items to write again, only run touches them; unwritten says
	// that there are any.
	kept      []keptItem
	unwritten atomic.Bool
	// retry is retryEvery and after is time.After, but for a test.
	retry time.Duration
	after func(time.Duration) <-chan time.Time
}

// keptItem is an item whose write failed, as insertItem's values.
type keptItem struct {
	id, typ string
	args    []any
}

const (
	// maxKept bounds the items to write again; the oldest are lost first.
	maxKept = 256
	// retryEvery is how long the sink waits, from their first failure or a later
	// failed write, before it tries them again by itself.
	retryEvery = 5 * time.Second
)

// decides says whether a restart goes by items of this type to tell what the
// brain already has (live.Manager.GiveTask): one lost would run a job twice.
func decides(typ string) bool {
	switch typ {
	case "brain.wake", "brain.turn", "brain.dropped", "brain.unrouted":
		return true
	}
	return false
}

// NewDBSink starts a sink writing to db. Close flushes it.
func NewDBSink(db *store.DB, log *slog.Logger) *DBSink {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &DBSink{db: db, log: log, ch: make(chan queued, 4096), done: make(chan struct{}), retry: retryEvery, after: time.After}
	go s.run()
	return s
}

// Emit queues it for writing. After Close it is dropped: a delivery that
// outlives a stop may still report.
func (s *DBSink) Emit(it Item) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		s.log.Warn("trace.write: dropped, the sink is closed", "id", it.ID, "type", it.Type)
		return
	}
	s.ch <- queued{item: it}
}

// EmitAll queues items for one transaction, see BatchSink. After Close they
// are written only when stored is called.
func (s *DBSink) EmitAll(items []Item) (stored func(context.Context) error) {
	b := &batch{db: s.db, items: items, tried: make(chan struct{})}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		b.err = errors.New("trace: the sink is closed")
		close(b.tried)
		return b.stored
	}
	s.ch <- queued{batch: b}
	return b.stored
}

// batch is items to write in one transaction.
type batch struct {
	db    *store.DB
	items []Item
	tried chan struct{} // closed once the sink has tried

	mu  sync.Mutex
	err error // of the last try; read once tried is closed
}

func (b *batch) stored(ctx context.Context) error {
	select {
	case <-b.tried:
	case <-ctx.Done():
		return ctx.Err()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		b.err = insertAll(ctx, b.db, b.items)
	}
	return b.err
}

// insertAll writes items in one transaction. Those that are there already stay
// as they are: the try before may have been stored though it failed.
func insertAll(ctx context.Context, db *store.DB, items []Item) error {
	return db.Tx(ctx, "trace.batch", func(tx *store.Tx) error {
		for _, it := range items {
			args, err := it.values()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, insertItem+" ON CONFLICT (id) DO NOTHING", args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// Unwritten says whether items that tell what the brain already has still wait
// for another try, after a write that failed.
func (s *DBSink) Unwritten() bool { return s.unwritten.Load() }

// Flush waits until the items emitted before it are written, or their write
// has failed.
func (s *DBSink) Flush() {
	written := make(chan struct{})
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		<-s.done // Close writes what was queued
		return
	}
	s.ch <- queued{written: written}
	s.mu.RUnlock()
	<-written
}

// queued is an item or a batch to write, or a Flush's mark, closed when it is
// reached.
type queued struct {
	item    Item
	batch   *batch
	written chan struct{}
}

// Close writes the queued items, tries once more those whose write failed, and
// stops the sink.
func (s *DBSink) Close() {
	s.mu.Lock()
	s.closed = true
	close(s.ch)
	s.mu.Unlock()
	<-s.done
}

func (s *DBSink) run() {
	defer close(s.done)
	// The next try of the kept items. A Flush doesn't put it off.
	var retry <-chan time.Time
	for {
		if len(s.kept) == 0 {
			retry = nil
		} else if retry == nil {
			retry = s.after(s.retry)
		}
		select {
		case q, ok := <-s.ch:
			if !ok {
				s.writeKept()
				for _, k := range s.kept {
					s.log.Error("trace.write: lost", "id", k.id, "type", k.typ)
				}
				return
			}
			// A try can last as long as the database is locked, so the kept ones
			// are tried after a write that worked, and a write that failed starts
			// their wait anew: they don't make the queue or a stop wait longer.
			if s.write(q) {
				s.writeKept()
			} else if q.written == nil {
				retry = nil
			}
		case <-retry:
			retry = nil
			s.writeKept()
		}
	}
}

// write does what q asks for, and says whether it wrote something.
func (s *DBSink) write(q queued) bool {
	if q.written != nil {
		close(q.written)
		return false
	}
	if b := q.batch; b != nil {
		err := insertAll(context.Background(), s.db, b.items)
		if b.err = err; err != nil {
			s.log.Error("trace.write: a batch", "items", len(b.items), "err", err)
		}
		close(b.tried)
		return err == nil
	}
	it := q.item
	args, err := it.values()
	if err == nil {
		if _, err = s.db.Write().ExecContext(context.Background(), insertItem, args...); err != nil && decides(it.Type) {
			s.keep(keptItem{it.ID, it.Type, args})
		}
	}
	if err != nil {
		s.log.Error("trace.write", "id", it.ID, "type", it.Type, "err", err)
	}
	return err == nil
}

// keep keeps an item for another try.
func (s *DBSink) keep(k keptItem) {
	if len(s.kept) == maxKept {
		s.log.Error("trace.write: lost, too many wait", "id", s.kept[0].id, "type", s.kept[0].typ)
		s.kept = slices.Delete(s.kept, 0, 1)
	}
	s.kept = append(s.kept, k)
	s.unwritten.Store(true)
}

// writeKept tries the kept items again, up to the first that fails: that one
// goes last, so that it can't stand in the way of the others.
func (s *DBSink) writeKept() {
	for len(s.kept) > 0 {
		k := s.kept[0]
		s.kept = slices.Delete(s.kept, 0, 1)
		// The try before may have been stored though it failed.
		if _, err := s.db.Write().ExecContext(context.Background(), insertItem+" ON CONFLICT (id) DO NOTHING", k.args...); err != nil {
			s.log.Warn("trace.write: again", "id", k.id, "type", k.typ, "err", err)
			s.kept = append(s.kept, k)
			return
		}
	}
	s.unwritten.Store(false)
}

const insertItem = `INSERT INTO items (id, ts, trace, span, parent, caused_by, actor, type, source, thread, conversation, data)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// Insert writes one item.
func Insert(ctx context.Context, db *store.DB, it Item) error {
	args, err := it.values()
	if err != nil {
		return err
	}
	_, err = db.Write().ExecContext(ctx, insertItem, args...)
	return err
}

// values are insertItem's.
func (it Item) values() ([]any, error) {
	caused, err := json.Marshal(nonNil(it.CausedBy))
	if err != nil {
		return nil, err
	}
	actor, err := json.Marshal(it.Actor)
	if err != nil {
		return nil, err
	}
	data := []byte("{}")
	if it.Data != nil {
		if data, err = json.Marshal(it.Data); err != nil {
			return nil, fmt.Errorf("trace: item %s data: %w", it.Type, err)
		}
	}
	return []any{it.ID, it.TS.UnixMilli(), it.Trace, it.Span, it.Parent, string(caused), string(actor), it.Type, it.Source, it.Thread,
		it.Conversation, string(data)}, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Query selects items.
type Query struct {
	// Trace limits the items to one operator; empty means all.
	Trace string
	// Conversation limits the items to one conversation; empty means all.
	Conversation string
	// Thread limits the items to one thread (a brain session's); empty
	// means all.
	Thread string
	// After returns only items with a greater id.
	After string
	// Limit is the most items returned; 100 when zero.
	Limit int
}

// List returns items in order.
func List(ctx context.Context, db *store.DB, q Query) ([]Item, error) {
	if q.Limit <= 0 {
		q.Limit = 100
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT id, ts, trace, span, parent, caused_by, actor, type, source, thread, conversation, data
		FROM items WHERE (? = '' OR trace = ?) AND (? = '' OR conversation = ?) AND (? = '' OR thread = ?) AND id > ? ORDER BY id LIMIT ?`,
		q.Trace, q.Trace, q.Conversation, q.Conversation, q.Thread, q.Thread, q.After, q.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		it, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// Spans returns the items of the given types in the given spans, in order;
// a conversation's page uses it for the sessions its turns ran in, which
// belong to no one conversation.
func Spans(ctx context.Context, db *store.DB, spans []string, types ...string) ([]Item, error) {
	if len(spans) == 0 {
		return nil, nil
	}
	sj, err := json.Marshal(spans)
	if err != nil {
		return nil, err
	}
	tj, err := json.Marshal(types)
	if err != nil {
		return nil, err
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT id, ts, trace, span, parent, caused_by, actor, type, source, thread, conversation, data
		FROM items WHERE span IN (SELECT value FROM json_each(?)) AND (json_array_length(?) = 0 OR type IN (SELECT value FROM json_each(?)))
		ORDER BY id`, string(sj), string(tj), string(tj))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		it, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func scan(rows *sql.Rows) (Item, error) {
	var it Item
	var ts int64
	var caused, actor, data string
	if err := rows.Scan(&it.ID, &ts, &it.Trace, &it.Span, &it.Parent, &caused, &actor, &it.Type, &it.Source, &it.Thread, &it.Conversation, &data); err != nil {
		return it, err
	}
	it.TS = time.UnixMilli(ts)
	if err := json.Unmarshal([]byte(caused), &it.CausedBy); err != nil {
		return it, fmt.Errorf("trace: item %s caused_by: %w", it.ID, err)
	}
	if len(it.CausedBy) == 0 {
		it.CausedBy = nil
	}
	if err := json.Unmarshal([]byte(actor), &it.Actor); err != nil {
		return it, fmt.Errorf("trace: item %s actor: %w", it.ID, err)
	}
	it.Data = json.RawMessage(data)
	return it, nil
}
