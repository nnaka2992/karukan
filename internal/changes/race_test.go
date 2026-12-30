package changes

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/rules"
)

// The races are made, not hoped for: the first call holds its transaction
// open once its rows and key are written (call.Runner's Hold), the second
// starts then, and the first commits only once the database shows the
// second waiting for a lock, or once the second has ended (a control that
// takes no lock the first holds). No test sleeps.

// racer is one call of a race: its service, key and request; viaBody
// takes the locks in the body, after the key is looked up (a control).
type racer struct {
	s       *Service
	key     pgtype.UUID
	req     Request
	viaBody bool
}

// raced is a race's outcome: both answers, and the lock the second waited
// for ("": none, it ended first).
type raced struct {
	a, b   outcome
	waited string
}

// race runs a, and b once a holds its transaction open.
func (e *env) race(t *testing.T, project rules.ID, a, b racer) raced {
	t.Helper()
	return e.raceCalls(t, e.racerCall(t, project, a), e.racerCall(t, project, b))
}

// raceCalls is race of two calls of any kind.
func (e *env) raceCalls(t *testing.T, callA, callB call.Call) raced {
	t.Helper()
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	first := *e.runner
	first.Hold = func(context.Context) { close(held); <-release }
	ra, rb := make(chan call.Response, 1), make(chan call.Response, 1)
	ctx := context.WithoutCancel(t.Context())
	go func() { ra <- first.Run(ctx, callA) }()
	select {
	case <-held:
	case r := <-ra:
		t.Fatalf("the first call ended without holding: %d %s", r.Status, r.Body)
	}
	go func() { rb <- e.runner.Run(ctx, callB) }()
	waited, done := e.waitOrEnd(t, rb)
	once.Do(func() { close(release) })
	if done == nil {
		r := <-rb
		done = &r
	}
	return raced{a: read(t, <-ra), b: read(t, *done), waited: waited}
}

// racerCall is r's call.
func (e *env) racerCall(t *testing.T, project rules.ID, r racer) call.Call {
	t.Helper()
	c, err := e.prepare(t, r.s, project, r.key, r.req)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if r.viaBody {
		lock, body := c.Lock, c.Body
		c.Lock = nil
		c.Body = func(ctx context.Context, tx pgx.Tx) (int, any, error) {
			if err := lock(ctx, tx); err != nil {
				return 0, nil, err
			}
			return body(ctx, tx)
		}
	}
	return c
}

// waitOrEnd waits until a session of e's database waits for a lock (its
// kind), or the call whose answer done brings ends (then that answer).
func (e *env) waitOrEnd(t *testing.T, done <-chan call.Response) (string, *call.Response) {
	t.Helper()
	for {
		select {
		case r := <-done:
			return "", &r
		default:
		}
		var waits []string
		rows, err := e.admin.Query(t.Context(), `SELECT wait_event FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`)
		if waits = collect(t, rows, err); len(waits) > 0 {
			return waits[0], nil
		}
	}
}

// raceScene is a scene made ready for a race, and the race's two calls.
type raceScene struct {
	label  string
	setup  func(sc *scene)
	a, b   []sop
	sameAs bool // b is a with a's key
}

func (e *env) runRace(t *testing.T, r raceScene, sa, sb *Service) (raced, *scene) {
	t.Helper()
	sc := e.newScene(t)
	r.setup(sc)
	a := racer{s: sa, key: newKey(), req: sc.request(r.a)}
	b := racer{s: sb, key: newKey(), req: sc.request(r.b)}
	if r.sameAs {
		b.key, b.req = a.key, a.req
	}
	return e.race(t, sc.project, a, b), sc
}

// The races of the prototype (exp.go's cmdRace R1, R3 and R4, and the
// dependency added while its task starts). Each runs as the service does
// (the second waits for an advisory lock, and the project keeps the rules)
// and with each control, which must break a rule or fail on the
// (task_id, prev_id) unique index.
var races = []raceScene{
	{label: "two waits of one task closed at once",
		setup: func(sc *scene) {
			sc.do(mk("T", "v1", ""), tr("$T", "ip"))
			sc.do(tr("T", "pd"), ow("T"), ow("T"))
		}, a: []sop{cw("T", 0)}, b: []sop{cw("T", 1)}},
	{label: "a dependency added while its task starts",
		setup: func(sc *scene) { sc.do(mk("X", "v1", ""), mk("Y", "v1", ""), tr("$Y", "ip")) },
		a:     []sop{tr("X", "ip")}, b: []sop{dep("X", "Y")}},
	{label: "a cycle closed from both sides",
		setup: func(sc *scene) { sc.do(mk("A", "v1", ""), mk("B", "v1", "")) },
		a:     []sop{dep("A", "B")}, b: []sop{dep("B", "A")}},
	{label: "a child created while its parent is cancelled",
		setup: func(sc *scene) { sc.do(mk("P", "v1", "")) },
		a:     []sop{tr("P", "cx")}, b: []sop{mk("C", "v1", "P")}},
}

// neighbourRaces are races between a task and its dependent or parent,
// which only the locks of the dependents and the parent of a task whose
// state changes serialize (workflow bt, where a finished task can reopen).
var neighbourRaces = []raceScene{
	{label: "a child reopens while its parent finishes",
		setup: func(sc *scene) {
			sc.do(mk("P", "b1", ""), mk("C", "b1", "$P"), tr("$P", "dg"), tr("$C", "dg"))
			sc.do(tr("C", "fi"))
		}, a: []sop{tr("P", "fi")}, b: []sop{tr("C", "dg")}},
	{label: "a dependency reopens while its dependent starts",
		setup: func(sc *scene) {
			sc.do(mk("X", "b1", ""), mk("D", "b1", ""), dep("$X", "$D"), tr("$D", "dg"))
			sc.do(tr("D", "fi"))
		}, a: []sop{tr("X", "dg")}, b: []sop{tr("D", "dg")}},
}

// writtenOnly locks the project and the tasks a call writes, not their
// dependents and parents: the control.
func writtenOnly(ctx context.Context, tx pgx.Tx, s *Service, c *Changes) error {
	if err := queries.LockShared(ctx, tx, -s.key(c.project)-1); err != nil {
		return err
	}
	var keys []int64
	for _, o := range c.ops {
		keys = append(keys, s.key(o.task.ID))
	}
	slices.Sort(keys)
	for _, k := range slices.Compact(keys) {
		if err := queries.LockExclusive(ctx, tx, k); err != nil {
			return err
		}
	}
	return nil
}

func TestTheNeighboursAreLocked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	written := New(100)
	written.lock = writtenOnly
	for _, r := range neighbourRaces {
		for name, s := range map[string]*Service{"service": e.service, "the written tasks only": written} {
			res, sc := e.runRace(t, r, e.service, s)
			if err := judgeRace(name, res, sc); err != "" {
				t.Errorf("%s with %s: %s", r.label, name, err)
			}
		}
	}
}

// controls are the services the races run with: as the service does, and
// the controls.
func controls() map[string]*Service {
	none := New(100)
	none.lock = func(context.Context, pgx.Tx, *Service, *Changes) error { return nil }
	other := New(100)
	other.key = highKey
	return map[string]*Service{"service": New(100), "no project or task lock": none, "another key derivation": other}
}

// highKey derives a record's lock key from the first 8 bytes of its id: a
// derivation another than the service's.
func highKey(id rules.ID) int64 {
	return taskKey(rules.ID(append(id[8:], id[:8]...)))
}

func TestRaces(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	services := controls()
	for _, r := range races {
		for _, name := range []string{"service", "no project or task lock", "another key derivation"} {
			res, sc := e.runRace(t, r, services["service"], services[name])
			if err := judgeRace(name, res, sc); err != "" {
				t.Errorf("%s with %s: %s", r.label, name, err)
			}
		}
	}
}

// judgeRace says what is wrong with a race's outcome: as the service does,
// the second waits for an advisory lock and is refused, and the project
// keeps the rules; a control breaks a rule or fails on the unique index.
func judgeRace(name string, res raced, sc *scene) string {
	broken := sc.oracle() != "clean" || res.b.status == 500
	if name == "service" && (res.waited != "advisory" || broken || res.a.status != 200 || res.b.status != 422) {
		return fmt.Sprintf("the second waited for %q; %d and %s; the oracle: %s", res.waited, res.a.status, res.b.body, sc.oracle())
	}
	if name != "service" && !broken {
		return fmt.Sprintf("%d and %d %s; the oracle: %s", res.a.status, res.b.status, res.b.body, sc.oracle())
	}
	return ""
}

// The same transition twice at once (two keys): the second waits for the
// task's lock and then breaks W2. Without the locks, it waits on the
// (task_id, prev_id) unique index instead and fails there: a 500, logged.
func TestTheSameTransitionTwiceAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// Cancelled, which no WIP counts: no WIP lock either.
	r := raceScene{setup: func(sc *scene) { sc.do(mk("T", "v1", "")) }, a: []sop{tr("T", "cx")}, b: []sop{tr("T", "cx")}}
	services := controls()
	res, sc := e.runRace(t, r, services["service"], services["service"])
	if res.waited != "advisory" || res.a.status != 200 || sc.verdict(res.b) != "422 W2 T" {
		t.Fatalf("waited for %q; %d, %s", res.waited, res.a.status, res.b.body)
	}
	res, sc = e.runRace(t, r, services["service"], services["no project or task lock"])
	if res.waited != "transactionid" || res.a.status != 200 || res.b.status != 500 || !strings.Contains(e.logged.String(), "task_status_task_id_prev_id_key") {
		t.Fatalf("without the locks: waited for %q; %d, %s; logged %s", res.waited, res.a.status, res.b.body, e.logged)
	}
	if sc.oracle() != "clean" {
		t.Fatalf("the oracle: %s", sc.oracle())
	}
}

// The WIP lock: two calls that raise the count at its limit at once. The
// second waits for the WIP lock and counts after it: refused. The control
// that counts before the lock accepts both, over the limit.
func TestTwoRaisesAtTheLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	before := New(100)
	before.raise = countThenLock
	for _, c := range []struct {
		name string
		s    *Service
	}{{"service", e.service}, {"counting before the WIP lock", before}} {
		sc := e.newScene(t)
		sc.do(mk("T1", "v1", ""), mk("T2", "v1", ""))
		e.limit(t, &sc.project, 1)
		res := e.race(t, sc.project, racer{s: e.service, key: newKey(), req: sc.request([]sop{tr("T1", "ip")})},
			racer{s: c.s, key: newKey(), req: sc.request([]sop{tr("T2", "ip")})})
		over := e.over(t)
		if c.name == "service" && (res.waited != "advisory" || res.a.status != 200 || sc.verdict(res.b) != "422 WIP_PROJECT" || len(over) > 0) {
			t.Errorf("%s: waited for %q; %d and %s; over %v", c.name, res.waited, res.a.status, res.b.body, over)
		}
		if c.name != "service" && (res.b.status != 200 || len(over) == 0) {
			t.Errorf("%s: %d and %s; over %v", c.name, res.a.status, res.b.body, over)
		}
	}
}

// over are the scopes above their limits, by the oracle.
func (e *env) over(t tb) []string {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `SELECT scope || ' ' || cnt || '>' || lim FROM wip_over()`)
	return collect(t, rows, err)
}

// countThenLock is the WIP step counting before the WIP lock: the control.
func countThenLock(ctx context.Context, tx pgx.Tx, s *Service, w *work, res rules.Result) (int, any, error) {
	over, err := w.overLimits(ctx, tx, res.WIP)
	if err == nil {
		err = queries.LockWIP(ctx, tx)
	}
	if err != nil {
		return 0, nil, err
	}
	return 0, call.Relook(func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if len(over) > 0 {
			return 0, nil, problem.Rules(over)
		}
		return s.write(ctx, tx, w, res)
	}), nil
}

// noRelook is the WIP step without the key looked up again after the WIP
// lock: the control.
func noRelook(ctx context.Context, tx pgx.Tx, s *Service, w *work, res rules.Result) (int, any, error) {
	if err := queries.LockWIP(ctx, tx); err != nil {
		return 0, nil, err
	}
	return s.writeUnder(ctx, tx, w, res)
}

// The same call twice at once with one key: the second answers as the
// first, and the first's rows are the only ones. With a task's lock, the
// second waits for it and then finds the key; the control that looks the
// key up before the locks breaks W2 instead. With no task's lock (a task
// created at the WIP limit's last place), the second waits for the WIP lock
// and finds the key looking it up again; the control that does not look it
// up again is refused for the limit.
func TestTheSameCallTwiceAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	once := New(100)
	once.raise = noRelook
	for _, c := range []struct {
		name    string
		s       *Service
		viaBody bool
		ops     []sop
		want    string
	}{
		{"a transition", e.service, false, []sop{tr("T", "ip")}, "200"},
		{"a transition, the key looked up before the locks", e.service, true, []sop{tr("T", "ip")}, "422 W2 T"},
		{"a task created at the limit", e.service, false, []sop{mk("Q", "vi", "")}, "200"},
		{"a task created at the limit, the key not looked up again", once, false, []sop{mk("Q", "vi", "")}, "422 WIP_PROJECT"},
	} {
		sc := e.newScene(t)
		sc.do(mk("T", "v1", ""), mk("U", "vi", ""))
		e.limit(t, &sc.project, 2)
		before := e.counts(t)
		key, req := newKey(), sc.request(c.ops)
		res := e.race(t, sc.project, racer{s: e.service, key: key, req: req}, racer{s: c.s, key: key, req: req, viaBody: c.viaBody})
		if got := sc.verdict(res.b); res.waited != "advisory" || res.a.status != 200 || got != c.want || (got == "200" && res.a.body != res.b.body) {
			t.Errorf("%s: waited for %q; %s and %s", c.name, res.waited, res.a.body, res.b.body)
		}
		if e.counts(t) == before {
			t.Errorf("%s: nothing written", c.name)
		}
	}
}
