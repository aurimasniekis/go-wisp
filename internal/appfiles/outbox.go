package appfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

// Files in a send and in an answer (docs/ios-app.md, "Sending" and "Files").

// The bound of an assistant's photo, which the app fetches by itself.
const (
	photoSide  = 4096
	photoBytes = 5 << 20
)

// Unmarked says that Shown gave no record because the store can't be marked:
// the file goes as a line of the text.
func Unmarked(err error) bool { return errors.Is(err, errUnmarked) }

// madeByWorker is the source of the files the assistant made or found; every
// other one is of a file the operator sent.
const madeByWorker = "worker"

// Missing is Present for a transaction: it takes no lock and makes no marker.
func (f *Files) Missing(ctx context.Context) error {
	_, err := os.Stat(f.Marker())
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %w", ErrMissing, err)
	}
	has, err := f.log.HasFiles(ctx)
	if err == nil && has {
		err = ErrMissing
	}
	return err
}

// Intact says whether the bytes of a file that isn't gone are there:
// ErrMissing when the store is, ErrGone when they alone are, ErrDamaged when
// they aren't what was stored. It takes no lock and uses no database, so a
// transaction may ask it.
func (f *Files) Intact(operator string, rec applog.File) error {
	if _, err := os.Stat(f.Marker()); err != nil {
		return fmt.Errorf("%w: %w", ErrMissing, err)
	}
	file, err := f.lookup(operator, rec.ID)
	if errors.Is(err, fs.ErrNotExist) {
		// The store may have gone since it was looked for,
		if _, err := os.Stat(f.Marker()); err != nil {
			return fmt.Errorf("%w: %w", ErrMissing, err)
		}
		// and may be back since the file was.
		file, err = f.lookup(operator, rec.ID)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return ErrGone
	}
	if errors.Is(err, attachment.ErrDamaged) {
		return fmt.Errorf("%w: %w", ErrDamaged, err)
	}
	if err != nil {
		return fmt.Errorf("appfiles: %w", err)
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return fmt.Errorf("appfiles: %w", err)
	}
	if st.Size() != rec.Size {
		return fmt.Errorf("%w: %s: %w", ErrDamaged, rec.ID, errSize)
	}
	return nil
}

// Shown returns the record of a file the assistant sends: the one the log has,
// or one to store with the file's row. A file that was deleted meanwhile gets a
// record that says so. While the whole store is missing nothing is marked: the
// record says what a says of the file. It does the same for a file that is there
// and can't be read: it must not hold up what comes after it. When the store
// can't be marked there is no record, and Unmarked says so.
func (f *Files) Shown(ctx context.Context, operator string, a attachment.Attachment) (applog.File, error) {
	rec, err := f.log.File(ctx, operator, a.ID)
	if !errors.Is(err, applog.ErrNoFile) {
		return rec, err
	}
	// The marker is made before the first record, or the store would be taken
	// for missing from then on.
	missing, err := f.missingForRecord(ctx)
	if err != nil {
		return rec, err
	}
	var stored attachment.Attachment
	var b []byte
	var readErr error
	if !missing {
		stored, b, readErr = f.read(operator, a.ID)
		if errors.Is(readErr, fs.ErrNotExist) {
			// The store may have gone since it was looked for,
			if missing, err = f.missingForRecord(ctx); err != nil {
				return rec, err
			}
			// and may be back since the file was.
			if !missing {
				stored, b, readErr = f.read(operator, a.ID)
			}
		}
	}
	rec = applog.File{ID: a.ID, Kind: a.Kind, MIME: a.MIME, Size: a.Size}
	if !missing {
		switch {
		case errors.Is(readErr, fs.ErrNotExist):
			rec.GoneAt = f.now()
		case readErr != nil:
			f.l.Warn("app: a file that is sent couldn't be read", "operator", operator, "file", a.ID, "err", readErr)
			b = nil
		default:
			a = stored
			rec.Kind, rec.MIME, rec.Size = a.Kind, a.MIME, int64(len(b))
		}
	}
	if rec.Name = cleanName(a.Name); rec.Name == "" {
		rec.Name = "file"
	}
	if b == nil {
		if rec.Kind == KindPhoto {
			rec.Kind = KindDocument // a photo has sizes
		}
		return rec, nil
	}
	sniffed, _, _ := strings.Cut(http.DetectContentType(b), ";")
	if sniffed == "image/jpeg" || sniffed == "image/png" || sniffed == "image/gif" {
		rec.Width, rec.Height = displayed(b)
	}
	// What the operator sent keeps its kind.
	if a.Source == madeByWorker {
		rec.Kind = assistantKind(a.Kind, sniffed, rec.Width, rec.Height, rec.Size)
	}
	return rec, nil
}

// missingForRecord is present before a record is made: whether the store is
// missing, or errUnmarked when no record may be stored then.
func (f *Files) missingForRecord(ctx context.Context) (bool, error) {
	err := f.present(ctx)
	if !errors.Is(err, ErrMissing) {
		return false, err
	}
	// Without a file that should be there, the marker itself can't be looked
	// at, and no record may be stored.
	has, herr := f.log.HasFiles(ctx)
	if herr != nil {
		return true, herr
	}
	if !has {
		return true, fmt.Errorf("%w: %w", errUnmarked, err)
	}
	return true, nil
}

// assistantKind is the kind of a file the assistant made or found.
func assistantKind(kind, sniffed string, width, height int, size int64) string {
	switch {
	case !attachment.Previewed(sniffed):
		return kind
	case sniffed != "image/webp" && width > 0 && max(width, height) <= photoSide && size <= photoBytes:
		return KindPhoto
	}
	return KindDocument
}

// read returns an attachment and its bytes; fs.ErrNotExist only when the file
// is really not there.
func (f *Files) read(operator, id string) (attachment.Attachment, []byte, error) {
	// Lookup first: Get calls every error "not found".
	file, err := f.lookup(operator, id)
	if err != nil {
		return attachment.Attachment{}, nil, err
	}
	defer file.Close()
	a, err := f.store.Get(operator, id)
	if err != nil {
		return a, nil, err
	}
	b, err := io.ReadAll(io.LimitReader(file, MaxBytes))
	return a, b, err
}
