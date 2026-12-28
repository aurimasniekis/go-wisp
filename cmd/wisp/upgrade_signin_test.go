package main

import (
	"fmt"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/otp"

	"github.com/aurimasniekis/go-wisp/internal/signin"
)

// upgrade051 is a database of 0.5.1 with sam signed in, a second factor, a
// linked identity and an API token, made as those of upgrades are.
var upgrade051 = upgrade{version: "0.5.1", now: "2026-12-28T20:03:21.386305811Z",
	session: "TxHsxkX3TvklmZSvzVNacnJa2O39WRkuaU9G0XGTO0I", token: "wisp_at_96XLfHpsMwqd6mR9MkdfB9j0aYbjbfs1QFUGnESRAUM",
	totp: "77URLHKNLVSUCPFVXU5MAZUIZURHSJOK", recovery: "s1v9-705s-2s64-8b1m"}

// TestUpgrade051SignIn: opening a database of 0.5.1 changes nothing in it, and
// everything that signs in there still does.
func TestUpgrade051SignIn(t *testing.T) {
	ctx := t.Context()
	path := upgrade051.load(t)
	schema, before := contents(t, path)
	if err := mustOpen(t, path).Close(); err != nil {
		t.Fatal(err)
	}
	after, rows := contents(t, path)
	diffLines(t, "schema", after, schema)
	for table, want := range before {
		if fmt.Sprint(rows[table]) != fmt.Sprint(want) {
			t.Errorf("%s:\n got %v\nwant %v", table, rows[table], want)
		}
	}

	up := openUpgrade(t, upgrade051, signin.SSO{}, nil)
	verifyModules(t, up.db)
	if !up.signedIn(t, upgrade051.session) {
		t.Error("the browser session is gone")
	}
	if _, err := up.tm.Authenticate(ctx, upgrade051.token, netip.MustParseAddr("192.0.2.1")); err != nil {
		t.Errorf("the API token: %v", err)
	}
	u, err := up.s.Accounts.UserByIdentity(ctx, "http://127.0.0.1:38403", "user-1")
	if err != nil || u.Username != "sam" {
		t.Errorf("the linked identity: %+v %v", u, err)
	}
	key, err := otp.DecodeSecret(upgrade051.totp)
	if err != nil {
		t.Fatal(err)
	}
	up.now = up.now.Add(time.Minute) // past the code used to turn it on
	totp := otp.TOTP{}
	for _, second := range [][2]string{{"code", totp.Code(key, totp.Step(up.now))}, {"recovery_code", upgrade051.recovery}} {
		w, me := up.call(t, "POST", "/api/v1/auth/login", `{"username":"sam","password":"`+upgradePassword+`"}`, "")
		if w.Code != http.StatusOK || me["mfa_required"] != true {
			t.Fatalf("sign-in: %d %v", w.Code, me)
		}
		csrf, _ := me["csrf_token"].(string)
		w, me = up.call(t, "POST", "/api/v1/auth/login/2fa", `{"`+second[0]+`":"`+second[1]+`"}`, csrf, w.Result().Cookies()...)
		if w.Code != http.StatusOK {
			t.Fatalf("second factor (%s): %d %v", second[0], w.Code, me)
		}
		csrf, _ = me["csrf_token"].(string)
		if w, _ := up.call(t, "POST", "/api/v1/auth/logout", "", csrf, w.Result().Cookies()...); w.Code != http.StatusNoContent {
			t.Errorf("sign-out: %d", w.Code)
		}
	}
	if !up.signedIn(t, upgrade051.session) {
		t.Error("the browser session ended with the others")
	}
}
