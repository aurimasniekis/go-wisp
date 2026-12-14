package telegram

import (
	"testing"
	"time"
)

func TestParsePeer(t *testing.T) {
	for in, want := range map[string]Peer{
		"@Sam_Example":   {Username: "sam_example"},
		"+370 600-12345": {Phone: "37060012345"},
		"123456789":      {ID: 123456789},
		"  @abcd ":       {Username: "abcd"},
	} {
		got, err := ParsePeer(in)
		if err != nil || got != want {
			t.Errorf("ParsePeer(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "@ab", "+12", "+37a600", "sam", "-5", "@1abc"} {
		if _, err := ParsePeer(bad); err == nil {
			t.Errorf("ParsePeer(%q): no error", bad)
		}
	}
}

func TestSettings(t *testing.T) {
	if err := (Settings{}).Validate(); err != nil {
		t.Fatalf("off: %v", err)
	}
	if (Settings{Enabled: true}).Validate() == nil {
		t.Fatal("enabled without an app: no error")
	}
	if (Settings{Enabled: true, APIID: 1, APIHash: "abc"}).Validate() == nil {
		t.Fatal("a literal hash: no error")
	}
	s := Settings{Enabled: true, APIID: 1, APIHash: "${TG_API_HASH}", Allow: []string{"@friend_one"}}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Greet() != DefaultGreetAfter || s.Ring() != DefaultRingTimeout {
		t.Fatal("defaults")
	}
	if (Settings{GreetAfter: time.Second}).Greet() != time.Second {
		t.Fatal("greet")
	}
}
