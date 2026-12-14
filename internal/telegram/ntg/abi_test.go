package ntg

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"testing"

	"github.com/ebitengine/purego"
)

// TestABI runs the bindings against testdata/fake_ntgcalls.c, a stand-in
// with NTgCalls' C ABI that records what it is given and fires every
// callback, also from a thread of its own: it checks struct arguments and
// callbacks by value, stack arguments and frees on this platform. It needs
// a C compiler and WISP_NATIVE_TEST=1.
func TestABI(t *testing.T) {
	if os.Getenv("WISP_NATIVE_TEST") != "1" {
		t.Skip("set WISP_NATIVE_TEST=1 to build and load the C stand-in")
	}
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler")
	}
	ext, args := ".so", []string{"-shared", "-fPIC", "-pthread"}
	if runtime.GOOS == "darwin" {
		arch := map[string]string{"arm64": "arm64", "amd64": "x86_64"}[runtime.GOARCH]
		ext, args = ".dylib", append(args, "-arch", arch)
	}
	path := filepath.Join(t.TempDir(), "libfake_ntgcalls"+ext)
	if out, err := exec.Command(cc, append(args, "-o", path, "testdata/fake_ntgcalls.c")...).CombinedOutput(); err != nil {
		t.Fatalf("cc: %v\n%s", err, out)
	}
	l, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		t.Fatal(err)
	}
	var (
		report func() string
		frees  func() int32
		reset  func()
		fire   func(uintptr, bool)
	)
	purego.RegisterLibFunc(&report, h, "fake_report")
	purego.RegisterLibFunc(&frees, h, "fake_frees")
	purego.RegisterLibFunc(&reset, h, "fake_reset")
	purego.RegisterLibFunc(&fire, h, "fake_fire")

	if v := l.Version(); v != "fake-3" {
		t.Errorf("version = %q", v)
	}
	p, err := l.Protocol()
	want := Protocol{MinLayer: 65, MaxLayer: 92, UDPP2P: true, UDPReflector: true, LibraryVersions: []string{"11.0.0", "13.0.0"}}
	if err != nil || !reflect.DeepEqual(p, want) || frees() != 1 {
		t.Errorf("protocol = %+v, %v, %d frees", p, err, frees())
	}

	var (
		mu     sync.Mutex
		events []any
	)
	record := func(e any) { mu.Lock(); events = append(events, e); mu.Unlock() }
	type frames struct {
		Chat   int64
		Mode   StreamMode
		Device Device
		Frames []Frame
	}
	type signal struct {
		Chat int64
		Data []byte
	}
	type conn struct {
		Chat int64
		Info ConnectionInfo
	}
	type end struct {
		Chat   int64
		Type   StreamType
		Device Device
	}
	in, err := l.New(Callbacks{
		Frames:           func(c int64, m StreamMode, d Device, f []Frame) { record(frames{c, m, d, f}) },
		SignalingData:    func(c int64, d []byte) { record(signal{c, d}) },
		ConnectionChange: func(c int64, i ConnectionInfo) { record(conn{c, i}) },
		StreamEnd:        func(c int64, ty StreamType, d Device) { record(end{c, ty, d}) },
	})
	if err != nil {
		t.Fatal(err)
	}
	l.SetLog(func(m LogMessage) { record(m) })

	// Errors carry ntg_last_error, read on the failing call's thread.
	err = in.CreateP2PCall(-1)
	var e *Error
	if !errors.As(err, &e) || e.Code != ErrInvalidParams || e.Message != "bad user -1" || !errors.Is(err, &Error{Code: ErrInvalidParams}) {
		t.Errorf("err = %v", err)
	}

	reset()
	pcm := make([]byte, FrameSamples*2)
	for i := range pcm {
		pcm[i] = byte(i)
	}
	steps := []error{
		in.CreateP2PCall(1000),
		in.SkipExchange(1000, []byte{1, 2, 3}, true),
		in.ConnectP2P(1000, []Server{
			{ID: 1001, IPv4: "149.154.167.51", IPv6: "2001:b28::d", Port: 532, TURN: true, TCP: true, PeerTag: []byte{0, 1, 2, 3}},
			{ID: 1 << 63, IPv4: "91.108.9.1", Port: 3478, Username: "u", Password: "p", TURN: true, STUN: true},
		}, []string{"11.0.0", "13.0.0"}, true, ""),
		in.ConnectP2P(7, nil, nil, false, `{"x":1}`),
		in.SetStreamSources(1000, Capture, VoiceMedia()),
		in.SetStreamSources(1000, Playback, Media{Speaker: &Audio{Source: SourceFile, SampleRate: 44100, Channels: 2, Input: "a.wav"}, Screen: &Video{Source: SourceDesktop, Width: 1280, Height: -720, FPS: 30, Input: "s", KeepOpen: true}}),
		in.SendExternalFrame(1000, Microphone, pcm, FrameData{TimestampMs: 1700000000123}),
		in.SendExternalFrame(-1000, Camera, []byte{9}, FrameData{TimestampMs: -1, Rotation: Rotation270, Width: 640, Height: 65535}),
		in.SendSignalingData(1000, []byte{5, 6}),
		in.Stop(1000),
	}
	for i, err := range steps {
		if err != nil {
			t.Errorf("step %d: %v", i, err)
		}
	}
	wantReport := "create 1000;" +
		"skip 1000 1 2 3 out=1;" +
		"connect 1000 [1001 149.154.167.51 2001:b28::d 532   101 0 1 2 3] [9223372036854775808 91.108.9.1  3478 u p 110] v=11.0.0 v=13.0.0 p2p=1 custom=NULL;" +
		`connect 7 p2p=0 custom={"x":1};` +
		"sources 1000 mode=0 mic=6/48000/1/''/1 speaker=- camera=- screen=-;" +
		"sources 1000 mode=1 mic=- speaker=1/44100/2/'a.wav'/0 camera=- screen=5/1280x-720/30/'s'/1;" +
		"frame 1000 dev=0 len=960 first=0 last=191 ts=1700000000123 rot=0 0x0;" +
		"frame -1000 dev=2 len=1 first=9 last=9 ts=-1 rot=3 640x65535;" +
		"signal 1000 5 6;" +
		"stop 1000;"
	if got := report(); got != wantReport {
		t.Errorf("C saw\n%s\nwant\n%s", got, wantReport)
	}

	if m, err := in.Mute(1000); !m || err != nil {
		t.Errorf("mute = %v, %v", m, err)
	}
	if m, err := in.Unmute(1000); m || err != nil {
		t.Errorf("unmute = %v, %v", m, err)
	}
	if s, err := in.EmojisFingerprint(1000); s != "ab" || err != nil {
		t.Errorf("emojis = %q, %v", s, err)
	}
	calls, err := in.Calls()
	if err != nil || !reflect.DeepEqual(calls, map[int64]CallInfo{1000: {StatusActive, StatusPaused}, -5: {StatusIdling, StatusActive}}) {
		t.Errorf("calls = %v, %v", calls, err)
	}
	if n := frees(); n != 2 {
		t.Errorf("%d frees, want 2 (string, call entries)", n)
	}

	a := make([]byte, 960)
	for i := range a {
		a[i] = byte(i)
	}
	wantEvents := []any{
		conn{1000, ConnectionInfo{Connected, Presentation}},
		conn{-7, ConnectionInfo{Closed, Normal}},
		signal{1000, []byte{9, 8, 7}},
		frames{1000, Playback, Microphone, []Frame{
			{SSRC: 123456789012, Data: a, FrameData: FrameData{TimestampMs: 1700000000123}},
			{SSRC: -2, Data: []byte{1, 2, 3, 4}, FrameData: FrameData{TimestampMs: 42, Rotation: Rotation270, Width: 640, Height: 480}},
		}},
		end{1000, StreamVideo, Camera},
		LogMessage{Level: LogWarning, File: "fake.c", Line: 42, Message: "hello"},
	}
	for _, other := range []bool{false, true} {
		mu.Lock()
		events = nil
		mu.Unlock()
		fire(in.handle, other)
		mu.Lock()
		got := events
		mu.Unlock()
		if !reflect.DeepEqual(got, wantEvents) {
			t.Errorf("callbacks (other thread %v):\n%+v\nwant\n%+v", other, got, wantEvents)
		}
	}

	reset()
	in.Close()
	in.Close()
	if got := report(); got != "destroy;" {
		t.Errorf("close: %q", got)
	}
	if err := in.Stop(1000); !errors.Is(err, ErrClosed) {
		t.Errorf("after close: %v", err)
	}
	l.SetLog(nil)
}
