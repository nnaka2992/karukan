package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/id"
)

// readWatch is a DB that counts the statements run on it, and runs between
// once, after the first statement has read a row (a :one query's row is
// scanned, so its statement is done): a write committed there lands before
// any later statement.
type readWatch struct {
	DB
	statements atomic.Int32
	between    func()
	once       sync.Once
}

func (d *readWatch) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.statements.Add(1)
	return d.DB.Exec(ctx, sql, args...)
}

func (d *readWatch) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.statements.Add(1)
	rows, err := d.DB.Query(ctx, sql, args...)
	return readWatchedRows{rows, d}, err
}

func (d *readWatch) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.statements.Add(1)
	return readWatchedRow{d.DB.QueryRow(ctx, sql, args...), d}
}

func (d *readWatch) fire() {
	if d.between != nil {
		d.once.Do(d.between)
	}
}

type readWatchedRows struct {
	pgx.Rows
	d *readWatch
}

func (r readWatchedRows) Next() bool {
	next := r.Rows.Next()
	if next {
		r.d.fire()
	}
	return next
}

type readWatchedRow struct {
	pgx.Row
	d *readWatch
}

func (r readWatchedRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	r.d.fire()
	return err
}

// Each read runs one statement, whether it finds its record or not; one it
// refuses for its request runs none.
func TestEachReadIsOneStatement(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newReadOffice(t, e)
	other := id.V7(time.Now()).String()
	missing := []string{"/projects/" + other, "/projects/" + other + "/ready-tasks", "/projects/" + other + "/tasks",
		"/projects/" + other + "/wip", o.taskPath(o.qt), o.taskPath(o.qt) + "/statuses", o.taskPath(o.qt) + "/waits",
		o.taskPath(o.qt) + "/dependency-changes", o.taskPath(o.qt) + "/documents", "/documents/" + other,
		"/content-schemas/" + other, "/workflows/" + other, "/workflows/" + o.w.String() + "/versions/" + other}
	for _, c := range []struct {
		paths      []string
		status     int
		statements int32
	}{
		{o.readPaths(), http.StatusOK, 1},
		{[]string{o.projectPath() + "/tasks?page_size=2&state=" + o.todo.String(), o.taskPath(o.b) + "/waits?page_size=1"}, http.StatusOK, 1},
		{missing, http.StatusNotFound, 1},
		{[]string{"/projects/p1", o.projectPath() + "/tasks?page_size=0", "/wip?x=1"}, http.StatusBadRequest, 0},
	} {
		for _, path := range c.paths {
			watch := &readWatch{DB: e.pool}
			r := do(t, e.newServer(watch), http.MethodGet, path, "", nil)
			if r.status != c.status || watch.statements.Load() != c.statements {
				t.Fatalf("GET %s = %d %s in %d statements", path, r.status, r.body, watch.statements.Load())
			}
		}
	}
}

// A read is one statement, so a write committed after it cannot change part
// of its answer. Here a write moves a task to its blocked state and opens a
// wait on it, in one transaction, and commits after the read's statement
// has returned its row: the read answers as before the write, and runs no
// statement after it. The control reads the same two facts in two
// statements through the same hook, and its second statement sees the
// write: the task not blocked, with an open wait, which no moment had.
func TestAReadIsOneMoment(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := newReadScene(t, e)
	w, states := sc.workflow(), sc.states(3)
	doing, blocked := states[1], states[2]
	v := sc.version(w, readSceneVersion{states: states, initial: states[0], blocked: []pgtype.UUID{blocked}, finished: []pgtype.UUID{states[0]}})
	p := sc.project()
	task, control := sc.task(p, v, doing), sc.task(p, v, doing)
	sc.commit()
	block := func(task pgtype.UUID) func() {
		return func() {
			sc.move(task, v, blocked)
			sc.wait(task)
			sc.commit()
		}
	}
	path := "/projects/" + p.String() + "/tasks/" + task.String()
	watch := &readWatch{DB: e.pool, between: block(task)}
	r := do(t, e.newServer(watch), http.MethodGet, path, "", nil)
	before := r.decode(t)
	if r.status != http.StatusOK || before["state"] != doing.String() || len(before["open_waits"].([]any)) != 0 || watch.statements.Load() != 1 {
		t.Fatalf("GET %s = %d %s in %d statements", path, r.status, r.body, watch.statements.Load())
	}
	after := sc.get(path).(map[string]any)
	if after["state"] != blocked.String() || len(after["open_waits"].([]any)) != 1 {
		t.Fatalf("GET %s after the write = %v", path, after)
	}
	watch = &readWatch{DB: e.pool, between: block(control)}
	var state pgtype.UUID
	var open int
	err := watch.QueryRow(t.Context(), "SELECT state_id FROM task_status WHERE task_id = $1 ORDER BY id DESC LIMIT 1", control).Scan(&state)
	if err == nil {
		err = watch.QueryRow(t.Context(), `SELECT count(*) FROM waits AS w WHERE w.task_id = $1
			AND NOT EXISTS (SELECT FROM wait_closes AS x WHERE x.wait_id = w.id)`, control).Scan(&open)
	}
	if err != nil || state != doing || open != 1 {
		t.Fatalf("the control read %s with %d open waits, %v", state.String(), open, err)
	}
}

// readBroken is a DB on which every statement fails with err.
type readBroken struct {
	DB
	err error
}

func (d readBroken) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, d.err }

func (d readBroken) QueryRow(context.Context, string, ...any) pgx.Row { return readBrokenRow(d) }

type readBrokenRow readBroken

func (r readBrokenRow) Scan(...any) error { return r.err }

// A read whose statement fails is a 500, or a 503 when the failure may
// pass, with a detail of its own, and logged.
func TestAFailedReadIsAProblem(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newReadOffice(t, e)
	for _, c := range []struct {
		err    error
		status int
		typ    string
		detail string
	}{
		{errors.New("broken"), 500, "internal", "the read failed"},
		{context.DeadlineExceeded, 503, "unavailable", "the read failed for now; send it again"},
	} {
		for _, path := range o.readPaths() {
			e.logged = &syncBuffer{}
			r := do(t, e.newServer(readBroken{e.pool, c.err}), http.MethodGet, path, "", nil)
			r.refused(t, c.status, c.typ, "")
			if r.decode(t)["detail"] != c.detail || !strings.Contains(e.logged.String(), "read failed") ||
				!strings.Contains(e.logged.String(), c.err.Error()) {
				t.Fatalf("GET %s = %s, logged %s", path, r.body, e.logged)
			}
		}
	}
}

// A statement that fails in the database fails the read too: here the
// service's role may no longer read the tasks.
func TestAReadTheDatabaseRefusesIsA500(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newReadOffice(t, e)
	e.exec(t, "REVOKE SELECT ON tasks FROM karukan_service")
	do(t, e.server, http.MethodGet, o.taskPath(o.b), "", nil).refused(t, 500, "internal", "")
	if !strings.Contains(e.logged.String(), "permission denied") {
		t.Fatalf("logged %s", e.logged)
	}
}
