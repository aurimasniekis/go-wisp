package ntg

import "unsafe"

// Go mirrors of ntgcalls.h's structs. Go lays fields out with C's natural
// alignment, so the padding falls where C puts it; layout_test.go checks
// sizes and offsets.

type cConnectionInfo struct {
	State int32
	Kind  int32
}

type cLogMessage struct {
	Level   int32
	Source  int32
	File    *byte
	Line    uint32
	Message *byte
}

type cAudioDescription struct {
	MediaSource  int32
	SampleRate   uint32
	ChannelCount uint8
	Input        *byte
	KeepOpen     bool
}

type cVideoDescription struct {
	MediaSource int32
	Width       int16
	Height      int16
	FPS         uint8
	Input       *byte
	KeepOpen    bool
}

type cMediaDescription struct {
	Microphone *cAudioDescription
	Speaker    *cAudioDescription
	Camera     *cVideoDescription
	Screen     *cVideoDescription
}

type cFrameData struct {
	AbsoluteCaptureTimestampMs int64
	Rotation                   int32
	Width                      uint16
	Height                     uint16
}

type cFrame struct {
	SSRC      int64
	Data      *byte
	DataLen   uintptr
	FrameData cFrameData
}

type cProtocol struct {
	MinLayer     int32
	MaxLayer     int32
	UDPP2P       bool
	UDPReflector bool
	Versions     unsafe.Pointer // char**
	VersionsLen  uintptr
}

type cRTCServer struct {
	ID         uint64
	IPv4       *byte
	IPv6       *byte
	Port       uint16
	Username   *byte
	Password   *byte
	TURN       bool
	STUN       bool
	TCP        bool
	PeerTag    *byte
	PeerTagLen uintptr
}

type cCallInfoEntry struct {
	Key      int64
	Playback int32
	Capture  int32
}

// cString copies s into a NUL-terminated Go buffer.
func cString(s string) *byte {
	b := make([]byte, len(s)+1)
	copy(b, s)
	return &b[0]
}

// goString copies a NUL-terminated C string ("" for NULL).
func goString(p *byte) string {
	if p == nil {
		return ""
	}
	n := 0
	for *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 { //nolint:gosec // reading a C string is what this is for
		n++
	}
	return string(unsafe.Slice(p, n)) //nolint:gosec // copied out of C memory
}

// goBytes copies n bytes of C memory.
func goBytes(p *byte, n uintptr) []byte {
	if p == nil || n == 0 {
		return nil
	}
	return append([]byte(nil), unsafe.Slice(p, n)...) //nolint:gosec // copied out of C memory
}
