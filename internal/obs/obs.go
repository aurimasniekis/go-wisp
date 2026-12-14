// Package obs is what wisp serve says about its own health and measures
// (docs/console.md, "Health and metrics"): go-x health checks with the time
// each changed and the recent changes, and go-x metrics with Wisp's own
// families on a private Prometheus registry.
package obs

import (
	"context"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/health"
	"github.com/aurimasniekis/go-x/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

// Namespace prefixes every metric.
const Namespace = "wisp"

// maxChanges is how many check changes the health view keeps.
const maxChanges = 100

// CheckView is one check as the console shows it.
type CheckView struct {
	Name     string `json:"name"`
	Status   string `json:"status" enum:"ok,degraded,failed"`
	Required bool   `json:"required"`
	Code     string `json:"code,omitempty"`
	Detail   string `json:"detail,omitempty"`
	// Since is when the check last changed status.
	Since time.Time `json:"since"`
	// LastError is the last failure's detail, kept after it recovers.
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
	DurationMS  float64    `json:"duration_ms,omitempty"`
}

// ChangeView is a check changing status.
type ChangeView struct {
	At     time.Time `json:"at"`
	Name   string    `json:"name"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Detail string    `json:"detail,omitempty"`
}

// HealthView is the health page.
type HealthView struct {
	Status    string       `json:"status" enum:"starting,ready,degraded,failed,stopping,unknown"`
	CheckedAt time.Time    `json:"checked_at"`
	Checks    []CheckView  `json:"checks"`
	Changes   []ChangeView `json:"changes" doc:"Newest first"`
}

// Health runs the checks and remembers how they changed.
type Health struct {
	Checker *health.Checker
	now     func() time.Time

	mu      sync.Mutex
	report  health.Report
	checks  map[string]*CheckView
	changes []ChangeView
}

// NewHealth returns a Health over a new checker.
func NewHealth(opts ...health.Option) *Health {
	return &Health{Checker: health.New(opts...), now: time.Now, checks: map[string]*CheckView{}}
}

// Run evaluates the checks every interval until ctx ends.
func (h *Health) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		h.observe(h.Checker.Refresh(ctx))
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Refresh evaluates the checks now.
func (h *Health) Refresh(ctx context.Context) HealthView {
	h.observe(h.Checker.Refresh(ctx))
	return h.View()
}

func (h *Health) observe(r health.Report) {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.report = r
	for _, c := range r.Checks {
		v, ok := h.checks[c.Name]
		if !ok {
			v = &CheckView{Name: c.Name, Status: string(c.Status), Since: now}
			h.checks[c.Name] = v
		} else if v.Status != string(c.Status) {
			h.changes = append([]ChangeView{{At: now, Name: c.Name, From: v.Status, To: string(c.Status), Detail: c.Detail}}, h.changes...)
			if len(h.changes) > maxChanges {
				h.changes = h.changes[:maxChanges]
			}
			v.Since = now
		}
		v.Status, v.Required, v.Code, v.Detail, v.DurationMS = string(c.Status), c.Required, c.Code, c.Detail, c.DurationMS
		if c.Status != health.CheckOK && c.Detail != "" {
			at := now
			v.LastError, v.LastErrorAt = c.Detail, &at
		}
	}
}

// View returns the last evaluation.
func (h *Health) View() HealthView {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := HealthView{Status: string(h.report.Status), CheckedAt: h.report.CheckedAt, Checks: []CheckView{},
		Changes: append([]ChangeView{}, h.changes...)}
	if out.Status == "" {
		out.Status = string(health.StatusUnknown)
	}
	for _, c := range h.report.Checks {
		if v, ok := h.checks[c.Name]; ok {
			out.Checks = append(out.Checks, *v)
		}
	}
	return out
}

// Snapshot is the last report, for the metrics.
func (h *Health) Snapshot() metrics.HealthReport {
	r := h.Checker.Snapshot()
	out := metrics.HealthReport{Status: string(r.Status)}
	for _, c := range r.Checks {
		out.Checks = append(out.Checks, metrics.HealthCheck{Name: c.Name, Status: string(c.Status)})
	}
	return out
}

// Metrics are the generic families plus Wisp's own.
type Metrics struct {
	*metrics.Metrics

	speechRequests *prometheus.CounterVec
	speechLatency  *prometheus.HistogramVec
	speechChars    *prometheus.CounterVec
	speechAudio    *prometheus.CounterVec
	voiceLines     *prometheus.CounterVec
	items          *itemFamilies
}

// NewMetrics returns the metrics, with the health families fed by h.
func NewMetrics(version, revision string, h *Health) (*Metrics, error) {
	base, err := metrics.New(Namespace, metrics.WithBuildInfo(metrics.BuildInfo{Version: version, Revision: revision}))
	if err != nil {
		return nil, err
	}
	m := &Metrics{Metrics: base,
		speechRequests: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "speech_requests_total",
			Help: "Speech provider requests, and stored voice lines played instead (result cached)."}, []string{"side", "provider", "result"}),
		speechLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: Namespace, Name: "speech_latency_seconds",
			Help:    "How long a speech request took.",
			Buckets: []float64{.05, .1, .25, .5, 1, 2, 4, 8, 15, 30}}, []string{"side", "provider", "result"}),
		speechChars: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "speech_characters_total",
			Help: "Characters sent to text to speech (billed)."}, []string{"provider"}),
		speechAudio: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "speech_audio_seconds_total",
			Help: "Audio sent to speech to text (billed)."}, []string{"provider"}),
		voiceLines: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "voice_lines_total",
			Help: "Lines spoken: a stored take reused (hit) or made by the provider (miss)."}, []string{"result"}),
		items: newItemFamilies(),
	}
	if err := m.Register(append([]prometheus.Collector{m.speechRequests, m.speechLatency, m.speechChars, m.speechAudio, m.voiceLines},
		m.items.collectors()...)...); err != nil {
		return nil, err
	}
	if h != nil {
		if err := m.RegisterHealth(h.Snapshot); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// Request counts a speech request (voice.Observer).
func (m *Metrics) Request(side, provider, result string, took time.Duration) {
	if provider == "" {
		provider = "none"
	}
	m.speechRequests.WithLabelValues(side, provider, result).Inc()
	m.speechLatency.WithLabelValues(side, provider, result).Observe(took.Seconds())
	if side == "tts" {
		if result == "cached" {
			m.voiceLines.WithLabelValues("hit").Inc()
		} else {
			m.voiceLines.WithLabelValues("miss").Inc()
		}
	}
}

// Billed counts what a provider charges for (voice.Observer).
func (m *Metrics) Billed(provider string, chars int, audio time.Duration) {
	if chars > 0 {
		m.speechChars.WithLabelValues(provider).Add(float64(chars))
	}
	if audio > 0 {
		m.speechAudio.WithLabelValues(provider).Add(audio.Seconds())
	}
}
