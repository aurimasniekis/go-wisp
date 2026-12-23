package front

import (
	"strings"
	"unicode/utf8"
)

const (
	// maxReplyNotes bounds the notes a reply can be matched to.
	maxReplyNotes = 1000
	// replyExcerpt is how much of a note a reply to it shows, in runes.
	replyExcerpt = 100
)

// sentNote is what a reply to a note shows of it.
type sentNote struct {
	thread string // the job's id; empty when there is no job
	kind   string
	text   string // the start of its text, on one line
}

// replyNotes are the latest notes the Front was given, by their ids. Unlike
// the short ids, a new session keeps them: a reply can come long after. In
// memory only.
type replyNotes struct {
	m     map[string]sentNote
	order []string // oldest first
}

func (r *replyNotes) add(n Note) {
	if r.m == nil {
		r.m = map[string]sentNote{}
	}
	if _, ok := r.m[n.ID]; !ok {
		if len(r.order) >= maxReplyNotes {
			delete(r.m, r.order[0])
			r.order = r.order[1:]
		}
		r.order = append(r.order, n.ID)
	}
	r.m[n.ID] = sentNote{thread: n.Thread, kind: n.Kind, text: excerpt(n.Text)}
}

func excerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= replyExcerpt {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:replyExcerpt])) + "…"
}

// replyTo is what the envelope shows of a message's ReplyTo; nil when the
// message is not a reply.
func (f *Front) replyTo(id string) *envReply {
	if id == "" {
		return nil
	}
	n, ok := f.notes.m[id]
	if !ok {
		return &envReply{}
	}
	r := &envReply{kind: n.kind, text: n.text}
	if n.thread != "" {
		r.thread = f.shortThread(n.thread)
	}
	return r
}
