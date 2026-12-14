package obs

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

type collect []trace.Item

func (c *collect) Emit(it trace.Item) { *c = append(*c, it) }

func TestItemMetrics(t *testing.T) {
	m, err := NewMetrics("test", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var next collect
	s := m.Items(&next)
	emit := func(typ string, d map[string]any) { s.Emit(trace.Item{Trace: "me", Type: typ, Data: d}) }
	emit("front.output", map[string]any{"first_words_ms": 800.0, "total_ms": 2100.0})
	emit("front.output", map[string]any{"first_words_ms": 600.0, "total_ms": 1500.0})
	emit("front.problem", map[string]any{"problem": "x"})
	emit("brain.session", nil)
	emit("brain.turn_end", nil)
	emit("telegram.message", map[string]any{"direction": "in", "kind": "text"})
	emit("telegram.call", map[string]any{"state": "ringing", "direction": "in", "call": int32(7)})
	emit("telegram.call", map[string]any{"state": "connected", "direction": "in", "call": int32(7)})
	if v := value(t, m.items.tgCallsActive); v != 1 {
		t.Fatalf("active %v", v)
	}
	emit("telegram.call", map[string]any{"state": "ended", "direction": "in", "call": int32(7), "duration_s": 42})
	emit("telegram.call", map[string]any{"state": "ended", "direction": "out", "call": int32(8), "duration_s": 0})

	if len(next) != 10 {
		t.Fatalf("passed on %d items", len(next))
	}
	for name, c := range map[string]struct{ got, want float64 }{
		"turns ok":          {value(t, m.items.frontTurns.WithLabelValues("me", "ok")), 2},
		"turns problem":     {value(t, m.items.frontTurns.WithLabelValues("me", "problem")), 1},
		"brain turns":       {value(t, m.items.brainTurns.WithLabelValues("me")), 1},
		"brain sessions":    {value(t, m.items.brainSessions.WithLabelValues("me")), 1},
		"messages":          {value(t, m.items.tgMessages.WithLabelValues("in", "text")), 1},
		"calls connected":   {value(t, m.items.tgCalls.WithLabelValues("in", "connected")), 1},
		"calls unconnected": {value(t, m.items.tgCalls.WithLabelValues("out", "not_connected")), 1},
		"active":            {value(t, m.items.tgCallsActive), 0},
	} {
		if c.got != c.want {
			t.Errorf("%s: %v, want %v", name, c.got, c.want)
		}
	}
	var h dto.Metric
	if err := m.items.frontFirstWords.WithLabelValues("me", "ok").(prometheus.Histogram).Write(&h); err != nil ||
		h.GetHistogram().GetSampleCount() != 2 {
		t.Errorf("first words: %v %v", h.GetHistogram().GetSampleCount(), err)
	}
}

func value(t *testing.T, c prometheus.Metric) float64 {
	t.Helper()
	var d dto.Metric
	if err := c.Write(&d); err != nil {
		t.Fatal(err)
	}
	if d.Counter != nil {
		return d.GetCounter().GetValue()
	}
	return d.GetGauge().GetValue()
}
