package auditlog_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/httpmw"

	"github.com/aurimasniekis/go-wisp/internal/auditlog"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestMiddleware(t *testing.T) {
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l, err := auditlog.Open(t.Context(), db, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := l.Middleware("terralink", "/api/v1/terralink")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/terralink/resources/bad" {
			http.Error(w, "no", http.StatusUnprocessableEntity)
		}
	}))
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/v1/terralink/resources/x", nil),
		httptest.NewRequest(http.MethodPut, "/api/v1/terralink/resources/x", nil),
		httptest.NewRequest(http.MethodDelete, "/api/v1/terralink/resources/bad", nil),
	} {
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	recs, err := l.Chain.Query(t.Context(), auditchain.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("%d events, want 2 (no GET)", len(recs))
	}
	put, del := recs[0].Event, recs[1].Event
	if put.Action != "terralink.put" || put.Outcome != audit.OutcomeSuccess || put.Target != (audit.Target{Kind: "resources", ID: "x"}) ||
		put.Actor.Kind != audit.KindAnonymous || put.Meta.Via != "terralink" || !put.Meta.IP.IsValid() {
		t.Errorf("put: %+v", put)
	}
	if del.Action != "terralink.delete" || del.Outcome != audit.OutcomeFailure || del.Details["status"] != json.Number("422") {
		t.Errorf("delete: %+v", del)
	}
	// Behind a trusted proxy the address is the resolved one, not the peer's.
	client := netip.MustParseAddr("2001:db8::7")
	r := httptest.NewRequest(http.MethodPost, "/api/v1/terralink/resources/y", nil)
	h.ServeHTTP(httptest.NewRecorder(), r.WithContext(httpmw.WithClientIP(r.Context(), client)))
	if recs, err = l.Chain.Query(t.Context(), auditchain.Filter{}); err != nil {
		t.Fatal(err)
	}
	if got := recs[len(recs)-1].Event.Meta.IP; got != client {
		t.Errorf("address %s, want %s", got, client)
	}
	if auditlog.Outcome(403) != audit.OutcomeDenied || auditlog.Outcome(204) != audit.OutcomeSuccess {
		t.Error("outcomes")
	}
}
