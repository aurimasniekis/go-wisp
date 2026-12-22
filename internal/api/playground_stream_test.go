package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/playground"
)

// The stream says first which log it serves, so that a page sees a restart.
func TestPlaygroundStreamNamesItsLog(t *testing.T) {
	m := playground.New(playground.Config{})
	t.Cleanup(func() { _ = m.Close() })
	c := newServerWith(t, func(d *api.Deps) { d.Playground = m })
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, c.srv.URL+api.Prefix+"/playground/me/events", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("stream: %d", res.StatusCode)
	}
	evs := make(chan sseEvent, 4)
	go readEvents(t, res.Body, evs)
	select {
	case ev := <-evs:
		var got struct{ Start int64 }
		if err := json.Unmarshal([]byte(ev.data), &got); ev.name != "log" || err != nil || got.Start != m.Since("me") {
			t.Fatalf("first event: %s %s", ev.name, ev.data)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no event")
	}
}
