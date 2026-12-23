package front

import (
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// noteData is a note's item data.
func noteData(n Note, short string) map[string]any {
	d := map[string]any{"id": n.ID, "short": short, "kind": n.Kind, "urgency": n.Urgency, "text": n.Text, "at": n.At}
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
