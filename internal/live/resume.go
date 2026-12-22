package live

import (
	"context"
	"encoding/json"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// Resuming after a restart: what reached an operator's Front but got no
// answer, because wisp stopped during the turn, is handed to the Front
// again once its gateway is back, so the operator isn't left waiting. So are
// the brain's notes after a setup change, whose turns it cuts too (the
// operator's own are waited for). The brain gives its cut turns their wakes
// again itself (brain.restore).
var (
	// resumeWindow is how far back an unanswered message or note is still
	// worth answering.
	resumeWindow = 15 * time.Minute
	// gatewayWait bounds the wait for a source's gateway to come back.
	gatewayWait = 2 * time.Minute
)

// maxTries is how many times the Front is given one message or note.
const maxTries = 3

// pending is a message or a note that got no block.
type pending struct {
	operator string
	msg      *front.Msg
	note     *front.Note
	channel  string
}

// unanswered returns the operator messages and brain notes of the last
// resumeWindow, from before the start of the assistant (before: what came
// since is its own to answer), that no Front block answers (a block's re names them), in
// order, once each. A note the brain withdrew (asking for advice, the
// brain.advice item's withdrawn) never went to the Front, and is not to. One the Front was given maxTries times already (it
// failed each time) is left.
func (m *Manager) unanswered(ctx context.Context, operator string, now, before time.Time) ([]pending, error) {
	rows, err := m.cfg.DB.Read().QueryContext(ctx, `SELECT i.type, i.source, i.data,
		(SELECT count(*) FROM items x WHERE x.trace = i.trace AND x.type = i.type
			AND json_extract(x.data, '$.id') = COALESCE(json_extract(i.data, '$.id'), json_extract(i.data, '$.ID')))
		FROM items i
		LEFT JOIN conversations c ON c.id = i.conversation
		WHERE i.trace = ? AND i.ts >= ? AND i.ts < ? AND COALESCE(c.playground, 0) = 0
		AND (i.type = 'operator.message' AND json_extract(i.data, '$.id') IS NOT NULL
			OR i.type = 'brain.note' AND json_extract(i.data, '$.ID') IS NOT NULL)
		AND NOT EXISTS (SELECT 1 FROM items b WHERE b.trace = i.trace AND b.type = 'front.block' AND b.ts >= i.ts
			AND json_extract(b.data, '$.re') = COALESCE(json_extract(i.data, '$.id'), json_extract(i.data, '$.ID')))
		AND NOT EXISTS (SELECT 1 FROM items w, json_each(w.data, '$.withdrawn') j
			WHERE w.trace = i.trace AND w.type = 'brain.advice' AND w.ts >= i.ts
			AND j.value = json_extract(i.data, '$.ID'))
		ORDER BY i.id`, operator, now.Add(-resumeWindow).UnixMilli(), before.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pending
	done := map[string]bool{}
	for rows.Next() {
		var typ, source, data string
		var tries int // the Front's items for it: one per time it was given
		if err := rows.Scan(&typ, &source, &data, &tries); err != nil {
			return nil, err
		}
		if tries >= maxTries {
			continue
		}
		p := pending{operator: operator}
		switch typ {
		case "operator.message":
			var d struct {
				ID      string    `json:"id"`
				Text    string    `json:"text"`
				At      time.Time `json:"at"`
				STTConf float64   `json:"stt_conf"`
			}
			if json.Unmarshal([]byte(data), &d) != nil || d.ID == "" || done[d.ID] {
				continue
			}
			done[d.ID] = true
			p.msg = &front.Msg{ID: d.ID, Source: source, Text: d.Text, At: d.At, STTConf: d.STTConf}
		default:
			var n front.Note
			if json.Unmarshal([]byte(data), &n) != nil || n.ID == "" || done[n.ID] {
				continue
			}
			done[n.ID] = true
			p.note = &n
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// resume hands the operators' unanswered messages (not with notesOnly) and
// notes to their Front again, once the gateways they need are back; before
// is when the start of their assistants began.
func (m *Manager) resume(ctx context.Context, ops []string, before time.Time, notesOnly bool) {
	m.resuming.Lock()
	defer m.resuming.Unlock()
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	for _, op := range ops {
		if m.cfg.Flush != nil {
			m.cfg.Flush() // the last blocks may be on their way
		}
		ps, err := m.unanswered(ctx, op, now, before)
		if err != nil {
			m.cfg.Log.Warn("live: resume", "operator", op, "err", err)
			continue
		}
		for _, p := range ps {
			if notesOnly && p.note == nil {
				continue
			}
			if !m.resumeOne(ctx, p) {
				return
			}
		}
	}
}

// resumeOne gives one message or note again; false when ctx ended.
func (m *Manager) resumeOne(ctx context.Context, p pending) bool {
	r, err := m.get(p.operator)
	if err != nil {
		return ctx.Err() == nil
	}
	in := front.Input{}
	what := ""
	if p.msg != nil {
		src, ok := r.a.Catalog.Source(p.msg.Source)
		if !ok || src.Live {
			return true // a call ended with the restart: nothing to answer on
		}
		p.channel = src.Channel
		in.Msgs, what = []front.Msg{*p.msg}, "message "+p.msg.ID
	} else {
		in.Notes, what = []front.Note{*p.note}, "note "+p.note.ID
	}
	if p.channel != "" && !m.waitGateway(ctx, p.channel) {
		if ctx.Err() != nil {
			return false
		}
		m.cfg.Log.Warn("live: resume: no gateway came back", "operator", p.operator, "channel", p.channel, "what", what)
		return true
	}
	m.cfg.Log.Info("live: resume: answering what the restart cut", "operator", p.operator, "what", what)
	if _, err := m.handle(ctx, p.operator, in); err != nil {
		m.cfg.Log.Warn("live: resume", "operator", p.operator, "what", what, "err", err)
	}
	return ctx.Err() == nil
}

// connecting is a gateway that stands in while the channel's own connects.
type connecting interface{ Connecting() bool }

// waitGateway waits until a gateway serves channel, one that stands in for
// the channel's own until that has connected; after gatewayWait it takes
// what there is.
func (m *Manager) waitGateway(ctx context.Context, channel string) bool {
	deadline := time.Now().Add(gatewayWait)
	for {
		m.mu.Lock()
		g, ok := m.gateways[channel]
		m.mu.Unlock()
		c, stands := g.(connecting)
		if ok && (!stands || !c.Connecting()) {
			return true
		}
		if time.Now().After(deadline) {
			return ok
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
}
