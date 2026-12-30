package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nnaka2992/karukan/internal/config"
	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/id"
)

// env is a new database and a server on it as the service's role (SELECT
// and INSERT only), whose log is kept.
type env struct {
	admin  *pgxpool.Pool // the database, as its administrator
	pool   *pgxpool.Pool
	logged *syncBuffer
	server *Server
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := dbtest.New(t)
	service := dbtest.Service(t, db)
	admin := connect(t, db)
	pool := connect(t, service)
	e := &env{admin: admin, pool: pool, logged: &syncBuffer{}}
	e.server = e.newServer(pool)
	return e
}

// connect is a pool on url of at most 4 connections, closed when the test
// ends, before the role and the database are dropped. pgxpool's default, one
// connection per CPU, would let a test take more of the server, which every
// package's tests share, the more CPUs the machine has.
func connect(t *testing.T, url string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func (e *env) newServer(db DB) *Server {
	return New(db, slog.New(slog.NewTextHandler(e.logged, nil)), config.DefaultMaxOperations)
}

// tb is what the helpers need of a test, *testing.T's and *rapid.T's.
type tb interface {
	Helper()
	Context() context.Context
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

// result is a response.
type result struct {
	status      int
	contentType string
	allow       string
	body        string
}

// decode reads the body as JSON.
func (r result) decode(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.body), &m); err != nil {
		t.Fatalf("%d %s: %v", r.status, r.body, err)
	}
	return m
}

// newKey is a key for now.
func newKey() string {
	return id.V7(time.Now()).String()
}

// post sends a write to s with key (none when empty).
func post(t tb, s *Server, path, key, body string) result {
	t.Helper()
	return send(t, s, path, key, strings.NewReader(body))
}

func send(t tb, s *Server, path, key string, body io.Reader) result {
	t.Helper()
	return do(t, s, http.MethodPost, path, key, body)
}

// do sends a request to s with key (none when empty), and checks the
// exchange against api/openapi.yaml (check).
func do(t tb, s *Server, method, path, key string, body io.Reader) result {
	t.Helper()
	var read bytes.Buffer
	if body != nil {
		body = io.TeeReader(body, &read)
	}
	r := httptest.NewRequestWithContext(context.WithoutCancel(t.Context()), method, path, body)
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	if body != nil {
		// As a client sends it; karukan does not read it.
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	check(t, s, r, read.Bytes(), w)
	return result{w.Code, w.Header().Get("Content-Type"), w.Header().Get("Allow"), w.Body.String()}
}

func (e *env) post(t *testing.T, path, key, body string) result {
	t.Helper()
	return post(t, e.server, path, key, body)
}

// created posts a write that must succeed, and returns its answer.
func (e *env) created(t *testing.T, path, body string) map[string]any {
	t.Helper()
	r := e.post(t, path, newKey(), body)
	if r.status != 201 || r.contentType != "application/json" {
		t.Fatalf("POST %s %s = %d %s %s", path, body, r.status, r.contentType, r.body)
	}
	return r.decode(t)
}

// schema registers a content schema and returns its id.
func (e *env) schema(t *testing.T, target, schema string) string {
	t.Helper()
	return e.created(t, "/content-schemas", `{"target": "`+target+`", "schema": `+schema+`}`)["id"].(string)
}

// refused says whether r is the problem of type and code (none when
// empty), with nothing more in it than RFC 9457's members and the code.
func (r result) refused(t *testing.T, status int, typ, code string) {
	t.Helper()
	if r.status != status || r.contentType != "application/problem+json" {
		t.Fatalf("%d %s %s, want %d %s %s", r.status, r.contentType, r.body, status, typ, code)
	}
	p := r.decode(t)
	got, _ := p["code"].(string)
	if p["type"] != "/problems/"+typ || p["status"] != float64(status) || got != code || p["title"] == "" || p["detail"] == "" {
		t.Fatalf("%d %s, want %d %s %s", r.status, r.body, status, typ, code)
	}
	// No text but English and what the client sent, and the tests send
	// ASCII.
	if strings.ContainsFunc(r.body, func(c rune) bool { return c > unicode.MaxASCII }) {
		t.Fatalf("%d %s is not ASCII", r.status, r.body)
	}
	// A problem of an op names it first in its detail too, for the clients
	// that show only the code and the detail.
	if op, ok := p["op"].(float64); ok && !strings.HasPrefix(p["detail"].(string), fmt.Sprintf("op %d: ", int(op))) {
		t.Fatalf("%d %s: the detail does not name op %v", r.status, r.body, op)
	}
}

// rows counts a table's rows.
func (e *env) rows(t tb, table string) int {
	t.Helper()
	var n int
	if err := e.admin.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// tables is every table a write here adds to.
var tables = []string{"content_schemas", "documents", "workflows", "workflow_documents", "versions", "version_states", "transitions",
	"conditions", "blocked_states", "finished_states", "wip_states", "version_depth_limits", "version_sibling_only_dependencies",
	"version_documents", "projects", "project_documents", "project_wip_limits", "global_wip_limits", "project_archive_changes", "requests"}

// written counts the rows of tables.
func (e *env) written(t tb) map[string]int {
	t.Helper()
	n := map[string]int{}
	for _, table := range tables {
		if rows := e.rows(t, table); rows > 0 {
			n[table] = rows
		}
	}
	return n
}

// unchanged fails the test when the rows are not before's.
func (e *env) unchanged(t tb, before map[string]int) {
	t.Helper()
	if after := e.written(t); !maps.Equal(before, after) {
		t.Fatalf("rows %v, before %v", after, before)
	}
}

// exec runs a statement as the database's administrator.
func (e *env) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.admin.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}
