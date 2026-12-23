package obs

import (
	"context"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// itemFamilies are the families counted from the live assistants' items.
type itemFamilies struct {
	frontTurns      *prometheus.CounterVec
	frontFirstWords *prometheus.HistogramVec
	frontTurn       *prometheus.HistogramVec
	brainTurns      *prometheus.CounterVec
	brainSessions   *prometheus.GaugeVec
	tgMessages      *prometheus.CounterVec
	tgCalls         *prometheus.CounterVec
	tgCallsActive   prometheus.Gauge
	tgCallSeconds   *prometheus.HistogramVec

	mu        sync.Mutex
	connected map[any]bool // calls that connected, by call id
}

var turnBuckets = []float64{.25, .5, 1, 1.5, 2, 3, 5, 8, 13, 21, 34, 60}

func newItemFamilies() *itemFamilies {
	return &itemFamilies{
		frontTurns: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "front_turns_total",
			Help: "The live assistants' Front turns, by how they ended."}, []string{"operator", "result"}),
		frontFirstWords: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: Namespace, Name: "front_first_words_seconds",
			Help: "From a Front turn's start to its first words.", Buckets: turnBuckets}, []string{"operator", "result"}),
		frontTurn: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: Namespace, Name: "front_turn_seconds",
			Help: "A Front turn's whole length.", Buckets: turnBuckets}, []string{"operator", "result"}),
		brainTurns: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "brain_turns_total",
			Help: "The live assistants' brain turns."}, []string{"operator"}),
		brainSessions: prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: Namespace, Name: "brain_sessions_active",
			Help: "Brain sessions started and not ended."}, []string{"operator"}),
		tgMessages: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "telegram_messages_total",
			Help: "Telegram messages from and to operators."}, []string{"direction", "kind"}),
		tgCalls: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "telegram_calls_total",
			Help: "Telegram calls ended: connected or not."}, []string{"direction", "result"}),
		tgCallsActive: prometheus.NewGauge(prometheus.GaugeOpts{Namespace: Namespace, Name: "telegram_calls_active",
			Help: "Telegram calls connected now."}),
		tgCallSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: Namespace, Name: "telegram_call_seconds",
			Help: "Connected Telegram calls' length.", Buckets: []float64{10, 30, 60, 120, 300, 600, 1200, 3600}}, []string{"direction", "result"}),
		connected: map[any]bool{},
	}
}

func (f *itemFamilies) collectors() []prometheus.Collector {
	return []prometheus.Collector{f.frontTurns, f.frontFirstWords, f.frontTurn, f.brainTurns, f.brainSessions,
		f.tgMessages, f.tgCalls, f.tgCallsActive, f.tgCallSeconds}
}

// Items counts the items going to next (the live assistants' sink).
func (m *Metrics) Items(next trace.Sink) trace.Sink {
	return itemSink{m: m, next: next}
}

type itemSink struct {
	m    *Metrics
	next trace.Sink
}

func (s itemSink) Emit(it trace.Item) {
	s.m.observe(it)
	s.next.Emit(it)
}

// EmitAll counts the items and passes them on together.
func (s itemSink) EmitAll(items []trace.Item) (stored func(context.Context) error) {
	for _, it := range items {
		s.m.observe(it)
	}
	return trace.EmitAll(s.next, items)
}

func num(d map[string]any, k string) (float64, bool) {
	switch v := d[k].(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

func text(d map[string]any, k string) string {
	s, _ := d[k].(string)
	return s
}

func (m *Metrics) observe(it trace.Item) {
	f := m.items
	d, _ := it.Data.(map[string]any)
	op := it.Trace
	switch it.Type {
	case "front.output":
		f.frontTurns.WithLabelValues(op, "ok").Inc()
		if v, ok := num(d, "first_words_ms"); ok && v > 0 {
			f.frontFirstWords.WithLabelValues(op, "ok").Observe(v / 1000)
		}
		if v, ok := num(d, "total_ms"); ok {
			f.frontTurn.WithLabelValues(op, "ok").Observe(v / 1000)
		}
	case "front.problem":
		f.frontTurns.WithLabelValues(op, "problem").Inc()
	case "brain.turn_end":
		f.brainTurns.WithLabelValues(op).Inc()
	case "brain.session":
		f.brainSessions.WithLabelValues(op).Inc()
	case "brain.end":
		f.brainSessions.WithLabelValues(op).Dec()
	case "telegram.message":
		f.tgMessages.WithLabelValues(text(d, "direction"), text(d, "kind")).Inc()
	case "telegram.call":
		dir, id := text(d, "direction"), d["call"]
		switch text(d, "state") {
		case "connected":
			f.mu.Lock()
			f.connected[id] = true
			f.mu.Unlock()
			f.tgCallsActive.Inc()
		case "declined":
			f.tgCalls.WithLabelValues(dir, "declined").Inc()
		case "ended":
			f.mu.Lock()
			was := f.connected[id]
			delete(f.connected, id)
			f.mu.Unlock()
			result := "not_connected"
			if was {
				result = "connected"
				f.tgCallsActive.Dec()
				if v, ok := num(d, "duration_s"); ok {
					f.tgCallSeconds.WithLabelValues(dir, result).Observe(v)
				}
			}
			f.tgCalls.WithLabelValues(dir, result).Inc()
		}
	}
}
