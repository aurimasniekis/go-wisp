package front

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// replyExcerpt is how much of a note a reply to it shows, in runes.
	replyExcerpt = 100
	// noteWait bounds the lookup of the note a message replies to.
	noteWait = 5 * time.Second
)

func excerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= replyExcerpt {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:replyExcerpt])) + "…"
}

// replyTo is what the envelope shows of a message's ReplyTo, written at at;
// nil when the message is not a reply. A note that can't be looked up is
// unknown, never no reply.
func (f *Front) replyTo(ctx context.Context, id string, at time.Time) *envReply {
	if id == "" {
		return nil
	}
	if f.cfg.FindNote == nil {
		return &envReply{}
	}
	ctx, cancel := context.WithTimeout(ctx, noteWait)
	defer cancel()
	n, err := f.cfg.FindNote(ctx, id)
	if err != nil {
		f.cfg.Log.Warn("front: look up what a reply answers", "operator", f.cfg.Operator.ID, "note", id, "err", err)
		return &envReply{}
	}
	if n.Kind == "" {
		return &envReply{}
	}
	r := &envReply{kind: n.Kind, text: excerpt(n.Text), expired: !n.Expires.IsZero() && !n.Expires.After(at)}
	// A new session has no short id for the job yet: this makes one, which
	// the task can name.
	if n.Thread != "" {
		r.thread = f.shortThread(n.Thread)
	}
	return r
}
