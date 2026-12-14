package secrets_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/keyring"

	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestSecrets(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t.Setenv(secrets.EnvKEKFile, "")
	t.Setenv(secrets.EnvKEK, "")
	if _, err := secrets.LoadKEK(""); err == nil {
		t.Fatal("no KEK accepted")
	}
	kek, err := secrets.LoadKEK(filepath.Join(dir, "dev.kek"))
	if err != nil {
		t.Fatal(err)
	}
	kr, err := secrets.OpenKeyring(ctx, db, kek)
	if err != nil {
		t.Fatal(err)
	}
	s := secrets.New(db, kr, nil)
	val := func(v string) *string { return &v }

	if _, err := s.Put(ctx, "me", secrets.Put{Name: "bad-name", Value: val("x")}); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("bad name: %v", err)
	}
	if _, err := s.Put(ctx, "me", secrets.Put{Name: "ORBIT_TOKEN"}); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("create without a value: %v", err)
	}
	sec, err := s.Put(ctx, "me", secrets.Put{Name: "ORBIT_TOKEN", Description: "reminders", Value: val("tok-1")})
	if err != nil || sec.Version != 1 || sec.Revision != 1 {
		t.Fatalf("create %+v, %v", sec, err)
	}
	if _, err := s.Put(ctx, "me", secrets.Put{Name: "ORBIT_TOKEN", Value: val("x")}); apperr.CodeOf(err) != apperr.CodeAlreadyExists {
		t.Errorf("second create: %v", err)
	}
	// A description change keeps the value; a value rotates it.
	if sec, err = s.Put(ctx, "me", secrets.Put{Name: "ORBIT_TOKEN", Description: "the reminders app", IfMatch: 1}); err != nil || sec.Version != 1 || sec.Revision != 2 {
		t.Fatalf("describe %+v, %v", sec, err)
	}
	if v, ok, err := s.Value(ctx, "ORBIT_TOKEN"); err != nil || !ok || v != "tok-1" {
		t.Errorf("value %q %v %v", v, ok, err)
	}
	if sec, err = s.Put(ctx, "me", secrets.Put{Name: "ORBIT_TOKEN", Value: val("tok-2"), IfMatch: 2}); err != nil || sec.Version != 2 {
		t.Fatalf("rotate %+v, %v", sec, err)
	}
	if _, err := s.Put(ctx, "me", secrets.Put{Name: "ORBIT_TOKEN", Value: val("x"), IfMatch: 2}); apperr.CodeOf(err) != apperr.CodePrecondition {
		t.Errorf("stale rotate: %v", err)
	}
	// The value is sealed for its row: the column holds no plaintext, and a
	// value copied to another row does not open.
	var raw []byte
	if err := db.Read().QueryRowContext(ctx, `SELECT value_enc FROM secrets WHERE name = 'ORBIT_TOKEN'`).Scan(&raw); err != nil || strings.Contains(string(raw), "tok-2") {
		t.Fatalf("stored value: %v", err)
	}
	if _, err := s.Put(ctx, "me", secrets.Put{Name: "OTHER", Value: val("o")}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE secrets SET value_enc = ? WHERE name = 'OTHER'`, raw); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Value(ctx, "OTHER"); err == nil {
		t.Error("a value moved to another row opened")
	}
	// Lookup: the store first, then the environment.
	t.Setenv("ONLY_ENV", "from-env")
	l := s.Lookup(ctx)
	if l.Get("ORBIT_TOKEN") != "tok-2" || l.Get("ONLY_ENV") != "from-env" || l.Get("MISSING") != "" || len(l.FromEnv) != 1 {
		t.Errorf("lookup: %v", l.FromEnv)
	}
	if l.Get("OTHER") != "" || l.Err() == nil {
		t.Error("lookup of a broken value")
	}
	// A wrong KEK is refused.
	other := make([]byte, keyring.KEKSize)
	other[0] = 1
	if _, err := secrets.OpenKeyring(ctx, db, other); err == nil {
		t.Error("a wrong KEK opened the keyring")
	}
	if err := s.Delete(ctx, "OTHER", 0); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "ORBIT_TOKEN" {
		t.Errorf("list %+v, %v", list, err)
	}
}
