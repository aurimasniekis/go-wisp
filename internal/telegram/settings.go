// Package telegram is the Telegram gateway (docs/gateways.md, "Telegram"): a
// user account through TDLib (internal/telegram/td) for chat, voice notes and
// call signalling, and NTgCalls (internal/telegram/ntg) for the calls' audio.
package telegram

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// Defaults.
const (
	DefaultGreetAfter  = 2500 * time.Millisecond
	DefaultRingTimeout = 45 * time.Second
)

// Settings is the telegram settings document.
type Settings struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// APIID and APIHash are the app's, from my.telegram.org; the hash is a
	// secret reference, ${NAME}.
	APIID   int32  `yaml:"api_id,omitempty" json:"api_id,omitempty"`
	APIHash string `yaml:"api_hash,omitempty" json:"api_hash,omitempty"`
	// Allow lists other people the account may answer: user ids, @usernames
	// or +phones. Operators are always allowed.
	Allow []string `yaml:"allow,omitempty" json:"allow,omitempty"`
	// GreetAfter is how long an accepted call waits for the operator before
	// the persona speaks; 0 means DefaultGreetAfter.
	GreetAfter time.Duration `yaml:"greet_after,omitempty" json:"greet_after,omitempty"`
	// RingTimeout ends an unanswered outgoing call; 0 means
	// DefaultRingTimeout.
	RingTimeout time.Duration `yaml:"ring_timeout,omitempty" json:"ring_timeout,omitempty"`
	// TestDC uses Telegram's test servers.
	TestDC bool `yaml:"test_dc,omitempty" json:"test_dc,omitempty"`
}

// Validate reports what is wrong with s.
func (s Settings) Validate() error {
	var errs []error
	if s.Enabled {
		if s.APIID <= 0 {
			errs = append(errs, errors.New("telegram: api_id is required"))
		}
		if _, ok := voice.SecretName(s.APIHash); !ok {
			errs = append(errs, errors.New("telegram: api_hash must be a secret reference, ${NAME}"))
		}
	}
	if s.GreetAfter < 0 || s.RingTimeout < 0 {
		errs = append(errs, errors.New("telegram: greet_after and ring_timeout must not be negative"))
	}
	for _, a := range s.Allow {
		if _, err := ParsePeer(a); err != nil {
			errs = append(errs, fmt.Errorf("telegram: allow: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Greet is how long a call waits before the persona greets.
func (s Settings) Greet() time.Duration {
	if s.GreetAfter > 0 {
		return s.GreetAfter
	}
	return DefaultGreetAfter
}

// Ring is how long an outgoing call rings.
func (s Settings) Ring() time.Duration {
	if s.RingTimeout > 0 {
		return s.RingTimeout
	}
	return DefaultRingTimeout
}

// Peer names a Telegram user: by id, @username or +phone.
type Peer struct {
	ID       int64
	Username string // lower-case, without @
	Phone    string // digits only
}

var usernameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,31}$`)

// ParsePeer reads a user id, @username or +phone.
func ParsePeer(s string) (Peer, error) {
	s = strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(s, "@"):
		u := s[1:]
		if !usernameRe.MatchString(u) {
			return Peer{}, fmt.Errorf("%q is not a Telegram username", s)
		}
		return Peer{Username: strings.ToLower(u)}, nil
	case strings.HasPrefix(s, "+"):
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			if r == ' ' || r == '-' {
				return -1
			}
			return 'x'
		}, s[1:])
		if len(digits) < 5 || len(digits) > 15 || strings.Contains(digits, "x") {
			return Peer{}, fmt.Errorf("%q is not a phone number in +international form", s)
		}
		return Peer{Phone: digits}, nil
	default:
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil || id <= 0 {
			return Peer{}, fmt.Errorf("%q is not a user id, @username or +phone", s)
		}
		return Peer{ID: id}, nil
	}
}

func (p Peer) String() string {
	switch {
	case p.Username != "":
		return "@" + p.Username
	case p.Phone != "":
		return "+" + p.Phone
	}
	return strconv.FormatInt(p.ID, 10)
}
