package front

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestPastPromptsEndWithTheCurrent(t *testing.T) {
	sum := sha256.Sum256([]byte(DefaultPrompt))
	if got := hex.EncodeToString(sum[:]); PastPrompts[len(PastPrompts)-1] != got {
		t.Fatalf("prompt.md changed: add %q at the end of PastPrompts", got)
	}
}
