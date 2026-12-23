package iosapp

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/aurimasniekis/go-wisp/internal/brain/claude"
	"github.com/aurimasniekis/go-x/redact"
)

// What leaves for the app of a tool call has its secrets masked, where they can
// be recognised (docs/ios-app.md, "What is masked"). Masking comes before
// cutting: a cut could take away what a secret is recognised by.

var secrets = redact.New(redact.WithPatterns(curlUser))

// curlUser is the password that curl gets as "-u name:password".
var curlUser = regexp.MustCompile(`\bcurl\b(?:\\\r?\n|[^\r\n])*?(?:[ \t]-[A-Za-z]*[uU]|[ \t]--(?:proxy-)?user[ \t=])[ \t]*` +
	`(?:'[^'\r\n:]*:(?P<secret>[^'\r\n]+)'|"[^"\r\n:]*:(?P<secret>(?:[^"\\\r\n]|\\.)+)"|[^\s'":]+:(?P<secret>[^\s'"]+))`)

// maskText masks the secrets in a text. In JSON the keys tell of secrets too,
// whether the text is one JSON value or only has some in it.
func maskText(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		if v, ok := decode([]byte(t)); ok {
			if masked := mask(v); !reflect.DeepEqual(masked, v) {
				if out, err := encode(masked); err == nil {
					s = string(out)
				}
			}
			return secrets.Text(s)
		}
	}
	return secrets.Text(maskPairs(s))
}

// maskOutput is maskText for a call's output. The brain cuts a long one before
// anything is masked, and half a secret may not look like one: its last word
// goes.
func maskOutput(s string) string {
	if len(s) >= claude.MaxToolOutput && strings.HasSuffix(s, ellipsis) {
		s = strings.TrimSuffix(s, ellipsis)
		s = s[:strings.LastIndexAny(s, " \t\r\n\"")+1] + ellipsis
	}
	return maskText(s)
}

// maxKey is the longest key, or name of a value, that is looked at.
const maxKey = 256

// maskPairs masks the values of the "key": value pairs whose key names a
// secret, in a text that isn't one JSON value: several of them, one with other
// text around it or one that was cut. The quotes can be escaped, as in JSON
// inside a string: a quote's depth is the number of backslashes before it. It
// reads the text once.
func maskPairs(s string) string {
	var out strings.Builder
	done := 0             // s[:done] is in out
	last := map[int]int{} // depth: the last quote of it
	named := 0            // after the value of a "name" or "key" that names a secret
	for i := 0; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		depth := 0
		for depth < i && s[i-depth-1] == '\\' {
			depth++
		}
		open, opened := last[depth]
		last[depth] = i
		colon := skipSpace(s, i+1, depth)
		if !opened || colon >= len(s) || s[colon] != ':' || i-depth-open-1 > maxKey {
			continue
		}
		key := s[open+1 : i-depth]
		value := named > 0 && strings.EqualFold(key, "value") && adjacent(s, named, open-depth, depth)
		named = 0
		v := skipSpace(s, colon+1, depth)
		quote := v
		for quote < len(s) && s[quote] == '\\' {
			quote++
		}
		isText := quote < len(s) && s[quote] == '"'
		if !value && !secrets.IsSensitiveKey(key) {
			if isText && (strings.EqualFold(key, "name") || strings.EqualFold(key, "key")) {
				start := quote + 1
				head := s[start:min(len(s), start+maxKey)]
				if end := closing(head, 0, quote-v); end < len(head) && secrets.IsSensitiveKey(head[:end]) {
					named = start + end + quote - v + 1
				}
			}
			continue
		}
		var start, end, next int // s[start:end] is replaced, the reading goes on at next
		with := redact.Redacted
		switch {
		case v >= len(s):
			continue
		case isText:
			d := quote - v
			start = quote + 1
			end = closing(s, start, d)
			next = min(len(s), end+d)
			last[d] = next
		case s[v] == '{' || s[v] == '[':
			start, end = v, bracketEnd(s, v, depth)
			next = end - 1
		default:
			start, end = v, v
			for end < len(s) && !strings.ContainsRune(",}] \t\r\n\"\\", rune(s[end])) {
				end++
			}
			next = end - 1
			switch s[start:end] {
			case "null", "true", "false":
				end = start
			}
		}
		if i = max(i, next); end <= start {
			continue
		}
		if !isText {
			q := strings.Repeat(`\`, depth) + `"`
			with = q + with + q
		}
		out.WriteString(s[done:start])
		out.WriteString(with)
		done = end
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// skipSpace is where the space from i on ends. Inside a string a new line or a
// tab is written with backslashes.
func skipSpace(s string, i, depth int) int {
	for i < len(s) {
		if strings.IndexByte(" \t\r\n", s[i]) >= 0 {
			i++
			continue
		}
		j := i
		for depth > 0 && j < len(s) && s[j] == '\\' {
			j++
		}
		if j == i || j >= len(s) || strings.IndexByte("ntr", s[j]) < 0 {
			break
		}
		i = j + 1
	}
	return i
}

// adjacent says that only a comma is between the value that ends at from and
// the key whose quote begins at to.
func adjacent(s string, from, to, depth int) bool {
	i := skipSpace(s, from, depth)
	if i < len(s) && s[i] == ',' {
		i = skipSpace(s, i+1, depth)
	}
	return i == to
}

// closing is where the string that begins at start ends: at the backslashes of
// its closing quote, or at the end of the text when there is none.
func closing(s string, start, depth int) int {
	run := 0
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '\\':
			run++
			continue
		case '"':
			if run%(2*depth+2) == depth {
				return i - depth
			}
		}
		run = 0
	}
	return len(s)
}

// bracketEnd is where the object or array that begins at start ends: after its
// last bracket, or at the end of the text when that isn't there.
func bracketEnd(s string, start, depth int) int {
	open, run := 0, 0
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '\\':
			run++
			continue
		case '{', '[':
			open++
		case '}', ']':
			if open--; open == 0 {
				return i + 1
			}
		case '"':
			if run%(2*depth+2) == depth {
				i = closing(s, i+1, depth) + depth // its closing quote
			}
		}
		run = 0
	}
	return len(s)
}

// mask masks the secrets in a decoded JSON value.
func mask(v any) any {
	switch v := v.(type) {
	case string:
		return maskText(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = mask(v[i])
		}
		return out
	case map[string]any:
		// A "value" beside a "name" or "key" that names a secret is one.
		named := false
		for k, x := range v {
			if s, ok := x.(string); ok && (strings.EqualFold(k, "name") || strings.EqualFold(k, "key")) {
				named = named || secrets.IsSensitiveKey(s)
			}
		}
		out := make(map[string]any, len(v))
		for k, x := range v {
			switch x.(type) {
			case nil, bool:
			default:
				if secrets.IsSensitiveKey(k) || named && strings.EqualFold(k, "value") {
					x = redact.Redacted
				} else {
					x = mask(x)
				}
			}
			out[secrets.Text(k)] = x
		}
		return out
	}
	return v
}

// decode decodes one JSON value. Its numbers stay as they are written.
func decode(data []byte) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil, false
	}
	_, err := dec.Token()
	return v, err == io.EOF //nolint:errorlint // a decoder's end is io.EOF itself
}

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimSpace(b.Bytes()), err
}

// maskedInput is a call's input, masked and in at most most bytes. In a larger
// one the longest texts are cut; when that isn't enough there is none. Nor is
// there when it isn't an object.
func maskedInput(input json.RawMessage, most int) (out json.RawMessage, wasCut bool) {
	v, ok := decode(input)
	object, isObject := v.(map[string]any)
	if !ok || !isObject {
		return nil, false
	}
	whole := mask(object)
	// As it is stored and sent: with <, > and & escaped.
	fits := func(v any) json.RawMessage {
		if b, err := json.Marshal(v); err == nil && len(b) <= most {
			return b
		}
		return nil
	}
	if out = fits(whole); out != nil {
		return out, false
	}
	// The longest that every text can be.
	low, high := 0, most
	for low < high {
		mid := (low + high + 1) / 2
		if b := fits(shortened(whole, mid)); b != nil {
			out, low = b, mid
		} else {
			high = mid - 1
		}
	}
	return out, true
}

// shortened is v with each text cut to most bytes.
func shortened(v any, most int) any {
	switch v := v.(type) {
	case string:
		out, _ := shortBytes(v, most)
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = shortened(v[i], most)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = shortened(x, most)
		}
		return out
	}
	return v
}

const ellipsis = "…"

// shortBytes cuts a text to most bytes, the ellipsis at its end included.
func shortBytes(s string, most int) (string, bool) {
	if len(s) <= most {
		return s, false
	}
	n := max(0, most-len(ellipsis))
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + ellipsis, true
}

// short cuts a text to most code points, the ellipsis at its end included.
func short(s string, most int) (string, bool) {
	if utf8.RuneCountInString(s) <= most {
		return s, false
	}
	n := 0
	for i := range s {
		if n++; n == most {
			return s[:i] + ellipsis, true
		}
	}
	return s, false
}
