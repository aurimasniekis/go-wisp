package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestRouteLimits: each pattern with limits of its own is a route of the API,
// as written there.
func TestRouteLimits(t *testing.T) {
	db, err := store.Open(t.Context(), store.Options{Path: storetest.Path(t),
		Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mux, _ := routes(&Deps{DB: db})
	for pattern := range routeLimits {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{operator}", "me", "{id}", "x").Replace(path)
		r := httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody)
		if _, got := mux.Handler(r); got != pattern {
			t.Errorf("%s: the API routes it as %q", pattern, got)
		}
		if got, _ := limitsFor(r); got != pattern {
			t.Errorf("%s: matched as %q", pattern, got)
		}
	}
}
