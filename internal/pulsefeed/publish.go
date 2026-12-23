package pulsefeed

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// PublishPrefix starts the subjects wisp publishes about itself:
// evt.wisp.<entity>.<action>.
const PublishPrefix = "evt.wisp."

// Out is an event wisp publishes about itself. Its data is metadata only:
// ids, kinds, sources, times, counts and costs, never what was said (a
// message's, a reply's or a note's text, a worker's goal).
type Out struct {
	Subject string
	Type    string // wisp.<entity>.<action>.v1
	Data    map[string]any
}

func out(entity, action string, it trace.Item, data map[string]any) Out {
	action = token(action)
	if data == nil {
		data = map[string]any{}
	}
	data["operator"] = it.Trace
	data["item"] = it.ID
	for k, v := range map[string]string{"conversation": it.Conversation, "thread": it.Thread, "source": it.Source} {
		if v != "" {
			if _, set := data[k]; !set {
				data[k] = v
			}
		}
	}
	return Out{Subject: PublishPrefix + entity + "." + action, Type: "wisp." + entity + "." + action + ".v1", Data: data}
}

var notToken = regexp.MustCompile(`[^a-z0-9_-]+`)

// token makes a subject token of s.
func token(s string) string {
	s = notToken.ReplaceAllString(strings.ToLower(s), "_")
	if s == "" {
		return "unknown"
	}
	return s
}

// fileLine is a message's line naming a file ([photo f-…: name, size]).
var fileLine = regexp.MustCompile(`(?m)^\[(photo|document|audio|video|animation) f-[a-z0-9]+: .+\]$`)

// FromItem is the event an item is published as, if any.
func FromItem(it trace.Item) (Out, bool) {
	d := asMap(it.Data)
	pick := func(keys ...string) map[string]any {
		m := map[string]any{}
		for _, k := range keys {
			if v, ok := d[k]; ok && v != nil && v != "" {
				m[k] = v
			}
		}
		return m
	}
	switch it.Type {
	case "operator.message":
		text, _ := d["text"].(string)
		m := pick("stt_conf")
		files := len(fileLine.FindAllString(text, -1))
		m["chars"], m["files"] = utf8.RuneCountInString(fileLine.ReplaceAllString(text, "")), files
		return out("message", "received", it, m), true
	case "front.block":
		kind, _ := d["kind"].(string)
		switch kind {
		case "reply", "send", "call":
			text, _ := d["text"].(string)
			m := pick("kind", "target")
			m["chars"] = utf8.RuneCountInString(text)
			if n := count(d["files"]); n > 0 {
				m["files"] = n
			}
			return out("message", "sent", it, m), true
		case "task":
			return out("task", "created", it, nil), true
		}
		return Out{}, false
	case "front.output":
		return out("turn", "completed", it, pick("ttft_ms", "first_words_ms", "total_ms", "cost_usd", "compacted")), true
	case "operator.status":
		return out("status", "changed", it, pick("status")), true
	case "source.status":
		return out("source", "changed", it, pick("active")), true
	case "runtime.guard":
		return out("guard", "applied", it, pick("rule")), true
	case "front.problem", "brain.problem", "telegram.problem", "speech.problem", "gateway.problem", "status.problem":
		area, _, _ := strings.Cut(it.Type, ".")
		return out("problem", "reported", it, map[string]any{"area": area}), true
	case "brain.session":
		return out("session", "started", it, pick("origin", "routine", "model", "mcp")), true
	case "brain.wake":
		return out("session", "woken", it, pick("origin", "subject", "ref")), true
	case "brain.end":
		return out("session", "finished", it, pick("auto", "turns", "cost_usd")), true
	case "brain.unrouted":
		return out("wake", "unrouted", it, pick("origin", "subject")), true
	case "brain.note":
		m := pick("kind", "urgency", "via")
		if n := count(d["Files"]); n > 0 { // a front.Note
			m["files"] = n
		}
		for _, k := range []string{"Kind", "Urgency", "Via"} {
			if v, ok := d[k].(string); ok && v != "" {
				m[strings.ToLower(k)] = v
			}
		}
		return out("note", "created", it, m), true
	case "brain.ask_end":
		return out("ask", "ended", it, pick("outcome")), true
	case "brain.tool_call":
		return out("tool", "called", it, pick("name", "is_error")), true
	case "brain.worker":
		ev, _ := d["event"].(string)
		if ev == "working" { // for the items only: it says nothing new to anyone
			return Out{}, false
		}
		m := pick("worker", "phase", "turn", "blocked_on", "reason", "exit_code", "allowed", "by")
		if p, ok := d["permission"].(map[string]any); ok {
			if id, ok := p["id"]; ok {
				m["permission"] = id
			}
		}
		return out("worker", ev, it, m), true
	case "telegram.call":
		state, _ := d["state"].(string)
		return out("call", state, it, pick("call", "direction", "duration_s", "reason", "side")), true
	case "telegram.file":
		return out("file", "received", it, pick("attachment", "kind", "mime", "size")), true
	}
	return Out{}, false
}

// FromConversation is a conversation starting or ending.
func FromConversation(c conversation.Change) Out {
	it := trace.Item{Trace: c.Operator, Conversation: c.ID, Source: c.Source}
	m := map[string]any{"origin": c.Origin, "started_at": c.Started, "live": c.Live}
	if c.Follows != "" {
		m["follows"] = c.Follows
	}
	action := "started"
	if c.Ended {
		action = "ended"
		m["last_at"] = c.Last
		m["items"], m["turns"], m["sessions"], m["cost_usd"], m["problems"] =
			c.Summary.Items, c.Summary.Turns, c.Summary.Sessions, c.Summary.CostUSD, c.Summary.Problems
	}
	o := out("conversation", action, it, m)
	delete(o.Data, "item")
	return o
}

// count is the length of a list, 0 for anything else.
func count(v any) int {
	if v == nil {
		return 0
	}
	if r := reflect.ValueOf(v); r.Kind() == reflect.Slice || r.Kind() == reflect.Array {
		return r.Len()
	}
	return 0
}

// asMap is an item's data as a map: live items hold maps or structs.
func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	var raw []byte
	if r, ok := v.(json.RawMessage); ok {
		raw = r
	} else {
		var err error
		if raw, err = json.Marshal(v); err != nil {
			return map[string]any{}
		}
	}
	m := map[string]any{}
	_ = json.Unmarshal(raw, &m)
	return m
}
