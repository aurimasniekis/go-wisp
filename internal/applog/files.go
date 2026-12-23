package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// The files the app shows (docs/ios-app.md, "Files"). Here are their records;
// their bytes are in the attachment store, and which rows show a file is said
// by the rows.

// ErrNoFile says that the operator never had such a file.
var ErrNoFile = errors.New("applog: no such file")

// File is a file's record. Its zero fields are absent.
type File struct {
	ID           string
	Kind         string // photo, document, audio, animation, voice, video, thumbnail
	Name         string
	MIME         string
	DetectedMIME string
	Size         int64
	Width        int
	Height       int
	Duration     sql.NullInt64 // whole seconds; 0 is valid
	Waveform     string        // base64
	Picture      string        // a thumbnail: the file it shows
	CreatedAt    time.Time     // set by the log
	GoneAt       time.Time     // when its bytes were deleted
	Thumbnail    *Thumbnail    // a picture's, when there is one
}

// Gone says that the file's bytes were deleted.
func (f File) Gone() bool { return !f.GoneAt.IsZero() }

// Thumbnail is a small picture of a file, a file of its own.
type Thumbnail struct {
	ID            string
	Width, Height int
	Size          int64
}

// Unsent is an uploaded file that no row has named.
type Unsent struct {
	ID        string
	Size      int64
	CreatedAt time.Time
}

// unsentWhere repeats the condition of app_files_unsent.
const unsentWhere = `sent_at IS NULL AND gone_at IS NULL AND picture = ''`

const (
	unsentQuery = `SELECT file, size, created_at FROM app_files INDEXED BY app_files_unsent
		WHERE operator = ? AND ` + unsentWhere + ` ORDER BY created_at, file`
	unsentOperatorsQuery = `SELECT DISTINCT operator FROM app_files INDEXED BY app_files_unsent
		WHERE ` + unsentWhere + ` AND (created_at < ? OR created_at > ?)`
	// The two conditions on file and picture let SQLite use the partial indexes;
	// it would still take the whole table's for a file's rows without INDEXED BY.
	fileRowsQuery   = `SELECT id FROM app_messages INDEXED BY app_messages_file WHERE operator = ? AND file = ? AND file <> '' ORDER BY id`
	thumbnailsQuery = `SELECT file, COALESCE(width, 0), COALESCE(height, 0), size FROM app_files
		WHERE operator = ? AND picture = ? AND picture <> ''`
)

// AddFile stores the record of an uploaded file that nothing has sent yet. It
// is on disk when it returns, so the app may forget its copy; the file's bytes
// must be on disk before.
func (l *Log) AddFile(ctx context.Context, operator string, f File) error {
	err := l.accept.Tx(ctx, "applog.file", func(tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO app_files (operator, file, kind, name, mime, detected_mime, size,
			width, height, duration, waveform, picture, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			operator, f.ID, f.Kind, f.Name, f.MIME, f.DetectedMIME, f.Size, orNull(int64(f.Width)), orNull(int64(f.Height)),
			f.Duration, f.Waveform, f.Picture, l.now().UnixMilli())
		return err
	})
	if err != nil {
		return fmt.Errorf("applog: %w", err)
	}
	return nil
}

// File returns a file's record, or ErrNoFile.
func (l *Log) File(ctx context.Context, operator, id string) (f File, err error) {
	err = l.db.ReadTx(ctx, "applog.file", func(tx *store.Tx) error {
		f, err = loadFile(ctx, tx, operator, id)
		return err
	})
	if err != nil {
		return File{}, fmt.Errorf("applog: %w", err)
	}
	return f, nil
}

func loadFile(ctx context.Context, tx *store.Tx, operator, id string) (File, error) {
	f := File{ID: id}
	var width, height, gone sql.NullInt64
	var created int64
	err := tx.QueryRowContext(ctx, `SELECT kind, name, mime, detected_mime, size, width, height, duration, waveform,
		picture, created_at, gone_at FROM app_files WHERE operator = ? AND file = ?`, operator, id).
		Scan(&f.Kind, &f.Name, &f.MIME, &f.DetectedMIME, &f.Size, &width, &height, &f.Duration, &f.Waveform,
			&f.Picture, &created, &gone)
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, ErrNoFile
	}
	if err != nil {
		return File{}, err
	}
	f.Width, f.Height, f.CreatedAt = int(width.Int64), int(height.Int64), fromMillis(created)
	if gone.Valid {
		f.GoneAt = fromMillis(gone.Int64)
	}
	return f, nil
}

// withFiles gives rows the records of the files they name.
func withFiles(ctx context.Context, tx *store.Tx, operator string, rows ...*Row) error {
	for _, r := range rows {
		if r.File == "" {
			continue
		}
		f, err := loadFile(ctx, tx, operator, r.File)
		if errors.Is(err, ErrNoFile) {
			continue
		}
		if err != nil {
			return err
		}
		thumbs, err := thumbnails(ctx, tx, operator, r.File)
		if err != nil {
			return err
		}
		if len(thumbs) > 0 {
			f.Thumbnail = &thumbs[0]
		}
		r.Attachment = &f
	}
	return nil
}

func thumbnails(ctx context.Context, tx *store.Tx, operator, picture string) ([]Thumbnail, error) {
	rows, err := tx.QueryContext(ctx, thumbnailsQuery, operator, picture)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Thumbnail
	for rows.Next() {
		var t Thumbnail
		if err := rows.Scan(&t.ID, &t.Width, &t.Height, &t.Size); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// HasFiles says whether any operator has a file whose bytes should be there.
func (l *Log) HasFiles(ctx context.Context) (bool, error) {
	var has bool
	err := l.db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_files WHERE gone_at IS NULL)`).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("applog: %w", err)
	}
	return has, nil
}

// Unsent returns the operator's uploaded files that nothing has sent, the
// oldest first.
func (l *Log) Unsent(ctx context.Context, operator string) ([]Unsent, error) {
	rows, err := l.db.Read().QueryContext(ctx, unsentQuery, operator)
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	defer rows.Close()
	var out []Unsent
	for rows.Next() {
		var u Unsent
		var at int64
		if err := rows.Scan(&u.ID, &u.Size, &at); err != nil {
			return nil, fmt.Errorf("applog: %w", err)
		}
		u.CreatedAt = fromMillis(at)
		out = append(out, u)
	}
	return out, rows.Err()
}

// UnsentOperators returns the operators with a file uploaded before cutoff, or
// after ahead, that nothing has sent.
func (l *Log) UnsentOperators(ctx context.Context, cutoff, ahead time.Time) ([]string, error) {
	rows, err := l.db.Read().QueryContext(ctx, unsentOperatorsQuery, cutoff.UnixMilli(), ahead.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var operator string
		if err := rows.Scan(&operator); err != nil {
			return nil, fmt.Errorf("applog: %w", err)
		}
		out = append(out, operator)
	}
	return out, rows.Err()
}

// DropUnsent marks those of the files gone that are still unsent, and returns
// the ids whose bytes are to be deleted now.
func (l *Log) DropUnsent(ctx context.Context, operator string, ids []string) (gone []string, err error) {
	err = l.db.Tx(ctx, "applog.unsent", func(tx *store.Tx) error {
		gone = nil
		now := l.now().UnixMilli()
		for _, id := range ids {
			res, err := tx.ExecContext(ctx, `UPDATE app_files SET gone_at = ?, name = '', waveform = ''
				WHERE operator = ? AND file = ? AND `+unsentWhere, now, operator, id)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				if err != nil {
					return err
				}
				continue
			}
			thumbs, err := dropThumbnails(ctx, tx, operator, id, now)
			if err != nil {
				return err
			}
			gone = append(append(gone, id), thumbs...)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	return gone, nil
}

// dropThumbnails marks a picture's thumbnails gone and returns their ids.
func dropThumbnails(ctx context.Context, tx *store.Tx, operator, picture string, now int64) ([]string, error) {
	thumbs, err := thumbnails(ctx, tx, operator, picture)
	if err != nil || len(thumbs) == 0 {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE app_files SET gone_at = COALESCE(gone_at, ?)
		WHERE operator = ? AND picture = ? AND picture <> ''`, now, operator, picture); err != nil {
		return nil, err
	}
	var ids []string
	for _, t := range thumbs {
		ids = append(ids, t.ID)
	}
	return ids, nil
}

// LoseFile marks a file gone whose bytes are missing, and tells of every row
// that shows it: each gets a higher rev, which Change can't give, as nothing of
// the row itself changes. It returns the ids of thumbnails to delete. A file
// that is gone already changes nothing.
func (l *Log) LoseFile(ctx context.Context, operator, id string) (thumbs []string, err error) {
	err = l.write(ctx, l.db, "applog.lose", operator, func(t *Tx) error {
		thumbs = nil
		now := t.now.UnixMilli()
		res, err := t.tx.ExecContext(t.ctx, `UPDATE app_files SET gone_at = ? WHERE operator = ? AND file = ? AND gone_at IS NULL`,
			now, operator, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		if thumbs, err = dropThumbnails(t.ctx, t.tx, operator, id, now); err != nil {
			return err
		}
		rows, err := queryIDs(t.ctx, t.tx, fileRowsQuery, operator, id)
		if err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE app_messages INDEXED BY app_messages_file SET rev = rev + 1
			WHERE operator = ? AND file = ? AND file <> ''`,
			operator, id); err != nil {
			return err
		}
		for _, row := range rows {
			if err := t.event(eventMessage, row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return thumbs, nil
}

func queryIDs(ctx context.Context, tx *store.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// sendable checks the file of a send in the transaction that stores it, so
// that neither another send, a clean-up nor an expiry comes in between, and
// returns what the answer keeps of it and whether it is a voice message.
func (t *Tx) sendable(s Send) (answer string, voice bool, err error) {
	f, err := loadFile(t.ctx, t.tx, t.operator, s.File)
	if err != nil {
		return "", false, err
	}
	if f.Gone() {
		return "", false, ErrFileGone
	}
	var sent bool
	if err := t.tx.QueryRowContext(t.ctx, `SELECT sent_at IS NOT NULL FROM app_files WHERE operator = ? AND file = ?`,
		t.operator, s.File).Scan(&sent); err != nil {
		return "", false, err
	}
	voice = f.Kind == "voice"
	switch {
	case sent || f.Picture != "":
		return "", false, ErrFileTaken
	case voice && (s.Text != "" || s.Group.Key != ""):
		return "", false, ErrFileVoice
	}
	if s.Intact != nil {
		if err := s.Intact(f); err != nil {
			return "", false, err
		}
	}
	if s.Answer != nil {
		answer, err = s.Answer(f)
	}
	return answer, voice, err
}

// ShowFile stores the record of a file the assistant sends, in the
// transaction that stores its row, unless it has one. A GoneAt says that its
// bytes were deleted before.
func (t *Tx) ShowFile(f File) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO app_files (operator, file, kind, name, mime, detected_mime, size,
		width, height, duration, waveform, picture, created_at, gone_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (operator, file) DO NOTHING`,
		t.operator, f.ID, f.Kind, f.Name, f.MIME, f.DetectedMIME, f.Size, orNull(int64(f.Width)), orNull(int64(f.Height)),
		f.Duration, f.Waveform, f.Picture, t.now.UnixMilli(), millis(f.GoneAt))
	return err
}

// markSent notes that a row names a file, the first time.
func (t *Tx) markSent(file string) error {
	if file == "" {
		return nil
	}
	_, err := t.tx.ExecContext(t.ctx, `UPDATE app_files SET sent_at = ? WHERE operator = ? AND file = ? AND sent_at IS NULL`,
		t.now.UnixMilli(), t.operator, file)
	return err
}
