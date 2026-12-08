package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/nnaka2992/karukan/internal/changes"
	"github.com/nnaka2992/karukan/internal/config"
)

// The contract: api/openapi.yaml describes the API. Every request the tests
// send (do) and every response they get is checked against it: each
// response must be one the document gives for its operation, each request
// the server took (2xx) must be one the document takes, and each request the
// server refused for a check the document's schemas also make
// (documentRefuses) must be one the document refuses. So the document
// cannot describe a server other than the one the tests run.

// contract is api/openapi.yaml, loaded and checked once. The checks run
// concurrently: the validator compiles each schema it validates with anew.
type contract struct {
	doc    *openapi3.T
	router routers.Router
}

var loadContract = sync.OnceValues(func() (*contract, error) {
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile(filepath.Join("..", "..", "api", "openapi.yaml"))
	if err != nil {
		return nil, err
	}
	if err := doc.Validate(loader.Context); err != nil {
		return nil, err
	}
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		return nil, err
	}
	return &contract{doc: doc, router: router}, nil
})

func theContract(t tb) *contract {
	t.Helper()
	c, err := loadContract()
	if err != nil {
		t.Fatalf("api/openapi.yaml: %v", err)
	}
	return c
}

// documentRefuses are the codes of the 400s whose checks the document's
// schemas make too: a request the server refuses with one of them, the
// document refuses as well. The other codes come from checks a schema
// cannot make, such as unique refs, the stored records, or a name's length
// in bytes. BAD_PAGE_TOKEN is one of those: the document's pattern takes
// every 22 characters of base64url, and the server only those that decode
// to 16 bytes with no bits left over.
var documentRefuses = map[string]bool{
	"KEY_MISSING": true, "KEY_NOT_UUIDV7": true, "MISSING_FIELD": true, "BAD_ID": true, "BAD_REF": true,
	"BAD_TARGET": true, "BAD_OPERATION": true, "UNKNOWN_OPERATION": true, "BAD_RELATION": true,
	"BAD_TRANSITION": true, "BAD_CONDITION": true, "BAD_MAX_DEPTH": true, "BAD_MAX_WIP": true,
	"NO_STATES": true, "NO_OPERATIONS": true, "NO_DOCUMENTS": true, "TOO_MANY_STATES": true,
	"TOO_MANY_TRANSITIONS": true, "TOO_MANY_DOCUMENTS": true, "TOO_MANY_OPERATIONS": true,
	"BAD_PAGE_SIZE": true,
}

// refusedWith is the code of a 400 answer, or "".
func refusedWith(w *httptest.ResponseRecorder) string {
	var p struct{ Code string }
	if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &p) != nil {
		return ""
	}
	return p.Code
}

// check checks an exchange with s against the contract: r was sent with
// body (what the server read of it), and w is the answer.
func check(t tb, s *Server, r *http.Request, body []byte, w *httptest.ResponseRecorder) {
	t.Helper()
	c := theContract(t)
	req := r.Clone(r.Context())
	req.Body = io.NopCloser(bytes.NewReader(body))
	head := req.Method == http.MethodHead
	if head {
		// A GET route answers HEAD too, with the GET's status and headers.
		req.Method = http.MethodGet
	}
	route, params, err := c.router.FindRoute(req)
	switch {
	case errors.Is(err, routers.ErrPathNotFound):
		c.unrouted(t, r, w, http.StatusNotFound, "NotFound", "ROUTE_NOT_FOUND")
		return
	case errors.Is(err, routers.ErrMethodNotAllowed):
		c.unrouted(t, r, w, http.StatusMethodNotAllowed, "MethodNotAllowed", "METHOD_NOT_ALLOWED")
		return
	case err != nil:
		t.Fatalf("%s %s: no route in api/openapi.yaml: %v", r.Method, r.URL, err)
	}
	// The document's security is a client certificate in the TLS handshake,
	// or none: nothing in the request for the contract to check.
	options := &openapi3filter.Options{IncludeResponseStatus: true, ExcludeResponseBody: head,
		AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}
	in := &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route, Options: options}
	checkRequest(t, s, in, body, w)
	out := &openapi3filter.ResponseValidationInput{RequestValidationInput: in, Status: w.Code, Header: w.Header(),
		Body: io.NopCloser(bytes.NewReader(w.Body.Bytes())), Options: options}
	if err := openapi3filter.ValidateResponse(r.Context(), out); err != nil {
		t.Fatalf("%s %s %s: %d %s: not an answer api/openapi.yaml gives: %v", r.Method, r.URL, body, w.Code, w.Body, err)
	}
}

// checkRequest checks the request of in, sent with body and answered with w:
// the document takes it when the server took it, and refuses it when the
// server refused it for a check the document makes too.
func checkRequest(t tb, s *Server, in *openapi3filter.RequestValidationInput, body []byte, w *httptest.ResponseRecorder) {
	t.Helper()
	r := in.Request
	if w.Code/100 == 2 {
		if err := openapi3filter.ValidateRequest(r.Context(), in); err != nil {
			t.Fatalf("%s %s %s: the server took a request api/openapi.yaml does not: %v", r.Method, r.URL, body, err)
		}
	}
	// The document's maxItems of operations is the default limit.
	code := refusedWith(w)
	if documentRefuses[code] && (code != "TOO_MANY_OPERATIONS" || s.changes.MaxOperations == config.DefaultMaxOperations) {
		if err := openapi3filter.ValidateRequest(r.Context(), in); err == nil {
			t.Fatalf("%s %s %s: the server refused it with %s, and api/openapi.yaml takes it", r.Method, r.URL, body, code)
		}
	}
}

// unrouted checks the answer to a request no operation of the document
// takes: the status, and the component schema of its problem, with code.
func (c *contract) unrouted(t tb, r *http.Request, w *httptest.ResponseRecorder, status int, schema, code string) {
	t.Helper()
	var p any
	err := json.Unmarshal(w.Body.Bytes(), &p)
	if err == nil {
		err = c.doc.Components.Schemas[schema].Value.VisitJSON(p, openapi3.EnableJSONSchema2020())
	}
	if w.Code != status || w.Header().Get("Content-Type") != "application/problem+json" || err != nil ||
		p.(map[string]any)["code"] != code {
		t.Fatalf("%s %s, which api/openapi.yaml has no operation for: %d %s %s, want %d %s: %v",
			r.Method, r.URL, w.Code, w.Header().Get("Content-Type"), w.Body, status, code, err)
	}
}

// The document's operations are the server's routes, no more and no fewer.
func TestTheContractHasTheServersRoutes(t *testing.T) {
	t.Parallel()
	c := theContract(t)
	var documented []string
	for path, item := range c.doc.Paths.Map() {
		for method := range item.Operations() {
			documented = append(documented, method+" "+path)
		}
	}
	var served []string
	for _, r := range (&Server{}).routes() {
		served = append(served, r.pattern)
	}
	slices.Sort(documented)
	slices.Sort(served)
	if !slices.Equal(documented, served) {
		t.Fatalf("api/openapi.yaml has\n%s\nthe server has\n%s", strings.Join(documented, "\n"), strings.Join(served, "\n"))
	}
}

// Loading the document checks its examples against their schemas: an
// example the document does not describe fails it.
func TestTheContractChecksItsExamples(t *testing.T) {
	t.Parallel()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile(filepath.Join("..", "..", "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	example := doc.Paths.Value("/wip-limits").Post.RequestBody.Value.Content["application/json"].Examples["one"].Value
	example.Value = map[string]any{"max_wip": "many"}
	if err := doc.Validate(loader.Context); err == nil {
		t.Fatal("an example of the wrong shape passed")
	}
}

// The checks catch what they are for: a request or a response the document
// does not describe fails the test that exchanged it.
func TestTheContractRefusesWhatItDoesNotDescribe(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, method, path, body string
		status                   int
		answer                   string
	}{
		{"an undocumented status", http.MethodGet, "/wip", "", http.StatusTeapot, `{}`},
		{"a body of the wrong shape", http.MethodGet, "/wip", "", http.StatusOK, `{"count": "many", "limit": null}`},
		{"an undocumented member", http.MethodGet, "/wip", "", http.StatusOK, `{"count": 1, "limit": null, "max": 2}`},
		{"a code the type does not have", http.MethodGet, "/wip?x=1", "", http.StatusBadRequest,
			`{"type": "/problems/invalid-request", "title": "The request is invalid", "status": 400, "detail": "x", "code": "KEY_MISSING"}`},
		{"a request the document refuses", http.MethodPost, "/wip-limits", `{"max_wip": -1}`, http.StatusCreated,
			`{"id": "01a250f4-1e75-788d-bc07-760114e67a4d"}`},
		{"an unknown route answered as a known one", http.MethodGet, "/boards", "", http.StatusOK, `{}`},
		{"a refusal the document does not make", http.MethodPost, "/wip-limits", `{"max_wip": 1}`, http.StatusBadRequest,
			`{"type": "/problems/invalid-request", "title": "The request is invalid", "status": 400, "detail": "x", "code": "BAD_MAX_WIP"}`},
		{"a problem without its code", http.MethodDelete, "/wip", "", http.StatusMethodNotAllowed,
			`{"type": "/problems/method-not-allowed", "title": "The method is not allowed", "status": 405, "detail": "x"}`},
	} {
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		r.Header.Set("Idempotency-Key", newKey())
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		contentType := "application/json"
		if c.status >= 400 {
			contentType = "application/problem+json"
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(c.status)
		_, _ = w.WriteString(c.answer)
		f := &fails{T: t}
		func() {
			defer func() { _ = recover() }()
			check(f, &Server{changes: changes.New(config.DefaultMaxOperations)}, r, []byte(c.body), w)
		}()
		if !f.failed {
			t.Errorf("%s: the contract took %s %s %s answered %d %s", c.name, c.method, c.path, c.body, c.status, c.answer)
		}
	}
}

// attach_documents names its target by an id, or a task also by a ref: the
// server refuses another target named otherwise (BAD_ID), and so must the
// document, which do checks.
func TestATargetIsAnIDButForATask(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := e.created(t, "/projects", `{}`)["id"].(string)
	for kind, code := range map[string]string{"status": "BAD_ID", "wait": "BAD_ID", "project": "BAD_ID", "task": "UNKNOWN_REF"} {
		body := `{"documents": [{"ref": "d", "schema_id": "` + newKey() + `", "content": {}}],
			"operations": [{"op": "attach_documents", "target": {"kind": "` + kind + `", "id": "t1"}, "documents": ["d"]}]}`
		e.post(t, "/projects/"+project+"/changes", newKey(), body).refused(t, 400, "invalid-request", code)
	}
}

// The document asks a client to send Content-Type: application/json, and do
// sends it. karukan does not read it: a write without one is taken. This
// exchange bypasses do, so the contract does not check it.
func TestAWriteNeedsNoContentType(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/projects", strings.NewReader(`{}`))
	r.Header.Set("Idempotency-Key", newKey())
	w := httptest.NewRecorder()
	e.server.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("a write without Content-Type: %d %s", w.Code, w.Body)
	}
}

// fails is a test whose Fatalf records the failure and stops the check.
type fails struct {
	*testing.T
	failed bool
}

func (f *fails) Fatalf(string, ...any) {
	f.failed = true
	panic(f)
}

func (f *fails) Fatal(...any) {
	f.failed = true
	panic(f)
}
