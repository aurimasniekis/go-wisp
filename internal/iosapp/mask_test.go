package iosapp

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// fake is a secret's value that no scanner of the repository takes for one.
func fake(prefix string) string { return prefix + strings.Repeat("aB3", 12) }

func TestMask(t *testing.T) {
	t.Parallel()
	jwt := "eyJ" + strings.Repeat("a", 20) + ".eyJ" + strings.Repeat("b", 20) + "." + strings.Repeat("c", 20)
	key := "-----BEGIN " + "PRIVATE KEY-----\n" + fake("") + "\n-----END " + "PRIVATE KEY-----"
	for name, tt := range map[string]struct{ in, secret, keeps string }{
		"key":            {`{"user":"alice","password":"hunter2x"}`, "hunter2x", "alice"},
		"camel case":     {`{"apiKey":"hunter2x","n":1}`, "hunter2x", `"n":1`},
		"number":         {`{"pin":987654,"n":1}`, "987654", `"n":1`},
		"nested":         {`{"a":[{"credentials":{"x":["hunter2x"]}}],"b":"c"}`, "hunter2x", `"b":"c"`},
		"header":         {`{"h":"Authorization: Bearer ` + fake("") + `"}`, fake(""), "Authorization"},
		"url":            {`{"url":"postgres://app:hunter2x@db/app"}`, "hunter2x", "db/app"},
		"query":          {`{"url":"https://example.com/?token=hunter2x&a=b"}`, "hunter2x", "example.com"},
		"json web token": {`{"t":"x ` + jwt + ` y"}`, jwt, "y"},
		"private key":    {`{"t":"` + strings.ReplaceAll(key, "\n", `\n`) + `"}`, fake(""), "t"},
		"api key":        {`{"t":"` + fake("ghp_") + `"}`, fake("ghp_"), "ghp_"},
		"json in text":   {`{"body":"{\"cookie\":\"hunter2x\",\"a\":\"b\"}"}`, "hunter2x", "a"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, cut := maskedInput(json.RawMessage(tt.in), maxInput)
			if s := string(out); strings.Contains(s, tt.secret) || !strings.Contains(s, "[REDACTED]") || !strings.Contains(s, tt.keeps) || cut {
				t.Errorf("input %s", s)
			}
			if s := maskText(tt.in); strings.Contains(s, tt.secret) || !strings.Contains(s, "[REDACTED]") {
				t.Errorf("text %s", s)
			}
		})
	}
	const plain = `{ "b": 1.0, "a": "<x>" }`
	if s := maskText(plain); s != plain {
		t.Errorf("%s became %s", plain, s)
	}
}

// TestMaskedInputFits: the longest texts are cut inside the object, after they
// were masked, and only when that isn't enough there is no input.
func TestMaskedInputFits(t *testing.T) {
	t.Parallel()
	object := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	long := strings.Repeat("ž<", 5000)
	out, cut := maskedInput(object(map[string]any{"path": "/a/b", "text": long, "more": []any{long, 7}}), maxInput)
	var got struct {
		Path, Text string
		More       []any
	}
	if err := json.Unmarshal(out, &got); err != nil || !cut || len(out) > maxInput || len(out) < maxInput*9/10 {
		t.Fatalf("%d bytes, cut %t, %v", len(out), cut, err)
	}
	if got.Path != "/a/b" || !strings.HasSuffix(got.Text, "…") || !utf8.ValidString(got.Text) || !strings.HasPrefix(long, strings.TrimSuffix(got.Text, "…")) || len(got.More) != 2 {
		t.Errorf("%+v", got)
	}
	// Its shape is lost in the cut, so it has to go first.
	out, _ = maskedInput(object(map[string]any{"text": strings.Repeat("x ", 2000) + "Bearer " + strings.Repeat("s3cr3t", 2000)}), maxInput)
	if strings.Contains(string(out), "s3cr3t") {
		t.Errorf("half a secret is left: %s", out)
	}
	many := map[string]any{}
	for i := range 2000 {
		many[strings.Repeat("k", 3)+string(rune('a'+i%26))+strings.Repeat("x", i/26)] = i
	}
	if out, cut := maskedInput(object(many), maxInput); out != nil || !cut {
		t.Errorf("%d bytes, cut %t", len(out), cut)
	}
	for _, in := range []string{"", "[1]", "not json", `"text"`} {
		if out, cut := maskedInput(json.RawMessage(in), maxInput); out != nil || cut {
			t.Errorf("%q: %s, cut %t", in, out, cut)
		}
	}
}

func TestShort(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		in, want string
		cut      bool
	}{{"", "", false}, {"žuv", "žuv", false}, {"žuvis", "žu…", true}} {
		if got, cut := short(tt.in, 3); got != tt.want || cut != tt.cut {
			t.Errorf("short(%q) = %q, %t", tt.in, got, cut)
		}
	}
	if got, cut := shortBytes("žžžž", 6); got != "ž…" || !cut {
		t.Errorf("shortBytes: %q, %t", got, cut)
	}
}
