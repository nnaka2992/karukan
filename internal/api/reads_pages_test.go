package api

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/id"
)

// readItemIDs are the ids of a list's items: an item is an id, or an
// object with one.
func readItemIDs(items []any) []string {
	got := make([]string, len(items))
	for i, item := range items {
		if object, ok := item.(map[string]any); ok {
			item = object["id"]
		}
		got[i] = item.(string)
	}
	return got
}

func readStrings(ids []pgtype.UUID) []string {
	got := make([]string, len(ids))
	for i, u := range ids {
		got[i] = u.String()
	}
	return got
}

// readFive is a scene with five items or more in every list: five tasks of
// p, in a state that is initial and finished, so all are ready; and of the
// first, six status rows (it moved five times), five waits, five
// dependency changes (on each of the five, itself included) and five
// documents.
func readFive(t *testing.T, e *env) (sc *readScene, p pgtype.UUID, lists map[string][]pgtype.UUID) {
	sc = newReadScene(t, e)
	w, states := sc.workflow(), sc.states(1)
	v := sc.version(w, readSceneVersion{states: states, initial: states[0], finished: states})
	p = sc.project()
	lists = map[string][]pgtype.UUID{}
	for range 5 {
		lists["ready-tasks"] = append(lists["ready-tasks"], sc.task(p, v, states[0]))
	}
	first := lists["ready-tasks"][0]
	lists["statuses"] = []pgtype.UUID{sc.statusOf(first)}
	schema := sc.schema("task")
	for i := range 5 {
		lists["statuses"] = append(lists["statuses"], sc.move(first, v, states[0]))
		lists["waits"] = append(lists["waits"], sc.wait(first))
		lists["dependency-changes"] = append(lists["dependency-changes"], sc.depend(p, first, lists["ready-tasks"][i], "add"))
		document := sc.document(schema, `{"i": `+strconv.Itoa(i)+`}`)
		sc.attach("task_documents", first, document)
		lists["documents"] = append(lists["documents"], document)
	}
	lists["tasks"] = lists["ready-tasks"]
	sc.commit()
	return sc, p, lists
}

// read reads a list's first page, without page_size: a GET, or a search.
func (s *readScene) read(path string) map[string]any {
	if strings.Contains(path, "/search") {
		return s.list(path, "")
	}
	return s.get(path).(map[string]any)
}

// readListPath is the path of a list of project p (of its task task, but
// for its ready tasks and tasks) and the key of its items.
func readListPath(p, task pgtype.UUID, list string) (string, string) {
	project := "/projects/" + p.String()
	if list == "ready-tasks" {
		return project + "/tasks/search#ready", "tasks"
	}
	if list == "tasks" {
		return project + "/tasks/search", "tasks"
	}
	return project + "/tasks/" + task.String() + "/" + list, strings.ReplaceAll(list, "-", "_")
}

// Every list's pages, at any page_size, hold its items in the order of
// their ids, each once; a page of page_size items, when it has all the
// items left, is the last.
func TestEveryListIsPaged(t *testing.T) {
	t.Parallel()
	sc, p, lists := readFive(t, newEnv(t))
	for list, items := range lists {
		path, key := readListPath(p, lists["tasks"][0], list)
		want := readStrings(items)
		for size := 1; size <= len(items)+1; size++ {
			if got := readItemIDs(sc.walk(path, key, size)); !slices.Equal(got, want) {
				t.Fatalf("%s by %d: %v, want %v", path, size, got, want)
			}
		}
		// No page_size: one page.
		if got := readItemIDs(sc.read(path)[key].([]any)); !slices.Equal(got, want) {
			t.Fatalf("%s: %v, want %v", path, got, want)
		}
	}
}

// readAddTaskSQL adds a task to project $1 in the state of task $2's latest
// status row, with the id $3, or the database's when $3 is NULL, and
// returns the task's id.
const readAddTaskSQL = `WITH t AS (
	  INSERT INTO tasks (id, project_id, workflow_id) SELECT COALESCE($3, uuidv7()), $1, workflow_id FROM tasks WHERE id = $2
	  RETURNING id, workflow_id),
	s AS (
	  INSERT INTO task_status (task_id, workflow_id, version_id, state_id)
	  SELECT t.id, t.workflow_id, l.version_id, l.state_id FROM t,
	    (SELECT version_id, state_id FROM task_status WHERE task_id = $2 ORDER BY id DESC LIMIT 1) AS l)
	SELECT id::text FROM t`

// readAddTask adds a task to p as the administrator, as readAddTaskSQL
// does.
func readAddTask(t *testing.T, e *env, p, like, id pgtype.UUID) string {
	t.Helper()
	var made string
	if err := e.admin.QueryRow(t.Context(), readAddTaskSQL, p, like, id).Scan(&made); err != nil {
		t.Fatal(err)
	}
	return made
}

// A page holds the items committed before it was read whose ids are above
// the page before's last. Here, after each page, a task is added with the
// database's id (above every id so far) and another with an id two hours
// old (below the pages read). The walk gives the five tasks and each task
// added above, once and in order, and none added below; a read of one
// page has them all.
func TestAPageHoldsTheItemsAboveTheTokenCommittedBeforeIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc, p, lists := readFive(t, e)
	first := lists["tasks"][0]
	above, below := []string{}, []string{}
	between := func() {
		above = append(above, readAddTask(t, e, p, first, pgtype.UUID{}))
		below = append(below, readAddTask(t, e, p, first, id.V7(time.Now().Add(-2*time.Hour))))
	}
	path, key := readListPath(p, first, "tasks")
	got := readItemIDs(sc.walk(path, key, 2, between))
	if want := append(readStrings(lists["tasks"]), above...); !slices.Equal(got, want) {
		t.Fatalf("walked %v, want %v (and not %v)", got, want, below)
	}
	all := readItemIDs(sc.list(path, `"page_size": 1000`)[key].([]any))
	if want := slices.Sorted(slices.Values(append(below, got...))); len(below) != 3 || !slices.Equal(all, want) {
		t.Fatalf("all %v, want %v", all, want)
	}
}

// Walking a list while another session adds to it gives each item
// committed before the walk began once, and every item in the order of
// the ids. The writer adds tasks, and status rows to the first task, with
// the database's ids, on one connection (so its ids are in order), up to
// 40 of each; the walk starts once it has added one of each. Whether the
// walk sees what the writer adds depends on timing, so the test does not
// ask; TestAPageHoldsTheItemsAboveTheTokenCommittedBeforeIt does.
func TestPagesHoldEveryItemOnceWhileItemsAreAdded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc, p, lists := readFive(t, e)
	first := lists["tasks"][0]
	stop := readWriter(t, e, p, first)
	for _, list := range []string{"tasks", "statuses"} {
		path, key := readListPath(p, first, list)
		got := readItemIDs(sc.walk(path, key, 2))
		if !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != len(got) {
			t.Fatalf("%s walked %v", list, got)
		}
		for _, item := range readStrings(lists[list]) {
			if !slices.Contains(got, item) {
				t.Fatalf("%s walked %v, without %s", list, got, item)
			}
		}
	}
	if err := stop(); err != nil {
		t.Fatalf("the writer: %v", err)
	}
}

// readWriter starts the writer of TestPagesHoldEveryItemOnceWhileItemsAreAdded
// once it has written its first task and status row, and returns what
// stops it, with its error. The test's end stops it too, before the pool
// that lent its connection closes (a pool waits for its connections).
func readWriter(t *testing.T, e *env, p, first pgtype.UUID) func() error {
	t.Helper()
	conn, err := e.admin.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	var writer sync.WaitGroup
	var failed error
	writer.Go(func() { failed = readWrite(ctx, conn.Conn(), p, first, started) })
	var once sync.Once
	stop := func() error {
		once.Do(func() {
			cancel()
			writer.Wait()
			conn.Release()
		})
		if errors.Is(failed, context.Canceled) {
			return nil
		}
		return failed
	}
	t.Cleanup(func() { _ = stop() })
	<-started
	return stop
}

// readWrite adds up to 40 tasks to p, and as many status rows to first,
// and closes started after the first of each.
func readWrite(ctx context.Context, conn *pgx.Conn, p, first pgtype.UUID, started chan<- struct{}) error {
	var err error
	for i := 0; i < 40 && err == nil; i++ {
		_, err = conn.Exec(ctx, readAddTaskSQL, p, first, nil)
		if err == nil {
			_, err = conn.Exec(ctx, `INSERT INTO task_status (task_id, prev_id, workflow_id, version_id, state_id)
				SELECT task_id, id, workflow_id, version_id, state_id FROM task_status WHERE task_id = $1 ORDER BY id DESC LIMIT 1`, first)
		}
		if i == 0 {
			close(started)
		}
	}
	return err
}

// A page_size is any whole number from 1 that a uint64 holds, more than
// api/openapi.yaml's int64: the largest reads 1000, and one more is refused.
func TestAPageSizeIsAUint64(t *testing.T) {
	t.Parallel()
	if size, err := readPageSizeOf("18446744073709551615"); size != readMaxPageSize || err != nil {
		t.Fatalf("the largest uint64: %d, %v", size, err)
	}
	if _, err := readPageSizeOf("18446744073709551616"); err == nil {
		t.Fatal("a page_size beyond uint64 was taken")
	}
}

// A page has at most 1000 items: a larger page_size reads 1000, up to the
// largest int64; without one, a page has 100. The task search shows it.
func TestAPageHasAtMostAThousandItems(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc, p, lists := readFive(t, e)
	e.exec(t, `WITH t AS (
		  INSERT INTO tasks (project_id, workflow_id) SELECT project_id, workflow_id FROM tasks, generate_series(1, 996) WHERE id = $1
		  RETURNING id, workflow_id)
		INSERT INTO task_status (task_id, workflow_id, version_id, state_id)
		SELECT t.id, t.workflow_id, s.version_id, s.state_id FROM t,
		  (SELECT version_id, state_id FROM task_status WHERE task_id = $1 ORDER BY id DESC LIMIT 1) AS s`, lists["tasks"][0])
	path := "/projects/" + p.String() + "/tasks/search"
	for size, want := range map[string]int{"": 100, "999": 999, "1000": 1000, "1001": 1000, "9223372036854775807": 1000} {
		page := sc.list(path, strings.TrimSuffix(`"page_size": `+size, `"page_size": `))
		if len(page["tasks"].([]any)) != want || page["next_page_token"] == nil {
			t.Fatalf("page_size %q: %d tasks, next %v", size, len(page["tasks"].([]any)), page["next_page_token"])
		}
		if size == "1000" {
			last := sc.list(path, `"page_size": 1000, "page_token": "`+page["next_page_token"].(string)+`"`)
			if len(last["tasks"].([]any)) != 1 || last["next_page_token"] != nil {
				t.Fatalf("the page after 1000: %v", last)
			}
		}
	}
}
