package ntg_test

import (
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/telegram/libs"
	"github.com/aurimasniekis/go-wisp/internal/telegram/ntg"
)

// TestNative loads the real NTgCalls (WISP_NATIVE_TEST=1; it downloads the
// pinned libraries into a temporary directory, or uses WISP_NATIVE_DIR).
// It sets a call up locally and never connects it.
func TestNative(t *testing.T) {
	if os.Getenv("WISP_NATIVE_TEST") != "1" {
		t.Skip("set WISP_NATIVE_TEST=1 to load the real NTgCalls")
	}
	dir := os.Getenv("WISP_NATIVE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	paths, err := libs.Install(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if paths.NTgCalls == "" {
		t.Skip("no NTgCalls build for this platform")
	}
	l, err := ntg.Load(paths.NTgCalls)
	if err != nil {
		t.Fatal(err)
	}
	if v := l.Version(); v != libs.NTgCallsVersion {
		t.Errorf("version = %q, want %s", v, libs.NTgCallsVersion)
	}
	p, err := l.Protocol()
	if err != nil {
		t.Fatal(err)
	}
	if p.MinLayer < 65 || p.MaxLayer < p.MinLayer || !p.UDPP2P || !p.UDPReflector || len(p.LibraryVersions) == 0 {
		t.Errorf("protocol = %+v", p)
	}
	t.Logf("NTgCalls %s: protocol %+v", l.Version(), p)

	var logs atomic.Int32
	l.SetLog(func(ntg.LogMessage) { logs.Add(1) })
	defer l.SetLog(nil)
	in, err := l.New(ntg.Callbacks{})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	const user = 777000
	if err := in.SendSignalingData(user, []byte{1}); err == nil {
		t.Error("signalling to a call that does not exist succeeded")
	} else {
		t.Logf("signalling without a call: %v", err)
	}
	if err := in.CreateP2PCall(user); err != nil {
		t.Fatal(err)
	}
	if err := in.SetStreamSources(user, ntg.Capture, ntg.VoiceMedia()); err != nil {
		t.Errorf("capture sources: %v", err)
	}
	if err := in.SetStreamSources(user, ntg.Playback, ntg.VoiceMedia()); err != nil {
		t.Errorf("playback sources: %v", err)
	}
	// Not connected: the frame may be refused, but must go through the ABI.
	pcm := make([]byte, ntg.FrameSamples*2)
	err = in.SendExternalFrame(user, ntg.Microphone, pcm, ntg.FrameData{TimestampMs: time.Now().UnixMilli()})
	t.Logf("a frame before connecting: %v", err)
	calls, err := in.Calls()
	if _, ok := calls[user]; err != nil || !ok {
		t.Errorf("calls = %v, %v", calls, err)
	}
	if err := in.Stop(user); err != nil {
		t.Errorf("stop: %v", err)
	}
	in.Close()
	t.Logf("%d log messages", logs.Load())
	if _, err := l.New(ntg.Callbacks{}); err != nil {
		t.Errorf("a second instance: %v", err)
	}
}
