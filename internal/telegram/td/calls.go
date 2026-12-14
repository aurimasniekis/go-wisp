package td

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Private calls. TDLib does the key exchange (createCall / acceptCall) and,
// when the call is ready, hands over the key, servers and protocol for the
// media library (NTgCalls) to connect with; signalling between the two goes
// through sendCallSignalingData and updateNewCallSignalingData.

// CallProtocol is callProtocol: what the media library speaks
// (ntg.Protocol gives it).
type CallProtocol struct {
	UDPP2P          bool     `json:"udp_p2p"`
	UDPReflector    bool     `json:"udp_reflector"`
	MinLayer        int32    `json:"min_layer"`
	MaxLayer        int32    `json:"max_layer"`
	LibraryVersions []string `json:"library_versions"`
}

// MarshalJSON adds "@type".
func (p CallProtocol) MarshalJSON() ([]byte, error) {
	type plain CallProtocol
	v := p.LibraryVersions
	if v == nil {
		v = []string{}
	}
	return json.Marshal(struct {
		Type string `json:"@type"`
		plain
		LibraryVersions []string `json:"library_versions"`
	}{"callProtocol", plain(p), v})
}

// CreateCall calls a user and returns the call's id.
func (c *Client) CreateCall(ctx context.Context, userID int64, p CallProtocol, video bool) (int32, error) {
	var id struct {
		ID int32 `json:"id"`
	}
	err := c.do(ctx, map[string]any{"@type": "createCall", "user_id": userID, "protocol": p, "is_video": video}, &id)
	return id.ID, err
}

// AcceptCall picks up an incoming call.
func (c *Client) AcceptCall(ctx context.Context, callID int32, p CallProtocol) error {
	return c.do(ctx, map[string]any{"@type": "acceptCall", "call_id": callID, "protocol": p}, nil)
}

// Discard is how a call ended, for DiscardCall.
type Discard struct {
	Disconnected bool // the connection failed, rather than a hang-up
	Duration     int  // seconds in the call
	Video        bool
	ConnectionID int64
}

// DiscardCall hangs up or declines.
func (c *Client) DiscardCall(ctx context.Context, callID int32, d Discard) error {
	return c.do(ctx, map[string]any{
		"@type": "discardCall", "call_id": callID, "is_disconnected": d.Disconnected, "invite_link": "",
		"duration": d.Duration, "is_video": d.Video, "connection_id": Int64(d.ConnectionID),
	}, nil)
}

// SendCallSignalingData passes the media library's signalling to the peer.
func (c *Client) SendCallSignalingData(ctx context.Context, callID int32, data []byte) error {
	return c.do(ctx, map[string]any{"@type": "sendCallSignalingData", "call_id": callID, "data": data}, nil)
}

// Call is TDLib's call (updateCall).
type Call struct {
	ID       int32           `json:"id"`
	UserID   int64           `json:"user_id"`
	Outgoing bool            `json:"is_outgoing"`
	Video    bool            `json:"is_video"`
	State    json.RawMessage `json:"state"`
}

// StateType is the call state's type, such as callStateReady.
func (c Call) StateType() string {
	var head struct {
		Type string `json:"@type"`
	}
	_ = json.Unmarshal(c.State, &head)
	return head.Type
}

// Call states.
const (
	CallPending         = "callStatePending"
	CallExchangingKeys  = "callStateExchangingKeys"
	CallReady           = "callStateReady"
	CallHangingUp       = "callStateHangingUp"
	CallDiscarded       = "callStateDiscarded"
	CallError           = "callStateError"
	callServerReflector = "callServerTypeTelegramReflector"
	callServerWebrtc    = "callServerTypeWebrtc"
)

// CallOf reads updateCall; false for other updates.
func CallOf(u Update) (Call, bool) {
	if u.Type != "updateCall" {
		return Call{}, false
	}
	var v struct {
		Call Call `json:"call"`
	}
	if json.Unmarshal(u.Raw, &v) != nil {
		return Call{}, false
	}
	return v.Call, true
}

// CallSignal is updateNewCallSignalingData: the peer's signalling for the
// media library.
type CallSignal struct {
	CallID int32  `json:"call_id"`
	Data   []byte `json:"data"`
}

// CallSignalOf reads updateNewCallSignalingData; false for other updates.
func CallSignalOf(u Update) (CallSignal, bool) {
	if u.Type != "updateNewCallSignalingData" {
		return CallSignal{}, false
	}
	var s CallSignal
	if json.Unmarshal(u.Raw, &s) != nil {
		return CallSignal{}, false
	}
	return s, true
}

// CallServer is a relay for the call: a Telegram reflector (PeerTag, TCP)
// or a WebRTC STUN/TURN server (Username, Password, STUN, TURN). Reflectors
// are TURN-like, so TURN is true for them.
type CallServer struct {
	ID       int64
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

// Ready is what the media library needs from callStateReady.
type Ready struct {
	Protocol      CallProtocol
	Servers       []CallServer
	Key           []byte
	Emojis        []string
	AllowP2P      bool
	CustomParams  string
	GroupCallable bool
}

// ReadyOf reads a callStateReady. Servers of types it does not know, or
// with a port out of range, are left out; a state without a key or a
// usable server is an error.
func ReadyOf(state json.RawMessage) (Ready, error) {
	var s struct {
		Type     string       `json:"@type"`
		Protocol CallProtocol `json:"protocol"`
		Servers  []struct {
			ID   Int64  `json:"id"`
			IPv4 string `json:"ip_address"`
			IPv6 string `json:"ipv6_address"`
			Port int64  `json:"port"`
			Type struct {
				Type     string `json:"@type"`
				PeerTag  []byte `json:"peer_tag"`
				TCP      bool   `json:"is_tcp"`
				Username string `json:"username"`
				Password string `json:"password"`
				TURN     bool   `json:"supports_turn"`
				STUN     bool   `json:"supports_stun"`
			} `json:"type"`
		} `json:"servers"`
		Key           []byte   `json:"encryption_key"`
		Emojis        []string `json:"emojis"`
		AllowP2P      bool     `json:"allow_p2p"`
		GroupCallable bool     `json:"is_group_call_supported"`
		Custom        string   `json:"custom_parameters"`
	}
	if err := json.Unmarshal(state, &s); err != nil {
		return Ready{}, err
	}
	if s.Type != CallReady {
		return Ready{}, errors.New("td: not callStateReady: " + s.Type)
	}
	r := Ready{
		Protocol: s.Protocol, Key: s.Key, Emojis: s.Emojis, AllowP2P: s.AllowP2P,
		CustomParams: strings.TrimSpace(s.Custom), GroupCallable: s.GroupCallable,
	}
	for _, v := range s.Servers {
		if v.Port <= 0 || v.Port > 65535 {
			continue
		}
		cs := CallServer{ID: int64(v.ID), IPv4: v.IPv4, IPv6: v.IPv6, Port: uint16(v.Port)}
		switch v.Type.Type {
		case callServerReflector:
			cs.TURN, cs.TCP, cs.PeerTag = true, v.Type.TCP, v.Type.PeerTag
		case callServerWebrtc:
			cs.Username, cs.Password, cs.TURN, cs.STUN = v.Type.Username, v.Type.Password, v.Type.TURN, v.Type.STUN
		default:
			continue
		}
		r.Servers = append(r.Servers, cs)
	}
	switch {
	case len(r.Key) == 0:
		return Ready{}, errors.New("td: callStateReady without an encryption key")
	case len(r.Servers) == 0:
		return Ready{}, errors.New("td: callStateReady without usable servers")
	}
	return r, nil
}
