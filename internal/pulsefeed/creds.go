package pulsefeed

import (
	"encoding/base64"
	"errors"
	"regexp"
	"strings"

	"github.com/nats-io/jwt/v2"
)

// The signature ends lazily: with the line breaks lost, the END line's
// dashes follow it, and an Ed25519 signature's last base64url character is
// never a dash.
var (
	credsJWT  = regexp.MustCompile(`-{3,}BEGIN NATS USER JWT-{3,}\s*([A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+?)\s*-{3,}END NATS USER JWT-{3,}`)
	credsSeed = regexp.MustCompile(`-{3,}BEGIN USER NKEY SEED-{3,}\s*(SU[A-Z2-7]+)\s*-{3,}END USER NKEY SEED-{3,}`)
)

// ErrCreds is creds that hold no user JWT and seed.
var ErrCreds = errors.New("not a NATS .creds file: no user JWT and seed in it")

// Creds returns a Pulse client's .creds as NATS reads them, from what a
// person stored: the file as it is, the file with its line breaks lost
// (pasted into a one-line field) or changed (CRLF), or the file in base64.
// It never puts the value in its error.
func Creds(v []byte) ([]byte, error) {
	s := strings.TrimSpace(string(v))
	if !strings.Contains(s, "BEGIN") {
		if b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), "")); err == nil {
			s = string(b)
		}
	}
	j, k := credsJWT.FindStringSubmatch(s), credsSeed.FindStringSubmatch(s)
	if j == nil || k == nil {
		return nil, ErrCreds
	}
	return jwt.FormatUserConfig(j[1], []byte(k[1]))
}
