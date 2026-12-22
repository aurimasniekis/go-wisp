// Package trace is the record of everything the assistant does: one ordered
// list of items per operator. Parts emit items to a Sink as things happen;
// the SQLite sink keeps them in the items table. "Items" in docs/front.md
// lists the item types.
package trace

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// ids makes item ids: ULIDs that sort in the order they were made, even
// within one millisecond.
var ids ulid.Generator

// NewID returns a new id for time t.
func NewID(t time.Time) string { return ids.NewAt(t).String() }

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
}

// NewDBSink starts a sink writing to db. Close flushes it.
func NewDBSink(db *store.DB, log *slog.Logger) *DBSink {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &DBSink{db: db, log: log, ch: make(chan queued, 4096), done: make(chan struct{})}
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

// Flush waits until the items emitted before it are written.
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

// queued is an item to write, or a Flush's mark, closed when it is reached.
type queued struct {
	item    Item
	written chan struct{}
}

// Close writes the queued items and stops the sink.
func (s *DBSink) Close() {
	s.mu.Lock()
	s.closed = true
	close(s.ch)
	s.mu.Unlock()
	<-s.done
}

func (s *DBSink) run() {
	defer close(s.done)
	for q := range s.ch {
		if q.written != nil {
			close(q.written)
			continue
		}
		it := q.item
		if err := Insert(context.Background(), s.db, it); err != nil {
			s.log.Error("trace.write", "id", it.ID, "type", it.Type, "err", err)
		}
	}
}

// Insert writes one item.
func Insert(ctx context.Context, db *store.DB, it Item) error {
	caused, err := json.Marshal(nonNil(it.CausedBy))
	if err != nil {
		return err
	}
	actor, err := json.Marshal(it.Actor)
	if err != nil {
		return err
	}
	data := []byte("{}")
	if it.Data != nil {
		if data, err = json.Marshal(it.Data); err != nil {
			return fmt.Errorf("trace: item %s data: %w", it.Type, err)
		}
	}
	_, err = db.Write().ExecContext(ctx, `INSERT INTO items (id, ts, trace, span, parent, caused_by, actor, type, source, thread, conversation, data)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		it.ID, it.TS.UnixMilli(), it.Trace, it.Span, it.Parent, string(caused), string(actor), it.Type, it.Source, it.Thread,
		it.Conversation, string(data))
	return err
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
