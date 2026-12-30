// Package problem is karukan's errors as HTTP answers: RFC 9457 problem
// details (application/problem+json), of the types the API specification
// names, with the extension code (and op, when an operation is to blame) on
// 400, 404 and 409.
package problem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Problem is one refusal. It is an error, so that whatever finds the
// request at fault can return it up to the handler.
type Problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
	// Code says which check refused (400, 404 and 409).
	Code string `json:"code,omitempty"`
	// Op is the index of the operation to blame, when there is one.
	Op *int `json:"op,omitempty"`
	// Violations are the rules a call breaks (422, rule-violation).
	Violations []Violation `json:"violations,omitempty"`
}

// Violation is one rule a call breaks. Which members it has depends on the
// rule (the API specification's rule codes).
type Violation struct {
	Rule string `json:"rule"`
	// Op is the index of the operation the violation is the op of.
	Op *int `json:"op,omitempty"`
	// Task is the task whose rule is broken: its id, or its ref when the
	// call creates it.
	Task string `json:"task,omitempty"`
	// State is, for a version's registration (R2, R3), the state as the
	// request names it.
	State   string   `json:"state,omitempty"`
	Related *Related `json:"related,omitempty"`
	// Count and Limit are, for the WIP limits, the count after the call and
	// the limit.
	Count *int `json:"count,omitempty"`
	Limit *int `json:"limit,omitempty"`
}

// Related is the other task of a violation, and for W4 its state.
type Related struct {
	Task  string `json:"task"`
	State string `json:"state,omitempty"`
}

func (p *Problem) Error() string {
	return fmt.Sprintf("%d %s %s: %s", p.Status, p.Type, p.Code, p.Detail)
}

// JSON is the problem's body.
func (p *Problem) JSON() []byte {
	body, _ := json.Marshal(p) // strings, numbers and a pointer to one: never fails
	return body
}

// The types' titles: one per type. Responses hold no text but English
// and what the client sent.
const (
	titleInvalid          = "The request is invalid"
	titleKey              = "The idempotency key is invalid"
	titleNotFound         = "Not found"
	titleMethodNotAllowed = "The method is not allowed"
	titleTooLarge         = "The body is too large"
	titleKeyReused        = "The idempotency key was used with other content"
	titleRules            = "The call breaks the rules; nothing was written"
	titleUnavailable      = "The service is unavailable for now"
	titleSearchTooSlow    = "The search took too long"
	titleStatusChanged    = "The task's status changed since it was read"
	titleArchived         = "The project is archived"
	titleArchiveUnchanged = "The project's archive state would not change"
	titleInternal         = "Internal error"
)

// Invalid is a 400 for an error the request alone shows.
func Invalid(code, format string, args ...any) *Problem {
	return &Problem{Type: "/problems/invalid-request", Title: titleInvalid, Status: 400, Code: code, Detail: fmt.Sprintf(format, args...)}
}

// Key is a 400 for the Idempotency-Key header: KEY_MISSING or KEY_INVALID.
func Key(code, detail string) *Problem {
	return &Problem{Type: "/problems/idempotency-key", Title: titleKey, Status: 400, Code: code, Detail: detail}
}

// NotFound is a 404: a record the request names, or a route, is not there.
func NotFound(code, format string, args ...any) *Problem {
	return &Problem{Type: "/problems/not-found", Title: titleNotFound, Status: 404, Code: code, Detail: fmt.Sprintf(format, args...)}
}

// MethodNotAllowed is the 405 for a route that does not take the request's
// method (the answer's Allow header names those it takes).
func MethodNotAllowed(method, path string) *Problem {
	return &Problem{Type: "/problems/method-not-allowed", Title: titleMethodNotAllowed, Status: 405, Code: "METHOD_NOT_ALLOWED",
		Detail: fmt.Sprintf("%s does not take %s", path, method)}
}

// TooLarge is the 413 for a body over limit bytes.
func TooLarge(limit int) *Problem {
	return &Problem{Type: "/problems/too-large", Title: titleTooLarge, Status: 413, Code: "BODY_TOO_LARGE",
		Detail: fmt.Sprintf("a body is at most %d bytes; nothing was written", limit)}
}

// KeyReused is the 422 for a key used before with other content.
func KeyReused() *Problem {
	return &Problem{Type: "/problems/idempotency-key-reused", Title: titleKeyReused, Status: 422,
		Detail: "a request with this idempotency key and other content was answered before"}
}

// SearchTooSlow is the 422 for a search that ran longer than limit: the
// same search would again, so it is not a 503.
func SearchTooSlow(limit time.Duration) *Problem {
	return &Problem{Type: "/problems/search-too-slow", Title: titleSearchTooSlow, Status: 422, Code: "SEARCH_TOO_SLOW",
		Detail: fmt.Sprintf("the search ran longer than %s; narrow it with more conditions, or a field it matches exactly", limit)}
}

// StatusChanged is the 409 for op op, whose if_status (status) is not its
// task's latest status row (latest): another call moved the task (a
// transition or a move_version) since the client read it.
func StatusChanged(op int, task, status, latest string) *Problem {
	return &Problem{Type: "/problems/status-changed", Title: titleStatusChanged, Status: 409, Code: "STATUS_CHANGED", Op: &op,
		Detail: fmt.Sprintf("op %d: the latest status row of task %s is %s, not %s; nothing was written, read the task again", op, task, latest, status)}
}

// Archived is the 409 for a write to an archived project.
func Archived(project string) *Problem {
	return &Problem{Type: "/problems/project-archived", Title: titleArchived, Status: 409, Code: "PROJECT_ARCHIVED",
		Detail: fmt.Sprintf("project %s is archived and takes no writes; nothing was written, unarchive the project first", project)}
}

// ArchiveUnchanged is the 409 for an archive of an archived project, or an
// unarchive of one that is not archived.
func ArchiveUnchanged(project string, archived bool) *Problem {
	p := &Problem{Type: "/problems/archive-unchanged", Title: titleArchiveUnchanged, Status: 409, Code: "PROJECT_NOT_ARCHIVED",
		Detail: fmt.Sprintf("project %s is not archived; nothing was written", project)}
	if archived {
		p.Code, p.Detail = "PROJECT_ALREADY_ARCHIVED", fmt.Sprintf("project %s is already archived; nothing was written", project)
	}
	return p
}

// Rules is the 422 for a call that breaks the rules: every violation.
func Rules(violations []Violation) *Problem {
	detail := fmt.Sprintf("%d violations of the rules", len(violations))
	if len(violations) == 1 {
		detail = "1 violation of the rules"
	}
	return &Problem{Type: "/problems/rule-violation", Title: titleRules, Status: 422, Detail: detail, Violations: violations}
}

// Unavailable is the 503 for a failure that may pass: the client tries
// again with the same key (the service never retries).
func Unavailable() *Problem {
	return &Problem{Type: "/problems/unavailable", Title: titleUnavailable, Status: 503,
		Detail: "nothing was written; try again with the same idempotency key"}
}

// Internal is the 500 for karukan's own errors.
func Internal() *Problem {
	return &Problem{Type: "/problems/internal", Title: titleInternal, Status: 500, Detail: "nothing was written"}
}

// transient are the SQLSTATEs of failures that may pass: class 08
// (connection exceptions) is checked apart.
var transient = map[string]bool{
	"40001": true, // serialization_failure
	"40P01": true, // deadlock_detected
	"53300": true, // too_many_connections
	"55P03": true, // lock_not_available
	"57014": true, // query_canceled (a statement timeout)
	"57P01": true, // admin_shutdown
	"57P02": true, // crash_shutdown
	"57P03": true, // cannot_connect_now
}

// From is the answer to err: err itself when it is a Problem, a 503 when it
// may pass (the database could not be reached, or the transaction lost to
// another), and else a 500.
func From(err error) *Problem {
	if p, ok := errors.AsType[*Problem](err); ok {
		return p
	}
	if Transient(err) {
		return Unavailable()
	}
	return Internal()
}

// Transient says whether err may pass if the client tries again. That is
// so when the database could not be reached, when the transaction lost to
// another, and when the request was cancelled or ran out of time. It is so
// too when the connection was lost after a statement was sent: the commit
// may or may not have landed, and a retry with the same key is safe either
// way.
func Transient(err error) bool {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return transient[pgErr.Code] || strings.HasPrefix(pgErr.Code, "08")
	}
	return connectionLost(err) || pgconn.SafeToRetry(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// connectionLost says whether err is the connection failing: it could not
// be made, or it broke or closed while it was in use.
func connectionLost(err error) bool {
	_, connect := errors.AsType[*pgconn.ConnectError](err)
	_, network := errors.AsType[*net.OpError](err)
	return connect || network || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, net.ErrClosed)
}
