package api

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"pgregory.net/rapid"
)

// readMostPages is the most pages a walk reads before it fails: a token
// that does not move the walk on would make it read forever.
const readMostPages = 500

// walk reads every page of the list at path (its items under key), page
// page_size items at most, from the first page (an empty page_token), and
// runs between after each page but the last. Every page but the last is
// full, and the last is empty only when the list is.
func (s *readScene) walk(path, key string, size int, between ...func()) []any {
	s.t.Helper()
	var items []any
	for token, pages := "", 0; pages == 0 || token != ""; pages++ {
		if pages == readMostPages {
			s.t.Fatalf("GET %s: no last page in %d pages", path, pages)
		}
		var got []any
		got, token = s.page(path, key, size, token, pages == 0)
		items = append(items, got...)
		for i := 0; token != "" && i < len(between); i++ {
			between[i]()
		}
	}
	return items
}

// page reads the page of the list at path after token, and returns its
// items and the next page's token. A page but the last is full, and the
// last is empty only when it is the first.
func (s *readScene) page(path, key string, size int, token string, first bool) ([]any, string) {
	s.t.Helper()
	var page map[string]any
	if strings.Contains(path, "/search") {
		page = s.list(path, `"page_size": `+strconv.Itoa(size)+`, "page_token": "`+token+`"`)
	} else {
		page = s.get(path + "?page_size=" + strconv.Itoa(size) + "&page_token=" + token).(map[string]any)
	}
	got := page[key].([]any)
	next, _ := page["next_page_token"].(string)
	if (next != "" && len(got) != size) || len(got) > size || (!first && len(got) == 0) {
		s.t.Fatalf("GET %s: a page of %d items of at most %d, next %q", path, len(got), size, next)
	}
	return got, next
}

// readGenVersion is a version the generator made: its states.
type readGenVersion struct {
	id     pgtype.UUID
	states []pgtype.UUID
}

// readGenWorkflow makes a workflow of n states and two versions, each with
// some of them, one of those initial and any of them finished.
func readGenWorkflow(t *rapid.T, sc *readScene, n int) []readGenVersion {
	w, states := sc.workflow(), sc.states(n)
	var versions []readGenVersion
	for v := range 2 {
		has := rapid.IntRange(1, 1<<n-1).Draw(t, "states"+strconv.Itoa(v))
		finished := rapid.IntRange(0, 1<<n-1).Draw(t, "finished"+strconv.Itoa(v)) & has
		var def readSceneVersion
		for i, state := range states {
			def.states = readAppendIf(def.states, has&(1<<i) != 0, state)
			def.finished = readAppendIf(def.finished, finished&(1<<i) != 0, state)
		}
		def.initial = rapid.SampledFrom(def.states).Draw(t, "initial")
		versions = append(versions, readGenVersion{sc.version(w, def), def.states})
	}
	return versions
}

func readAppendIf(ids []pgtype.UUID, ok bool, id pgtype.UUID) []pgtype.UUID {
	if ok {
		return append(ids, id)
	}
	return ids
}

// readGenProject makes a project whose tasks are of two workflows, with
// histories of status rows (version moves among them) and of dependency
// changes, across the workflows too.
func readGenProject(t *rapid.T, sc *readScene) pgtype.UUID {
	workflows := [][]readGenVersion{readGenWorkflow(t, sc, 4), readGenWorkflow(t, sc, 3)}
	project := sc.project()
	var tasks []pgtype.UUID
	for range rapid.IntRange(1, 8).Draw(t, "tasks") {
		versions := rapid.SampledFrom(workflows).Draw(t, "workflow")
		v := rapid.SampledFrom(versions).Draw(t, "version")
		task := sc.task(project, v.id, rapid.SampledFrom(v.states).Draw(t, "state"))
		for range rapid.IntRange(0, 2).Draw(t, "moves") {
			v := rapid.SampledFrom(versions).Draw(t, "to version")
			sc.move(task, v.id, rapid.SampledFrom(v.states).Draw(t, "to state"))
		}
		tasks = append(tasks, task)
	}
	for range rapid.IntRange(0, 12).Draw(t, "changes") {
		task, on := rapid.SampledFrom(tasks).Draw(t, "task"), rapid.SampledFrom(tasks).Draw(t, "depends on")
		sc.depend(project, task, on, rapid.SampledFrom([]string{"add", "remove"}).Draw(t, "change"))
	}
	sc.commit()
	return project
}

// The ready tasks are those a reference in Go finds in the rows, read
// table by table: each in its current version's initial state, each of its
// current dependencies in a finished state of the dependency's own current
// version. Walked a page at a time, in the order the tasks were made.
func TestReadyTasksAreTheReferences(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := newReadScene(t, e)
	rapid.Check(t, func(rt *rapid.T) {
		project := readGenProject(rt, sc)
		got := readItemIDs(sc.walk("/projects/"+project.String()+"/tasks/search#ready", "tasks", rapid.IntRange(1, 4).Draw(rt, "page size")))
		want := readReady(t, e.admin, project)
		if len(got) != len(want) {
			rt.Fatalf("ready %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i].String() {
				rt.Fatalf("ready %v, want %v", got, want)
			}
		}
	})
}

// readStatusRow and readChangeRow are rows of task_status and
// dependency_changes, as the reference reads them.
type (
	readStatusRow struct{ Task, ID, Version, State pgtype.UUID }
	readChangeRow struct {
		Task, On, ID pgtype.UUID
		Add          bool
	}
)

// readLess orders ids as PostgreSQL orders uuid: byte by byte.
func readLess(a, b pgtype.UUID) bool { return bytes.Compare(a.Bytes[:], b.Bytes[:]) < 0 }

// readReady is the reference: project's ready tasks, from its rows, read a
// table at a time.
func readReady(t *testing.T, admin *pgxpool.Pool, project pgtype.UUID) []pgtype.UUID {
	t.Helper()
	tasks := readCollect(t, admin, pgx.RowTo[pgtype.UUID], "SELECT id FROM tasks WHERE project_id = $1", project)
	statuses := readCollect(t, admin, pgx.RowToStructByPos[readStatusRow], "SELECT task_id, id, version_id, state_id FROM task_status")
	changes := readCollect(t, admin, pgx.RowToStructByPos[readChangeRow],
		"SELECT task_id, depends_on, id, change = 'add' FROM dependency_changes WHERE project_id = $1", project)
	type pair = [2]pgtype.UUID
	initial := map[pair]bool{}
	for _, v := range readCollect(t, admin, pgx.RowTo[pair], "SELECT ARRAY[id, initial_state] FROM versions") {
		initial[v] = true
	}
	finished := map[pair]bool{}
	for _, f := range readCollect(t, admin, pgx.RowTo[pair], "SELECT ARRAY[version_id, state_id] FROM finished_states") {
		finished[f] = true
	}
	current := map[pgtype.UUID]readStatusRow{}
	for _, s := range statuses {
		if c, ok := current[s.Task]; !ok || readLess(c.ID, s.ID) {
			current[s.Task] = s
		}
	}
	state := func(task pgtype.UUID) pair { return pair{current[task].Version, current[task].State} }
	var ready []pgtype.UUID
	for _, task := range tasks {
		if initial[state(task)] && readDependenciesFinished(task, changes, func(on pgtype.UUID) bool { return finished[state(on)] }) {
			ready = append(ready, task)
		}
	}
	slices.SortFunc(ready, func(a, b pgtype.UUID) int { return bytes.Compare(a.Bytes[:], b.Bytes[:]) })
	return ready
}

// readDependenciesFinished says whether each of task's current
// dependencies (the latest change of the pair is an add) is finished.
func readDependenciesFinished(task pgtype.UUID, changes []readChangeRow, finished func(pgtype.UUID) bool) bool {
	latest := map[pgtype.UUID]readChangeRow{}
	for _, c := range changes {
		if l, ok := latest[c.On]; c.Task == task && (!ok || readLess(l.ID, c.ID)) {
			latest[c.On] = c
		}
	}
	for on, c := range latest {
		if c.Add && !finished(on) {
			return false
		}
	}
	return true
}

// readCollect reads the rows of a statement as the administrator.
func readCollect[T any](t *testing.T, admin *pgxpool.Pool, row pgx.RowToFunc[T], sql string, args ...any) []T {
	t.Helper()
	rows, _ := admin.Query(t.Context(), sql, args...)
	got, err := pgx.CollectRows(rows, row)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
