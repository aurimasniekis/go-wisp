package front

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// The iOS app's channel and sources (docs/ios-app.md, "Sources").
const (
	ChannelApp     = "ios"
	SourceApp      = "ios_client"
	SourceAppVoice = "ios_client_voice"
)

// InChat names one of the app's chats as a source, for Catalog.Place. The Quick
// Chat, 1, is the source itself, as is 0, for what no chat is known of.
func InChat(source string, chat int64) string {
	if chat <= 1 {
		return source
	}
	return source + "/" + strconv.FormatInt(chat, 10)
}

// InApp says whether a place (Catalog.Place) is in the iOS app.
func InApp(place string) bool {
	return place == ChannelApp || strings.HasPrefix(place, ChannelApp+"/")
}

// app says whether the source id is the iOS app's.
func (c Catalog) app(id string) bool {
	s, ok := c.Source(id)
	return ok && s.Channel == ChannelApp
}

// homes are the app's sources that notes go to because their jobs were asked
// there, by the notes' ids. Without the app's text source in the setup no home
// counts; without the one a job was asked on, the text source stands in. A home
// that can't be read is none: the note goes where any other's does, and isn't
// lost.
func (f *Front) homes(ctx context.Context, notes []Note) map[string]string {
	if f.cfg.Home == nil || !f.cfg.Catalog.app(SourceApp) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, noteWait)
	defer cancel()
	out := map[string]string{}
	for _, n := range notes {
		if n.Thread == "" {
			continue
		}
		home, err := f.cfg.Home(ctx, n.Thread)
		if err != nil {
			f.cfg.Log.Warn("front: look up where a job was asked", "operator", f.cfg.Operator.ID, "job", n.Thread, "err", err)
		}
		if home != "" && !f.cfg.Catalog.app(home) {
			home = SourceApp
		}
		out[n.ID] = home
	}
	return out
}

// inHome is the source of the home that a note goes to: in the form the job was
// asked in, or as asked for. Where that would disturb the operator it is a text.
func (f *Front) inHome(home, as, urgency string) string {
	c := f.cfg.Catalog
	if as != "" {
		home = c.inForm(home, as == AsVoice)
	}
	if bad, _ := c.disturbs(f.status, KindSend, home, urgency); bad {
		home = c.inForm(home, false)
	}
	return home
}

// home is where d, which b asked for, goes by the rules that keep answers in
// the app and everything else out of it (docs/ios-app.md, "Answers stay in the
// app"), and which rule changes its target; an empty rule leaves it where it
// is. It runs after every other guard. A note comes here when its job has no
// home.
func (f *Front) home(blocks []Block, b Block, msg Msg, isMsg bool, d Delivery) (target, rule string) {
	c := f.cfg.Catalog
	switch {
	case isMsg && c.app(msg.Source):
		switch {
		case c.app(d.Target) || d.Kind == KindCall:
			return "", ""
		case b.Kind == KindSend && c.askedForTelegram(blocks, b, msg, d.Target):
			return "", ""
		}
		target = msg.Source
		if b.As != "" {
			target = c.inForm(target, b.As == AsVoice)
		}
		return target, "answers stay in the app"
	case !c.app(d.Target):
		return "", ""
	case isMsg:
		src, _ := c.Source(msg.Source)
		return src.Companion, "only the app's own messages are answered in the app"
	// Only a setup that names the app for it sends news there.
	case c.app(c.Settings.QuietTo) || c.app(c.noteTarget(f.status)):
		return "", ""
	}
	return c.Settings.QuietTo, "news doesn't go to the app"
}

// askedForTelegram says that b, to target, is what the operator asked to have
// on Telegram: their message says so, and it comes beside a reply.
func (c Catalog) askedForTelegram(blocks []Block, b Block, msg Msg, target string) bool {
	src, _ := c.Source(target)
	return src.Channel == "telegram" && strings.Contains(strings.ToLower(msg.Text), "telegram") &&
		slices.ContainsFunc(blocks, func(o Block) bool { return o.Kind == KindReply && o.Re == b.Re })
}

// hold keeps the items of the turn's answer back, so that they are written
// together, and release sends them.
func (f *Front) hold(it trace.Item) string {
	it = f.stamp(it)
	f.held = append(f.held, it)
	return it.ID
}

func (f *Front) release(out *Output) {
	if len(f.held) == 0 {
		return
	}
	out.Stored = trace.EmitAll(f.cfg.Sink, f.held)
	f.held = nil
	for i := range out.Deliveries {
		out.Deliveries[i].Stored = out.Stored
	}
}
