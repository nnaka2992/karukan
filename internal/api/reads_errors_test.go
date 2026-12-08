package api

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nnaka2992/karukan/internal/id"
)

// readPaths are a path of every read in o, the lists' last.
func (o *readOffice) readPaths() []string {
	w, v := "/workflows/"+o.w.String(), "/versions/"+o.v2.String()
	return []string{o.projectPath(), o.projectPath() + "/wip", "/wip", o.taskPath(o.b), "/documents/" + o.da.String(),
		"/content-schemas/" + o.schema["task"].String(), w, w + v,
		o.projectPath() + "/ready-tasks", o.projectPath() + "/tasks", o.taskPath(o.b) + "/statuses", o.taskPath(o.b) + "/waits",
		o.taskPath(o.b) + "/dependency-changes", o.taskPath(o.b) + "/documents"}
}

// readLists are the lists' paths of readPaths.
const readLists = 6

func TestReadsCheckTheirPathsAndQueries(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newReadOffice(t, e)
	refused := func(path, code string) {
		t.Helper()
		do(t, e.server, http.MethodGet, path, "", nil).refused(t, 400, "invalid-request", code)
	}
	p, b := o.projectPath(), o.taskPath(o.b)
	for _, path := range []string{"/projects/p1", "/projects/p1/ready-tasks", "/projects/p1/wip", "/projects/p1/tasks",
		"/projects/p1/tasks/" + o.b.String(), p + "/tasks/t1", "/projects/p1/tasks/" + o.b.String() + "/waits",
		p + "/tasks/t1/statuses", p + "/tasks/t1/waits", p + "/tasks/t1/dependency-changes", p + "/tasks/t1/documents",
		"/documents/d1", "/content-schemas/s1", "/workflows/w1", "/workflows/w1/versions/" + o.v1.String(),
		"/workflows/" + o.w.String() + "/versions/v1", p + "/tasks?state=todo"} {
		refused(path, "BAD_ID")
	}
	for _, path := range o.readPaths()[:len(o.readPaths())-readLists] {
		refused(path+"?page_size=1", "BAD_QUERY")
	}
	for _, path := range o.readPaths()[len(o.readPaths())-readLists:] {
		refused(path+"?page_size=1&page_size=2", "BAD_QUERY")
		refused(path+"?page_size=1;page_token=", "BAD_QUERY")
		refused(path+"?page_size=%zz", "BAD_QUERY")
		refused(path+"?pageSize=1", "BAD_QUERY")
		for _, size := range []string{"0", "-1", "+5", "1.5", "ten", "18446744073709551616"} {
			refused(path+"?page_size="+size, "BAD_PAGE_SIZE")
		}
		token := id.V7(time.Now()).Bytes
		// Not base64url; 15 and 17 bytes; padded; bits set past the 16
		// bytes (the last character's low 4 bits).
		for _, bad := range []string{"!!", base64.RawURLEncoding.EncodeToString(token[:15]), base64.RawURLEncoding.EncodeToString(append(token[:], 1)),
			base64.URLEncoding.EncodeToString(token[:]), base64.RawURLEncoding.EncodeToString(token[:])[:21] + "B"} {
			refused(path+"?page_token="+bad, "BAD_PAGE_TOKEN")
		}
	}
	// Only the list of a project's tasks takes state.
	for _, path := range []string{p + "/ready-tasks", b, b + "/statuses", b + "/waits", b + "/dependency-changes", b + "/documents"} {
		refused(path+"?state="+o.todo.String(), "BAD_QUERY")
	}
}

func TestReadsOfRecordsThatAreNotThereAre404s(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newReadOffice(t, e)
	other := func() string { return id.V7(time.Now()).String() }
	missing := func(path, code string) {
		t.Helper()
		do(t, e.server, http.MethodGet, path, "", nil).refused(t, 404, "not-found", code)
	}
	nowhere, q := "/projects/"+other(), "/projects/"+o.q.String()
	for _, path := range []string{nowhere, nowhere + "/ready-tasks", nowhere + "/wip", nowhere + "/tasks", nowhere + "/tasks/" + o.b.String()} {
		missing(path, "PROJECT_NOT_FOUND")
	}
	for _, list := range []string{"", "/statuses", "/waits", "/dependency-changes", "/documents"} {
		missing(nowhere+"/tasks/"+o.b.String()+list, "PROJECT_NOT_FOUND")
		// b is p's, not q's.
		missing(q+"/tasks/"+o.b.String()+list, "TASK_NOT_FOUND")
		missing(o.projectPath()+"/tasks/"+other()+list, "TASK_NOT_FOUND")
	}
	missing("/documents/"+other(), "DOCUMENT_NOT_FOUND")
	missing("/documents/"+o.p.String(), "DOCUMENT_NOT_FOUND")
	missing("/content-schemas/"+other(), "SCHEMA_NOT_FOUND")
	missing("/workflows/"+other(), "WORKFLOW_NOT_FOUND")
	missing("/workflows/"+other()+"/versions/"+o.v1.String(), "WORKFLOW_NOT_FOUND")
	missing("/workflows/"+o.w.String()+"/versions/"+other(), "VERSION_NOT_FOUND")
	// A version of another workflow.
	sc := o.sc
	other2 := sc.workflow()
	state := sc.states(1)
	v := sc.version(other2, readSceneVersion{states: state, initial: state[0], finished: state})
	sc.commit()
	missing("/workflows/"+o.w.String()+"/versions/"+v.String(), "VERSION_NOT_FOUND")
	missing("/workflows/"+other2.String()+"/versions/"+o.v1.String(), "VERSION_NOT_FOUND")
	o.sc.want("/workflows/"+other2.String()+"/versions/"+v.String(), readJSON{"id": v, "workflow": other2, "initial_state": state[0],
		"states": []readJSON{{"id": state[0], "name": "s0"}}, "transitions": []any{}, "conditions": []any{},
		"blocked_states": readIDs(), "finished_states": readIDs(state[0]), "wip_states": readIDs(),
		"max_depth": nil, "sibling_only_dependencies": false, "documents": readIDs()})
}

// A read's path takes GET (and HEAD, as every GET route does), and no
// other method.
func TestReadsTakeOnlyGET(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newReadOffice(t, e)
	for _, path := range o.readPaths() {
		r := do(t, e.server, http.MethodPost, path, newKey(), strings.NewReader(`{}`))
		r.refused(t, 405, "method-not-allowed", "METHOD_NOT_ALLOWED")
		if r.allow != "GET, HEAD" {
			t.Fatalf("POST %s: Allow %q", path, r.allow)
		}
		if r := do(t, e.server, http.MethodHead, path, "", nil); r.status != http.StatusOK {
			t.Fatalf("HEAD %s = %d %s", path, r.status, r.body)
		}
	}
}
