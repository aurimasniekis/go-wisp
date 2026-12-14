// Package audiostore keeps audio (docs/voice.md, "Audio"): the bytes as
// content-addressed files (go-x objstore CAS, so the same audio is stored
// once), and an audio row that items and voice lines point at by id.
package audiostore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Formats.
const (
	FormatWAV = "wav"
	FormatOgg = "ogg"
)

// MaxBytes caps one stored recording (about 10 minutes of 48 kHz PCM).
const MaxBytes = 64 << 20

// ErrNotFound means no audio has the id.
var ErrNotFound = errors.New("audiostore: not found")

// Audio describes stored audio.
type Audio struct {
	ID         string    `json:"id"`
	SHA256     string    `json:"sha256"`
	Format     string    `json:"format"`
	Rate       int       `json:"rate"`
	DurationMS int64     `json:"duration_ms"`
	Size       int64     `json:"size"`
	CreatedAt  time.Time `json:"created_at"`
}

// ContentType is the audio's media type.
func (a Audio) ContentType() string {
	if a.Format == FormatOgg {
		return "audio/ogg"
	}
	return "audio/wav"
}

// Store keeps audio.
type Store struct {
	db  *store.DB
	cas *objstore.CAS
	now func() time.Time
}

var ids ulid.Generator

// New returns a Store keeping the bytes under dir.
func New(db *store.DB, dir string) (*Store, error) {
	local, err := objstore.NewLocal(dir)
	if err != nil {
		return nil, fmt.Errorf("audiostore: %w", err)
	}
	cas, err := objstore.NewCAS(local)
	if err != nil {
		return nil, fmt.Errorf("audiostore: %w", err)
	}
	return &Store{db: db, cas: cas, now: time.Now}, nil
}

// PutPCM stores p as WAV.
func (s *Store) PutPCM(ctx context.Context, p audio.PCM) (Audio, error) {
	return s.Put(ctx, FormatWAV, p.Rate, p.Duration(), bytes.NewReader(p.WAV()))
}

// Put stores encoded audio of the given format, rate and duration.
func (s *Store) Put(ctx context.Context, format string, rate int, d time.Duration, r io.Reader) (Audio, error) {
	sum, size, err := s.cas.Write(ctx, r, MaxBytes)
	if err != nil {
		return Audio{}, fmt.Errorf("audiostore: %w", err)
	}
	now := s.now()
	a := Audio{ID: "aud_" + ids.NewAt(now).String(), SHA256: sum, Format: format, Rate: rate, DurationMS: d.Milliseconds(),
		Size: size, CreatedAt: now.UTC().Truncate(time.Microsecond)}
	_, err = s.db.Write().ExecContext(ctx,
		`INSERT INTO audio (id, sha256, format, rate, duration_ms, size, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.SHA256, a.Format, a.Rate, a.DurationMS, a.Size, a.CreatedAt.UnixMicro())
	if err != nil {
		return Audio{}, fmt.Errorf("audiostore: %w", err)
	}
	return a, nil
}

// Get returns the audio's description.
func (s *Store) Get(ctx context.Context, id string) (Audio, error) {
	var a Audio
	var created int64
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT id, sha256, format, rate, duration_ms, size, created_at FROM audio WHERE id = ?`, id).
		Scan(&a.ID, &a.SHA256, &a.Format, &a.Rate, &a.DurationMS, &a.Size, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Audio{}, ErrNotFound
	}
	if err != nil {
		return Audio{}, fmt.Errorf("audiostore: %w", err)
	}
	a.CreatedAt = time.UnixMicro(created).UTC()
	return a, nil
}

// Open returns the audio and its bytes, verified against its SHA-256 as
// they are read; the caller closes the object.
func (s *Store) Open(ctx context.Context, id string) (Audio, objstore.Object, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return Audio{}, nil, err
	}
	obj, err := s.cas.Open(ctx, a.SHA256)
	if errors.Is(err, objstore.ErrNotFound) {
		return Audio{}, nil, ErrNotFound
	}
	if err != nil {
		return Audio{}, nil, fmt.Errorf("audiostore: %w", err)
	}
	return a, obj, nil
}

// PCM reads WAV audio back as samples.
func (s *Store) PCM(ctx context.Context, id string) (audio.PCM, error) {
	a, obj, err := s.Open(ctx, id)
	if err != nil {
		return audio.PCM{}, err
	}
	defer func() { _ = obj.Close() }()
	if a.Format != FormatWAV {
		return audio.PCM{}, fmt.Errorf("audiostore: %s is %s, not WAV", id, a.Format)
	}
	b, err := io.ReadAll(io.LimitReader(obj, MaxBytes+1))
	if err != nil {
		return audio.PCM{}, fmt.Errorf("audiostore: %w", err)
	}
	return audio.DecodeWAV(b)
}
