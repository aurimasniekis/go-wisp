package telegram

import (
	"encoding/binary"
	"errors"
	"sync"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/telegram/ntg"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// NTgCalls is Calls over one NTgCalls instance: a private call's chat id is
// the other user's id.
type NTgCalls struct {
	lib   *ntg.Library
	in    *ntg.Instance
	proto td.CallProtocol

	mu    sync.Mutex
	calls map[int64]MediaEvents
}

// OpenNTgCalls loads NTgCalls from path and starts its instance.
func OpenNTgCalls(path string) (*NTgCalls, error) {
	lib, err := ntg.Load(path)
	if err != nil {
		return nil, err
	}
	p, err := lib.Protocol()
	if err != nil {
		return nil, err
	}
	n := &NTgCalls{lib: lib, calls: map[int64]MediaEvents{},
		proto: td.CallProtocol{UDPP2P: p.UDPP2P, UDPReflector: p.UDPReflector, MinLayer: p.MinLayer, MaxLayer: p.MaxLayer, LibraryVersions: p.LibraryVersions}}
	// Callbacks run on the library's threads: they only copy and hand off.
	n.in, err = lib.New(ntg.Callbacks{
		Frames: func(chatID int64, mode ntg.StreamMode, device ntg.Device, frames []ntg.Frame) {
			if mode != ntg.Playback {
				return
			}
			if ev, ok := n.events(chatID); ok && ev.Frames != nil {
				for _, f := range frames {
					ev.Frames(samples(f.Data))
				}
			}
		},
		SignalingData: func(chatID int64, data []byte) {
			if ev, ok := n.events(chatID); ok && ev.Signal != nil {
				ev.Signal(data)
			}
		},
		ConnectionChange: func(chatID int64, info ntg.ConnectionInfo) {
			if ev, ok := n.events(chatID); ok && ev.State != nil {
				ev.State(info.State)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	return n, nil
}

func (n *NTgCalls) events(chatID int64) (MediaEvents, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	ev, ok := n.calls[chatID]
	return ev, ok
}

// Protocol is what this NTgCalls speaks, for TDLib.
func (n *NTgCalls) Protocol() td.CallProtocol { return n.proto }

// Open prepares a call with userID.
func (n *NTgCalls) Open(userID int64, ev MediaEvents) (Media, error) {
	n.mu.Lock()
	if _, busy := n.calls[userID]; busy {
		n.mu.Unlock()
		return nil, errors.New("telegram: a call with this user is already going")
	}
	n.calls[userID] = ev
	n.mu.Unlock()
	if err := n.in.CreateP2PCall(userID); err != nil {
		n.forget(userID)
		return nil, err
	}
	m := ntg.VoiceMedia()
	if err := n.in.SetStreamSources(userID, ntg.Capture, m); err != nil {
		_ = n.close(userID) // the open's error is the one to report
		return nil, err
	}
	if err := n.in.SetStreamSources(userID, ntg.Playback, m); err != nil {
		_ = n.close(userID) // the open's error is the one to report
		return nil, err
	}
	return &ntgMedia{n: n, user: userID}, nil
}

func (n *NTgCalls) forget(userID int64) {
	n.mu.Lock()
	delete(n.calls, userID)
	n.mu.Unlock()
}

func (n *NTgCalls) close(userID int64) error {
	n.forget(userID)
	return n.in.Stop(userID)
}

// Close ends every call and frees the instance.
func (n *NTgCalls) Close() {
	n.in.Close()
}

type ntgMedia struct {
	n    *NTgCalls
	user int64
	once sync.Once
	buf  []byte
}

func (m *ntgMedia) Connect(r td.Ready, outgoing bool) error {
	if err := m.n.in.SkipExchange(m.user, r.Key, outgoing); err != nil {
		return err
	}
	servers := make([]ntg.Server, len(r.Servers))
	for i, s := range r.Servers {
		servers[i] = ntg.Server{ID: uint64(s.ID), IPv4: s.IPv4, IPv6: s.IPv6, Port: s.Port, Username: s.Username, Password: s.Password, //nolint:gosec // ids are positive
			TURN: s.TURN, STUN: s.STUN, TCP: s.TCP, PeerTag: s.PeerTag}
	}
	return m.n.in.ConnectP2P(m.user, servers, r.Protocol.LibraryVersions, r.AllowP2P, r.CustomParams)
}

func (m *ntgMedia) Signal(data []byte) error { return m.n.in.SendSignalingData(m.user, data) }

func (m *ntgMedia) Send(frame []int16) error {
	if cap(m.buf) < 2*len(frame) {
		m.buf = make([]byte, 2*len(frame))
	}
	b := m.buf[:2*len(frame)]
	for i, s := range frame {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(s)) //nolint:gosec // PCM bits
	}
	return m.n.in.SendExternalFrame(m.user, ntg.Microphone, b, ntg.FrameData{TimestampMs: time.Now().UnixMilli()})
}

func (m *ntgMedia) Close() error {
	var err error
	m.once.Do(func() { err = m.n.close(m.user) })
	return err
}

// samples reads 16-bit little-endian PCM.
func samples(b []byte) []int16 {
	out := make([]int16, len(b)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(b[2*i:])) //nolint:gosec // PCM bits
	}
	return out
}
