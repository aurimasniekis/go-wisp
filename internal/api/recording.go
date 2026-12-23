package api

import (
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/term/recording"

	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// recordingReads bounds how many recordings are read from their start at once.
type recordingReads struct {
	once  sync.Once
	slots chan struct{}
	// wait is how long a request waits for its turn; appRecordingWait unless a
	// test sets it.
	wait time.Duration
}

func (r *recordingReads) turns() chan struct{} {
	r.once.Do(func() { r.slots = make(chan struct{}, appRecordingReads) })
	return r.slots
}

// What the console's and the app's terminal streams share: they join what a
// recording has stored with what its hub publishes from now on.

// followRecording subscribes to a worker's records and has what was published
// stored, so that nothing falls between: subscribe, then read.
func followRecording(m *worker.Manager, id string) (*recording.Viewer, fs.FS) {
	v := m.Hub().Subscribe(id, 0)
	m.Flush(id)
	return v, recordingOf(m, id)
}

// recordingOf is what is in a worker's recording.
func recordingOf(m *worker.Manager, id string) fs.FS { return os.DirFS(m.RecordingDir(id)) }

// recordingJoin hands on what the hub publishes after what was sent from
// storage.
type recordingJoin struct {
	v *recording.Viewer
	// after is the sequence number of the last record sent.
	after uint64
	// catchUp sends what is stored above after, and moves it: the viewer
	// missed records.
	catchUp func() error
	send    func(recording.Record) error
}

// take sends a record of the hub, and says whether it closed the recording.
func (j *recordingJoin) take(rec recording.Record) (closed bool, err error) {
	if rec.Seq <= j.after {
		return false, nil
	}
	if j.v.TakeLagged() || rec.Seq != j.after+1 {
		if err := j.catchUp(); err != nil {
			return false, err
		}
		if rec.Seq <= j.after {
			return false, nil
		}
	}
	if err := j.send(rec); err != nil {
		return false, err
	}
	j.after = rec.Seq
	return rec.Kind == recording.KindClose, nil
}
