package mcp

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
)

// stub is an API that answers each request, by its path and query, with
// its answer, and any other with a 503: a problem without a code.
type stub map[string]func(http.ResponseWriter, *http.Request)

func (s stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if answer, ok := s[r.URL.RequestURI()]; ok {
		answer(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"type": "/problems/unavailable", "title": "The service is unavailable for now", "status": 503, "detail": "the read failed for now; send it again"}`))
}

// ok is a 200 of body, which a handler writes without WriteHeader.
func ok(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

// unavailable is the text of the stub's 503.
const unavailable = "The service is unavailable for now: the read failed for now; send it again"

const (
	stubTask    = `{"id": "t", "workflow": "w", "status": "s", "version": "v", "state": "x", "parent": null, "children": [], "dependencies": [], "dependents": [], "open_waits": [], "documents": []}`
	stubFound   = `{"tasks": [{"id": "t", "workflow": "w", "version": "v", "state": "x", "parent": null, "has_open_wait": false, "documents": []}]}`
	stubVersion = `{"id": "v", "workflow": "w", "initial_state": "x", "states": [{"id": "x", "name": "todo"}], "transitions": [], "conditions": [], "blocked_states": [], "finished_states": [], "wip_states": [], "max_depth": null, "sibling_only_dependencies": false, "documents": []}`
)

// A read that the API fails part of the way fails whole: the tool's error
// is the problem, a 503's title and detail, as it has no code.
func TestAFailedReadFailsTheCall(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	project, task := projectArgs{ProjectID: "p"}, taskArgs{ProjectID: "p", TaskID: "t"}
	statuses := recordsArgs{ProjectID: "p", TaskID: "t", Kind: "statuses"}
	for _, c := range []struct {
		name string
		api  stub
		call func(caller) error
	}{
		{"a project's WIP", stub{"/projects/p": ok(`{"id": "p", "documents": []}`)}, func(c caller) error {
			_, err := c.getProject(ctx, project)
			return err
		}},
		{"a task's version", stub{"/projects/p/tasks/t": ok(stubTask)}, func(c caller) error {
			_, err := c.getTask(ctx, task)
			return err
		}},
		{"a search", stub{}, func(c caller) error {
			_, err := c.search(ctx, json.RawMessage(`{"kind": "tasks", "project_id": "p"}`), searchOwn.resolved())
			return err
		}},
		{"a found task's version", stub{"/projects/p/tasks/search": ok(stubFound)}, func(c caller) error {
			_, err := c.search(ctx, json.RawMessage(`{"kind": "tasks", "project_id": "p"}`), searchOwn.resolved())
			return err
		}},
		{"the task of status rows", stub{"/projects/p/tasks/t/statuses": ok(`{"statuses": [{"id": "s", "version": "v", "state": "x", "documents": []}]}`)},
			func(c caller) error {
				_, err := c.listTaskRecords(ctx, statuses)
				return err
			}},
		{"a status row's version", stub{"/projects/p/tasks/t/statuses": ok(`{"statuses": [{"id": "s", "version": "v", "state": "x", "documents": []}]}`),
			"/projects/p/tasks/t": ok(stubTask)}, func(c caller) error {
			_, err := c.listTaskRecords(ctx, statuses)
			return err
		}},
		{"a document", stub{"/documents/d": ok(`{"id": "d", "schema_id": "s", "content": {}}`)}, func(c caller) error {
			_, err := c.getDocuments(ctx, documentsArgs{DocumentIDs: []string{"d", "e"}})
			return err
		}},
	} {
		err := c.call(caller{api: c.api})
		if p, isP := errors.AsType[*problemError](err); !isP || p.Code != "" || err.Error() != unavailable {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	// With every read answered, the same calls succeed.
	all := stub{
		"/projects/p/tasks/search": ok(stubFound), "/projects/p/tasks/t": ok(stubTask), "/workflows/w/versions/v": ok(stubVersion),
		"/projects/p/tasks/t/statuses": ok(`{"statuses": [{"id": "s", "version": "v", "state": "x", "documents": []}]}`),
	}
	c := caller{api: all}
	answer, err := c.search(ctx, json.RawMessage(`{"kind": "tasks", "project_id": "p"}`), searchOwn.resolved())
	var found tasks
	if err == nil {
		err = json.Unmarshal(answer, &found)
	}
	if err != nil || len(found.Tasks) != 1 || found.Tasks[0].State != (state{"x", "todo"}) {
		t.Fatalf("%s %v", answer, err)
	}
	rows, err := c.listTaskRecords(ctx, statuses)
	if err != nil || len(rows.Statuses) != 1 || rows.Statuses[0].State != (state{"x", "todo"}) {
		t.Fatalf("%+v %v", rows, err)
	}
}

// An answer that is neither JSON nor a problem fails the call, naming
// what was asked and what came.
func TestAnAnswerThatIsNoneFailsTheCall(t *testing.T) {
	t.Parallel()
	c := caller{api: stub{
		"/wip": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		},
	}}
	if _, err := c.getGlobalWIP(t.Context(), noArgs{}); err == nil || err.Error() != "karukan answered GET /wip with 307 Temporary Redirect" {
		t.Fatalf("%v", err)
	}
	c = caller{api: stub{"/wip": ok(`{"count": 2, "limit": 3}`)}}
	if got, err := c.getGlobalWIP(t.Context(), noArgs{}); err != nil || got.Count != 2 || *got.Limit != 3 {
		t.Fatalf("%+v %v", got, err)
	}
}

// A search without page_size, or with a null one, asks the API for a page
// of searchPageSize records, and one with it for as many as it says.
func TestASearchAsksForItsPageSize(t *testing.T) {
	t.Parallel()
	var sizes []string
	c := caller{api: stub{"/projects/search": func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		sizes = append(sizes, string(body["page_size"]))
		ok(`{"projects": []}`)(w, r)
	}}}
	for _, args := range []string{`{"kind": "projects"}`, `{"kind": "projects", "page_size": null}`, `{"kind": "projects", "page_size": 3}`} {
		if _, err := c.search(t.Context(), json.RawMessage(args), searchOwn.resolved()); err != nil {
			t.Fatalf("%s: %v", args, err)
		}
	}
	if !slices.Equal(sizes, []string{"20", "20", "3"}) {
		t.Fatalf("page sizes %v, want 20, 20 and 3", sizes)
	}
}
