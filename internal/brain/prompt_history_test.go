package brain

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestPastPromptsEndWithTheCurrent(t *testing.T) {
	sum := sha256.Sum256([]byte(Prompt))
	if got := hex.EncodeToString(sum[:]); PastPrompts[len(PastPrompts)-1] != got {
		t.Fatalf("the brain prompt.md changed: add %q at the end of PastPrompts", got)
	}
}
