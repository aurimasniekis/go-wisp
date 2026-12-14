package ntg

import (
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Audio describes an audio stream.
type Audio struct {
	Source     MediaSource
	SampleRate uint32
	Channels   uint8
	Input      string // a file, command or device; empty for external
	KeepOpen   bool
}

// Video describes a video stream.
type Video struct {
	Source   MediaSource
	Width    int16
	Height   int16
	FPS      uint8
	Input    string
	KeepOpen bool
}

// Media is a set of streams for SetStreamSources; nil ones are absent.
type Media struct {
	Microphone *Audio
	Speaker    *Audio
	Camera     *Video
	Screen     *Video
}

// SampleRate and FrameSamples are the external audio format: 48 kHz mono
// 16-bit little-endian PCM, sent in 10 ms frames.
const (
	SampleRate   = 48000
	FrameSamples = SampleRate / 100
)

// ExternalAudio is the external 48 kHz mono stream.
func ExternalAudio() *Audio {
	return &Audio{Source: SourceExternal, SampleRate: SampleRate, Channels: 1, KeepOpen: true}
}

// VoiceMedia is the media of a voice call, for both modes: in Capture our
// microphone is fed with SendExternalFrame; in Playback the peer's audio is
// described the same way (an external microphone), which makes NTgCalls
// hand it to OnFrames as raw PCM instead of playing it on a device. Set the
// Playback sources before connecting: the incoming tracks attach then.
func VoiceMedia() Media { return Media{Microphone: ExternalAudio()} }

// FrameData is a frame's metadata.
type FrameData struct {
	TimestampMs int64 // absolute capture time, Unix milliseconds
	Rotation    Rotation
	Width       uint16
	Height      uint16
}

// Frame is a frame from OnFrames; Data is a copy.
type Frame struct {
	SSRC int64
	Data []byte
	FrameData
}

// Server is a relay for a private call (from td.CallServer): a Telegram
// reflector (TURN-like, with a PeerTag; TCP) or a WebRTC STUN/TURN server.
type Server struct {
	ID       uint64
	IPv4     string
	IPv6     string
	Port     uint16
	Username string
	Password string
	TURN     bool
	STUN     bool
	TCP      bool
	PeerTag  []byte
}

// CallInfo is a call's stream statuses.
type CallInfo struct {
	Playback StreamStatus
	Capture  StreamStatus
}

// Callbacks receive an Instance's events, on the library's threads. Data
// handed to them is a copy. Nil ones are not called.
type Callbacks struct {
	Frames           func(chatID int64, mode StreamMode, device Device, frames []Frame)
	SignalingData    func(chatID int64, data []byte)
	ConnectionChange func(chatID int64, info ConnectionInfo)
	StreamEnd        func(chatID int64, t StreamType, device Device)
}

// Instance is an NTgCalls instance: any number of calls, keyed by the
// peer's user id for private calls (chat ids for group calls).
type Instance struct {
	lib *Library
	id  uintptr // the key in instances, passed as user_data

	mu     sync.RWMutex // held for reading by calls, for writing by Close
	handle uintptr
	cb     Callbacks
}

var (
	nextInstance atomic.Uintptr
	instances    sync.Map // id → *Instance

	trampolines struct {
		once                                           sync.Once
		frames, signaling, connectionChange, streamEnd uintptr
	}
)

func instanceOf(user uintptr) *Instance {
	v, ok := instances.Load(user)
	if !ok {
		return nil
	}
	return v.(*Instance)
}

// The callbacks, made once per process (purego never frees one).
func makeTrampolines() {
	t := &trampolines
	t.frames = purego.NewCallback(func(_ uintptr, chatID int64, mode, device int32, frames unsafe.Pointer, n uintptr, user uintptr) {
		in := instanceOf(user)
		if in == nil || in.cb.Frames == nil {
			return
		}
		var out []Frame
		if frames != nil && n > 0 {
			out = make([]Frame, n)
			for i, f := range unsafe.Slice((*cFrame)(frames), n) { //nolint:gosec // the library's frames, copied below
				out[i] = Frame{SSRC: f.SSRC, Data: goBytes(f.Data, f.DataLen), FrameData: FrameData{
					TimestampMs: f.FrameData.AbsoluteCaptureTimestampMs, Rotation: Rotation(f.FrameData.Rotation),
					Width: f.FrameData.Width, Height: f.FrameData.Height,
				}}
			}
		}
		in.cb.Frames(chatID, StreamMode(mode), Device(device), out)
	})
	t.signaling = purego.NewCallback(func(_ uintptr, chatID int64, data *byte, n uintptr, user uintptr) {
		if in := instanceOf(user); in != nil && in.cb.SignalingData != nil {
			in.cb.SignalingData(chatID, goBytes(data, n))
		}
	})
	t.connectionChange = purego.NewCallback(func(_ uintptr, chatID int64, info cConnectionInfo, user uintptr) {
		if in := instanceOf(user); in != nil && in.cb.ConnectionChange != nil {
			in.cb.ConnectionChange(chatID, ConnectionInfo{State: ConnectionState(info.State), Kind: ConnectionKind(info.Kind)})
		}
	})
	t.streamEnd = purego.NewCallback(func(_ uintptr, chatID int64, typ, device int32, user uintptr) {
		if in := instanceOf(user); in != nil && in.cb.StreamEnd != nil {
			in.cb.StreamEnd(chatID, StreamType(typ), Device(device))
		}
	})
}

// New creates an instance with its callbacks.
func (l *Library) New(cb Callbacks) (*Instance, error) {
	trampolines.once.Do(makeTrampolines)
	h := l.instanceCreate()
	if h == 0 {
		return nil, &Error{Code: ErrUnknown, Message: "ntg_instance_create failed"}
	}
	in := &Instance{lib: l, id: nextInstance.Add(1), handle: h, cb: cb}
	instances.Store(in.id, in)
	t := &trampolines
	for _, reg := range []struct {
		on func(uintptr, uintptr, uintptr) int32
		cb uintptr
	}{
		{l.onFrames, t.frames},
		{l.onSignalingData, t.signaling},
		{l.onConnectionChange, t.connectionChange},
		{l.onStreamEnd, t.streamEnd},
	} {
		if err := l.check(func() int32 { return reg.on(h, reg.cb, in.id) }); err != nil {
			in.Close()
			return nil, err
		}
	}
	return in, nil
}

// Close destroys the instance and its calls. Callbacks stop.
func (in *Instance) Close() {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.handle == 0 {
		return
	}
	in.lib.instanceDestroy(in.handle)
	in.handle = 0
	instances.Delete(in.id)
}

// do runs a call on the live handle.
func (in *Instance) do(call func(h uintptr) int32) error {
	in.mu.RLock()
	defer in.mu.RUnlock()
	if in.handle == 0 {
		return ErrClosed
	}
	h := in.handle
	return in.lib.check(func() int32 { return call(h) })
}

// CreateP2PCall starts a private call with a user.
func (in *Instance) CreateP2PCall(userID int64) error {
	return in.do(func(h uintptr) int32 { return in.lib.createP2PCall(h, userID) })
}

// SkipExchange gives the call TDLib's key (callStateReady's encryption_key):
// TDLib did the key exchange.
func (in *Instance) SkipExchange(userID int64, key []byte, outgoing bool) error {
	return in.do(func(h uintptr) int32 { return in.lib.skipExchange(h, userID, ptr(key), uintptr(len(key)), outgoing) })
}

// ConnectP2P connects the call through the servers TDLib gave, with the
// peer's library versions; custom is TDLib's custom_parameters ("" for
// none).
func (in *Instance) ConnectP2P(userID int64, servers []Server, versions []string, p2pAllowed bool, custom string) error {
	var pin runtime.Pinner
	defer pin.Unpin()
	cs := make([]cRTCServer, len(servers))
	for i, s := range servers {
		cs[i] = cRTCServer{
			ID: s.ID, IPv4: pinString(&pin, s.IPv4), IPv6: pinString(&pin, s.IPv6), Port: s.Port,
			Username: pinString(&pin, s.Username), Password: pinString(&pin, s.Password),
			TURN: s.TURN, STUN: s.STUN, TCP: s.TCP,
			PeerTag: pinBytes(&pin, s.PeerTag), PeerTagLen: uintptr(len(s.PeerTag)),
		}
	}
	cv := make([]*byte, len(versions))
	for i, v := range versions {
		cv[i] = pinString(&pin, v)
	}
	var serversPtr *cRTCServer
	if len(cs) > 0 {
		serversPtr = &cs[0]
		pin.Pin(serversPtr)
	}
	var versionsPtr **byte
	if len(cv) > 0 {
		versionsPtr = &cv[0]
		pin.Pin(versionsPtr)
	}
	var customPtr *byte
	if custom != "" {
		customPtr = pinString(&pin, custom)
	}
	return in.do(func(h uintptr) int32 {
		return in.lib.connectP2P(h, userID, serversPtr, uintptr(len(cs)), versionsPtr, uintptr(len(cv)), p2pAllowed, customPtr)
	})
}

// SetStreamSources sets a call's streams for a mode.
func (in *Instance) SetStreamSources(chatID int64, mode StreamMode, m Media) error {
	var pin runtime.Pinner
	defer pin.Unpin()
	audio := func(a *Audio) *cAudioDescription {
		if a == nil {
			return nil
		}
		c := &cAudioDescription{
			MediaSource: int32(a.Source), SampleRate: a.SampleRate, ChannelCount: a.Channels,
			Input: pinString(&pin, a.Input), KeepOpen: a.KeepOpen,
		}
		pin.Pin(c)
		return c
	}
	video := func(v *Video) *cVideoDescription {
		if v == nil {
			return nil
		}
		c := &cVideoDescription{
			MediaSource: int32(v.Source), Width: v.Width, Height: v.Height, FPS: v.FPS,
			Input: pinString(&pin, v.Input), KeepOpen: v.KeepOpen,
		}
		pin.Pin(c)
		return c
	}
	desc := cMediaDescription{Microphone: audio(m.Microphone), Speaker: audio(m.Speaker), Camera: video(m.Camera), Screen: video(m.Screen)}
	return in.do(func(h uintptr) int32 { return in.lib.setStreamSources(h, chatID, int32(mode), desc) })
}

// SendExternalFrame sends a frame of an external stream: for audio, 10 ms
// (FrameSamples) of 16-bit little-endian PCM.
func (in *Instance) SendExternalFrame(chatID int64, device Device, data []byte, fd FrameData) error {
	cfd := cFrameData{AbsoluteCaptureTimestampMs: fd.TimestampMs, Rotation: int32(fd.Rotation), Width: fd.Width, Height: fd.Height}
	return in.do(func(h uintptr) int32 {
		return in.lib.sendExternalFrame(h, chatID, int32(device), ptr(data), uintptr(len(data)), cfd)
	})
}

// SendSignalingData gives the call the peer's signalling (TDLib's
// updateNewCallSignalingData).
func (in *Instance) SendSignalingData(chatID int64, data []byte) error {
	return in.do(func(h uintptr) int32 { return in.lib.sendSignalingData(h, chatID, ptr(data), uintptr(len(data))) })
}

// Stop ends a call.
func (in *Instance) Stop(chatID int64) error {
	return in.do(func(h uintptr) int32 { return in.lib.stop(h, chatID) })
}

// Mute mutes our microphone in a call; false if it already was.
func (in *Instance) Mute(chatID int64) (bool, error) {
	var out bool
	err := in.do(func(h uintptr) int32 { return in.lib.mute(h, chatID, &out) })
	return out, err
}

// Unmute unmutes our microphone; false if it was not muted.
func (in *Instance) Unmute(chatID int64) (bool, error) {
	var out bool
	err := in.do(func(h uintptr) int32 { return in.lib.unmute(h, chatID, &out) })
	return out, err
}

// EmojisFingerprint is a call's key as emojis, to compare with the peer's.
func (in *Instance) EmojisFingerprint(chatID int64) (string, error) {
	var out *byte
	if err := in.do(func(h uintptr) int32 { return in.lib.emojis(h, chatID, &out) }); err != nil {
		return "", err
	}
	defer in.lib.stringFree(unsafe.Pointer(out)) //nolint:gosec // the library allocated it
	return goString(out), nil
}

// Calls lists the instance's calls.
func (in *Instance) Calls() (map[int64]CallInfo, error) {
	var out unsafe.Pointer
	var n uintptr
	if err := in.do(func(h uintptr) int32 { return in.lib.calls(h, &out, &n) }); err != nil {
		return nil, err
	}
	m := make(map[int64]CallInfo, n)
	if out == nil {
		return m, nil
	}
	defer in.lib.callInfoEntryFree(out, n)
	for _, e := range unsafe.Slice((*cCallInfoEntry)(out), n) { //nolint:gosec // the library's entries, copied
		m[e.Key] = CallInfo{Playback: StreamStatus(e.Playback), Capture: StreamStatus(e.Capture)}
	}
	return m, nil
}

func ptr(b []byte) *byte {
	if len(b) == 0 {
		return nil
	}
	return &b[0]
}

func pinString(pin *runtime.Pinner, s string) *byte {
	p := cString(s)
	pin.Pin(p)
	return p
}

func pinBytes(pin *runtime.Pinner, b []byte) *byte {
	if len(b) == 0 {
		return nil
	}
	p := &b[0]
	pin.Pin(p)
	return p
}
