package appfiles

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

type rig struct {
	*Files
	mu    sync.Mutex
	clock time.Time
	disk  uint64
}

func (r *rig) now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clock
}

func (r *rig) pass(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = r.clock.Add(d)
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(dir, "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	r := &rig{clock: time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC), disk: math.MaxUint64}
	l, err := applog.Open(t.Context(), db, applog.Options{Now: r.now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s := attachment.New(filepath.Join(dir, "attachments"))
	s.Now = r.now
	r.Files = New(l, s, Options{Now: r.now, Free: func(string) (uint64, error) { return r.disk, nil }})
	return r
}

func (r *rig) save(t *testing.T, m Meta, declared string, b []byte) (applog.File, error) {
	t.Helper()
	release, err := r.Admit(t.Context(), "alice", int64(len(b)))
	if err != nil {
		return applog.File{}, err
	}
	defer release()
	return r.Save(t.Context(), "alice", Upload{Meta: m, Declared: declared, Body: bytes.NewReader(b)})
}

func (r *rig) mustSave(t *testing.T, m Meta, declared string, b []byte) applog.File {
	t.Helper()
	f, err := r.save(t, m, declared, b)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// left is what the operator's folder holds.
func (r *rig) left(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.store.Dir, "alice"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func document(name string) Meta { return Meta{Kind: KindDocument, Name: name} }

func pngImage(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// turnedJPEG is a JPEG whose Exif says how to turn it.
func turnedJPEG(t *testing.T, w, h int, order binary.AppendByteOrder, orientation uint16) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	mark := "II"
	if order == binary.BigEndian {
		mark = "MM"
	}
	tiff := []byte(mark)
	tiff = order.AppendUint16(tiff, 42)
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 1)
	tiff = order.AppendUint16(tiff, 0x0112)
	tiff = order.AppendUint16(tiff, 3)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint16(tiff, orientation)
	tiff = append(tiff, 0, 0, 0, 0, 0, 0)
	exif := append([]byte("Exif\x00\x00"), tiff...)
	app1 := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(len(exif)+2))
	out := append([]byte{}, b.Bytes()[:2]...)
	out = append(append(out, app1...), exif...)
	return append(out, b.Bytes()[2:]...)
}

func tone(t *testing.T, d time.Duration) []byte {
	t.Helper()
	b, err := oggopus.Encode(audio.PCM{Rate: 8000, Samples: make([]int16, int(d.Seconds()*8000))})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSaveByKind(t *testing.T) {
	t.Parallel()
	var anim bytes.Buffer
	if err := gif.Encode(&anim, image.NewRGBA(image.Rect(0, 0, 6, 4)), nil); err != nil {
		t.Fatal(err)
	}
	webp := []byte("RIFF\x10\x00\x00\x00WEBPVP8 \x00\x00\x00\x00")
	for name, tc := range map[string]struct {
		meta     Meta
		declared string
		body     []byte
		w, h     int
		detected string
		err      error
	}{
		"photo":                {Meta{Kind: KindPhoto}, "image/png", pngImage(t, 8, 6), 8, 6, "", nil},
		"photo, sizes given":   {Meta{Kind: KindPhoto, Width: 3, Height: 2}, "image/png", pngImage(t, 8, 6), 3, 2, "", nil},
		"photo, other type":    {Meta{Kind: KindPhoto}, "image/jpeg", pngImage(t, 8, 6), 8, 6, "image/png", nil},
		"turned, little end":   {Meta{Kind: KindPhoto}, "image/jpeg", turnedJPEG(t, 8, 6, binary.LittleEndian, 6), 6, 8, "", nil},
		"turned, big end":      {Meta{Kind: KindPhoto}, "image/jpeg", turnedJPEG(t, 8, 6, binary.BigEndian, 8), 6, 8, "", nil},
		"mirrored, not turned": {Meta{Kind: KindPhoto}, "image/jpeg", turnedJPEG(t, 8, 6, binary.BigEndian, 2), 8, 6, "", nil},
		"webp":                 {Meta{Kind: KindPhoto}, "image/webp", webp, 0, 0, "", nil},
		"animation":            {Meta{Kind: KindAnimation}, "image/gif", anim.Bytes(), 6, 4, "", nil},
		"animation of a png":   {Meta{Kind: KindAnimation}, "image/gif", pngImage(t, 8, 6), 0, 0, "", ErrBadFile},
		"photo of text":        {Meta{Kind: KindPhoto}, "image/png", []byte("hello"), 0, 0, "", ErrBadFile},
		"document":             {document("a.csv"), "text/csv", []byte("a,b\n"), 0, 0, "", nil},
		"html as a picture":    {document("a.png"), "image/png", []byte("<!DOCTYPE html><p>x"), 0, 0, "text/html", nil},
		"empty":                {document("a"), "text/plain", nil, 0, 0, "", ErrBadFile},
		"voice of text":        {Meta{Kind: KindVoice}, "audio/ogg", []byte("hello"), 0, 0, "", ErrBadFile},
		"voice cut short":      {Meta{Kind: KindVoice}, "audio/ogg", tone(t, time.Second)[:100], 0, 0, "", ErrBadFile},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			f, err := r.save(t, tc.meta, tc.declared, tc.body)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if tc.err != nil {
				if left := r.left(t); len(left) != 0 {
					t.Errorf("a refused upload left %v", left)
				}
				return
			}
			if f.Width != tc.w || f.Height != tc.h || f.DetectedMIME != tc.detected || f.MIME != tc.declared || f.Size != int64(len(tc.body)) || f.Name == "" {
				t.Errorf("%+v", f)
			}
		})
	}
}

func TestVoice(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	f := r.mustSave(t, Meta{Kind: KindVoice}, "application/x-anything", tone(t, 1500*time.Millisecond))
	if f.MIME != "audio/ogg" || f.DetectedMIME != "" || f.Duration.Int64 != 2 || f.Name != "voice.ogg" {
		t.Errorf("%+v", f)
	}
	if testing.Short() {
		return
	}
	if _, err := r.save(t, Meta{Kind: KindVoice}, "audio/ogg", tone(t, 601*time.Second)); !errors.Is(err, ErrVoiceTooLong) {
		t.Errorf("over 10 minutes: %v", err)
	}
}

func TestDetected(t *testing.T) {
	t.Parallel()
	ftyp := func(brand string) []byte { return []byte("\x00\x00\x00\x18ftyp" + brand + "\x00\x00\x00\x00mp42isom") }
	for name, tc := range map[string]struct {
		body     []byte
		declared string
		want     string
	}{
		"m4a declared as audio": {ftyp("mp42"), "audio/mp4", ""},
		"m4a, generic":          {ftyp("M4A "), "application/octet-stream", "audio/mp4"},
		"heic":                  {ftyp("heic"), "image/heic", ""},
		"heic as a jpeg":        {ftyp("heic"), "image/jpeg", "image/heic"},
		"mp4 as a pdf":          {ftyp("isom"), "application/pdf", "video/mp4"},
		"ogg with parameters":   {[]byte("OggS\x00xxxxxxxx"), "Audio/OGG; codecs=opus", ""},
		"ogg, other":            {[]byte("OggS\x00xxxxxxxx"), "application/pdf", "audio/ogg"},
		"unknown bytes":         {[]byte{0, 1, 2, 3}, "application/pdf", ""},
		"a zip format":          {[]byte("PK\x03\x04xxxx"), "application/epub+zip", ""},
		"a zip as a picture":    {[]byte("PK\x03\x04xxxx"), "image/png", "application/zip"},
		"json":                  {[]byte("{}"), "application/json", ""},
		"text as a pdf":         {[]byte("hello"), "application/pdf", "text/plain"},
	} {
		r := newRig(t)
		if f := r.mustSave(t, document("x"), tc.declared, tc.body); f.DetectedMIME != tc.want {
			t.Errorf("%s: detected %q, want %q", name, f.DetectedMIME, tc.want)
		}
	}
}

func TestParseMeta(t *testing.T) {
	t.Parallel()
	head := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	wave := base64.StdEncoding.EncodeToString(make([]byte, 63))
	for _, bad := range []string{"", "!!", head("[]"), head("null"), head(`"x"`), head(`{"kind":"photo"}{}`),
		base64.URLEncoding.EncodeToString([]byte(`{"kind":"audio"}`)), head(`{"kind":"photo","x":"` + strings.Repeat("a", 4096) + `"}`)} {
		if _, err := ParseMeta(bad); !errors.Is(err, ErrMeta) {
			t.Errorf("%.40q: %v", bad, err)
		}
	}
	for _, bad := range []string{`{}`, `{"kind":null}`, `{"kind":"video"}`, `{"kind":7}`, `{"Kind":"photo"}`} {
		if _, err := ParseMeta(head(bad)); !errors.Is(err, ErrKind) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// Every field but the kind missing, null or wrong: left out, for every kind.
	for _, kind := range []string{KindPhoto, KindDocument, KindAudio, KindAnimation, KindVoice} {
		for _, rest := range []string{"", `,"name":null,"width":null,"height":null,"duration":null,"waveform":null`,
			`,"name":7,"width":"3","height":3,"duration":7.4,"waveform":"short","new":{"a":1}`,
			`,"name":["a"],"width":0,"height":65536,"duration":-1,"waveform":7`, `,"width":3,"duration":86401`} {
			m, err := ParseMeta(head(`{"kind":"` + kind + `"` + rest + `}`))
			if err != nil || m != (Meta{Kind: kind}) {
				t.Errorf("%s %s: %+v %v", kind, rest, m, err)
			}
		}
		m, err := ParseMeta(head(`{"kind":"` + kind + `","width":7.0,"height":65535,"duration":0,"waveform":"` + wave + `"}`))
		voice := kind == KindVoice
		if err != nil || (m.Width == 7 && m.Height == 65535) == voice || !m.Duration.Valid || (m.Waveform == wave) != voice {
			t.Errorf("%s: %+v %v", kind, m, err)
		}
	}
}

func TestCleanName(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 200) + ".pdf"
	for in, want := range map[string]string{
		"garden.jpg": "garden.jpg", "../../etc/passwd": "passwd", `C:\x\y.txt`: "y.txt", "a\nb\x00c\x7f.txt": "abc.txt",
		"a" + string(rune(0x202e)) + "gpj.exe": "agpj.exe", "a" + string(rune(0x2028)) + "b": "ab",
		"..": "", ".": "", "/": "", "  ": "", "dir/": "",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := cleanName(long); len(got) > 255 || len(got) < 253 || !strings.HasSuffix(got, "é.pdf") {
		t.Errorf("long: %d %q", len(got), got)
	}
	// An extension longer than a name may be isn't one to keep.
	if got := cleanName("a." + strings.Repeat("x", 300)); len(got) != 255 {
		t.Errorf("long extension: %d", len(got))
	}
	r := newRig(t)
	for _, name := range []string{long, "meta.json"} {
		f := r.mustSave(t, document(cleanName(name)), "text/plain", []byte("x"))
		_, file, err := r.Open(t.Context(), "alice", f.ID)
		if err != nil {
			t.Fatalf("%.20q: %v", name, err)
		}
		b, _ := io.ReadAll(file)
		_ = file.Close()
		if string(b) != "x" || f.Name != cleanName(name) {
			t.Errorf("%.20q: %q %.20q", name, b, f.Name)
		}
	}
}

func TestUnsentLimits(t *testing.T) {
	t.Parallel()
	t.Run("count", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		first := r.mustSave(t, document("a"), "text/plain", []byte("x"))
		r.pass(time.Minute)
		for range UnsentFiles - 2 {
			r.mustSave(t, document("a"), "text/plain", []byte("x"))
		}
		// One more fits; an upload that runs counts.
		release, err := r.Admit(t.Context(), "alice", 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Check(t.Context(), "alice", 1); !errors.Is(err, ErrTooMany) {
			t.Errorf("the 101st: %v", err)
		}
		if _, err := r.Admit(t.Context(), "bob", 1); err != nil {
			t.Errorf("another operator: %v", err)
		}
		release()
		release() // once only
		r.mustSave(t, document("a"), "text/plain", []byte("x"))
		if err := r.Check(t.Context(), "alice", 1); !errors.Is(err, ErrTooMany) {
			t.Errorf("all young: %v", err)
		}
		// The first is over an hour old now: it makes room, but not at the check.
		r.pass(time.Hour - 30*time.Second)
		if err := r.Check(t.Context(), "alice", 1); err != nil {
			t.Errorf("check: %v", err)
		}
		if _, file, err := r.Open(t.Context(), "alice", first.ID); err != nil {
			t.Errorf("the check deleted: %v", err)
		} else {
			_ = file.Close()
		}
		r.mustSave(t, document("a"), "text/plain", []byte("x"))
		if _, _, err := r.Open(t.Context(), "alice", first.ID); !errors.Is(err, ErrGone) {
			t.Errorf("the oldest: %v", err)
		}
		if n := len(r.left(t)); n != UnsentFiles {
			t.Errorf("%d folders", n)
		}
	})
	t.Run("bytes", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		big, err := r.Admit(t.Context(), "alice", UnsentBytes-10)
		if err != nil {
			t.Fatal(err)
		}
		old := r.mustSave(t, document("a"), "text/plain", []byte("12345678"))
		if _, err := r.Admit(t.Context(), "alice", 3); !errors.Is(err, ErrTooMany) {
			t.Errorf("over the bytes: %v", err)
		}
		r.pass(2 * time.Hour)
		// Deleting the old one wouldn't be enough, so it stays.
		if _, err := r.Admit(t.Context(), "alice", 11); !errors.Is(err, ErrTooMany) {
			t.Errorf("more than can be freed: %v", err)
		}
		if rec, err := r.log.File(t.Context(), "alice", old.ID); err != nil || rec.Gone() {
			t.Errorf("deleted for nothing: %+v %v", rec, err)
		}
		if _, err := r.Admit(t.Context(), "alice", 3); err != nil {
			t.Errorf("after making room: %v", err)
		}
		big()
	})
	t.Run("disk", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.disk = diskReserve - 1
		if err := r.Check(t.Context(), "alice", 1); !errors.Is(err, ErrDiskFull) {
			t.Errorf("under 1 GiB free: %v", err)
		}
		r.disk = diskReserve + 10
		if _, err := r.Admit(t.Context(), "alice", 11); err != nil {
			t.Errorf("the first: %v", err)
		}
		if _, err := r.Admit(t.Context(), "bob", 1); !errors.Is(err, ErrDiskFull) {
			t.Errorf("what runs is reserved: %v", err)
		}
	})
}

func TestBrokenUpload(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, body := range []io.Reader{
		io.MultiReader(strings.NewReader("half"), iotest.ErrReader(io.ErrUnexpectedEOF)),
		io.MultiReader(strings.NewReader(strings.Repeat("a", 4096)), iotest.ErrReader(io.ErrUnexpectedEOF)),
	} {
		if _, err := r.Save(t.Context(), "alice", Upload{Meta: document("a"), Body: body}); !errors.Is(err, ErrBroke) {
			t.Errorf("err = %v", err)
		}
	}
	if _, err := r.Save(t.Context(), "alice", Upload{Meta: document("a"), Body: iotest.ErrReader(os.ErrDeadlineExceeded)}); !errors.Is(err, ErrTimeout) {
		t.Errorf("stalled: %v", err)
	}
	// Gone after the body was read: nothing stays either.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Save(ctx, "alice", Upload{Meta: document("a"), Body: strings.NewReader("x")}); err == nil {
		t.Error("saved for nobody")
	}
	if left := r.left(t); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestMissingStore(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	f := r.mustSave(t, document("a"), "text/plain", []byte("x"))
	away := r.store.Dir + ".away"
	if err := os.Rename(r.store.Dir, away); err != nil {
		t.Fatal(err)
	}
	if err := r.Present(t.Context()); !errors.Is(err, ErrMissing) {
		t.Errorf("present: %v", err)
	}
	if _, err := r.Admit(t.Context(), "alice", 1); !errors.Is(err, ErrMissing) {
		t.Errorf("upload: %v", err)
	}
	if _, _, err := r.Open(t.Context(), "alice", f.ID); !errors.Is(err, ErrMissing) {
		t.Errorf("download: %v", err)
	}
	r.pass(UnsentFor + time.Hour)
	if err := r.Tidy(t.Context()); err != nil {
		t.Errorf("tidy: %v", err)
	}
	if rec, err := r.log.File(t.Context(), "alice", f.ID); err != nil || rec.Gone() {
		t.Errorf("marked while the store was away: %+v %v", rec, err)
	}
	if _, err := os.Stat(r.Marker()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a marker was made: %v", err)
	}
	// Whoever accepts the loss makes the marker: then the file is just gone.
	if err := os.MkdirAll(r.store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.Marker(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Open(t.Context(), "alice", f.ID); !errors.Is(err, ErrGone) {
		t.Errorf("after the marker: %v", err)
	}
}

func TestTidy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	unsent := r.mustSave(t, document("a"), "text/plain", []byte("x"))
	sent := r.mustSave(t, document("b"), "text/plain", []byte("x"))
	if err := r.log.Write(t.Context(), "alice", func(tx *applog.Tx) error {
		_, err := tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromAssistant, File: sent.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// What a crash leaves: a half upload, an app file without a record, and
	// files of the other channels, which aren't the app's to sweep.
	half := filepath.Join(r.store.Dir, "alice", attachment.StagePrefix+"f-half")
	if err := os.MkdirAll(half, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(half, r.now(), r.now()); err != nil {
		t.Fatal(err)
	}
	save := func(source string) string {
		a, err := r.store.Save(attachment.Attachment{Operator: "alice", Kind: "document", Source: source}, strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	orphan, voice, web := save(Source), save(VoiceSource), save("web_chat")

	tidy := func() []string {
		t.Helper()
		if err := r.Tidy(t.Context()); err != nil {
			t.Fatal(err)
		}
		return r.left(t)
	}
	if n := len(tidy()); n != 6 {
		t.Errorf("young things: %d left, want all 6", n)
	}
	r.pass(2 * time.Hour)
	left := tidy()
	if len(left) != 3 {
		t.Errorf("after an hour: %v", left)
	}
	for _, id := range []string{orphan, voice} {
		if _, err := r.store.Get("alice", id); err == nil {
			t.Errorf("%s was not swept", id)
		}
	}
	r.pass(UnsentFor)
	left = tidy()
	if len(left) != 2 {
		t.Errorf("after 7 days: %v", left)
	}
	if rec, err := r.log.File(t.Context(), "alice", unsent.ID); err != nil || !rec.Gone() || rec.Name != "" {
		t.Errorf("unsent: %+v %v", rec, err)
	}
	if !r.Keeps(t.Context(), "alice", sent.ID) || r.Keeps(t.Context(), "alice", web) {
		t.Error("what the pruning of attachments keeps")
	}
	// By age, the web chat's file goes and the app's stays.
	if _, err := r.store.Prune(r.now(), func(op, id string) bool { return r.Keeps(t.Context(), op, id) }); err != nil {
		t.Fatal(err)
	}
	if left := r.left(t); len(left) != 1 || left[0] != sent.ID {
		t.Errorf("after pruning: %v, want the sent file", left)
	}
}

// A voice note of Telegram that waits for its row is swept once it is a day old
// and the items of its time were read; with a row it stays. None is kept while
// the disk is nearly full.
func TestTelegramVoice(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.log.Snapshot(t.Context(), "alice", 1); err != nil {
		t.Fatal(err)
	}
	keep := func() applog.File {
		t.Helper()
		f, err := r.KeepVoice(t.Context(), "alice", "tg-1", []byte("OggS"), 3, "not a waveform")
		if err != nil {
			t.Fatal(err)
		}
		if f.Kind != KindVoice || f.Waveform != "" || f.Duration.Int64 != 3 {
			t.Errorf("kept %+v", f)
		}
		return f
	}
	shown, orphan := keep(), keep()
	if err := r.log.Write(t.Context(), "alice", func(tx *applog.Tx) error {
		if err := tx.ShowFile(shown); err != nil {
			return err
		}
		_, err := tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromOperator, Via: "telegram", File: shown.ID, State: applog.StateDone})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	left := func(step string, want bool) {
		t.Helper()
		if err := r.Tidy(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.Get("alice", orphan.ID); (err == nil) != want {
			t.Errorf("%s: %v", step, err)
		}
		if _, err := r.store.Get("alice", shown.ID); err != nil {
			t.Errorf("%s: the one with a row: %v", step, err)
		}
	}
	follow := func() {
		t.Helper()
		if err := r.log.Follow(t.Context(), "alice", trace.NewID(r.now()), nil); err != nil {
			t.Fatal(err)
		}
	}
	r.pass(23 * time.Hour)
	follow()
	left("a young one", true)
	r.pass(2 * time.Hour)
	left("a day old", false)

	orphan = keep()
	r.pass(48 * time.Hour)
	left("while the items are behind", true)
	follow()
	left("once they are read", false)

	r.disk = 1<<30 - 1
	if _, err := r.KeepVoice(t.Context(), "alice", "tg-2", []byte("OggS"), 3, ""); !errors.Is(err, ErrDiskFull) {
		t.Errorf("on a full disk: %v", err)
	}
}

// A voice note whose row never comes doesn't wait for good when its items are
// never read: not past 30 days, and not past its day once the operator has left
// the setup. The 30 days don't count before the items were read through after a
// start: the note's row may be about to come.
func TestOrphanedVoiceNote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		left       bool // the operator, the setup
		caughtUp   bool
		keep, gone time.Duration
	}{
		{"never read", false, true, 29 * 24 * time.Hour, 2 * 24 * time.Hour},
		{"the operator left the setup", true, false, 23 * time.Hour, 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.known = func(context.Context, string) (bool, error) { return !tc.left, nil }
			f, err := r.KeepVoice(t.Context(), "alice", "tg-1", []byte("OggS"), 3, "")
			if err != nil {
				t.Fatal(err)
			}
			if tc.caughtUp {
				r.SetCaughtUp("alice")
			}
			for _, step := range []struct {
				pass  time.Duration
				there bool
			}{{tc.keep, true}, {tc.gone, false}} {
				r.pass(step.pass)
				if err := r.Tidy(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := r.store.Get("alice", f.ID); (err == nil) != step.there {
					t.Errorf("%s later, there %v: %v", step.pass, step.there, err)
				}
			}
		})
	}
}

// A row that the follower commits while the sweep looks at its audio keeps it:
// how far the items are read is asked before the row.
func TestSweepBesideTheFollower(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.log.Snapshot(t.Context(), "alice", 1); err != nil {
		t.Fatal(err)
	}
	f, err := r.KeepVoice(t.Context(), "alice", "tg-1", []byte("OggS"), 3, "")
	if err != nil {
		t.Fatal(err)
	}
	r.pass(25 * time.Hour)
	read := r.followedTo
	r.followedTo = func(ctx context.Context, operator string) (time.Time, error) {
		// The follower commits now: the row, and that it has read past it.
		if err := r.log.Follow(ctx, operator, trace.NewID(r.now()), func(tx *applog.Tx) error {
			if err := tx.ShowFile(f); err != nil {
				return err
			}
			_, err := tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromOperator, Via: "telegram", File: f.ID, State: applog.StateDone})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return read(ctx, operator)
	}
	if err := r.Tidy(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Get("alice", f.ID); err != nil {
		t.Errorf("the audio of the new row: %v", err)
	}
}

// A start long after a voice note was kept sweeps it only once the items were
// read through.
func TestVoiceNoteBeforeCatchingUp(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	f, err := r.KeepVoice(t.Context(), "alice", "tg-1", []byte("OggS"), 3, "")
	if err != nil {
		t.Fatal(err)
	}
	r.pass(31 * 24 * time.Hour)
	for _, caughtUp := range []bool{false, true} {
		if caughtUp {
			r.SetCaughtUp("alice")
		}
		if err := r.Tidy(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.Get("alice", f.ID); (err == nil) == caughtUp {
			t.Errorf("caught up %v: %v", caughtUp, err)
		}
	}
}

// A clock that was ahead and is set right doesn't leave files that neither
// Tidy nor a later upload can delete. A small step back deletes nothing.
func TestAheadOfTheClock(t *testing.T) {
	t.Parallel()
	const year = 365 * 24 * time.Hour
	t.Run("small step", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		var first applog.File
		for i := range UnsentFiles {
			f := r.mustSave(t, document("a"), "text/plain", []byte("x"))
			if i == 0 {
				first = f
			}
		}
		r.pass(-time.Minute)
		if err := r.Tidy(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Admit(t.Context(), "alice", 1); !errors.Is(err, ErrTooMany) {
			t.Errorf("made room: %v", err)
		}
		if rec, err := r.log.File(t.Context(), "alice", first.ID); err != nil || rec.Gone() {
			t.Errorf("deleted: %+v %v", rec, err)
		}
	})
	t.Run("room", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.pass(year)
		for range UnsentFiles {
			r.mustSave(t, document("a"), "text/plain", []byte("x"))
		}
		r.pass(-year)
		r.mustSave(t, document("a"), "text/plain", []byte("x"))
		if n := len(r.left(t)); n != UnsentFiles {
			t.Errorf("%d folders", n)
		}
	})
	// One file from a clock that was ahead makes room among files that are too
	// young to.
	t.Run("one ahead", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		var young []applog.File
		for range UnsentFiles - 1 {
			young = append(young, r.mustSave(t, document("a"), "text/plain", []byte("x")))
		}
		r.pass(30 * 24 * time.Hour)
		ahead := r.mustSave(t, document("a"), "text/plain", []byte("x"))
		r.pass(-30 * 24 * time.Hour)
		r.mustSave(t, document("a"), "text/plain", []byte("x"))
		if rec, err := r.log.File(t.Context(), "alice", ahead.ID); err != nil || !rec.Gone() {
			t.Errorf("the one ahead: %+v %v", rec, err)
		}
		for _, f := range young {
			if rec, err := r.log.File(t.Context(), "alice", f.ID); err != nil || rec.Gone() {
				t.Fatalf("a young one: %+v %v", rec, err)
			}
		}
	})
	t.Run("tidy", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.pass(year)
		f := r.mustSave(t, document("a"), "text/plain", []byte("x"))
		r.pass(-year)
		if err := r.Tidy(t.Context()); err != nil {
			t.Fatal(err)
		}
		if rec, err := r.log.File(t.Context(), "alice", f.ID); err != nil || !rec.Gone() {
			t.Errorf("not deleted: %+v %v", rec, err)
		}
	})
}

func TestOpen(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	f := r.mustSave(t, document("a"), "text/plain", []byte("x"))
	for _, id := range []string{"", "f-", "../x", strings.ToUpper(f.ID), f.ID + "a", "f-01j00000000000000000000000"} {
		if _, _, err := r.Open(t.Context(), "alice", id); !errors.Is(err, ErrUnknown) {
			t.Errorf("%q: %v", id, err)
		}
	}
	if _, _, err := r.Open(t.Context(), "bob", f.ID); !errors.Is(err, ErrUnknown) {
		t.Errorf("another operator's: %v", err)
	}
	if err := r.store.Remove("alice", f.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, _, err := r.Open(t.Context(), "alice", f.ID); !errors.Is(err, ErrGone) {
			t.Errorf("deleted by hand: %v", err)
		}
	}
}
