package front

import (
	"slices"
	"strings"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// The iOS app's channel and sources (docs/ios-app.md, "Sources").
const (
	ChannelApp     = "ios"
	SourceApp      = "ios_client"
	SourceAppVoice = "ios_client_voice"
)

// app says whether the source id is the iOS app's.
func (c Catalog) app(id string) bool {
	s, ok := c.Source(id)
	return ok && s.Channel == ChannelApp
}

// home is where d, which b asked for, goes by the rules that keep answers in
// the app and everything else out of it (docs/ios-app.md, "Answers stay in the
// app"), and which rule changes its target; an empty rule leaves it where it
// is. It runs after every other guard.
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
