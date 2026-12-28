package api_test

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// appBytes is what an app that knows nothing of topics gets: snapshot, history
// and stream, byte for byte. Only the test server's address differs.
func appBytes(t *testing.T, c *client) string {
	t.Helper()
	var out strings.Builder
	for _, path := range []string{"/app/me/snapshot", "/app/me/snapshot?messages=200", "/app/me/chats/1/messages?limit=200",
		"/app/me/chats/1/messages?limit=7&before=60", "/app/me/chats/1/messages?limit=200&inner=true"} {
		st, _, body := rawGet(c, path)
		fmt.Fprintf(&out, "%s %d\n%s\n", path, st, strings.TrimSpace(string(body)))
	}
	for _, path := range []string{"/app/me/events?cursor=0-0", "/app/me/events?cursor=0-0&inner=true"} {
		s := c.events(path)
		frames, ready := s.untilReady()
		s.close()
		fmt.Fprintf(&out, "%s\n", path)
		for _, f := range frames {
			fmt.Fprintf(&out, "%s %s %s\n", f.event, f.id, f.data)
		}
		fmt.Fprintf(&out, "ready at %s\n", ready.envelope(t)["cursor"])
	}
	return strings.ReplaceAll(out.String(), c.srv.URL, "http://server")
}

// loadOldLog fills the database with the log of testdata/log-0.4.0.sql.
func loadOldLog(t *testing.T, c *client) {
	t.Helper()
	dump, err := os.ReadFile(filepath.Join("..", "applog", "testdata", "log-0.4.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.Write().ExecContext(t.Context(), string(dump)); err != nil {
		t.Fatal(err)
	}
}

// An app that doesn't ask for topics gets what the version before gave it, byte
// for byte (testdata/app-0.4.0.txt, made by that version from the same log),
// also once another one asked.
func TestAppBeforeTopics(t *testing.T) {
	t.Parallel()
	c, _ := appLogServer(t)
	loadOldLog(t, c)
	b, err := os.ReadFile(filepath.Join("testdata", "app-0.4.0.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := string(b)
	check := func(when string) {
		t.Helper()
		got, wanted := strings.Split(appBytes(t, c), "\n"), strings.Split(want, "\n")
		for i := range max(len(got), len(wanted)) {
			if i >= len(got) || i >= len(wanted) || got[i] != wanted[i] {
				t.Fatalf("%s: line %d of %d, %d differs:\n%.300s\nwant\n%.300s", when, i+1, len(got), len(wanted),
					strings.Join(got[min(i, len(got)):], "\n"), strings.Join(wanted[min(i, len(wanted)):], "\n"))
			}
		}
	}
	check("after the update")
	if st, _, body := c.do("GET", "/app/me/snapshot?topics=true", nil); st != http.StatusOK {
		t.Fatalf("%d %v", st, body)
	}
	check("after a request with topics")
}

func appWrite(t *testing.T, l *applog.Log, fn func(*applog.Tx) error) {
	t.Helper()
	if err := l.Write(t.Context(), "me", fn); err != nil {
		t.Fatal(err)
	}
}

// appTalk is a talk with one message and one answer, sorted.
func appTalk(t *testing.T, l *applog.Log, client int64, text string, s applog.Sorting) (topic int64, rows []int64) {
	t.Helper()
	a, _, err := l.Accept(t.Context(), "me", applog.Send{ClientID: client, Chat: applog.QuickChat, Written: time.Now(), Text: text, Format: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := l.Row(t.Context(), "me", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	appWrite(t, l, func(tx *applog.Tx) error {
		if err := tx.Change(a.ID, func(r *applog.Row) { r.State = applog.StateDone }); err != nil {
			return err
		}
		out, err := tx.Insert(applog.Row{Chat: applog.QuickChat, Talk: r.Talk, From: applog.FromAssistant, Text: "Sure.", Format: "markdown", ReplyTo: a.ID})
		if err != nil {
			return err
		}
		rows = []int64{a.ID, out[0].ID}
		if err := tx.EndTalk(r.Talk); err != nil {
			return err
		}
		topic, err = tx.SortTalk(r.Talk, s)
		return err
	})
	return topic, rows
}

func TestAppTopics(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	if err := l.BeginTalks(t.Context(), "me"); err != nil {
		t.Fatal(err)
	}
	st, _, snap := c.do("GET", "/app/me/snapshot?topics=true", nil)
	if st != http.StatusOK || snap["unread_total"] != float64(0) || len(snap["chats"].([]any)) != 1 {
		t.Fatalf("empty snapshot: %d %v", st, snap)
	}
	cursor := snap["cursor"].(string)
	topic, rows := appTalk(t, l, 1, "Find two hotels", applog.Sorting{Keep: true, Title: "Lisbon in May"})
	small, few := appTalk(t, l, 2, "Lights off", applog.Sorting{Title: "Lights", Why: "A switch.", Model: "haiku", Cost: 0.0004})

	_, _, snap = c.do("GET", "/app/me/snapshot?topics=true", nil)
	chats := snap["chats"].([]any)
	quick, one := chats[0].(map[string]any), chats[1].(map[string]any)
	info, _ := one["topic"].(map[string]any)
	if len(chats) != 3 || snap["unread_total"] != float64(2) || quick["kind"] != "quick" || quick["topic"] != nil || len(quick["messages"].([]any)) != 4 ||
		one["id"] != float64(topic) || one["kind"] != "topic" || one["unread"] != float64(1) || one["taken_up_to"] != float64(rows[0]) ||
		one["has_more"] != true || !slices.Equal(rowIDs(one["messages"]), []int{int(rows[1])}) {
		t.Errorf("snapshot %v", snap)
	}
	if info["title"] != "Lisbon in May" || info["rev"] != float64(1) || info["named_by"] != "server" || info["small"] != false || info["archived"] != false ||
		!appTimePattern.MatchString(info["created_at"].(string)) {
		t.Errorf("topic %v", info)
	}
	if row := one["messages"].([]any)[0].(map[string]any); row["chat"] != float64(1) || row["topic"] != float64(topic) || row["rev"] != float64(2) {
		t.Errorf("row %v", row)
	}
	_, _, snap = c.do("GET", "/app/me/snapshot?topics=true&topic_messages=0", nil)
	if one := snap["chats"].([]any)[1].(map[string]any); len(one["messages"].([]any)) != 0 || one["has_more"] != true {
		t.Errorf("without messages: %v", one)
	}
	_, _, page := c.do("GET", fmt.Sprintf("/app/me/chats/%d/messages", topic), nil)
	if !slices.Equal(rowIDs(page["messages"]), []int{int(rows[0]), int(rows[1])}) || page["has_more"] != false {
		t.Errorf("history %v", page)
	}

	// Why each talk went where it did.
	st, _, told := c.do("GET", "/app/me/talks", nil)
	talks, _ := told["talks"].([]any)
	if st != http.StatusOK || len(talks) != 2 {
		t.Fatalf("talks: %d %v", st, told)
	}
	if k := talks[0].(map[string]any); k["topic"] != float64(small) || k["keep"] != false || k["sorted"] != true || k["title"] != "Lights" ||
		k["why"] != "A switch." || k["model"] != "haiku" || k["cost_usd"] != 0.0004 || k["tries"] != float64(0) || !appTimePattern.MatchString(k["ended_at"].(string)) {
		t.Errorf("talk %v", k)
	}
	if st, _, body := c.do("GET", "/app/nobody/talks", nil); st != http.StatusNotFound && st != http.StatusForbidden {
		t.Errorf("another operator's talks: %d %v", st, body)
	}

	// By hand: made once, changed, deleted.
	mine := map[string]any{"client_id": "812", "title": "  Kitchen "}
	st, _, made := c.do("POST", "/app/me/chats", mine)
	if st != http.StatusCreated || made["kind"] != "topic" || made["rev"] != float64(1) || made["topic"].(map[string]any)["title"] != "Kitchen" ||
		made["topic"].(map[string]any)["named_by"] != "operator" {
		t.Fatalf("made: %d %v", st, made)
	}
	for _, field := range []string{"messages", "has_more"} {
		if v, has := made[field]; has {
			t.Errorf("%s: %v", field, v)
		}
	}
	path := fmt.Sprintf("/app/me/chats/%v", made["id"])
	st, _, changed := c.do("PATCH", path, map[string]any{"title": "New kitchen", "archived": true})
	if info := changed["topic"].(map[string]any); st != http.StatusOK || info["rev"] != float64(2) || info["title"] != "New kitchen" || info["archived"] != true {
		t.Errorf("changed: %d %v", st, changed)
	}
	st, _, again := c.do("POST", "/app/me/chats", mine)
	if st != http.StatusOK || again["id"] != made["id"] || again["topic"].(map[string]any)["title"] != "New kitchen" {
		t.Errorf("repeat: %d %v", st, again)
	}
	st, _, unnamed := c.do("POST", "/app/me/chats", map[string]any{"client_id": "813", "title": nil})
	if info := unnamed["topic"].(map[string]any); st != http.StatusCreated || info["named_by"] != "server" || info["title"] != nil {
		t.Errorf("without a title: %d %v", st, unnamed)
	}
	st, _, moved := c.do("POST", "/app/me/chats", map[string]any{"client_id": "814", "row": few[1]})
	if st != http.StatusCreated || moved["topic"].(map[string]any)["title"] != "Lights" || moved["unread"] != float64(1) {
		t.Errorf("a talk of the small things: %d %v", st, moved)
	}
	for range 2 {
		if st, _, body := c.do("DELETE", path, nil); st != http.StatusNoContent {
			t.Errorf("delete: %d %v", st, body)
		}
	}
	if st, _, body := c.do("DELETE", fmt.Sprintf("/app/me/chats/%d", topic), nil); st != http.StatusNoContent {
		t.Errorf("delete: %d %v", st, body)
	}

	s := c.events("/app/me/events?topics=true&cursor=" + cursor)
	frames, _ := s.untilReady()
	s.close()
	var got []string
	for _, f := range frames {
		data := f.envelope(t)["data"].(map[string]any)
		switch f.event {
		case "chat":
			got = append(got, fmt.Sprintf("chat %v deleted %v", data["chat"], data["deleted"]))
			if (data["topic"] == nil) != (data["deleted"] == true) || data["unread_total"] != float64(1) {
				t.Errorf("chat event %v", data)
			}
		case "gone":
			got = append(got, fmt.Sprintf("gone %v", data["id"]))
		case "message":
			got = append(got, fmt.Sprintf("row %v in %v", data["id"], data["topic"]))
		case "read":
			if data["unread_total"] != float64(1) {
				t.Errorf("read event %v", data)
			}
		}
	}
	for _, want := range []string{fmt.Sprintf("chat %d deleted true", topic), fmt.Sprintf("gone %d", rows[0]), fmt.Sprintf("gone %d", rows[1]),
		fmt.Sprintf("chat %d deleted <nil>", small), fmt.Sprintf("chat %v deleted <nil>", moved["id"]), fmt.Sprintf("row %d in %v", few[0], moved["id"])} {
		if !slices.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}

	// Nothing says yet that topics are there.
	_, _, app := c.do("GET", "/app", nil)
	if limits := app["limits"].(map[string]any); slices.Contains(app["features"].([]any), any("topics")) || limits["topics"] != float64(500) ||
		limits["topics_all"] != float64(5000) || limits["title_chars"] != float64(80) {
		t.Errorf("GET /app: %v", app)
	}
}

func TestAppTopicsRefuse(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	if err := l.BeginTalks(t.Context(), "me"); err != nil {
		t.Fatal(err)
	}
	topic, rows := appTalk(t, l, 1, "A plan", applog.Sorting{Keep: true, Title: "A plan"})
	path := fmt.Sprintf("/app/me/chats/%d", topic)
	busy, _, err := l.CreateTopic(t.Context(), "me", 50, "Busy", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Accept(t.Context(), "me", applog.Send{ClientID: 51, Chat: busy.ID, Text: "wait", Format: "plain"}); err != nil {
		t.Fatal(err)
	}
	gone, _, err := l.CreateTopic(t.Context(), "me", 52, "Gone", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.DeleteTopic(t.Context(), "me", gone.ID); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		method, path string
		body         any
		status       int
		code         string
	}{
		{"POST", "/app/me/chats", map[string]any{"title": "x"}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "+1"}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "2", "title": " "}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "2", "title": "a\nb"}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "2", "title": strings.Repeat("ä", 81)}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "2", "title": "a" + string(rune(0x2028)) + "b"}, 422, "validation_failed"},
		{"PATCH", path, map[string]any{"title": "a" + string(rune(0x2029)) + "b"}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "2", "titel": "x"}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "2", "row": 0}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "2", "row": rows[0]}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "2", "row": 999}, 422, "validation_failed"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "52"}, 404, "not_found"},
		{"POST", "/app/me/chats", map[string]any{"client_id": "2", "title": strings.Repeat("ä", 80)}, 201, ""},
		{"PATCH", path, map[string]any{"title": ""}, 422, "validation_failed"},
		{"PATCH", path, map[string]any{"archived": "yes"}, 422, "validation_failed"},
		{"PATCH", path, []int{1}, 422, "validation_failed"},
		{"PATCH", path, map[string]any{}, 200, ""},
		{"PATCH", path, map[string]any{"title": nil, "archived": nil}, 200, ""},
		{"PATCH", "/app/me/chats/1", map[string]any{"title": "x"}, 409, "not_a_topic"},
		{"DELETE", "/app/me/chats/1", nil, 409, "not_a_topic"},
		{"PATCH", "/app/me/chats/99", map[string]any{"title": "x"}, 404, "not_found"},
		{"DELETE", "/app/me/chats/99", nil, 404, "not_found"},
		{"DELETE", fmt.Sprintf("/app/me/chats/%d", busy.ID), nil, 409, "chat_busy"},
		{"PATCH", fmt.Sprintf("/app/me/chats/%d", gone.ID), map[string]any{"title": "x"}, 404, "not_found"},
		{"GET", fmt.Sprintf("/app/me/chats/%d/messages", gone.ID), nil, 404, "not_found"},
		{"POST", fmt.Sprintf("/app/me/chats/%d/read", gone.ID), map[string]any{"up_to": 1}, 404, "not_found"},
		{"GET", "/app/me/snapshot?topics=1", nil, 422, "validation_failed"},
		{"GET", "/app/me/snapshot?topics=true&topic_messages=51", nil, 422, "validation_failed"},
		{"GET", "/app/me/events?cursor=0-0&topics=yes", nil, 422, "validation_failed"},
	} {
		st, _, body := c.do(tt.method, tt.path, tt.body)
		if code, _ := body["code"].(string); st != tt.status || code != tt.code {
			t.Errorf("%s %s %v: %d %v, want %d %s", tt.method, tt.path, tt.body, st, body, tt.status, tt.code)
		}
	}
}

// A topic belongs to its operator: for everyone else it doesn't exist.
func TestAppTopicsScope(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	_, phone := operatorAccount(t, c, "remy", "", nil)
	_, reader := operatorAccount(t, c, "wren", "", []rbac.Permission{{Object: "app", Action: "read"}})
	theirs, _, err := l.CreateTopic(t.Context(), "other", 1, "Not yours", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	mine, _, err := l.CreateTopic(t.Context(), "me", 1, "Mine", 0, nil)
	if err != nil || mine.ID != theirs.ID {
		t.Fatalf("%+v, %v", mine, err)
	}
	for client := range int64(2) {
		if _, _, err := l.CreateTopic(t.Context(), "other", 2+client, "Nor this", 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, route := range []struct {
		method, path string
		body         any
	}{
		{"POST", "", map[string]any{"client_id": "3"}},
		{"PATCH", "/%d", map[string]any{"title": "x"}},
		{"GET", "/%d/messages", nil},
		{"POST", "/%d/read", map[string]any{"up_to": 1}},
		{"DELETE", "/%d", nil},
	} {
		path := func(operator string, chat int64) string {
			if route.path == "" {
				return "/app/" + operator + "/chats"
			}
			return "/app/" + operator + "/chats" + fmt.Sprintf(route.path, chat)
		}
		for _, operator := range []string{"other", "nobody"} {
			if st, _, body := phone.do(route.method, path(operator, theirs.ID), route.body); st != http.StatusNotFound || body["code"] != "not_found" {
				t.Errorf("%s %s: %d %v", route.method, path(operator, theirs.ID), st, body)
			}
		}
		// The other's last topic has an id this operator never had.
		if route.path != "" {
			if st, _, body := phone.do(route.method, path("me", theirs.ID+2), route.body); st != http.StatusNotFound || body["code"] != "not_found" {
				t.Errorf("%s of the other's id: %d %v", route.method, st, body)
			}
		}
		if route.method != "GET" {
			if st, _, body := reader.do(route.method, path("me", mine.ID), route.body); st != http.StatusForbidden || body["code"] != "forbidden" {
				t.Errorf("%s with app:read: %d %v", route.method, st, body)
			}
		}
		if st, _, body := phone.do(route.method, path("me", mine.ID), route.body); st/100 != 2 {
			t.Errorf("%s of the own: %d %v", route.method, st, body)
		}
	}
	if s, err := l.TopicSnapshot(t.Context(), "other", 1, 1); err != nil || len(s.Chats) != 4 || s.Chats[1].Topic.Title != "Not yours" {
		t.Errorf("the other's topics: %+v, %v", s, err)
	}
}

// The first request with topics=true begins the talks, on the snapshot or the
// stream; one without doesn't.
func TestAppTopicsBeginTalks(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"snapshot", "events"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			c, l := appLogServer(t)
			ask := func(topics string) {
				t.Helper()
				if path == "snapshot" {
					c.do("GET", "/app/me/snapshot?topics="+topics, nil)
					return
				}
				s := c.events("/app/me/events?cursor=0-0&topics=" + topics)
				s.untilReady()
				s.close()
			}
			for i, topics := range []string{"false", "true"} {
				ask(topics)
				appSend(t, l, "me", int64(i+1), "hello")
				if _, err := l.Still(t.Context(), "me"); (err == nil) != (topics == "true") || err != nil && !errors.Is(err, applog.ErrNoRow) {
					t.Errorf("after topics=%s: %v", topics, err)
				}
			}
		})
	}
}

// As many topics as there can be stay a small answer. The time is logged only.
func TestAppSnapshotSize(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	if err := l.BeginTalks(t.Context(), "me"); err != nil {
		t.Fatal(err)
	}
	appSend(t, l, "me", 1, "hello")
	// Messages per topic. All the topics there can be stay under race too; only
	// the rows behind them are fewer there, as making 100,000 is slow.
	each := 20
	if raceEnabled {
		each = 2
	}
	if _, err := c.db.Write().ExecContext(t.Context(), `
		WITH RECURSIVE n(i) AS (SELECT 2 UNION ALL SELECT i + 1 FROM n WHERE i < 5001)
		INSERT INTO app_chats (operator, id, kind, title, named_by, topic_rev, created_at, archived_at, told)
			SELECT 'me', i, 'topic', substr('A title about as long as they may be, ' || i || ', with some more words in it and then more', 1, 80), 'server', 1, 1893578400000, iif(i > 501, 1893578400000, NULL), 1 FROM n;
		WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 5000 * `+fmt.Sprint(each)+` - 1)
		INSERT INTO app_messages (operator, id, chat, topic, talk, kind, at, stored_at, sender, text, format)
			SELECT 'me', i + 10, 1, 2 + i % 5000, 2 + i % 5000, 'message', 1893578400000, 1893578400000, iif(i / 5000 % 2, 'assistant', 'operator'),
				'An answer of an ordinary length, which says two or three things about the matter and asks whether there is more to do. ' || i, 'markdown' FROM n;
		UPDATE app_operators SET next_id = 200000, next_chat = 6000`); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/app/me/snapshot", "/app/me/snapshot?topics=true"} {
		start := time.Now()
		st, _, body := rawGet(c, path)
		t.Logf("%s: %d bytes in %v", path, len(body), time.Since(start))
		if st != http.StatusOK || len(body) > 3<<20 {
			t.Errorf("%s: %d, %d bytes", path, st, len(body))
		}
	}
}

// TestAppSendToTopic: a send to a topic is a row of it alone, whose answer names
// it; one to a topic that isn't there, or was deleted, is refused and can be sent
// to the Quick Chat with the same client id.
func TestAppSendToTopic(t *testing.T) {
	t.Parallel()
	c, a := appProgressServer(t)
	_, _, made := c.do("POST", "/app/me/chats", map[string]any{"client_id": "1", "title": "Kitchen"})
	topic := made["id"].(float64)
	send := func(client string, chat any) (int, map[string]any) {
		t.Helper()
		st, _, body := c.do("POST", "/app/me/messages", map[string]any{"client_id": client, "chat": chat, "written_at": "2026-12-23T10:00:00Z", "text": "hi"})
		return st, body
	}
	s := c.events("/app/me/events?cursor=0-0&topics=true")
	s.untilReady()
	old := c.events("/app/me/events?cursor=0-0")
	old.untilReady()
	if st, body := send("2", topic); st != http.StatusCreated || body["chat"] != topic {
		t.Fatalf("%d %v", st, body)
	}
	_, p := s.untilProgress("thinking")
	if p["chat"] != topic || p["topic"] != topic {
		t.Errorf("progress %v", p)
	}
	// The Quick Chat has its own progress at the same time.
	if st, body := send("3", 1); st != http.StatusCreated {
		t.Fatalf("%d %v", st, body)
	}
	if _, q := old.untilProgress("waiting"); q["chat"] != float64(1) || q["topic"] != nil {
		t.Errorf("an app without topics was sent %v", q)
	}
	if st, _, body := c.do("DELETE", fmt.Sprintf("/app/me/chats/%v", topic), nil); st != http.StatusConflict || body["code"] != "chat_busy" {
		t.Errorf("delete with an open message: %d %v", st, body)
	}
	a.say <- "Yes."
	if row := s.untilRow(); row["chat"] != topic || row["topic"] != topic {
		t.Errorf("answer %v", row)
	}
	a.say <- "And here."
	if row := old.untilRow(); row["chat"] != float64(1) || row["text"] != "And here." {
		t.Errorf("an app without topics was sent %v", row)
	}
	for _, chat := range []any{99, 0} {
		if st, body := send("4", chat); st != http.StatusNotFound && chat != 0 || st == http.StatusCreated {
			t.Errorf("to chat %v: %d %v", chat, st, body)
		}
	}
	waitUntil(t, "the end of the message", func() bool {
		st, _, _ := c.do("DELETE", fmt.Sprintf("/app/me/chats/%v", topic), nil)
		return st == http.StatusNoContent
	})
	if st, body := send("4", topic); st != http.StatusNotFound || body["code"] != "not_found" {
		t.Errorf("to a deleted topic: %d %v", st, body)
	}
	if st, body := send("4", 1); st != http.StatusCreated {
		t.Errorf("then to the Quick Chat: %d %v", st, body)
	}
}

// TestAppMoveOpenQuestion: a talk of the small things with an open question can't
// be moved; once it is answered it can.
func TestAppMoveOpenQuestion(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	if st, _, _ := c.do("GET", "/app/me/snapshot?topics=true", nil); st != http.StatusOK { // begins talks
		t.Fatal(st)
	}
	a, _, err := l.Accept(t.Context(), "other", applog.Send{ClientID: 1, Chat: applog.QuickChat, Text: "hi", Format: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := l.Row(t.Context(), "other", a.ID); err != nil || r.Talk != 0 {
		t.Errorf("another operator's talks began: %+v, %v", r, err)
	}
	_, rows := appTalk(t, l, 1, "Delete the old ones", applog.Sorting{Title: "Clean-up"})
	insert := func(typ string, data map[string]any) {
		t.Helper()
		now := time.Now()
		if err := trace.Insert(t.Context(), c.db, trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Type: typ, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	insert("brain.note", map[string]any{"ID": "n-1", "Kind": front.NoteAsk, "Expires": time.Now().Add(time.Hour)})
	if _, err := c.db.Write().ExecContext(t.Context(), "UPDATE app_messages SET re = 'n-1' WHERE operator = 'me' AND id = ?", rows[1]); err != nil {
		t.Fatal(err)
	}
	move := map[string]any{"client_id": "9", "row": rows[0]}
	if st, _, body := c.do("POST", "/app/me/chats", move); st != http.StatusConflict || body["code"] != "chat_busy" {
		t.Errorf("with an open question: %d %v", st, body)
	}
	insert("brain.ask_end", map[string]any{"note": "n-1", "outcome": "answered"})
	if st, _, body := c.do("POST", "/app/me/chats", move); st != http.StatusCreated {
		t.Errorf("once it is answered: %d %v", st, body)
	}
}
