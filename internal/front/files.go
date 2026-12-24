package front

import (
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// File is a file of an operator's message, as items name it.
type File struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // photo, document, audio, video, animation, voice
	Name string `json:"name"`
	MIME string `json:"mime"`
	Size int64  `json:"size"`
	// A voice note's: its length in seconds, and its waveform, base64.
	Duration int    `json:"duration,omitempty"`
	Waveform string `json:"waveform,omitempty"`
}

// FileOf is the attachment a as items name it.
func FileOf(a attachment.Attachment) File {
	return File{ID: a.ID, Kind: a.Kind, Name: a.Name, MIME: a.MIME, Size: a.Size}
}

// Companion is the item of a call's delivery d whose text goes to target in
// writing instead. Unlike a call's own words it is shown in the iOS app
// (docs/ios-app.md, "Rows from other channels").
func Companion(operator, turn string, d Delivery, target string) trace.Item {
	now := time.Now()
	data := map[string]any{"kind": d.Kind, "target": target, "re": d.Re, "n": d.N, "text": d.Text}
	return trace.Item{ID: trace.NewID(now), TS: now, Trace: operator, Span: turn, Source: d.Target,
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "gateway"}, Type: ItemCompanion, Data: data}
}

// Items of the gateways that the iOS app shows (docs/ios-app.md, "Rows from
// other channels").
const (
	// ItemUnheard is a voice note that gave no words, with the id and time of
	// its message, the reason and the line the operator got.
	ItemUnheard = "telegram.unheard"
	// ItemUntaken is a message that no assistant took (UntakenData).
	ItemUntaken = "gateway.untaken"
	// ItemCompanion is a call's text that goes to the chat instead (Companion).
	ItemCompanion = "gateway.companion"
)

// Why a voice note gave no words.
const (
	UnheardUnavailable = "unavailable" // speech to text is off, down or failed
	UnheardUnreadable  = "unreadable"
	UnheardEmpty       = "empty"
)

// UntakenData is an ItemUntaken's data: the message as its operator.message
// would have it, and the line the operator got, when they got one for it.
func UntakenData(m Msg, line string) map[string]any {
	d := messageData(m, "", m.At)
	if line != "" {
		d["line"] = line
	}
	return d
}

// noteData is a note's item data.
func noteData(n Note, short string) map[string]any {
	d := map[string]any{"id": n.ID, "short": short, "kind": n.Kind, "urgency": n.Urgency, "text": n.Text, "at": n.At}
	if n.Waiting {
		d["waiting"] = true
	}
	if n.Content != "" {
		d["content"] = n.Content
	}
	if len(n.Files) > 0 {
		d["files"] = fileRefs(n.Files)
	}
	return d
}

// fileNames is how the envelope names a note's files: shot.png (photo), ...
func fileNames(files []attachment.Attachment) string {
	names := make([]string, len(files))
	for i, a := range files {
		names[i] = fmt.Sprintf("%s (%s)", a.Name, a.Kind)
	}
	return strings.Join(names, ", ")
}

// fileRefs are files as items name them.
func fileRefs(files []attachment.Attachment) []map[string]any {
	out := make([]map[string]any, len(files))
	for i, a := range files {
		out[i] = map[string]any{"id": a.ID, "kind": a.Kind, "name": a.Name, "mime": a.MIME, "size": a.Size}
	}
	return out
}

// fileLeftovers sends the files of the turn's notes that no written
// delivery carried (the Front only called, say) on their own, to where a
// note's text would go: files are never lost to a spoken answer.
func (f *Front) fileLeftovers(t *turn, blocks []Block, out *Output) {
	c := f.cfg.Catalog
	for _, id := range t.order {
		n, ok := t.notes[id]
		if !ok || len(n.Files) == 0 || t.filed[id] {
			continue
		}
		answered := false
		for _, b := range blocks {
			answered = answered || b.Re == id && b.Kind != KindNone
		}
		if !answered {
			continue // held on purpose (a hold note), or the turn failed
		}
		target, job := c.noteTarget(f.status), ""
		if home := t.homes[n.ID]; home != "" {
			target, job = home, n.Thread
		}
		if src, ok := c.Source(target); ok && (src.Spoken() || src.Live) && src.Companion != "" {
			target = src.Companion
		}
		src, _ := c.Source(target)
		d := Delivery{Kind: KindSend, Target: target, Re: n.ID, Note: true, Job: job, Files: n.Files, N: len(out.Deliveries) + 1, Spoken: src.Spoken()}
		data := map[string]any{"rule": "files go in writing", "re": n.ID, "after": map[string]string{"kind": d.Kind, "target": target}, "files": fileRefs(n.Files), "n": d.N}
		if job != "" {
			data["job"] = job
		}
		f.hold(trace.Item{Span: t.span, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "runtime.guard", Source: target, CausedBy: []string{t.cause[id]}, Data: data})
		out.Deliveries = append(out.Deliveries, d)
		t.filed[id] = true
	}
}
