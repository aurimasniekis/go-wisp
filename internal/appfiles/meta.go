package appfiles

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The kinds the app can upload.
const (
	KindPhoto     = "photo"
	KindDocument  = "document"
	KindAudio     = "audio"
	KindAnimation = "animation"
	KindVoice     = "voice"
)

const (
	maxHeader   = 4 << 10
	maxName     = 255
	maxSide     = 65535
	maxDuration = 86400
	waveBytes   = 63
)

// Meta is what the app says about a file (docs/ios-app.md, "What the app says
// about a file"). Only Kind is always there.
type Meta struct {
	Kind          string
	Name          string
	Width, Height int
	Duration      sql.NullInt64
	Waveform      string
}

// ErrMeta says that the header can't be read.
var ErrMeta = errors.New("not base64url without padding of a JSON object of at most 4 KiB")

// ErrKind says that the kind isn't one of the five.
var ErrKind = errors.New("kind must be photo, document, audio, animation or voice")

// ParseMeta reads the X-Wisp-File header. Only the kind can make it fail: a
// value that can't be right is left out, and unknown keys are ignored.
func ParseMeta(header string) (Meta, error) {
	if header == "" || len(header) > maxHeader {
		return Meta{}, ErrMeta
	}
	b, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		return Meta{}, ErrMeta
	}
	var o map[string]json.RawMessage
	if err := json.Unmarshal(b, &o); err != nil || o == nil {
		return Meta{}, ErrMeta
	}
	m := Meta{Kind: text(o["kind"])}
	switch m.Kind {
	case KindPhoto, KindDocument, KindAudio, KindAnimation, KindVoice:
	default:
		return Meta{}, ErrKind
	}
	m.Name = cleanName(text(o["name"]))
	if m.Kind != KindVoice {
		w, wok := whole(o["width"], 1, maxSide)
		h, hok := whole(o["height"], 1, maxSide)
		if wok && hok {
			m.Width, m.Height = int(w), int(h)
		}
	}
	if d, ok := whole(o["duration"], 0, maxDuration); ok {
		m.Duration = sql.NullInt64{Int64: d, Valid: true}
	}
	if m.Kind == KindVoice {
		if s := text(o["waveform"]); len(s) == base64.StdEncoding.EncodedLen(waveBytes) {
			if w, err := base64.StdEncoding.Strict().DecodeString(s); err == nil && len(w) == waveBytes {
				m.Waveform = s
			}
		}
	}
	return m, nil
}

// text is a JSON string, or nothing.
func text(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) != nil {
		return ""
	}
	return s
}

// whole is a JSON number without a fraction from lo to hi: 7 or 7.0.
func whole(v json.RawMessage, lo, hi int64) (int64, bool) {
	// Unmarshal would read null into a number as nothing, without an error.
	if len(v) == 0 || (v[0] != '-' && (v[0] < '0' || v[0] > '9')) {
		return 0, false
	}
	var f float64
	if json.Unmarshal(v, &f) != nil || f != math.Trunc(f) || f < float64(lo) || f > float64(hi) {
		return 0, false
	}
	return int64(f), true
}

// cleanName takes folders and control characters out of a name and cuts it to
// 255 bytes, keeping its extension. It returns "" when nothing is left.
func cleanName(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	name = name[strings.LastIndexByte(name, '/')+1:]
	name = strings.Map(func(r rune) rune {
		// The line and paragraph separators (U+2028, U+2029) break a line as
		// a control does, and the bidirectional controls make a name read as
		// another.
		if unicode.IsControl(r) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if len(name) > maxName {
		ext := path.Ext(name)
		if len(ext) >= maxName {
			ext = ""
		}
		base := name[:maxName-len(ext)]
		for !utf8.ValidString(base) {
			base = base[:len(base)-1]
		}
		name = strings.TrimSpace(base + ext)
	}
	if name == "." || name == ".." {
		return ""
	}
	return name
}

// declaredType is the Content-Type that is stored and returned: at most 127
// printable ASCII characters.
func declaredType(s string) string {
	if s == "" || len(s) > 127 || strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
		return "application/octet-stream"
	}
	return s
}
