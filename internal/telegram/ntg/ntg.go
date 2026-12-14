// Package ntg binds NTgCalls' C API (ntgcalls.h, v3), the WebRTC library
// for Telegram calls, loaded at run time with purego (no cgo;
// docs/gateways.md, "Native libraries").
//
// TDLib does a private call's key exchange; NTgCalls carries the media. An
// Instance creates the call, takes TDLib's key, servers and protocol, and
// relays signalling both ways (see td's call types). Audio goes both ways
// as external 48 kHz mono 16-bit PCM in 10 ms frames.
//
// Memory: everything the library hands over is copied before a function or
// callback returns, and what it allocates for us is freed with its
// ntg_*_free. Callbacks run on the library's threads: keep them short, and
// never call the Instance from one (Close waits for those threads while it
// holds the Instance): hand the work to a goroutine.
package ntg

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Result is ntg_result: 0 is success, negative values are errors.
type Result int32

// Error results.
const (
	ErrUnknown                  Result = -1
	ErrNullPointer              Result = -2
	ErrRTC                      Result = -100
	ErrSDPParse                 Result = -101
	ErrTransportParse           Result = -102
	ErrRTMPStreamingUnsupported Result = -103
	ErrConnection               Result = -200
	ErrConnectionNotFound       Result = -201
	ErrConnectionError          Result = -202
	ErrCryptoError              Result = -203
	ErrTelegramServerError      Result = -204
	ErrRTCConnectionNeeded      Result = -205
	ErrInvalidParams            Result = -206
	ErrSignaling                Result = -300
	ErrSignalingError           Result = -301
	ErrSignalingUnsupported     Result = -302
	ErrMedia                    Result = -400
	ErrFileError                Result = -401
	ErrFFmpegError              Result = -402
	ErrShellError               Result = -403
	ErrMediaDeviceError         Result = -404
)

// Error is a failed call: its result and ntg_last_error's message.
type Error struct {
	Code    Result
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("ntgcalls: error %d", e.Code)
	}
	return fmt.Sprintf("ntgcalls: %s (%d)", e.Message, e.Code)
}

// Is matches an *Error with the same code, so errors.Is(err,
// &ntg.Error{Code: ntg.ErrConnectionNotFound}) works.
func (e *Error) Is(target error) bool {
	var t *Error
	return errors.As(target, &t) && t.Code == e.Code
}

// ErrClosed means the Instance was closed.
var ErrClosed = errors.New("ntgcalls: instance closed")

// MediaSource is where a stream's media comes from.
type MediaSource int32

// Media sources.
const (
	SourceUnknown MediaSource = iota
	SourceFile
	SourceShell
	SourceFFmpeg
	SourceDevice
	SourceDesktop
	SourceExternal // frames sent with SendExternalFrame
)

// StreamType is audio or video.
type StreamType int32

// Stream types.
const (
	StreamAudio StreamType = iota
	StreamVideo
)

// StreamStatus is a stream's state.
type StreamStatus int32

// Stream statuses.
const (
	StatusActive StreamStatus = iota
	StatusPaused
	StatusIdling
)

// StreamMode is our side (Capture) or the peer's (Playback).
type StreamMode int32

// Stream modes.
const (
	Capture StreamMode = iota
	Playback
)

// Device is a stream's device.
type Device int32

// Devices.
const (
	Microphone Device = iota
	Speaker
	Camera
	Screen
)

// ConnectionState is a call's connection state.
type ConnectionState int32

// Connection states.
const (
	Connecting ConnectionState = iota
	Connected
	Failed
	Timeout
	Closed
)

func (s ConnectionState) String() string {
	switch s {
	case Connecting:
		return "connecting"
	case Connected:
		return "connected"
	case Failed:
		return "failed"
	case Timeout:
		return "timeout"
	case Closed:
		return "closed"
	}
	return fmt.Sprintf("state(%d)", int32(s))
}

// ConnectionKind is the main connection or a presentation's.
type ConnectionKind int32

// Connection kinds.
const (
	Normal ConnectionKind = iota
	Presentation
)

// ConnectionInfo is a connection change.
type ConnectionInfo struct {
	State ConnectionState
	Kind  ConnectionKind
}

// Rotation is a video frame's rotation.
type Rotation int32

// Rotations.
const (
	Rotation0 Rotation = iota
	Rotation90
	Rotation180
	Rotation270
)

// LogLevel is a log message's level.
type LogLevel int32

// Log levels.
const (
	LogDebug   LogLevel = 1
	LogInfo    LogLevel = 2
	LogWarning LogLevel = 4
	LogError   LogLevel = 8
)

// LogMessage is one message from the library (WebRTC tells Source 1, NTgCalls 2).
type LogMessage struct {
	Level   LogLevel
	WebRTC  bool
	File    string
	Line    uint32
	Message string
}

// Protocol is what this NTgCalls speaks, for TDLib's callProtocol.
type Protocol struct {
	MinLayer        int32
	MaxLayer        int32
	UDPP2P          bool
	UDPReflector    bool
	LibraryVersions []string
}

// Library is NTgCalls, loaded.
type Library struct {
	path string

	version           func() string
	lastError         func() string
	setLogCallback    func(uintptr, uintptr)
	instanceCreate    func() uintptr
	instanceDestroy   func(uintptr)
	getProtocol       func(*cProtocol) int32
	protocolFree      func(*cProtocol)
	callInfoEntryFree func(unsafe.Pointer, uintptr)
	stringFree        func(unsafe.Pointer)

	createP2PCall    func(uintptr, int64) int32
	skipExchange     func(uintptr, int64, *byte, uintptr, bool) int32
	connectP2P       func(uintptr, int64, *cRTCServer, uintptr, **byte, uintptr, bool, *byte) int32
	setStreamSources func(uintptr, int64, int32, cMediaDescription) int32
	// ntg_send_external_frame, its ntg_frame_data by value as two
	// eightbytes (see sendExternalFrame).
	sendFrameRegs     func(uintptr, int64, int32, *byte, uintptr, int64, uint64) int32
	sendFrameStack    func(uintptr, int64, int32, *byte, uintptr, uintptr, int64, uint64) int32
	sendSignalingData func(uintptr, int64, *byte, uintptr) int32
	stop              func(uintptr, int64) int32
	mute              func(uintptr, int64, *bool) int32
	unmute            func(uintptr, int64, *bool) int32
	calls             func(uintptr, *unsafe.Pointer, *uintptr) int32
	emojis            func(uintptr, int64, **byte) int32

	onFrames           func(uintptr, uintptr, uintptr) int32
	onSignalingData    func(uintptr, uintptr, uintptr) int32
	onConnectionChange func(uintptr, uintptr, uintptr) int32
	onStreamEnd        func(uintptr, uintptr, uintptr) int32
}

var (
	loadMu sync.Mutex
	loaded = map[string]*Library{}
)

// Load loads NTgCalls from path (libs.Find gives it). Loading the same path
// again returns the same library.
func Load(path string) (*Library, error) {
	loadMu.Lock()
	defer loadMu.Unlock()
	if l, ok := loaded[path]; ok {
		return l, nil
	}
	h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("ntgcalls: load %s: %w", path, err)
	}
	l := &Library{path: path}
	for name, fn := range map[string]any{
		"ntg_get_version":                   &l.version,
		"ntg_last_error":                    &l.lastError,
		"ntg_set_log_callback":              &l.setLogCallback,
		"ntg_instance_create":               &l.instanceCreate,
		"ntg_instance_destroy":              &l.instanceDestroy,
		"ntg_get_protocol":                  &l.getProtocol,
		"ntg_protocol_free":                 &l.protocolFree,
		"ntg_call_info_entry_free":          &l.callInfoEntryFree,
		"ntg_string_free":                   &l.stringFree,
		"ntg_create_p2p_call":               &l.createP2PCall,
		"ntg_skip_exchange":                 &l.skipExchange,
		"ntg_connect_p2p":                   &l.connectP2P,
		"ntg_set_stream_sources":            &l.setStreamSources,
		"ntg_send_signaling_data":           &l.sendSignalingData,
		"ntg_stop":                          &l.stop,
		"ntg_mute":                          &l.mute,
		"ntg_unmute":                        &l.unmute,
		"ntg_calls":                         &l.calls,
		"ntg_get_emojis_fingerprint":        &l.emojis,
		"ntg_on_frames_callback":            &l.onFrames,
		"ntg_on_signaling_data_callback":    &l.onSignalingData,
		"ntg_on_connection_change_callback": &l.onConnectionChange,
		"ntg_on_stream_end_callback":        &l.onStreamEnd,
	} {
		sym, err := purego.Dlsym(h, name)
		if err != nil {
			return nil, fmt.Errorf("ntgcalls: %s in %s: %w", name, path, err)
		}
		purego.RegisterFunc(fn, sym)
	}
	sym, err := purego.Dlsym(h, "ntg_send_external_frame")
	if err != nil {
		return nil, fmt.Errorf("ntgcalls: ntg_send_external_frame in %s: %w", path, err)
	}
	if runtime.GOARCH == "amd64" {
		purego.RegisterFunc(&l.sendFrameStack, sym)
	} else {
		purego.RegisterFunc(&l.sendFrameRegs, sym)
	}
	loaded[path] = l
	return l, nil
}

// sendExternalFrame calls ntg_send_external_frame. Its last argument, the
// 16-byte ntg_frame_data, is passed by hand: purego 0.11.3 mis-places it on
// amd64, where the struct follows five integer arguments and so, with one
// register left, goes whole on the stack (SysV). There the sixth integer
// argument fills the unused register and the struct's two eightbytes follow
// on the stack; on arm64 (AAPCS64, Apple's too) they go in x5 and x6, as
// the struct would. abi_test.go checks both.
func (l *Library) sendExternalFrame(h uintptr, chatID int64, device int32, data *byte, n uintptr, fd cFrameData) int32 {
	packed := uint64(uint32(fd.Rotation)) | uint64(fd.Width)<<32 | uint64(fd.Height)<<48
	if l.sendFrameStack != nil {
		return l.sendFrameStack(h, chatID, device, data, n, 0, fd.AbsoluteCaptureTimestampMs, packed)
	}
	return l.sendFrameRegs(h, chatID, device, data, n, fd.AbsoluteCaptureTimestampMs, packed)
}

// Version is the library's version, such as "3.0.7".
func (l *Library) Version() string { return l.version() }

// check runs a call and turns a failure into *Error. ntg_last_error is
// read on the same OS thread as the call that failed.
func (l *Library) check(call func() int32) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	r := Result(call())
	if r == 0 {
		return nil
	}
	return &Error{Code: r, Message: l.lastError()}
}

// Protocol returns what the library speaks.
func (l *Library) Protocol() (Protocol, error) {
	var out cProtocol
	if err := l.check(func() int32 { return l.getProtocol(&out) }); err != nil {
		return Protocol{}, err
	}
	defer l.protocolFree(&out)
	p := Protocol{MinLayer: out.MinLayer, MaxLayer: out.MaxLayer, UDPP2P: out.UDPP2P, UDPReflector: out.UDPReflector}
	if out.Versions != nil {
		for _, s := range unsafe.Slice((**byte)(out.Versions), out.VersionsLen) { //nolint:gosec // the library's strings, copied
			p.LibraryVersions = append(p.LibraryVersions, goString(s))
		}
	}
	return p, nil
}

var logging struct {
	sync.Mutex
	fn func(LogMessage)
	cb uintptr
}

// SetLog sends the library's log messages to fn (nil drops them). It is
// process-wide.
func (l *Library) SetLog(fn func(LogMessage)) {
	logging.Lock()
	defer logging.Unlock()
	logging.fn = fn
	if fn == nil || logging.cb != 0 {
		return
	}
	{
		logging.cb = purego.NewCallback(func(m cLogMessage, _ uintptr) {
			logging.Lock()
			fn := logging.fn
			logging.Unlock()
			if fn != nil {
				fn(LogMessage{
					Level: LogLevel(m.Level), WebRTC: m.Source == 1,
					File: goString(m.File), Line: m.Line, Message: goString(m.Message),
				})
			}
		})
	}
	l.setLogCallback(logging.cb, 0)
}
