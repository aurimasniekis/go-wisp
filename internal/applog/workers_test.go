package applog

import (
	"io/fs"
	"testing"

	"github.com/aurimasniekis/go-wisp/migrations"
)

// The way back takes the worker rows and their events along.
func TestWorkersDown(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustSend(t, "alice", 1)
	l.mustInner(t, "alice", call("x"), Inner{Tool: &InnerTool{Name: "Bash"}})
	r := call("w-1")
	r.Kind = KindWorker
	l.mustInner(t, "alice", r, Inner{Worker: &InnerWorker{ID: "w-1", State: WorkerRunning}})
	down, err := fs.Glob(migrations.Main(), "*_app_workers.down.sql")
	if err != nil || len(down) != 1 {
		t.Fatalf("%v, %v", down, err)
	}
	query, err := fs.ReadFile(migrations.Main(), down[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Write().ExecContext(t.Context(), string(query)); err != nil {
		t.Fatal(err)
	}
	var rows, events int
	err = l.db.Read().QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM app_messages),
		(SELECT COUNT(*) FROM app_events WHERE type = 'inner')`).Scan(&rows, &events)
	if err != nil || rows != 2 || events != 1 {
		t.Errorf("%d rows, %d inner events, %v", rows, events, err)
	}
}
