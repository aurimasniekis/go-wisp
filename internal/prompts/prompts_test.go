package prompts_test

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func open(t *testing.T) *prompts.Store {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return prompts.New(db, nil)
}

func TestLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := open(t)
	p, err := s.Create(ctx, "me", "front", "Front", "", "one\ntwo\n")
	if err != nil || p.Latest == nil || p.Latest.Number != 1 || p.Draft != nil {
		t.Fatalf("create %+v, %v", p, err)
	}
	if _, err := s.Create(ctx, "me", "front", "Front", "", "x"); apperr.CodeOf(err) != apperr.CodeAlreadyExists {
		t.Errorf("second create: %v", err)
	}
	if _, err := s.SaveDraft(ctx, "me", "front", "", "", 0); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("empty draft: %v", err)
	}
	d, err := s.SaveDraft(ctx, "me", "front", "one\nthree\n", "try", 0)
	if err != nil || d.Number != 0 || d.State != prompts.Draft || d.Revision != 1 {
		t.Fatalf("draft %+v, %v", d, err)
	}
	if _, err := s.SaveDraft(ctx, "me", "front", "x", "", 0); apperr.CodeOf(err) != apperr.CodeConflict {
		t.Errorf("second draft without revision: %v", err)
	}
	if _, err := s.SaveDraft(ctx, "me", "front", "x", "", 5); apperr.CodeOf(err) != apperr.CodePrecondition {
		t.Errorf("stale draft: %v", err)
	}
	if d, err = s.SaveDraft(ctx, "me", "front", "one\nthree\nfour\n", "try", 1); err != nil || d.Revision != 2 {
		t.Fatalf("draft update %+v, %v", d, err)
	}
	if _, err := s.Publish(ctx, "me", "front", 0); apperr.CodeOf(err) != apperr.CodePreconditionRequired {
		t.Errorf("publish without revision: %v", err)
	}
	v2, err := s.Publish(ctx, "me", "front", 2)
	if err != nil || v2.Number != 2 || v2.State != prompts.Published || v2.Ref() != "front@2" {
		t.Fatalf("publish %+v, %v", v2, err)
	}
	p, err = s.Get(ctx, "front")
	if err != nil || p.Draft != nil || p.Latest.Number != 2 || len(p.Versions) != 2 {
		t.Fatalf("after publish %+v, %v", p, err)
	}
	v1 := p.Versions[1]
	want := []prompts.Line{{"same", "one"}, {"del", "two"}, {"add", "three"}, {"add", "four"}}
	if got := prompts.Diff(v1.Body, v2.Body); !reflect.DeepEqual(got, want) {
		t.Errorf("diff = %v", got)
	}
	v3, err := s.Rollback(ctx, "me", "front", v1.ID)
	if err != nil || v3.Number != 3 || v3.Body != v1.Body {
		t.Fatalf("rollback %+v, %v", v3, err)
	}
	if ok, err := s.PublishBody(ctx, "me", "front", v1.Body, ""); err != nil || ok {
		t.Errorf("publishing the latest text again: %v %v", ok, err)
	}
	if _, err := s.SaveDraft(ctx, "me", "front", "draft", "", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.DiscardDraft(ctx, "me", "front", 0); err != nil {
		t.Fatal(err)
	}
	if p, err = s.UpdateMeta(ctx, "me", "front", "The Front", "its prompt", p.Revision); apperr.CodeOf(err) != apperr.CodePrecondition {
		t.Errorf("stale meta update: %v", err)
	}
	cur, _ := s.Get(ctx, "front")
	if p, err = s.UpdateMeta(ctx, "me", "front", "The Front", "its prompt", cur.Revision); err != nil || p.Name != "The Front" {
		t.Errorf("meta %+v, %v", p, err)
	}
}
