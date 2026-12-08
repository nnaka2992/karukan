package call

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/idempotency"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/store"
)

// The races here are made, not hoped for: the first call holds its
// transaction open once its rows and key are written (Runner.Hold); the
// second starts then, and the first commits only once the database shows
// the second waiting for a lock. No test sleeps.

// waiting waits until a session of e's database waits for a lock of kind
// event ("transactionid": a row another transaction wrote; "advisory"), and
// fails when one waits for another kind. The call whose answer done brings
// must not end first.
func (e *env) waiting(t *testing.T, event string, done <-chan Response) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), e.admin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for waits := []string(nil); len(waits) == 0; {
		select {
		case r := <-done:
			t.Fatalf("the second call ended without waiting: %d %s", r.Status, r.Body)
		default:
		}
		rows, _ := conn.Query(t.Context(), `SELECT wait_event FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`)
		if waits, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(waits, func(w string) bool { return w != event }) {
			t.Fatalf("sessions wait for %v, not %s", waits, event)
		}
	}
}

// race runs a, and b once a holds its transaction open; a commits once b
// waits for a lock of kind event.
func (e *env) race(t *testing.T, a, b Call, event string) (Response, Response) {
	t.Helper()
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	first := e.with(func(context.Context) { close(held); <-release })
	ra, rb := make(chan Response, 1), make(chan Response, 1)
	go func() { ra <- first.Run(context.WithoutCancel(t.Context()), a) }()
	select {
	case <-held:
	case r := <-ra:
		t.Fatalf("the first call ended without holding: %d %s", r.Status, r.Body)
	}
	go func() { rb <- e.runner.Run(context.WithoutCancel(t.Context()), b) }()
	e.waiting(t, event, rb)
	once.Do(func() { close(release) })
	return <-ra, <-rb
}

// Two calls with one key at once, taking no lock: the second waits on
// requests' primary key, and once the first commits, it answers as the first
// did and writes nothing.
func TestTwoCallsWithOneKeyAtOnceWriteOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(makeWorkflow(&runs))
	a, b := e.race(t, c, c, "transactionid")
	if a.Status != 201 || b.Status != 201 || b.Problem || string(a.Body) != string(b.Body) {
		t.Fatalf("Run = %d %s and %d %s", a.Status, a.Body, b.Status, b.Body)
	}
	if runs.Load() != 2 || e.written(t) != [2]int{1, 1} {
		t.Fatalf("the body ran %d times; workflows and requests %v", runs.Load(), e.written(t))
	}
}

// The same with other content: the second is refused.
func TestTwoCallsWithOneKeyAndOtherContentAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	a := newCall(makeWorkflow(&runs))
	b := a
	b.Digest = idempotency.Digest("TEST", []byte("other"))
	ra, rb := e.race(t, a, b, "transactionid")
	if ra.Status != 201 || !isProblem(rb, 422, "/problems/idempotency-key-reused", "") {
		t.Fatalf("Run = %d %s and %d %s", ra.Status, ra.Body, rb.Status, rb.Body)
	}
	if e.written(t) != [2]int{1, 1} {
		t.Fatalf("workflows and requests %v", e.written(t))
	}
}

// lockWIP takes the WIP lock.
func lockWIP(ctx context.Context, tx pgx.Tx) error {
	return store.New().LockWIP(ctx, tx)
}

// firstLimit is a body that sets the global WIP limit only when there is
// none, and else refuses as a rule would (422): its answer depends on what
// committed before it, as a write's rules do (W2 refuses a transition that
// the first of two identical calls already made).
func firstLimit(runs *atomic.Int32) func(context.Context, pgx.Tx) (int, any, error) {
	return func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		runs.Add(1)
		var made pgtype.UUID
		err := tx.QueryRow(ctx, `INSERT INTO global_wip_limits (max_wip) SELECT 1
			WHERE NOT EXISTS (SELECT FROM global_wip_limits) RETURNING id`).Scan(&made)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil, &problem.Problem{Type: "/problems/rule-violation", Title: "A limit is set", Status: 422}
		}
		return 201, map[string]any{"id": made}, err
	}
}

// Two identical calls with one key at once, under the WIP lock: the second
// waits for the lock, looks its key up after it in a statement of its own,
// finds the first's, and answers as the first did without running its body.
func TestTheKeyIsLookedUpAfterTheLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(firstLimit(&runs))
	c.Lock = lockWIP
	a, b := e.race(t, c, c, "advisory")
	if a.Status != 201 || b.Status != 201 || b.Problem || string(a.Body) != string(b.Body) {
		t.Fatalf("Run = %d %s and %d %s", a.Status, a.Body, b.Status, b.Body)
	}
	if runs.Load() != 1 || e.rows(t, "global_wip_limits") != 1 || e.rows(t, "requests") != 1 {
		t.Fatalf("the body ran %d times; limits %d, requests %d", runs.Load(), e.rows(t, "global_wip_limits"), e.rows(t, "requests"))
	}
}

// The control: the same calls with the key looked up before the lock (the
// lock taken in the body). The second finds no key, waits for the lock,
// then sees the first's row and refuses what the first did: a retry would
// get a refusal for a request that succeeded.
func TestLookingTheKeyUpBeforeTheLockFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	limit := firstLimit(&runs)
	c := newCall(func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if err := lockWIP(ctx, tx); err != nil {
			return 0, nil, err
		}
		return limit(ctx, tx)
	})
	a, b := e.race(t, c, c, "advisory")
	if a.Status != 201 || !isProblem(b, 422, "/problems/rule-violation", "") {
		t.Fatalf("Run = %d %s and %d %s", a.Status, a.Body, b.Status, b.Body)
	}
	if runs.Load() != 2 || e.rows(t, "global_wip_limits") != 1 {
		t.Fatalf("the body ran %d times; limits %d", runs.Load(), e.rows(t, "global_wip_limits"))
	}
}

// Two identical calls with one key at once whose body takes the WIP lock
// itself and then answers Relook: the second waits for the lock, then
// finds the first's key and answers as the first did without running the
// rest of its body.
func TestARelookAfterTheBodysLockFindsTheKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var runs atomic.Int32
	c := newCall(func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		return 0, Relook(firstLimit(&runs)), lockWIP(ctx, tx)
	})
	a, b := e.race(t, c, c, "advisory")
	if a.Status != 201 || b.Status != 201 || b.Problem || string(a.Body) != string(b.Body) {
		t.Fatalf("Run = %d %s and %d %s", a.Status, a.Body, b.Status, b.Body)
	}
	if runs.Load() != 1 || e.rows(t, "global_wip_limits") != 1 || e.rows(t, "requests") != 1 {
		t.Fatalf("the rest ran %d times; limits %d, requests %d", runs.Load(), e.rows(t, "global_wip_limits"), e.rows(t, "requests"))
	}
}
