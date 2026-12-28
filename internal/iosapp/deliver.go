package iosapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/speech"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// maxText is the longest text of a row, in code points.
const maxText = 16_000

// delivery is a delivery and its turn.
type delivery struct {
	front.Delivery
	turn string
	// askedOut says that it is a question that an earlier version asked outside
	// the app too (answer.Asked).
	askedOut bool
}

// words says that d has a text to read: more than audio tags and files.
func (d delivery) words() bool {
	text := d.Text
	if d.Spoken {
		text = speech.StripTags(text)
	}
	return strings.TrimSpace(text) != ""
}

// deliver stores d, or keeps it for the writer to store or try again. Behind
// one that waits it waits too: the rows stay in order. A spoken one always
// waits, as making its audio takes long and the caller must not.
func (o *dispatcher) deliver(ctx context.Context, d delivery) {
	o.mu.Lock()
	behind := len(o.waiting) > 0
	o.mu.Unlock()
	if !behind && !o.speakable(d) {
		sctx, cancel := context.WithTimeout(ctx, front.StoreWait)
		_, err := o.store(sctx, d, false)
		var places []string
		if err == nil && d.words() {
			places, err = o.places(sctx, d)
		}
		cancel()
		if err == nil {
			for _, p := range places {
				d.Arrived(p)
			}
			return
		}
		o.g.log.Warn("iosapp: a delivery couldn't be stored; trying again", "operator", o.operator, "err", err)
	}
	o.mu.Lock()
	o.waiting = append(o.waiting, d)
	o.mu.Unlock()
	select {
	case o.kick <- struct{}{}:
	default:
	}
}

// places are the app's chats that show what d answers, as sources
// (front.InChat): a question can be answered in plain words in those alone.
func (o *dispatcher) places(ctx context.Context, d delivery) ([]string, error) {
	if !d.Note {
		return []string{front.SourceApp}, nil
	}
	chats, err := o.g.cfg.App.Places(ctx, o.operator, d.Re)
	out := make([]string, len(chats))
	for i, c := range chats {
		out[i] = front.InChat(front.SourceApp, c)
	}
	return out, err
}

// write stores the deliveries that wait, as they come, and again after Retry
// when one can't be.
func (o *dispatcher) write() {
	for o.g.ctx.Err() == nil {
		var again <-chan time.Time
		if err := o.storeWaiting(context.Background()); err != nil && o.g.ctx.Err() == nil {
			o.g.log.Warn("iosapp: a delivery couldn't be stored; trying again", "operator", o.operator, "err", err)
			again = time.After(o.g.cfg.Retry)
		}
		select {
		case <-o.g.ctx.Done():
		case <-o.kick:
		case <-again:
		}
	}
}

// storeWaiting stores what deliver didn't. One goroutine at a time does: the
// writer, or the dispatcher, which waits for it.
func (o *dispatcher) storeWaiting(ctx context.Context) error {
	select {
	case o.writing <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-o.writing }()
	for {
		o.mu.Lock()
		if len(o.waiting) == 0 {
			o.mu.Unlock()
			return nil
		}
		d := o.waiting[0]
		o.mu.Unlock()
		if err := o.storeLate(ctx, d); err != nil {
			return err
		}
		o.mu.Lock()
		o.waiting = o.waiting[1:]
		o.mu.Unlock()
	}
}

// storeLate stores a delivery that wasn't when it was made. A question in it
// can be seen only from now on: the brain is told at once, and by the
// dispatcher, as it may just have been replaced. Of a delivery found in the
// items it may have been told too early by the run before.
func (o *dispatcher) storeLate(ctx context.Context, d delivery) error {
	stored, err := o.store(ctx, d, true)
	if err != nil || !d.Note || !d.words() {
		return err
	}
	places, err := o.places(ctx, d)
	if err != nil || len(places) == 0 {
		return err
	}
	for _, p := range places {
		d.Arrived(p)
	}
	// One that can't be looked up may be a question.
	is, open, err := o.g.question(ctx, o.operator, d.Re)
	if err != nil {
		o.g.log.Warn("iosapp: look up a note", "operator", o.operator, "err", err)
		is, open = true, true
	}
	switch {
	case is && stored && d.Seen == nil:
		o.report(shown{d.Re, places[0], true})
		places = places[1:]
	case !is || !open:
		return nil
	}
	if open {
		for _, p := range places {
			o.report(shown{d.Re, p, false})
		}
	}
	return nil
}

// shown is a question of the brain's that a chat of the app shows. late says that
// it does only since now, whatever the brain was told before.
type shown struct {
	note, place string
	late        bool
}

// report has the dispatcher tell the brain. The writer may call it too.
func (o *dispatcher) report(s shown) {
	o.mu.Lock()
	o.reports = append(o.reports, s)
	o.mu.Unlock()
	select {
	case o.tell <- struct{}{}:
	default:
	}
}

// question says whether the brain's note asks something, or says that a question
// is still open, and whether that is still open: it hasn't run out, been answered
// or been closed. A reminder ends and runs out with the question it reminds of.
func (g *Gateway) question(ctx context.Context, operator, note string) (is, open bool, err error) {
	var expires string
	var ended bool
	err = g.cfg.DB.Read().QueryRowContext(ctx, `SELECT COALESCE((SELECT json_extract(q.data, '$.Expires') FROM items q
				WHERE q.type = 'brain.note' AND +q.trace = n.trace
				AND json_extract(q.data, '$.ID') = COALESCE(NULLIF(json_extract(n.data, '$.Reminds'), ''), ?2) LIMIT 1), ''),
			EXISTS (SELECT 1 FROM items e WHERE e.type = 'brain.ask_end' AND +e.trace = n.trace
				AND json_extract(e.data, '$.note') = COALESCE(NULLIF(json_extract(n.data, '$.Reminds'), ''), ?2))
		FROM items n WHERE n.type = 'brain.note' AND +n.trace = ?1
		AND json_extract(n.data, '$.ID') = ?2
		AND (json_extract(n.data, '$.Kind') = 'ask' OR COALESCE(json_extract(n.data, '$.Reminds'), '') <> '') LIMIT 1`, operator, note).Scan(&expires, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("iosapp: %w", err)
	}
	at, err := time.Parse(time.RFC3339Nano, expires)
	return true, !ended && (err != nil || at.IsZero() || at.After(time.Now())), nil //nolint:nilerr // without a time it doesn't run out
}

// store makes the rows of a delivery to the app, in one transaction, unless it
// has them, and says whether it did. They are never there without the whole
// answer they came from: its items are written first. With speak, a delivery
// meant to be spoken becomes a voice message, which takes long.
func (o *dispatcher) store(ctx context.Context, d delivery, speak bool) (stored bool, err error) {
	if d.Stored != nil {
		if err := d.Stored(ctx); err != nil {
			return false, err
		}
	}
	// What has its rows is not spoken again: a start comes through here with
	// every answer of the last day.
	if has, err := o.g.cfg.App.HasDelivery(ctx, o.operator, d.turn, d.N); err != nil || has {
		// The note has had its answer: a commit whose reply was lost ends here.
		if has && d.Note {
			o.p.settle("", d.Re, true)
		}
		return false, err
	}
	var voiced *applog.File
	drop := func() {}
	if speak && o.speakable(d) {
		// An answer that will be dropped has no rows either: no audio for it.
		other, err := o.g.cfg.App.AnsweredElsewhere(ctx, o.operator, d.Re, d.turn)
		if err != nil {
			return false, err
		}
		speak = !other
	}
	if speak && o.speakable(d) {
		made, err := o.speak(d)
		if err != nil {
			return false, err
		}
		if made != nil {
			voiced, drop = o.voiceFile(ctx, made)
		}
	}
	files, err := o.g.shown(ctx, o.operator, d)
	if err != nil {
		drop()
		return false, err
	}
	if voiced != nil {
		files = []applog.File{*voiced}
	}
	rows := rowsOf(d, files)
	// The first row ends the progress of what it answers, in one transaction.
	re, note := d.Re, ""
	if d.Note {
		re, note = "", d.Re
	}
	ending := ""
	if len(rows) > 0 {
		ending = o.p.claim(re, note)
		rows[0].Progress = ending
	}
	if d.Note && o.g.cfg.App.InnerBegun(o.operator) {
		o.g.follower.caughtUp(ctx, innerWait) // what led to it comes first
	}
	dropped := false
	err = o.g.cfg.App.Write(ctx, o.operator, func(tx *applog.Tx) error {
		stored = false
		here, elsewhere, err := tx.Delivered(d.turn, d.N, d.Re)
		if err != nil || here {
			return err
		}
		if dropped = elsewhere; dropped {
			return tx.Drop(d.turn, d.N)
		}
		// News of a job without a home goes to the Quick Chat and answers no row.
		chat, talk, reply := int64(applog.QuickChat), int64(0), int64(0)
		var home applog.Job
		if d.Job != "" {
			if home, err = tx.Job(d.Job); err == nil {
				chat, talk, reply = home.Chat, home.Talk, home.Row
			}
		} else if asked, aerr := tx.ByRef(d.Re); aerr == nil {
			chat, talk, reply = asked.Chat, asked.Talk, asked.ID
		} else {
			err = aerr
		}
		if err != nil && !errors.Is(err, applog.ErrNoRow) {
			return err
		}
		// A deleted topic must not hold up what comes after this.
		if has, err := tx.Has(chat); err != nil {
			return err
		} else if !has {
			chat = applog.QuickChat
		}
		for i := range rows {
			rows[i].Chat, rows[i].Talk, rows[i].ReplyTo = chat, talk, reply
		}
		// A file's record and its row come together.
		for _, f := range files {
			if err := tx.ShowFile(f); err != nil {
				return err
			}
		}
		out, err := tx.Insert(rows...)
		if err != nil {
			return err
		}
		stored = len(out) > 0
		if d.askedOut && stored && home.Source != "" {
			home.AskedOut = out[0].ID
			return tx.SetJob(d.Job, home)
		}
		return nil
	})
	o.p.settle(ending, "", stored && err == nil)
	// A note whose delivery is through has had its answer, unless that one made
	// no row or was dropped and another is to come.
	switch {
	case note == "" || err != nil:
	case stored:
		o.p.settle("", note, true)
	default:
		o.p.rowless(note)
	}
	if err != nil || !stored {
		drop()
	}
	if err == nil && dropped {
		o.drop(d)
	}
	return stored && err == nil, err
}

// shown are the records of a delivery's files. Without the app's files there
// are none.
func (g *Gateway) shown(ctx context.Context, operator string, d delivery) ([]applog.File, error) {
	if g.cfg.Files == nil {
		return nil, nil
	}
	var out []applog.File
	for _, a := range d.Files {
		// Each is read whole, so that a cut delivery stops between them. It is
		// tried again, and has written nothing yet.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := g.cfg.Files.Shown(ctx, operator, a)
		if appfiles.Unmarked(err) {
			// None of them gets a row: the text goes, with their lines.
			g.log.Warn("iosapp: a delivery's files go as lines of its text", "operator", operator, "err", err)
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// rowsOf are a delivery's rows, without their chat. A spoken one with its voice
// message is one row, with the words; without it, it is a text. A long text is
// several messages, and the files come with the last: a row each, the text on
// the first and all of them one group.
func rowsOf(d delivery, files []applog.File) []applog.Row {
	text, format := d.Text, "markdown"
	if d.Spoken {
		text, format = speech.StripTags(text), "plain"
	}
	if len(files) == 0 {
		for _, f := range d.Files {
			text = strings.TrimSpace(text + "\n\n" + f.Line())
		}
	}
	var texts []string
	if strings.TrimSpace(text) != "" {
		texts = cut(text, maxText)
	}
	n := len(texts)
	if len(files) > 0 {
		n = max(n-1, 0) + len(files)
	}
	out := make([]applog.Row, n)
	for i := range out {
		out[i] = applog.Row{From: applog.FromAssistant, Re: d.Re, Turn: d.turn, N: d.N, Part: i + 1}
		if i < len(texts) {
			out[i].Text, out[i].Format = texts[i], format
		}
	}
	first := n - len(files)
	group := strings.ToLower(trace.NewID(time.Now()))
	for i, f := range files {
		out[first+i].File = f.ID
		if len(files) > 1 {
			out[first+i].Group = applog.Group{Key: group, Index: i, Size: len(files)}
		}
	}
	return out
}

// drop records a delivery that isn't shown because another turn has already
// answered the same message.
func (o *dispatcher) drop(d delivery) {
	o.g.log.Warn("iosapp: a second answer dropped", "operator", o.operator, "re", d.Re)
	if o.a == nil {
		return
	}
	at := time.Now()
	o.a.Emit(trace.Item{ID: trace.NewID(at), TS: at, Trace: o.operator, Span: d.turn, Source: d.Target,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "iosapp"}, Type: "gateway.problem",
		Data: map[string]any{"target": d.Target, "kind": d.Kind, "re": d.Re, "error": "dropped: another turn has answered it"}})
}

// cut cuts text into parts of at most limit code points, always in the same
// places: between paragraphs, else between lines, else between words, else
// anywhere. A code block that is cut is closed and opened again. limit is well
// above the length of a fence.
func cut(text string, limit int) []string {
	var parts []string
	head := "" // the line that opens the code block text begins in
	for {
		if utf8.RuneCountInString(head)+utf8.RuneCountInString(text) <= limit {
			return append(parts, head+text)
		}
		at, open := cutAt(text, head, limit)
		part := head + strings.TrimRight(text[:at], "\n")
		if open != "" {
			part += "\n" + fence(open)
		}
		if strings.TrimSpace(part) != "" {
			parts = append(parts, part)
		}
		text, head = text[at:], open
		if open == "" {
			text = strings.TrimLeft(text, "\n")
		}
	}
}

// longFence is the longest line that is repeated to open a code block again.
const longFence = 200

// cutAt is where text is cut, in bytes, and the line that opens the code block
// it is cut in, if any.
func cutAt(text, head string, limit int) (at int, open string) {
	state, blank, opened := head, false, false
	paragraph, line, lineOpen := 0, 0, ""
	used := utf8.RuneCountInString(head)
	for pos := 0; ; {
		// Room for the line that closes the block.
		room := limit - used
		if state != "" {
			room -= utf8.RuneCountInString(fence(state)) + 1
		}
		if room < 0 {
			break
		}
		if pos > 0 && !opened { // not right after the opening line: the block would be empty
			line, lineOpen = pos, state
			if blank && state == "" {
				paragraph = pos
			}
		}
		end := strings.IndexByte(text[pos:], '\n')
		if end < 0 || utf8.RuneCountInString(text[pos:pos+end+1]) > room {
			if paragraph == 0 && line == 0 {
				return pos + words(text[pos:], room), state
			}
			break
		}
		l := text[pos : pos+end]
		was := state
		state = after(state, l)
		opened, blank = was == "" && state != "", strings.TrimSpace(l) == ""
		used += utf8.RuneCountInString(l) + 1
		pos += end + 1
	}
	if paragraph > 0 {
		return paragraph, ""
	}
	return line, lineOpen
}

// words is how much of s fits in room code points, in bytes: whole words when
// there is a space, and never nothing.
func words(s string, room int) int {
	end, space, n := 0, 0, 0
	for i, r := range s {
		if n == max(1, room) {
			break
		}
		n++
		end = i + utf8.RuneLen(r)
		if r == utf8.RuneError {
			_, size := utf8.DecodeRuneInString(s[i:])
			end = i + size
		}
		if r == ' ' {
			space = end
		}
	}
	if space > 0 {
		return space
	}
	return end
}

// after is the state after a line: the line that opens the code block it is
// in, with its line break, or "".
func after(open, line string) string {
	mark := marks(line)
	switch {
	case open == "" && mark != "" && (mark[0] == '~' || !strings.Contains(strings.TrimLeft(strings.TrimLeft(line, " "), "`"), "`")):
		if utf8.RuneCountInString(line) > longFence {
			line = mark
		}
		return line + "\n"
	case open != "" && mark != "" && strings.HasPrefix(mark, fence(open)) && strings.Trim(strings.TrimSpace(line), mark[:1]) == "":
		return ""
	}
	return open
}

// fence is the line that closes the block open opens.
func fence(open string) string { return marks(strings.TrimSuffix(open, "\n")) }

// marks are the backticks or tildes a code block's fence begins with, "" when
// line is none.
func marks(line string) string {
	s := strings.TrimLeft(line, " ")
	if len(line)-len(s) > 3 || s == "" || s[0] != '`' && s[0] != '~' {
		return ""
	}
	n := len(s) - len(strings.TrimLeft(s, s[:1]))
	if n < 3 {
		return ""
	}
	return s[:n]
}
