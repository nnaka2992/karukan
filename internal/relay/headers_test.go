package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// newStub is an MCP server as karukan's endpoint is, the SDK's in stateless
// mode, with a tool, a prompt and a resource, over HTTP. It keeps what the
// requests it was sent said of themselves.
func newStub(t *testing.T) (string, *recorder) {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "stub", Version: "1"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "echo"}, func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "echo"}}}, nil, nil
	})
	server.AddPrompt(&sdk.Prompt{Name: "greet"}, func(context.Context, *sdk.GetPromptRequest) (*sdk.GetPromptResult, error) {
		return &sdk.GetPromptResult{Messages: []*sdk.PromptMessage{{Role: "user", Content: &sdk.TextContent{Text: "hello"}}}}, nil
	})
	server.AddResource(&sdk.Resource{URI: "file:///r", Name: "r"}, func(context.Context, *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{URI: "file:///r", Text: "r"}}}, nil
	})
	seen := &recorder{}
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: true})
	stub := httptest.NewServer(seen.wrap(h))
	t.Cleanup(stub.Close)
	return stub.URL + "/mcp", seen
}

// Each method the relay sends carries the headers of the client's version:
// before 2026-07-28, MCP-Protocol-Version, except on initialize, which
// chooses it; from 2026-07-28, Mcp-Method too, and Mcp-Name on the three
// methods that act on a name: a tool's, a prompt's, a resource's URI. The
// server takes every one.
func TestTheHeadersOfEachMethod(t *testing.T) {
	t.Parallel()
	url, rec := newStub(t)
	for _, version := range versions {
		cs := start(t, Config{URL: url}).session(t, version)
		if err := useEveryMethod(t, cs); err != nil {
			t.Fatalf("%s: %v", version, err)
		}
		want := sawOfEra(version, 0, []seen{{"", "tools/list", "", 0}, {"", "tools/call", "echo", 0},
			{"", "prompts/get", "greet", 0}, {"", "resources/read", "file:///r", 0}})
		if got := rec.take(); !slices.Equal(got, want) {
			t.Fatalf("%s: the server saw %+v, want %+v", version, got, want)
		}
	}
}

// useEveryMethod lists the tools, calls echo, gets the prompt greet and
// reads the resource file:///r.
func useEveryMethod(t *testing.T, cs *sdk.ClientSession) error {
	ctx := bounded(t)
	if _, err := cs.ListTools(ctx, nil); err != nil {
		return err
	}
	if _, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{}}); err != nil {
		return err
	}
	if _, err := cs.GetPrompt(ctx, &sdk.GetPromptParams{Name: "greet"}); err != nil {
		return err
	}
	_, err := cs.ReadResource(ctx, &sdk.ReadResourceParams{URI: "file:///r"})
	return err
}

// sawOfEra is what a server sees of a client of version that connects and
// sends requests, each with a client certificate of serial: from
// 2026-07-28, server/discover and then each request with the version, its
// method and its name; before, initialize, without a version,
// notifications/initialized and then each request, with the version alone.
func sawOfEra(version string, serial int64, requests []seen) []seen {
	if version >= modern {
		saw := []seen{{version, "server/discover", "", serial}}
		for _, r := range requests {
			saw = append(saw, seen{version, r.method, r.name, serial})
		}
		return saw
	}
	saw := []seen{{"", "", "", serial}, {version, "", "", serial}}
	for range requests {
		saw = append(saw, seen{version, "", "", serial})
	}
	return saw
}

// meta is the _meta of a request of 2026-07-28.
const meta = `"_meta": {"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": {}}`

// A notification of 2026-07-28 carries the version of the request before
// it, and its method; a name that a header cannot hold as it is travels in
// Base64. The SDK's server of v1.8.0 does not decode it, and refuses the
// call in JSON-RPC, which the relay relays. The server had not listed that
// tool, so the relay asked it for its tools first, for their annotations.
func TestTheHeadersOfModernMessages(t *testing.T) {
	t.Parallel()
	url, rec := newStub(t)
	c := start(t, Config{URL: url})
	if got := c.ask(t, `{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {`+meta+`}}`); got["result"] == nil {
		t.Fatalf("%v", got)
	}
	c.send(t, `{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": {"requestId": 1}}`)
	waitFor(t, func() bool { return len(rec.requests) == 2 }, &rec.mu)
	got := c.ask(t, `{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {"name": " echoé", "arguments": {}, `+meta+`}}`)
	if e, _ := got["error"].(map[string]any); got["id"] != 2.0 || e == nil || e["code"] != -32020.0 {
		t.Fatalf("%v", got)
	}
	want := []seen{
		{modern, "tools/list", "", 0},
		{modern, "notifications/cancelled", "", 0},
		{modern, "tools/list", "", 0},
		{modern, "tools/call", "=?base64?IGVjaG/DqQ==?=", 0},
	}
	if seen := rec.take(); !slices.Equal(seen, want) {
		t.Fatalf("the server saw %+v", seen)
	}
	if strings.Contains(c.log.String(), "did not answer") {
		t.Fatalf("logged %s", c.log)
	}
}

// waitFor waits, up to 10 seconds, until done, called with mu locked, holds.
func waitFor(t *testing.T, done func() bool, mu interface {
	Lock()
	Unlock()
}) {
	t.Helper()
	for range 1000 {
		mu.Lock()
		ok := done()
		mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("waited 10 seconds")
}
