package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/telegram/libs"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// Service states, beyond the login's.
const (
	StateOff           = "off"            // telegram.enabled is false
	StateNoLibraries   = "no_libraries"   // TDLib is not installed
	StateNotConfigured = "not_configured" // api_id or api_hash is missing
	StateFailed        = "failed"         // TDLib did not start
	StateNotStarted    = "not_started"    // the account could not be started
)

// notStarted is the hint of a failed start. The error itself may quote the
// setup, so it stays in the log and the health check.
const notStarted = "Wisp could not start the Telegram account and is trying again; the Health page says why."

// Status is the gateway's state, as the console shows it.
type Status struct {
	Enabled bool `json:"enabled"`
	// State is the account's login state, or why there is no account.
	State string `json:"state" enum:"off,no_libraries,not_configured,failed,not_started,starting,phone,code,password,unsupported,ready,logging_out,closed"`
	Me    *Me    `json:"me,omitempty"`
	Hint  string `json:"hint,omitempty"`
	// Calls says whether NTgCalls is loaded (calls are off without it).
	Calls bool `json:"calls"`
	// Libraries are TDLib's and NTgCalls' paths.
	TDLib    string `json:"tdlib,omitempty"`
	NTgCalls string `json:"ntgcalls,omitempty"`
	// Problems are what Wisp could not do: operators or allowed people it
	// could not find, for one.
	Problems []string `json:"problems,omitempty"`
	// Operators are the operators with a Telegram account found.
	Operators []string `json:"operators,omitempty"`
}

// ServiceConfig configures a Service.
type ServiceConfig struct {
	DataDir string // <data>: TDLib's database goes in <data>/telegram
	LibDir  string // the libraries; empty: libs.DefaultDir(DataDir)
	// Settings loads the stored telegram settings.
	Settings func(ctx context.Context) (Settings, error)
	// Lookup gives a secret's value (the API hash).
	Lookup func(name string) string
	// Seal and Open keep the database key sealed (the keyring's telegram
	// purpose).
	Seal, Open func([]byte) ([]byte, error)
	Assistants Assistants
	Voice      *voice.Holder
	// Attachments keeps the files operators send.
	Attachments *attachment.Store
	// KeepVoice is GatewayConfig.KeepVoice.
	KeepVoice func(ctx context.Context, operator string, v VoiceNote) *front.File
	Version   string
	Log       *slog.Logger
	// Lib replaces loading TDLib (tests).
	Lib func(path string) (td.Lib, error)
}

// Service runs the Telegram account and its gateway, and follows the
// settings.
type Service struct {
	cfg ServiceConfig

	mu       sync.Mutex
	status   Status
	session  *Session
	gateway  *Gateway
	calls    Calls
	ntg      *NTgCalls
	problems []string
	resolved []string
	startErr error
	// claims outlive a gateway: a reload's new one must not take what the
	// old one still handles.
	claims claims
}

// NewService returns a Service; Start starts it.
func NewService(cfg ServiceConfig) *Service {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.LibDir == "" {
		cfg.LibDir = libs.DefaultDir(cfg.DataDir)
	}
	if cfg.Lib == nil {
		cfg.Lib = td.Load
	}
	return &Service{cfg: cfg, status: Status{State: StateOff}}
}

// Start starts the account when Telegram is enabled. A setup that keeps it
// from starting is a state, not an error.
func (s *Service) Start(ctx context.Context) error {
	st, err := s.cfg.Settings(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = Status{Enabled: st.Enabled, State: StateOff}
	if !st.Enabled {
		return nil
	}
	hash := ""
	if name, ok := voice.SecretName(st.APIHash); ok {
		hash = s.cfg.Lookup(name)
	}
	if st.APIID == 0 || hash == "" {
		s.status.State, s.status.Hint = StateNotConfigured, "set telegram.api_id and telegram.api_hash (a ${SECRET} reference) from my.telegram.org"
		return nil
	}
	paths, err := libs.Find(s.cfg.LibDir)
	if err != nil {
		s.status.State, s.status.Hint = StateNoLibraries, "run wisp telegram libs install: "+err.Error()
		return nil
	}
	s.status.TDLib, s.status.NTgCalls = paths.TDJSON, paths.NTgCalls
	lib, err := s.cfg.Lib(paths.TDJSON)
	if err != nil {
		s.status.State, s.status.Hint = StateFailed, "load TDLib: "+err.Error()
		return nil
	}
	if s.calls == nil && paths.NTgCalls != "" {
		if n, err := OpenNTgCalls(paths.NTgCalls); err != nil {
			s.cfg.Log.Warn("telegram: NTgCalls did not load; calls are off", "err", err)
		} else {
			s.ntg, s.calls = n, n
		}
	}
	s.status.Calls = s.calls != nil
	dir := s.cfg.DataDir + "/telegram"
	key, err := DatabaseKey(dir, s.cfg.Seal, s.cfg.Open)
	if err != nil {
		s.status.State, s.status.Hint = StateFailed, "the database key: "+err.Error()
		return nil
	}
	var gp atomic.Pointer[Gateway] // updates can come before the gateway is made
	sess, err := OpenSession(ctx, SessionConfig{Lib: lib, Dir: dir, Key: key, Settings: st, APIHash: hash, Version: s.cfg.Version,
		Calls: s.calls, Log: s.cfg.Log,
		OnUpdate: func(u td.Update) {
			if g := gp.Load(); g != nil {
				g.Handle(context.Background(), u)
			}
		},
		OnReady: func(ctx context.Context) { s.resolve(ctx) },
		OnLogin: func() {
			if g := gp.Load(); g != nil {
				g.newLogin()
			}
		},
	})
	clear(key)
	if err != nil {
		s.status.State, s.status.Hint = StateFailed, err.Error()
		return nil
	}
	g := NewGateway(GatewayConfig{Settings: st, Client: sess.Client(), Calls: s.calls, Assistants: s.cfg.Assistants,
		Voice: s.cfg.Voice, Attachments: s.cfg.Attachments, KeepVoice: s.cfg.KeepVoice, claims: &s.claims, Outbox: filepath.Join(s.cfg.DataDir, "telegram", "outbox"), Log: s.cfg.Log})
	gp.Store(g)
	s.session, s.gateway = sess, g
	return nil
}

// resolve finds the operators' accounts once the account is ready.
func (s *Service) resolve(ctx context.Context) {
	s.mu.Lock()
	g := s.gateway
	s.mu.Unlock()
	if g == nil {
		return
	}
	select {
	case g.resolving <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-g.resolving }()
	err := g.Resolve(ctx)
	var problems []string
	if err != nil {
		for _, e := range unjoin(err) {
			problems = append(problems, e.Error())
		}
		s.cfg.Log.Warn("telegram: resolve", "err", err)
	}
	// Say why an operator's assistant isn't running: they are found, but not
	// answered.
	if p, ok := s.cfg.Assistants.(interface{ Problems() map[string][]string }); ok {
		all := p.Problems()
		for _, id := range slices.Sorted(maps.Keys(all)) {
			for _, why := range all[id] {
				if id != "" { // "" is a start that didn't get to the operators
					why = fmt.Sprintf("operator %s: %s", id, why)
				}
				problems = append(problems, why)
			}
		}
	}
	g.mu.Lock()
	ops := make([]string, 0, len(g.userOf))
	for id := range g.userOf {
		ops = append(ops, id)
	}
	g.mu.Unlock()
	s.mu.Lock()
	if s.gateway == g { // else a reload replaced it meanwhile
		s.problems, s.resolved = problems, ops
	}
	s.mu.Unlock()
}

func unjoin(err error) []error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		return j.Unwrap()
	}
	return []error{err}
}

// Gateway is the running gateway, or nil.
func (s *Service) Gateway() *Gateway {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gateway
}

// Status is the gateway's state.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	if s.session != nil {
		ss := s.session.Status()
		st.State, st.Me, st.Hint = ss.State, ss.Me, ss.Hint
		st.Problems, st.Operators = s.problems, s.resolved
	} else if s.startErr != nil {
		st.State, st.Hint = StateNotStarted, notStarted
	}
	return st
}

// SetStartError keeps why the caller's last start of the service failed; nil
// once one works.
func (s *Service) SetStartError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.startErr = err
}

// StartError is what SetStartError kept.
func (s *Service) StartError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startErr
}

// Healthy reports the gateway's health: nil when it is off or ready.
func (s *Service) Healthy() error {
	st := s.Status()
	switch st.State {
	case StateOff, StateReady:
		return nil
	}
	msg := "telegram is " + st.State
	if st.Hint != "" {
		msg += ": " + st.Hint
	}
	return errors.New(msg)
}

// ErrNotStarted means the account is not running (see Status).
var ErrNotStarted = errors.New("telegram: the account is not running")

func (s *Service) sess() (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session == nil {
		return nil, fmt.Errorf("%w (%s)", ErrNotStarted, s.status.State)
	}
	return s.session, nil
}

// Phone starts the login.
func (s *Service) Phone(ctx context.Context, phone string) error {
	sess, err := s.sess()
	if err != nil {
		return err
	}
	return sess.Phone(ctx, phone)
}

// Code answers with the login code.
func (s *Service) Code(ctx context.Context, code string) error {
	sess, err := s.sess()
	if err != nil {
		return err
	}
	return sess.Code(ctx, code)
}

// Password answers with the two-step password.
func (s *Service) Password(ctx context.Context, password string) error {
	sess, err := s.sess()
	if err != nil {
		return err
	}
	return sess.Password(ctx, password)
}

// Logout logs the account out.
func (s *Service) Logout(ctx context.Context) error {
	sess, err := s.sess()
	if err != nil {
		return err
	}
	return sess.Logout(ctx)
}

// Reload restarts the account with the stored settings.
func (s *Service) Reload(ctx context.Context) error {
	s.stop()
	return s.Start(ctx)
}

// Changed is the setup changing (operators or allowed people): their
// accounts are found again.
func (s *Service) Changed(ctx context.Context) {
	if s.Status().State == StateReady {
		s.resolve(ctx)
	}
}

func (s *Service) stop() {
	s.mu.Lock()
	sess, g := s.session, s.gateway
	s.session, s.gateway, s.problems, s.resolved = nil, nil, nil, nil
	s.mu.Unlock()
	if g != nil {
		g.Close()
	}
	if sess != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := sess.Close(ctx); err != nil {
			s.cfg.Log.Warn("telegram: close", "err", err)
		}
	}
}

// Close stops the account.
func (s *Service) Close() {
	s.stop()
	s.mu.Lock()
	n := s.ntg
	s.ntg, s.calls = nil, nil
	s.mu.Unlock()
	if n != nil {
		n.Close()
	}
}
