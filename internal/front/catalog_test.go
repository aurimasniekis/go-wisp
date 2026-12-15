package front

import (
	"strings"
	"testing"
)

// TestPromptServices: the prompt names the brain's services with their
// summaries, and says to hand over anything that needs doing.
func TestPromptServices(t *testing.T) {
	t.Parallel()
	if got := (Catalog{}).promptServices(); got != "none" {
		t.Errorf("no services: %q", got)
	}
	c := Catalog{Services: []Service{{Name: "playhead", Summary: "Spotify playback"}, {Name: "orbit"}}}
	if got := c.promptServices(); got != "playhead (Spotify playback), orbit" {
		t.Errorf("services: %q", got)
	}
	tpl := DefaultPrompt
	if !strings.Contains(tpl, "{{.Services}}") || !strings.Contains(tpl, "the brain decides whether it needs a worker") ||
		strings.Contains(tpl, "ability") {
		t.Error("the prompt should hand everything over, with the services, and no abilities")
	}
}
