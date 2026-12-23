package appfiles

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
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
	return f.saveVoice(ctx, attachment.Attachment{Operator: operator, Source: VoiceSource}, ogg, seconds, waveform)
}

// KeepVoice stores a voice note of Telegram, Ogg Opus, for the row that will be
// made from its item; message is the id of the one the operator sent it in. It
// does so only while the disk has room. One whose row never comes is swept.
func (f *Files) KeepVoice(ctx context.Context, operator, message string, ogg []byte, seconds int, waveform string) (applog.File, error) {
	if err := f.Present(ctx); err != nil { // makes the folder
		return applog.File{}, err
	}
	free, err := f.free(f.store.Dir)
	if err != nil {
		return applog.File{}, fmt.Errorf("appfiles: %w", err)
	}
	if free < diskReserve {
		return applog.File{}, ErrDiskFull
	}
	if b, err := base64.StdEncoding.DecodeString(waveform); err != nil || len(b) != waveBytes {
		waveform = ""
	}
	rec, _, err := f.saveVoice(ctx, attachment.Attachment{Operator: operator, Source: TelegramVoice, Message: message}, ogg, seconds, waveform)
	return rec, err
}

func (f *Files) saveVoice(ctx context.Context, a attachment.Attachment, ogg []byte, seconds int, waveform string) (rec applog.File, drop func(), err error) {
	operator := a.Operator
	a.Kind, a.Name, a.MIME = "audio", "voice.ogg", "audio/ogg"
	// The marker is made before the first record, or the store would be taken
	// for missing from then on.
	if err := f.Present(ctx); err != nil {
		return rec, nil, err
	}
	p, err := f.store.Stage(a, bytes.NewReader(ogg))
	if err != nil {
		return rec, nil, err
	}
	defer p.Discard()
	a = p.Attachment()
	if err := p.Keep(); err != nil {
		return rec, nil, err
	}
	rec = applog.File{ID: a.ID, Kind: KindVoice, Name: a.Name, MIME: "audio/ogg", Size: a.Size,
		Duration: sql.NullInt64{Int64: int64(seconds), Valid: true}, Waveform: waveform}
	return rec, func() { f.remove(operator, []string{rec.ID}) }, nil
}
