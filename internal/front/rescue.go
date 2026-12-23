package front

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/claudefail"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Rescue: a turn that still leaves a message or a note unanswered after
// its retries must not end in silence. The advisor (Config.Advise, a
// stronger model) reads the Front's rules, what it was given, its answers
// and why each was refused, and says what to write; the session gets one
// more try with that advice. What is still unanswered then gets a plain
// fallback: a note's text is passed on as it is, a message is answered with
// a request to say it again. A turn whose session failed gets the same, but
// its messages hear why, and that nothing was done (failureReply).

// FallbackReply answers an operator's message when the answers to it were all
// refused.
const FallbackReply = "Sorry, I got stuck on that one. Could you say it again?"

// noWorkReply is FallbackReply while no work can be started (Config.NoWork).
const noWorkReply = "I can't get that done right now. Ask me again later."

// failureReply answers an operator's message when the session failed with err.
// It is read aloud on a call too.
func (f *Front) failureReply(err error) string {
	now := f.cfg.Now()
	line := "I didn't do that: " + claudefail.Reason(err, now, f.loc) + ". "
	switch cause, resets := claudefail.Of(err); {
	case cause == claudefail.UsageLimit && resets.After(now):
		return line + "Please ask me again after that."
	case cause == claudefail.UsageLimit:
		return line + "Please ask me again later."
	case cause == claudefail.SignIn:
		return line + "It has to be set up again before I can help."
	case cause == claudefail.NoCredit:
		return line + "It has to be topped up before I can help."
	case cause == claudefail.Service, cause == claudefail.NoAnswer:
		return line + "Please ask me again in a few minutes."
	case cause == claudefail.NotInstalled:
		return line + "It has to be set up before I can help."
	}
	return line + "Please ask me again."
}

// causeData adds why the session failed with err to an item's data.
func causeData(data map[string]any, err error) map[string]any {
	if err != nil {
		cause, resets := claudefail.Of(err)
		data["cause"] = string(cause)
		if !resets.IsZero() {
			data["resets_at"] = resets.UTC().Format(time.RFC3339)
		}
	}
	return data
}

// attempt is one of a turn's answers and why it was refused.
type attempt struct {
	raw      string
	problems []string
}

// unanswered returns the short ids of the turn's messages and notes that
// blocks leave unanswered.
func unanswered(t *turn, blocks []Block) []string {
	var out []string
	for _, id := range t.order {
		if answered(t, id, blocks) != "" {
			out = append(out, id)
		}
	}
	return out
}

// advise asks the advisor how to answer what attempts left unanswered, and
// returns the advice, or "" when there is none.
func (f *Front) advise(ctx context.Context, t *turn, envelope string, attempts []attempt) string {
	if f.cfg.Advise == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<front_rules>\n%s\n</front_rules>\n", f.prompt)
	fmt.Fprintf(&b, "<given>\n%s\n</given>\n", envelope)
	for i, a := range attempts {
		fmt.Fprintf(&b, "<answer n=\"%d\">\n%s\n</answer>\n<refused n=\"%d\">%s</refused>\n", i+1, a.raw, i+1, strings.Join(a.problems, "; "))
	}
	advice, cost, err := f.cfg.Advise(ctx, frontAdvisorPrompt, b.String())
	last := attempts[len(attempts)-1].problems
	data := map[string]any{"problems": last, "cost_usd": cost}
	if err != nil {
		data["error"] = err.Error()
	} else {
		data["advice"] = advice
	}
	f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "front.advice", Data: data})
	if err != nil {
		return ""
	}
	return advice
}

// fallback returns plain blocks for what blocks leave unanswered. err is why
// the session failed; nil when its answers were refused.
func (f *Front) fallback(t *turn, blocks []Block, err error) []Block {
	c := f.cfg.Catalog
	var out []Block
	for _, id := range unanswered(t, blocks) {
		var b Block
		if m, ok := t.msgs[id]; ok {
			text := FallbackReply
			if f.cfg.NoWork {
				text = noWorkReply
			}
			if err != nil {
				text = f.failureReply(err)
			}
			b = Block{Kind: KindReply, Re: id, Target: m.Source, Text: text}
		} else if n := t.notes[id]; n.Kind == NoteHold {
			b = Block{Kind: KindNone, Re: id, Why: "fallback: held"}
		} else {
			text := n.Text
			if n.Content != "" {
				text += "\n\n" + n.Content
			}
			b = Block{Kind: KindSend, Re: id, Target: c.noteTarget(f.status), Text: text}
		}
		// Blocks already given for it were not enough: the fallback replaces
		// them, so it isn't answered twice.
		f.emit(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "front.fallback",
			Data: causeData(map[string]any{"re": id, "kind": b.Kind, "target": b.Target, "text": b.Text}, err)})
		out = append(out, b)
	}
	return out
}

// withFallback drops the blocks of what is unanswered and adds its
// fallback.
func (f *Front) withFallback(t *turn, blocks []Block, err error) []Block {
	fb := f.fallback(t, blocks, err)
	if len(fb) == 0 {
		return blocks
	}
	drop := map[string]bool{}
	for _, b := range fb {
		drop[b.Re] = true
	}
	var kept []Block
	for _, b := range blocks {
		if !drop[b.Re] {
			kept = append(kept, b)
		}
	}
	return append(kept, fb...)
}

const frontAdvisorPrompt = `# You help a stuck assistant answer

A personal assistant talks to one person, the operator, through a fast model, the Front. The Front answers every message from the operator (m…) and every note from the assistant's brain (n…) in blocks, under strict rules (front_rules). Its answers to one turn were refused, every time, and something is still unanswered. You get its rules, what it was given, each of its answers and why each was refused.

Say exactly what it should write now: for each message and note, the block (reply, send, call, none or task), its attributes (re, to, thread, as) and what to say, briefly, in your own words: never copy a note's wording, which the rules refuse. Point out the mistake that got it refused (a wrong id, a missing block, copied words, too long for the source). At most 150 words, no preamble.
`
