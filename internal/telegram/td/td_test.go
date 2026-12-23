package td

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fake is a TDLib that answers requests with handle (nil: no answer) and
// lets tests push updates.
type fake struct {
	mu       sync.Mutex
	sent     []map[string]any
	executed []string
	handle   func(req map[string]any) map[string]any
	out      chan string
}

func newFake(handle func(map[string]any) map[string]any) *fake {
	return &fake{handle: handle, out: make(chan string, 1024)}
}

func (f *fake) CreateClientID() int32 { return 7 }

func (f *fake) Send(client int32, request string) {
	var req map[string]any
	if err := json.Unmarshal([]byte(request), &req); err != nil {
		panic(err)
	}
	f.mu.Lock()
	f.sent = append(f.sent, req)
	h := f.handle
	f.mu.Unlock()
	var res map[string]any
	if req["@type"] == "getOption" {
		res = map[string]any{"@type": "optionValueString", "value": "1.8.61"}
	} else if req["@type"] == "close" {
		f.update(map[string]any{"@type": "updateAuthorizationState", "authorization_state": map[string]any{"@type": "authorizationStateClosed"}})
		return
	} else if h != nil {
		res = h(req)
	}
	if res == nil {
		return
	}
	res["@extra"] = req["@extra"]
	res["@client_id"] = client
	b, _ := json.Marshal(res)
	f.out <- string(b)
}

func (f *fake) update(u map[string]any) {
	u["@client_id"] = 7
	b, _ := json.Marshal(u)
	f.out <- string(b)
}

func (f *fake) Receive(timeout float64) string {
	select {
	case s := <-f.out:
		return s
	case <-time.After(time.Duration(timeout * float64(time.Second) / 20)):
		return ""
	}
}

func (f *fake) Execute(request string) string {
	f.mu.Lock()
	f.executed = append(f.executed, request)
	f.mu.Unlock()
	if strings.Contains(request, "getTextEntities") {
		return `{"@type":"textEntities","entities":[{"@type":"textEntity","offset":0,"length":9}]}`
	}
	if strings.Contains(request, "bad") {
		return `{"@type":"error","code":400,"message":"Bad request"}`
	}
	return `{"@type":"ok"}`
}

func (f *fake) requests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.sent...)
}

func start(t *testing.T, f *fake) *Client {
	t.Helper()
	c, err := Start(f, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Close(ctx)
	})
	return c
}

func TestStart(t *testing.T) {
	f := newFake(nil)
	c := start(t, f)
	f.mu.Lock()
	first := f.executed[0]
	f.mu.Unlock()
	if first != `{"@type":"setLogVerbosityLevel","new_verbosity_level":1}` {
		t.Errorf("first execute = %s", first)
	}
	// The first request wakes TDLib up.
	deadline := time.Now().Add(2 * time.Second)
	for len(f.requests()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if r := f.requests(); len(r) == 0 || r[0]["@type"] != "getOption" {
		t.Errorf("requests = %v", r)
	}
	_ = c
}

func TestCallRoutesAnswers(t *testing.T) {
	f := newFake(func(req map[string]any) map[string]any {
		return map[string]any{"@type": "user", "id": req["user_id"]}
	})
	c := start(t, f)
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, err := c.Call(t.Context(), map[string]any{"@type": "getUser", "user_id": i})
			if err != nil {
				t.Error(err)
				return
			}
			var u struct{ ID int }
			_ = json.Unmarshal(raw, &u)
			if u.ID != i {
				t.Errorf("answer for %d went to %d", u.ID, i)
			}
		}()
	}
	wg.Wait()
	for _, r := range f.requests() {
		if _, ok := r["@extra"]; !ok {
			t.Errorf("request without @extra: %v", r)
		}
	}
}

func TestCallError(t *testing.T) {
	f := newFake(func(map[string]any) map[string]any {
		return map[string]any{"@type": "error", "code": 400, "message": "PHONE_NUMBER_INVALID"}
	})
	c := start(t, f)
	_, err := c.Call(t.Context(), json.RawMessage(`{"@type":"setAuthenticationPhoneNumber","phone_number":"x"}`))
	var e *Error
	if !errors.As(err, &e) || e.Code != 400 || e.Message != "PHONE_NUMBER_INVALID" {
		t.Fatalf("err = %v", err)
	}
}

func TestCallContext(t *testing.T) {
	f := newFake(nil) // never answers
	c := start(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Call(ctx, map[string]any{"@type": "getMe"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	c.mu.Lock()
	n := len(c.pending)
	c.mu.Unlock()
	if n != 0 {
		t.Errorf("%d calls left pending", n)
	}
}

func TestBadRequest(t *testing.T) {
	c := start(t, newFake(nil))
	if _, err := c.Call(t.Context(), "[1]"); err == nil {
		t.Error("a non-object request was sent")
	}
}

func TestUpdates(t *testing.T) {
	f := newFake(nil)
	c := start(t, f)
	// More updates than anyone reads at once: they wait in order.
	for i := range 300 {
		f.update(map[string]any{"@type": "updateOption", "name": "n", "i": i})
	}
	f.update(map[string]any{"@type": "updateNewMessage", "@client_id": 7})
	// Another client's updates are not ours.
	f.out <- `{"@type":"updateOption","@client_id":8}`
	// An answer nobody waits for (late) is dropped, not an update.
	f.out <- `{"@type":"ok","@extra":12345,"@client_id":7}`
	for i := range 300 {
		u := <-c.Updates()
		var v struct{ I int }
		_ = json.Unmarshal(u.Raw, &v)
		if u.Type != "updateOption" || v.I != i {
			t.Fatalf("update %d = %s %s", i, u.Type, u.Raw)
		}
	}
	if u := <-c.Updates(); u.Type != "updateNewMessage" {
		t.Fatalf("update = %s", u.Raw)
	}
	select {
	case u := <-c.Updates():
		t.Fatalf("unexpected update %s", u.Raw)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestClose(t *testing.T) {
	f := newFake(nil)
	c, err := Start(f, Options{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := c.Call(context.Background(), map[string]any{"@type": "getMe"})
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Errorf("pending call: %v", err)
	}
	if _, err := c.Call(t.Context(), map[string]any{"@type": "getMe"}); !errors.Is(err, ErrClosed) {
		t.Errorf("call after close: %v", err)
	}
	// The updates channel closes after the last update.
	for range c.Updates() {
	}
	if err := c.Close(t.Context()); err != nil {
		t.Errorf("second close: %v", err)
	}
}

func TestExecute(t *testing.T) {
	f := newFake(nil)
	raw, err := Execute(f, map[string]any{"@type": "getTextEntities", "text": "@telegram"})
	if err != nil || !strings.Contains(string(raw), "textEntities") {
		t.Fatalf("%s %v", raw, err)
	}
	var e *Error
	if _, err := Execute(f, `{"@type":"bad"}`); !errors.As(err, &e) || e.Code != 400 {
		t.Fatalf("err = %v", err)
	}
}

func TestWithExtra(t *testing.T) {
	for in, want := range map[string]string{
		`{"@type":"getMe"}`: `{"@extra":5,"@type":"getMe"}`,
		`{ }`:               `{"@extra":5}`,
		`{}`:                `{"@extra":5}`,
	} {
		if got := string(withExtra([]byte(in), 5)); got != want {
			t.Errorf("%s → %s, want %s", in, got, want)
		}
	}
}

func TestInt64(t *testing.T) {
	var v struct {
		A Int64 `json:"a"`
		B Int64 `json:"b"`
		C Int64 `json:"c"`
	}
	if err := json.Unmarshal([]byte(`{"a":"-9223372036854775808","b":42,"c":null}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.A != -9223372036854775808 || v.B != 42 || v.C != 0 {
		t.Errorf("v = %+v", v)
	}
	b, _ := json.Marshal(struct{ X Int64 }{9007199254740993})
	if string(b) != `{"X":"9007199254740993"}` {
		t.Errorf("marshal = %s", b)
	}
	if err := json.Unmarshal([]byte(`{"a":"x"}`), &v); err == nil {
		t.Error("a bad int64 was read")
	}
}

func TestBytes(t *testing.T) {
	// TDLib's bytes are standard base64, as encoding/json writes []byte.
	var v struct {
		Key []byte `json:"encryption_key"`
	}
	if err := json.Unmarshal([]byte(`{"encryption_key":"AAECA/8="}`), &v); err != nil {
		t.Fatal(err)
	}
	if string(v.Key) != "\x00\x01\x02\x03\xff" {
		t.Errorf("key = %v", v.Key)
	}
}

func TestOneRealClient(t *testing.T) {
	// A loaded library that never answers: Start must refuse a second client.
	l := &library{
		create:  func() int32 { return 1 },
		send:    func(int32, string) {},
		receive: func(float64) string { time.Sleep(5 * time.Millisecond); return "" },
		execute: func(string) string { return `{"@type":"ok"}` },
	}
	c, err := Start(l, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Start(l, Options{}); !errors.Is(err, ErrRunning) {
		t.Errorf("second client: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_ = c.Close(ctx)
	c2, err := Start(l, Options{})
	if err != nil {
		t.Fatalf("after close: %v", err)
	}
	ctx2, cancel2 := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel2()
	_ = c2.Close(ctx2)
}

// A request made after the client closed never left: the gateway may say so.
func TestCallAfterClose(t *testing.T) {
	c, err := Start(newFake(nil), Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_ = c.Close(ctx) // the fake never says it closed
	if _, err := c.Call(t.Context(), map[string]any{"@type": "getMe"}); !errors.Is(err, ErrNotSent) {
		t.Errorf("after close: %v", err)
	}
}
