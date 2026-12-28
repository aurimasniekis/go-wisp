package iosapp

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
)

// A group the app sends is one message to the Front (docs/ios-app.md,
// "Groups"). Its rows are told from others by the Front's id they share from
// the first try on: that of the lowest.

// batch returns the rows that are one message with row, the oldest open one, by
// id, and how long to wait for more of them.
func (o *dispatcher) batch(ctx context.Context, row applog.Row) ([]applog.Row, time.Duration, error) {
	if row.Group.Key == "" {
		return []applog.Row{row}, 0, nil
	}
	g, err := o.g.cfg.App.Gather(ctx, o.operator, row.Group.Key)
	if err != nil {
		return nil, 0, err
	}
	same := func(ref string) []applog.Row {
		return slices.DeleteFunc(slices.Clone(g.Open), func(r applog.Row) bool { return r.Ref != ref })
	}
	// After a turn began its rows stay the same, and any other is a message of
	// its own.
	if row.State == applog.StateTaken || g.Begun {
		return same(row.Ref), 0, nil
	}
	// A turn can have answered without its rows marked: it began all the same.
	for _, r := range g.Open {
		if r.Tries == 0 {
			continue
		}
		answered, _, err := o.answered(ctx, r, lookBack())
		if err != nil {
			return nil, 0, err
		}
		if answered {
			return same(r.Ref), 0, nil
		}
	}
	if !g.Complete {
		var last time.Time
		for _, r := range g.Open {
			if r.StoredAt.After(last) {
				last = r.StoredAt
			}
		}
		now := time.Now()
		wait := min(last.Add(o.g.cfg.GroupIdle).Sub(now), g.First.Add(o.g.cfg.GroupMax).Sub(now))
		// A time ahead of the clock was stored while it was wrong: no wait.
		if wait > 0 && !g.First.After(now) && !last.After(now) {
			return g.Open, wait, nil
		}
	}
	return g.Open, 0, nil
}

// message is the rows of a message as the Front gets them, the same each time:
// the text, and a line per file as in the web chat.
func (o *dispatcher) message(ctx context.Context, rows []applog.Row) (front.Msg, error) {
	lead := rows[0]
	m := front.Msg{ID: lead.Ref, Source: front.SourceApp, Chat: lead.Chat, At: lead.Written, Kept: true}
	var texts, files []string
	replyTo := int64(0)
	voiced := false
	inOrder := slices.Clone(rows)
	slices.SortStableFunc(inOrder, func(a, b applog.Row) int { return a.Group.Index - b.Group.Index })
	for _, r := range inOrder {
		if r.Written.Before(m.At) {
			m.At = r.Written
		}
		if replyTo == 0 {
			replyTo = r.ReplyTo
		}
		if r.Heard != "" {
			texts = append(texts, r.Heard) // the whole transcript
		} else if r.Text != "" {
			texts = append(texts, r.Text)
		}
		voiced = voiced || r.Transcript != ""
		// A voice message is its words to the Front, not a file.
		if r.File == "" || r.Transcript != "" {
			continue
		}
		f, err := o.g.cfg.App.File(ctx, o.operator, r.File)
		if err != nil {
			return m, err
		}
		files = append(files, fileLine(f))
	}
	m.Text = strings.Join(append(texts, files...), "\n")
	// Without the source for voice messages the words are a text message.
	if src, ok := o.a.Source(o.operator, front.SourceAppVoice); voiced && ok && src.Channel == front.ChannelApp {
		m.Source = front.SourceAppVoice
	}
	return o.replying(ctx, m, replyTo)
}

// brackets keeps a name the app chose from closing its line and opening another.
var brackets = strings.NewReplacer("[", "(", "]", ")")

func fileLine(f applog.File) string {
	name := brackets.Replace(f.Name)
	if name == "" {
		name = "file" // a deleted file's name is gone with it
	}
	return attachment.Attachment{ID: f.ID, Kind: f.Kind, Name: name, Size: f.Size}.Line()
}
