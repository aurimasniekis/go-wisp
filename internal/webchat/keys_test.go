package webchat

import (
	"strconv"
	"testing"
)

// Only the newest keys are remembered.
func TestKeysBounded(t *testing.T) {
	g := New("web")
	say := func(key string) (again bool) {
		t.Helper()
		_, again, err := g.SaidOnce("me", key, "sam", "hello", nil)
		if err != nil {
			t.Fatal(err)
		}
		return again
	}
	for i := range keep + 1 {
		say(strconv.Itoa(i))
	}
	if l := g.logs["me"]; len(l.sent) != keep || len(l.keys) != keep {
		t.Fatalf("%d keys, %d in order, want %d", len(l.sent), len(l.keys), keep)
	}
	if !say("1") {
		t.Error("a key within the bound is forgotten")
	}
	if say("0") {
		t.Error("the oldest key is still remembered")
	}
}
