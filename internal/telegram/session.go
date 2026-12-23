package telegram

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// Login states, as the console shows them.
const (
	StateStarting    = "starting"
	StatePhone       = "phone"    // waiting for the phone number
	StateCode        = "code"     // waiting for the code Telegram sent
	StatePassword    = "password" // waiting for the two-step password
	StateUnsupported = "unsupported"
	StateReady       = "ready"
	StateLoggingOut  = "logging_out"
	StateClosed      = "closed"
)

// Me is the logged-in account.
type Me struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
}

// SessionStatus is the account's login state.
type SessionStatus struct {
	State string `json:"state" enum:"starting,phone,code,password,unsupported,ready,logging_out,closed"`
	Me    *Me    `json:"me,omitempty"`
	// Hint is the password hint, or why the state is unsupported.
	Hint string `json:"hint,omitempty"`
}

// SessionConfig configures a Session.
type SessionConfig struct {
	Lib      td.Lib
	Dir      string // <data>/telegram: TDLib's database and files
	Key      []byte // the database encryption key
	Settings Settings
	APIHash  string
	Version  string
	Calls    Calls // nil: calls are off
	// OnUpdate receives every update that is not about the login.
	OnUpdate func(td.Update)
	// OnReady is called (in its own goroutine) each time the account is
	// logged in and ready.
	OnReady func(ctx context.Context)
	// OnLogin is called when the account becomes ready through a new login,
	// from the phone number on, not from a session kept in Dir. No update
	// after it is handled until it returns.
	OnLogin func()
	Log     *slog.Logger
	// meRetry is how soon the account is asked for again who it is, when
	// TDLib did not say; a second when zero (tests).
	meRetry time.Duration
}

// Session is the account's TDLib client and its login.
type Session struct {
	cfg SessionConfig

	mu     sync.Mutex
	c      *td.Client
	status SessionStatus
	closed bool
	done   chan struct{}
	ctx    context.Context
	stop   context.CancelFunc
}

// OpenSession starts TDLib; the login goes on from where it was.
func OpenSession(ctx context.Context, cfg SessionConfig) (*Session, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("telegram: %w", err)
	}
	sctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	s := &Session{cfg: cfg, status: SessionStatus{State: StateStarting}, ctx: sctx, stop: stop}
	if err := s.start(); err != nil {
		stop()
		return nil, err
	}
	return s, nil
}

func (s *Session) start() error {
	c, err := td.Start(s.cfg.Lib, td.Options{Verbosity: 1, Log: s.cfg.Log})
	if err != nil {
		return fmt.Errorf("telegram: %w", err)
	}
	done := make(chan struct{})
	s.mu.Lock()
	s.c, s.done = c, done
	s.mu.Unlock()
	go s.loop(c, done)
	return nil
}

func (s *Session) loop(c *td.Client, done chan struct{}) {
	defer close(done)
	login := false // TDLib has asked for the phone number
	for u := range c.Updates() {
		if a, ok := td.AuthStateOf(u); ok {
			switch a.Type {
			case td.AuthWaitPhone:
				login = true
			case td.AuthReady:
				if login && s.cfg.OnLogin != nil {
					s.cfg.OnLogin()
				}
				login = false
			}
			s.auth(c, a)
			continue
		}
		if s.cfg.OnUpdate != nil {
			s.cfg.OnUpdate(u)
		}
	}
}

func (s *Session) set(st SessionStatus) {
	s.mu.Lock()
	s.status = st
	s.mu.Unlock()
}

func (s *Session) auth(c *td.Client, a td.AuthState) {
	switch a.Type {
	case td.AuthWaitParameters:
		s.set(SessionStatus{State: StateStarting})
		go func() {
			err := c.SetParameters(s.ctx, td.Parameters{UseTestDC: s.cfg.Settings.TestDC, Directory: s.cfg.Dir, EncryptionKey: s.cfg.Key,
				FileDatabase: true, ChatInfoDatabase: true, MessageDatabase: true, APIID: s.cfg.Settings.APIID, APIHash: s.cfg.APIHash,
				DeviceModel: "Wisp", SystemVersion: "go-wisp", ApplicationVersion: s.cfg.Version})
			if err != nil {
				s.cfg.Log.Warn("telegram: set parameters", "err", err)
			}
		}()
	case td.AuthWaitPhone:
		s.set(SessionStatus{State: StatePhone})
	case td.AuthWaitCode:
		s.set(SessionStatus{State: StateCode})
	case td.AuthWaitPassword:
		var p struct {
			Hint string `json:"password_hint"`
		}
		_ = jsonUnmarshal(a.Raw, &p)
		s.set(SessionStatus{State: StatePassword, Hint: p.Hint})
	case td.AuthWaitEmail, td.AuthWaitEmailCode, td.AuthWaitRegistration:
		s.set(SessionStatus{State: StateUnsupported, Hint: "Telegram asks for " + strings.TrimPrefix(a.Type, "authorizationStateWait") +
			": finish the sign-up in a Telegram app first, then log in here"})
	case td.AuthReady:
		go s.ready(c)
	case td.AuthLoggingOut:
		s.set(SessionStatus{State: StateLoggingOut})
	case td.AuthClosing, td.AuthClosed:
		// Me stays: what is still being handled is this account's. A log-out
		// has cleared it.
		s.mu.Lock()
		s.status = SessionStatus{State: StateClosed, Me: s.status.Me}
		s.mu.Unlock()
		if a.Type == td.AuthClosed {
			go s.restart(c)
		}
	}
}

// ready says who is logged in. Without the id nothing that waits can be read
// again, so it is asked for until known.
func (s *Session) ready(c *td.Client) {
	me, err := c.Me(s.ctx)
	st := SessionStatus{State: StateReady}
	if err == nil {
		st.Me = meOf(me)
	}
	s.set(st)
	if s.cfg.OnReady != nil {
		s.cfg.OnReady(s.ctx)
	}
	for wait := cmp.Or(s.cfg.meRetry, time.Second); err != nil; wait = min(2*wait, time.Minute) {
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(wait):
		}
		me, err = c.Me(s.ctx)
		s.mu.Lock()
		current := s.c == c && s.status.State == StateReady
		if current && err == nil {
			s.status.Me = meOf(me)
		}
		s.mu.Unlock()
		if !current {
			return
		}
		if err == nil && s.cfg.OnReady != nil {
			s.cfg.OnReady(s.ctx)
		}
	}
}

func meOf(u td.User) *Me {
	m := &Me{ID: u.ID, Name: strings.TrimSpace(u.FirstName + " " + u.LastName)}
	if u.Usernames != nil && len(u.Usernames.Active) > 0 {
		m.Username = u.Usernames.Active[0]
	}
	return m
}

// restart starts a new client after TDLib closed one (a log-out), so the
// next login can begin.
func (s *Session) restart(old *td.Client) {
	_ = old.Close(s.ctx)
	s.mu.Lock()
	closed, cur := s.closed, s.c
	s.mu.Unlock()
	if closed || cur != old {
		return
	}
	if err := s.start(); err != nil {
		s.cfg.Log.Warn("telegram: restart TDLib", "err", err)
	}
}

// Status is the login state.
func (s *Session) Status() SessionStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *Session) client() *td.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.c
}

func (s *Session) step(want string, f func(c *td.Client) error) error {
	if st := s.Status().State; st != want {
		return fmt.Errorf("%w: the login is at %q, not %q", ErrLoginState, st, want)
	}
	return f(s.client())
}

// ErrLoginState means a login step came at the wrong time.
var ErrLoginState = errors.New("telegram: not this step")

// Phone starts the login with the account's phone number.
func (s *Session) Phone(ctx context.Context, phone string) error {
	return s.step(StatePhone, func(c *td.Client) error { return c.SetPhone(ctx, phone) })
}

// Code answers with the code Telegram sent.
func (s *Session) Code(ctx context.Context, code string) error {
	return s.step(StateCode, func(c *td.Client) error { return c.CheckCode(ctx, code) })
}

// Password answers with the two-step password.
func (s *Session) Password(ctx context.Context, password string) error {
	return s.step(StatePassword, func(c *td.Client) error { return c.CheckPassword(ctx, password) })
}

// Logout logs the account out; its session in Dir is ended.
func (s *Session) Logout(ctx context.Context) error {
	return s.client().LogOut(ctx)
}

// Client is the account for the gateway.
func (s *Session) Client() Client {
	var proto td.CallProtocol
	if s.cfg.Calls != nil {
		proto = s.cfg.Calls.Protocol()
	}
	return &sessionClient{s: s, proto: proto}
}

// sessionClient follows the session's current TDLib client.
type sessionClient struct {
	s     *Session
	proto td.CallProtocol
}

func (sc *sessionClient) c() *tdClient { return &tdClient{c: sc.s.client(), proto: sc.proto} }

func (sc *sessionClient) Account() int64 {
	if me := sc.s.Status().Me; me != nil {
		return me.ID
	}
	return 0
}

func (sc *sessionClient) SendText(ctx context.Context, userID int64, markdown string) (int64, error) {
	return sc.c().SendText(ctx, userID, markdown)
}
func (sc *sessionClient) Resolve(ctx context.Context, p Peer) (int64, error) {
	return sc.c().Resolve(ctx, p)
}
func (sc *sessionClient) CreateCall(ctx context.Context, userID int64) (int32, error) {
	return sc.c().CreateCall(ctx, userID)
}
func (sc *sessionClient) AcceptCall(ctx context.Context, id int32) error {
	return sc.c().AcceptCall(ctx, id)
}
func (sc *sessionClient) DiscardCall(ctx context.Context, id int32, d td.Discard) error {
	return sc.c().DiscardCall(ctx, id, d)
}
func (sc *sessionClient) SendCallSignalingData(ctx context.Context, id int32, data []byte) error {
	return sc.c().SendCallSignalingData(ctx, id, data)
}
func (sc *sessionClient) SendVoiceNote(ctx context.Context, userID int64, v td.VoiceNote, caption string) (int64, error) {
	return sc.c().SendVoiceNote(ctx, userID, v, caption)
}
func (sc *sessionClient) SendFile(ctx context.Context, userID int64, path string, photo bool, caption string) (int64, error) {
	return sc.c().SendFile(ctx, userID, path, photo, caption)
}
func (sc *sessionClient) Message(ctx context.Context, userID, messageID int64) (json.RawMessage, error) {
	return sc.c().Message(ctx, userID, messageID)
}

func (sc *sessionClient) Download(ctx context.Context, fileID int32) (string, error) {
	return sc.c().Download(ctx, fileID)
}

// Close stops TDLib.
func (s *Session) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	c, done := s.c, s.done
	s.mu.Unlock()
	s.stop()
	err := c.Close(ctx)
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return err
}

// DatabaseKey returns TDLib's database key, kept sealed in dir: made the
// first time, opened after. seal and open are the keyring's.
func DatabaseKey(dir string, seal func([]byte) ([]byte, error), open func([]byte) ([]byte, error)) ([]byte, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	p := filepath.Join(dir, "key.sealed")
	b, err := os.ReadFile(p) //nolint:gosec // a fixed name in our own directory
	if err == nil {
		return open(b)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	sealed, err := seal(key)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(p, sealed, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
