package td

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

// recorder answers every request with ok, or with answers[@type].
func recorder(answers map[string]map[string]any) *fake {
	var mu sync.Mutex
	return newFake(func(req map[string]any) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		if a, ok := answers[req["@type"].(string)]; ok {
			out := map[string]any{}
			for k, v := range a {
				out[k] = v
			}
			return out
		}
		return map[string]any{"@type": "ok"}
	})
}

func last(t *testing.T, f *fake, typ string) map[string]any {
	t.Helper()
	r := f.requests()
	for i := len(r) - 1; i >= 0; i-- {
		if r[i]["@type"] == typ {
			return r[i]
		}
	}
	t.Fatalf("no %s in %v", typ, r)
	return nil
}

func TestAuthState(t *testing.T) {
	u := Update{Type: "updateAuthorizationState", Raw: json.RawMessage(`{"@type":"updateAuthorizationState","authorization_state":{"@type":"authorizationStateWaitPassword","password_hint":"cat"}}`)}
	s, ok := AuthStateOf(u)
	if !ok || s.Type != AuthWaitPassword || !strings.Contains(string(s.Raw), "cat") {
		t.Fatalf("%+v %v", s, ok)
	}
	if _, ok := AuthStateOf(Update{Type: "updateOption"}); ok {
		t.Error("an option update read as an auth state")
	}
}

func TestAuthRequests(t *testing.T) {
	f := recorder(nil)
	c := start(t, f)
	ctx := t.Context()
	err := c.SetParameters(ctx, Parameters{Directory: "/data/telegram", EncryptionKey: []byte{1, 2, 3}, APIID: 42, APIHash: "h", ChatInfoDatabase: true})
	if err != nil {
		t.Fatal(err)
	}
	p := last(t, f, "setTdlibParameters")
	if p["database_directory"] != "/data/telegram" || p["files_directory"] != "/data/telegram/files" ||
		p["database_encryption_key"] != "AQID" || p["api_id"] != float64(42) || p["system_language_code"] != "en" ||
		p["use_chat_info_database"] != true {
		t.Errorf("parameters = %v", p)
	}
	for _, step := range []func() error{
		func() error { return c.SetPhone(ctx, "+100") },
		func() error { return c.CheckCode(ctx, "12345") },
		func() error { return c.CheckPassword(ctx, "pw") },
		func() error { return c.SetEmail(ctx, "a@b.c") },
		func() error { return c.CheckEmailCode(ctx, "777") },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if last(t, f, "setAuthenticationPhoneNumber")["phone_number"] != "+100" || last(t, f, "checkAuthenticationCode")["code"] != "12345" ||
		last(t, f, "checkAuthenticationPassword")["password"] != "pw" || last(t, f, "setAuthenticationEmailAddress")["email_address"] != "a@b.c" {
		t.Error("auth requests")
	}
	code := last(t, f, "checkAuthenticationEmailCode")["code"].(map[string]any)
	if code["@type"] != "emailAddressAuthenticationCode" || code["code"] != "777" {
		t.Errorf("email code = %v", code)
	}
}

func TestMessages(t *testing.T) {
	f := recorder(map[string]map[string]any{"sendMessage": {"@type": "message", "id": 5, "chat_id": 9}})
	c := start(t, f)
	m, err := c.SendText(t.Context(), 9, Plain("hi"))
	if err != nil || m.ID != 5 || m.ChatID != 9 {
		t.Fatalf("%+v %v", m, err)
	}
	text := last(t, f, "sendMessage")["input_message_content"].(map[string]any)["text"].(map[string]any)
	if text["@type"] != "formattedText" || text["text"] != "hi" || text["entities"] == nil {
		t.Errorf("text = %v", text)
	}
	if _, err := c.SendVoiceNote(t.Context(), 9, VoiceNote{Path: "/x.ogg", Duration: 3, Waveform: []byte{0xff, 0}}); err != nil {
		t.Fatal(err)
	}
	v := last(t, f, "sendMessage")["input_message_content"].(map[string]any)
	if v["@type"] != "inputMessageVoiceNote" || v["duration"] != float64(3) || v["waveform"] != "/wA=" ||
		v["voice_note"].(map[string]any)["path"] != "/x.ogg" {
		t.Errorf("voice note = %v", v)
	}
}

func TestDownloadFile(t *testing.T) {
	f := recorder(map[string]map[string]any{"downloadFile": {"@type": "file", "id": 3, "size": 10, "local": map[string]any{"path": "/f", "is_downloading_completed": true}}})
	c := start(t, f)
	file, err := c.DownloadFile(t.Context(), 3)
	if err != nil || file.Local.Path != "/f" || !file.Local.Downloaded {
		t.Fatalf("%+v %v", file, err)
	}
	if r := last(t, f, "downloadFile"); r["synchronous"] != true || r["file_id"] != float64(3) {
		t.Errorf("request = %v", r)
	}
}

func TestCallRequests(t *testing.T) {
	f := recorder(map[string]map[string]any{"createCall": {"@type": "callId", "id": 77}})
	c := start(t, f)
	p := CallProtocol{UDPP2P: true, UDPReflector: true, MinLayer: 65, MaxLayer: 92, LibraryVersions: []string{"11.0.0"}}
	id, err := c.CreateCall(t.Context(), 1000, p, false)
	if err != nil || id != 77 {
		t.Fatalf("%d %v", id, err)
	}
	proto := last(t, f, "createCall")["protocol"].(map[string]any)
	if proto["@type"] != "callProtocol" || proto["min_layer"] != float64(65) || proto["max_layer"] != float64(92) ||
		proto["udp_p2p"] != true || len(proto["library_versions"].([]any)) != 1 {
		t.Errorf("protocol = %v", proto)
	}
	if err := c.SendCallSignalingData(t.Context(), 77, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	if d := last(t, f, "sendCallSignalingData"); d["data"] != "AQID" || d["call_id"] != float64(77) {
		t.Errorf("signalling = %v", d)
	}
	if err := c.DiscardCall(t.Context(), 77, Discard{Duration: 12, ConnectionID: 5}); err != nil {
		t.Fatal(err)
	}
	if d := last(t, f, "discardCall"); d["duration"] != float64(12) || d["connection_id"] != "5" || d["is_disconnected"] != false {
		t.Errorf("discard = %v", d)
	}
	b, _ := json.Marshal(CallProtocol{})
	if string(b) != `{"@type":"callProtocol","udp_p2p":false,"udp_reflector":false,"min_layer":0,"max_layer":0,"library_versions":[]}` {
		t.Errorf("empty protocol = %s", b)
	}
}

func TestCallUpdates(t *testing.T) {
	call, ok := CallOf(Update{Type: "updateCall", Raw: json.RawMessage(`{"@type":"updateCall","call":{"@type":"call","id":4,"user_id":1000,"is_outgoing":true,"state":{"@type":"callStatePending","is_created":true}}}`)})
	if !ok || call.ID != 4 || call.UserID != 1000 || !call.Outgoing || call.StateType() != CallPending {
		t.Fatalf("%+v %v", call, ok)
	}
	s, ok := CallSignalOf(Update{Type: "updateNewCallSignalingData", Raw: json.RawMessage(`{"@type":"updateNewCallSignalingData","call_id":4,"data":"AQID"}`)})
	if !ok || s.CallID != 4 || string(s.Data) != "\x01\x02\x03" {
		t.Fatalf("%+v %v", s, ok)
	}
}

func TestReadyOf(t *testing.T) {
	state := json.RawMessage(`{
		"@type": "callStateReady",
		"protocol": {"@type": "callProtocol", "udp_p2p": true, "udp_reflector": true, "min_layer": 65, "max_layer": 92, "library_versions": ["11.0.0", "13.0.0"]},
		"servers": [
			{"@type": "callServer", "id": "1001", "ip_address": "149.154.167.51", "ipv6_address": "2001:b28:f23d:f001::d", "port": 532,
			 "type": {"@type": "callServerTypeTelegramReflector", "peer_tag": "AAECAw==", "is_tcp": true}},
			{"@type": "callServer", "id": "1002", "ip_address": "91.108.9.1", "ipv6_address": "", "port": 3478,
			 "type": {"@type": "callServerTypeWebrtc", "username": "u", "password": "p", "supports_turn": true, "supports_stun": true}},
			{"@type": "callServer", "id": "1003", "ip_address": "1.2.3.4", "ipv6_address": "", "port": 70000,
			 "type": {"@type": "callServerTypeWebrtc", "username": "", "password": "", "supports_turn": false, "supports_stun": true}},
			{"@type": "callServer", "id": "1004", "ip_address": "1.2.3.4", "ipv6_address": "", "port": 1, "type": {"@type": "callServerTypeFuture"}}
		],
		"config": "{}", "encryption_key": "AQID", "emojis": ["😀", "🐱"], "allow_p2p": true, "is_group_call_supported": false, "custom_parameters": ""
	}`)
	r, err := ReadyOf(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Servers) != 2 || string(r.Key) != "\x01\x02\x03" || !r.AllowP2P || r.CustomParams != "" ||
		strings.Join(r.Emojis, "") != "😀🐱" || strings.Join(r.Protocol.LibraryVersions, ",") != "11.0.0,13.0.0" {
		t.Fatalf("ready = %+v", r)
	}
	a, b := r.Servers[0], r.Servers[1]
	if a.ID != 1001 || a.IPv4 != "149.154.167.51" || a.IPv6 != "2001:b28:f23d:f001::d" || a.Port != 532 ||
		!a.TURN || a.STUN || !a.TCP || string(a.PeerTag) != "\x00\x01\x02\x03" || a.Username != "" {
		t.Errorf("reflector = %+v", a)
	}
	if b.ID != 1002 || b.Port != 3478 || !b.TURN || !b.STUN || b.TCP || b.Username != "u" || b.Password != "p" || len(b.PeerTag) != 0 {
		t.Errorf("webrtc = %+v", b)
	}
	noKey := json.RawMessage(strings.Replace(string(state), `"encryption_key": "AQID"`, `"encryption_key": ""`, 1))
	if _, err := ReadyOf(noKey); err == nil {
		t.Error("a ready state without a key was accepted")
	}
	if _, err := ReadyOf(json.RawMessage(`{"@type":"callStatePending"}`)); err == nil {
		t.Error("a pending state read as ready")
	}
}

func TestParseMarkdown(t *testing.T) {
	f := newFake(nil)
	if _, err := ParseMarkdown(f, "*bold*"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	req := f.executed[len(f.executed)-1]
	f.mu.Unlock()
	if !strings.Contains(req, `"parseTextEntities"`) || !strings.Contains(req, `"version":2`) {
		t.Errorf("request = %s", req)
	}
}
