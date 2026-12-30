// Package api is karukan's HTTP API (the API specification): JSON, writes
// with POST and an Idempotency-Key, errors as RFC 9457 problem details. A
// write's request is read and checked before the database is locked or
// written (400, and 404 for a content schema that is not there);
// internal/call then runs it in one transaction with its key.
//
// The calls are here: content schemas, workflows, their versions and the
// documents of both, projects, their archives, the WIP limits, and a
// project's changes, which internal/changes runs: its prepare function reads
// the request, and its call's Lock takes the project's and tasks' locks
// before the key is looked up. The reads (GET) do not go through internal/call.
package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/changes"
	"github.com/nnaka2992/karukan/internal/idempotency"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/rules"
	"github.com/nnaka2992/karukan/internal/store"
)

// DB is the database karukan serves from; pgxpool.Pool is one.
type DB interface {
	store.DBTX
	call.DB
}

// Server serves the API.
type Server struct {
	db     DB
	runner *call.Runner
	// checkVersion checks R2 and R3 of a registration: rules.CheckVersion
	// (tests check that the known answers fail without R3).
	checkVersion func(rules.Registration[string]) []rules.StateViolation[string]
	changes      *changes.Service
	// searchTimeout is how long a search may run: searchTimeout (tests
	// shorten it).
	searchTimeout time.Duration
}

// New is a server on db that logs its failures to log; a project's changes
// have at most maxOps operations.
func New(db DB, log *slog.Logger, maxOps int) *Server {
	return &Server{db: db, runner: &call.Runner{DB: db, Log: log}, checkVersion: rules.CheckVersion[string], changes: changes.New(maxOps),
		searchTimeout: searchTimeout}
}

// route is one of the API's routes: a ServeMux pattern ("METHOD /path")
// and its handler. api/openapi.yaml describes each; the contract tests check
// that its paths and methods are these.
type route struct {
	pattern string
	handler http.HandlerFunc
}

// routes are the API's routes: the reads (readRoutes) and the writes.
func (s *Server) routes() []route {
	return append(s.readRoutes(), []route{
		{"POST /content-schemas", s.createContentSchema},
		{"POST /workflows", s.createWorkflow},
		{"POST /workflows/{workflow}/documents", s.attachWorkflowDocuments},
		{"POST /workflows/{workflow}/versions", s.registerVersion},
		{"POST /workflows/{workflow}/versions/{version}/documents", s.attachVersionDocuments},
		{"POST /projects", s.createProject},
		{"POST /projects/{project}/archive", s.archiveProject(true)},
		{"POST /projects/{project}/unarchive", s.archiveProject(false)},
		{"POST /projects/{project}/changes", s.changeProject},
		{"POST /projects/{project}/wip-limits", s.setProjectWIPLimit},
		{"POST /projects/{project}/tasks/search", s.searchTasks},
		{"POST /projects/search", s.searchProjects},
		{"POST /workflows/search", s.searchWorkflows},
		{"POST /wip-limits", s.setGlobalWIPLimit},
	}...)
}

// Patterns are the patterns of the API's routes ("METHOD /path"), in the
// order of routes: what Handler serves. internal/mcp's tests check that its
// tools reach them.
func (s *Server) Patterns() []string {
	return readMap(s.routes(), func(r route) string { return r.pattern })
}

// Handler routes the API's requests. A path no route has is a 404
// (ROUTE_NOT_FOUND), and a method its routes do not take a 405
// (METHOD_NOT_ALLOWED, with Allow), as problems too.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, r := range s.routes() {
		mux.HandleFunc(r.pattern, r.handler)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The mux sets the path's values only when it serves the request.
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		reply(w, refusal(noRoute(mux, r, w.Header())))
	})
}

// methods are those a route may take, in the order Allow names them.
var methods = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// noRoute is the problem of a request no route takes: a 405 naming the
// methods the path's routes take (in header's Allow), or a 404.
func noRoute(mux *http.ServeMux, r *http.Request, header http.Header) *problem.Problem {
	var allowed []string
	for _, method := range methods {
		other := r.Clone(r.Context())
		other.Method = method
		if _, pattern := mux.Handler(other); pattern != "" {
			allowed = append(allowed, method)
		}
	}
	if len(allowed) == 0 {
		return problem.NotFound("ROUTE_NOT_FOUND", "no route takes %s", r.URL.Path)
	}
	header.Set("Allow", strings.Join(allowed, ", "))
	return problem.MethodNotAllowed(r.Method, r.URL.Path)
}

// MaxBody is the most bytes a request's body may have: beyond, a 413
// (BODY_TOO_LARGE), before anything is locked or looked up.
const MaxBody = 1 << 20

// refusal is p as a response.
func refusal(p *problem.Problem) call.Response {
	return call.Response{Status: p.Status, Body: p.JSON(), Problem: true}
}

var queries = store.New()

// write is what an endpoint makes of a request that passed its checks.
type write struct {
	// name is the endpoint and the records its path names, and content
	// the request's canonical body: the key's digest is theirs.
	name    string
	content []byte
	lock    func(context.Context, pgx.Tx) error
	body    func(context.Context, pgx.Tx) (int, any, error)
}

// prepare reads and checks a request's body (raw), outside the
// transaction.
type prepare func(ctx context.Context, raw []byte) (write, error)

// serve answers a write: its key, then its request (prepare), then the
// call.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, p prepare) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
	reply(w, s.answer(r, p))
}

// reply writes resp.
func reply(w http.ResponseWriter, resp call.Response) {
	contentType := "application/json"
	if resp.Problem {
		contentType = "application/problem+json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(resp.Status)
	_, _ = w.Write(resp.Body) // the client is gone
}

func (s *Server) answer(r *http.Request, p prepare) call.Response {
	ctx := r.Context()
	key, err := idempotency.ParseKey(r.Header.Get("Idempotency-Key"))
	if err != nil {
		return s.runner.Refuse(ctx, err)
	}
	raw, err := read(r)
	if err != nil {
		return s.runner.Refuse(ctx, err)
	}
	wr, err := p(ctx, raw)
	if err != nil {
		return s.runner.Refuse(ctx, err)
	}
	return s.runner.Run(ctx, call.Call{Key: key, Digest: idempotency.Digest(wr.name, wr.content), Lock: wr.lock, Body: wr.body})
}

// read reads a request's body: a 413 beyond MaxBody, a 400 (BAD_JSON) when
// it cannot be read.
func read(r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(r.Body)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return nil, problem.TooLarge(MaxBody)
	}
	if err != nil {
		return nil, problem.Invalid("BAD_JSON", "the body could not be read: %v", err)
	}
	return raw, nil
}
