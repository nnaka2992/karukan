package mcp

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nnaka2992/karukan/internal/api"
	"github.com/nnaka2992/karukan/internal/config"
	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/id"
)

// env is karukan's API on a new database, as the service's role, and the
// MCP endpoints served over HTTP in front of it, as main serves them. The
// routes the tools reach are kept.
type env struct {
	api     *api.Server
	handler http.Handler // the API's handler, which the tests write through
	reached *reached
	url     string // the server's, without a path
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := dbtest.New(t)
	service := dbtest.Service(t, db)
	cfg, err := pgxpool.ParseConfig(service)
	if err != nil {
		t.Fatal(err)
	}
	// As internal/api's tests: a pool of 4, so a test holds few of the
	// connections that every package's tests share.
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := &env{api: api.New(pool, slog.New(slog.DiscardHandler), config.DefaultMaxOperations), reached: &reached{}}
	e.handler = e.api.Handler()
	server := httptest.NewServer(Mount(e.reached.wrap(e.handler)))
	t.Cleanup(server.Close)
	e.url = server.URL
	return e
}

// reached counts the requests each route of the API answered with a
// success (2xx: a read's 200, a write's 200 or 201), by its pattern.
type reached struct {
	mu       sync.Mutex
	patterns map[string]int
}

// wrap is h, counting its answers.
func (r *reached) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		s := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		h.ServeHTTP(s, req)
		if s.status < 200 || s.status > 299 {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.patterns == nil {
			r.patterns = map[string]int{}
		}
		// The API's ServeMux set the pattern on the request.
		r.patterns[req.Pattern]++
	})
}

// count is how many successes the route of pattern answered.
func (r *reached) count(pattern string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.patterns[pattern]
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// session is an MCP client's session with the endpoint at path; opts picks
// the protocol version (nil: the newest).
func (e *env) session(t *testing.T, path string, opts *sdk.ClientSessionOptions) *sdk.ClientSession {
	t.Helper()
	return connect(t, e.url+path, opts)
}

// connect is an MCP client's session with the endpoint at url.
func connect(t *testing.T, url string, opts *sdk.ClientSessionOptions) *sdk.ClientSession {
	t.Helper()
	client := sdk.NewClient(&sdk.Implementation{Name: "karukan-tests", Version: "1"}, nil)
	cs, err := client.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: url}, opts)
	if err != nil {
		t.Fatalf("connect to %s: %v", url, err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// write sends a write to the API, which must succeed, and returns its
// answer.
func (e *env) write(t *testing.T, path string, body any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(raw))
	r.Header.Set("Idempotency-Key", id.V7(time.Now()).String())
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK && w.Code != http.StatusCreated {
		t.Fatalf("POST %s %s = %d %s", path, raw, w.Code, w.Body)
	}
	var answer map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// call calls the tool name with args, which must succeed, and decodes its
// structured content into a T. The text content must be the same JSON.
func call[T any](t *testing.T, cs *sdk.ClientSession, name string, args any) T {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	if res.IsError {
		t.Fatalf("%s %v: %s", name, args, text(t, res))
	}
	var fromText any
	if err := json.Unmarshal([]byte(text(t, res)), &fromText); err != nil || !reflect.DeepEqual(fromText, res.StructuredContent) {
		t.Fatalf("%s %v: the text %s is not the structured content %v (%v)", name, args, text(t, res), res.StructuredContent, err)
	}
	return decode[T](t, res.StructuredContent)
}

// decode is v, a JSON value, as a T.
func decode[T any](t *testing.T, v any) T {
	t.Helper()
	var out T
	raw, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		t.Fatalf("%v as %T: %v", v, out, err)
	}
	return out
}

// refused calls the tool name with args, which must fail with an error
// result whose text begins with want, and no structured content.
func refused(t *testing.T, cs *sdk.ClientSession, name string, args any, want string) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	if got := text(t, res); !res.IsError || !strings.HasPrefix(got, want) || res.StructuredContent != nil {
		t.Fatalf("%s %v = %v %s %v, want an error result %q", name, args, res.IsError, got, res.StructuredContent, want)
	}
}

// text is a result's one text content.
func text(t *testing.T, res *sdk.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("%d contents: %v", len(res.Content), res.Content)
	}
	c, ok := res.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("content %T", res.Content[0])
	}
	return c.Text
}
