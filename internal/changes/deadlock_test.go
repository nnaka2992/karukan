package changes

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nnaka2992/karukan/internal/call"

	"github.com/nnaka2992/karukan/internal/rules"
)

// opKeys are the keys of the tasks c's ops are on, in op order.
func opKeys(s *Service, c *Changes) []int64 {
	var keys []int64
	for _, o := range c.ops {
		if k := s.key(o.task.ID); o.task.ID != (rules.ID{}) && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// opOrder takes a call's task locks in the order its ops name the tasks,
// not by key, and runs first once it holds the first: the control.
func opOrder(first func()) func(context.Context, pgx.Tx, *Service, *Changes) error {
	return func(ctx context.Context, tx pgx.Tx, s *Service, c *Changes) error {
		return lockInOpOrder(ctx, tx, s, c, first)
	}
}

func lockInOpOrder(ctx context.Context, tx pgx.Tx, s *Service, c *Changes, first func()) error {
	if err := queries.LockShared(ctx, tx, -s.key(c.project)-1); err != nil {
		return err
	}
	for i, k := range opKeys(s, c) {
		if err := queries.LockExclusive(ctx, tx, k); err != nil {
			return err
		}
		if i == 0 && first != nil {
			first()
		}
	}
	return nil
}

// Two calls that move two tasks, named in the other order: the service
// takes the keys smallest first, so the second waits and no deadlock
// comes. The control takes them in op order, each call holding its first
// task's lock when the other asks for it: PostgreSQL finds the deadlock and
// one call fails with 503.
func TestTheLockOrderIsFreeOfDeadlocks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := e.newScene(t)
	sc.do(mk("T1", "v1", ""), mk("T2", "v1", ""))
	a, b := sc.request([]sop{tr("T1", "cx"), tr("T2", "cx")}), sc.request([]sop{tr("T2", "cx"), tr("T1", "cx")})
	res := e.race(t, sc.project, racer{s: e.service, key: newKey(), req: a}, racer{s: e.service, key: newKey(), req: b})
	if res.waited != "advisory" || res.a.status != 200 || res.b.status != 422 {
		t.Fatalf("waited for %q; %s and %s", res.waited, res.a.body, res.b.body)
	}
	sc.do(mk("T3", "v1", ""), mk("T4", "v1", ""))
	a, b = sc.request([]sop{tr("T3", "cx"), tr("T4", "cx")}), sc.request([]sop{tr("T4", "cx"), tr("T3", "cx")})
	aHas, bHas := make(chan struct{}), make(chan struct{})
	sa, sb := New(100), New(100)
	sa.lock = opOrder(func() { close(aHas); <-bHas })
	sb.lock = opOrder(func() { close(bHas); <-aHas })
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	for i, c := range []struct {
		s   *Service
		req Request
	}{{sa, a}, {sb, b}} {
		wg.Go(func() { statuses[i] = e.run(t, e.runner, c.s, sc.project, newKey(), c.req).Status })
	}
	wg.Wait()
	if statuses[0]+statuses[1] != 200+503 || !strings.Contains(e.logged.String(), "40P01") {
		t.Fatalf("the control: %v; logged %s", statuses, e.logged)
	}
}

// deadlocks runs workers at once, each calls calls that move three of
// eight tasks (named in a random order) to a random state, with s; it
// returns how many failed with a deadlock (40P01, a 503), and the answers.
// Any other failure fails the test, with what was logged.
func (e *env) deadlocks(t *testing.T, pool *pgxpool.Pool, s *Service, workers, calls int) (int, map[int]int) {
	t.Helper()
	sc := e.newScene(t)
	var tasks []string
	for i := range 8 {
		name := fmt.Sprintf("t%d", i)
		sc.do(mk(name, "v1", ""))
		tasks = append(tasks, name)
	}
	logged := &syncBuffer{}
	runner := call.Runner{DB: pool, Log: slog.New(slog.NewTextHandler(logged, nil))}
	var mu sync.Mutex
	answers := map[int]int{}
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(w), 1))
			for range calls {
				r := e.run(t, &runner, s, sc.project, newKey(), sc.resolved(moves(rng, tasks)))
				mu.Lock()
				answers[r.Status]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	deadlocks := strings.Count(logged.String(), "(SQLSTATE 40P01)")
	if failed := strings.Count(logged.String(), "call failed"); failed != deadlocks {
		t.Fatalf("%d calls failed, %d of them deadlocked: %s", failed, deadlocks, logged)
	}
	return deadlocks, answers
}

// moves are three of tasks, in a random order, each to a random state.
func moves(rng *rand.Rand, tasks []string) []sop {
	var ops []sop
	for _, k := range rng.Perm(len(tasks))[:3] {
		ops = append(ops, tr(tasks[k], []string{"ns", "ip"}[rng.IntN(2)]))
	}
	return ops
}

// quickDeadlocks is a pool on e's database whose sessions find a deadlock
// after 10 ms (1 s by default), as the service's role.
func (e *env) quickDeadlocks(t *testing.T) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `DO $$ BEGIN EXECUTE format('ALTER DATABASE %I SET deadlock_timeout = %L', current_database(), '10ms'); END $$`)
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Eight calls at once, again and again, each moving three of eight tasks
// named in a random order: no deadlock with the keys taken in order. The
// control, in op order, deadlocks: about every second call in the runs so
// far.
func TestRandomMovesDoNotDeadlock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	pool := e.quickDeadlocks(t)
	calls := 25
	if *long {
		calls = 150
	}
	if n, answers := e.deadlocks(t, pool, e.service, 8, calls); n > 0 || answers[200] == 0 {
		t.Fatalf("%d deadlocks; answers %v", n, answers)
	} else {
		t.Logf("in key order: no deadlock in %d calls; answers %v", 8*calls, answers)
	}
	control := New(100)
	control.lock = opOrder(nil)
	n, answers := e.deadlocks(t, pool, control, 8, calls)
	t.Logf("in op order: %d deadlocks in %d calls; answers %v", n, 8*calls, answers)
	if n == 0 {
		t.Fatal("the control did not deadlock")
	}
}
