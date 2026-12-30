package mcp

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nnaka2992/karukan/internal/id"
)

// missing is an id that names nothing.
func missing() string { return id.V7(time.Now()).String() }

// args are a tool's arguments.
type args = map[string]any

// A workflow comes with its newest version, or the one asked for, each
// state named as that version names it.
func TestGetWorkflow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, "/mcp", nil)
	todo1, todo2, doing, done, blocked := state{o.todo, "todo"}, state{o.todo, "backlog"}, state{o.doing, "doing"}, state{o.done, "done"}, state{o.blocked, "blocked"}
	for _, a := range []args{{"workflow_id": o.w}, {"workflow_id": o.w, "version_id": ""}, {"workflow_id": o.w, "version_id": o.v2}} {
		w := call[workflow](t, cs, "get_workflow", a)
		if w.ID != o.w || !slices.Equal(w.Documents, []string{o.dw}) || !slices.Equal(w.Versions, []string{o.v1, o.v2}) || w.Version == nil {
			t.Fatalf("%v: %+v", a, w)
		}
		v := *w.Version
		if v.ID != o.v2 || v.Workflow != o.w || v.InitialState != todo2 || !slices.Equal(v.States, sortedStates(todo2, doing, done, blocked)) ||
			!slices.Equal(v.Transitions, sortedPairs([2]state{todo2, doing}, [2]state{doing, blocked}, [2]state{blocked, doing}, [2]state{doing, done})) ||
			!slices.Equal(v.Conditions, []condition{{done, "child"}}) || !slices.Equal(v.BlockedStates, []state{blocked}) ||
			!slices.Equal(v.FinishedStates, []state{done}) || !slices.Equal(v.WIPStates, sortedStates(doing, blocked)) ||
			v.MaxDepth == nil || *v.MaxDepth != 3 || !v.SiblingOnlyDependencies || !slices.Equal(v.Documents, []string{o.dv}) {
			t.Fatalf("%v: %+v", a, v)
		}
	}
	v := call[workflow](t, cs, "get_workflow", args{"workflow_id": o.w, "version_id": o.v1}).Version
	if v.ID != o.v1 || v.InitialState != todo1 || !slices.Equal(v.States, sortedStates(todo1, doing, done)) ||
		!slices.Equal(v.Transitions, sortedPairs([2]state{todo1, doing}, [2]state{doing, done})) || len(v.Conditions) != 0 ||
		len(v.BlockedStates) != 0 || !slices.Equal(v.WIPStates, []state{doing}) || v.MaxDepth != nil || v.SiblingOnlyDependencies || len(v.Documents) != 0 {
		t.Fatalf("v1: %+v", v)
	}
	// A workflow without a version has none to give.
	bare := e.write(t, "/workflows", args{})["id"].(string)
	got := call[map[string]any](t, cs, "get_workflow", args{"workflow_id": bare})
	if !slices.Equal(slices.Sorted(maps.Keys(got)), []string{"documents", "id", "versions"}) {
		t.Fatalf("a workflow without versions: %v", got)
	}
	refused(t, cs, "get_workflow", args{"workflow_id": bare, "version_id": o.v1}, "VERSION_NOT_FOUND: ")
	refused(t, cs, "get_workflow", args{"workflow_id": o.w, "version_id": missing()}, "VERSION_NOT_FOUND: ")
	refused(t, cs, "get_workflow", args{"workflow_id": o.w, "version_id": "v1"}, `BAD_ID: version is not a UUID: "v1"`)
	refused(t, cs, "get_workflow", args{"workflow_id": missing()}, "WORKFLOW_NOT_FOUND: ")
	refused(t, cs, "get_workflow", args{"workflow_id": "x/y"}, `BAD_ID: workflow is not a UUID: "x/y"`)
	refused(t, cs, "get_workflow", args{}, `validating "arguments": `)
}

// sortedStates are states in the order of their ids, as a version gives
// them.
func sortedStates(states ...state) []state {
	return slices.SortedFunc(slices.Values(states), func(a, b state) int { return strings.Compare(a.ID, b.ID) })
}

// sortedPairs are transitions in the order of their from and then their
// to state.
func sortedPairs(pairs ...[2]state) [][2]state {
	return slices.SortedFunc(slices.Values(pairs), func(a, b [2]state) int {
		if c := strings.Compare(a[0].ID, b[0].ID); c != 0 {
			return c
		}
		return strings.Compare(a[1].ID, b[1].ID)
	})
}

// A content schema is as the API gives it.
func TestGetContentSchema(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	schema := e.write(t, "/content-schemas", args{"target": "task", "schema": args{"type": "object", "required": []string{"title"}}})["id"].(string)
	cs := e.session(t, "/mcp", nil)
	got := call[contentSchema](t, cs, "get_content_schema", args{"schema_id": schema})
	var body any
	if err := json.Unmarshal(got.Schema, &body); err != nil || got.ID != schema || got.Target != "task" ||
		!jsonEqual(body, args{"type": "object", "required": []any{"title"}}) {
		t.Fatalf("%+v %s", got, got.Schema)
	}
	refused(t, cs, "get_content_schema", args{"schema_id": missing()}, "SCHEMA_NOT_FOUND: ")
	refused(t, cs, "get_content_schema", args{"schema_id": ".."}, `BAD_ID: schema is not a UUID: ".."`)
}

// jsonEqual says whether a and b are the same JSON.
func jsonEqual(a, b any) bool {
	ra, errA := json.Marshal(a)
	rb, errB := json.Marshal(b)
	var va, vb any
	_ = json.Unmarshal(ra, &va)
	_ = json.Unmarshal(rb, &vb)
	return errA == nil && errB == nil && string(mustMarshal(va)) == string(mustMarshal(vb))
}

func mustMarshal(v any) []byte {
	raw, _ := json.Marshal(v) // values decoded from JSON
	return raw
}

// A project comes with its WIP and its limit.
func TestGetProject(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, "/mcp", nil)
	got := call[project](t, cs, "get_project", args{"project_id": o.p})
	if got.ID != o.p || !slices.Equal(got.Documents, []string{o.dp}) || got.WIP.Count != 1 || got.WIP.Limit == nil || *got.WIP.Limit != 5 {
		t.Fatalf("%+v", got)
	}
	bare := e.write(t, "/projects", args{})["id"].(string)
	if got := call[map[string]any](t, cs, "get_project", args{"project_id": bare}); !jsonEqual(got, args{"id": bare, "documents": []any{}, "archived": false, "wip": args{"count": 0, "limit": nil}}) {
		t.Fatalf("a project without a limit: %v", got)
	}
	refused(t, cs, "get_project", args{"project_id": missing()}, "PROJECT_NOT_FOUND: ")
	refused(t, cs, "get_project", args{"project_id": "p"}, `BAD_ID: project is not a UUID: "p"`)
}

// The WIP of all of karukan, with no limit and then one.
func TestGetGlobalWIP(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	newOffice(t, e)
	cs := e.session(t, "/mcp", nil)
	if got := call[map[string]any](t, cs, "get_global_wip", args{}); !jsonEqual(got, args{"count": 1, "limit": nil}) {
		t.Fatalf("%v", got)
	}
	e.write(t, "/wip-limits", args{"max_wip": 7})
	if got := call[map[string]any](t, cs, "get_global_wip", nil); !jsonEqual(got, args{"count": 1, "limit": 7}) {
		t.Fatalf("%v", got)
	}
	refused(t, cs, "get_global_wip", args{"project_id": "x"}, `validating "arguments": `)
}

// A task is as the API gives it, its state named as its version names it.
func TestGetTask(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, "/mcp", nil)
	b := call[task](t, cs, "get_task", args{"project_id": o.p, "task_id": o.b})
	if b.ID != o.b || b.Workflow != o.w || b.Status != o.bStatuses[5] || b.Version != o.v2 || b.State != (state{o.blocked, "blocked"}) ||
		b.Parent != nil || !slices.Equal(b.Children, []string{o.c}) || len(b.Dependencies)+len(b.Dependents) != 0 ||
		!slices.Equal(b.OpenWaits, []string{o.w1}) || len(b.Documents) != 0 {
		t.Fatalf("b: %+v", b)
	}
	a := call[task](t, cs, "get_task", args{"project_id": o.p, "task_id": o.a})
	if a.State != (state{o.todo, "todo"}) || a.Version != o.v1 || !slices.Equal(a.Dependents, []string{o.d}) || !slices.Equal(a.Documents, []string{o.ta}) {
		t.Fatalf("a: %+v", a)
	}
	c := call[task](t, cs, "get_task", args{"project_id": o.p, "task_id": o.c})
	if c.Parent == nil || *c.Parent != o.b || c.State != (state{o.todo, "todo"}) {
		t.Fatalf("c: %+v", c)
	}
	if d := call[task](t, cs, "get_task", args{"project_id": o.p, "task_id": o.d}); !slices.Equal(d.Dependencies, []string{o.a}) {
		t.Fatalf("d: %+v", d)
	}
	// The same state, in v2, has v2's name.
	if e := call[task](t, cs, "get_task", args{"project_id": o.p, "task_id": o.e}); e.State != (state{o.todo, "backlog"}) || e.Version != o.v2 {
		t.Fatalf("e: %+v", e)
	}
	refused(t, cs, "get_task", args{"project_id": o.p, "task_id": missing()}, "TASK_NOT_FOUND: ")
	refused(t, cs, "get_task", args{"project_id": missing(), "task_id": o.a}, "PROJECT_NOT_FOUND: ")
	refused(t, cs, "get_task", args{"project_id": o.p, "task_id": "a"}, `BAD_ID: task is not a UUID: "a"`)
}

// taskItem is a task search found, but its documents.
type taskItem struct {
	ID          string  `json:"id"`
	Workflow    string  `json:"workflow"`
	Version     string  `json:"version"`
	State       state   `json:"state"`
	Parent      *string `json:"parent"`
	HasOpenWait bool    `json:"has_open_wait"`
}

// tasks is a page of the tasks search found.
type tasks struct {
	Tasks         []taskItem `json:"tasks"`
	NextPageToken string     `json:"next_page_token"`
}

// searchTasks are the arguments of a search of the project's tasks, with
// more.
func searchTasks(project string, more args) args {
	a := args{"kind": "tasks", "project_id": project}
	maps.Copy(a, more)
	return a
}

// A project's tasks: all of them, those in a state, or the ready ones, a
// page at a time, each state named as the task's version names it.
func TestSearchTasks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, "/mcp", nil)
	item := func(id, version string, s state, parent *string, waiting bool) taskItem {
		return taskItem{id, o.w, version, s, parent, waiting}
	}
	a, c, d := item(o.a, o.v1, state{o.todo, "todo"}, nil, false), item(o.c, o.v1, state{o.todo, "todo"}, &o.b, false), item(o.d, o.v1, state{o.todo, "todo"}, nil, false)
	b, en := item(o.b, o.v2, state{o.blocked, "blocked"}, nil, true), item(o.e, o.v2, state{o.todo, "backlog"}, nil, false)
	versions := "GET /workflows/{workflow}/versions/{version}"
	for _, c := range []struct {
		args args
		want []taskItem
	}{
		{args{}, []taskItem{a, b, c, d, en}},
		{args{"state": o.todo}, []taskItem{a, c, d, en}},
		{args{"state": o.done}, []taskItem{}},
		// A ready task is in its version's initial state, with every task
		// it depends on finished: not d, which depends on a.
		{args{"ready": true}, []taskItem{a, c, en}},
		{args{"ready": false, "state": o.blocked}, []taskItem{b}},
	} {
		before := e.reached.count(versions)
		if got := call[tasks](t, cs, "search", searchTasks(o.p, c.args)); !slices.EqualFunc(got.Tasks, c.want, sameItem) || got.NextPageToken != "" {
			t.Fatalf("%v: %+v, want %+v", c.args, got, c.want)
		}
		// The names come from each version, read once in a call.
		if read, want := e.reached.count(versions)-before, len(slices.Compact(slices.Sorted(maps.Keys(versionsOf(c.want))))); read != want {
			t.Fatalf("%v read %d versions, want %d", c.args, read, want)
		}
	}
	for _, c := range []struct {
		args args
		want [][]taskItem
	}{
		{args{"page_size": 2}, [][]taskItem{{a, b}, {c, d}, {en}}},
		{args{"page_size": 1, "ready": true}, [][]taskItem{{a}, {c}, {en}}},
		{args{"page_size": 4, "state": o.todo}, [][]taskItem{{a, c, d, en}}},
	} {
		pages := walk(t, searchTasks(o.p, c.args), func(a args) ([]taskItem, string) {
			got := call[tasks](t, cs, "search", a)
			return got.Tasks, got.NextPageToken
		})
		if !slices.EqualFunc(pages, c.want, func(x, y []taskItem) bool { return slices.EqualFunc(x, y, sameItem) }) {
			t.Fatalf("%v: %+v, want %+v", c.args, pages, c.want)
		}
	}
	refused(t, cs, "search", searchTasks(o.p, args{"ready": true, "state": o.todo}), "BAD_SEARCH: state and ready do not go together")
	refused(t, cs, "search", searchTasks(o.p, args{"page_token": "!"}), `BAD_PAGE_TOKEN: page_token "!" is not a token of this search`)
	refused(t, cs, "search", searchTasks(o.p, args{"page_size": 0}), "BAD_PAGE_SIZE: page_size is 0")
	refused(t, cs, "search", searchTasks(missing(), nil), "PROJECT_NOT_FOUND: ")
	refused(t, cs, "search", searchTasks("p", nil), `BAD_ID: project is not a UUID: "p"`)
	refused(t, cs, "search", searchTasks(o.p, args{"state": "todo"}), `BAD_ID: state is not a UUID: "todo"`)
	refused(t, cs, "search", searchTasks(o.p, args{"page_size": "two"}), "BAD_JSON: page_size is a string")
}

// sameItem says whether two items of a list of tasks are the same.
func sameItem(a, b taskItem) bool {
	return a.State == b.State && a.ID == b.ID && a.Workflow == b.Workflow && a.Version == b.Version && a.HasOpenWait == b.HasOpenWait &&
		(a.Parent == nil) == (b.Parent == nil) && (a.Parent == nil || *a.Parent == *b.Parent)
}

// versionsOf are the versions items are in.
func versionsOf(items []taskItem) map[string]bool {
	v := map[string]bool{}
	for _, i := range items {
		v[i.Version] = true
	}
	return v
}

// walk reads every page of a list from first, the first page's arguments.
func walk[T any](t *testing.T, first args, page func(args) ([]T, string)) [][]T {
	t.Helper()
	var pages [][]T
	a := maps.Clone(first)
	for range 10 {
		items, next := page(a)
		pages = append(pages, items)
		if next == "" {
			return pages
		}
		a["page_token"] = next
	}
	t.Fatalf("%v: more than 10 pages", first)
	return nil
}

// A task's status rows, a page at a time, each state named as the row's
// version names it.
func TestListTaskRecords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, "/mcp", nil)
	todo1, todo2, doing, blocked := state{o.todo, "todo"}, state{o.todo, "backlog"}, state{o.doing, "doing"}, state{o.blocked, "blocked"}
	in := []string{o.v1, o.v2, o.v2, o.v2, o.v2, o.v2}
	var want []status
	for i, s := range []state{todo1, todo2, doing, blocked, doing, blocked} {
		want = append(want, status{statusFields{o.bStatuses[i], in[i], []string{}}, s})
	}
	versions := "GET /workflows/{workflow}/versions/{version}"
	before := e.reached.count(versions)
	pages := walk(t, args{"project_id": o.p, "task_id": o.b, "kind": "statuses", "page_size": 4}, func(a args) ([]status, string) {
		got := recordsOf(t, cs, a, "statuses")
		return got.Statuses, got.NextPageToken
	})
	if len(pages) != 2 || !slices.EqualFunc(slices.Concat(pages...), want, sameStatus) {
		t.Fatalf("b's statuses: %+v, want %+v", pages, want)
	}
	// One read of each version on each page: v1 and v2, then v2.
	if read := e.reached.count(versions) - before; read != 3 {
		t.Fatalf("%d versions read", read)
	}
	if got := recordsOf(t, cs, args{"project_id": o.p, "task_id": o.a, "kind": "statuses"}, "statuses"); !slices.EqualFunc(got.Statuses,
		[]status{{statusFields{o.aStatus[0], o.v1, []string{o.sa}}, todo1}}, sameStatus) {
		t.Fatalf("a's statuses: %+v", got)
	}
}

// A task's waits, dependency changes and documents; only the kind asked
// for is in the answer, an empty list too.
func TestListTaskRecordsOfEachKind(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, "/mcp", nil)
	waits := recordsOf(t, cs, args{"project_id": o.p, "task_id": o.b, "kind": "waits"}, "waits").Waits
	if len(waits) != 2 || waits[0].ID != o.w0 || !waits[0].Closed || waits[0].WaitClose == nil || !slices.Equal(waits[0].Documents, []string{o.wd}) ||
		!slices.Equal(waits[0].WaitCloseDocuments, []string{o.wcd}) || len(waits[1].WaitCloseDocuments) != 0 ||
		waits[1].ID != o.w1 || waits[1].Closed || waits[1].WaitClose != nil {
		t.Fatalf("b's waits: %+v", waits)
	}
	changes := recordsOf(t, cs, args{"project_id": o.p, "task_id": o.d, "kind": "dependency_changes"}, "dependency_changes").DependencyChanges
	if !slices.EqualFunc(changes, []dependencyChange{{o.dChanges[0], o.a, "add", []string{}}, {o.dChanges[1], o.a, "remove", []string{}}, {o.dChanges[2], o.a, "add", []string{o.dcd}}},
		func(x, y dependencyChange) bool {
			return x.ID == y.ID && x.DependsOn == y.DependsOn && x.Change == y.Change && slices.Equal(x.Documents, y.Documents)
		}) {
		t.Fatalf("d's dependency changes: %+v", changes)
	}
	docs := recordsOf(t, cs, args{"project_id": o.p, "task_id": o.a, "kind": "documents"}, "documents").Documents
	if len(docs) != 1 || docs[0].ID != o.ta || docs[0].SchemaID != o.schema["task"] || !jsonEqual(docs[0].Content, args{"title": "write"}) {
		t.Fatalf("a's documents: %+v", docs)
	}
	// e has none of these; a task has a status row from its creation, so
	// the page after a's only one is empty.
	for kind, a := range map[string]args{
		"statuses": {"task_id": o.a, "page_token": tokenAfter(t, o.aStatus[0])}, "waits": {"task_id": o.e},
		"dependency_changes": {"task_id": o.e}, "documents": {"task_id": o.e},
	} {
		a["project_id"], a["kind"] = o.p, kind
		got := call[map[string]any](t, cs, "list_task_records", a)
		if list, ok := got[kind].([]any); !ok || len(list) != 0 || len(got) != 1 {
			t.Fatalf("an empty page of %s: %v", kind, got)
		}
	}
	refused(t, cs, "list_task_records", args{"project_id": o.p, "task_id": missing(), "kind": "waits"}, "TASK_NOT_FOUND: ")
	refused(t, cs, "list_task_records", args{"project_id": o.p, "task_id": o.a, "kind": "statuses", "page_token": "a"}, `BAD_PAGE_TOKEN: page_token "a"`)
	refused(t, cs, "list_task_records", args{"project_id": o.p, "task_id": "t", "kind": "documents"}, `BAD_ID: task is not a UUID: "t"`)
	refused(t, cs, "list_task_records", args{"project_id": o.p, "task_id": o.a, "kind": "children"}, `validating "arguments": `)
}

// recordsOf calls list_task_records with a, and checks that its answer
// has kind's list and nothing else but a next_page_token.
func recordsOf(t *testing.T, cs *sdk.ClientSession, a args, kind string) records {
	t.Helper()
	raw := call[map[string]any](t, cs, "list_task_records", a)
	got := decode[records](t, raw)
	delete(raw, "next_page_token")
	if _, ok := raw[kind]; !ok || len(raw) != 1 {
		t.Fatalf("%v: %v", a, raw)
	}
	return got
}

// tokenAfter is the page_token of the page after the item whose id is
// after, as the API makes it: the unpadded base64url of the id's bytes.
func tokenAfter(t *testing.T, after string) string {
	t.Helper()
	u, ok := id.Parse(after)
	if !ok {
		t.Fatalf("%q is not an id", after)
	}
	return base64.RawURLEncoding.EncodeToString(u.Bytes[:])
}

func sameStatus(a, b status) bool {
	return a.ID == b.ID && a.Version == b.Version && a.State == b.State && slices.Equal(a.Documents, b.Documents)
}

// Documents by id: those found in the order asked for, and the ids that
// name none.
func TestGetDocuments(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, "/mcp", nil)
	gone := missing()
	got := call[documents](t, cs, "get_documents", args{"document_ids": []string{o.ta, gone, o.dw, o.dp}})
	ids := func(ds []document) []string {
		var ids []string
		for _, d := range ds {
			ids = append(ids, d.ID)
		}
		return ids
	}
	if !slices.Equal(ids(got.Documents), []string{o.ta, o.dw, o.dp}) || !slices.Equal(got.NotFound, []string{gone}) ||
		got.Documents[1].SchemaID != o.schema["workflow"] || !jsonEqual(got.Documents[1].Content, args{"goal": "ship"}) {
		t.Fatalf("%+v", got)
	}
	if got := call[map[string]any](t, cs, "get_documents", args{"document_ids": []string{o.dp}}); !jsonEqual(got, args{
		"documents": []any{args{"id": o.dp, "schema_id": o.schema["project"], "content": args{"n": 1}}}, "not_found": []any{},
	}) {
		t.Fatalf("one document: %v", got)
	}
	twenty := make([]string, maxDocuments)
	for i := range twenty {
		twenty[i] = missing()
	}
	if got := call[map[string]any](t, cs, "get_documents", args{"document_ids": twenty}); !jsonEqual(got, args{"documents": []any{}, "not_found": twenty}) {
		t.Fatalf("twenty: %v", got)
	}
	refused(t, cs, "get_documents", args{"document_ids": append(twenty, o.dp)}, `validating "arguments": `)
	refused(t, cs, "get_documents", args{"document_ids": []string{}}, `validating "arguments": `)
	refused(t, cs, "get_documents", args{"document_ids": nil}, `validating "arguments": `)
	refused(t, cs, "get_documents", args{"document_ids": []string{o.dp, "d"}}, `BAD_ID: document is not a UUID: "d"`)
}
