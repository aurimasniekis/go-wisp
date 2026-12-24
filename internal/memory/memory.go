// Package memory is what the assistant remembers about its operator
// (docs/memory.md): one go-x llm/memory collection of Markdown notes per
// operator, kept in wisp's database. The Front and the brain read it; only
// dreams (go-x llm/dreamer) and the operator write it. A dream reads what
// was said since the last one, proposes changes to the notes, and the
// guardrails check every change before it is merged.
package memory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/dreamer"
	xmem "github.com/aurimasniekis/go-x/llm/memory"

	"github.com/aurimasniekis/go-wisp/internal/claudeauth"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Defaults of Settings.
const (
	DefaultModel   = "sonnet"
	DefaultIdle    = 20 * time.Minute
	DefaultNightly = "04:00"
	DefaultMaxCost = 0.5
	// PromptBytes bounds the memory block given to the models.
	PromptBytes = 6 << 10
	// Author is the author of the dreams' commits.
	Author = "dreamer"
)

// Settings are the settings/memory document.
type Settings struct {
	// Enabled turns memory on: the Front and the brain read it and dreams
	// write it. Off, nothing reads or writes it; the notes are kept.
	Enabled bool `yaml:"enabled" json:"enabled,omitempty"`
	// Model is the dreams' model; DefaultModel when empty.
	Model string `yaml:"model" json:"model,omitempty"`
	// Idle starts a dream once the operator has been quiet this long after
	// something new was said; DefaultIdle when zero.
	Idle time.Duration `yaml:"idle" json:"idle,omitempty"`
	// Nightly is the local time (15:04) of the nightly dream, which tidies
	// the notes even when nothing new was said; DefaultNightly when empty,
	// "off" for none.
	Nightly string `yaml:"nightly" json:"nightly,omitempty"`
	// MaxCostUSD bounds one dream; DefaultMaxCost when zero.
	MaxCostUSD float64 `yaml:"max_cost_usd" json:"max_cost_usd,omitempty"`
	// Review keeps every dream open for review in the console instead of
	// merging the ones whose changes all passed the guardrails.
	Review bool `yaml:"review" json:"review,omitempty"`
}

var clockRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Validate reports bad values.
func (s Settings) Validate() error {
	var errs []error
	if s.Idle < 0 {
		errs = append(errs, fmt.Errorf("memory: idle %v is negative", s.Idle))
	}
	if s.MaxCostUSD < 0 {
		errs = append(errs, fmt.Errorf("memory: max_cost_usd %v is negative", s.MaxCostUSD))
	}
	if s.Nightly != "" && s.Nightly != "off" && !clockRe.MatchString(s.Nightly) {
		errs = append(errs, fmt.Errorf("memory: nightly %q: use a time like 04:00, or off", s.Nightly))
	}
	return errors.Join(errs...)
}

func (s Settings) model() string {
	if s.Model != "" {
		return s.Model
	}
	return DefaultModel
}

func (s Settings) idle() time.Duration {
	if s.Idle > 0 {
		return s.Idle
	}
	return DefaultIdle
}

func (s Settings) maxCost() float64 {
	if s.MaxCostUSD > 0 {
		return s.MaxCostUSD
	}
	return DefaultMaxCost
}

// nightly returns the nightly time's hour and minute, ok false for none.
func (s Settings) nightly() (h, m int, ok bool) {
	v := s.Nightly
	if v == "" {
		v = DefaultNightly
	}
	if !clockRe.MatchString(v) {
		return 0, 0, false
	}
	return int(v[0]-'0')*10 + int(v[1]-'0'), int(v[3]-'0')*10 + int(v[4]-'0'), true
}

// Scope is the collection of an operator's memory.
func Scope(operator string) (xmem.Scope, error) {
	sc := xmem.Scope{"operators", operator}
	if err := sc.Validate(); err != nil {
		return nil, fmt.Errorf("memory: operator %q: %w", operator, err)
	}
	return sc, nil
}

// Config configures a Service.
type Config struct {
	DB *store.DB
	// Backend runs the dreams; nil runs Claude Code on this host with the
	// settings' model.
	Backend func(Settings) dreamer.Backend
	// Auth returns the credential of Claude Code's dreams, read at each
	// dream; nil or a zero Auth leaves the CLI its own environment and login.
	// An error fails the dream.
	Auth func() (settings.Auth, error)
	// Options are extra options of Claude Code's dreams (tests: WithBinary).
	Options []headless.Option
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// Settle leaves out items younger than this from dreams, so items
	// written a moment out of order are not skipped; a minute when zero,
	// none when negative.
	Settle time.Duration
	Log    *slog.Logger
}

// Service keeps the operators' memory. It is safe for concurrent use.
type Service struct {
	cfg   Config
	store *xmem.Store

	mu       sync.Mutex
	dreaming map[string]bool
}

// staleReason is the feedback on a dream that was rejected by itself.
const staleReason = "The notes it changes were changed while it ran, so nothing was merged."

// ErrBusy reports a dream already running for the operator.
var ErrBusy = errors.New("memory: a dream is already running")

// New returns a Service over the database's memory tables.
func New(cfg Config) (*Service, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Settle == 0 {
		cfg.Settle = time.Minute
	}
	b, err := xmem.NewSQL(cfg.DB.Write())
	if err != nil {
		return nil, err
	}
	st, err := xmem.New(b, b, xmem.WithClock(cfg.Now), xmem.WithLogger(cfg.Log), xmem.WithSecretPolicy(xmem.SecretReject))
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, store: st, dreaming: map[string]bool{}}, nil
}

// Store is the underlying store.
func (s *Service) Store() *xmem.Store { return s.store }

// Collection is the operator's collection.
func (s *Service) Collection(operator string) (*xmem.Collection, error) {
	sc, err := Scope(operator)
	if err != nil {
		return nil, err
	}
	return s.store.Collection(sc), nil
}

// Dreamer returns the operator's dreamer, with settings set.
func (s *Service) Dreamer(operator string, set Settings) (*dreamer.Dreamer, error) {
	be := s.backend(set)
	return dreamer.New(s.store, be,
		dreamer.WithSources(&Source{DB: s.cfg.DB, Operator: operator, Settle: s.cfg.Settle, Now: s.cfg.Now}),
		dreamer.WithInstructions(Instructions),
		dreamer.WithBudget(dreamer.Budget{MaxCost: core.Cost{Currency: "USD", Amount: int64(set.maxCost() * float64(core.CostUnit))}}),
		dreamer.WithAuthor(Author),
		dreamer.WithClock(s.cfg.Now),
		dreamer.WithLogger(s.cfg.Log.With("operator", operator)))
}

func (s *Service) backend(set Settings) dreamer.Backend {
	if s.cfg.Backend != nil {
		return s.cfg.Backend(set)
	}
	return &claudeBackend{cfg: s.cfg, model: set.model()}
}

// claudeBackend runs a dream with Claude Code on this host. It asks for the
// credential only when a dream runs: a Dreamer is also built to check whether
// one is due and to review proposals.
type claudeBackend struct {
	cfg   Config
	model string
}

// Workspace reports that Claude Code edits a copy of the collection.
func (b *claudeBackend) Workspace() bool { return true }

// Dream implements dreamer.Backend.
func (b *claudeBackend) Dream(ctx context.Context, in *dreamer.Input) (*dreamer.Output, error) {
	var auth settings.Auth
	if b.cfg.Auth != nil {
		var err error
		if auth, err = b.cfg.Auth(); err != nil {
			return nil, fmt.Errorf("memory: credential: %w", err)
		}
	}
	// Claude Code's own auto memory would put its instructions (and its
	// frontmatter format) in the prompt: off.
	opts := []headless.Option{headless.WithModel(b.model), headless.WithLogger(b.cfg.Log),
		headless.WithEnv("CLAUDE_CODE_DISABLE_AUTO_MEMORY", "1"), headless.WithSettingsJSON(map[string]any{"autoMemoryEnabled": false})}
	opts = append(append(opts, claudeauth.Options(auth)...), b.cfg.Options...)
	out, err := dreamer.Headless(headless.New(), dreamer.WithHeadlessOptions(opts...)).Dream(ctx, in)
	return out, claudeauth.Explain(err, claudeauth.MissingHost)
}

// Dream runs one dream for the operator now. It returns ErrBusy when one is
// already running, and dreamer.ErrDreamOpen while a proposal waits for
// review. Without Review, a dream whose notes changed while it ran is
// rejected and returned: nothing of it is merged, and it doesn't keep the next
// one waiting.
func (s *Service) Dream(ctx context.Context, operator string, set Settings) (*dreamer.Proposal, error) {
	sc, err := Scope(operator)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.dreaming[operator] {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	s.dreaming[operator] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.dreaming, operator)
		s.mu.Unlock()
	}()
	d, err := s.Dreamer(operator, set)
	if err != nil {
		return nil, err
	}
	t0 := s.cfg.Now()
	p, err := d.Run(ctx, dreamer.Plan{Scope: sc, AutoMerge: !set.Review})
	if p != nil && !set.Review && errors.Is(err, dreamer.ErrStale) {
		// Also when ctx ended meanwhile: left open, it would wait for a review
		// nobody expects.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		p, err = d.Reject(rctx, sc, p.ID, dreamer.Feedback{Author: Author, Text: staleReason})
	}
	if err != nil {
		s.cfg.Log.Warn("memory.dream", "operator", operator, "err", err)
		return nil, err
	}
	s.cfg.Log.Info("memory.dream", "operator", operator, "proposal", p.ID, "status", p.Status, "ops", len(p.Accepted),
		"rejected", len(p.Rejected), "findings", len(p.Report.Findings), "cost", p.Spend.Cost.String(), "took", s.cfg.Now().Sub(t0))
	return p, nil
}

// Dreaming says whether a dream runs for the operator.
func (s *Service) Dreaming(operator string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dreaming[operator]
}

// Due says whether the operator's memory is due for a dream at now in loc:
// after Idle of quiet following new evidence, or at the nightly time once a
// day.
func (s *Service) Due(ctx context.Context, operator string, set Settings, loc *time.Location) (bool, error) {
	sc, err := Scope(operator)
	if err != nil {
		return false, err
	}
	d, err := s.Dreamer(operator, set)
	if err != nil {
		return false, err
	}
	sch, err := d.Schedule(ctx, sc)
	if err != nil || sch.Open {
		return false, err
	}
	now := s.cfg.Now()
	if h, m, ok := set.nightly(); ok {
		if loc == nil {
			loc = time.UTC
		}
		l := now.In(loc)
		at := time.Date(l.Year(), l.Month(), l.Day(), h, m, 0, 0, loc)
		if at.After(l) {
			at = at.AddDate(0, 0, -1)
		}
		// Once a night, and not on a fresh memory that never dreamt.
		if !sch.LastRun.IsZero() && sch.LastRun.Before(at) && now.Sub(at) < 6*time.Hour {
			return true, nil
		}
	}
	// From the last dream less the settle time, whose items it left out.
	since := sch.LastRun
	if !since.IsZero() && s.cfg.Settle > 0 {
		since = since.Add(-s.cfg.Settle)
	}
	last, n, err := Pending(ctx, s.cfg.DB, operator, since)
	if err != nil || n == 0 {
		return false, err
	}
	sch.LastActivity, sch.PendingBytes = last, int64(n)
	return dreamer.Due(sch, now, dreamer.Trigger{IdleFor: set.idle(), MinEvidenceBytes: 1}), nil
}
