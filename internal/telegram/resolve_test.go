package telegram

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// slowClient holds the first Resolve until release is closed.
type slowClient struct {
	*fakeClient
	release chan struct{}
	held    atomic.Bool
}

func (c *slowClient) Resolve(ctx context.Context, p Peer) (int64, error) {
	if !c.held.Swap(true) {
		<-c.release
		return 0, context.Canceled
	}
	return c.fakeClient.Resolve(ctx, p)
}

// slowService is a service over a gateway whose first Resolve waits.
func slowService(t *testing.T) (*Service, *slowClient) {
	t.Helper()
	c := &slowClient{fakeClient: &fakeClient{account: wispUser}, release: make(chan struct{})}
	a := &assistants{}
	s := NewService(ServiceConfig{Assistants: a})
	s.gateway = NewGateway(GatewayConfig{Client: c, Assistants: a})
	a.g = s.gateway
	return s, c
}

// A resolve that ends after a reload has replaced its gateway says nothing of
// the new one.
func TestResolveOfAReplacedGateway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := slowService(t)
		g := s.gateway
		defer g.Close()
		go s.resolve(t.Context())
		synctest.Wait()
		s.mu.Lock()
		s.gateway = NewGateway(GatewayConfig{Client: c, Assistants: s.cfg.Assistants})
		s.mu.Unlock()
		close(c.release)
		synctest.Wait()
		if s.resolved != nil || s.problems != nil {
			t.Errorf("resolved %v, problems %q, want neither", s.resolved, s.problems)
		}
	})
}

// A resolve waiting for another gives up with its context: a shutdown that
// comes while a setup change waits must not hang until TDLib answers.
func TestResolveStopsWaiting(t *testing.T) {
	s, c := slowService(t)
	defer s.gateway.Close()
	first := resolving(t.Context(), s)
	for !c.held.Load() {
		time.Sleep(time.Millisecond)
	}
	ctx, stop := context.WithCancel(t.Context())
	second := resolving(ctx, s)
	time.Sleep(100 * time.Millisecond) // for it to wait
	stop()
	select {
	case <-second:
	case <-time.After(waitLimit):
		t.Error("the waiting resolve did not end with its context")
	}
	close(c.release)
	<-first
	<-second
}

// resolving runs s.resolve; the channel is closed when it has returned.
func resolving(ctx context.Context, s *Service) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.resolve(ctx)
	}()
	return done
}

// Of two resolves of one gateway the later one's finding stays, also when the
// earlier one is the slower.
func TestResolveTwiceAtOnce(t *testing.T) {
	s, c := slowService(t)
	defer s.gateway.Close()
	first := resolving(t.Context(), s)
	for !c.held.Load() {
		time.Sleep(time.Millisecond)
	}
	second := resolving(t.Context(), s)
	select { // it ends here unless it waits for the first
	case <-second:
	case <-time.After(100 * time.Millisecond):
	}
	close(c.release)
	<-first
	<-second
	if len(s.resolved) != 1 || s.problems != nil || !s.gateway.Knows("me") {
		t.Errorf("resolved %v, problems %q, want the operator found", s.resolved, s.problems)
	}
}
