package api

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sse"
	"github.com/aurimasniekis/go-x/term/recording"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/worker"
)

var errNoWorkers = apperr.New(apperr.CodeUnavailable, "workers are not running on this server")

// TailBytes is how much output a stream starts with.
const TailBytes = 256 << 10

// Worker is a brain worker: interactive Claude Code in a recorded terminal.
type Worker worker.Info

// RecordingPage is a page of a worker's recording.
type RecordingPage struct {
	Records   []recording.Record `json:"records" doc:"Records in sequence order: open, o (output, base64), size, gap, trunc and close"`
	Truncated bool               `json:"truncated" doc:"A segment ended in an incomplete frame (the writer was interrupted or is writing)"`
	Gaps      int                `json:"gaps" doc:"Sequence jumps and gap records in the whole recording"`
	NextAfter uint64             `json:"next_after" doc:"Pass as after to continue"`
	More      bool               `json:"more"`
}

// RecordingTail is how a stream starts: the end of the recording, and what
// a fresh terminal needs to draw it.
type RecordingTail struct {
	Records []recording.Record `json:"records"`
	// Prelude restores the terminal modes the skipped output set; write it
	// after sizing the terminal to Cols by Rows, before the records.
	Prelude []byte `json:"prelude,omitempty"`
	Cols    int    `json:"cols,omitempty"`
	Rows    int    `json:"rows,omitempty"`
	// Skipped is how many bytes of output come before the tail.
	Skipped int64  `json:"skipped"`
	LastSeq uint64 `json:"last_seq"`
	// Live says whether the worker still runs: records follow.
	Live bool `json:"live"`
}

func registerWorkers(a huma.API, d *Deps) {
	tag := "Workers"
	mgr := func() (*worker.Manager, error) {
		if d.Workers == nil {
			return nil, fail(errNoWorkers)
		}
		return d.Workers, nil
	}
	type listIn struct {
		Operator string `query:"operator" doc:"Only this operator's workers"`
	}
	huma.Register(a, op("list-workers", http.MethodGet, "/workers", "The brain's workers, newest first", tag),
		func(ctx context.Context, in *listIn) (*body[list[Worker]], error) {
			m, err := mgr()
			if err != nil {
				return nil, err
			}
			acc, err := d.access(ctx)
			if err != nil {
				return nil, err
			}
			out := list[Worker]{Items: []Worker{}}
			for _, w := range m.List(in.Operator) {
				if acc.Sees(w.Operator) {
					out.Items = append(out.Items, Worker(w))
				}
			}
			return &body[list[Worker]]{out}, nil
		})
	type idIn struct {
		ID string `path:"id" doc:"The worker id, w-…"`
	}
	huma.Register(a, op("get-worker", http.MethodGet, "/workers/{id}", "A worker", tag),
		func(_ context.Context, in *idIn) (*body[Worker], error) {
			m, err := mgr()
			if err != nil {
				return nil, err
			}
			w, err := m.Get(in.ID)
			if err != nil {
				return nil, fail(workerErr(err))
			}
			return &body[Worker]{Worker(w)}, nil
		})
	huma.Register(a, op("take-over-worker", http.MethodPost, "/workers/{id}/takeover",
		"Take a live worker's terminal over: your input is typed into it, and the brain does not type until you hand it back (or after 10 minutes without input)", tag),
		func(ctx context.Context, in *idIn) (*body[Worker], error) {
			m, err := mgr()
			if err != nil {
				return nil, err
			}
			w, err := m.TakeOver(ctx, in.ID, Actor(ctx))
			if err != nil {
				return nil, fail(workerErr(err))
			}
			return &body[Worker]{Worker(w)}, nil
		})
	type inputIn struct {
		ID   string `path:"id" doc:"The worker id"`
		Body struct {
			Data string `json:"data" minLength:"1" maxLength:"65536" doc:"What to type, as a terminal sends it (escape sequences for keys)"`
		}
	}
	huma.Register(a, op("worker-input", http.MethodPost, "/workers/{id}/input", "Type into a worker's terminal you have taken over", tag),
		func(ctx context.Context, in *inputIn) (*struct{}, error) {
			m, err := mgr()
			if err != nil {
				return nil, err
			}
			return nil, fail(workerErr(m.Input(in.ID, Actor(ctx), in.Body.Data)))
		})
	huma.Register(a, op("hand-back-worker", http.MethodPost, "/workers/{id}/handback", "Hand a worker's terminal back to the brain", tag),
		func(ctx context.Context, in *idIn) (*body[Worker], error) {
			m, err := mgr()
			if err != nil {
				return nil, err
			}
			w, err := m.HandBack(in.ID, Actor(ctx))
			if err != nil {
				return nil, fail(workerErr(err))
			}
			return &body[Worker]{Worker(w)}, nil
		})
	type recIn struct {
		ID    string `path:"id" doc:"The worker id"`
		After uint64 `query:"after" doc:"Only records with a sequence number above this"`
		Limit int    `query:"limit" minimum:"1" maximum:"20000" default:"5000"`
	}
	huma.Register(a, op("get-worker-recording", http.MethodGet, "/workers/{id}/recording",
		"A worker's terminal recording, in pages of records", tag),
		func(_ context.Context, in *recIn) (*body[RecordingPage], error) {
			m, err := mgr()
			if err != nil {
				return nil, err
			}
			if _, err := m.Get(in.ID); err != nil {
				return nil, fail(workerErr(err))
			}
			if in.Limit == 0 {
				in.Limit = 5000
			}
			m.Flush(in.ID)
			res, err := recording.Read(os.DirFS(m.RecordingDir(in.ID)), in.After)
			if err != nil {
				return nil, fail(recordingErr(err))
			}
			out := RecordingPage{Records: []recording.Record{}, Truncated: res.Truncated, Gaps: res.Gaps, NextAfter: in.After}
			for i, r := range res.Records {
				if i == in.Limit {
					out.More = true
					break
				}
				out.Records = append(out.Records, r)
				out.NextAfter = r.Seq
			}
			return &body[RecordingPage]{out}, nil
		})
}

func workerErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, worker.ErrNotFound):
		return apperr.New(apperr.CodeNotFound, "no such worker")
	case errors.Is(err, worker.ErrFinished):
		return apperr.New(apperr.CodeConflict, "the worker has finished")
	case errors.Is(err, worker.ErrTakenOver):
		return apperr.New(apperr.CodeConflict, "someone has taken the terminal over")
	case errors.Is(err, worker.ErrNotTaken):
		return apperr.New(apperr.CodePrecondition, "you have not taken the terminal over")
	}
	return err
}

func recordingErr(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return apperr.New(apperr.CodeNotFound, "the worker has no recording")
	}
	return err
}

// workerStream serves a worker's terminal as server-sent events: "tail"
// (a RecordingTail) first, then "record" events (a recording.Record, id
// its sequence number) while the worker runs, and "end" when it has
// ended. A viewer that falls behind gets the records it missed from
// storage; one that cannot keep up at all gets a fresh "tail".
func (d *Deps) workerStream(w http.ResponseWriter, r *http.Request) {
	if d.Workers == nil {
		writeProblem(w, r, errNoWorkers)
		return
	}
	m, id := d.Workers, r.PathValue("id")
	info, err := m.Get(id)
	if err != nil {
		writeProblem(w, r, workerErr(err))
		return
	}
	// Subscribe before reading what is stored, so nothing falls between.
	v := m.Hub().Subscribe(id, 0)
	defer v.Close()
	fsys := os.DirFS(m.RecordingDir(id))
	m.Flush(id)
	tail, err := recording.Tail(fsys, TailBytes)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeProblem(w, r, err)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	sw, err := sse.NewWriter(w)
	if err != nil {
		return
	}
	sendTail := func(t recording.TailResult, live bool) error {
		recs := t.Records
		if recs == nil {
			recs = []recording.Record{}
		}
		return sw.Event("tail", strconv.FormatUint(t.LastSeq, 10), RecordingTail{Records: recs, Prelude: t.Prelude(),
			Cols: t.Cols, Rows: t.Rows, Skipped: t.Skipped, LastSeq: t.LastSeq, Live: live})
	}
	if err := sendTail(tail, info.Live()); err != nil {
		return
	}
	after := tail.LastSeq
	if !info.Live() || ended(tail.Records) {
		_ = sw.Event(sse.EndEvent, "", map[string]string{"reason": "ended"})
		return
	}
	// catchUp sends the stored records above after; with too many it starts
	// the viewer afresh from the tail.
	catchUp := func() error {
		m.Flush(id)
		res, err := recording.Read(fsys, after)
		if err != nil {
			return err
		}
		if len(res.Records) > 2000 {
			t, err := recording.Tail(fsys, TailBytes)
			if err != nil {
				return err
			}
			after = t.LastSeq
			return sendTail(t, true)
		}
		for _, rec := range res.Records {
			if err := sw.Event("record", strconv.FormatUint(rec.Seq, 10), rec); err != nil {
				return err
			}
			after = rec.Seq
		}
		return nil
	}
	hb := time.NewTicker(20 * time.Second)
	defer hb.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case rec, ok := <-v.C:
			if !ok { // the recording ended
				if catchUp() == nil {
					_ = sw.Event(sse.EndEvent, "", map[string]string{"reason": "ended"})
				}
				return
			}
			if rec.Seq <= after {
				continue
			}
			if v.TakeLagged() || rec.Seq != after+1 {
				if err := catchUp(); err != nil {
					return
				}
				if rec.Seq <= after {
					continue
				}
			}
			if err := sw.Event("record", strconv.FormatUint(rec.Seq, 10), rec); err != nil {
				return
			}
			after = rec.Seq
			if rec.Kind == recording.KindClose {
				_ = sw.Event(sse.EndEvent, "", map[string]string{"reason": "ended"})
				return
			}
		case <-hb.C:
			if err := sw.Comment("heartbeat"); err != nil {
				return
			}
		}
	}
}

func ended(recs []recording.Record) bool {
	return len(recs) > 0 && recs[len(recs)-1].Kind == recording.KindClose
}

// workerAsciicast downloads a worker's recording as an asciicast v3 file.
func (d *Deps) workerAsciicast(w http.ResponseWriter, r *http.Request) {
	if d.Workers == nil {
		writeProblem(w, r, errNoWorkers)
		return
	}
	m, id := d.Workers, r.PathValue("id")
	info, err := m.Get(id)
	if err != nil {
		writeProblem(w, r, workerErr(err))
		return
	}
	m.Flush(id)
	fsys := os.DirFS(m.RecordingDir(id))
	if _, err := recording.Segments(fsys); err != nil {
		writeProblem(w, r, recordingErr(err))
		return
	}
	w.Header().Set("Content-Type", "application/x-asciicast")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", id+".cast"))
	var scanErr error
	recs := iter.Seq[recording.Record](func(yield func(recording.Record) bool) {
		stop := errors.New("stop")
		_, scanErr = recording.Scan(fsys, 0, func(rec recording.Record) error {
			if !yield(rec) {
				return stop
			}
			return nil
		})
		if errors.Is(scanErr, stop) {
			scanErr = nil
		}
	})
	title := info.Goal
	if len([]rune(title)) > 80 {
		title = string([]rune(title)[:80]) + "…"
	}
	if err := recording.ExportAsciicast(w, recs, recording.AsciicastOptions{Title: title, TermType: "xterm-256color",
		Cols: worker.DefaultCols, Rows: worker.DefaultRows}); err != nil || scanErr != nil {
		d.Log.Warn("api: asciicast", "worker", id, "err", errors.Join(err, scanErr))
	}
}
