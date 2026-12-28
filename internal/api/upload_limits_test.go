package api

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestUploadPlaces: the limits are per account and in total, and a place is
// given back however the upload ends, a panic included.
func TestUploadPlaces(t *testing.T) {
	u := &uploads{}
	var last func()
	for i := range uploadsInTotal {
		done, ok := u.take(fmt.Sprint(i / uploadsPerAccount))
		if !ok {
			t.Fatalf("upload %d refused", i+1)
		}
		last = done
	}
	if _, ok := u.take("another"); ok {
		t.Fatal("more than the total")
	}
	last()
	if _, ok := u.take("0"); ok {
		t.Fatal("more than an account may")
	}
	if _, ok := u.take("another"); !ok {
		t.Fatal("the place was not given back")
	}

	d := &Deps{DB: seededDB(t)}
	reached := 0
	h := d.admitUploads(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached++
		panic("boom")
	}))
	for range uploadsPerAccount + 1 {
		func() {
			defer func() { _ = recover() }()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, Prefix+"/attachments/me", http.NoBody))
		}()
	}
	if reached != uploadsPerAccount+1 {
		t.Fatalf("reached %d times", reached)
	}
}

func seededDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: storetest.Path(t),
		Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sd := setup.Default()
	sd.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	if _, err := setup.Seed(t.Context(), setup.NewStores(db), sd, "test"); err != nil {
		t.Fatal(err)
	}
	return db
}

// TestUploadPanic: a panic after the body was read leaves no temporary file.
func TestUploadPanic(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(make([]byte, 2<<20))
	_ = mw.Close()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, Prefix+"/attachments/me", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	h := routeTimes(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(8 << 10); err != nil {
			t.Error(err)
		}
		if left, _ := filepath.Glob(filepath.Join(tmp, "multipart-*")); len(left) != 1 {
			t.Errorf("temporary files during the request: %d", len(left))
		}
		panic("boom")
	}))
	func() {
		defer func() { _ = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), r)
	}()
	if left, _ := filepath.Glob(filepath.Join(tmp, "multipart-*")); len(left) > 0 {
		t.Errorf("temporary files left behind: %d", len(left))
	}
}
