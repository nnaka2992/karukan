package api

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A request no route takes is a problem too: 404 for a path no route has,
// 405 with Allow for a method the path's routes do not take.
func TestRequestsNoRouteTakesAreProblems(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := e.created(t, "/projects", `{}`)["id"].(string)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/nothing"},
		{http.MethodGet, "/"},
		{http.MethodPost, "/workflows/" + project + "/versions/" + project + "/x"},
		{http.MethodPost, "/workflows/"},
		{http.MethodDelete, "/projects/" + project + "/wip-limits/x"},
	} {
		r := do(t, e.server, c.method, c.path, newKey(), strings.NewReader(`{}`))
		r.refused(t, 404, "not-found", "ROUTE_NOT_FOUND")
		if r.allow != "" {
			t.Fatalf("%s %s: Allow %q", c.method, c.path, r.allow)
		}
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/workflows"},
		{http.MethodGet, "/content-schemas"},
		{http.MethodDelete, "/wip-limits"},
		{http.MethodPut, "/projects/" + project + "/wip-limits"},
		{http.MethodPatch, "/workflows/" + project + "/documents"},
		{http.MethodGet, "/workflows/" + project + "/versions"},
		{http.MethodPut, "/workflows/" + project + "/versions/" + project + "/documents"},
		{http.MethodGet, "/projects/" + project + "/changes"},
	} {
		r := do(t, e.server, c.method, c.path, newKey(), strings.NewReader(`{}`))
		r.refused(t, 405, "method-not-allowed", "METHOD_NOT_ALLOWED")
		if r.allow != "POST" || !strings.Contains(r.body, c.path+" does not take "+c.method) {
			t.Fatalf("%s %s: Allow %q, %s", c.method, c.path, r.allow, r.body)
		}
	}
	e.unchanged(t, map[string]int{"projects": 1, "requests": 1})
}

// body is a JSON object of exactly n bytes.
func body(n int) io.Reader {
	return strings.NewReader("{}" + strings.Repeat(" ", n-2))
}

// A body is at most 1 MiB: one byte more is a 413 before the key is looked
// up, and nothing is stored, the key included.
func TestABodyIsAtMostOneMiB(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if r := send(t, e.server, "/projects", newKey(), body(MaxBody)); r.status != 201 {
		t.Fatalf("a body of %d bytes: %v", MaxBody, r)
	}
	before := e.written(t)
	key := newKey()
	send(t, e.server, "/projects", key, body(MaxBody+1)).refused(t, 413, "too-large", "BODY_TOO_LARGE")
	e.unchanged(t, before)
	if r := e.post(t, "/wip-limits", key, `{"max_wip": 1}`); r.status != 201 {
		t.Fatalf("the key again: %v", r)
	}
	// The key was used with other content: the 413 comes first.
	send(t, e.server, "/wip-limits", key, body(2*MaxBody)).refused(t, 413, "too-large", "BODY_TOO_LARGE")
}
