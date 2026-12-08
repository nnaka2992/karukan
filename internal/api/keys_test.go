package api

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestEveryWriteNeedsAKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := e.created(t, "/projects", `{}`)["id"].(string)
	before := e.written(t)
	for path, body := range map[string]string{
		"/content-schemas":                      `{"target": "task", "schema": {}}`,
		"/workflows":                            `{}`,
		"/workflows/" + newKey() + "/documents": `{"documents": []}`,
		"/workflows/" + newKey() + "/versions":  `{}`,
		"/workflows/" + newKey() + "/versions/" + newKey() + "/documents": `{}`,
		"/projects":                            `{}`,
		"/projects/" + project + "/wip-limits": `{"max_wip": 1}`,
		"/projects/" + project + "/changes":    `{"operations": []}`,
		"/wip-limits":                          `{"max_wip": 1}`,
	} {
		e.post(t, path, "", body).refused(t, 400, "idempotency-key", "KEY_MISSING")
		e.post(t, path, strings.Repeat("k", 256), body).refused(t, 400, "idempotency-key", "KEY_INVALID")
		e.post(t, path, "k\x80", body).refused(t, 400, "idempotency-key", "KEY_INVALID")
		// The key is checked first: a body that is not JSON is not read.
		e.post(t, path, "", "{").refused(t, 400, "idempotency-key", "KEY_MISSING")
	}
	e.unchanged(t, before)
}

// A key is any string of 1 to 255 characters from 0x20 to 0x7E that the
// client chooses; a refused key is not stored.
func TestAnyPrintableKeyIsTaken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, key := range []string{"café", "a\tb"} {
		e.post(t, "/projects", key, `{}`).refused(t, 400, "idempotency-key", "KEY_INVALID")
	}
	e.unchanged(t, map[string]int{})
	for _, key := range []string{"k", "0193a1b2-c3d4-4e5f-8a9b-0c1d2e3f4a5b", "order 42: retry ~1", "!" + strings.Repeat(" ", 253) + "~"} {
		if r := e.post(t, "/projects", key, `{}`); r.status != 201 {
			t.Fatalf("POST with %q = %d %s", key, r.status, r.body)
		}
	}
}

// overTheWire sends a write to srv on a connection of its own, its key the
// raw bytes of the Idempotency-Key header: Go's client would refuse to send
// some of them. This exchange bypasses do, so the contract does not check it.
func overTheWire(t *testing.T, srv *httptest.Server, key string) result {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := fmt.Fprintf(conn, "POST /projects HTTP/1.1\r\nHost: karukan\r\nIdempotency-Key: %s\r\n"+
		"Content-Length: 2\r\nConnection: close\r\n\r\n{}", key); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return result{status: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: string(body)}
}

// Over a real connection, the HTTP server drops the whitespace around the
// key and refuses a control character other than a tab itself, with a
// plain-text 400, before karukan reads the request. A tab or a byte above
// 0x7E inside the key, or a key too long, reaches karukan: KEY_INVALID.
func TestTheHTTPServerReadsTheKeyFirst(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	srv := httptest.NewServer(e.server.Handler())
	defer srv.Close()
	for _, key := range []string{"k\x7f", "a\x1fb", "a\x00b", "a\rb"} {
		if r := overTheWire(t, srv, key); r.status != 400 || !strings.HasPrefix(r.contentType, "text/plain") {
			t.Fatalf("key %q: %d %s %s", key, r.status, r.contentType, r.body)
		}
	}
	for _, key := range []string{"a\tb", "caf\xc3\xa9", "k\xff", strings.Repeat("k", 256)} {
		overTheWire(t, srv, key).refused(t, 400, "idempotency-key", "KEY_INVALID")
	}
	e.unchanged(t, map[string]int{})
	if r := overTheWire(t, srv, " \t k1 \t "); r.status != 201 {
		t.Fatalf("a key with whitespace around it: %d %s", r.status, r.body)
	}
	if r := overTheWire(t, srv, "k1"); r.status != 201 || e.rows(t, "projects") != 1 || e.rows(t, "requests") != 1 {
		t.Fatalf("the key again: %d %s; %v", r.status, r.body, e.written(t))
	}
}

// The same request again with its key is answered as the first time, byte
// for byte, and writes nothing: however its body is written.
func TestTheSameRequestIsAnsweredAsBefore(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	schema := e.schema(t, "project", goal)
	project := e.created(t, "/projects", `{}`)["id"].(string)
	for path, bodies := range map[string][]string{
		"/content-schemas":                     {`{"target": "task", "schema": {"type": "object", "minProperties": 1}}`, `{"schema":{"minProperties":1,"type":"object"},"target":"task"}`},
		"/projects":                            {documents(schema, `{"goal": "a"}`), strings.ReplaceAll(documents(schema, `{"goal": "a"}`), " ", "\n ")},
		"/projects/" + project + "/wip-limits": {`{"max_wip": 2}`, ` { "max_wip" : 2 } `},
	} {
		key := newKey()
		first := e.post(t, path, key, bodies[0])
		before := e.written(t)
		for _, body := range bodies {
			if again := e.post(t, path, key, body); again != first || first.status != 201 {
				t.Fatalf("POST %s = %v, then %v", path, first, again)
			}
		}
		e.unchanged(t, before)
	}
}

// A key used before with other content is refused (422), unless the new
// content is refused first (400).
func TestAKeyWithOtherContentIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.created(t, "/projects", `{}`)["id"].(string)
	b := e.created(t, "/projects", `{}`)["id"].(string)
	key := newKey()
	if r := e.post(t, "/projects/"+a+"/wip-limits", key, `{"max_wip": 2}`); r.status != 201 {
		t.Fatalf("POST = %v", r)
	}
	before := e.written(t)
	for path, body := range map[string]string{
		"/projects/" + a + "/wip-limits": `{"max_wip": 3}`,
		// Another project: the path is in the digest.
		"/projects/" + b + "/wip-limits": `{"max_wip": 2}`,
		// Another endpoint.
		"/wip-limits": `{"max_wip": 2}`,
		// A project that is not there: the key is looked up first.
		"/projects/" + newKey() + "/wip-limits": `{"max_wip": 2}`,
	} {
		e.post(t, path, key, body).refused(t, 422, "idempotency-key-reused", "")
	}
	e.post(t, "/projects/"+a+"/wip-limits", key, `{"max_wip": -2}`).refused(t, 400, "invalid-request", "BAD_MAX_WIP")
	e.unchanged(t, before)
}

// A refused call stores nothing, its key included: the key is free.
func TestARefusedCallsKeyIsFree(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	key := newKey()
	e.post(t, "/projects/"+newKey()+"/wip-limits", key, `{"max_wip": 2}`).refused(t, 404, "not-found", "PROJECT_NOT_FOUND")
	e.post(t, "/workflows", key, `{"documents": [{"ref": "d1"}]}`).refused(t, 400, "invalid-request", "MISSING_FIELD")
	e.unchanged(t, map[string]int{})
	if r := e.post(t, "/wip-limits", key, `{"max_wip": 2}`); r.status != 201 {
		t.Fatalf("POST with the key again = %v", r)
	}
}

// A write whose last INSERT, of its key, fails: 500, nothing written.
func TestAFailedInsertOfTheKeyIsAnInternalError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.exec(t, "REVOKE INSERT ON requests FROM karukan_service")
	e.post(t, "/projects", newKey(), `{}`).refused(t, 500, "internal", "")
	e.unchanged(t, map[string]int{})
	if !strings.Contains(e.logged.String(), "permission denied for table requests") {
		t.Fatalf("logged %s", e.logged)
	}
}

func TestABodyThatCannotBeReadIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	send(t, e.server, "/projects", newKey(), iotest.ErrReader(errors.New("reset"))).refused(t, 400, "invalid-request", "BAD_JSON")
	e.unchanged(t, map[string]int{})
}

// A database out of reach is a 503, before the transaction (a document's
// schema) and at its start.
func TestADatabaseOutOfReachIsUnavailable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	schema := e.schema(t, "project", goal)
	pool, err := pgxpool.New(t.Context(), "postgres://karukan@127.0.0.1:1/karukan?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := e.newServer(pool)
	for _, body := range []string{`{}`, documents(schema, `{"goal": "a"}`)} {
		post(t, s, "/projects", newKey(), body).refused(t, 503, "unavailable", "")
	}
	if !strings.Contains(e.logged.String(), "127.0.0.1") {
		t.Fatalf("logged %s", e.logged)
	}
}
