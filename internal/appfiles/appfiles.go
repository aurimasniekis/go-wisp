// Package appfiles keeps the files of the iOS app (docs/ios-app.md, "Files"):
// what it uploads and downloads, the limits on what waits to be sent, and the
// deleting of what nothing shows any more. The records are in the app's log
// (internal/applog) and the bytes in the attachment store.
package appfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aurimasniekis/go-x/health"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

// The limits on files (docs/ios-app.md, "Limits").
const (
	MaxBytes     = attachment.MaxSize
	VoiceSeconds = 600
	// UnsentFiles and UnsentBytes are the most an operator has uploaded and
	// not sent; uploads that run count.
	UnsentFiles = 100
	UnsentBytes = int64(1) << 30
	// UnsentFor is how long an unsent file is kept.
	UnsentFor = 7 * 24 * time.Hour
)

const (
	// An unsent file younger than this makes no room for another.
	roomAfter = time.Hour
	// A file made further ahead of the clock than this counts as old: the
	// clock was wrong then.
	aheadBy = time.Minute
	// Uploads stop when the disk has less free than this.
	diskReserve = uint64(1) << 30
	// What a crash leaves is swept once it is this old.
	sweepAfter = time.Hour
	// rowWait is how long a voice note kept for a row waits for it, and keptWait
	// the longest it waits when the items of its time are never read. keptWait
	// counts only once this process has read the operator's items through.
	rowWait  = 24 * time.Hour
	keptWait = 30 * 24 * time.Hour
	// marker tells the store from an empty folder where it should be.
	marker = ".app"
)

// The sources the app's files come from.
const (
	Source      = "ios_client"
	VoiceSource = "ios_client_voice"
	// TelegramVoice is of the voice notes kept for a row of the log.
	TelegramVoice = "telegram_voice"
)

var (
	// ErrUnknown is a file id the operator never had.
	ErrUnknown = errors.New("appfiles: unknown file")
	// ErrGone is a file that was deleted for good.
	ErrGone = errors.New("appfiles: the file is gone")
	// ErrDamaged is a file whose stored bytes or description are wrong.
	ErrDamaged = errors.New("appfiles: the file is damaged")
	// ErrMissing says that the whole file store is missing.
	ErrMissing = errors.New("appfiles: the file store is missing")
	// errUnmarked says that the store has no marker and can't get one: no file
	// record may be stored, or the store would count as missing from then on.
	errUnmarked = errors.New("appfiles: the file store can't be marked")
	// ErrDiskFull says that the disk is nearly full.
	ErrDiskFull = errors.New("appfiles: the disk is nearly full")
	// ErrTooMany says that too much waits to be sent.
	ErrTooMany = errors.New("appfiles: too many unsent files")
	// ErrBadFile says that the bytes aren't what the kind needs.
	ErrBadFile = errors.New("appfiles: the bytes don't fit the kind")
	// ErrVoiceTooLong is a voice message over VoiceSeconds.
	ErrVoiceTooLong = errors.New("appfiles: the voice message is too long")
	// ErrBroke says that an upload's body stopped before its end.
	ErrBroke = errors.New("appfiles: the upload broke off")
	// ErrTimeout says that an upload stopped or took too long.
	ErrTimeout = errors.New("appfiles: the upload timed out")
)

// Files are the app's files.
type Files struct {
	log   *applog.Log
	store *attachment.Store
	// lookup is store.Lookup, but for a test.
	lookup func(operator, id string) (*os.File, error)
	// followedTo is log.FollowedTo, but for a test.
	followedTo func(ctx context.Context, operator string) (time.Time, error)
	l          *slog.Logger
	now        func() time.Time
	free       func(dir string) (uint64, error)
	known      func(ctx context.Context, operator string) (bool, error)

	mu      sync.Mutex      // admission and the marker
	running map[string]hold // the uploads under way, per operator
	// inspect lets so few uploads be read into memory at once.
	inspect chan struct{}
	// caughtUp are the operators whose items were read through.
	caughtUp sync.Map
}

type hold struct {
	files int
	bytes int64
}

// Options configures New.
type Options struct {
	Log *slog.Logger
	Now func() time.Time // tests
	// Free returns the bytes the disk under dir has free (tests).
	Free func(dir string) (uint64, error)
	// Known says whether the setup has the operator; without it each counts as
	// there.
	Known func(ctx context.Context, operator string) (bool, error)
}

// New returns the files of log, whose bytes are in store.
func New(log *applog.Log, store *attachment.Store, o Options) *Files {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Free == nil {
		o.Free = func(dir string) (uint64, error) {
			u, err := health.StatDisk(dir)
			if errors.Is(err, health.ErrUnsupported) {
				return math.MaxUint64, nil
			}
			return u.Avail, err
		}
	}
	if o.Known == nil {
		o.Known = func(context.Context, string) (bool, error) { return true, nil }
	}
	return &Files{known: o.Known, log: log, store: store, lookup: store.Lookup, followedTo: log.FollowedTo, l: o.Log, now: o.Now, free: o.Free,
		running: map[string]hold{}, inspect: make(chan struct{}, 2)}
}

// SetCaughtUp says that the operator's items were read through since the start:
// every row they make is there.
func (f *Files) SetCaughtUp(operator string) { f.caughtUp.Store(operator, true) }

// CaughtUp says whether SetCaughtUp was called for the operator.
func (f *Files) CaughtUp(operator string) bool {
	_, ok := f.caughtUp.Load(operator)
	return ok
}

// Marker is the file whose presence says that the store is there.
func (f *Files) Marker() string { return filepath.Join(f.store.Dir, marker) }

// Present returns ErrMissing when the file store is missing, as with a volume
// that isn't mounted. The marker is made only while no file should be there.
func (f *Files) Present(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.present(ctx)
}

func (f *Files) present(ctx context.Context) error {
	_, err := os.Stat(f.Marker())
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %w", ErrMissing, err)
	}
	has, err := f.log.HasFiles(ctx)
	if err != nil {
		return err
	}
	if has {
		return ErrMissing
	}
	if err := f.mark(); err != nil {
		return fmt.Errorf("%w: %w", errUnmarked, err)
	}
	return nil
}

func (f *Files) mark() error {
	if err := os.MkdirAll(f.store.Dir, 0o700); err != nil {
		return err
	}
	m, err := os.OpenFile(f.Marker(), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(m.Sync(), m.Close()); err != nil {
		return err
	}
	dir, err := os.Open(f.store.Dir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// Check reports whether an upload of size bytes would be let in now. It
// deletes nothing and reserves nothing.
func (f *Files) Check(ctx context.Context, operator string, size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := f.room(ctx, operator, size)
	return err
}

// Admit reserves room for an upload of size bytes, so that uploads at once
// can't pass a limit together. It deletes the oldest unsent files when that
// makes the room. Call release when the upload has ended, however it ended.
func (f *Files) Admit(ctx context.Context, operator string, size int64) (release func(), err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// A file that is sent meanwhile isn't dropped: then look again.
	for range 3 {
		drop, err := f.room(ctx, operator, size)
		if err != nil {
			return nil, err
		}
		if len(drop) == 0 {
			h := f.running[operator]
			f.running[operator] = hold{h.files + 1, h.bytes + size}
			return sync.OnceFunc(func() { f.release(operator, size) }), nil
		}
		gone, err := f.log.DropUnsent(ctx, operator, drop)
		if err != nil {
			return nil, err
		}
		f.remove(operator, gone)
	}
	return nil, ErrTooMany
}

func (f *Files) release(operator string, size int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.running[operator]
	if h.files <= 1 {
		delete(f.running, operator)
		return
	}
	f.running[operator] = hold{h.files - 1, h.bytes - size}
}

// room returns the unsent files to delete so that an upload of size bytes fits,
// or why it can't.
func (f *Files) room(ctx context.Context, operator string, size int64) ([]string, error) {
	if err := f.present(ctx); err != nil {
		return nil, err
	}
	free, err := f.free(f.store.Dir)
	if err != nil {
		return nil, fmt.Errorf("appfiles: %w", err)
	}
	var reserved uint64
	for _, h := range f.running {
		reserved += uint64(max(0, h.bytes))
	}
	if free < reserved || free-reserved < diskReserve {
		return nil, ErrDiskFull
	}
	unsent, err := f.log.Unsent(ctx, operator)
	if err != nil {
		return nil, err
	}
	files, bytes := len(unsent)+f.running[operator].files+1, f.running[operator].bytes+size
	for _, u := range unsent {
		bytes += u.Size
	}
	var drop []string
	now := f.now()
	old, ahead := now.Add(-roomAfter), now.Add(aheadBy)
	for _, u := range unsent { // oldest first; those ahead of the clock last
		if files <= UnsentFiles && bytes <= UnsentBytes {
			break
		}
		if !outside(u.CreatedAt, old, ahead) {
			continue
		}
		drop = append(drop, u.ID)
		files, bytes = files-1, bytes-u.Size
	}
	if files > UnsentFiles || bytes > UnsentBytes {
		return nil, ErrTooMany
	}
	return drop, nil
}

// outside says whether a file made at t is older than old, or from a clock
// that was ahead.
func outside(t, old, ahead time.Time) bool { return t.Before(old) || t.After(ahead) }

// Upload is a file the app sends.
type Upload struct {
	Meta
	// Declared is the request's Content-Type.
	Declared string
	Body     io.Reader
	// Confirm, when set, is asked once the bytes are in, before anything is
	// kept: its error ends the upload.
	Confirm func(context.Context) error
}

// Save stores an upload that was admitted and returns its record. It is on disk
// by then. An upload that fails leaves nothing behind.
func (f *Files) Save(ctx context.Context, operator string, u Upload) (applog.File, error) {
	mime := declaredType(u.Declared)
	source, kind, name := Source, u.Kind, u.Name
	if u.Kind == KindVoice {
		mime, source, kind = "audio/ogg", VoiceSource, "audio"
		if name == "" {
			name = "voice.ogg"
		}
	}
	body := &tracked{r: u.Body}
	p, err := f.store.Stage(attachment.Attachment{Operator: operator, Kind: kind, Name: name, MIME: mime, Source: source}, body)
	if body.err != nil {
		if p != nil {
			p.Discard()
		}
		if isTimeout(body.err) {
			return applog.File{}, fmt.Errorf("%w: %w", ErrTimeout, body.err)
		}
		return applog.File{}, fmt.Errorf("%w: %w", ErrBroke, body.err)
	}
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return applog.File{}, fmt.Errorf("%w: %w", ErrDiskFull, err)
	}
	if err != nil {
		return applog.File{}, err
	}
	defer p.Discard()
	a := p.Attachment()
	out := applog.File{ID: a.ID, Kind: u.Kind, Name: u.Name, MIME: mime, Size: a.Size,
		Width: u.Width, Height: u.Height, Duration: u.Duration, Waveform: u.Waveform}
	if out.Name == "" {
		out.Name = a.Name
	}
	if err := f.examine(ctx, p.Path(), &out); err != nil {
		return applog.File{}, err
	}
	if u.Confirm != nil {
		if err := u.Confirm(ctx); err != nil {
			return applog.File{}, err
		}
	}
	if err := p.Keep(); err != nil {
		return applog.File{}, err
	}
	if err := f.log.AddFile(ctx, operator, out); err != nil {
		f.remove(operator, []string{out.ID})
		return applog.File{}, err
	}
	return out, nil
}

// tracked keeps the error reading stopped at, so that the client's fault is
// told from the disk's.
type tracked struct {
	r   io.Reader
	err error
}

func (t *tracked) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		t.err = err
	}
	return n, err
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// Open returns a file and its bytes: ErrUnknown, ErrGone, ErrDamaged or
// ErrMissing when it can't, and another error when it can't just now. A file that turns out to be missing is marked gone, and every row that
// shows it is told of.
func (f *Files) Open(ctx context.Context, operator, id string) (applog.File, *os.File, error) {
	if !ValidID(id) {
		return applog.File{}, nil, ErrUnknown
	}
	rec, err := f.log.File(ctx, operator, id)
	switch {
	case errors.Is(err, applog.ErrNoFile):
		return rec, nil, ErrUnknown
	case err != nil:
		return rec, nil, err
	case rec.Gone():
		return rec, nil, ErrGone
	}
	if err := f.Present(ctx); err != nil {
		return rec, nil, err
	}
	file, err := f.lookup(operator, id)
	if errors.Is(err, fs.ErrNotExist) {
		// The store may have gone since it was looked for,
		if err := f.Present(ctx); err != nil {
			return rec, nil, err
		}
		// and may be back since the file was.
		file, err = f.lookup(operator, id)
	}
	if errors.Is(err, fs.ErrNotExist) {
		thumbs, err := f.log.LoseFile(ctx, operator, id)
		if err != nil {
			return rec, nil, err
		}
		f.remove(operator, thumbs)
		return rec, nil, ErrGone
	}
	if errors.Is(err, attachment.ErrDamaged) {
		return rec, nil, fmt.Errorf("%w: %w", ErrDamaged, err)
	}
	if err != nil {
		return rec, nil, fmt.Errorf("appfiles: %w", err)
	}
	st, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return rec, nil, fmt.Errorf("appfiles: %w", err)
	}
	if st.Size() != rec.Size {
		_ = file.Close()
		return rec, nil, fmt.Errorf("%w: %s: %w", ErrDamaged, id, errSize)
	}
	return rec, file, nil
}

var errSize = errors.New("not the size it was stored with")

// ValidID says whether id can be a file's: "f-" and 26 characters of a-z0-9.
func ValidID(id string) bool {
	s, ok := strings.CutPrefix(id, "f-")
	if !ok || len(s) != 26 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}

// remove deletes bytes of files that are marked gone. What stays is swept.
func (f *Files) remove(operator string, ids []string) {
	for _, id := range ids {
		if err := f.store.Remove(operator, id); err != nil {
			f.l.Warn("app: deleting a file failed", "operator", operator, "file", id, "err", err)
		}
	}
}

// Remove deletes the log's rows stored before cutoff, with the files that no
// row names any more, and returns how many rows went.
func (f *Files) Remove(ctx context.Context, cutoff time.Time) (int, error) {
	removed, err := f.log.RemoveBefore(ctx, cutoff)
	n := 0
	for _, r := range removed {
		n += r.Rows
		f.remove(r.Operator, r.Files)
	}
	return n, err
}

// Purge removes the rows of deleted topics that are still there, with the files
// that no row names any more, and returns how many rows went.
func (f *Files) Purge(ctx context.Context) (int, error) {
	removed, err := f.log.Purge(ctx)
	n := 0
	for _, r := range removed {
		n += r.Rows
		f.remove(r.Operator, r.Files)
	}
	return n, err
}

// PurgeOf is Purge for one operator.
func (f *Files) PurgeOf(ctx context.Context, operator string) error {
	r, err := f.log.PurgeOf(ctx, operator)
	f.remove(operator, r.Files)
	return err
}

// Keeps says whether the app's log has a record of the file: then the pruning
// of attachments by age leaves it alone. When it can't tell, it says yes.
func (f *Files) Keeps(ctx context.Context, operator, id string) bool {
	_, err := f.log.File(ctx, operator, id)
	return !errors.Is(err, applog.ErrNoFile)
}

// Tidy deletes the files that waited too long to be sent, and sweeps what a
// crash left behind. It does nothing while the store is missing.
func (f *Files) Tidy(ctx context.Context) error {
	if err := f.Present(ctx); errors.Is(err, ErrMissing) {
		return nil
	} else if err != nil {
		return err
	}
	now := f.now()
	cutoff, ahead := now.Add(-UnsentFor), now.Add(aheadBy)
	operators, err := f.log.UnsentOperators(ctx, cutoff, ahead)
	if err != nil {
		return err
	}
	for _, operator := range operators {
		unsent, err := f.log.Unsent(ctx, operator)
		if err != nil {
			return err
		}
		var old []string
		for _, u := range unsent {
			if outside(u.CreatedAt, cutoff, ahead) {
				old = append(old, u.ID)
			}
		}
		gone, err := f.log.DropUnsent(ctx, operator, old)
		if err != nil {
			return err
		}
		f.remove(operator, gone)
	}
	return f.sweep(ctx)
}

// sweep deletes what is at least an hour old of: half-written uploads, the
// bytes of files marked gone, and files of an app source without a record. A
// voice note of Telegram waits a day for its row, and for the items to be read:
// at most 30 days, counted once the items were read through after a start, and
// no longer once its operator has left the setup.
func (f *Files) sweep(ctx context.Context) error {
	operators, err := os.ReadDir(f.store.Dir)
	if err != nil {
		return fmt.Errorf("appfiles: sweep: %w", err)
	}
	old := f.now().Add(-sweepAfter)
	var errs []error
	for _, op := range operators {
		if !op.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(f.store.Dir, op.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range entries {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := f.sweepOne(ctx, op.Name(), e, old); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (f *Files) sweepOne(ctx context.Context, operator string, e os.DirEntry, old time.Time) error {
	if strings.HasPrefix(e.Name(), attachment.StagePrefix) {
		if info, err := e.Info(); err == nil && info.ModTime().Before(old) {
			return os.RemoveAll(filepath.Join(f.store.Dir, operator, e.Name()))
		}
		return nil
	}
	// Asked before the record: what read the items through made their rows
	// before it said so.
	caughtUp := f.CaughtUp(operator)
	var to time.Time
	if a, err := f.store.Get(operator, e.Name()); err == nil && a.Source == TelegramVoice && a.At.Before(f.now().Add(-rowWait)) {
		if to, err = f.followedTo(ctx, operator); err != nil {
			return err
		}
	}
	rec, err := f.log.File(ctx, operator, e.Name())
	switch {
	case err == nil:
		if rec.Gone() && rec.GoneAt.Before(old) {
			f.remove(operator, []string{rec.ID})
		}
	case errors.Is(err, applog.ErrNoFile):
		a, err := f.store.Get(operator, e.Name())
		if err != nil {
			return nil //nolint:nilerr // not a file of ours
		}
		swept := (a.Source == Source || a.Source == VoiceSource) && a.At.Before(old)
		if a.Source == TelegramVoice && a.At.Before(f.now().Add(-rowWait)) {
			// Its row can still come while the items are behind.
			swept = to.After(a.At) || caughtUp && a.At.Before(f.now().Add(-keptWait))
			if !swept {
				known, err := f.known(ctx, operator)
				if err != nil {
					return err
				}
				swept = !known
			}
		}
		if swept {
			f.remove(operator, []string{a.ID})
		}
	default:
		return err
	}
	return nil
}
