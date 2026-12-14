package api_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

func TestOperatorRole(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	ctx := t.Context()
	items := trace.NewDBSink(c.db, nil)
	tr, err := conversation.New(ctx, conversation.Config{DB: c.db, Next: items})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, op := range []string{"me", "other"} {
		tr.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: op, Span: "t-" + op, Type: "operator.message", Source: "telegram_chat",
			Actor: trace.Actor{Kind: trace.ActorOperator}, Data: map[string]any{"text": "hello from " + op}})
	}
	tr.Close()
	items.Close()
	convOf := map[string]string{}
	_, _, l := c.do("GET", "/conversations", nil)
	for _, it := range l["items"].([]any) {
		m := it.(map[string]any)
		convOf[m["operator"].(string)] = m["id"].(string)
	}
	if len(convOf) != 2 {
		t.Fatalf("conversations %v", l)
	}
	if st, _, _ := c.do("POST", "/feedback", map[string]any{"conversation": convOf["me"], "body": "about me"}); st != 200 {
		t.Fatalf("admin feedback: %d", st)
	}

	// An operator account sees only its operator.
	acc, err := c.sign.Accounts.Create(ctx, "olive", "Olive", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, acc.ID, "operator", []string{"other"}); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := c.sign.IssueToken(ctx, acc.ID, "olive", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	o := *c
	o.token = tok

	st, _, l := o.do("GET", "/conversations", nil)
	if st != 200 || len(l["items"].([]any)) != 1 || l["items"].([]any)[0].(map[string]any)["operator"] != "other" {
		t.Fatalf("operator's conversations: %d %v", st, l)
	}
	if st, _, _ := o.do("GET", "/conversations/"+convOf["me"], nil); st != 404 {
		t.Errorf("another operator's conversation: %d", st)
	}
	if st, _, _ := o.do("GET", "/conversations/"+convOf["other"], nil); st != 200 {
		t.Errorf("own conversation: %d", st)
	}
	if st, _, l := o.do("GET", "/feedback", nil); st != 200 || len(l["items"].([]any)) != 0 {
		t.Errorf("feedback on another operator's conversation is listed: %d %v", st, l)
	}
	if st, _, _ := o.do("POST", "/feedback", map[string]any{"conversation": convOf["me"], "body": "x"}); st != 404 {
		t.Errorf("feedback on another operator's conversation: %d", st)
	}
	if st, _, _ := o.do("POST", "/feedback", map[string]any{"conversation": convOf["other"], "body": "mine"}); st != 200 {
		t.Errorf("feedback on own conversation: %d", st)
	}
	if st, _, _ := o.do("GET", "/playground/me/prompts", nil); st != 404 {
		t.Errorf("another operator's playground: %d", st)
	}
	if st, _, _ := o.do("GET", "/config/operator", nil); st != 403 {
		t.Errorf("configuration: %d", st)
	}
	if st, _, _ := o.do("GET", "/system", nil); st != 200 {
		t.Errorf("system: %d", st)
	}

	// The last admin stays one.
	admin, err := c.sign.Accounts.Get(ctx, "tester")
	if err != nil {
		t.Fatal(err)
	}
	var ae *apperr.Error
	if err := c.sign.Accounts.SetAccess(ctx, admin.ID, "operator", nil); !errors.As(err, &ae) || ae.Code != apperr.CodeConflict {
		t.Errorf("demoting the last admin: %v", err)
	}
	if err := c.sign.Accounts.Delete(ctx, admin.ID); err == nil {
		t.Error("deleting the last admin: no error")
	}
	if a, _ := c.sign.Accounts.Get(ctx, "olive"); len(a.Operators) != 1 || a.Role != "operator" {
		t.Errorf("olive: %+v", a)
	}
}
