package iosapp

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aurimasniekis/go-wisp/internal/brain/claude"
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

// TestMaskLoose: a text that isn't one JSON value, or only has some in it, is
// masked by its keys too.
func TestMaskLoose(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t" + "value"
	for name, tt := range map[string]struct{ in, want string }{
		"two values":      {`{"session_id":"%s"}` + "\n" + `{"a":1}`, `{"session_id":"[REDACTED]"}` + "\n" + `{"a":1}`},
		"text first":      {"Result:\n" + `{"session_id": "%s"}`, "Result:\n" + `{"session_id": "[REDACTED]"}`},
		"number":          {`{"pin":482913}` + "\n" + `{"a":1}`, `{"pin":"[REDACTED]"}` + "\n" + `{"a":1}`},
		"object":          {`x {"credentials":{"a":"}","b":["%s"]},"n":1}`, `x {"credentials":"[REDACTED]","n":1}`},
		"array":           {`x {"dsn":["]", "%s"],"n":1}`, `x {"dsn":"[REDACTED]","n":1}`},
		"open array":      {`x {"dsn":["a", "%s`, `x {"dsn":"[REDACTED]"`},
		"cut":             {`x {"session_id":"%s`, `x {"session_id":"[REDACTED]`},
		"cut lines":       {"x {\"session_id\": \"a\n%s", `x {"session_id": "[REDACTED]`},
		"quote in":        {`x {"session_id":"a\"b %s","n":1}`, `x {"session_id":"[REDACTED]","n":1}`},
		"escaped":         {`x {\"session_id\":\n\"a\\\"b %s\",\"n\":1}`, `x {\"session_id\":\n\"[REDACTED]\",\"n\":1}`},
		"escaped object":  {`x {\"dsn\":{\"a\":\"%s}\"},\"n\":1}`, `x {\"dsn\":\"[REDACTED]\",\"n\":1}`},
		"inside a string": {`{"text":"got {\"session_id\":\"%s\"} back"}`, `{"text":"got {\"session_id\":\"[REDACTED]\"} back"}`},
		"name":            {`{"env":[{"name":"PASSWORD","value":"%s"}]}`, `{"env":[{"name":"PASSWORD","value":"[REDACTED]"}]}`},
		"key":             {`{"Key":"DB_PASSWORD","Value":"%s"}`, `{"Key":"DB_PASSWORD","Value":"[REDACTED]"}`},
		"loose name":      {`x [{"name": "session_id", "value": "%s"}]`, `x [{"name": "session_id", "value": "[REDACTED]"}]`},
		"curl":            {"curl -sS -u alice:%s https://example.com", "curl -sS -u alice:[REDACTED] https://example.com"},
		"curl long":       {"curl --user 'alice:a b %s' x", "curl --user 'alice:[REDACTED]' x"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := strings.ReplaceAll(tt.in, "%s", secret)
			if got := maskText(in); got != tt.want {
				t.Errorf("%s\nbecame %s\nwant   %s", in, got, tt.want)
			}
		})
	}
	for _, plain := range []string{
		`x {"name":"alice","value":"a"}`, `x {"name":"PASSWORD","n":1,"value":"a"}`, `x {"token":null,"pin":true}`,
		`x {"name":"a`, `see "session_id" and "pin"`, "docker run -u 1000:1000 x",
	} {
		if got := maskText(plain); got != plain {
			t.Errorf("%s became %s", plain, got)
		}
	}
}

// TestMaskOtherShapes: keys are found in YAML, .env lines and single quotes
// too, curl's option only in its own command, and ordinary output stays.
func TestMaskOtherShapes(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t" + "value"
	for name, tt := range map[string]struct{ in, want string }{
		"yaml":          {"user: alice\n  password: %s\nport: 1", "user: alice\n  password: [REDACTED]\nport: 1"},
		"yaml quoted":   {"- api_key: \"a b %s\" # the key", "- api_key: \"[REDACTED]\" # the key"},
		"env":           {"A=1\nSESSION_ID=%s\nexport DSN=\"host=x %s\"", "A=1\nSESSION_ID=[REDACTED]\nexport DSN=\"[REDACTED]\""},
		"single quotes": {"{'user': 'alice', 'password': '%s', 'n': 1}", "{'user': 'alice', 'password': '[REDACTED]', 'n': 1}"},
		"single cut":    {"{'password': '%s", "{'password': '[REDACTED]"},
		"escaped curl":  {`x {"cmd":"curl -u \"a:%s\" https://x"}`, `x {"cmd":"curl -u \"a:[REDACTED]\" https://x"}`},
		"curl quoted ;": {`curl -H "a; b|c" -u alice:%s x`, `curl -H "a; b|c" -u alice:[REDACTED] x`},
		"curl 2>&1":     {`curl https://x 2>&1 -u alice:%s`, `curl https://x 2>&1 -u alice:[REDACTED]`},
		"curl &>":       {`curl https://x &>out -u alice:%s`, `curl https://x &>out -u alice:[REDACTED]`},
		"open line":     {"  \"password\": {\nDone: 3 files", "  \"password\": \"[REDACTED]\"\nDone: 3 files"},
		"open json":     {"\"password\": {\n  \"a\": \"%s\",\n  \"b\": 1\nDone", "\"password\": \"[REDACTED]\"\nDone"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := maskText(strings.ReplaceAll(tt.in, "%s", secret)); got != tt.want {
				t.Errorf("became %q\nwant   %q", got, tt.want)
			}
		})
	}
	for _, plain := range []string{
		"curl https://a.example/x; docker run -u 1000:1000 img", "curl x | docker run -u 1000:1000 img", "curl x && ls -u a:b",
		"PWD=/home/alice", "password: string", "  Password: cfg.Password,", "token := next()", "max_tokens: 100", "a token: the next one",
		"'password': None", "auth: $AUTH", "  WISP_SECRETS_DIR: /run/secrets", "x ? 'password' : 'mfa'", "  '/secrets': typeof SecretsRoute",
	} {
		if got := maskText(plain); got != plain {
			t.Errorf("%q became %q", plain, got)
		}
	}
}

// TestMaskCutOutput: an output that the brain cut loses its last word, which
// may be the half of a secret.
func TestMaskCutOutput(t *testing.T) {
	t.Parallel()
	const half = "s3cr3t" + "val"
	for _, before := range []string{" postgres://app:", ` {"url":"postgres://app:`} {
		in := strings.Repeat("x ", claude.MaxToolOutput/2) + before + half + "…"
		if got := maskOutput(in); strings.Contains(got, half) || !strings.HasSuffix(got, "…") || len(got) < claude.MaxToolOutput {
			t.Errorf("%q", got[len(got)-40:])
		}
	}
	// A long one without a space loses its end only.
	if got := maskOutput(strings.Repeat("QUJD", claude.MaxToolOutput/4) + "…"); len(got) < claude.MaxToolOutput-maxLastWord-8 {
		t.Errorf("%d bytes are left", len(got))
	}
	const short = "and so on" + "…"
	if got := maskOutput(short); got != short {
		t.Errorf("%q", got)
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
