package api

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"reflect"
	"strconv"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sse"
	"github.com/aurimasniekis/go-x/term/recording"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// The iOS app's terminal stream (docs/ios-app.md, "A worker's terminal"): a
// worker's recording as bytes, from where the app is. It counts in positions,
// the bytes of output from the start of the recording.

const (
	// appTerminalChunk is the most output one event has.
	appTerminalChunk = 64 << 10
	// appTerminalMissed is the most output that is sent to catch up: with more
	// the app starts anew.
	appTerminalMissed = 1 << 20
	// appTerminalRecords bounds the records held to catch up, whatever their
	// size.
	appTerminalRecords = 1 << 16
	// appRecordingReads is how many streams may read a recording from its
	// start at once, and appRecordingWait how long one waits for its turn
	// before it is answered.
	appRecordingReads = 2
	appRecordingWait  = 10 * time.Second
	// endFull is the reason of an end event when the recording reached its
	// limit.
	endFull = "full"
)

// AppTerminalStart is the first event of a terminal stream, and comes again
// when the app has to start anew.
type AppTerminalStart struct {
	Position int64  `json:"position" doc:"The bytes of output before what follows"`
	Reset    bool   `json:"reset" doc:"Empty the terminal, size it, write prelude and go on from position"`
	Cols     int    `json:"cols"`
	Rows     int    `json:"rows"`
	Prelude  []byte `json:"prelude,omitempty" doc:"Restores modes that output before position had set"`
	Live     bool   `json:"live" doc:"Whether the worker still runs"`
}

// AppTerminalOutput is the next output of a terminal.
type AppTerminalOutput struct {
	Position int64  `json:"position" doc:"The position after data"`
	Data     []byte `json:"data" doc:"At most 64 KiB, as the program wrote them"`
}

// AppTerminalSize is the size a terminal has from here on.
type AppTerminalSize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

type appTerminalIn struct {
	AppOperatorPath
	Worker      string `path:"worker" doc:"The worker id, w-…"`
	From        int64  `query:"from" minimum:"0" doc:"The position the app has; 0 or without it, nothing"`
	Tail        int64  `query:"tail" minimum:"1" maximum:"1048576" default:"262144" doc:"How much of the past a new start brings at most, in bytes"`
	LastEventID string `header:"Last-Event-ID" doc:"Like from, when the query has none"`

	hasFrom, head bool
}

// Resolve notes what Huma doesn't tell the handler.
func (in *appTerminalIn) Resolve(ctx huma.Context) []error {
	in.hasFrom, in.head = ctx.Query("from") != "", ctx.Method() == http.MethodHead
	return nil
}

func registerAppTerminal(a huma.API, d *Deps) {
	for _, t := range []struct {
		name string
		of   reflect.Type
	}{{"AppTerminalOutput", reflect.TypeFor[AppTerminalOutput]()}, {"AppTerminalSize", reflect.TypeFor[AppTerminalSize]()}} {
		a.OpenAPI().Components.Schemas.Schema(t.of, true, t.name)
	}
	o := op("stream-app-worker-terminal", http.MethodGet, "/app/{operator}/workers/{worker}/terminal",
		"A worker's terminal for the iOS app: what it showed from a position on, then what it shows", "App")
	o.Responses = map[string]*huma.Response{"200": {Description: "Server-sent events: start (AppTerminalStart), output, size, gap and end",
		Content: map[string]*huma.MediaType{"text/event-stream": {
			Schema: a.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[AppTerminalStart](), true, "AppTerminalStart")}}}}
	huma.Register(a, o, func(ctx context.Context, in *appTerminalIn) (*huma.StreamResponse, error) {
		from := in.From
		if !in.hasFrom && in.LastEventID != "" {
			n, err := strconv.ParseInt(in.LastEventID, 10, 64)
			if err != nil || n < 0 {
				return nil, fail(&apperr.Error{Code: apperr.CodeInvalid, Message: "validation failed",
					Fields: []apperr.FieldError{{Field: "header.Last-Event-ID", Message: "send a position"}}})
			}
			from = n
		}
		if err := d.appTerminalOf(ctx, in.Operator, in.Worker); err != nil {
			return nil, err
		}
		if in.head {
			return &huma.StreamResponse{Body: func(hctx huma.Context) {
				hctx.SetHeader("Content-Type", "text/event-stream")
			}}, nil
		}
		release, err := d.appRecordingTurn(ctx, or(d.appReads.wait, appRecordingWait))
		if err != nil {
			return nil, err
		}
		operator, id, tail := in.Operator, in.Worker, in.Tail
		p, _ := webapi.PrincipalFrom(ctx)
		by := p.TokenID + p.SessionID
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			// Also when the stream never gets to its first read.
			defer release()
			r, w := humago.Unwrap(hctx)
			replaced, done := d.appTerminals.add(operator, by, appLimits.Terminals)
			defer done()
			d.appTerminal(r, w, operator, id, from, tail, release, replaced)
		}}, nil
	})
}

var errWorkerUnknown = appProblem(http.StatusNotFound, "worker_unknown", "unknown worker")

// appTerminalOf says whether the operator's worker has a terminal to show: nil,
// or the answer that says why not. A live one without a recording yet has.
func (d *Deps) appTerminalOf(ctx context.Context, operator, id string) error {
	if d.AppLog == nil {
		return fail(errNoAppLog)
	}
	// The row tells a worker that isn't known any more from one that never was.
	row, err := d.AppLog.HasInner(ctx, operator, applog.KindWorker, id)
	if err != nil {
		return fail(err)
	}
	gone := appProblem(http.StatusGone, "terminal_gone", "the worker's recording is gone")
	var info worker.Info
	if d.Workers != nil {
		info, err = d.Workers.Get(id)
	}
	if d.Workers == nil || err != nil {
		switch {
		case !row:
			return errWorkerUnknown
		case d.Workers == nil:
			return fail(errNoWorkers)
		}
		return gone
	}
	if info.Operator != operator {
		return errWorkerUnknown
	}
	shown, err := d.AppLog.HasThread(ctx, operator, info.Thread)
	switch {
	case err != nil:
		return fail(err)
	case !shown:
		return errWorkerUnknown
	case info.Live() || d.Workers.Recording(id):
		return nil
	}
	names, err := recording.Segments(recordingOf(d.Workers, id))
	switch {
	case errors.Is(err, fs.ErrNotExist) || err == nil && len(names) == 0:
		return gone
	case err != nil:
		return fail(err)
	}
	return nil
}

// appRecordingTurn waits until the recording may be read from its start, limit
// at most, and without one when limit is 0. release gives the turn back; it can
// be called again.
func (d *Deps) appRecordingTurn(ctx context.Context, limit time.Duration) (release func(), err error) {
	turns := d.appReads.turns()
	var late <-chan time.Time
	if limit > 0 {
		timer := time.NewTimer(limit)
		defer timer.Stop()
		late = timer.C
	}
	select {
	case turns <- struct{}{}:
	case <-late:
		return nil, fail(apperr.New(apperr.CodeUnavailable, "too many terminals are being read: try again"))
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() { once.Do(func() { <-turns }) }, nil
}

// appTerminal is one open terminal stream.
type appTerminal struct {
	d    *Deps
	m    *worker.Manager
	id   string
	tail int64
	c    *appConn
	// reads ends with the stream, also when it is replaced or the server
	// stops.
	reads context.Context //nolint:containedctx // the stream's own
	fsys  fs.FS
	join  *recordingJoin
	// position is the output the app has, and cols and rows its terminal's
	// size.
	position   int64
	cols, rows int
	// full and ended say that the recording has its trunc or close record.
	full, ended bool
}

var errAppTerminalOver = errors.New("the stream is over")

// appTerminal writes the stream until the worker is over and all of it is
// sent, the recording is full, or the stream has to end as an event stream
// does. release gives back the turn to read, which the caller took for the
// first read.
func (d *Deps) appTerminal(r *http.Request, w http.ResponseWriter, operator, id string, from, tail int64, release func(), replaced <-chan struct{}) {
	c, err := d.openAppConn(r, w, operator, replaced)
	if err != nil {
		return
	}
	defer c.close()
	// The comments begin now, and go on while the recording is read.
	if c.sw.Comment("heartbeat") != nil {
		return
	}
	v, fsys := followRecording(d.Workers, id)
	defer v.Close()
	// reads is over when the stream is: a read of the recording, and a wait
	// for a turn to read, end then.
	reads, stop := context.WithCancel(c.ctx)
	var watch sync.WaitGroup
	defer watch.Wait()
	defer stop()
	watch.Go(func() {
		defer stop()
		select {
		case <-reads.Done():
		case <-c.stopping:
		case <-replaced:
		}
	})
	t := &appTerminal{d: d, m: d.Workers, id: id, tail: tail, c: c, reads: reads, fsys: readsUntil{reads, fsys},
		cols: worker.DefaultCols, rows: worker.DefaultRows}
	t.join = &recordingJoin{v: v, send: t.record, catchUp: t.catchUp}
	beat := time.NewTicker(or(d.appStreams.ping, appStreamPing))
	defer beat.Stop()

	// The first read. A live worker may have no recording yet: it is waited
	// for.
	var live, closed bool
	var begin appTerminalRead
	for {
		info, err := t.m.Get(id)
		live = err == nil && info.Live()
		// Asked before the read: what is no longer written is read whole.
		written := !t.m.Recording(id)
		t.m.Flush(id)
		begin, err = t.start(from)
		release()
		if err != nil {
			t.fail(err)
			return
		}
		if begin.any || written && !live {
			break
		}
		// A worker with a session had its recording begun: one that is no
		// longer written although the worker goes on gave up.
		if closed || written && info.Session != "" {
			// The recorder gave up with nothing stored, and the worker goes
			// on: the app asks again.
			c.end(sse.ReasonError)
			return
		}
		select {
		case <-c.ctx.Done():
			return
		case <-c.stopping:
			c.going()
			return
		case <-replaced:
			c.going()
			return
		case _, ok := <-v.C:
			// Read once more: all that was stored is there by now.
			closed = !ok
		case <-beat.C:
		}
		if release, err = d.appRecordingTurn(reads, 0); err != nil {
			c.going()
			return
		}
		defer release()
	}
	if err := t.begin(begin, live); err != nil {
		return
	}
	if d.appTerminals.afterRead != nil {
		d.appTerminals.afterRead()
	}
	// over ends the stream of a recording that has no more to come.
	over := func() bool {
		switch {
		case t.full:
			c.end(endFull)
		case t.ended:
			c.end("ended")
		default:
			info, err := t.m.Get(id)
			if err == nil && info.Live() {
				return false
			}
			if t.m.Recording(id) {
				return false
			}
			c.end("ended")
		}
		return true
	}
	// last sends what is stored and not sent, and ends the stream.
	last := func() {
		if err := t.catchUp(); err != nil {
			t.fail(err)
			return
		}
		if !over() {
			// The recording stopped and the worker goes on: the app asks
			// again.
			c.end(sse.ReasonError)
		}
	}
	if over() {
		return
	}
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.stopping:
			c.going()
			return
		case <-replaced:
			c.going()
			return
		case rec, ok := <-v.C:
			if !ok {
				last()
				return
			}
			if _, err := t.join.take(rec); err != nil {
				t.fail(err)
				return
			}
			if (t.full || t.ended) && over() {
				return
			}
		case <-beat.C:
			info, err := t.m.Get(id)
			if t.m.Full(id) {
				t.full = true
				last()
				return
			}
			// A worker that ended without its recording saying so.
			if (err != nil || !info.Live()) && !t.m.Recording(id) {
				last()
				return
			}
			// A lag that no later record tells of, as when the output
			// stops.
			if len(v.C) == 0 && v.TakeLagged() {
				if err := t.catchUp(); err != nil {
					t.fail(err)
					return
				}
			}
		}
	}
}

// fail ends a stream whose recording can't be read; one that is over already,
// or whose client left, says nothing.
func (t *appTerminal) fail(err error) {
	if errors.Is(err, errAppTerminalOver) || t.c.ctx.Err() != nil || t.c.going() {
		return
	}
	t.d.Log.Warn("app: terminal", "worker", t.id, "err", err)
	t.c.end(sse.ReasonError)
}

// appTerminalRead is what a read of the recording gives to send.
type appTerminalRead struct {
	start   AppTerminalStart
	records []recording.Record
	// after is the sequence number of the record before the first of them, 0
	// when what is missing there needs no gap.
	after uint64
	// any says that the recording has a record.
	any         bool
	full, ended bool
}

var errAppTooFar = errors.New("too much was missed")

// readsUntil is a recording that can be read until ctx is over: a long read
// ends where it is, whatever reads it.
type readsUntil struct {
	ctx  context.Context //nolint:containedctx // the reader's
	fsys fs.FS
}

func (r readsUntil) Open(name string) (fs.File, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	f, err := r.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	return fileUntil{f, r.ctx}, nil
}

// ReadDir lists the recording's segments.
func (r readsUntil) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	return fs.ReadDir(r.fsys, name)
}

type fileUntil struct {
	fs.File
	ctx context.Context //nolint:containedctx // the reader's
}

func (f fileUntil) Read(p []byte) (int, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	return f.File.Read(p)
}

// scan reads the recording's records above after, while the stream is open.
func (t *appTerminal) scan(after uint64, fn func(recording.Record) error) error {
	_, err := recording.Scan(t.fsys, after, func(rec recording.Record) error {
		if err := t.reads.Err(); err != nil {
			return err
		}
		return fn(rec)
	})
	// A read that the stream's end cut short looks like a torn recording.
	if over := t.reads.Err(); over != nil {
		return over
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// start reads what to send a stream that begins: what came after from, or
// without from, or when that can't be matched or is too much, the tail.
func (t *appTerminal) start(from int64) (appTerminalRead, error) {
	if from == 0 {
		return t.fromTail()
	}
	out := appTerminalRead{start: AppTerminalStart{Position: from, Cols: t.cols, Rows: t.rows}}
	var pos, missed int64
	var prev uint64
	err := t.scan(0, func(rec recording.Record) error {
		hole := prev != 0 && rec.Seq != prev+1 && rec.Kind != recording.KindTrunc
		before := prev
		prev, out.any = rec.Seq, true
		// Positions after a hole aren't those the app counted.
		if hole && from > pos {
			return errAppTooFar
		}
		switch rec.Kind {
		case recording.KindTrunc:
			out.full = true
		case recording.KindClose:
			out.ended = true
		}
		end := pos + int64(len(rec.Data))
		if rec.Kind != recording.KindOutput {
			end = pos
		}
		switch {
		case len(out.records) == 0 && end <= from:
			// What the app has. A size tells what its terminal has now. What
			// was lost just before from, or a gap there, it hasn't been told.
			if pos == from && (hole || rec.Kind == recording.KindGap) {
				out.records, out.after = append(out.records, rec), before
			} else if (rec.Kind == recording.KindOpen || rec.Kind == recording.KindSize) && rec.Cols > 0 && rec.Rows > 0 {
				out.start.Cols, out.start.Rows = rec.Cols, rec.Rows
			}
		default:
			if pos < from {
				rec.Data = rec.Data[from-pos:]
			}
			if missed += int64(len(rec.Data)); missed > appTerminalMissed || len(out.records) == appTerminalRecords {
				return errAppTooFar
			}
			if len(out.records) == 0 {
				out.after = before
			}
			out.records = append(out.records, rec)
		}
		pos = end
		return nil
	})
	// A position beyond the end can't be matched either.
	if errors.Is(err, errAppTooFar) || err == nil && from > pos {
		return t.fromTail()
	}
	if len(out.records) == 0 {
		// The app has all of it: what comes next follows the last record,
		// and isn't taken for something missed from the start.
		out.after = prev
	}
	return out, err
}

// fromTail reads the end of the recording, to begin the app's terminal anew.
func (t *appTerminal) fromTail() (appTerminalRead, error) {
	tail, err := recording.Tail(t.fsys, t.tail)
	if over := t.reads.Err(); over != nil {
		err = over // what was read may be cut short
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return appTerminalRead{}, err
	}
	out := appTerminalRead{any: len(tail.Records) > 0, full: tail.SkippedTrunc,
		start: AppTerminalStart{Position: tail.Skipped, Reset: true, Cols: tail.Cols, Rows: tail.Rows, Prelude: tail.Prelude()}}
	out.records = tail.Records
	for _, rec := range tail.Records {
		// The size where the tail begins, when nothing before it had one.
		if (out.start.Cols == 0 || out.start.Rows == 0) && (rec.Kind == recording.KindOpen || rec.Kind == recording.KindSize) {
			out.start.Cols, out.start.Rows = rec.Cols, rec.Rows
		}
		out.full = out.full || rec.Kind == recording.KindTrunc
		out.ended = out.ended || rec.Kind == recording.KindClose
	}
	if out.start.Cols == 0 || out.start.Rows == 0 {
		out.start.Cols, out.start.Rows = worker.DefaultCols, worker.DefaultRows
	}
	return out, nil
}

// begin sends a start and what was read with it.
func (t *appTerminal) begin(read appTerminalRead, live bool) error {
	read.start.Live = live
	t.position, t.cols, t.rows = read.start.Position, read.start.Cols, read.start.Rows
	t.full, t.ended = t.full || read.full, t.ended || read.ended
	t.join.after = read.after
	if err := t.c.sw.Event("start", "", read.start); err != nil {
		return err
	}
	return t.send(read.records)
}

func (t *appTerminal) send(records []recording.Record) error {
	for _, rec := range records {
		if t.c.going() {
			return errAppTerminalOver
		}
		if err := t.record(rec); err != nil {
			return err
		}
		t.join.after = rec.Seq
	}
	return nil
}

func (t *appTerminal) gap() error { return t.c.sw.Event("gap", "", struct{}{}) }

// record sends one record, after a gap when records are missing before it.
func (t *appTerminal) record(rec recording.Record) error {
	if rec.Seq > t.join.after+1 && t.join.after != 0 && rec.Kind != recording.KindTrunc {
		if err := t.gap(); err != nil {
			return err
		}
	}
	switch rec.Kind {
	case recording.KindOutput:
		for data := rec.Data; len(data) > 0; {
			n := min(len(data), appTerminalChunk)
			t.position += int64(n)
			if err := t.c.sw.Event("output", strconv.FormatInt(t.position, 10), AppTerminalOutput{t.position, data[:n]}); err != nil {
				return err
			}
			data = data[n:]
		}
	case recording.KindOpen, recording.KindSize:
		if rec.Cols > 0 && rec.Rows > 0 && (rec.Cols != t.cols || rec.Rows != t.rows) {
			t.cols, t.rows = rec.Cols, rec.Rows
			return t.c.sw.Event("size", "", AppTerminalSize{rec.Cols, rec.Rows})
		}
	case recording.KindGap:
		return t.gap()
	case recording.KindTrunc:
		t.full = true
	case recording.KindClose:
		t.ended = true
	}
	return nil
}

// catchUp sends the stored records above the last one sent. When more output
// was missed than is sent to catch up, the stream starts anew.
func (t *appTerminal) catchUp() error {
	release, err := t.d.appRecordingTurn(t.reads, 0)
	if err != nil {
		return err
	}
	defer release()
	t.m.Flush(t.id)
	var records []recording.Record
	var missed int64
	err = t.scan(t.join.after, func(rec recording.Record) error {
		if missed += int64(len(rec.Data)); missed > appTerminalMissed || len(records) == appTerminalRecords {
			return errAppTooFar
		}
		records = append(records, rec)
		return nil
	})
	if errors.Is(err, errAppTooFar) {
		read, err := t.fromTail()
		if err != nil {
			return err
		}
		release()
		info, ierr := t.m.Get(t.id)
		return t.begin(read, ierr == nil && info.Live())
	}
	if err != nil {
		return err
	}
	release() // a slow reader holds no one up while it is sent to
	return t.send(records)
}
