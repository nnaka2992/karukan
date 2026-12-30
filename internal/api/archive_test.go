package api

import (
	"net/http"
	"testing"
)

// get reads path, which must answer 200.
func (e *env) get(t *testing.T, path string) map[string]any {
	t.Helper()
	r := do(t, e.server, http.MethodGet, path, "", nil)
	if r.status != 200 {
		t.Fatalf("GET %s = %d %s", path, r.status, r.body)
	}
	return r.decode(t)
}

// An archived project refuses its changes and its WIP limit, and its reads
// and searches still answer; its tasks leave the WIP counts, and come back
// when it is unarchived, above a limit too. A change that repeats the
// current one is refused.
func TestAProjectIsArchived(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	task, _, _ := e.ifStatusFixture(t, f) // in doing, which counts as WIP
	project := "/projects/" + f.project
	reads := func(archived bool, count float64) {
		t.Helper()
		found := e.post(t, project+"/tasks/search", newKey(), `{}`)
		if got := e.get(t, project)["archived"]; got != archived || e.get(t, project+"/wip")["count"] != count || e.get(t, "/wip")["count"] != count ||
			e.get(t, project+"/tasks/"+task)["id"] != task || found.status != 200 || len(found.decode(t)["tasks"].([]any)) != 1 {
			t.Fatalf("archived %v; %s", got, found.body)
		}
	}
	reads(false, 1)
	e.post(t, project+"/unarchive", newKey(), `{}`).refused(t, 409, "archive-unchanged", "PROJECT_NOT_ARCHIVED")
	before := e.written(t)
	if got := e.created(t, project+"/archive", `{}`); len(got) != 1 || got["id"] == "" {
		t.Fatalf("answered %v", got)
	}
	before["project_archive_changes"]++
	before["requests"]++
	reads(true, 0)
	e.post(t, project+"/archive", newKey(), `{}`).refused(t, 409, "archive-unchanged", "PROJECT_ALREADY_ARCHIVED")
	e.post(t, f.path(), newKey(), `{"operations": [{"op": "create_task", "ref": "t2", "version": "`+f.version+`"}]}`).
		refused(t, 409, "project-archived", "PROJECT_ARCHIVED")
	e.post(t, project+"/wip-limits", newKey(), `{"max_wip": 1}`).refused(t, 409, "project-archived", "PROJECT_ARCHIVED")
	e.unchanged(t, before)
	e.created(t, "/wip-limits", `{"max_wip": 0}`)
	e.created(t, project+"/unarchive", `{}`)
	reads(false, 1)
	e.created(t, project+"/wip-limits", `{"max_wip": 1}`)
}

func TestArchivesAreChecked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := "/projects/" + e.created(t, "/projects", `{}`)["id"].(string)
	before := e.written(t)
	for _, name := range []string{"/archive", "/unarchive"} {
		e.post(t, project+name, newKey(), `{"why": "done"}`).refused(t, 400, "invalid-request", "BAD_JSON")
		e.post(t, project+name, newKey(), ``).refused(t, 400, "invalid-request", "BAD_JSON")
		e.post(t, project+name, "", `{}`).refused(t, 400, "idempotency-key", "KEY_MISSING")
		e.post(t, "/projects/p1"+name, newKey(), `{}`).refused(t, 400, "invalid-request", "BAD_ID")
		e.post(t, "/projects/"+newKey()+name, newKey(), `{}`).refused(t, 404, "not-found", "PROJECT_NOT_FOUND")
	}
	e.unchanged(t, before)
}

// A write sent again with its key gets its stored answer, whatever the
// project is now: a change and a limit after the archive, and the archive
// after the unarchive. The key of an archive is not an unarchive's.
func TestAStoredAnswerOutlivesAnArchive(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	project := "/projects/" + f.project
	type sent struct {
		path, key, body string
		first           result
	}
	send := func(path, body string) sent {
		t.Helper()
		s := sent{path: path, key: newKey(), body: body}
		s.first = e.post(t, s.path, s.key, s.body)
		if s.first.status/100 != 2 {
			t.Fatalf("POST %s = %v", path, s.first)
		}
		return s
	}
	again := func(all ...sent) {
		t.Helper()
		before := e.written(t)
		for _, s := range all {
			if r := e.post(t, s.path, s.key, s.body); r != s.first {
				t.Fatalf("POST %s again = %v, first %v", s.path, r, s.first)
			}
		}
		e.unchanged(t, before)
	}
	change := send(f.path(), `{"operations": [{"op": "create_task", "ref": "t1", "version": "`+f.version+`"}]}`)
	limit := send(project+"/wip-limits", `{"max_wip": 3}`)
	archive := send(project+"/archive", `{}`)
	again(change, limit, archive)
	e.post(t, project+"/unarchive", archive.key, `{}`).refused(t, 422, "idempotency-key-reused", "")
	unarchive := send(project+"/unarchive", `{}`)
	again(change, limit, archive, unarchive)
}

// A project's WIP limit sent while the project's archive has not committed
// waits for the WIP lock, and is then refused; an archive sent while a limit
// has not committed waits too, and both are taken.
func TestAWIPLimitAndAnArchiveAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := "/projects/" + e.created(t, "/projects", `{}`)["id"].(string)
	paths, bodies := [2]string{project + "/wip-limits", project + "/archive"}, [2]string{`{"max_wip": 1}`, `{}`}
	a, b := e.raceTwo(t, paths, [2]string{newKey(), newKey()}, bodies, "advisory")
	if a.status != 201 || b.status != 201 {
		t.Fatalf("the limit first: %v and %v", a, b)
	}
	e.created(t, project+"/unarchive", `{}`)
	before := e.written(t)
	a, b = e.raceTwo(t, [2]string{paths[1], paths[0]}, [2]string{newKey(), newKey()}, [2]string{bodies[1], bodies[0]}, "advisory")
	if a.status != 201 {
		t.Fatalf("the archive first: %v", a)
	}
	b.refused(t, 409, "project-archived", "PROJECT_ARCHIVED")
	before["project_archive_changes"]++
	before["requests"]++
	e.unchanged(t, before)
}
