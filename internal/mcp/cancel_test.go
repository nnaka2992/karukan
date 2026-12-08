package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// blocker is an API whose every request waits until its context ends. It
// tells when a request began, and when it ended so. Closing release ends
// the requests still waiting, so that a test that failed can stop its
// server.
type blocker struct{ began, ended, release chan struct{} }

func (b blocker) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	b.began <- struct{}{}
	select {
	case <-r.Context().Done():
		b.ended <- struct{}{}
	case <-b.release:
	}
}

// await waits for ch, for a while.
func await(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: not after 10 seconds", what)
	}
}

// A call that the client gives up ends: the API's request under way is
// cancelled, for a client of 2026-07-28 and for one of 2025-11-25.
func TestACallEndsWithItsRequest(t *testing.T) {
	t.Parallel()
	api := blocker{make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})}
	server := httptest.NewServer(Mount(api))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(api.release) }) // before server.Close

	cs := connect(t, server.URL+fullPath, nil)
	ctx, cancel := context.WithCancel(t.Context())
	called := make(chan struct{})
	go func() {
		defer close(called)
		_, _ = cs.CallTool(ctx, &sdk.CallToolParams{Name: "get_global_wip", Arguments: args{}})
	}()
	await(t, api.began, "2026-07-28: the API's request")
	cancel()
	await(t, api.ended, "2026-07-28: the end of the API's request")
	await(t, called, "2026-07-28: the call")

	// A client of 2025-11-25, which gives up by closing its HTTP request.
	ctx, cancel = context.WithCancel(t.Context())
	body := `{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "get_global_wip", "arguments": {}}}`
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+fullPath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	posted := make(chan struct{})
	go func() {
		defer close(posted)
		if res, err := http.DefaultClient.Do(r); err == nil {
			_ = res.Body.Close()
		}
	}()
	await(t, api.began, "2025-11-25: the API's request")
	cancel()
	await(t, api.ended, "2025-11-25: the end of the API's request")
	await(t, posted, "2025-11-25: the call")
}
