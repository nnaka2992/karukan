package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// scopedSchema is the input schema of the tool scoped: four arguments it
// mirrors into headers (x-mcp-header), one of them nested, and one it
// does not.
const scopedSchema = `{"type": "object", "properties": {
	"project": {"type": "string", "x-mcp-header": "Project"},
	"limit": {"type": "integer", "x-mcp-header": "Limit"},
	"dry": {"type": "boolean", "x-mcp-header": "Dry"},
	"scope": {"type": "object", "properties": {"region": {"type": "string", "x-mcp-header": "Region"}}},
	"note": {"type": "string"}}}`

// scopedArguments are arguments of scoped, and the headers they make.
var (
	scopedArguments = map[string]any{
		"project": "café", "limit": json.Number("9007199254740991"), "dry": true, "scope": map[string]any{"region": "us-west1"}, "note": "x",
	}
	scopedHeaders = []string{"Mcp-Param-Dry: true", "Mcp-Param-Limit: 9007199254740991", "Mcp-Param-Project: =?base64?Y2Fmw6k=?=", "Mcp-Param-Region: us-west1"}
)

// paramStub is an MCP server as karukan's endpoint is, the SDK's in
// stateless mode, with the tool scoped. It keeps the method of each
// request it was sent, as its body names it, and its Mcp-Param headers.
type paramStub struct {
	url      string
	mu       sync.Mutex
	requests []string
}

func newParamStub(t *testing.T) *paramStub {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "stub", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "scoped", InputSchema: json.RawMessage(scopedSchema)},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "done"}}}, nil
		})
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: true})
	s := &paramStub{}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg struct{ Method string }
		_ = json.Unmarshal(body, &msg)
		var params []string
		for name, values := range r.Header {
			if strings.HasPrefix(name, "Mcp-Param-") {
				params = append(params, name+": "+values[0])
			}
		}
		slices.Sort(params)
		s.mu.Lock()
		s.requests = append(s.requests, strings.Join(append([]string{msg.Method}, params...), ", "))
		s.mu.Unlock()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(stub.Close)
	s.url = stub.URL + "/mcp"
	return s
}

// take is what the requests said since the last take.
func (s *paramStub) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.requests
	s.requests = nil
	return r
}

// A client of 2026-07-28 calls a tool whose arguments are mirrored into
// headers (x-mcp-header): the relay sends the headers, encoded, which the
// server checks, whether it learned the tool from the client's tools/list
// or, not having seen it listed, asked the server itself first. A client
// of an earlier version sends none, as its version has none.
func TestArgumentsAreMirroredIntoHeaders(t *testing.T) {
	t.Parallel()
	s := newParamStub(t)
	call := strings.Join(append([]string{"tools/call"}, scopedHeaders...), ", ")
	for _, c := range []struct {
		version string
		list    bool
		want    []string
	}{
		{modern, true, []string{"server/discover", "tools/list", call}},
		{modern, false, []string{"server/discover", "tools/list", call}},
		{"2025-11-25", false, []string{"initialize", "notifications/initialized", "tools/call"}},
	} {
		cs := start(t, Config{URL: s.url}).session(t, c.version)
		if c.list && !slices.Equal(names(t, cs), []string{"scoped"}) {
			t.Fatalf("%s lists other tools", c.version)
		}
		res, err := cs.CallTool(bounded(t), &sdk.CallToolParams{Name: "scoped", Arguments: scopedArguments})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", c.version, err, res)
		}
		if got := s.take(); !sameRequests(got, c.want) {
			t.Fatalf("%s: the server saw %q, want %q", c.version, got, c.want)
		}
	}
}

// sameRequests says whether the server saw the requests want, in their
// order but for a notification: the relay sends each message in a goroutine
// of its own, so a notification, which has no answer to wait for, can
// reach the server before or after the request the client sends next.
func sameRequests(got, want []string) bool {
	requests := func(r []string) []string {
		return slices.DeleteFunc(slices.Clone(r), func(s string) bool { return strings.HasPrefix(s, "notifications/") })
	}
	return slices.Equal(requests(got), requests(want)) && slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

// toolsServer is a server whose tools/list answers pages (its result for
// each cursor: "" for the first), and whose tools/call answers with the
// Mcp-Param headers it was sent.
func toolsServer(t *testing.T, pages map[string]string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg struct {
			ID     json.RawMessage
			Method string
			Params struct{ Cursor string }
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &msg)
		w.Header().Set("Content-Type", "application/json")
		if msg.Method == "tools/list" {
			_, _ = fmt.Fprintf(w, `{"jsonrpc": "2.0", "id": %s, %s}`, msg.ID, pages[msg.Params.Cursor])
			return
		}
		var params []string
		for name := range r.Header {
			if strings.HasPrefix(name, "Mcp-Param-") {
				params = append(params, name+"="+r.Header.Get(name))
			}
		}
		slices.Sort(params)
		_, _ = fmt.Fprintf(w, `{"jsonrpc": "2.0", "id": %s, "result": {"params": %q}}`, msg.ID, strings.Join(params, " "))
	}))
	t.Cleanup(server.Close)
	return server
}

// callScoped calls the tool name with arguments as a client of 2026-07-28,
// and returns the Mcp-Param headers the server was sent.
func callScoped(t *testing.T, c *conn, name, arguments string) string {
	t.Helper()
	got := c.ask(t, `{"jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": {"name": "`+name+`", "arguments": `+arguments+`, `+meta+`}}`)
	result, _ := got["result"].(map[string]any)
	params, ok := result["params"].(string)
	if !ok {
		t.Fatalf("%s %s: %v", name, arguments, got)
	}
	return params
}

// The relay reads the tools from every page of tools/list, and mirrors each
// argument by the value at its path, of whatever type the schema says: a
// string as itself or in Base64, a boolean, an integer in decimal however
// written; none for a value that is missing, null, an object, or a number
// that is not an integer JavaScript holds. The server checks the value.
func TestTheValuesOfMirroredArguments(t *testing.T) {
	t.Parallel()
	tool := func(name, schema string) string { return `{"name": "` + name + `", "inputSchema": ` + schema + `}` }
	pages := map[string]string{
		"":     `"result": {"tools": [` + tool("plain", `{"type": "object"}`) + `], "nextCursor": "2"}`,
		"2":    `"result": {"tools": [` + tool("scoped", scopedSchema) + `], "nextCursor": "last"}`,
		"last": `"result": {"tools": []}`,
	}
	c := start(t, Config{URL: toolsServer(t, pages).URL + "/mcp"})
	for _, v := range []struct{ arguments, want string }{
		{`{"project": "p-1", "limit": 4.2e1, "dry": false, "scope": {"region": " eu "}}`,
			"Mcp-Param-Dry=false Mcp-Param-Limit=42 Mcp-Param-Project=p-1 Mcp-Param-Region==?base64?IGV1IA==?="},
		{`{"project": null, "limit": 9007199254740992, "dry": "yes", "scope": "eu"}`, "Mcp-Param-Dry=yes"},
		{`{"limit": -7, "dry": true, "scope": {"region": null}}`, "Mcp-Param-Dry=true Mcp-Param-Limit=-7"},
		{`{"limit": 0.5, "project": {"a": 1}}`, ""},
		{`"not an object"`, ""},
	} {
		if got := callScoped(t, c, "scoped", v.arguments); got != v.want {
			t.Errorf("%s: %q, want %q", v.arguments, got, v.want)
		}
	}
	if got := callScoped(t, c, "plain", `{"project": "p"}`); got != "" {
		t.Fatalf("plain: %q", got)
	}
}

// When the server's tools cannot be listed, a call of a tool the relay has
// not seen goes without headers, and the failure is logged: tools/list
// refused, not answered, answered for another request, or answered on more
// than maxPages pages. Listed without the tool, the call goes without too.
func TestACallWhenToolsCannotBeListed(t *testing.T) {
	t.Parallel()
	pages := func(pages map[string]string) *httptest.Server { return toolsServer(t, pages) }
	endless := map[string]string{"": `"result": {"tools": [], "nextCursor": "more"}`, "more": `"result": {"tools": [], "nextCursor": "more"}`}
	for _, c := range []struct {
		server *httptest.Server
		want   string
	}{
		{pages(map[string]string{"": `"error": {"code": -32603, "message": "down"}`}), `the server refused tools/list: {\"code\":-32603,\"message\":\"down\"}`},
		{pages(endless), "the server listed tools on more than 100 pages"},
		{listing(t, http.StatusAccepted, "", ""), "HTTP 202 Accepted, with neither JSON nor an event stream"},
		{listing(t, http.StatusOK, "application/json", `{"jsonrpc": "2.0", "id": "other", "result": {"tools": []}}`), "the server did not answer tools/list"},
	} {
		r := start(t, Config{URL: c.server.URL + "/mcp"})
		if got := callScoped(t, r, "scoped", `{"project": "p"}`); got != "" || !strings.Contains(r.log.String(), c.want) ||
			!strings.Contains(r.log.String(), "cannot list the tools, to mirror the arguments of a call") {
			t.Fatalf("%q, logged %s", got, r.log)
		}
	}
	r := start(t, Config{URL: pages(map[string]string{"": `"result": {"tools": []}, "extra": 1`}).URL + "/mcp"})
	if got := callScoped(t, r, "scoped", `{"project": "p"}`); got != "" || strings.Contains(r.log.String(), "cannot list") {
		t.Fatalf("%q, logged %s", got, r.log)
	}
}

// listing is a server that answers tools/list with status, media and body,
// and tools/call with no Mcp-Param header.
func listing(t *testing.T, status int, media, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "tools/list" {
			with(status, media, body)(w, r)
			return
		}
		with(http.StatusOK, "application/json", `{"jsonrpc": "2.0", "id": 9, "result": {"params": ""}}`)(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

// A tools/list result of 2026-07-28 reaches the client without the tools
// whose annotations break the rules, each logged; as it came when none
// does, and in a conversation of an earlier version, which has no
// annotations.
func TestInvalidToolsAreLeftOut(t *testing.T) {
	t.Parallel()
	valid := `{"name": "valid", "inputSchema": {"type": "object", "properties": {"a": {"type": "string", "x-mcp-header": "A"}}}}`
	invalid := `{"name": "invalid", "inputSchema": {"type": "object", "properties": {"a": {"type": "number", "x-mcp-header": "A"}}}}`
	list := `{"jsonrpc":"2.0","id":1,"result":{"tools":[` + valid + `,` + invalid + `],"nextCursor":"c"}}`
	compacted := func(s string) string {
		var b bytes.Buffer
		_ = json.Compact(&b, []byte(s))
		return b.String()
	}
	for _, c := range []struct{ answer, request, want string }{
		// The result's members, rewritten, come in the order of their names.
		{list, `{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {` + meta + `}}`,
			`{"id":1,"jsonrpc":"2.0","result":{"nextCursor":"c","tools":[` + compacted(valid) + `]}}`},
		{`{"jsonrpc": "2.0", "id": 1, "result": {"tools": [` + valid + `]}}`, `{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {` + meta + `}}`,
			`{"jsonrpc":"2.0","id":1,"result":{"tools":[` + compacted(valid) + `]}}`},
		{list, `{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}`, compacted(list)},
		{`{"jsonrpc": "2.0", "id": 1, "error": {"code": 1, "message": "no"}}`, `{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {` + meta + `}}`,
			`{"jsonrpc":"2.0","id":1,"error":{"code":1,"message":"no"}}`},
	} {
		r := answering(t, with(http.StatusOK, "application/json", c.answer))
		r.send(t, c.request)
		if got := r.readLine(t); got != c.want+"\n" {
			t.Fatalf("relayed %s, want %s", got, c.want)
		}
	}
	r := answering(t, with(http.StatusOK, "application/json", list))
	r.send(t, `{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {`+meta+`}}`)
	r.readLine(t)
	if !strings.Contains(r.log.String(), `msg="a tool the server listed is invalid, and left out" tool=invalid error="x-mcp-header \"A\" is on a property of type \"number\", not integer, string or boolean"`) {
		t.Fatalf("logged %s", r.log)
	}
}

// The annotations of a schema, and the ones that make it invalid: off a
// chain of properties from the root, on a type that is not integer, string
// or boolean, not a header name, or a name twice, in any case.
func TestToolBindings(t *testing.T) {
	for _, c := range []struct{ schema, want, err string }{
		{`{"type": "object", "properties": {"b": {"type": "integer", "x-mcp-header": "B-1"}, "a": {"type": "object", "properties": {` +
			`"c": {"type": "boolean", "x-mcp-header": "C"}}}}}`, "a.c:C b:B-1", ""},
		{`true`, "", ""},
		{`{"type": "object", "properties": {"x-mcp-header": {"type": "string"}}, "default": {"x-mcp-header": "D"}}`, "", ""},
		{`{"type": "object", "x-mcp-header": "Root"}`, "", `x-mcp-header "Root" is not on a property reached through properties alone`},
		{`{"type": "object", "properties": {"a": {"type": "array", "items": {"type": "string", "x-mcp-header": "I"}}}}`, "",
			`x-mcp-header "I" is not on a property reached through properties alone`},
		{`{"type": "object", "properties": {"a": {"anyOf": [{"type": "string", "x-mcp-header": "O"}]}}}`, "",
			`x-mcp-header "O" is not on a property reached through properties alone`},
		{`{"type": "object", "$defs": {"d": {"type": "object", "properties": {"a": {"type": "string", "x-mcp-header": "D"}}}}}`, "",
			`x-mcp-header "D" is not on a property reached through properties alone`},
		{`{"type": "object", "properties": {"a": {"type": "string", "x-mcp-header": "A"}, "b": {"type": "string", "x-mcp-header": "a"}}}`, "",
			`x-mcp-header "a" is on two properties`},
		{`{"type": "object", "properties": {"a": {"type": ["string", "null"], "x-mcp-header": "A"}}}`, "",
			`x-mcp-header "A" is on a property of type ["string", "null"], not integer, string or boolean`},
		{`{"type": "object", "properties": {"a": {"x-mcp-header": "A"}}}`, "", `x-mcp-header "A" is on a property of type none, not integer, string or boolean`},
		{`{"type": "object", "properties": {"a": {"type": "string", "x-mcp-header": "A B"}}}`, "", `x-mcp-header "A B" is not a header name`},
		{`{"type": "object", "properties": {"a": {"type": "string", "x-mcp-header": ""}}}`, "", `x-mcp-header "" is not a header name`},
		{`{"type": "object", "properties": {"a": {"type": "string", "x-mcp-header": 1}}}`, "", `x-mcp-header 1 is not a header name`},
	} {
		bindings, err := toolBindings(json.RawMessage(c.schema))
		var got []string
		for _, b := range bindings {
			got = append(got, strings.Join(b.path, ".")+":"+b.header)
		}
		if strings.Join(got, " ") != c.want || (err == nil) != (c.err == "") || (err != nil && err.Error() != c.err) {
			t.Errorf("toolBindings(%s) = %q, %v; want %q, %q", c.schema, got, err, c.want, c.err)
		}
	}
}

// A header name is a token of RFC 9110: letters, digits and !#$%&'*+-.^_`|~.
func TestIsToken(t *testing.T) {
	for s, want := range map[string]bool{
		"09AZaz": true, "!#$%&'*+-.^_`|~": true, "": false, "/": false, ":": false, "@": false, "[": false, "{": false, " ": false, "é": false,
	} {
		if isToken(s) != want {
			t.Errorf("isToken(%q) = %v", s, !want)
		}
	}
}
