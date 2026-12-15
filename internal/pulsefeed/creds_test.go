package pulsefeed

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

func TestCreds(t *testing.T) {
	akp, _ := nkeys.CreateAccount()
	ukp, _ := nkeys.CreateUser()
	upub, _ := ukp.PublicKey()
	tok, err := jwt.NewUserClaims(upub).Encode(akp)
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := ukp.Seed()
	file, err := jwt.FormatUserConfig(tok, seed)
	if err != nil {
		t.Fatal(err)
	}
	pasted := strings.Join(strings.Fields(string(file)), " ") // a one-line field
	glued := strings.ReplaceAll(string(file), "\n", "")       // no spaces either
	for name, v := range map[string]string{
		"file": string(file), "crlf": strings.ReplaceAll(string(file), "\n", "\r\n"), "pasted": pasted, "glued": glued,
		"base64": base64.StdEncoding.EncodeToString(file), "base64 wrapped": base64.StdEncoding.EncodeToString(file)[:40] + "\n" + base64.StdEncoding.EncodeToString(file)[40:],
	} {
		got, err := Creds([]byte(v))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		gotJWT, err := jwt.ParseDecoratedJWT(got)
		if err != nil || gotJWT != tok {
			t.Errorf("%s: jwt %v", name, err)
		}
		kp, err := jwt.ParseDecoratedNKey(got)
		if err != nil {
			t.Errorf("%s: seed %v", name, err)
			continue
		}
		if pub, _ := kp.PublicKey(); pub != upub {
			t.Errorf("%s: another key", name)
		}
	}
	for _, v := range []string{"", "hunter2", tok, string(seed)} {
		if _, err := Creds([]byte(v)); !errors.Is(err, ErrCreds) || (v != "" && strings.Contains(err.Error(), v)) {
			t.Errorf("%q: %v", v, err)
		}
	}
}
