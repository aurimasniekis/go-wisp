package voice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"
	"unicode"

	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// NoCategory asks LineQuery for the lines with no category.
const NoCategory = "-"

// ErrNotFound means no voice line has the id.
var ErrNotFound = errors.New("voice: no such line")

// Key is how a line is matched (docs/voice.md, "Voice lines"): its
// lower-case words (letters, digits, apostrophes) and its audio tags, the
// rest dropped. "Build finished!" and "build finished." share a key;
// "[laughs] build finished" does not.
func Key(text string) string {
	var toks []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			toks = append(toks, word.String())
			word.Reset()
		}
	}
	rs := []rune(text)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '[':
			end := -1
			for j := i + 1; j < len(rs); j++ {
				if rs[j] == ']' {
					end = j
					break
				}
				if rs[j] == '[' {
					break
				}
			}
			if end < 0 {
				flush()
				continue
			}
			flush()
			tag := strings.Join(strings.Fields(strings.ToLower(string(rs[i+1:end]))), " ")
			if tag != "" {
				toks = append(toks, "["+tag+"]")
			}
			i = end
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			word.WriteRune(unicode.ToLower(r))
		case r == '\'' || r == '’':
			if word.Len() > 0 {
				word.WriteRune('\'')
			}
		default:
			flush()
		}
	}
	flush()
	for i, t := range toks {
		toks[i] = strings.TrimRight(t, "'")
	}
	return strings.Join(toks, " ")
}

// Line is a stored voice line.
type Line struct {
	ID           string        `json:"id"`
	Voice        string        `json:"voice"`
	Key          string        `json:"key"`
	Text         string        `json:"text"`
	Category     string        `json:"category,omitempty"`
	Name         string        `json:"name,omitempty"`
	Provider     string        `json:"provider,omitempty"`
	Model        string        `json:"model,omitempty"`
	AudioID      string        `json:"audio_id"`
	Align        []speech.Char `json:"-"`
	DurationMS   int64         `json:"duration_ms"`
	Plays        int64         `json:"plays"`
	LastPlayedAt *time.Time    `json:"last_played_at,omitempty"`
	CreatedAt    time.Time     `json:"created_at"`
}

// Lines is the voice-line store.
type Lines struct {
	db   *store.DB
	now  func() time.Time
	pick func(n int) int
}

// NewLines returns the store.
func NewLines(db *store.DB) *Lines {
	return &Lines{db: db, now: time.Now, pick: rand.IntN} //nolint:gosec // variety, not security
}

var lineIDs ulid.Generator

const lineCols = `id, voice, key, text, category, name, provider, model, audio_id, align, duration_ms, plays, last_played_at, created_at`

func scanLine(scan func(...any) error) (Line, error) {
	var l Line
	var align string
	var last sql.NullInt64
	var created int64
	if err := scan(&l.ID, &l.Voice, &l.Key, &l.Text, &l.Category, &l.Name, &l.Provider, &l.Model, &l.AudioID, &align,
		&l.DurationMS, &l.Plays, &last, &created); err != nil {
		return Line{}, err
	}
	l.Align = decodeAlign(align)
	if last.Valid {
		t := time.UnixMicro(last.Int64).UTC()
		l.LastPlayedAt = &t
	}
	l.CreatedAt = time.UnixMicro(created).UTC()
	return l, nil
}

// one picks one of the lines a query selects, at random.
func (s *Lines) one(ctx context.Context, where string, args ...any) (Line, bool, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+lineCols+` FROM voice_lines WHERE `+where, args...)
	if err != nil {
		return Line{}, false, fmt.Errorf("voice: lines: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var all []Line
	for rows.Next() {
		l, err := scanLine(rows.Scan)
		if err != nil {
			return Line{}, false, fmt.Errorf("voice: lines: %w", err)
		}
		all = append(all, l)
	}
	if err := rows.Err(); err != nil {
		return Line{}, false, fmt.Errorf("voice: lines: %w", err)
	}
	if len(all) == 0 {
		return Line{}, false, nil
	}
	return all[s.pick(len(all))], true, nil
}

// Find returns a take of the line with this key in this voice, picked at
// random among its takes.
func (s *Lines) Find(ctx context.Context, voice, key string) (Line, bool, error) {
	if key == "" {
		return Line{}, false, nil
	}
	return s.one(ctx, `voice = ? AND key = ?`, voice, key)
}

// Category returns a random line of a category in this voice.
func (s *Lines) Category(ctx context.Context, voice, category string) (Line, bool, error) {
	return s.one(ctx, `voice = ? AND category = ?`, voice, category)
}

// Named returns a take of a named (system) line in this voice whose text is
// still text (the setting may have changed since it was recorded).
func (s *Lines) Named(ctx context.Context, voice, name, text string) (Line, bool, error) {
	return s.one(ctx, `voice = ? AND name = ? AND key = ?`, voice, name, Key(text))
}

// Get returns a line by id.
func (s *Lines) Get(ctx context.Context, id string) (Line, error) {
	l, err := scanLine(s.db.Read().QueryRowContext(ctx, `SELECT `+lineCols+` FROM voice_lines WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Line{}, ErrNotFound
	}
	if err != nil {
		return Line{}, fmt.Errorf("voice: lines: %w", err)
	}
	return l, nil
}

// Add stores a new take; ID, Key and CreatedAt are filled in.
func (s *Lines) Add(ctx context.Context, l Line) (Line, error) {
	now := s.now()
	l.ID = "vl_" + lineIDs.NewAt(now).String()
	l.Key = Key(l.Text)
	l.CreatedAt = now.UTC().Truncate(time.Microsecond)
	_, err := s.db.Write().ExecContext(ctx, `INSERT INTO voice_lines (`+lineCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, NULL, ?)`,
		l.ID, l.Voice, l.Key, l.Text, l.Category, l.Name, l.Provider, l.Model, l.AudioID, encodeAlign(l.Align), l.DurationMS,
		l.CreatedAt.UnixMicro())
	if err != nil {
		return Line{}, fmt.Errorf("voice: lines: %w", err)
	}
	return l, nil
}

// Played counts a play.
func (s *Lines) Played(ctx context.Context, id string) error {
	_, err := s.db.Write().ExecContext(ctx, `UPDATE voice_lines SET plays = plays + 1, last_played_at = ? WHERE id = ?`,
		s.now().UnixMicro(), id)
	if err != nil {
		return fmt.Errorf("voice: lines: %w", err)
	}
	return nil
}

// LineQuery selects lines to list.
type LineQuery struct {
	Voice string
	// Category is one category; NoCategory the lines with none; empty any.
	Category string
	// Text matches the text, case ignored.
	Text  string
	Limit int
}

// List returns lines, newest first.
func (s *Lines) List(ctx context.Context, q LineQuery) ([]Line, error) {
	where, args := []string{"1 = 1"}, []any{}
	if q.Voice != "" {
		where, args = append(where, "voice = ?"), append(args, q.Voice)
	}
	switch q.Category {
	case "":
	case NoCategory:
		where = append(where, "category = ''")
	default:
		where, args = append(where, "category = ?"), append(args, q.Category)
	}
	if q.Text != "" {
		where, args = append(where, "text LIKE ? ESCAPE '\\'"), append(args, "%"+likeEscape(q.Text)+"%")
	}
	limit := q.Limit
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+lineCols+` FROM voice_lines WHERE `+strings.Join(where, " AND ")+
		` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("voice: lines: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Line{}
	for rows.Next() {
		l, err := scanLine(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("voice: lines: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SetCategory changes a line's category.
func (s *Lines) SetCategory(ctx context.Context, id, category string) error {
	res, err := s.db.Write().ExecContext(ctx, `UPDATE voice_lines SET category = ? WHERE id = ?`, category, id)
	return affected(res, err)
}

// Delete removes a take (its audio stays until garbage collection).
func (s *Lines) Delete(ctx context.Context, id string) error {
	res, err := s.db.Write().ExecContext(ctx, `DELETE FROM voice_lines WHERE id = ?`, id)
	return affected(res, err)
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return fmt.Errorf("voice: lines: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// encodeAlign stores alignment compactly: [[rune, start_ms, end_ms], …].
func encodeAlign(a []speech.Char) string {
	out := make([][3]int64, len(a))
	for i, c := range a {
		out[i] = [3]int64{int64(c.R), c.Start.Milliseconds(), c.End.Milliseconds()}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func decodeAlign(s string) []speech.Char {
	var in [][3]int64
	if json.Unmarshal([]byte(s), &in) != nil || len(in) == 0 {
		return nil
	}
	out := make([]speech.Char, len(in))
	for i, c := range in {
		out[i] = speech.Char{R: rune(c[0]), Start: time.Duration(c[1]) * time.Millisecond, End: time.Duration(c[2]) * time.Millisecond}
	}
	return out
}
