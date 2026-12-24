package live

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Resuming after a restart: what reached an operator's Front but got no
// answer, because wisp stopped during the turn, is handed to the Front
// again once its gateway is back, so the operator isn't left waiting. A note
// has no gateway of its own, so it waits for any that is still connecting.
// So are the brain's notes after a setup change, whose turns it cuts too (the
// operator's own are waited for). The brain gives its cut turns their wakes
// again itself (brain.restore).
var (
	// resumeWindow is how far back an unanswered message or note is still
	// worth answering.
	resumeWindow = 15 * time.Minute
	// homeWindow is resumeWindow for a note of a job that was asked in the iOS
	// app: its answer waits there however long wisp was down.
	homeWindow = 24 * time.Hour
	// gatewayWait bounds a resume's waits for gateways to come back, all of
	// them together.
	gatewayWait = 2 * time.Minute
)

// maxTries is how many times the Front is given one message or note.
const maxTries = 3

// droppedLine is what the operator is told of a message that was given maxTries
// times and never answered.
const droppedLine = "I couldn't answer that one: I was cut off every time I tried. Please send it again."

// pending is a message or a note that got no block.
type pending struct {
	operator string
	msg      *front.Msg
	note     *front.Note
	// plain says that the note was given maxTries times: it is passed on as it is.
	plain bool
	// dropped says that the message was given maxTries times: the operator is
	// told, once.
	dropped bool
	channel string
}

// unanswered returns the operator messages and brain notes of the last
// resumeWindow, from before the start of the assistant (before: what came
// since is its own to answer), that no Front block answers (a block's re names them), in
// order, once each. A record of a turn that never started (no short id) is no
// try. A note the brain withdrew (asking for advice, the
// brain.advice item's withdrawn) never went to the Front, and is not to. One the Front was given maxTries times already (it
// failed each time) is dropped: a message the operator was told of (an
// untaken item) is not returned again. A note of a job with a home in the app counts for
// homeWindow, and is plain then.
func (m *Manager) unanswered(ctx context.Context, operator string, now, before time.Time) ([]pending, error) {
	recent := now.Add(-resumeWindow)
	since := recent
	homes, err := m.hasHomes(ctx, operator)
	if err != nil {
		return nil, err
	}
	if homes {
		since = now.Add(-homeWindow)
	}
	rows, err := m.cfg.DB.Read().QueryContext(ctx, `SELECT i.type, i.source, i.data,
		(SELECT count(*) FROM items x WHERE x.trace = i.trace AND x.type = i.type
			AND json_extract(x.data, '$.id') = COALESCE(json_extract(i.data, '$.id'), json_extract(i.data, '$.ID'))
			AND COALESCE(json_extract(x.data, '$.short'), '') <> ''),
		i.type = 'brain.note' AND ?4 AND EXISTS (SELECT 1 FROM app_jobs j WHERE j.operator = i.trace AND j.thread = i.thread) AS home
		FROM items i
		LEFT JOIN conversations c ON c.id = i.conversation
		WHERE i.trace = ?1 AND i.ts >= ?2 AND i.ts < ?3 AND (i.ts >= ?5 OR home) AND COALESCE(c.playground, 0) = 0
		AND (i.type = 'operator.message' AND json_extract(i.data, '$.id') IS NOT NULL
			OR i.type = 'brain.note' AND json_extract(i.data, '$.ID') IS NOT NULL)
		AND NOT EXISTS (SELECT 1 FROM items b WHERE b.trace = i.trace AND b.type = 'front.block' AND b.ts >= i.ts
			AND json_extract(b.data, '$.re') = COALESCE(json_extract(i.data, '$.id'), json_extract(i.data, '$.ID')))
		AND NOT EXISTS (SELECT 1 FROM items u WHERE u.trace = i.trace AND u.type = 'gateway.untaken' AND u.ts >= i.ts
			AND json_extract(u.data, '$.id') = json_extract(i.data, '$.id'))
		AND NOT EXISTS (SELECT 1 FROM items w, json_each(w.data, '$.withdrawn') j
			WHERE w.trace = i.trace AND w.type = 'brain.advice' AND w.ts >= i.ts
			AND j.value = json_extract(i.data, '$.ID'))
		ORDER BY i.id`, operator, since.UnixMilli(), before.UnixMilli(), homes, recent.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pending
	done := map[string]bool{}
	for rows.Next() {
		var typ, source, data string
		var tries int // the Front's items for it: one per time it was given
		var home bool
		if err := rows.Scan(&typ, &source, &data, &tries, &home); err != nil {
			return nil, err
		}
		p := pending{operator: operator, plain: tries >= maxTries && home, dropped: tries >= maxTries && !home}
		switch typ {
		case "operator.message":
			var d struct {
				ID        string       `json:"id"`
				Text      string       `json:"text"`
				At        time.Time    `json:"at"`
				STTConf   float64      `json:"stt_conf"`
				ReplyTo   string       `json:"reply_to"`
				Forwarded bool         `json:"forwarded"`
				ByOther   bool         `json:"by_other"`
				Said      string       `json:"said"`
				Files     []front.File `json:"files"`
			}
			if json.Unmarshal([]byte(data), &d) != nil || d.ID == "" || done[d.ID] {
				continue
			}
			done[d.ID] = true
			p.msg = &front.Msg{ID: d.ID, Source: source, Text: d.Text, At: d.At, STTConf: d.STTConf, ReplyTo: d.ReplyTo,
				Said: d.Said, Files: d.Files, Forwarded: d.Forwarded, ByOther: d.ByOther}
		default:
			var n front.Note
			// That a job waited is stale by now: the line is made anew.
			if json.Unmarshal([]byte(data), &n) != nil || n.ID == "" || n.Waiting || done[n.ID] {
				continue
			}
			done[n.ID] = true
			p.note = &n
			if p.dropped {
				m.cfg.Log.Warn("live: resume: a note is dropped after too many tries", "operator", operator, "note", n.ID)
				continue
			}
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// hasHomes says whether any job of the operator has a home that counts: the
// setup still has the app's source.
func (m *Manager) hasHomes(ctx context.Context, operator string) (bool, error) {
	var some bool
	err := m.cfg.DB.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_jobs WHERE operator = ?)`, operator).Scan(&some)
	if err != nil || !some {
		return false, err
	}
	return setup.HasApp(ctx, m.cfg.DB.Read())
}

// over says that a question ran out or was closed: it isn't asked again, and
// the job's next note says what came of it.
func (m *Manager) over(ctx context.Context, operator string, n front.Note) bool {
	// Nor is a reminder of a question that ended.
	if n.Reminds != "" {
		q, err := m.FindNote(ctx, operator, n.Reminds)
		if err != nil {
			m.cfg.Log.Warn("live: look up a reminder's question", "operator", operator, "note", n.ID, "err", err)
		}
		return q.ID != "" && m.over(ctx, operator, q)
	}
	if n.Kind != front.NoteAsk {
		return false
	}
	if !n.Expires.IsZero() && !n.Expires.After(m.cfg.Now()) {
		return true
	}
	end, err := m.storedValue(ctx, askEndQuery, operator, n.ID)
	if err != nil {
		m.cfg.Log.Warn("live: look up how a question ended", "operator", operator, "note", n.ID, "err", err)
	}
	return end != ""
}

// resume hands the operators' unanswered messages (not with notesOnly) and
// notes to their Front again, once the gateways they need are back; before
// is when the start of their assistants began. A stop or a setup change ends
// its wait for a gateway; what is left then goes to the next resume.
func (m *Manager) resume(ctx context.Context, ops []string, before time.Time, notesOnly bool) {
	// Taken before the lock: waiting for an earlier resume ages nothing.
	now := time.Now()
	m.resuming.Lock()
	defer m.resuming.Unlock()
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	gen := m.gen
	m.mu.Unlock()
	wait, cancel := context.WithDeadline(gen, time.Now().Add(gatewayWait))
	defer cancel()
	telegram := true
	if d, err := setup.Load(ctx, m.cfg.DB); err == nil {
		telegram = d.Telegram.Enabled
	}
	for i, op := range ops {
		if m.cfg.Flush != nil {
			m.cfg.Flush() // the last blocks may be on their way
		}
		ps, err := m.unanswered(ctx, op, now, before)
		if err != nil {
			m.cfg.Log.Warn("live: resume", "operator", op, "err", err)
			continue
		}
		for _, p := range ps {
			if p.note == nil && notesOnly && !m.messagesLeft[op] {
				continue
			}
			if !m.resumeOne(ctx, gen, wait, p, telegram) {
				if !notesOnly {
					for _, left := range ops[i:] {
						m.messagesLeft[left] = true
					}
				}
				return
			}
		}
		delete(m.messagesLeft, op)
	}
}

// resumeOne gives one message or note again, once wait has its gateways;
// false when ctx ended, or a stop or a setup change ended gen meanwhile.
func (m *Manager) resumeOne(ctx, gen, wait context.Context, p pending, telegram bool) bool {
	r, err := m.get(p.operator)
	if err != nil {
		return ctx.Err() == nil && gen.Err() == nil
	}
	in := front.Input{}
	what := ""
	if p.msg != nil {
		src, ok := r.a.Catalog.Source(p.msg.Source)
		if !ok || src.Live {
			if p.dropped {
				m.cfg.Log.Warn("live: resume: a message is dropped after too many tries", "operator", p.operator, "message", p.msg.ID)
			}
			return true // a call ended with the restart: nothing to answer on
		}
		p.channel = src.Channel
		if m.keepsInbox(p.channel) {
			return true // its gateway gives it again
		}
		in.Msgs, what = []front.Msg{*p.msg}, "message "+p.msg.ID
	} else {
		in.Notes, in.Plain, what = []front.Note{*p.note}, p.plain, "note "+p.note.ID
	}
	if p.channel != "" {
		switch ok := m.waitGateway(wait, p.channel); {
		case interrupted(wait):
			return false
		case !ok:
			m.cfg.Log.Warn("live: resume: no gateway came back", "operator", p.operator, "channel", p.channel, "what", what)
			return true
		}
	} else {
		// The Front picks where to tell it: every channel that may still
		// reach the operator has to be there.
		for _, channel := range m.channels() {
			if channel == "telegram" && (!telegram || r.a.Operator.Telegram == "") {
				continue
			}
			m.waitGateway(wait, channel)
			if interrupted(wait) {
				return false
			}
		}
	}
	if p.note != nil && m.over(ctx, p.operator, *p.note) {
		return true
	}
	if p.dropped {
		m.drop(ctx, r, *p.msg)
		return ctx.Err() == nil && gen.Err() == nil
	}
	m.cfg.Log.Info("live: resume: answering what the restart cut", "operator", p.operator, "what", what)
	if _, err := m.handle(ctx, p.operator, in); err != nil {
		m.cfg.Log.Warn("live: resume", "operator", p.operator, "what", what, "err", err)
	}
	// A setup change made meanwhile has closed the assistants: what is left
	// goes to the next resume.
	return ctx.Err() == nil && gen.Err() == nil
}

// drop tells the operator that a message is given up, and records it so that
// they are told once.
func (m *Manager) drop(ctx context.Context, r *run, msg front.Msg) {
	m.cfg.Log.Warn("live: resume: a message is dropped after too many tries", "operator", r.a.Operator.ID, "message", msg.ID)
	done := m.beginTurn()
	defer done()
	now := time.Now()
	turn := trace.NewID(now)
	d := r.to(front.Delivery{Kind: front.KindReply, Re: msg.ID, Text: droppedLine, N: 1}, msg.Source)
	m.send(context.WithoutCancel(ctx), r, front.Output{Turn: turn, Deliveries: []front.Delivery{d}})
	m.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: r.a.Operator.ID, Span: turn, Source: msg.Source,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "live"}, Type: front.ItemUntaken, Data: front.UntakenData(msg, droppedLine)})
}

// keepsInbox says that the channel's gateway is an Inbox.
func (m *Manager) keepsInbox(channel string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.gateways[channel].(Inbox)
	return ok
}

// connecting is a gateway that stands in while the channel's own connects.
type connecting interface{ Connecting() bool }

// channels are those with a gateway.
func (m *Manager) channels() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.gateways))
}

// interrupted says that a stop or a setup change ended a resume's wait, not
// its time limit.
func interrupted(wait context.Context) bool { return errors.Is(wait.Err(), context.Canceled) }

// waitGateway waits until a gateway serves channel, one that stands in for
// the channel's own until that has connected; once wait ends it takes what
// there is.
func (m *Manager) waitGateway(wait context.Context, channel string) bool {
	for {
		m.mu.Lock()
		g, ok := m.gateways[channel]
		m.mu.Unlock()
		c, stands := g.(connecting)
		if ok && (!stands || !c.Connecting()) {
			return true
		}
		select {
		case <-wait.Done():
			return ok
		case <-time.After(250 * time.Millisecond):
		}
	}
}
