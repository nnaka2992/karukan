package api

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// readOffice is a scene with a record of every kind the reads read.
//
// Workflow w has the states todo, doing, blocked and done, and two
// versions. v1 has todo, doing and done, counts doing as WIP, and finishes
// in done. v2 has all four, with conditions, a depth limit and
// sibling-only dependencies; it counts doing and blocked as WIP.
//
// Project p has five tasks:
//   - a, in v1 todo, with a document; ready;
//   - b, moved from v1 todo to v2 doing to v2 blocked (with documents on
//     its second status row). Its wait w0 is closed and w1 is open. It
//     depends on a, and depended on c until that dependency was removed;
//   - c, b's child, in v1 done;
//   - d, in v1 todo, depending on c (done in v1, so d is ready);
//   - e, in v2 todo, depending on a (todo, so e is not ready).
//
// p's WIP limit was 5 and is 2. Project q, archived and unarchived, has one
// task in v1 doing, and so has project r, archived again since: the WIP of
// all of karukan is 2 (b and q's), with no limit.
type readOffice struct {
	sc                                *readScene
	schema                            map[string]pgtype.UUID
	w, v1, v2                         pgtype.UUID
	todo, doing, blocked, done        pgtype.UUID
	p, q, r                           pgtype.UUID
	a, b, c, d, e, qt                 pgtype.UUID
	bStatus                           []pgtype.UUID
	w0, w0Close, w1                   pgtype.UUID
	bOnA, bOnC, bOffC, dOnC, eOnA     pgtype.UUID
	dw, dv, dp1, dp2, da, ds, dw0, dc pgtype.UUID
}

func newReadOffice(t *testing.T, e *env) *readOffice {
	t.Helper()
	sc := newReadScene(t, e)
	o := &readOffice{sc: sc, schema: map[string]pgtype.UUID{}}
	for _, target := range []string{"workflow", "version", "project", "task", "status", "wait", "wait_close", "dependency_change"} {
		o.schema[target] = sc.schema(target)
	}
	o.definitions()
	o.tasks()
	sc.commit()
	return o
}

func (o *readOffice) definitions() {
	sc := o.sc
	o.w = sc.workflow()
	o.dw = sc.document(o.schema["workflow"], `{"goal": "ship"}`)
	sc.attach("workflow_documents", o.w, o.dw)
	states := sc.states(4)
	o.todo, o.doing, o.blocked, o.done = states[0], states[1], states[2], states[3]
	o.v1 = sc.version(o.w, readSceneVersion{
		states: []pgtype.UUID{o.todo, o.doing, o.done}, names: []string{"todo", "doing", "done"}, initial: o.todo,
		transitions: [][2]pgtype.UUID{{o.todo, o.doing}, {o.doing, o.done}},
		finished:    []pgtype.UUID{o.done}, wip: []pgtype.UUID{o.doing},
	})
	o.dv = sc.document(o.schema["version"], `{"why": "blocked work"}`)
	o.v2 = sc.version(o.w, readSceneVersion{
		states: states, names: []string{"todo", "doing", "blocked", "done"}, initial: o.todo,
		transitions: [][2]pgtype.UUID{{o.todo, o.doing}, {o.doing, o.blocked}, {o.blocked, o.doing}, {o.doing, o.done}},
		conditions:  []readSceneCondition{{o.done, "child"}, {o.doing, "dependency"}},
		blocked:     []pgtype.UUID{o.blocked}, finished: []pgtype.UUID{o.done}, wip: []pgtype.UUID{o.doing, o.blocked},
		maxDepth: 3, siblingOnly: true, documents: []pgtype.UUID{o.dv},
	})
}

func (o *readOffice) tasks() {
	sc := o.sc
	o.p, o.q = sc.project(), sc.project()
	o.dp1, o.dp2 = sc.document(o.schema["project"], `{"n": 1}`), sc.document(o.schema["project"], `{"n": 2}`)
	sc.attach("project_documents", o.p, o.dp1, o.dp2)
	o.a = sc.task(o.p, o.v1, o.todo)
	o.da = sc.document(o.schema["task"], `{"title": "Login page", "tags": ["ui"]}`)
	sc.attach("task_documents", o.a, o.da)
	o.b = sc.task(o.p, o.v1, o.todo)
	o.bStatus = []pgtype.UUID{sc.statusOf(o.b)}
	o.bStatus = append(o.bStatus, sc.move(o.b, o.v2, o.doing))
	o.ds = sc.document(o.schema["status"], `{"note": "started"}`)
	sc.attach("task_status_documents", o.bStatus[1], o.ds)
	o.c = sc.task(o.p, o.v1, o.done, o.b)
	o.d = sc.task(o.p, o.v1, o.todo)
	o.e = sc.task(o.p, o.v2, o.todo)
	o.bOnA = sc.depend(o.p, o.b, o.a, "add")
	o.bOnC = sc.depend(o.p, o.b, o.c, "add")
	o.w0 = sc.wait(o.b)
	o.dw0 = sc.document(o.schema["wait"], `{"why": "review"}`)
	sc.attach("wait_documents", o.w0, o.dw0)
	o.bStatus = append(o.bStatus, sc.move(o.b, o.v2, o.blocked))
	o.w0Close = sc.closeWait(o.w0)
	o.dc = sc.document(o.schema["wait_close"], `{"by": "kim"}`)
	sc.attach("wait_close_documents", o.w0, o.dc)
	o.w1 = sc.wait(o.b)
	o.bOffC = sc.depend(o.p, o.b, o.c, "remove")
	o.dOnC = sc.depend(o.p, o.d, o.c, "add")
	o.eOnA = sc.depend(o.p, o.e, o.a, "add")
	o.qt = sc.task(o.q, o.v1, o.doing)
	o.r = sc.project()
	sc.task(o.r, o.v1, o.doing)
	for _, change := range []struct {
		project pgtype.UUID
		change  string
	}{{o.q, "archive"}, {o.r, "archive"}, {o.q, "unarchive"}, {o.r, "unarchive"}, {o.r, "archive"}} {
		sc.queue("INSERT INTO project_archive_changes (project_id, id, change) VALUES ($1, $2, $3)", change.project, sc.id(), change.change)
	}
	sc.queue("INSERT INTO project_wip_limits (project_id, id, max_wip) VALUES ($1, $2, 5), ($1, $3, 2)", o.p, sc.id(), sc.id())
}

func (o *readOffice) projectPath() string { return "/projects/" + o.p.String() }

func (o *readOffice) taskPath(task pgtype.UUID) string {
	return o.projectPath() + "/tasks/" + task.String()
}

type readJSON = map[string]any

func TestTheReadsAnswer(t *testing.T) {
	t.Parallel()
	o := newReadOffice(t, newEnv(t))
	sc := o.sc
	sc.want(o.projectPath(), readJSON{"id": o.p, "documents": readIDs(o.dp1, o.dp2), "archived": false})
	sc.want("/projects/"+o.q.String(), readJSON{"id": o.q, "documents": readIDs(), "archived": false})
	sc.want("/projects/"+o.r.String(), readJSON{"id": o.r, "documents": readIDs(), "archived": true})
	sc.wantFound(o.p, `{"ready": true}`, o.a, o.d)
	sc.wantFound(o.q, `{"ready": true}`)
	sc.want(o.projectPath()+"/wip", readJSON{"count": 1, "limit": 2})
	sc.want("/projects/"+o.q.String()+"/wip", readJSON{"count": 1, "limit": nil})
	sc.want("/projects/"+o.r.String()+"/wip", readJSON{"count": 0, "limit": nil})
	sc.want("/wip", readJSON{"count": 2, "limit": nil})
	sc.queue("INSERT INTO global_wip_limits (id, max_wip) VALUES ($1, 0)", sc.id())
	sc.commit()
	sc.want("/wip", readJSON{"count": 2, "limit": 0})
}

func TestTheTaskReadsAnswer(t *testing.T) {
	t.Parallel()
	o := newReadOffice(t, newEnv(t))
	sc := o.sc
	item := func(task, version, state, parent pgtype.UUID, open bool) readJSON {
		return readJSON{"id": task, "workflow": o.w, "status": sc.statusOf(task), "version": version, "state": state, "parent": parent, "has_open_wait": open}
	}
	none := pgtype.UUID{}
	a, b, c := item(o.a, o.v1, o.todo, none, false), item(o.b, o.v2, o.blocked, none, true), item(o.c, o.v1, o.done, o.b, false)
	d, e := item(o.d, o.v1, o.todo, none, false), item(o.e, o.v2, o.todo, none, false)
	state := func(s pgtype.UUID) string { return `{"state": "` + s.String() + `"}` }
	sc.wantItems(o.p, `{}`, a, b, c, d, e)
	sc.wantItems(o.p, state(o.todo), a, d, e)
	sc.wantItems(o.p, state(o.done), c)
	// A state no task is in, and one that is no state at all.
	sc.wantItems(o.p, state(o.doing))
	sc.wantItems(o.p, state(o.p))
	sc.want(o.taskPath(o.b), readJSON{"id": o.b, "workflow": o.w, "status": o.bStatus[2], "version": o.v2, "state": o.blocked,
		"parent": nil, "children": readIDs(o.c), "dependencies": readIDs(o.a), "dependents": readIDs(),
		"open_waits": readIDs(o.w1), "documents": readIDs()})
	sc.want(o.taskPath(o.a), readJSON{"id": o.a, "workflow": o.w, "status": sc.statusOf(o.a), "version": o.v1, "state": o.todo,
		"parent": nil, "children": readIDs(), "dependencies": readIDs(), "dependents": readIDs(o.b, o.e),
		"open_waits": readIDs(), "documents": readIDs(o.da)})
	sc.want(o.taskPath(o.c), readJSON{"id": o.c, "workflow": o.w, "status": sc.statusOf(o.c), "version": o.v1, "state": o.done,
		"parent": o.b, "children": readIDs(), "dependencies": readIDs(), "dependents": readIDs(o.d),
		"open_waits": readIDs(), "documents": readIDs()})
}

// statusOf is task's latest status row.
func (s *readScene) statusOf(task pgtype.UUID) pgtype.UUID { return s.tasks[task].status }

func TestATasksHistoryReadsAnswer(t *testing.T) {
	t.Parallel()
	o := newReadOffice(t, newEnv(t))
	sc := o.sc
	sc.want(o.taskPath(o.b)+"/statuses", readJSON{"statuses": []readJSON{
		{"id": o.bStatus[0], "version": o.v1, "state": o.todo, "documents": readIDs()},
		{"id": o.bStatus[1], "version": o.v2, "state": o.doing, "documents": readIDs(o.ds)},
		{"id": o.bStatus[2], "version": o.v2, "state": o.blocked, "documents": readIDs()},
	}})
	sc.want(o.taskPath(o.b)+"/waits", readJSON{"waits": []readJSON{
		{"id": o.w0, "documents": readIDs(o.dw0), "closed": true, "wait_close": o.w0Close, "wait_close_documents": readIDs(o.dc)},
		{"id": o.w1, "documents": readIDs(), "closed": false, "wait_close": nil, "wait_close_documents": readIDs()},
	}})
	sc.want(o.taskPath(o.b)+"/dependency-changes", readJSON{"dependency_changes": []readJSON{
		{"id": o.bOnA, "depends_on": o.a, "change": "add", "documents": readIDs()},
		{"id": o.bOnC, "depends_on": o.c, "change": "add", "documents": readIDs()},
		{"id": o.bOffC, "depends_on": o.c, "change": "remove", "documents": readIDs()},
	}})
	sc.want(o.taskPath(o.a)+"/documents", readJSON{"documents": []readJSON{
		{"id": o.da, "schema_id": o.schema["task"], "content": readJSON{"title": "Login page", "tags": []any{"ui"}}},
	}})
	// c has one status row, and no waits, dependency changes or documents.
	sc.want(o.taskPath(o.c)+"/statuses", readJSON{"statuses": []readJSON{
		{"id": sc.statusOf(o.c), "version": o.v1, "state": o.done, "documents": readIDs()}}})
	sc.want(o.taskPath(o.c)+"/waits", readJSON{"waits": []readJSON{}})
	sc.want(o.taskPath(o.c)+"/dependency-changes", readJSON{"dependency_changes": []readJSON{}})
	sc.want(o.taskPath(o.c)+"/documents", readJSON{"documents": []readJSON{}})
}

func TestTheDefinitionReadsAnswer(t *testing.T) {
	t.Parallel()
	o := newReadOffice(t, newEnv(t))
	sc := o.sc
	sc.want("/documents/"+o.da.String(), readJSON{"id": o.da, "schema_id": o.schema["task"],
		"content": readJSON{"title": "Login page", "tags": []any{"ui"}}})
	sc.want("/content-schemas/"+o.schema["wait"].String(), readJSON{"id": o.schema["wait"], "target": "wait",
		"schema": readJSON{"type": "object"}})
	sc.want("/workflows/"+o.w.String(), readJSON{"id": o.w, "documents": readIDs(o.dw), "versions": readIDs(o.v1, o.v2)})
	path := "/workflows/" + o.w.String() + "/versions/"
	sc.want(path+o.v1.String(), readJSON{"id": o.v1, "workflow": o.w, "initial_state": o.todo,
		"states":      []readJSON{{"id": o.todo, "name": "todo"}, {"id": o.doing, "name": "doing"}, {"id": o.done, "name": "done"}},
		"transitions": [][2]pgtype.UUID{{o.todo, o.doing}, {o.doing, o.done}}, "conditions": []readJSON{},
		"blocked_states": readIDs(), "finished_states": readIDs(o.done), "wip_states": readIDs(o.doing),
		"max_depth": nil, "sibling_only_dependencies": false, "documents": readIDs()})
	sc.want(path+o.v2.String(), readJSON{"id": o.v2, "workflow": o.w, "initial_state": o.todo,
		"states": []readJSON{{"id": o.todo, "name": "todo"}, {"id": o.doing, "name": "doing"},
			{"id": o.blocked, "name": "blocked"}, {"id": o.done, "name": "done"}},
		"transitions":    [][2]pgtype.UUID{{o.todo, o.doing}, {o.doing, o.blocked}, {o.doing, o.done}, {o.blocked, o.doing}},
		"conditions":     []readJSON{{"state": o.doing, "relation": "dependency"}, {"state": o.done, "relation": "child"}},
		"blocked_states": readIDs(o.blocked), "finished_states": readIDs(o.done), "wip_states": readIDs(o.doing, o.blocked),
		"max_depth": 3, "sibling_only_dependencies": true, "documents": readIDs(o.dv)})
}
