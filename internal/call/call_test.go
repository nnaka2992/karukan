package call

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/idempotency"
	"github.com/nnaka2992/karukan/internal/problem"
)

// env is a new database, the service's pool on it (with the service's
// grants), and a runner whose log is kept.
type env struct {
	admin  string // the database, as its administrator
	pool   *pgxpool.Pool
	logged *syncBuffer
	runner *Runner
}

// syncBuffer is a log that calls running at once may write.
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
	admin := dbtest.New(t)
	// At most 4 connections: pgxpool's default, one per CPU, would let a test
	// take more of the server, which every package's tests share, the more
	// CPUs the machine has.
	cfg, err := pgxpool.ParseConfig(dbtest.Service(t, admin))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close) // before the role and the database are dropped
	e := &env{admin: admin, pool: pool, logged: &syncBuffer{}}
	e.runner = e.with(nil)
	return e
}

// with is a runner on e's database with hold.
func (e *env) with(hold func(context.Context)) *Runner {
	return &Runner{DB: e.pool, Log: slog.New(slog.NewTextHandler(e.logged, nil)), Hold: hold}
}

// exec runs statements as the database's administrator.
func (e *env) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), e.admin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// rows counts a table's rows.
func (e *env) rows(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// written says how many workflows and requests there are.
func (e *env) written(t *testing.T) [2]int {
	t.Helper()
	return [2]int{e.rows(t, "workflows"), e.rows(t, "requests")}
}

// makeWorkflow is a body that makes a workflow and answers 201 with its
// id; runs counts its runs.
func makeWorkflow(runs *atomic.Int32) func(context.Context, pgx.Tx) (int, any, error) {
	return func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		runs.Add(1)
		var made pgtype.UUID
		if err := tx.QueryRow(ctx, "INSERT INTO workflows DEFAULT VALUES RETURNING id").Scan(&made); err != nil {
			return 0, nil, err
		}
		return 201, map[string]any{"id": made, "kind": "workflow"}, nil
	}
}

func newCall(body func(context.Context, pgx.Tx) (int, any, error)) Call {
	return Call{Key: id.V7(time.Now()), Digest: idempotency.Digest("TEST", []byte("a")), Body: body}
}

// isProblem says whether r is the problem of type typ (and code, if not
// empty).
func isProblem(r Response, status int, typ, code string) bool {
	var p problem.Problem
	return r.Problem && r.Status == status && json.Unmarshal(r.Body, &p) == nil && p.Type == typ && p.Status == status && p.Code == code
}

func TestANewKeyIsAnsweredAndStored(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(makeWorkflow(&runs))
	r := e.runner.Run(t.Context(), c)
	var made string
	if err := e.pool.QueryRow(t.Context(), "SELECT id::text FROM workflows").Scan(&made); err != nil {
		t.Fatal(err)
	}
	if r.Status != 201 || r.Problem || string(r.Body) != `{"id":"`+made+`","kind":"workflow"}` {
		t.Fatalf("Run = %d %s", r.Status, r.Body)
	}
	var digest []byte
	var response string
	if err := e.pool.QueryRow(t.Context(), "SELECT digest, response::text FROM requests WHERE key = $1", c.Key).Scan(&digest, &response); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(digest, c.Digest) || response != `{"body": {"id": "`+made+`", "kind": "workflow"}, "status": 201}` {
		t.Fatalf("stored %x %s", digest, response)
	}
}

func TestTheSameKeyAndContentIsAnsweredAsBefore(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(makeWorkflow(&runs))
	first := e.runner.Run(t.Context(), c)
	again := e.runner.Run(t.Context(), c)
	if first.Status != 201 || again.Status != 201 || again.Problem || !bytes.Equal(first.Body, again.Body) {
		t.Fatalf("Run = %d %s, then %d %s", first.Status, first.Body, again.Status, again.Body)
	}
	if runs.Load() != 1 || e.written(t) != [2]int{1, 1} {
		t.Fatalf("the body ran %d times; workflows and requests %v", runs.Load(), e.written(t))
	}
}

func TestTheSameKeyWithOtherContentIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(makeWorkflow(&runs))
	e.runner.Run(t.Context(), c)
	c.Digest = idempotency.Digest("TEST", []byte("b"))
	if r := e.runner.Run(t.Context(), c); !isProblem(r, 422, "/problems/idempotency-key-reused", "") {
		t.Fatalf("Run = %d %s", r.Status, r.Body)
	}
	if runs.Load() != 1 || e.written(t) != [2]int{1, 1} {
		t.Fatalf("the body ran %d times; workflows and requests %v", runs.Load(), e.written(t))
	}
}

func TestANewKeyOutOfTheWindowIsRefusedAndNotStored(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	for _, at := range []time.Duration{-6 * time.Minute, 6 * time.Minute, -2 * time.Hour} {
		c := newCall(makeWorkflow(&runs))
		c.Key = id.V7(time.Now().Add(at))
		if r := e.runner.Run(t.Context(), c); !isProblem(r, 400, "/problems/idempotency-key", "KEY_OUT_OF_WINDOW") {
			t.Fatalf("Run(now%+v) = %d %s", at, r.Status, r.Body)
		}
	}
	if runs.Load() != 0 || e.written(t) != [2]int{0, 0} {
		t.Fatalf("the body ran %d times; workflows and requests %v", runs.Load(), e.written(t))
	}
}

// The window is for new keys: a stored key is answered however old it is
// (requests keeps the day before's).
func TestAStoredKeyIsAnsweredOutOfTheWindow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(makeWorkflow(&runs))
	c.Key = id.V7(time.Now().Add(-10 * time.Minute))
	e.exec(t, `INSERT INTO requests VALUES ($1, $2, '{"status": 201, "body": {"id": "old"}}')`, c.Key, c.Digest)
	if r := e.runner.Run(t.Context(), c); r.Status != 201 || r.Problem || string(r.Body) != `{"id":"old"}` {
		t.Fatalf("Run = %d %s", r.Status, r.Body)
	}
	if runs.Load() != 0 {
		t.Fatalf("the body ran %d times", runs.Load())
	}
}

// A refused call writes nothing, its key included: the key is free for the
// next request.
func TestARefusedCallIsNotStored(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	made := makeWorkflow(&runs)
	c := newCall(func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if _, _, err := made(ctx, tx); err != nil {
			return 0, nil, err
		}
		return 0, nil, problem.NotFound("PROJECT_NOT_FOUND", "no project")
	})
	if r := e.runner.Run(t.Context(), c); !isProblem(r, 404, "/problems/not-found", "PROJECT_NOT_FOUND") {
		t.Fatalf("Run = %d %s", r.Status, r.Body)
	}
	if e.written(t) != [2]int{0, 0} || e.logged.String() != "" {
		t.Fatalf("workflows and requests %v; logged %s", e.written(t), e.logged)
	}
	c.Digest, c.Body = idempotency.Digest("TEST", []byte("other")), made
	if r := e.runner.Run(t.Context(), c); r.Status != 201 {
		t.Fatalf("Run with the key again = %d %s", r.Status, r.Body)
	}
}

// fails says whether r is a 500 or 503 with nothing written, and the error
// logged.
func (e *env) fails(t *testing.T, r Response, status int, logged string) {
	t.Helper()
	typ := map[int]string{500: "/problems/internal", 503: "/problems/unavailable"}[status]
	if !isProblem(r, status, typ, "") {
		t.Fatalf("Run = %d %s, want %d", r.Status, r.Body, status)
	}
	if !strings.Contains(e.logged.String(), "call failed") || !strings.Contains(e.logged.String(), logged) {
		t.Fatalf("logged %s, want %q", e.logged, logged)
	}
	if e.written(t) != [2]int{0, 0} {
		t.Fatalf("workflows and requests %v", e.written(t))
	}
}

func TestAFailedBodyWritesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	made := makeWorkflow(&runs)
	c := newCall(func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		_, _, err := made(ctx, tx)
		return 0, nil, errors.Join(err, errors.New("the body failed"))
	})
	e.fails(t, e.runner.Run(t.Context(), c), 500, "the body failed")
}

func TestABodyThatIsNotJSONFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	made := makeWorkflow(&runs)
	c := newCall(func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		_, _, err := made(ctx, tx)
		return 201, map[string]any{"f": func() {}}, err
	})
	e.fails(t, e.runner.Run(t.Context(), c), 500, "unsupported type")
}

// The day's partition of requests is not there: every write fails at its
// last INSERT (the API specification's operations note).
func TestAMissingPartitionFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.exec(t, `DO $$ DECLARE p regclass; BEGIN
		FOR p IN SELECT inhrelid::regclass FROM pg_inherits WHERE inhparent = 'requests'::regclass LOOP
			EXECUTE format('DROP TABLE %s', p);
		END LOOP; END $$`)
	var runs atomic.Int32
	e.fails(t, e.runner.Run(t.Context(), newCall(makeWorkflow(&runs))), 500, "no partition of relation")
}

// A deferred foreign key fails at COMMIT.
func TestAFailedCommitWritesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	made := makeWorkflow(&runs)
	c := newCall(func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if _, err := tx.Exec(ctx, "INSERT INTO documents (schema_id, content) VALUES (uuidv7(), '{}')"); err != nil {
			return 0, nil, err
		}
		return made(ctx, tx)
	})
	e.fails(t, e.runner.Run(t.Context(), c), 500, "documents_schema_id_fkey")
	if e.rows(t, "documents") != 0 {
		t.Fatal("a document was written")
	}
}

func TestADatabaseOutOfReachIsUnavailable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	pool, err := pgxpool.New(t.Context(), "postgres://karukan@127.0.0.1:1/karukan?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	r := e.with(nil)
	r.DB = pool
	var runs atomic.Int32
	e.fails(t, r.Run(t.Context(), newCall(makeWorkflow(&runs))), 503, "127.0.0.1")
}

func TestTheLocksAreTakenFirst(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(makeWorkflow(&runs))
	var locked bool
	c.Lock = func(ctx context.Context, tx pgx.Tx) error {
		locked = runs.Load() == 0
		return nil
	}
	if r := e.runner.Run(t.Context(), c); r.Status != 201 || !locked {
		t.Fatalf("Run = %d %s, locked first %v", r.Status, r.Body, locked)
	}
}

func TestAFailedLockWritesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(makeWorkflow(&runs))
	c.Lock = func(ctx context.Context, tx pgx.Tx) error {
		return errors.New("no lock")
	}
	e.fails(t, e.runner.Run(t.Context(), c), 500, "no lock")
	if runs.Load() != 0 {
		t.Fatal("the body ran")
	}
}

func TestAFailedLookupWritesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(makeWorkflow(&runs))
	// A failed statement aborts the transaction: the lookup fails next.
	c.Lock = func(ctx context.Context, tx pgx.Tx) error {
		_, _ = tx.Exec(ctx, "SELECT 1/0")
		return nil
	}
	e.fails(t, e.runner.Run(t.Context(), c), 500, "current transaction is aborted")
	if runs.Load() != 0 {
		t.Fatal("the body ran")
	}
}

func TestAStoredResponseThatCannotBeReadFails(t *testing.T) {
	t.Parallel()
	for response, logged := range map[string]string{
		`[]`:              "cannot unmarshal array",
		`{"status": 201}`: "the stored response has no body",
	} {
		e := newEnv(t)
		var runs atomic.Int32
		c := newCall(makeWorkflow(&runs))
		e.exec(t, `INSERT INTO requests VALUES ($1, $2, $3)`, c.Key, c.Digest, response)
		r := e.runner.Run(t.Context(), c)
		if !isProblem(r, 500, "/problems/internal", "") || !strings.Contains(e.logged.String(), logged) || runs.Load() != 0 {
			t.Fatalf("Run with %s stored = %d %s; logged %s", response, r.Status, r.Body, e.logged)
		}
	}
}

// insertKey is a body that, as another call with c's key would, commits c's
// key with digest and a response of its own before c inserts it, and then
// makes a workflow.
func insertKey(e *env, c *Call, digest []byte, runs *atomic.Int32) func(context.Context, pgx.Tx) (int, any, error) {
	made := makeWorkflow(runs)
	return func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if _, err := e.pool.Exec(ctx, `INSERT INTO requests VALUES ($1, $2, '{"status": 201, "body": {"id": "theirs"}}')`, c.Key, digest); err != nil {
			return 0, nil, err
		}
		return made(ctx, tx)
	}
}

// A key committed between a call's lookup and its INSERT: the call writes
// nothing and answers as the other call did.
func TestAKeyCommittedMeanwhileIsAnswered(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(nil)
	c.Body = insertKey(e, &c, c.Digest, &runs)
	if r := e.runner.Run(t.Context(), c); r.Status != 201 || r.Problem || string(r.Body) != `{"id":"theirs"}` {
		t.Fatalf("Run = %d %s", r.Status, r.Body)
	}
	if e.written(t) != [2]int{0, 1} {
		t.Fatalf("workflows and requests %v", e.written(t))
	}
}

// The same with other content: 422.
func TestAKeyCommittedMeanwhileWithOtherContentIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(nil)
	c.Body = insertKey(e, &c, idempotency.Digest("TEST", []byte("other")), &runs)
	if r := e.runner.Run(t.Context(), c); !isProblem(r, 422, "/problems/idempotency-key-reused", "") {
		t.Fatalf("Run = %d %s", r.Status, r.Body)
	}
	if e.written(t) != [2]int{0, 1} {
		t.Fatalf("workflows and requests %v", e.written(t))
	}
}

// relook is a body that answers Relook, with rest as the rest of the body,
// once before stores another call's key with digest, as a call that
// committed while this one waited for a lock would have (nil: none).
func relook(e *env, c *Call, before []byte, rest func(context.Context, pgx.Tx) (int, any, error)) func(context.Context, pgx.Tx) (int, any, error) {
	return func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if before != nil {
			if _, err := e.pool.Exec(ctx, `INSERT INTO requests VALUES ($1, $2, '{"status": 201, "body": {"id": "theirs"}}')`, c.Key, before); err != nil {
				return 0, nil, err
			}
		}
		return 0, Relook(rest), nil
	}
}

// A Body's Relook with the key still new: the rest runs, and its answer is
// stored. A Relook may answer another.
func TestARelookOfANewKeyRunsTheRest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(nil)
	c.Body = relook(e, &c, nil, relook(e, &c, nil, makeWorkflow(&runs)))
	r := e.runner.Run(t.Context(), c)
	if r.Status != 201 || r.Problem || runs.Load() != 1 || e.written(t) != [2]int{1, 1} {
		t.Fatalf("Run = %d %s; runs %d, workflows and requests %v", r.Status, r.Body, runs.Load(), e.written(t))
	}
	if again := e.runner.Run(t.Context(), c); string(again.Body) != string(r.Body) || runs.Load() != 1 {
		t.Fatalf("again = %d %s", again.Status, again.Body)
	}
}

// A key stored before the Relook answers the call; the rest does not run.
func TestARelookOfAStoredKeyAnswersAsStored(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(nil)
	c.Body = relook(e, &c, c.Digest, makeWorkflow(&runs))
	if r := e.runner.Run(t.Context(), c); r.Status != 201 || r.Problem || string(r.Body) != `{"id":"theirs"}` || runs.Load() != 0 {
		t.Fatalf("Run = %d %s; runs %d", r.Status, r.Body, runs.Load())
	}
	other := newCall(nil)
	other.Body = relook(e, &other, idempotency.Digest("TEST", []byte("other")), makeWorkflow(&runs))
	if r := e.runner.Run(t.Context(), other); !isProblem(r, 422, "/problems/idempotency-key-reused", "") || runs.Load() != 0 {
		t.Fatalf("Run = %d %s; runs %d", r.Status, r.Body, runs.Load())
	}
	if e.written(t) != [2]int{0, 2} {
		t.Fatalf("workflows and requests %v", e.written(t))
	}
}

// A rest that refuses refuses the call.
func TestARelooksRestThatFailsRefuses(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := newCall(nil)
	c.Body = relook(e, &c, nil, func(context.Context, pgx.Tx) (int, any, error) { return 0, nil, problem.NotFound("X", "x") })
	if r := e.runner.Run(t.Context(), c); !isProblem(r, 404, "/problems/not-found", "X") || e.written(t) != [2]int{0, 0} {
		t.Fatalf("Run = %d %s; %v", r.Status, r.Body, e.written(t))
	}
}
