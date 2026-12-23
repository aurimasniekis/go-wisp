package appfiles

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	_ "image/gif"  // header sizes
	_ "image/jpeg" // header sizes
	_ "image/png"  // header sizes
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/oggopus"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

// examine checks that the bytes are what the kind needs and fills in what the
// app left out. Pictures are never decoded: only their headers are read.
func (f *Files) examine(ctx context.Context, path string, rec *applog.File) error {
	select {
	case f.inspect <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-f.inspect }()
	b, err := os.ReadFile(path) //nolint:gosec // the staged file
	if err != nil {
		return err
	}
	if len(b) == 0 {
		return ErrBadFile
	}
	sniffed, _, _ := strings.Cut(http.DetectContentType(b), ";")
	switch rec.Kind {
	case KindPhoto:
		if !attachment.Previewed(sniffed) {
			return ErrBadFile
		}
	case KindAnimation:
		if sniffed != "image/gif" {
			return ErrBadFile
		}
	case KindVoice:
		info, err := oggopus.Probe(b)
		if err != nil || info.Channels < 1 || info.Channels > 2 {
			return ErrBadFile
		}
		if info.Duration > VoiceSeconds*time.Second {
			return ErrVoiceTooLong
		}
		if !rec.Duration.Valid {
			rec.Duration.Int64 = int64((info.Duration + time.Second - 1) / time.Second)
			rec.Duration.Valid = true
		}
		return nil // a voice message has no detected type
	}
	if (rec.Kind == KindPhoto || rec.Kind == KindAnimation) && rec.Width == 0 {
		rec.Width, rec.Height = displayed(b)
	}
	rec.DetectedMIME = detected(b, sniffed, rec.MIME)
	return nil
}

// displayed reads a picture's size as it is shown from its header, or zeros:
// for a WebP, and for a PNG that says to turn it, which the server leaves to
// the app.
func displayed(b []byte) (width, height int) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxSide || cfg.Height > maxSide {
		return 0, 0
	}
	switch format {
	case "jpeg":
		if o := jpegOrientation(b); o >= 5 && o <= 8 {
			return cfg.Height, cfg.Width
		}
	case "png":
		if pngOrientation(b) > 1 {
			return 0, 0
		}
	}
	return cfg.Width, cfg.Height
}

// jpegOrientation reads the orientation tag of a JPEG's Exif segment, 0 when it
// has none.
func jpegOrientation(b []byte) int {
	for i := 2; i+4 <= len(b) && b[i] == 0xff; {
		marker := b[i+1]
		switch {
		case marker == 0xff: // a fill byte
			i++
			continue
		case marker == 0x01 || marker >= 0xd0 && marker <= 0xd8: // no length
			i += 2
			continue
		case marker == 0xd9 || marker == 0xda: // the picture's data begins
			return 0
		}
		n := int(binary.BigEndian.Uint16(b[i+2:]))
		if n < 2 || i+2+n > len(b) {
			return 0
		}
		if tiff, ok := bytes.CutPrefix(b[i+4:i+2+n], []byte("Exif\x00\x00")); marker == 0xe1 && ok {
			return tiffOrientation(tiff)
		}
		i += 2 + n
	}
	return 0
}

// pngOrientation reads the orientation tag of a PNG's eXIf chunk.
func pngOrientation(b []byte) int {
	for i := 8; i+8 <= len(b); {
		n := int(binary.BigEndian.Uint32(b[i:]))
		if n < 0 || n > len(b)-i-8 {
			return 0
		}
		if string(b[i+4:i+8]) == "eXIf" {
			return tiffOrientation(b[i+8 : i+8+n])
		}
		i += 12 + n
	}
	return 0
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 0
	}
	var order binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0
	}
	dir := int(order.Uint32(t[4:]))
	if order.Uint16(t[2:]) != 42 || dir < 8 || dir > len(t)-2 {
		return 0
	}
	for i, n := dir+2, int(order.Uint16(t[dir:])); n > 0 && i+12 <= len(t); i, n = i+12, n-1 {
		if order.Uint16(t[i:]) == 0x0112 && order.Uint16(t[i+2:]) == 3 && order.Uint32(t[i+4:]) == 1 {
			return int(order.Uint16(t[i+8:]))
		}
	}
	return 0
}

// same are types that are one type under several names.
var same = map[string]string{
	"application/ogg": "audio/ogg", "audio/wave": "audio/wav", "audio/x-wav": "audio/wav", "audio/vnd.wave": "audio/wav",
	"audio/mp3": "audio/mpeg", "image/jpg": "image/jpeg", "image/pjpeg": "image/jpeg", "application/x-gzip": "application/gzip",
	"video/x-msvideo": "video/avi", "video/msvideo": "video/avi", "audio/x-aiff": "audio/aiff", "audio/x-midi": "audio/midi",
	"image/vnd.microsoft.icon": "image/x-icon", "application/x-zip-compressed": "application/zip",
	"application/x-rar-compressed": "application/vnd.rar",
}

func canonical(t string) string {
	t, _, _ = strings.Cut(t, ";")
	t = strings.ToLower(strings.TrimSpace(t))
	if s, ok := same[t]; ok {
		return s
	}
	return t
}

// detected is what the bytes say the type is, when that is another type than
// the declared one; "" when they can't tell. It goes by the bytes alone.
func detected(b []byte, sniffed, declared string) string {
	want := canonical(declared)
	found := canonical(sniffed)
	switch {
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		// One container for audio, video and pictures: only the brand can
		// say, and not against a declared type it could as well be.
		if strings.HasPrefix(want, "audio/") || strings.HasPrefix(want, "video/") ||
			want == "image/heic" || want == "image/heif" || want == "image/avif" {
			return ""
		}
		found = brand(string(b[8:12]))
	case found == "application/octet-stream":
		return ""
	case compatible(found, want):
		return ""
	}
	if found == want {
		return ""
	}
	return found
}

// compatible says that bytes found to be of one type may well be of the other,
// which they can't be told from.
func compatible(found, want string) bool {
	application := strings.HasPrefix(want, "application/") && want != "application/pdf" && want != "application/octet-stream"
	switch found {
	case "text/plain": // any text
		return strings.HasPrefix(want, "text/") || application
	case "text/xml":
		return strings.HasSuffix(want, "xml")
	case "application/zip": // many formats are zips
		return application
	case "audio/ogg":
		return want == "video/ogg" || want == "audio/opus"
	case "video/webm":
		return want == "audio/webm" || want == "video/x-matroska" || want == "audio/x-matroska"
	}
	return false
}

// brand is the type an ISO media file's major brand names, "" when it names
// none for sure.
func brand(b string) string {
	switch {
	case slices.Contains([]string{"heic", "heix", "heim", "heis", "mif1", "msf1", "hevc"}, b):
		return "image/heic"
	case b == "avif" || b == "avis":
		return "image/avif"
	case b == "M4A " || b == "M4B ":
		return "audio/mp4"
	case b == "qt  ":
		return "video/quicktime"
	case slices.Contains([]string{"isom", "iso2", "mp41", "mp42", "avc1", "M4V "}, b):
		return "video/mp4"
	}
	return ""
}
