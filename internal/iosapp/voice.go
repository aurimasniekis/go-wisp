package iosapp

import (
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// Voice messages both ways (docs/ios-app.md, "Voice messages", and
// docs/voice.md).

const (
	// hearing is how many voice messages of one operator are transcribed at
	// once, and how many the whole server decodes at once.
	hearing = 2
	// hearRate is the rate a voice message is decoded to for speech to text.
	hearRate = 16000
	// hearLimit and speakLimit bound all of a transcript and of making a
	// spoken answer, also with a provider that pays no heed to being cut.
	hearLimit  = 2 * time.Minute
	speakLimit = 2 * time.Minute
	// loadWait is how long a spoken answer waits for the voice settings to be
	// loaded at a start before it goes as text.
	loadWait = 10 * time.Second
	// laterLimit is how long, from its first try, a voice message whose file
	// can't be read for the moment is tried again.
	laterLimit = 10 * time.Minute
)

// The lines for a voice message that gave no words.
const (
	lineUnavailable = "I can't listen to voice notes right now. Send me a text instead."
	lineUnreadable  = "I couldn't open that voice note. Could you send it again, or type it?"
	lineEmpty       = "I couldn't make out any words in that voice note."
)

// listen transcribes the operator's voice messages as they arrive, beside
// whatever turn runs.
func (o *dispatcher) listen() {
	type end struct {
		id             int64
		later, missing bool
		at             time.Time // when the try began
	}
	running := map[int64]bool{}
	// first is when each voice message that isn't through was first tried.
	first := map[int64]time.Time{}
	// gone is since when the file store has been missing: what waits counts
	// from then, so that the waits don't add up.
	var gone time.Time
	over := make(chan end, hearing)
	var wg sync.WaitGroup
	defer wg.Wait()
	for o.g.ctx.Err() == nil {
		changed := o.g.cfg.App.Changed(o.operator) // before the look, so that nothing falls in between
		var again <-chan time.Time
		rows, err := o.g.cfg.App.Unheard(o.g.ctx, o.operator, hearing+len(running))
		switch {
		case err != nil:
			if o.g.ctx.Err() == nil {
				o.g.log.Warn("iosapp: look for voice messages", "operator", o.operator, "err", err)
			}
			again = time.After(o.g.cfg.Retry)
		case len(rows) > 0 && o.g.cfg.Voice != nil && o.g.cfg.Voice.Get() == nil:
			again = time.After(o.g.cfg.Poll) // the voice settings aren't loaded yet
		default:
			if len(rows) == 0 && len(running) == 0 {
				gone = time.Time{}
			}
			for _, r := range rows {
				if len(running) < hearing && !running[r.ID] {
					running[r.ID] = true
					since, ok := first[r.ID]
					if !ok {
						since = time.Now()
						first[r.ID] = since
					}
					if !gone.IsZero() && gone.Before(since) {
						since = gone
					}
					wg.Go(func() {
						e := end{id: r.ID, at: time.Now()}
						e.later, e.missing = o.transcribe(r, since)
						over <- e
					})
				}
			}
		}
		select {
		case <-o.g.ctx.Done():
		case <-changed:
		case e := <-over:
			delete(running, e.id)
			switch {
			case !e.missing:
				gone = time.Time{}
			case gone.IsZero() || e.at.Before(gone):
				gone = e.at
			}
			if !e.later {
				delete(first, e.id)
			}
		case <-again:
		}
	}
}

// heard is what came of a voice message: its words, or why there are none.
type heard struct{ text, reason string }

// errLater is a transcript that can't be made now and may be later.
var errLater = errors.New("iosapp: try the transcript later")

// transcribe gets the words of a voice message and stores them. It says
// whether it is to be tried again, which it is until LaterLimit after since,
// and whether it found the file store missing. A stop leaves the row as it is,
// and the next start does it again.
func (o *dispatcher) transcribe(row applog.Row, since time.Time) (later, missing bool) {
	ctx := o.g.ctx
	h, err := o.hear(ctx, row)
	if ctx.Err() != nil {
		return false, false
	}
	missing = errors.Is(err, appfiles.ErrMissing)
	if err != nil {
		o.g.log.Warn("iosapp: a voice message can't be transcribed now", "operator", o.operator, "row", row.ID, "err", err)
		if time.Since(since) < o.g.cfg.LaterLimit {
			o.pause(o.g.cfg.Retry)
			return true, missing
		}
		h = heard{reason: applog.ReasonUnavailable}
	}
	// The words are kept until they are written: they aren't asked for twice.
	for {
		err := o.g.cfg.App.Write(context.Background(), o.operator, func(tx *applog.Tx) error {
			return tx.Change(row.ID, func(r *applog.Row) {
				switch {
				case r.Transcript != applog.TranscriptPending:
				case h.reason != "":
					r.Transcript, r.TranscriptReason = applog.TranscriptFailed, h.reason
				default:
					r.Transcript, r.Text, r.Format = applog.TranscriptDone, h.text, "plain"
					if utf8.RuneCountInString(h.text) > maxText {
						r.Text, r.Heard = cut(h.text, maxText)[0], h.text
					}
				}
			})
		})
		if err == nil || errors.Is(err, applog.ErrNoRow) {
			return false, missing
		}
		o.g.log.Warn("iosapp: a transcript couldn't be stored; trying again", "operator", o.operator, "row", row.ID, "err", err)
		if !o.pause(o.g.cfg.Retry) {
			return false, missing
		}
	}
}

// pause waits for d, and says whether the gateway still runs.
func (o *dispatcher) pause(d time.Duration) bool {
	select {
	case <-o.g.ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (o *dispatcher) speechService() *voice.Service { return o.g.cfg.Voice.Get() }

func (o *dispatcher) hear(ctx context.Context, row applog.Row) (heard, error) {
	svc := o.speechService()
	if svc == nil || !svc.CanHear() || o.g.cfg.Files == nil {
		return heard{reason: applog.ReasonUnavailable}, nil
	}
	pcm, err := o.decode(ctx, row.File)
	switch {
	case errors.Is(err, errLater):
		return heard{}, err
	case err != nil:
		o.g.log.Warn("iosapp: a voice message couldn't be opened", "operator", o.operator, "row", row.ID, "err", err)
		return heard{reason: applog.ReasonUnreadable}, nil
	case len(pcm.Samples) == 0:
		return heard{reason: applog.ReasonEmpty}, nil
	}
	hctx, cancel := context.WithTimeout(ctx, o.g.cfg.HearLimit)
	defer cancel()
	type result struct {
		h   voice.Heard
		err error
	}
	done := make(chan result, 1)
	target := voice.Target{Operator: o.operator, Source: front.SourceAppVoice, Sink: o.sink()}
	go func() {
		h, err := svc.Hear(hctx, target, pcm)
		done <- result{h, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-hctx.Done():
		r.err = hctx.Err()
	}
	switch {
	case r.err != nil:
		o.g.log.Warn("iosapp: speech to text", "operator", o.operator, "row", row.ID, "err", r.err)
		return heard{reason: applog.ReasonUnavailable}, nil
	case strings.TrimSpace(r.h.Text) == "":
		return heard{reason: applog.ReasonEmpty}, nil
	}
	return heard{text: strings.TrimSpace(r.h.Text)}, nil
}

// decode reads and decodes a voice message, at most two at once in the server.
// The length is bounded by what the packets announce, before anything of it is
// decoded.
func (o *dispatcher) decode(ctx context.Context, file string) (audio.PCM, error) {
	select {
	case o.g.decoding <- struct{}{}:
	case <-ctx.Done():
		return audio.PCM{}, errLater
	}
	defer func() { <-o.g.decoding }()
	if o.g.onDecode != nil {
		o.g.onDecode()
	}
	b, err := o.g.cfg.Files.Voice(ctx, o.operator, file)
	switch {
	case errors.Is(err, appfiles.ErrGone), errors.Is(err, appfiles.ErrUnknown), errors.Is(err, appfiles.ErrDamaged),
		errors.Is(err, fs.ErrNotExist):
		return audio.PCM{}, err
	case err != nil: // the store is missing, or can't be read now
		return audio.PCM{}, errors.Join(errLater, err)
	}
	return oggopus.Decode(b, oggopus.WithRate(hearRate), oggopus.WithMaxDuration(appfiles.VoiceSeconds*time.Second))
}

// sink is where speech items go: the assistants', until a stop.
func (o *dispatcher) sink() trace.Sink { return untilStop{o} }

type untilStop struct{ o *dispatcher }

func (u untilStop) Emit(it trace.Item) {
	if u.o.g.ctx.Err() == nil {
		u.o.a.Emit(it)
	}
}

// unheard ends a voice message that gave no words, at its turn: the assistant
// gets nothing, and a line says why.
func (o *dispatcher) unheard(ctx context.Context, row applog.Row) error {
	line := lineUnreadable
	switch row.TranscriptReason {
	case applog.ReasonEmpty:
		line = lineEmpty
	case applog.ReasonUnavailable:
		line = lineUnavailable
		if svc := o.speechService(); svc != nil && svc.Settings().SystemLines[voice.LineSTTDown] != "" {
			line = svc.Settings().SystemLines[voice.LineSTTDown]
		}
	}
	return o.g.cfg.App.Write(ctx, o.operator, func(tx *applog.Tx) error {
		if err := tx.Change(row.ID, func(r *applog.Row) { r.State = applog.StateFailed }); err != nil {
			return err
		}
		_, err := tx.Insert(applog.Row{Chat: row.Chat, From: applog.FromSystem, ReplyTo: row.ID, Text: line, Format: "plain"})
		return err
	})
}

// speakable says whether a delivery is to be a voice message: what is meant to
// be spoken and fits a row, while text to speech is on. Files go in writing.
func (o *dispatcher) speakable(d delivery) bool {
	if !d.Spoken || len(d.Files) > 0 || o.g.cfg.Files == nil || o.g.cfg.Voice == nil {
		return false
	}
	words := speech.StripTags(d.Text)
	if strings.TrimSpace(words) == "" || utf8.RuneCountInString(words) > maxText {
		return false
	}
	svc := o.speechService()
	return svc == nil || svc.CanSpeak() // nil: not loaded yet, speak waits
}

// spoken is a voice message made for a delivery.
type spoken struct{ note oggopus.VoiceNote }

// speak makes the voice message of a delivery, with no lock and no transaction
// held. It returns nil when the words are to go as text: speech is off, fails
// or takes too long. An error is a stop: nothing is stored then, and the next
// start makes it.
func (o *dispatcher) speak(d delivery) (*spoken, error) {
	ctx, cancel := context.WithTimeout(o.g.ctx, o.g.cfg.SpeakLimit)
	defer cancel()
	for wait := time.Now().Add(loadWait); o.speechService() == nil && time.Now().Before(wait) && ctx.Err() == nil; {
		o.pause(50 * time.Millisecond)
	}
	done := make(chan *spoken, 1)
	if svc := o.speechService(); svc != nil && svc.CanSpeak() && ctx.Err() == nil {
		sink := trace.Discard
		if o.a != nil {
			sink = o.sink()
		}
		go func() {
			sp, err := svc.Speak(ctx, voice.Target{Operator: o.operator, Source: front.SourceAppVoice, Span: d.turn, Sink: sink}, d.Text)
			if err == nil && ctx.Err() == nil {
				var vn oggopus.VoiceNote
				if vn, err = oggopus.EncodeVoiceNote(voice.Louder(sp.Line.Audio, svc.Settings().Gain())); err == nil {
					done <- &spoken{vn}
					return
				}
			}
			if err != nil {
				o.g.log.Warn("iosapp: an answer couldn't be spoken; it goes as text", "operator", o.operator, "err", err)
			}
			done <- nil
		}()
	} else {
		done <- nil
	}
	var made *spoken
	select {
	case made = <-done:
	case <-ctx.Done():
		o.g.log.Warn("iosapp: an answer took too long to speak; it goes as text", "operator", o.operator)
	}
	if err := o.g.ctx.Err(); err != nil {
		return nil, err
	}
	return made, nil
}

// voiceFile stores the bytes of a spoken answer. It returns no record when it
// can't: the words then go as text.
func (o *dispatcher) voiceFile(ctx context.Context, made *spoken) (*applog.File, func()) {
	rec, drop, err := o.g.cfg.Files.SaveVoice(ctx, o.operator, made.note.OGG, made.note.Duration,
		base64.StdEncoding.EncodeToString(made.note.Waveform))
	if err != nil {
		o.g.log.Warn("iosapp: a spoken answer couldn't be kept; it goes as text", "operator", o.operator, "err", err)
		return nil, func() {}
	}
	return &rec, drop
}
