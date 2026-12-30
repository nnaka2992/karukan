package changes

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/rules"
)

// The order calls commit in: a counter each call takes just before its
// COMMIT. A call that saw another's rows took its number after the other
// committed, so it has the larger one; calls that saw nothing of each
// other may be in either order, and with the right locks they do not
// change each other's answers.

type ticketKey struct{}

// ticketDB begins transactions whose COMMIT first takes a number into the
// context's slot.
type ticketDB struct {
	call.DB
	next *atomic.Int64
}

func (d ticketDB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := d.DB.Begin(ctx)
	return ticketTx{Tx: tx, next: d.next}, err
}

type ticketTx struct {
	pgx.Tx
	next *atomic.Int64
}

func (tx ticketTx) Commit(ctx context.Context) error {
	if slot, ok := ctx.Value(ticketKey{}).(*int64); ok {
		*slot = tx.next.Add(1)
	}
	return tx.Tx.Commit(ctx)
}

// done is an accepted call of a concurrent run.
type done struct {
	ticket  int64
	project rules.ID
	key     pgtype.UUID
	req     Request
	body    []byte
}

// concurrent is a concurrent run's record.
type concurrent struct {
	mu        sync.Mutex
	accepted  []done
	answers   map[string]int
	failures  []string
	snapshots int
	bad       []string
}

func (c *concurrent) fail(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.failures) < 10 {
		c.failures = append(c.failures, fmt.Sprintf(format, args...))
	}
}

// runConcurrently runs two services at once, as two processes would, each
// on a pool of its own with workers sending calls random calls to the
// projects; one statement after another, the oracle judges the whole
// database while they run.
func (e *env) runConcurrently(t *testing.T, services [2]*Service, projects []rules.ID, workers, calls int) *concurrent {
	t.Helper()
	rec := &concurrent{answers: map[string]int{}}
	next := &atomic.Int64{}
	stop := make(chan struct{})
	var monitor sync.WaitGroup
	monitor.Go(func() { e.monitor(t, rec, stop) })
	var wg sync.WaitGroup
	var pools []*pgxpool.Pool
	for p, s := range services {
		pool := connect(t, e.pool.Config().ConnString(), int32(workers))
		pools = append(pools, pool)
		runner := &call.Runner{DB: ticketDB{DB: pool, next: next}, Log: slog.New(slog.NewTextHandler(e.logged, nil))}
		for w := range workers {
			wg.Go(func() {
				e.worker(t, rand.New(rand.NewPCG(uint64(p), uint64(w))), runner, s, projects, calls, rec)
			})
		}
	}
	wg.Wait()
	// The run's connections go now, not when the test ends: the test goes on
	// with other pools (dbtest.TestConnections).
	for _, pool := range pools {
		pool.Close()
	}
	close(stop)
	monitor.Wait()
	return rec
}

// monitor judges the whole database with the oracle until stop: the rules
// and the WIP limits (which do not change while it runs).
func (e *env) monitor(t *testing.T, rec *concurrent, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		rows, err := e.admin.Query(context.WithoutCancel(t.Context()), `SELECT rule || ' ' || coalesce(task::text, '') FROM violations(NULL)
			UNION ALL SELECT rule || ' ' || coalesce(task::text, '') FROM link_violations(NULL)
			UNION ALL SELECT rule || ' ' || coalesce(task::text, '') FROM archive_violations(NULL)
			UNION ALL SELECT 'WIP ' || scope FROM wip_over()`)
		found := collect(t, rows, err)
		rec.mu.Lock()
		rec.snapshots++
		if len(found) > 0 && len(rec.bad) < 10 {
			rec.bad = append(rec.bad, strings.Join(found, ", "))
		}
		rec.mu.Unlock()
	}
}

// worker sends calls random calls, now and then an accepted one again with
// its key.
func (e *env) worker(t *testing.T, rng *rand.Rand, runner *call.Runner, s *Service, projects []rules.ID, calls int, rec *concurrent) {
	g := &gen{rng: rng, fx: e.fx, docP: 0.2}
	var mine []done
	for range calls {
		if len(mine) > 0 && rng.Float64() < 0.05 {
			d := mine[rng.IntN(len(mine))]
			if r := e.run(t, runner, s, d.project, d.key, d.req); r.Status != 200 || !bytes.Equal(r.Body, d.body) {
				rec.fail("sent again: %d %s, first %s", r.Status, r.Body, d.body)
			}
			continue
		}
		project := projects[rng.IntN(len(projects))]
		if d, ok := e.concurrentCall(t, runner, s, project, g.call(e.readState(t, project)), rec); ok {
			mine = append(mine, d)
		}
	}
}

// concurrentCall runs one call of a concurrent run, with a ticket.
func (e *env) concurrentCall(t *testing.T, runner *call.Runner, s *Service, project rules.ID, req Request, rec *concurrent) (done, bool) {
	var ticket int64
	ctx := context.WithValue(context.WithoutCancel(t.Context()), ticketKey{}, &ticket)
	key := newKey()
	c, err := e.prepare(t, s, project, key, req)
	r := runner.Refuse(ctx, err)
	if err == nil {
		r = runner.Run(ctx, c)
	}
	if r.Status >= 500 {
		rec.fail("%d %s", r.Status, r.Body)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.answers[fmt.Sprint(r.Status)]++
	d := done{ticket: ticket, project: project, key: key, req: req, body: r.Body}
	if r.Status == 200 {
		rec.accepted = append(rec.accepted, d)
	}
	return d, r.Status == 200
}

// emptyEnv is a database with the oracle and no rows.
func emptyEnv(t *testing.T) *env {
	t.Helper()
	db := dbtest.New(t)
	dbtest.Oracle(t, db)
	e := &env{adminURL: db, logged: &syncBuffer{}}
	e.admin, e.pool = connect(t, db, 4), connect(t, dbtest.Service(t, db), 4)
	e.runner = &call.Runner{DB: e.pool, Log: slog.New(slog.NewTextHandler(e.logged, nil))}
	e.service = New(100)
	return e
}

// tables are every table a call or the setup writes.
var tables = []string{"content_schemas", "workflows", "versions", "version_states", "transitions", "conditions", "blocked_states",
	"finished_states", "wip_states", "version_depth_limits", "version_sibling_only_dependencies", "projects", "project_wip_limits",
	"global_wip_limits", "project_archive_changes", "documents", "tasks", "task_parents", "task_status", "waits", "wait_closes", "dependency_changes",
	"project_documents", "task_documents", "task_status_documents", "wait_documents", "wait_close_documents",
	"dependency_change_documents", "requests"}

// copyTo copies e's rows of the setup's tables (the first 15) into other,
// in one transaction.
func (e *env) copyTo(t *testing.T, other *env) {
	t.Helper()
	ctx := t.Context()
	from, err := e.admin.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Release()
	to, err := other.admin.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Release()
	if _, err := to.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables[:15] {
		var buf bytes.Buffer
		if _, err := from.Conn().PgConn().CopyTo(ctx, &buf, "COPY "+table+" TO STDOUT"); err != nil {
			t.Fatal(err)
		}
		if _, err := to.Conn().PgConn().CopyFrom(ctx, &buf, "COPY "+table+" FROM STDIN"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := to.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
}

// rowsOf is what digests reads of a table, when not every column: a key's
// created_at is when it was stored, which a replay cannot repeat.
var rowsOf = map[string]string{"requests": "(SELECT key, digest, response FROM requests)"}

// digests are every table's rows, as text.
func (e *env) digests(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, table := range tables {
		var d string
		rows := cmp.Or(rowsOf[table], table)
		if err := e.admin.QueryRow(t.Context(), `SELECT count(*) || ':' || md5(coalesce(string_agg(x::text, '|' ORDER BY x::text), '')) FROM `+rows+` x`).Scan(&d); err != nil {
			t.Fatal(err)
		}
		out = append(out, table+"="+d)
	}
	return out
}

// replayIDs are the ids an accepted call's answer gave, in the order the
// service makes them: the documents in the request's order, then each op's
// records.
func replayIDs(t *testing.T, d done) []pgtype.UUID {
	var a Answer
	if err := json.Unmarshal(d.body, &a); err != nil {
		t.Fatal(err)
	}
	var out []pgtype.UUID
	for _, doc := range d.req.Documents {
		out = append(out, a.Documents[doc.Ref])
	}
	for _, r := range a.Results {
		for _, id := range []*pgtype.UUID{r.Task, r.Status, r.Wait, r.WaitClose, r.DependencyChange} {
			if id != nil {
				out = append(out, *id)
			}
		}
	}
	return out
}

// replay runs the accepted calls one by one, in the order they committed,
// on other, which held the same rows when the run began, with the ids the
// run gave: each must be accepted as it was, and the oracle must find
// nothing after it.
func (e *env) replay(t *testing.T, other *env, accepted []done) (refused int) {
	t.Helper()
	slices.SortFunc(accepted, func(a, b done) int { return int(a.ticket - b.ticket) })
	var ids []pgtype.UUID
	s := New(100)
	s.ids = func(_ context.Context, _ pgx.Tx, n int) ([]pgtype.UUID, error) {
		if n != len(ids) {
			return nil, fmt.Errorf("%d ids asked, %d given", n, len(ids))
		}
		return ids, nil
	}
	for _, d := range accepted {
		ids = replayIDs(t, d)
		if r := other.run(t, other.runner, s, d.project, d.key, d.req); r.Status != 200 || !bytes.Equal(r.Body, d.body) {
			refused++
			t.Logf("replayed: %d %s, first %s", r.Status, r.Body, d.body)
		}
		if found := other.oracleProject(t, d.project); len(found) > 0 {
			t.Errorf("the replay breaks the rules: %v", found)
			return refused
		}
	}
	return refused
}

// replayAll is replay for a control, whose replay may break the rules:
// it counts the calls the replay refuses or answers otherwise.
func (e *env) replayAll(t *testing.T, other *env, accepted []done) (refused int) {
	t.Helper()
	slices.SortFunc(accepted, func(a, b done) int { return int(a.ticket - b.ticket) })
	s := New(100)
	for _, d := range accepted {
		ids := replayIDs(t, d)
		s.ids = func(context.Context, pgx.Tx, int) ([]pgtype.UUID, error) { return ids, nil }
		if r := other.run(t, other.runner, s, d.project, d.key, d.req); r.Status != 200 || !bytes.Equal(r.Body, d.body) {
			refused++
		}
	}
	return refused
}

// Two services at once (the prototype's two processes) send random calls
// to two projects with WIP limits; while they run, the oracle finds no
// violation in any snapshot; the accepted calls, replayed one by one in the
// order they committed into a database that held the same rows when the
// run began, are accepted as they were and leave identical tables.
func TestTwoServicesAtOnce(t *testing.T) {
	t.Parallel()
	workers, calls := 4, 30
	if *long {
		workers, calls = 8, 150
	}
	e := newEnv(t)
	projects := []rules.ID{e.newProject(t), e.newProject(t)}
	e.limit(t, &projects[0], 3)
	e.limit(t, &projects[1], 4)
	e.limit(t, nil, 6)
	other := emptyEnv(t)
	other.fx = e.fx
	e.copyTo(t, other)
	rec := e.runConcurrently(t, [2]*Service{New(100), New(100)}, projects, workers, calls)
	refused := e.replay(t, other, rec.accepted)
	t.Logf("%d calls: %v; %d snapshots of the oracle, %d with violations; %d accepted calls replayed, %d refused",
		2*workers*calls, rec.answers, rec.snapshots, len(rec.bad), len(rec.accepted), refused)
	if len(rec.failures) > 0 || len(rec.bad) > 0 || refused > 0 || rec.answers["200"] == 0 {
		t.Fatalf("failures %q; violations %q", rec.failures, rec.bad)
	}
	if a, b := e.digests(t), other.digests(t); !slices.Equal(a, b) {
		t.Fatalf("the tables differ:\n%s\n%s", strings.Join(a, "\n"), strings.Join(b, "\n"))
	}
	if !slices.ContainsFunc(rec.accepted, func(d done) bool { return d.ticket > 0 }) {
		t.Fatal("no ticket taken")
	}
}

// The control: the second service derives its lock keys another way, so
// the two never wait for each other. The oracle finds violations while they
// run, the replay in commit order refuses calls the run accepted, or a call
// fails on the (task_id, prev_id) unique index (500). Whether two random
// calls meet is up to the scheduler, so it runs up to five times.
func TestTwoServicesWithOtherLockKeysBreakTheRules(t *testing.T) {
	t.Parallel()
	workers, calls := 4, 30
	if *long {
		workers, calls = 8, 150
	}
	// Each run is a subtest, so its databases and pools go when it ends.
	broke := false
	for n := 0; n < 5 && !broke; n++ {
		t.Run(fmt.Sprintf("run %d", n+1), func(t *testing.T) { broke = otherLockKeys(t, workers, calls) })
	}
	if !broke {
		t.Fatal("the control broke no rule")
	}
}

// otherLockKeys runs the control once and reports whether it broke a rule.
func otherLockKeys(t *testing.T, workers, calls int) bool {
	e := newEnv(t)
	projects := []rules.ID{e.newProject(t), e.newProject(t)}
	other := emptyEnv(t)
	other.fx = e.fx
	e.copyTo(t, other)
	control := New(100)
	control.key = highKey
	rec := e.runConcurrently(t, [2]*Service{New(100), control}, projects, workers, calls)
	refused := e.replayAll(t, other, rec.accepted)
	t.Logf("%d calls: %v; %d snapshots of the oracle, %d with violations; %d accepted calls replayed, %d refused",
		2*workers*calls, rec.answers, rec.snapshots, len(rec.bad), len(rec.accepted), refused)
	return len(rec.bad) > 0 || refused > 0 || rec.answers["500"] > 0
}
