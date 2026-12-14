package voice

import (
	"errors"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/speech"
)

// States of a side.
const (
	// StateOff: not configured.
	StateOff = "off"
	// StateUnavailable: configured, but the provider or its key is missing.
	StateUnavailable = "unavailable"
	StateOK          = "ok"
	// StateDegraded: working on the fallback provider.
	StateDegraded = "degraded"
	StateDown     = "down"
)

// downAfter temporary failures in a row put a side down; a fatal one does
// at once.
const downAfter = 3

// retryAfter is how long a down side refuses work before a real request
// may try it again.
const retryAfter = time.Minute

// Side is the health of text to speech or speech to text.
type Side struct {
	State    string    `json:"state"`
	Provider string    `json:"provider,omitempty"`
	Since    time.Time `json:"since"`
	// Error is the last failure, or why the side is off or unavailable.
	Error string `json:"error,omitempty"`
	// Failures counts failures in a row.
	Failures int `json:"failures,omitempty"`
}

// Change is a side changing state.
type Change struct {
	Side string // "tts" or "stt"
	From string
	To   Side
}

type side struct {
	name     string
	mu       sync.Mutex
	s        Side
	now      func() time.Time
	onChange func(Change)
}

func newSide(name, state, provider, reason string, now func() time.Time, onChange func(Change)) *side {
	return &side{name: name, now: now, onChange: onChange, s: Side{State: state, Provider: provider, Since: now(), Error: reason}}
}

func (h *side) get() Side {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.s
}

// usable says whether to try the side: working, or down long enough to
// try again.
func (h *side) usable() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch h.s.State {
	case StateOK, StateDegraded:
		return true
	case StateDown:
		return h.now().Sub(h.s.Since) >= retryAfter
	}
	return false
}

func (h *side) set(state, provider, errText string, failures int) {
	h.mu.Lock()
	from := h.s.State
	if from != state || h.s.Provider != provider {
		h.s.Since = h.now()
	}
	h.s.State, h.s.Provider, h.s.Error, h.s.Failures = state, provider, errText, failures
	cur := h.s
	h.mu.Unlock()
	if from != state && h.onChange != nil {
		h.onChange(Change{Side: h.name, From: from, To: cur})
	}
}

func (h *side) ok(provider string, fallback bool) {
	state := StateOK
	if fallback {
		state = StateDegraded
	}
	h.set(state, provider, "", 0)
}

func (h *side) fail(provider string, err error) {
	h.mu.Lock()
	n := h.s.Failures + 1
	state := h.s.State
	h.mu.Unlock()
	if speech.IsFatal(err) || n >= downAfter || errors.Is(err, speech.ErrExhausted) {
		state = StateDown
	}
	h.set(state, provider, err.Error(), n)
}

// health records what speech.Resilient reports.
func (h *side) health(c speech.HealthChange) {
	if c.Healthy {
		h.ok(c.Provider, c.Fallback)
		return
	}
	err := c.Err
	if err == nil {
		err = speech.ErrUnavailable
	}
	h.fail(c.Provider, err)
}
