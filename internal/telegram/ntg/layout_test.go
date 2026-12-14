package ntg

import (
	"errors"
	"testing"
	"unsafe"
)

// The Go mirrors must have ntgcalls.h's layout (LP64: 8-byte pointers and
// size_t, 4-byte enums, 1-byte bool).
func TestLayout(t *testing.T) {
	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"ntg_connection_info", unsafe.Sizeof(cConnectionInfo{}), 8},
		{"ntg_log_message", unsafe.Sizeof(cLogMessage{}), 32},
		{"ntg_log_message.message", unsafe.Offsetof(cLogMessage{}.Message), 24},
		{"ntg_audio_description", unsafe.Sizeof(cAudioDescription{}), 32},
		{"ntg_audio_description.input", unsafe.Offsetof(cAudioDescription{}.Input), 16},
		{"ntg_audio_description.keep_open", unsafe.Offsetof(cAudioDescription{}.KeepOpen), 24},
		{"ntg_video_description", unsafe.Sizeof(cVideoDescription{}), 32},
		{"ntg_video_description.fps", unsafe.Offsetof(cVideoDescription{}.FPS), 8},
		{"ntg_video_description.input", unsafe.Offsetof(cVideoDescription{}.Input), 16},
		{"ntg_media_description", unsafe.Sizeof(cMediaDescription{}), 32},
		{"ntg_frame_data", unsafe.Sizeof(cFrameData{}), 16},
		{"ntg_frame_data.width", unsafe.Offsetof(cFrameData{}.Width), 12},
		{"ntg_frame", unsafe.Sizeof(cFrame{}), 40},
		{"ntg_frame.frame_data", unsafe.Offsetof(cFrame{}.FrameData), 24},
		{"ntg_protocol", unsafe.Sizeof(cProtocol{}), 32},
		{"ntg_protocol.library_versions", unsafe.Offsetof(cProtocol{}.Versions), 16},
		{"ntg_rtc_server", unsafe.Sizeof(cRTCServer{}), 72},
		{"ntg_rtc_server.port", unsafe.Offsetof(cRTCServer{}.Port), 24},
		{"ntg_rtc_server.username", unsafe.Offsetof(cRTCServer{}.Username), 32},
		{"ntg_rtc_server.turn", unsafe.Offsetof(cRTCServer{}.TURN), 48},
		{"ntg_rtc_server.peer_tag", unsafe.Offsetof(cRTCServer{}.PeerTag), 56},
		{"ntg_call_info_entry", unsafe.Sizeof(cCallInfoEntry{}), 16},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestStrings(t *testing.T) {
	p := cString("héllo")
	if got := goString(p); got != "héllo" {
		t.Errorf("goString = %q", got)
	}
	if goString(nil) != "" || goBytes(nil, 3) != nil {
		t.Error("NULL")
	}
	b := []byte{1, 2, 3}
	c := goBytes(&b[0], 3)
	b[0] = 9
	if c[0] != 1 {
		t.Error("goBytes does not copy")
	}
}

func TestError(t *testing.T) {
	err := error(&Error{Code: ErrConnectionNotFound, Message: "no call"})
	if err.Error() != "ntgcalls: no call (-201)" || (&Error{Code: -1}).Error() != "ntgcalls: error -1" {
		t.Errorf("messages: %v", err)
	}
	if !errors.Is(err, &Error{Code: ErrConnectionNotFound}) || errors.Is(err, &Error{Code: ErrConnection}) {
		t.Error("errors.Is by code")
	}
}

func TestVoiceMedia(t *testing.T) {
	m := VoiceMedia()
	a := m.Microphone
	if a == nil || a.Source != SourceExternal || a.SampleRate != 48000 || a.Channels != 1 || !a.KeepOpen || m.Speaker != nil || m.Camera != nil {
		t.Errorf("voice media = %+v %+v", m, a)
	}
	if FrameSamples != 480 {
		t.Errorf("FrameSamples = %d", FrameSamples)
	}
	if Connected.String() != "connected" || ConnectionState(9).String() != "state(9)" {
		t.Error("state names")
	}
}
