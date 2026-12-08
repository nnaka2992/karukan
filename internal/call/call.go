// Package call runs a write call: one transaction, at the database's
// default isolation level (never set), in the API specification's
// processing order:
//
//  1. the call's locks (Call.Lock), if it takes any;
//  2. its idempotency key, looked up in a statement of its own after the
//     locks: a key stored with the same digest is answered with the stored
//     response, one with another digest with 422 (idempotency-key-reused);
//     a new key whose time is not within 5 minutes of the database's now()
//     is refused (400 KEY_OUT_OF_WINDOW);
//  3. the call's own reads, checks and writes (Call.Body), which may take
//     a lock of its own and then have its key looked up again (Relook);
//  4. the key, with the first response, inserted into requests: a call
//     with the same key that has not committed yet makes this wait on
//     requests' primary key, and once it commits, this call writes nothing
//     and answers as it did;
//  5. COMMIT.
//
// A refused or failed call rolls back, so nothing of it is written, its key
// included. A call that waits on another's locks looks its key up after
// them, so it finds the key the other committed: looking the key up before
// the locks would let a retry check its rules against the first call's
// rows and refuse what the first call did (the API specification: 40 pairs
// out of 40 in the prototype).
//
// The service never retries: a failure that may pass is a 503, and the
// client sends the request again with the same key.
package call

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/idempotency"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/store"
)

// DB is the database calls run on; pgxpool.Pool is one.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Call is one write call.
type Call struct {
	// Key is the call's idempotency key, and Digest its request's
	// (idempotency.Digest).
	Key    pgtype.UUID
	Digest []byte
	// Lock takes the call's locks, if it takes any (nil: none).
	Lock func(ctx context.Context, tx pgx.Tx) error
	// Body reads, checks and writes, and returns the status and the body of
	// the call's success; an error, a *problem.Problem among them, refuses
	// the call.
	Body func(ctx context.Context, tx pgx.Tx) (int, any, error)
}

// Relook is what a Body returns once it holds a lock it took itself (the
// WIP lock): a call with the same key may have committed while it waited.
// Run looks the key up again, in a statement of its own, and answers with
// the stored response when the key is there; otherwise it runs the Relook
// as the rest of the Body.
type Relook func(ctx context.Context, tx pgx.Tx) (int, any, error)

// Response is a call's answer: JSON, a problem (application/problem+json)
// when the call was refused.
type Response struct {
	Status  int
	Body    []byte
	Problem bool
}

// Runner runs calls.
type Runner struct {
	DB  DB
	Log *slog.Logger
	// Hold, when set, runs once a call's rows and key are written, before
	// its COMMIT: tests hold a transaction open with it.
	Hold func(ctx context.Context)
}

var queries = store.New()

// Run runs c and answers it.
func (r *Runner) Run(ctx context.Context, c Call) Response {
	resp, err := r.run(ctx, c)
	if err != nil {
		return r.Refuse(ctx, err)
	}
	return resp
}

// Refuse answers a call that err stopped: with err when it is a
// problem.Problem, else with a 503 or a 500 (problem.From), logged.
func (r *Runner) Refuse(ctx context.Context, err error) Response {
	p := problem.From(err)
	if p.Status >= 500 {
		r.Log.ErrorContext(ctx, "call failed", "status", p.Status, "error", err)
	}
	return Response{Status: p.Status, Body: p.JSON(), Problem: true}
}

func (r *Runner) run(ctx context.Context, c Call) (Response, error) {
	tx, err := r.DB.Begin(ctx) // a plain BEGIN: the default isolation level
	if err != nil {
		return Response{}, err
	}
	defer rollback(ctx, tx)
	if err := lock(ctx, tx, c); err != nil {
		return Response{}, err
	}
	if resp, err := answer(ctx, tx, c); !errors.Is(err, errNew) {
		return resp, err
	}
	status, v, done, err := body(ctx, tx, c)
	if done != nil || err != nil {
		return orNone(done), err
	}
	resp, stored, err := first(status, v)
	if err != nil {
		return Response{}, err
	}
	n, err := queries.InsertRequest(ctx, tx, store.InsertRequestParams{Key: c.Key, Digest: c.Digest, Response: stored})
	if err != nil {
		return Response{}, err
	}
	if n == 0 {
		// A call with this key committed after this one looked it up.
		return answer(ctx, tx, c)
	}
	if r.Hold != nil {
		r.Hold(ctx)
	}
	return resp, tx.Commit(ctx)
}

// body runs c's Body, and its rest after each Relook. A key found stored
// then answers the call: done.
func body(ctx context.Context, tx pgx.Tx, c Call) (status int, v any, done *Response, err error) {
	status, v, err = c.Body(ctx, tx)
	for rest, again := v.(Relook); err == nil && again; rest, again = v.(Relook) {
		if resp, err := answer(ctx, tx, c); !errors.Is(err, errNew) {
			return 0, nil, &resp, err
		}
		status, v, err = rest(ctx, tx)
	}
	return status, v, nil, err
}

// orNone is *r, or no response.
func orNone(r *Response) Response {
	if r == nil {
		return Response{}
	}
	return *r
}

// rollbackTimeout is how long a ROLLBACK may take: a connection that
// stopped answering cannot hold the request longer.
const rollbackTimeout = 5 * time.Second

// rollback ends tx, if it is not committed, even when ctx is done.
func rollback(ctx context.Context, tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	_ = tx.Rollback(ctx) // after a COMMIT, it does nothing
}

func lock(ctx context.Context, tx pgx.Tx, c Call) error {
	if c.Lock == nil {
		return nil
	}
	return c.Lock(ctx, tx)
}

// errNew says a key has no stored request.
var errNew = errors.New("no request is stored for the key")

// answer looks c's key up: a key stored with c's digest is answered with
// the stored response, one with another with 422; a new key is errNew,
// unless its time is out of the window (400).
func answer(ctx context.Context, tx pgx.Tx, c Call) (Response, error) {
	row, err := queries.LookupRequest(ctx, tx, c.Key)
	if err != nil {
		return Response{}, err
	}
	if row.Digest == nil {
		if !idempotency.InWindow(c.Key, row.Now.Time) {
			return Response{}, idempotency.OutOfWindow()
		}
		return Response{}, errNew
	}
	if !bytes.Equal(row.Digest, c.Digest) {
		return Response{}, problem.KeyReused()
	}
	return stored(row.Response)
}

// first is a call's success: the response, its body canonical, and what
// requests stores of it.
func first(status int, v any) (Response, []byte, error) {
	body, err := json.Marshal(v)
	if err == nil {
		body, err = idempotency.Canonical(body)
	}
	if err != nil {
		return Response{}, nil, err
	}
	return Response{Status: status, Body: body}, fmt.Appendf(nil, `{"status":%d,"body":%s}`, status, body), nil
}

// stored is the response requests stores, its body made canonical again:
// jsonb keeps neither the order of the members nor the spaces, and the
// answer is the same bytes as the first.
func stored(raw []byte) (Response, error) {
	var s struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	}
	err := json.Unmarshal(raw, &s)
	if err == nil && s.Body == nil {
		err = errors.New("the stored response has no body")
	}
	if err == nil {
		s.Body, err = idempotency.Canonical(s.Body)
	}
	return Response{Status: s.Status, Body: s.Body}, err
}
