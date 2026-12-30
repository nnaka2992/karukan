package mcp

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nnaka2992/karukan/internal/api"
)

// The tools, in the order a client is given them: by name, as the SDK
// lists a server's tools. /mcp has them all, /mcp/readonly the reads.
var (
	toolNames = []string{
		"apply_changes", "archive_project", "attach_workflow_documents", "create_project", "create_workflow",
		"get_content_schema", "get_documents", "get_global_wip", "get_project", "get_task", "get_workflow", "list_task_records",
		"register_content_schema", "register_workflow_version", "search", "set_wip_limit", "unarchive_project",
	}
	readNames = []string{
		"get_content_schema", "get_documents", "get_global_wip", "get_project", "get_task", "get_workflow", "list_task_records", "search",
	}
)

// /mcp lists every tool and /mcp/readonly the reads, in a fixed order, each
// with a title, its four annotations, a description and both schemas. The
// server tells its name, its instructions (on writes too, at /mcp), and
// that it has tools, whose list does not change: no notifications, so no
// subscription.
func TestTheTools(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, c := range []struct {
		path, instructions string
		names              []string
	}{
		{fullPath, instructions + writeInstructions, toolNames},
		{readOnlyPath, instructions, readNames},
	} {
		cs := e.session(t, c.path, nil)
		isKarukan(t, cs, c.instructions)
		list, err := cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range list.Tools {
			names = append(names, tool.Name)
			isTool(t, tool, slices.Contains(readNames, tool.Name))
		}
		if !slices.Equal(names, c.names) || list.NextCursor != "" {
			t.Fatalf("%s lists %v", c.path, names)
		}
	}
}

// isKarukan checks what the server told cs: the protocol of 2026-07-28,
// its name and instructions, and only tools, with no notifications of
// their list.
func isKarukan(t *testing.T, cs *sdk.ClientSession, instructions string) {
	t.Helper()
	init := cs.InitializeResult()
	if init.ProtocolVersion != "2026-07-28" || init.ServerInfo.Name != "karukan" || init.ServerInfo.Version != serverVersion ||
		init.Instructions != instructions || string(mustMarshal(init.Capabilities)) != `{"tools":{}}` {
		t.Fatalf("%+v %s", init, mustMarshal(init.Capabilities))
	}
}

// isTool checks that tool is described as a read, or as a write: a title,
// a description, both schemas, and the four annotations of a tool that
// reaches karukan alone, changes nothing it wrote, and answers a call made
// again (a write's, with its key) as it did the first.
func isTool(t *testing.T, tool *sdk.Tool, read bool) {
	t.Helper()
	a := tool.Annotations
	if tool.Title == "" || tool.Description == "" || tool.InputSchema == nil || tool.OutputSchema == nil || a == nil {
		t.Fatalf("%s: %+v", tool.Name, tool)
	}
	if a.Title != tool.Title || a.ReadOnlyHint != read || a.DestructiveHint == nil || *a.DestructiveHint || !a.IdempotentHint ||
		a.OpenWorldHint == nil || *a.OpenWorldHint {
		t.Fatalf("%s: %+v", tool.Name, a)
	}
}

// /mcp/readonly has no tool that writes: a call of one is an error, and
// the API is not sent it.
func TestReadOnlyHasNoWrites(t *testing.T) {
	t.Parallel()
	api := &sink{}
	server := httptest.NewServer(Mount(api))
	t.Cleanup(server.Close)
	cs := connect(t, server.URL+readOnlyPath, nil)
	for _, name := range toolNames {
		if slices.Contains(readNames, name) {
			continue
		}
		_, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args{keyArgument: "k", "max_wip": 1}})
		if err == nil || !strings.Contains(err.Error(), `unknown tool "`+name+`"`) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if sent := api.sent(); len(sent) != 0 {
		t.Fatalf("the API was sent %v", sent)
	}
}

// A client of 2025-11-25 begins with initialize, and its calls are
// answered as before, on the same endpoint.
func TestALegacyClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cs := e.session(t, fullPath, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if v := cs.InitializeResult().ProtocolVersion; v != "2025-11-25" {
		t.Fatalf("protocol %s", v)
	}
	if got := call[map[string]any](t, cs, "get_global_wip", args{}); !jsonEqual(got, args{"count": 0, "limit": nil}) {
		t.Fatalf("%v", got)
	}
	refused(t, cs, "get_project", args{"project_id": missing()}, "PROJECT_NOT_FOUND: ")
}

// /mcp/readonly's tools read the API through readOnly as /mcp's do, its
// problems too.
func TestReadOnlyReads(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, readOnlyPath, nil)
	if got := call[task](t, cs, "get_task", args{"project_id": o.p, "task_id": o.e}); got.State != (state{o.todo, "backlog"}) {
		t.Fatalf("%+v", got)
	}
	if got := call[map[string]any](t, cs, "get_global_wip", args{}); !jsonEqual(got, args{"count": 1, "limit": nil}) {
		t.Fatalf("%v", got)
	}
	refused(t, cs, "search", args{"kind": "tasks", "project_id": o.p, "page_token": "!"}, `BAD_PAGE_TOKEN: page_token "!"`)
}

// post sends body to path with the headers of an MCP client, and more, and
// returns the status of the answer.
func (e *env) post(t *testing.T, path string, body []byte, header map[string]string) int {
	t.Helper()
	status, _ := e.exchange(t, path, body, header)
	return status
}

// exchange sends body to path as post does, and returns the answer's
// status and body.
func (e *env) exchange(t *testing.T, path string, body []byte, header map[string]string) (int, []byte) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.url+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	if host := r.Header.Get("Host"); host != "" {
		r.Host = host
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, answer
}

const toolsList = `{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}`

// A request with an Origin header, which a browser sends, is refused on
// each endpoint, whatever its origin: another, the server's own, or a name
// that DNS rebinding points at the server, as Host and Origin both. A
// request without one is answered, and so is one with any Host: a proxy
// on the same host may forward to the loopback listener with its own.
func TestARequestWithAnOriginIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, path := range []string{fullPath, readOnlyPath} {
		for _, c := range []struct {
			header map[string]string
			want   int
		}{
			{map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
			{map[string]string{"Origin": e.url}, http.StatusForbidden},
			{map[string]string{"Origin": "http://evil.example:8080", "Host": "evil.example:8080"}, http.StatusForbidden},
			{map[string]string{"Origin": "null"}, http.StatusForbidden},
			{map[string]string{"Origin": ""}, http.StatusForbidden},
			{nil, http.StatusOK},
			{map[string]string{"Host": "karukan.example"}, http.StatusOK},
		} {
			if got := e.post(t, path, []byte(toolsList), c.header); got != c.want {
				t.Fatalf("%s %v: %d, want %d", path, c.header, got, c.want)
			}
		}
	}
}

// A request's body is at most maxBody bytes: one more is a 413.
func TestTheBodyIsBounded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	padded := func(n int) []byte { return append([]byte(toolsList), bytes.Repeat([]byte(" "), n-len(toolsList))...) }
	if got := e.post(t, fullPath, padded(maxBody), nil); got != http.StatusOK {
		t.Fatalf("%d bytes: %d", maxBody, got)
	}
	if got := e.post(t, fullPath, padded(maxBody+1), nil); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d bytes: %d", maxBody+1, got)
	}
	// A call whose arguments are as large as a request of the API may be,
	// with a client's _meta, is read: the tool refuses the arguments, not
	// the transport the body.
	large := `{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "get_global_wip", "arguments": {"x": "` +
		strings.Repeat("x", api.MaxBody) + `"}, "_meta": {"progressToken": "` + strings.Repeat("p", 1000) + `"}}}`
	if got := e.post(t, fullPath, []byte(large), nil); got != http.StatusOK {
		t.Fatalf("a call of %d bytes: %d", len(large), got)
	}
}

// Every path but the endpoints' goes to the API as it came.
func TestMountServesTheAPI(t *testing.T) {
	t.Parallel()
	var got []string
	h := Mount(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI())
		w.WriteHeader(http.StatusTeapot)
	}))
	targets := []string{"/wip", "/mcp/", "/mcp/readonly/", "/mcp/x", "/MCP", "/projects/a/../b?page_size=1"}
	for _, target := range targets {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, target, strings.NewReader(toolsList)))
		if w.Code != http.StatusTeapot || got[len(got)-1] != "POST "+target {
			t.Fatalf("%s: %d %v", target, w.Code, got)
		}
	}
	for _, path := range []string{fullPath, readOnlyPath} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		// The SDK's stateless server takes only POST.
		if w.Code != http.StatusMethodNotAllowed || len(got) != len(targets) {
			t.Fatalf("GET %s: %d %v", path, w.Code, got)
		}
	}
}

// sink is an API that answers every request with a 201, keeping its
// method. The MCP server's handlers send it requests from their own
// goroutines.
type sink struct {
	mu      sync.Mutex
	methods []string
}

func (s *sink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.methods = append(s.methods, r.Method)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(`{"id": "x"}`))
}

// sent are the methods of the requests s was sent.
func (s *sink) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.methods)
}

// readOnly refuses every method but GET, as a problem, before the API sees
// the request.
func TestReadOnlyRefusesWrites(t *testing.T) {
	t.Parallel()
	api := &sink{}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead} {
		w := httptest.NewRecorder()
		readOnly(api).ServeHTTP(w, httptest.NewRequest(method, "/projects", strings.NewReader(`{}`)))
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET" || w.Header().Get("Content-Type") != "application/problem+json" ||
			!strings.Contains(w.Body.String(), `"code":"METHOD_NOT_ALLOWED"`) || len(api.sent()) != 0 {
			t.Fatalf("%s: %d %v %s %v", method, w.Code, w.Header(), w.Body, api.sent())
		}
	}
	w := httptest.NewRecorder()
	readOnly(api).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/wip", nil))
	if w.Code != http.StatusCreated || !slices.Equal(api.sent(), []string{"GET"}) {
		t.Fatalf("GET: %d %v", w.Code, api.sent())
	}
}

// writer is a tool that writes: it posts a project, and gives the status
// of the answer.
func writer(server *sdk.Server, c caller) {
	sdk.AddTool(server, &sdk.Tool{Name: "create_project"}, func(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, map[string]any, error) {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/projects", strings.NewReader(`{}`))
		w := &recorder{header: http.Header{}, status: http.StatusOK}
		c.api.ServeHTTP(w, r)
		return nil, map[string]any{"status": w.status}, nil
	})
}

// /mcp/readonly's calls reach the API through readOnly: a tool there that
// writes cannot, while the same tool at /mcp can.
func TestReadOnlyServesTheReadOnlyEndpoint(t *testing.T) {
	t.Parallel()
	api := &sink{}
	server := httptest.NewServer(mount(api, []tool{writer}, []tool{writer}))
	t.Cleanup(server.Close)
	for _, c := range []struct {
		path string
		want float64
	}{{fullPath, http.StatusCreated}, {readOnlyPath, http.StatusMethodNotAllowed}} {
		cs := connect(t, server.URL+c.path, nil)
		if got := call[map[string]any](t, cs, "create_project", args{}); got["status"] != c.want {
			t.Fatalf("%s: %v", c.path, got)
		}
	}
	if !slices.Equal(api.sent(), []string{"POST"}) {
		t.Fatalf("the API was sent %v", api.sent())
	}
}
