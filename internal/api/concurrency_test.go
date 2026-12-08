package api

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The races here are made, not hoped for: the first request holds its
// transaction open once its rows and key are written; the second is sent
// then, and the first commits only once the database shows the second
// waiting for a lock. No test sleeps.

// race sends one request twice with one key, the second while the first
// holds its transaction open; the first commits once the second waits for
// a lock of kind event.
func (e *env) race(t *testing.T, path, body, event string) (result, result) {
	t.Helper()
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	first := e.newServer(e.pool)
	first.runner.Hold = func(context.Context) { close(held); <-release }
	key := newKey()
	ra, rb := make(chan result, 1), make(chan result, 1)
	go func() { ra <- post(t, first, path, key, body) }()
	select {
	case <-held:
	case r := <-ra:
		t.Fatalf("the first request ended without holding: %v", r)
	}
	go func() { rb <- post(t, e.server, path, key, body) }()
	e.waiting(t, event, rb)
	once.Do(func() { close(release) })
	return <-ra, <-rb
}

// waiting waits until a session of e's database waits for a lock of kind
// event, and fails when one waits for another kind; the request whose
// answer done brings must not end first.
func (e *env) waiting(t *testing.T, event string, done <-chan result) {
	t.Helper()
	for waits := []string(nil); len(waits) == 0; {
		select {
		case r := <-done:
			t.Fatalf("the second request ended without waiting: %v", r)
		default:
		}
		rows, _ := e.admin.Query(t.Context(), `SELECT wait_event FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`)
		var err error
		if waits, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(waits, func(w string) bool { return w != event }) {
			t.Fatalf("sessions wait for %v, not %s", waits, event)
		}
	}
}

// Two requests with one key at once, of a call that takes no lock: the
// second waits on requests' primary key, then answers as the first did,
// and one workflow and one document are written.
func TestTwoIdenticalWorkflowsAtOnceAreOne(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := documents(e.schema(t, "workflow", goal), `{"goal": "a"}`)
	before := e.written(t)
	a, b := e.race(t, "/workflows", body, "transactionid")
	if a.status != 201 || b != a {
		t.Fatalf("POST = %v and %v", a, b)
	}
	before["workflows"], before["documents"], before["workflow_documents"], before["requests"] = 1, 1, 1, before["requests"]+1
	e.unchanged(t, before)
}

// Two requests with one key at once, of a call that takes the WIP lock:
// the second waits for the lock, finds the first's key after it, answers
// as the first did, and one limit is written.
func TestTwoIdenticalWIPLimitsAtOnceAreOne(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := e.created(t, "/projects", `{}`)["id"].(string)
	for _, c := range []struct {
		path    string
		written map[string]int
	}{
		{"/projects/" + project + "/wip-limits", map[string]int{"projects": 1, "project_wip_limits": 1, "requests": 2}},
		{"/wip-limits", map[string]int{"projects": 1, "project_wip_limits": 1, "global_wip_limits": 1, "requests": 3}},
	} {
		a, b := e.race(t, c.path, `{"max_wip": 0}`, "advisory")
		if a.status != 201 || b != a {
			t.Fatalf("POST %s = %v and %v", c.path, a, b)
		}
		e.unchanged(t, c.written)
	}
}
