package problem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
)

// body is a problem's body read back as JSON.
func body(t *testing.T, p *Problem) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(p.JSON(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTheTypesAndStatuses(t *testing.T) {
	for _, c := range []struct {
		p            *Problem
		typ, title   string
		status       int
		code, detail string
	}{
		{Invalid("BAD_JSON", "at %d", 3), "/problems/invalid-request", "The request is invalid", 400, "BAD_JSON", "at 3"},
		{Key("KEY_MISSING", "no key"), "/problems/idempotency-key", "The idempotency key is invalid", 400, "KEY_MISSING", "no key"},
		{NotFound("PROJECT_NOT_FOUND", "project %s", "x"), "/problems/not-found", "Not found", 404, "PROJECT_NOT_FOUND", "project x"},
		{MethodNotAllowed("GET", "/workflows"), "/problems/method-not-allowed", "The method is not allowed", 405, "METHOD_NOT_ALLOWED", "/workflows does not take GET"},
		{TooLarge(1 << 20), "/problems/too-large", "The body is too large", 413, "BODY_TOO_LARGE", "a body is at most 1048576 bytes; nothing was written"},
		{KeyReused(), "/problems/idempotency-key-reused", "The idempotency key was used with other content", 422, "", "a request with this idempotency key and other content was answered before"},
		{Rules([]Violation{{Rule: "R2"}, {Rule: "R3"}}), "/problems/rule-violation", "The call breaks the rules; nothing was written", 422, "", "2 violations of the rules"},
		{Rules([]Violation{{Rule: "R2"}}), "/problems/rule-violation", "The call breaks the rules; nothing was written", 422, "", "1 violation of the rules"},
		{Unavailable(), "/problems/unavailable", "The service is unavailable for now", 503, "", "nothing was written; try again with the same idempotency key"},
		{Internal(), "/problems/internal", "Internal error", 500, "", "nothing was written"},
	} {
		if c.p.Type != c.typ || c.p.Title != c.title || c.p.Status != c.status || c.p.Code != c.code || c.p.Detail != c.detail || c.p.Op != nil {
			t.Errorf("%+v, want %s %s %d %s %q", c.p, c.typ, c.title, c.status, c.code, c.detail)
		}
	}
}

func TestTheBodyIsRFC9457WithTheExtensions(t *testing.T) {
	p := Invalid("DOCUMENT_INVALID", "document %q", "d1")
	op := 2
	p.Op = &op
	want := map[string]any{"type": "/problems/invalid-request", "title": "The request is invalid", "status": 400.0,
		"detail": `document "d1"`, "code": "DOCUMENT_INVALID", "op": 2.0}
	if got := body(t, p); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("body = %v, want %v", got, want)
	}
	// Without a code or an op, neither is there.
	if got := body(t, Internal()); len(got) != 4 || got["code"] != nil || got["op"] != nil {
		t.Fatalf("body = %v", got)
	}
}

// A violation has the members its rule has; op 0 and a limit of 0 are
// there.
func TestTheViolations(t *testing.T) {
	zero, one := 0, 1
	got := string(Rules([]Violation{
		{Rule: "W4_CHILD", Op: &zero, Task: "t", Related: &Related{Task: "c", State: "s"}},
		{Rule: "WIP_PROJECT", Op: &one, Count: &one, Limit: &zero},
		{Rule: "CYCLE", Op: &one, Task: "a", Related: &Related{Task: "b"}},
		{Rule: "R3", State: "todo"},
	}).JSON())
	want := `{"type":"/problems/rule-violation","title":"The call breaks the rules; nothing was written","status":422,` +
		`"detail":"4 violations of the rules","violations":[{"rule":"W4_CHILD","op":0,"task":"t","related":{"task":"c","state":"s"}},` +
		`{"rule":"WIP_PROJECT","op":1,"count":1,"limit":0},{"rule":"CYCLE","op":1,"task":"a","related":{"task":"b"}},{"rule":"R3","state":"todo"}]}`
	if got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestAProblemIsAnError(t *testing.T) {
	var err error = NotFound("SCHEMA_NOT_FOUND", "schema %s", "x")
	if err.Error() != "404 /problems/not-found SCHEMA_NOT_FOUND: schema x" {
		t.Fatalf("Error = %q", err)
	}
}

func TestFromKeepsAProblem(t *testing.T) {
	p := Invalid("BAD_ID", "x")
	if got := From(fmt.Errorf("wrapped: %w", p)); got != p {
		t.Fatalf("From = %v", got)
	}
}

func TestFromMakesTransientFailuresUnavailable(t *testing.T) {
	for _, err := range []error{
		&pgconn.PgError{Code: "40001"},
		&pgconn.PgError{Code: "40P01"},
		&pgconn.PgError{Code: "53300"},
		&pgconn.PgError{Code: "55P03"},
		&pgconn.PgError{Code: "57014"},
		&pgconn.PgError{Code: "57P01"},
		&pgconn.PgError{Code: "57P02"},
		&pgconn.PgError{Code: "57P03"},
		&pgconn.PgError{Code: "08006"},
		fmt.Errorf("begin: %w", &pgconn.ConnectError{}),
		retryable{},
		// The connection lost after a statement was sent.
		fmt.Errorf("receive: %w", io.ErrUnexpectedEOF),
		fmt.Errorf("receive: %w", io.EOF),
		&net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)},
		fmt.Errorf("write: %w", syscall.EPIPE),
		fmt.Errorf("write: %w", syscall.ECONNRESET),
		net.ErrClosed,
		context.DeadlineExceeded,
		fmt.Errorf("query: %w", context.Canceled),
	} {
		if got := From(err); got.Status != 503 {
			t.Errorf("From(%#v) = %d", err, got.Status)
		}
	}
}

// retryable is an error pgx says is safe to retry (nothing was sent).
type retryable struct{}

func (retryable) Error() string     { return "not sent" }
func (retryable) SafeToRetry() bool { return true }

// notRetryable is an error pgx says is not safe to retry.
type notRetryable struct{}

func (notRetryable) Error() string     { return "sent" }
func (notRetryable) SafeToRetry() bool { return false }

func TestFromMakesOtherFailuresInternal(t *testing.T) {
	for _, err := range []error{
		&pgconn.PgError{Code: "42501", TableName: "requests"}, // insufficient_privilege
		&pgconn.PgError{Code: "23503"},
		&pgconn.PgError{Code: "22P02"},
		&pgconn.PgError{},
		notRetryable{},
		errors.New("anything"),
	} {
		if got := From(err); got.Status != 500 || got.Type != "/problems/internal" {
			t.Errorf("From(%#v) = %d", err, got.Status)
		}
	}
}

// A search that ran too long is a 422 that says how long it may run.
func TestASlowSearchIsA422(t *testing.T) {
	p := SearchTooSlow(10 * time.Second)
	if p.Status != 422 || p.Code != "SEARCH_TOO_SLOW" || p.Type != "/problems/search-too-slow" || !strings.Contains(p.Detail, "longer than 10s") {
		t.Fatalf("%+v", p)
	}
}

// A stale if_status is a 409 that names the op, the task and both rows.
func TestAChangedStatusIsA409(t *testing.T) {
	p := StatusChanged(2, "t", "s1", "s3")
	if p.Status != 409 || p.Code != "STATUS_CHANGED" || p.Type != "/problems/status-changed" || p.Op == nil || *p.Op != 2 ||
		p.Detail != "op 2: the latest status row of task t is s3, not s1; nothing was written, read the task again" {
		t.Fatalf("%+v", p)
	}
}

// The 409s of an archived project, and of an archive or an unarchive that
// changes nothing.
func TestTheArchive409s(t *testing.T) {
	for _, c := range []struct {
		p                        *Problem
		typ, title, code, detail string
	}{
		{Archived("x"), "/problems/project-archived", "The project is archived", "PROJECT_ARCHIVED",
			"project x is archived and takes no writes; nothing was written, unarchive the project first"},
		{ArchiveUnchanged("x", true), "/problems/archive-unchanged", "The project's archive state would not change", "PROJECT_ALREADY_ARCHIVED",
			"project x is already archived; nothing was written"},
		{ArchiveUnchanged("x", false), "/problems/archive-unchanged", "The project's archive state would not change", "PROJECT_NOT_ARCHIVED",
			"project x is not archived; nothing was written"},
	} {
		if c.p.Status != 409 || c.p.Type != c.typ || c.p.Title != c.title || c.p.Code != c.code || c.p.Detail != c.detail || c.p.Op != nil {
			t.Errorf("%+v, want %+v", c.p, c)
		}
	}
}

// Responses hold no text but English and what the client sent: every
// type's title and every fixed detail is ASCII.
func TestTheTextIsASCII(t *testing.T) {
	for _, p := range []*Problem{Invalid("C", "x"), Key("C", "x"), NotFound("C", "x"), MethodNotAllowed("GET", "/x"), TooLarge(1),
		KeyReused(), Rules(nil), Unavailable(), Internal(), SearchTooSlow(time.Second), StatusChanged(0, "t", "s", "l"), Archived("x"), ArchiveUnchanged("x", true), ArchiveUnchanged("x", false)} {
		for _, text := range []string{p.Type, p.Title, p.Detail, string(p.JSON())} {
			for _, r := range text {
				if r > unicode.MaxASCII {
					t.Fatalf("%q is not ASCII", text)
				}
			}
		}
	}
}
