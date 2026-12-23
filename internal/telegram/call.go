package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/telegram/ntg"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// recognizerBatch is how much of the other side's audio goes to the
// recognizer at once.
const recognizerBatch = 10 // frames: 100 ms

// call is one voice call with an operator.
type call struct {
	g        *Gateway
	id       int32
	user     int64
	op       persona.Operator
	outgoing bool
	opening  string // an outgoing call's first line
	opened   func() // called once that has been played

	ctx    context.Context
	cancel context.CancelFunc
	in     chan []int16 // the other side's frames, for the recognizer

	mu        sync.Mutex
	media     Media
	created   time.Time
	connected time.Time
	live      bool
	spoke     bool // the operator spoke
	queue     []int16
	lines     []line          // in queue, what is to be told of once it has been played
	cuts      int             // how often what was playing was cut
	down      map[string]bool // sides a system line said are down
	timers    []*time.Timer
	ended     bool
	recog     bool
	over      chan struct{} // closed once end has cleaned up
}

// line is something said in a call: left is how many samples are still to be
// played until all of it has been.
type line struct {
	left   int
	played func()
}

func (g *Gateway) newCall(id int32, user int64, op persona.Operator, outgoing bool, opening string, opened func()) *call {
	ctx, cancel := context.WithCancel(context.Background())
	c := &call{g: g, id: id, user: user, op: op, outgoing: outgoing, opening: opening, opened: opened, ctx: ctx, cancel: cancel,
		in: make(chan []int16, 500), down: map[string]bool{}, created: g.cfg.Now(), over: make(chan struct{})}
	g.mu.Lock()
	g.calls[id] = c
	g.byOp[op.ID] = c
	g.mu.Unlock()
	return c
}

func (c *call) item(state string, data map[string]any) {
	c.itemAt(c.g.cfg.Now(), state, data)
}

func (c *call) itemAt(at time.Time, state string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	data["state"], data["call"] = state, c.id
	data["direction"] = "in"
	if c.outgoing {
		data["direction"] = "out"
	}
	c.g.emitAt(at, c.op.ID, "", SourceCall, "telegram.call", data)
}

func (c *call) target(turn string) voice.Target {
	return voice.Target{Operator: c.op.ID, Source: SourceCall, Span: turn, Sink: c.g.sink()}
}

func (c *call) after(d time.Duration, f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return
	}
	c.timers = append(c.timers, time.AfterFunc(d, f))
}

// callUpdate follows TDLib's view of a call.
func (g *Gateway) callUpdate(ctx context.Context, tc td.Call) {
	g.mu.Lock()
	c := g.calls[tc.ID]
	g.mu.Unlock()
	switch tc.StateType() {
	case "callStatePending":
		if c != nil || tc.Outgoing {
			return
		}
		g.incoming(ctx, tc)
	case "callStateReady":
		if c == nil {
			return
		}
		r, err := td.ReadyOf(tc.State)
		if err != nil {
			c.hangup(ctx, "the call's parameters did not read: "+err.Error())
			return
		}
		c.connect(r)
	case "callStateDiscarded", "callStateError":
		if c != nil {
			c.end(discardReason(tc.State))
		}
	}
}

func discardReason(state json.RawMessage) string {
	var s struct {
		Type   string `json:"@type"`
		Reason struct {
			Type string `json:"@type"`
		} `json:"reason"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(state, &s)
	if s.Type == "callStateError" {
		return "error: " + s.Error.Message
	}
	switch s.Reason.Type {
	case "callDiscardReasonHungUp":
		return "hung up"
	case "callDiscardReasonDeclined":
		return "declined"
	case "callDiscardReasonMissed":
		return "missed"
	case "callDiscardReasonDisconnected":
		return "disconnected"
	}
	return "ended"
}

func (g *Gateway) incoming(ctx context.Context, tc td.Call) {
	op, ok := g.operator(tc.UserID)
	if !ok {
		g.emit("", "", SourceCall, "telegram.ignored", map[string]any{"user": tc.UserID, "kind": "call", "why": "not an operator"})
		_ = g.cfg.Client.DiscardCall(ctx, tc.ID, td.Discard{})
		return
	}
	g.mu.Lock()
	busy, down := g.byOp[op.ID] != nil, g.down[tc.UserID]
	g.mu.Unlock()
	starting := g.cfg.Assistants.Starting(op.ID)
	if busy || down || starting || g.cfg.Calls == nil {
		why := "another call is going"
		switch {
		case g.cfg.Calls == nil:
			why = "calls are off (NTgCalls is not loaded)"
		case down:
			why = "the assistant isn't running"
		case starting:
			why = startingWhy
		}
		g.emit(op.ID, "", SourceCall, "telegram.call", map[string]any{"state": "declined", "direction": "in", "reason": why})
		_ = g.cfg.Client.DiscardCall(ctx, tc.ID, td.Discard{})
		if why == startingWhy {
			g.sayStarting(context.WithoutCancel(ctx), op, tc.ID)
		}
		return
	}
	c := g.newCall(tc.ID, tc.UserID, op, false, "", nil)
	c.item("ringing", nil)
	if err := g.cfg.Client.AcceptCall(ctx, tc.ID); err != nil {
		c.end("accept failed: " + err.Error())
		return
	}
	c.item("accepted", nil)
}

const (
	startingWhy  = "the assistant is still starting"
	startingLine = "I'm still starting. Please call again in a moment."
)

// sayStarting tells the operator in the chat why their call was declined, once
// per call: TDLib may report a pending call again before it is discarded. It
// doesn't go through the inbox, which may be waiting for that same start.
func (g *Gateway) sayStarting(ctx context.Context, op persona.Operator, id int32) {
	g.mu.Lock()
	told := g.declined[op.ID] == id
	g.declined[op.ID] = id
	g.mu.Unlock()
	if !told {
		go g.tell(ctx, op, startingLine)
	}
}

// dial calls the operator; d's text is the first line once they answer, or a
// chat message, or one in the iOS app when that is d.Home, when they don't.
func (g *Gateway) dial(ctx context.Context, op persona.Operator, note string, d front.Delivery, turn string) error {
	text := d.Text
	if g.cfg.Calls == nil {
		return errors.New("telegram: calls are off (NTgCalls is not loaded)")
	}
	user, ok := g.userID(op.ID)
	if !ok {
		return ErrNotResolved
	}
	id, err := g.cfg.Client.CreateCall(ctx, user)
	if err != nil {
		return err
	}
	c := g.newCall(id, user, op, true, text, func() { d.Arrived(d.Target) })
	c.item("ringing", map[string]any{"opening": fold(text)})
	c.after(g.cfg.Settings.Ring(), func() {
		c.mu.Lock()
		answered := !c.connected.IsZero()
		c.mu.Unlock()
		if answered {
			return
		}
		c.hangup(context.Background(), "no answer")
		if d.Home != "" {
			if err := g.cfg.Assistants.CallHome(context.Background(), op.ID, d, turn); err != nil {
				g.problem(op.ID, d.Home, "send the unanswered call's line", err)
			}
			return
		}
		g.cfg.Assistants.Emit(front.Companion(op.ID, turn, d, SourceChat))
		if err := g.send(context.Background(), op, SourceChat, "", note, text, func() { d.Arrived(SourceChat) }); err != nil {
			g.problem(op.ID, SourceChat, "send the unanswered call's line", err)
		}
	})
	return nil
}

func (c *call) connect(r td.Ready) {
	m, err := c.g.cfg.Calls.Open(c.user, MediaEvents{
		Frames: func(pcm []int16) {
			select {
			case c.in <- pcm:
			default: // the recognizer is behind: drop rather than block the library
			}
		},
		Signal: func(data []byte) {
			go func() {
				if err := c.g.cfg.Client.SendCallSignalingData(c.ctx, c.id, data); err != nil && c.ctx.Err() == nil {
					c.g.cfg.Log.Warn("telegram: call signalling", "err", err)
				}
			}()
		},
		State: func(s ntg.ConnectionState) {
			switch s {
			case ntg.Connected:
				go c.onConnected()
			case ntg.Failed, ntg.Timeout:
				go c.hangup(context.Background(), "the connection "+s.String())
			}
		},
	})
	if err != nil {
		c.hangup(c.ctx, "the call's media did not start: "+err.Error())
		return
	}
	c.mu.Lock()
	c.media = m
	c.mu.Unlock()
	if err := m.Connect(r, c.outgoing); err != nil {
		c.hangup(c.ctx, "the call did not connect: "+err.Error())
	}
}

// signal passes the other side's signalling to the media.
func (c *call) signal(data []byte) {
	c.mu.Lock()
	m := c.media
	c.mu.Unlock()
	if m != nil {
		if err := m.Signal(data); err != nil {
			c.g.cfg.Log.Warn("telegram: call signalling in", "err", err)
		}
	}
}

// onConnected starts the call's speech once the media connects.
func (c *call) onConnected() {
	c.mu.Lock()
	if c.ended || !c.connected.IsZero() {
		c.mu.Unlock()
		return
	}
	c.connected = c.g.cfg.Now()
	at, ring := c.connected, c.connected.Sub(c.created)
	c.mu.Unlock()
	svc := c.g.cfg.Voice.Get()
	canHear := svc != nil && svc.CanHear() && svc.Recognizer() != nil
	canSpeak := svc != nil && svc.CanSpeak()
	connected := map[string]any{"setup_ms": ring.Milliseconds()}
	if canHear {
		// The call's conversation starts as it connects, and the connected
		// item is its first (queued after the live state, which starts it).
		c.setLive(true)
		c.g.inbox(c.op.ID, func() { c.itemAt(at, "connected", connected) })
	} else {
		c.itemAt(at, "connected", connected) // a call it can't hear never reaches the assistant
	}
	go c.player()
	if !canHear {
		c.sideDown("stt")
	} else {
		c.listen()
	}
	if !canSpeak {
		c.sideDown("tts")
	}
	if c.outgoing {
		if canSpeak && c.opening != "" {
			if err := c.say(c.ctx, "", c.opening, c.opened); err != nil {
				c.g.cfg.Log.Warn("telegram: the call's opening line", "err", err)
			}
		}
		return
	}
	if !canHear || !canSpeak {
		return // no greeting: the system line says why, then the call ends
	}
	// The phone needs a moment before it plays audio: the greeting waits
	// greet_after, and only if the operator hasn't spoken first.
	c.after(c.g.cfg.Settings.Greet(), c.greet)
}

// greet plays one of the persona's greetings (a stored line once it has
// been made) and tells the Front what it said.
func (c *call) greet() {
	if c.hasSpoken() {
		return
	}
	svc := c.g.cfg.Voice.Get()
	if svc == nil || !svc.CanSpeak() {
		return
	}
	sp, text, err := svc.Greet(c.ctx, c.target(""), c.g.cfg.Assistants.Greetings(c.op.ID))
	if err != nil {
		if !errors.Is(err, voice.ErrNothingToSay) && c.ctx.Err() == nil {
			c.g.cfg.Log.Warn("telegram: the call's greeting", "err", err)
		}
		return
	}
	if c.hasSpoken() {
		return // they spoke while it was being made
	}
	c.play(sp.Line.Audio)
	c.g.inbox(c.op.ID, func() {
		if err := c.g.cfg.Assistants.Greeted(context.Background(), c.op.ID, SourceCall, text); err != nil {
			c.g.problem(c.op.ID, SourceCall, "tell the Front the call's greeting", err)
		}
	})
}

func (c *call) hasSpoken() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spoke
}

// setLive makes the call live for the assistant (once, in the operator's
// input order).
func (c *call) setLive(active bool) {
	c.mu.Lock()
	if c.live == active {
		c.mu.Unlock()
		return
	}
	c.live = active
	c.mu.Unlock()
	if active {
		c.g.cfg.claims.callOn(c.op.ID, c)
	}
	c.g.inbox(c.op.ID, func() {
		if !active && !c.g.cfg.claims.callOff(c.op.ID, c) {
			return
		}
		if _, err := c.g.cfg.Assistants.SetLive(context.Background(), c.op.ID, SourceCall, active); err != nil {
			c.g.problem(c.op.ID, SourceCall, "the call's live state", err)
		}
	})
}

// sideDown plays the system line saying a side is down and ends the call
// after down_hangup, unless the side works again by then.
func (c *call) sideDown(side string) {
	c.mu.Lock()
	if c.down[side] || c.ended {
		c.mu.Unlock()
		return
	}
	c.down[side] = true
	c.mu.Unlock()
	svc := c.g.cfg.Voice.Get()
	name, what := voice.LineSTTDown, "speech to text is down"
	if side == "tts" {
		name, what = voice.LineTTSDown, "text to speech is down"
	}
	var sp voice.Spoken
	var hangAfter time.Duration
	if svc != nil {
		sp, hangAfter = svc.System(c.ctx, name), svc.Settings().Hangup()
	} else {
		sp = voice.Spoken{Line: &speech.Line{Audio: voice.Tone(name)}}
		hangAfter = voice.Settings{}.Hangup()
	}
	c.play(sp.Line.Audio)
	c.item("degraded", map[string]any{"side": side, "reason": what, "line": sp.LineID, "hangup_after_ms": hangAfter.Milliseconds()})
	c.after(sp.Line.Audio.Duration()+hangAfter, func() {
		svc := c.g.cfg.Voice.Get()
		back := svc != nil && (side == "stt" && svc.CanHear() && svc.Recognizer() != nil || side == "tts" && svc.CanSpeak())
		if back {
			c.mu.Lock()
			c.down[side] = false
			c.mu.Unlock()
			c.item("recovered", map[string]any{"side": side})
			if side == "stt" {
				c.listen()
			}
			return
		}
		c.hangup(context.Background(), what)
	})
}

// listen runs the recognizer on the other side's audio.
func (c *call) listen() {
	c.mu.Lock()
	if c.recog || c.ended {
		c.mu.Unlock()
		return
	}
	c.recog = true
	c.mu.Unlock()
	svc := c.g.cfg.Voice.Get()
	go func() {
		defer func() {
			c.mu.Lock()
			c.recog = false
			c.mu.Unlock()
		}()
		st, err := svc.Recognizer().Recognize(c.ctx)
		if err != nil {
			if c.ctx.Err() == nil {
				svc.Problem(c.target(""), "stt", err, "call: "+what("stt"))
				c.sideDown("stt")
			}
			return
		}
		defer func() { _ = st.Close() }()
		go c.feed(st)
		// An utterance: from the first sign of speech to its final
		// transcript (some recognizers send no speech-start event: the first
		// partial transcript stands in).
		var start, lastPartial time.Time
		for ev, err := range st.Events(c.ctx) {
			if err != nil {
				if c.ctx.Err() == nil && !errors.Is(err, speech.ErrSessionEnded) {
					svc.Problem(c.target(""), "stt", err, "call: "+what("stt"))
					c.sideDown("stt")
				}
				return
			}
			switch ev.Kind {
			case speech.SpeechStarted:
				if start.IsZero() || lastPartial.IsZero() {
					start = time.Now() // again without words since: the last one was a noise
				}
				c.bargeIn()
			case speech.Partial:
				now := time.Now()
				if start.IsZero() {
					start = now
				}
				lastPartial = now
			case speech.Final:
				text := strings.TrimSpace(ev.Text)
				if text == "" {
					continue
				}
				now := time.Now()
				began := now
				if !start.IsZero() {
					began = start
				}
				var tm voice.LiveTiming
				if !start.IsZero() {
					tm.Speech = now.Sub(start)
				}
				if !lastPartial.IsZero() {
					tm.Commit = now.Sub(lastPartial)
				}
				start, lastPartial = time.Time{}, time.Time{}
				svc.HeardLive(c.target(""), text, ev.Language, tm)
				c.heard(text, began)
			}
		}
	}()
}

func what(side string) string {
	if side == "tts" {
		return "text to speech is down"
	}
	return "speech to text is down"
}

// feed writes the other side's audio to the recognizer in batches.
func (c *call) feed(st speech.RecognitionStream) {
	var batch []int16
	n := 0
	for {
		select {
		case <-c.ctx.Done():
			return
		case f := <-c.in:
			batch = append(batch, f...)
			n++
			if n < recognizerBatch {
				continue
			}
			if err := st.Write(c.ctx, audio.PCM{Rate: CallRate, Samples: batch}); err != nil {
				return
			}
			batch, n = nil, 0
		}
	}
}

var seq struct {
	sync.Mutex
	n int64
}

// heard passes on what the operator said, from at on.
func (c *call) heard(text string, at time.Time) {
	c.mu.Lock()
	c.spoke = true
	c.mu.Unlock()
	c.setLive(true)
	seq.Lock()
	seq.n++
	id := "tgc-" + strconv.Itoa(int(c.id)) + "-" + strconv.FormatInt(seq.n, 10)
	seq.Unlock()
	sent := c.g.cfg.Now() // once it was all said
	c.g.inbox(c.op.ID, func() {
		c.g.say(context.Background(), c.op, front.Msg{ID: id, Source: SourceCall, Text: text, At: at}, sent)
	})
}

// say speaks a reply into the call. With text to speech down it fails, so
// the reply goes to the chat, and the call ends after the system line. played,
// if not nil, is called once all of it has been played, and not when the
// operator or the end of the call cut it.
func (c *call) say(ctx context.Context, turn, text string, played func()) error {
	c.mu.Lock()
	ttsDown, cuts := c.down["tts"], c.cuts
	c.mu.Unlock()
	svc := c.g.cfg.Voice.Get()
	if ttsDown || svc == nil || !svc.CanSpeak() {
		c.sideDown("tts")
		return errors.New("telegram: text to speech is down; the reply goes to the chat")
	}
	// Streamed: the reply starts playing with its first audio, not once it
	// has all been made.
	_, err := svc.SpeakStream(ctx, c.target(turn), text, c.play)
	if errors.Is(err, voice.ErrNothingToSay) {
		return nil
	}
	if err != nil {
		c.sideDown("tts")
		return err
	}
	if played != nil {
		c.mu.Lock()
		if c.cuts == cuts {
			// Without a sample left the next frame tells of it.
			c.lines = append(c.lines, line{len(c.queue), played})
		}
		c.mu.Unlock()
	}
	return nil
}

func (c *call) play(p audio.PCM) {
	if p.Rate != CallRate {
		p = p.Resample(CallRate)
	}
	if svc := c.g.cfg.Voice.Get(); svc != nil {
		p = voice.Louder(p, svc.Settings().Gain())
	}
	c.mu.Lock()
	c.queue = append(c.queue, p.Samples...)
	c.mu.Unlock()
}

// bargeIn stops what is playing when the operator starts speaking.
func (c *call) bargeIn() {
	c.mu.Lock()
	playing := len(c.queue) > 0
	c.queue = nil
	if playing {
		c.lines = nil
		c.cuts++
	}
	c.mu.Unlock()
	if playing {
		c.item("barge_in", nil)
	}
}

// player sends a frame every 10 ms: what is queued, else silence.
func (c *call) player() {
	t := time.NewTicker(FrameLength)
	defer t.Stop()
	silence := make([]int16, FrameSize)
	frame := make([]int16, FrameSize)
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
		m := c.media
		out := silence
		var played []func()
		for len(c.lines) > 0 && c.lines[0].left <= 0 {
			played = append(played, c.lines[0].played)
			c.lines = c.lines[1:]
		}
		if len(c.queue) > 0 {
			n := copy(frame, c.queue)
			clear(frame[n:])
			c.queue = c.queue[n:]
			out = frame
			for i := range c.lines {
				c.lines[i].left -= n
			}
		}
		c.mu.Unlock()
		for _, f := range played {
			f()
		}
		if m != nil {
			if err := m.Send(out); err != nil && c.ctx.Err() == nil {
				c.g.cfg.Log.Debug("telegram: send a frame", "err", err)
			}
		}
	}
}

// hangupAfter is how long a call stays up after its last line has played,
// so the line isn't cut off at the other end.
const hangupAfter = 800 * time.Millisecond

// hangupAfterPlaying ends the call once what is queued has played (at most
// a minute's wait).
func (c *call) hangupAfterPlaying(reason string) {
	deadline := time.Now().Add(time.Minute)
	for {
		c.mu.Lock()
		left, ended := len(c.queue), c.ended
		c.mu.Unlock()
		if ended {
			return
		}
		if left == 0 || time.Now().After(deadline) {
			break
		}
		select {
		case <-c.ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
	select {
	case <-c.ctx.Done():
		return
	case <-time.After(hangupAfter):
	}
	c.hangup(context.Background(), reason)
}

// hangup ends the call from this side.
func (c *call) hangup(ctx context.Context, reason string) {
	c.mu.Lock()
	ended := c.ended
	dur := 0
	if !c.connected.IsZero() {
		dur = int(c.g.cfg.Now().Sub(c.connected).Seconds())
	}
	c.mu.Unlock()
	if ended {
		return
	}
	if err := c.g.cfg.Client.DiscardCall(ctx, c.id, td.Discard{Duration: dur}); err != nil {
		c.g.cfg.Log.Warn("telegram: hang up", "err", err)
	}
	c.end(reason)
}

// end cleans up after the call, whoever ended it.
func (c *call) end(reason string) {
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		return
	}
	c.ended = true
	for _, t := range c.timers {
		t.Stop()
	}
	m, live := c.media, c.live
	dur := time.Duration(0)
	if !c.connected.IsZero() {
		dur = c.g.cfg.Now().Sub(c.connected)
	}
	c.mu.Unlock()
	c.cancel()
	if m != nil {
		_ = m.Close()
	}
	c.item("ended", map[string]any{"reason": reason, "duration_s": int(dur.Seconds())})
	if live {
		// Also from a gateway that is closing: otherwise the assistants would
		// think the call goes on.
		c.g.lastInput(c.op.ID, func() {
			if !c.g.cfg.claims.callOff(c.op.ID, c) {
				return
			}
			if _, err := c.g.cfg.Assistants.SetLive(context.Background(), c.op.ID, SourceCall, false); err != nil {
				c.g.problem(c.op.ID, SourceCall, "end the call's live state", err)
			}
		})
	}
	// Only now: Close finds a call that hasn't told the assistants yet.
	c.g.mu.Lock()
	delete(c.g.calls, c.id)
	if c.g.byOp[c.op.ID] == c {
		delete(c.g.byOp, c.op.ID)
	}
	c.g.mu.Unlock()
	close(c.over)
}
