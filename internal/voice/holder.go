package voice

import (
	"context"
	"sync"
)

// Holder keeps the current Service, rebuilt when the voice settings or a
// secret change. A nil *Holder holds nothing.
type Holder struct {
	mu    sync.RWMutex
	s     *Service
	build func(ctx context.Context) (*Service, error)
}

// NewHolder returns a Holder whose Reload calls build.
func NewHolder(build func(ctx context.Context) (*Service, error)) *Holder {
	return &Holder{build: build}
}

// Get returns the current Service, nil before the first Reload or when h
// is nil.
func (h *Holder) Get() *Service {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.s
}

// Reload builds a new Service and makes it current; on error the old one
// stays.
func (h *Holder) Reload(ctx context.Context) error {
	s, err := h.build(ctx)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.s = s
	h.mu.Unlock()
	return nil
}
