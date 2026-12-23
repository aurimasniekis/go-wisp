package telegram

import (
	"context"
	"testing"
	"time"
)

// Without the account's id nothing that waits can be read again: it is asked
// for until known, and kept while TDLib closes.
func TestAccountKnown(t *testing.T) {
	old := meRetry
	meRetry = 10 * time.Millisecond
	t.Cleanup(func() { meRetry = old })
	lib := newFakeTD()
	lib.noMe = 2
	ready := make(chan struct{}, 4)
	s, err := OpenSession(t.Context(), SessionConfig{Lib: lib, Dir: t.TempDir(), Key: []byte("0123456789abcdef0123456789abcdef"),
		Settings: Settings{APIID: 99}, APIHash: "hash", Version: "test", OnReady: func(context.Context) { ready <- struct{}{} }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	client := s.Client()
	eventually(t, "the login to start", func() bool { return s.Status().State == StatePhone })
	lib.auth(1, "authorizationStateReady", nil)
	<-ready // ready, with the account not known yet
	select {
	case <-ready:
	case <-time.After(waitLimit):
		t.Fatal("the account is not asked for again")
	}
	if id := client.Account(); id != 42 {
		t.Fatalf("account %d", id)
	}
	lib.auth(1, "authorizationStateClosing", nil)
	eventually(t, "closing", func() bool { return s.Status().State == StateClosed })
	if id := client.Account(); id != 42 {
		t.Errorf("account %d while closing", id)
	}
}
