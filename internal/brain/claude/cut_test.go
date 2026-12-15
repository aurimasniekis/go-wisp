package claude

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestCut: output under the limit is kept whole; longer output is cut at a
// character's edge and marked.
func TestCut(t *testing.T) {
	if got := cut("short"); got != "short" {
		t.Errorf("short: %q", got)
	}
	long := strings.Repeat("ą", MaxToolOutput) // two bytes each
	got := cut(long)
	if !strings.HasSuffix(got, "…") || !utf8.ValidString(got) || len(got) > MaxToolOutput+len("…") {
		t.Errorf("long: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	if got := cut("x" + long); !utf8.ValidString(got) {
		t.Error("a cut inside a character")
	}
}
