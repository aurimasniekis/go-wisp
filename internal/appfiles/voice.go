package appfiles

import (
	"bytes"
	"context"
	"database/sql"
	"io"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

// Voice returns the bytes of a voice message the operator has: ErrUnknown,
// ErrGone or ErrMissing when it can't.
func (f *Files) Voice(ctx context.Context, operator, id string) ([]byte, error) {
	_, file, err := f.Open(ctx, operator, id)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, MaxBytes))
}

// SaveVoice stores a voice message the assistant made, Ogg Opus, and returns
// its record, which the log gets with the row (applog.Tx.ShowFile). drop
// deletes the bytes when no row came of it; what a kill leaves is swept.
func (f *Files) SaveVoice(ctx context.Context, operator string, ogg []byte, seconds int, waveform string) (rec applog.File, drop func(), err error) {
	// The marker is made before the first record, or the store would be taken
	// for missing from then on.
	if err := f.Present(ctx); err != nil {
		return rec, nil, err
	}
	p, err := f.store.Stage(attachment.Attachment{Operator: operator, Kind: "audio", Name: "voice.ogg", MIME: "audio/ogg",
		Source: VoiceSource}, bytes.NewReader(ogg))
	if err != nil {
		return rec, nil, err
	}
	defer p.Discard()
	a := p.Attachment()
	if err := p.Keep(); err != nil {
		return rec, nil, err
	}
	rec = applog.File{ID: a.ID, Kind: KindVoice, Name: a.Name, MIME: "audio/ogg", Size: a.Size,
		Duration: sql.NullInt64{Int64: int64(seconds), Valid: true}, Waveform: waveform}
	return rec, func() { f.remove(operator, []string{rec.ID}) }, nil
}
