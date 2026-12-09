// Package mcp serves karukan to AI agents over the Model Context Protocol:
// tools that read and tools that write at /mcp, and the read tools alone at
// /mcp/readonly, on the API's own listener (so the same TLS and client
// certificates), beside the API.
//
// It is built on the protocol of 2026-07-28 and also answers the clients of
// 2025-11-25 and earlier, which begin with initialize. It keeps no sessions
// and sends the client no requests (the SDK's stateless mode): each HTTP
// request is answered on its own, so any replica can answer it.
//
// A tool is a client of the API, in process: each of its calls is a request
// sent to the API's handler, and the answer is read as an HTTP client would.
// The API keeps every check, key and rule; a problem it answers is the
// tool's error. So this package takes the API as an http.Handler and knows
// nothing of the database.
package mcp

import (
	"context"
	"net/http"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nnaka2992/karukan/internal/api"
	"github.com/nnaka2992/karukan/internal/problem"
)

// The paths of the two endpoints.
const (
	fullPath     = "/mcp"
	readOnlyPath = "/mcp/readonly"
)

// maxBody is the most bytes an MCP request's body may have; beyond, a 413
// before it is read. A tool's arguments carry at most one API request's
// body, which is at most api.MaxBody, and the JSON-RPC envelope around them
// (the version, the id, the method, the tool's name, the client's _meta)
// takes a few hundred bytes: 64 KiB leaves it room. The SDK's default, 4
// MiB, would let a client make karukan read four times what any tool can
// use.
const maxBody = api.MaxBody + 64<<10

// MaxBody is maxBody, for the stdio relay (internal/relay), which refuses a
// longer message before sending it.
const MaxBody = maxBody

// instructions tell an agent what karukan is and how its tools name things.
const instructions = `karukan checks every change to a kanban board against workflows that its users define and version. ` +
	`A workflow has versions; a version has states, the transitions between them and its rules. ` +
	`A project holds tasks, and each task is in one state of one version of its workflow. ` +
	`Records are named by ids: UUIDs taken from earlier results. ` +
	`A state belongs to a workflow version, and the tools take a state by its id, never by its name: ` +
	`a name is unique only within a version, and a state can be renamed in a later version. ` +
	`Results give each state as {id, name}, with its name in the version of the record that names it. ` +
	`A list gives one page at a time, oldest first. ` +
	`A result with next_page_token has more: send it as page_token for the next page.`

// writeInstructions follow instructions at /mcp, which has the tools that
// write.
const writeInstructions = ` A write checks the rules on its whole batch: if any rule fails, it writes nothing, ` +
	`and its error lists every violation. ` +
	`Every write takes idempotency_key: make a new random UUID for each new write, ` +
	`and send the same key with the same arguments to retry a write safely. ` +
	`Writes too name states by id; only the new states of a version being registered take refs.`

// Mount is api with the MCP endpoints beside it: /mcp and /mcp/readonly
// are answered here, every other path by api, untouched.
func Mount(api http.Handler) http.Handler {
	return mount(api, append(readTools(), writeTools()...), readTools())
}

// mount serves tools at /mcp and readTools at /mcp/readonly, whose calls
// reach api through readOnly, and api at every other path. It matches the
// paths exactly: a ServeMux in front of api would redirect paths it cleans,
// which api answers as problems.
func mount(api http.Handler, tools, readTools []tool) http.Handler {
	full := endpoint(api, instructions+writeInstructions, tools)
	readonly := endpoint(readOnly(api), instructions, readTools)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case fullPath:
			full.ServeHTTP(w, r)
		case readOnlyPath:
			readonly.ServeHTTP(w, r)
		default:
			api.ServeHTTP(w, r)
		}
	})
}

// endpoint is an MCP server of tools, whose calls go to api, with
// instructions: stateless, with the body bounded (maxBody), and refusing
// (403) every request with an Origin header.
//
// The protocol requires a server to check Origin, so that a web page cannot
// reach it through the browser of someone who can. karukan's MCP clients
// are programs, not pages, and a browser sends Origin with every POST,
// the only method the endpoint takes: so any Origin is refused. A check of
// Origin against Host would let in a page that DNS rebinding made
// karukan's own origin. With that, the SDK's check of a loopback
// listener's Host adds nothing, and it would refuse a proxy on the same
// host that forwards with the original Host.
//
// A call ends when its HTTP request does: the client went away, so its
// API requests stop. The SDK ends it only on the protocol of 2026-07-28
// (PropagateRequestCancellation); for the clients before, the request's
// context goes to the tool as a value (requestKey), and add ends the call
// with it.
func endpoint(api http.Handler, instructions string, tools []tool) http.Handler {
	server := sdk.NewServer(&sdk.Implementation{Name: "karukan", Title: "karukan", Version: serverVersion}, &sdk.ServerOptions{
		Instructions: instructions,
		// Tools only, without notifications of changes to their list: the
		// list never changes, so no client need hold a stream open
		// (subscriptions/listen) to hear of them. Without Capabilities the
		// SDK would offer logging too.
		Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}},
	})
	c := caller{api: api}
	for _, add := range tools {
		add(server, c)
	}
	streamable := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{
		Stateless: true, MaxRequestBodyBytes: maxBody, PropagateRequestCancellation: true, DisableLocalhostProtection: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, sent := r.Header["Origin"]; sent {
			http.Error(w, "Forbidden: a request with an Origin header comes from a web page", http.StatusForbidden)
			return
		}
		streamable.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestKey{}, r.Context())))
	})
}

// requestKey is the key of the context of the HTTP request that carries a
// call, a value of the call's context: the SDK hands a call the values of
// its request's context, but not, before 2026-07-28, its end
// (TestACallEndsWithItsRequest).
type requestKey struct{}

// whileRequested is ctx, ended also when the HTTP request that carries the
// call ends; stop releases it.
func whileRequested(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	// endpoint puts it there for every call.
	stop := context.AfterFunc(ctx.Value(requestKey{}).(context.Context), cancel)
	return ctx, func() { stop(); cancel() }
}

// serverVersion is the version the server tells its clients: the API's,
// as api/openapi.yaml's info.version gives it.
const serverVersion = "1"

// readOnly is api for /mcp/readonly: a request with any method but GET,
// or POST to a search (which writes nothing), is refused (405,
// METHOD_NOT_ALLOWED) before api sees it. So a tool that writes, served
// there by mistake, cannot write, whatever its annotations say.
func readOnly(api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || (r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/search")) {
			api.ServeHTTP(w, r)
			return
		}
		p := problem.MethodNotAllowed(r.Method, r.URL.Path)
		w.Header().Set("Allow", http.MethodGet)
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(p.Status)
		_, _ = w.Write(p.JSON()) // the caller is in process: never fails
	})
}
