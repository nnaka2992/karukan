package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// fixture is a workflow with v1, a project, and content schemas for tasks,
// status rows and waits.
type changeFixture struct {
	project, version string
	states           map[string]string
	task, status     string
	wait             string
}

func (e *env) changeFixture(t *testing.T) changeFixture {
	t.Helper()
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	version := e.registered(t, workflow, v1)["id"].(string)
	return changeFixture{project: e.created(t, "/projects", `{}`)["id"].(string), version: version, states: e.stateIDs(t, version),
		task: e.schema(t, "task", goal), status: e.schema(t, "status", goal), wait: e.schema(t, "wait", goal)}
}

func (f changeFixture) path() string { return "/projects/" + f.project + "/changes" }

func TestAProjectsChangesAreApplied(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	body := `{"documents": [{"ref": "d1", "schema_id": "` + f.task + `", "content": {"goal": "login"}},
		{"ref": "d2", "schema_id": "` + f.status + `", "content": {"goal": "start"}}],
		"operations": [{"op": "create_task", "ref": "t1", "version": "` + f.version + `", "documents": ["d1", "d2"]},
		{"op": "transition", "task": "t1", "to_state": "` + f.states["doing"] + `"}]}`
	key := newKey()
	r := e.post(t, f.path(), key, body)
	if r.status != 200 || r.contentType != "application/json" {
		t.Fatalf("POST = %d %s", r.status, r.body)
	}
	var got struct {
		Documents map[string]string `json:"documents"`
		Results   []map[string]any  `json:"results"`
	}
	if err := json.Unmarshal([]byte(r.body), &got); err != nil || len(got.Documents) != 2 || len(got.Results) != 2 ||
		got.Results[0]["task"] == nil || got.Results[0]["status"] == nil || got.Results[1]["status"] == nil || len(got.Results[1]) != 2 {
		t.Fatalf("answered %s, %v", r.body, err)
	}
	task := got.Results[0]["task"].(string)
	var content, state string
	if err := e.admin.QueryRow(t.Context(), `SELECT d.content::text, (SELECT state_id::text FROM task_status WHERE task_id = $1 ORDER BY id DESC LIMIT 1)
		FROM task_documents l JOIN documents d ON d.id = l.document_id WHERE l.task_id = $1`, task).Scan(&content, &state); err != nil ||
		content != `{"goal": "login"}` || state != f.states["doing"] {
		t.Fatalf("stored %s, %s, %v", content, state, err)
	}
	before := e.written(t)
	if again := e.post(t, f.path(), key, strings.ReplaceAll(body, "\n", " ")); again != r {
		t.Fatalf("again = %v", again)
	}
	e.post(t, f.path(), key, `{"operations": [{"op": "open_wait", "task": "`+task+`"}]}`).refused(t, 422, "idempotency-key-reused", "")
	e.unchanged(t, before)
}

// The calls the rules refuse are 422 rule-violations, with no text but
// English and what the client sent.
func TestABrokenRuleIsA422(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	r := e.post(t, f.path(), newKey(), `{"operations": [{"op": "create_task", "ref": "t1", "version": "`+f.version+`"},
		{"op": "transition", "task": "t1", "to_state": "`+f.states["done"]+`"}]}`)
	r.refused(t, 422, "rule-violation", "")
	if !strings.Contains(r.body, `"violations":[{"rule":"W2","op":1,"task":"t1"}]`) {
		t.Fatalf("answered %s", r.body)
	}
}

// What the request shows, the documents' schemas and the versions it names
// are checked before the transaction; nothing is written.
func TestAChangeIsCheckedFirst(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	create := `{"op": "create_task", "ref": "t1", "version": "` + f.version + `", "documents": ["d1"]}`
	plain := `{"op": "create_task", "ref": "t1", "version": "` + f.version + `"}`
	doc := func(schema, content string) string {
		return `{"ref": "d1", "schema_id": "` + schema + `", "content": ` + content + `}`
	}
	before := e.written(t)
	for _, c := range []struct {
		path, body string
		status     int
		code       string
		op         int
	}{
		{"/projects/p/changes", `{"operations": []}`, 400, "BAD_ID", -1},
		{f.path(), `{"operations": [], "Documents": []}`, 400, "BAD_JSON", -1},
		{f.path(), `{"operations": []}`, 400, "NO_OPERATIONS", -1},
		{f.path(), `{"documents": [` + doc(f.task, `{"why": "x"}`) + `], "operations": [` + create + `]}`, 400, "DOCUMENT_INVALID", -1},
		{f.path(), `{"documents": [` + doc(f.wait, `{"goal": "x"}`) + `], "operations": [` + create + `]}`, 400, "DOCUMENT_TARGET_MISMATCH", -1},
		{f.path(), `{"documents": [` + doc(f.wait, `{"goal": "x"}`) + `], "operations": [` + create +
			`, {"op": "open_wait", "task": "t1", "documents": ["d1"]}]}`, 400, "DOCUMENT_TARGET_MISMATCH", 0},
		{f.path(), `{"documents": [` + doc(newKey(), `{"goal": "x"}`) + `], "operations": [` + create + `]}`, 404, "SCHEMA_NOT_FOUND", -1},
		{f.path(), `{"operations": [{"op": "create_task", "ref": "t1", "version": "` + newKey() + `"}]}`, 404, "VERSION_NOT_FOUND", 0},
		{f.path(), `{"operations": [` + plain + `, {"op": "open_wait", "task": "` + newKey() + `"}]}`, 404, "TASK_NOT_FOUND", 1},
		{f.path(), `{"operations": [` + plain + `, {"op": "close_wait", "task": "t1", "wait": "` + newKey() + `"}]}`, 404, "WAIT_NOT_FOUND", 1},
		{f.path(), `{"documents": [` + doc(f.wait, `{"goal": "x"}`) + `], "operations": [` + plain +
			`, {"op": "attach_documents", "target": {"kind": "wait", "id": "` + newKey() + `"}, "documents": ["d1"]}]}`, 404, "RECORD_NOT_FOUND", 1},
		{"/projects/" + newKey() + "/changes", `{"operations": [{"op": "create_task", "ref": "t1", "version": "` + f.version + `"}]}`, 404, "PROJECT_NOT_FOUND", -1},
	} {
		typ := map[int]string{400: "invalid-request", 404: "not-found"}[c.status]
		r := e.post(t, c.path, newKey(), c.body)
		r.refused(t, c.status, typ, c.code)
		if op := r.decode(t)["op"]; fmt.Sprint(op) != map[bool]string{true: "<nil>", false: fmt.Sprint(c.op)}[c.op < 0] {
			t.Fatalf("%s: op %v, want %d", c.body, op, c.op)
		}
	}
	e.unchanged(t, before)
}

// The operations a call may have: KARUKAN_MAX_OPERATIONS, 100 by default.
func TestTheOperationsAreLimited(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	ops := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, `{"op": "create_task", "ref": "t`+fmt.Sprint(i)+`", "version": "`+f.version+`"}`)
		}
		return `{"operations": [` + strings.Join(out, ", ") + `]}`
	}
	e.post(t, f.path(), newKey(), ops(101)).refused(t, 400, "invalid-request", "TOO_MANY_OPERATIONS")
	if r := e.post(t, f.path(), newKey(), ops(100)); r.status != 200 {
		t.Fatalf("100 operations: %d %s", r.status, r.body)
	}
	s := New(e.pool, e.server.runner.Log, 2)
	post(t, s, f.path(), newKey(), ops(3)).refused(t, 400, "invalid-request", "TOO_MANY_OPERATIONS")
	if r := post(t, s, f.path(), newKey(), ops(2)); r.status != 200 {
		t.Fatalf("2 operations: %d %s", r.status, r.body)
	}
}

// A change whose last INSERT, of its key, fails: 500, nothing written.
func TestAChangeWhoseKeyCannotBeStoredIsAnInternalError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	e.exec(t, "REVOKE INSERT ON requests FROM karukan_service")
	before := e.written(t)
	e.post(t, f.path(), newKey(), `{"operations": [{"op": "create_task", "ref": "t1", "version": "`+f.version+`"}]}`).refused(t, 500, "internal", "")
	e.unchanged(t, before)
	if e.rows(t, "tasks") != 0 || !strings.Contains(e.logged.String(), "permission denied for table requests") {
		t.Fatalf("tasks %d; logged %s", e.rows(t, "tasks"), e.logged)
	}
}

// ifStatusFixture is a task of f in doing whose status row a client read
// (read), which another client then moved to waiting and back to doing,
// so that its latest status row is another (latest) in the same state.
func (e *env) ifStatusFixture(t *testing.T, f changeFixture) (task, read, latest string) {
	t.Helper()
	results := func(ops string) []any {
		r := e.post(t, f.path(), newKey(), `{"operations": [`+ops+`]}`)
		if r.status != 200 {
			t.Fatalf("%s: %d %s", ops, r.status, r.body)
		}
		return r.decode(t)["results"].([]any)
	}
	result := func(r []any, i int, field string) string { return r[i].(map[string]any)[field].(string) }
	task = result(results(`{"op": "create_task", "ref": "t1", "version": "`+f.version+`"}`), 0, "task")
	read = result(results(`{"op": "transition", "task": "`+task+`", "to_state": "`+f.states["doing"]+`"}`), 0, "status")
	wait := result(results(`{"op": "open_wait", "task": "`+task+`"}, {"op": "transition", "task": "`+task+`", "to_state": "`+f.states["waiting"]+`"}`), 0, "wait")
	latest = result(results(`{"op": "close_wait", "task": "`+task+`", "wait": "`+wait+`"}, {"op": "transition", "task": "`+task+`", "to_state": "`+f.states["doing"]+`"}`), 1, "status")
	return task, read, latest
}

// A transition or move_version with if_status applies only while its
// task's latest status row is that one. A client that read the task before
// another changed it gets a 409 before any rule is checked, even when the
// task is back in the state it read, and nothing is written. The latest
// row applies, and the same request again gets the stored answer.
func TestAStaleIfStatusIsA409(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	task, read, latest := e.ifStatusFixture(t, f)
	before, statuses, waits := e.written(t), e.rows(t, "task_status"), e.rows(t, "waits")
	for _, op := range []string{`"op": "transition", "to_state": "` + f.states["done"] + `"`, `"op": "move_version", "version": "` + f.version + `"`} {
		r := e.post(t, f.path(), newKey(), `{"operations": [{"op": "open_wait", "task": "`+task+`"}, {`+op+`, "task": "`+task+`", "if_status": "`+read+`"}]}`)
		r.refused(t, 409, "status-changed", "STATUS_CHANGED")
		if p := r.decode(t); p["op"] != 1.0 || !strings.Contains(p["detail"].(string), latest) {
			t.Fatalf("answered %s", r.body)
		}
	}
	e.unchanged(t, before)
	if e.rows(t, "task_status") != statuses || e.rows(t, "waits") != waits {
		t.Fatal("a refused call wrote a status row or a wait")
	}
	body := `{"operations": [{"op": "transition", "task": "` + task + `", "to_state": "` + f.states["done"] + `", "if_status": "` + latest + `"}]}`
	key := newKey()
	r := e.post(t, f.path(), key, body)
	if r.status != 200 {
		t.Fatalf("with the latest row: %d %s", r.status, r.body)
	}
	if again := e.post(t, f.path(), key, body); again != r {
		t.Fatalf("again = %v, want %v", again, r)
	}
}

// if_status names a status row of a task that is there: not one of a task
// the call creates, and a UUID.
func TestIfStatusNamesAnExistingTasksRow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	task, read, _ := e.ifStatusFixture(t, f)
	for body, code := range map[string]string{
		`{"operations": [{"op": "create_task", "ref": "t1", "version": "` + f.version + `"}, {"op": "transition", "task": "t1", "to_state": "` + f.states["doing"] + `", "if_status": "` + read + `"}]}`: "IF_STATUS_OF_NEW_TASK",
		`{"operations": [{"op": "transition", "task": "` + task + `", "to_state": "` + f.states["done"] + `", "if_status": "s1"}]}`:                                                                      "BAD_ID",
		`{"operations": [{"op": "open_wait", "task": "` + task + `", "if_status": "` + read + `"}]}`:                                                                                                     "BAD_OPERATION",
	} {
		e.post(t, f.path(), newKey(), body).refused(t, 400, "invalid-request", code)
	}
}

// A null if_status is none, as the other optional members' null is.
func TestANullIfStatusIsNone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	f := e.changeFixture(t)
	r := e.post(t, f.path(), newKey(), `{"operations": [{"op": "create_task", "ref": "t1", "version": "`+f.version+`"},
		{"op": "transition", "task": "t1", "to_state": "`+f.states["doing"]+`", "if_status": null}]}`)
	if r.status != 200 {
		t.Fatalf("POST = %d %s", r.status, r.body)
	}
}
