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
	key := newKey()
	return e.raceTwo(t, [2]string{path, path}, [2]string{key, key}, [2]string{body, body}, event)
}

// raceTwo sends two requests, keys[i] with bodies[i] to paths[i], the second
// while the first holds its transaction open, as race does.
func (e *env) raceTwo(t *testing.T, paths, keys, bodies [2]string, event string) (result, result) {
	t.Helper()
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	first := e.newServer(e.pool)
	first.runner.Hold = func(context.Context) { close(held); <-release }
	ra, rb := make(chan result, 1), make(chan result, 1)
	go deliver(ra, func() result { return post(t, first, paths[0], keys[0], bodies[0]) })
	select {
	case <-held:
	case r := <-ra:
		t.Fatalf("the first request ended without holding: %v", r)
	}
	go deliver(rb, func() result { return post(t, e.server, paths[1], keys[1], bodies[1]) })
	e.waiting(t, event, rb)
	once.Do(func() { close(release) })
	return <-ra, <-rb
}

// deliver sends what post answers to out, or a zero result when post fails
// the test (t.Fatalf ends this goroutine, running its defers): the test
// waiting for it fails then, and does not wait forever.
func deliver(out chan<- result, post func() result) {
	var r result
	defer func() { out <- r }()
	r = post()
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

// Two clients that read one status row move the task at once: the second
// waits for the task's lock, then finds the row it read no longer the
// latest (409), and only the first's status row is written.
func TestTwoMovesFromOneReadAreOneAndA409(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	task, _, latest := e.ifStatusFixture(t, f)
	move := func(state string) string {
		return `{"operations": [{"op": "transition", "task": "` + task + `", "to_state": "` + f.states[state] + `", "if_status": "` + latest + `"}]}`
	}
	before, statuses := e.written(t), e.rows(t, "task_status")
	a, b := e.raceTwo(t, [2]string{f.path(), f.path()}, [2]string{newKey(), newKey()}, [2]string{move("done"), move("done")}, "advisory")
	if a.status != 200 {
		t.Fatalf("the first: %v", a)
	}
	b.refused(t, 409, "status-changed", "STATUS_CHANGED")
	before["requests"]++
	e.unchanged(t, before)
	if n := e.rows(t, "task_status"); n != statuses+1 {
		t.Fatalf("%d status rows, want %d", n, statuses+1)
	}
}
