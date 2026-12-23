package iosapp

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/redact"
)

// What leaves for the app of a tool call has its secrets masked, where they can
// be recognised (docs/ios-app.md, "What is masked"). Masking comes before
// cutting: a cut could take away what a secret is recognised by.

var secrets redact.Redactor

// maskText masks the secrets in a text. In one that is JSON the keys tell of
// secrets too.
func maskText(s string) string {
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		if v, ok := decode([]byte(t)); ok {
			if masked := mask(v); !reflect.DeepEqual(masked, v) {
				if out, err := encode(masked); err == nil {
					s = string(out)
				}
			}
		}
	}
	return secrets.Text(s)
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
		out := make(map[string]any, len(v))
		for k, x := range v {
			switch x.(type) {
			case nil, bool:
			default:
				if secrets.IsSensitiveKey(k) {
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
