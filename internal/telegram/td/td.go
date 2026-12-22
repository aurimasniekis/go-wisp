// Package td is a client of TDLib through its JSON interface, loaded at run
// time with purego (no cgo; docs/gateways.md, "Native libraries").
//
// Requests carry an "@extra" id and their answers go back to the caller;
// everything else is an update, delivered in order on Updates. TDLib's
// td_receive serves every client of the process, so a process runs one
// Client over the real library (Start refuses a second).
//
// TDLib's JSON encodes int64 fields as strings (Int64 reads and writes
// them) and bytes as base64 (a Go []byte does the same); int32 and int53
// fields (user, chat and message ids) are plain numbers.
package td

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Error is TDLib's error answer ({"@type":"error","code":…,"message":…}).
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("td: %s (%d)", e.Message, e.Code) }

// ErrClosed means the client was closed before the answer came.
var ErrClosed = errors.New("td: client closed")

// ErrNotSent is ErrClosed for a request that never left: the client was
// closed already.
var ErrNotSent = fmt.Errorf("%w before the request was sent", ErrClosed)

// ErrRunning means the process already runs a client over the real TDLib.
var ErrRunning = errors.New("td: a TDLib client already runs in this process")

// Update is an update from TDLib: its type and the whole object.
type Update struct {
	Type string
	Raw  json.RawMessage
}

// Options configure a Client.
type Options struct {
	// Verbosity is TDLib's log verbosity (0 fatal errors … 5 debug); 1,
	// errors and warnings, when zero. Negative keeps TDLib's default.
	Verbosity int
	Log       *slog.Logger
}

// Client is one TDLib client.
type Client struct {
	lib  Lib
	id   int32
	log  *slog.Logger
	next atomic.Int64
	real bool

	mu      sync.Mutex
	pending map[int64]chan json.RawMessage
	closed  bool

	queue   *queue
	updates chan Update
	stop    chan struct{}
	done    chan struct{}
}

var realRunning atomic.Bool

// Start creates a client over lib and starts receiving. Over the real
// library (from Load) only one client may run in the process.
func Start(lib Lib, o Options) (*Client, error) {
	_, real := lib.(*library)
	if real && !realRunning.CompareAndSwap(false, true) {
		return nil, ErrRunning
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Verbosity >= 0 {
		v := o.Verbosity
		if v == 0 {
			v = 1
		}
		_, _ = execute(lib, map[string]any{"@type": "setLogVerbosityLevel", "new_verbosity_level": v})
	}
	c := &Client{
		lib: lib, log: o.Log, real: real,
		pending: map[int64]chan json.RawMessage{},
		queue:   newQueue(),
		updates: make(chan Update),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	c.id = lib.CreateClientID()
	go c.receive()
	go c.deliver()
	// TDLib starts sending updates after the first request.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = c.Call(ctx, map[string]any{"@type": "getOption", "name": "version"})
	}()
	return c, nil
}

// Updates delivers updates in the order TDLib sent them; it is closed when
// the client stops. Updates wait in an unbounded queue, so a slow reader
// never holds up answers.
func (c *Client) Updates() <-chan Update { return c.updates }

// Call sends a request and waits for its answer. req is a map, a struct or
// JSON (json.RawMessage, []byte) with an "@type"; an error answer is
// returned as *Error.
func (c *Client) Call(ctx context.Context, req any) (json.RawMessage, error) {
	body, err := encode(req)
	if err != nil {
		return nil, err
	}
	extra := c.next.Add(1)
	ch := make(chan json.RawMessage, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrNotSent
	}
	c.pending[extra] = ch
	c.mu.Unlock()
	c.lib.Send(c.id, string(withExtra(body, extra)))
	select {
	case raw, ok := <-ch:
		if !ok {
			return nil, ErrClosed
		}
		return answer(raw)
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, extra)
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Execute runs a request synchronously (only the requests TDLib documents as
// "can be called synchronously", such as getTextEntities or the log
// settings).
func (c *Client) Execute(req any) (json.RawMessage, error) { return execute(c.lib, req) }

// Execute runs a synchronous request on lib without a client.
func Execute(lib Lib, req any) (json.RawMessage, error) { return execute(lib, req) }

func execute(lib Lib, req any) (json.RawMessage, error) {
	body, err := encode(req)
	if err != nil {
		return nil, err
	}
	out := lib.Execute(string(body))
	if out == "" {
		return nil, errors.New("td: no answer")
	}
	return answer(json.RawMessage(out))
}

// Close asks TDLib to close the client, waits (up to ctx) for it to say it
// closed, and stops. Pending calls fail with ErrClosed.
func (c *Client) Close(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		<-c.done
		return nil
	}
	c.mu.Unlock()
	closedCh := c.queue.watch("authorizationStateClosed")
	select {
	case <-closedCh: // TDLib closed it already (a log-out)
	default:
		c.lib.Send(c.id, `{"@type":"close"}`)
	}
	var err error
	select {
	case <-closedCh:
	case <-ctx.Done():
		err = ctx.Err()
	}
	c.shutdown()
	return err
}

func (c *Client) shutdown() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		for k, ch := range c.pending {
			close(ch)
			delete(c.pending, k)
		}
		close(c.stop)
	}
	c.mu.Unlock()
	<-c.done
	if c.real {
		realRunning.Store(false)
	}
}

// receive reads from TDLib until the client stops.
func (c *Client) receive() {
	defer c.queue.close()
	for {
		select {
		case <-c.stop:
			return
		default:
		}
		s := c.lib.Receive(1.0)
		if s == "" {
			continue
		}
		var head struct {
			Type     string          `json:"@type"`
			Extra    json.RawMessage `json:"@extra"`
			ClientID *int32          `json:"@client_id"`
		}
		raw := json.RawMessage(s)
		if err := json.Unmarshal(raw, &head); err != nil {
			c.log.Warn("td: unreadable answer", "err", err)
			continue
		}
		if head.ClientID != nil && *head.ClientID != c.id {
			continue
		}
		if len(head.Extra) > 0 {
			if extra, err := strconv.ParseInt(string(bytes.Trim(head.Extra, `"`)), 10, 64); err == nil {
				c.mu.Lock()
				ch, ok := c.pending[extra]
				delete(c.pending, extra)
				c.mu.Unlock()
				if ok {
					ch <- raw
				}
				continue
			}
		}
		c.queue.push(Update{Type: head.Type, Raw: raw})
	}
}

// deliver moves updates from the queue to the Updates channel.
func (c *Client) deliver() {
	defer close(c.done)
	defer close(c.updates)
	for {
		u, ok := c.queue.pop()
		if !ok {
			return
		}
		select {
		case c.updates <- u:
		case <-c.stop:
			// Nobody reads any more: drain what is left.
			for {
				if _, ok := c.queue.pop(); !ok {
					return
				}
			}
		}
	}
}

// answer turns an error answer into *Error.
func answer(raw json.RawMessage) (json.RawMessage, error) {
	var head struct {
		Type string `json:"@type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, fmt.Errorf("td: unreadable answer: %w", err)
	}
	if head.Type == "error" {
		e := &Error{}
		_ = json.Unmarshal(raw, e)
		return nil, e
	}
	return raw, nil
}

// encode marshals a request; it must be a JSON object.
func encode(req any) ([]byte, error) {
	var b []byte
	switch r := req.(type) {
	case json.RawMessage:
		b = r
	case []byte:
		b = r
	case string:
		b = []byte(r)
	default:
		var err error
		if b, err = json.Marshal(req); err != nil {
			return nil, fmt.Errorf("td: request: %w", err)
		}
	}
	b = bytes.TrimSpace(b)
	if len(b) < 2 || b[0] != '{' {
		return nil, errors.New("td: a request must be a JSON object")
	}
	return b, nil
}

// withExtra puts "@extra" first in a JSON object.
func withExtra(body []byte, extra int64) []byte {
	rest := bytes.TrimSpace(body[1:])
	out := make([]byte, 0, len(body)+32)
	out = append(out, `{"@extra":`...)
	out = strconv.AppendInt(out, extra, 10)
	if len(rest) > 0 && rest[0] != '}' {
		out = append(out, ',')
	}
	return append(out, rest...)
}

// queue is an unbounded FIFO of updates, with one-shot watchers for an
// authorization state.
type queue struct {
	mu      sync.Mutex
	items   []Update
	ready   chan struct{}
	done    bool
	watches map[string][]chan struct{}
	seen    map[string]bool // the authorization states seen
}

func newQueue() *queue {
	return &queue{ready: make(chan struct{}, 1), watches: map[string][]chan struct{}{}, seen: map[string]bool{}}
}

func (q *queue) push(u Update) {
	q.mu.Lock()
	if u.Type == "updateAuthorizationState" {
		var s struct {
			State struct {
				Type string `json:"@type"`
			} `json:"authorization_state"`
		}
		if json.Unmarshal(u.Raw, &s) == nil {
			for _, ch := range q.watches[s.State.Type] {
				close(ch)
			}
			delete(q.watches, s.State.Type)
			q.seen[s.State.Type] = true
		}
	}
	q.items = append(q.items, u)
	q.mu.Unlock()
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// watch returns a channel closed when the authorization state arrives.
// watch returns a channel closed when the client reaches state; at once
// if it already did.
func (q *queue) watch(state string) <-chan struct{} {
	ch := make(chan struct{})
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.seen[state] {
		close(ch)
		return ch
	}
	q.watches[state] = append(q.watches[state], ch)
	return ch
}

func (q *queue) close() {
	q.mu.Lock()
	q.done = true
	q.mu.Unlock()
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// pop waits for the next update; false once the queue is closed and empty.
func (q *queue) pop() (Update, bool) {
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			u := q.items[0]
			q.items[0] = Update{}
			q.items = q.items[1:]
			q.mu.Unlock()
			return u, true
		}
		if q.done {
			q.mu.Unlock()
			return Update{}, false
		}
		q.mu.Unlock()
		<-q.ready
	}
}

// Int64 is an int64 field as TDLib's JSON has it: a string (a number is
// read too).
type Int64 int64

// MarshalJSON writes the value as a string.
func (n Int64) MarshalJSON() ([]byte, error) {
	return []byte(`"` + strconv.FormatInt(int64(n), 10) + `"`), nil
}

// UnmarshalJSON reads a string or a number.
func (n *Int64) UnmarshalJSON(b []byte) error {
	s := string(bytes.Trim(b, `"`))
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("td: int64 %s: %w", b, err)
	}
	*n = Int64(v)
	return nil
}
