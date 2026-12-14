package td

import (
	"fmt"
	"sync"

	"github.com/ebitengine/purego"
)

// Lib is TDLib's JSON interface (td_json_client.h). Load gives the real one;
// tests give a fake.
type Lib interface {
	// CreateClientID returns a new client's id.
	CreateClientID() int32
	// Send sends a request to a client; TDLib copies it.
	Send(client int32, request string)
	// Receive waits up to timeout seconds for an answer or update of any
	// client and returns it, or "" when there is none.
	Receive(timeout float64) string
	// Execute runs one of the few requests that may run synchronously.
	Execute(request string) string
}

// library is TDLib loaded with purego.
type library struct {
	create  func() int32
	send    func(int32, string)
	receive func(float64) string
	execute func(string) string
}

func (l *library) CreateClientID() int32         { return l.create() }
func (l *library) Send(client int32, req string) { l.send(client, req) }
func (l *library) Receive(timeout float64) string {
	return l.receive(timeout)
}
func (l *library) Execute(req string) string { return l.execute(req) }

var (
	loadMu sync.Mutex
	loaded = map[string]*library{}
)

// Load loads TDLib's JSON library from path (libs.Find gives it). Loading
// the same path again returns the same library.
func Load(path string) (Lib, error) {
	loadMu.Lock()
	defer loadMu.Unlock()
	if l, ok := loaded[path]; ok {
		return l, nil
	}
	h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("td: load %s: %w", path, err)
	}
	l := &library{}
	for name, fn := range map[string]any{
		"td_create_client_id": &l.create,
		"td_send":             &l.send,
		"td_receive":          &l.receive,
		"td_execute":          &l.execute,
	} {
		sym, err := purego.Dlsym(h, name)
		if err != nil {
			return nil, fmt.Errorf("td: %s in %s: %w", name, path, err)
		}
		purego.RegisterFunc(fn, sym)
	}
	loaded[path] = l
	return l, nil
}
