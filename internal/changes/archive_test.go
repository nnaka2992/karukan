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
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/idempotency"
	"github.com/nnaka2992/karukan/internal/rules"
)

// archiveCall is an archive or an unarchive of a project, as internal/api
// makes it.
func archiveCall(project rules.ID, archive bool, key pgtype.UUID) call.Call {
	return call.Call{Key: key.String(), Digest: idempotency.Digest(fmt.Sprintf("archive %v %s", archive, idText(project)), []byte("{}")),
		Lock: New(100).LockArchive(project),
		Body: func(ctx context.Context, tx pgx.Tx) (int, any, error) {
			made, err := Archive(ctx, tx, project, archive)
			return 201, map[string]pgtype.UUID{"id": made}, err
		}}
}

// lockedBy is c with other locks: a control.
func lockedBy(c call.Call, lock func(context.Context, pgx.Tx) error) call.Call {
	c.Lock = lock
	return c
}

// projectOnly takes a project's lock, exclusive, and not the WIP lock.
func projectOnly(project rules.ID) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		return queries.LockExclusive(ctx, tx, New(100).projectKey(project))
	}
}

// archive archives or unarchives a project.
func (e *env) archive(t tb, project rules.ID, archive bool) call.Response {
	t.Helper()
	return e.runner.Run(context.WithoutCancel(t.Context()), archiveCall(project, archive, newKey()))
}

// code is an answer in short form: its status, and a problem's code.
func code(o outcome) string {
	return strings.TrimSpace(fmt.Sprintf("%d %s", o.status, o.problem.Code))
}

// checkArchive archives or unarchives a project, which must answer want, and
// write rows only when it is taken.
func (e *env) checkArchive(t *testing.T, project rules.ID, archive bool, want string) {
	t.Helper()
	before := e.counts(t)
	if got := code(read(t, e.archive(t, project, archive))); got != want || (e.counts(t) != before) != (want == "201") {
		t.Fatalf("archive %v: %s, want %s", archive, got, want)
	}
}

// A project is archived while its latest change is an archive. Meanwhile
// every operation is refused, before its records and its rules are looked
// at, and an accepted call sent again gets its stored answer. A change that
// repeats the current one, and one of no project, are refused. A refused
// call writes nothing (scene.do), and the oracle finds no row made while the
// project was archived.
func TestArchiveKnownAnswers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := e.newScene(t)
	check := func(project rules.ID, archive bool, want string) {
		t.Helper()
		e.checkArchive(t, project, archive, want)
	}
	check(rules.ID(newKey().Bytes), true, "404 PROJECT_NOT_FOUND")
	check(rules.ID(newKey().Bytes), false, "404 PROJECT_NOT_FOUND")
	check(sc.project, false, "409 PROJECT_NOT_ARCHIVED")
	sc.do(mk("T", "v1", ""), mk("U", "v1", ""), mk("V", "v1", ""), dep("$U", "$T"), tr("$T", "ip"))
	sc.do(tr("T", "pd"), ow("T"))
	key, req := newKey(), sc.request([]sop{tr("V", "ip")})
	first := e.run(t, e.runner, e.service, sc.project, key, req)
	check(sc.project, true, "201")
	check(sc.project, true, "409 PROJECT_ALREADY_ARCHIVED")
	stale := tr("V", "ns")
	stale.IfStatus = str(idText(sc.project))
	for _, ops := range [][]sop{{mk("N", "v1", "")}, {tr("V", "ns")}, {mv("V", "v2", "")}, {ow("T")}, {cw("T", 0)}, {dep("V", "U")}, {undep("U", "T")},
		{tr("project", "ns")}, {stale}, {tr("V", "cp")}} {
		if got := code(sc.do(ops...)); got != "409 PROJECT_ARCHIVED" {
			t.Fatalf("%s: %s", show(ops), got)
		}
	}
	attach := att(Target{Kind: str("project"), ID: str("project")}, sc.doc("d", "project"))
	if got := code(sc.do(attach)); got != "409 PROJECT_ARCHIVED" {
		t.Fatalf("a document of the project: %s", got)
	}
	if again := e.run(t, e.runner, e.service, sc.project, key, req); first.Status != 200 || again.Status != 200 || string(again.Body) != string(first.Body) {
		t.Fatalf("sent again: %d %s, first %d %s", again.Status, again.Body, first.Status, first.Body)
	}
	check(sc.project, false, "201")
	check(sc.project, false, "409 PROJECT_NOT_ARCHIVED")
	if o := sc.do(tr("V", "ns")); o.status != 200 {
		t.Fatalf("unarchived: %s", o.body)
	}
	check(sc.project, true, "201")
	if len(sc.mismatches) > 0 || sc.oracle() != "clean" {
		t.Fatalf("%q; the oracle: %s", sc.mismatches, sc.oracle())
	}
}

// The tasks of an archived project leave the global count and come back
// with it. No limit refuses the unarchive, though both counts are then over
// theirs: only a call that raises one is refused.
func TestArchivedTasksAreNotWIP(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p, q := &answers{scene: e.newScene(t)}, &answers{scene: e.newScene(t)}
	archive := func(archive bool) {
		t.Helper()
		if r := e.archive(t, p.project, archive); r.Status != 201 {
			t.Fatalf("archive %v: %d %s", archive, r.Status, r.Body)
		}
	}
	p.check("A and B run in P, C waits", "200", mk("A", "vi", ""), mk("B", "vi", ""), mk("C", "v1", ""))
	q.check("three tasks in Q", "200", mk("X", "v1", ""), mk("Y", "v1", ""), mk("Z", "v1", ""))
	e.limit(t, nil, 2)
	e.limit(t, &p.project, 1)
	q.check("X in progress: 2 run in P", "422 WIP_GLOBAL", tr("X", "ip"))
	archive(true)
	q.check("X in progress: P is archived", "200", tr("X", "ip"))
	q.check("Y in progress: the limit's last place", "200", tr("Y", "ip"))
	q.check("Z in progress: over", "422 WIP_GLOBAL", tr("Z", "ip"))
	archive(false)
	o := q.do(tr("Z", "ip"))
	if len(o.violations) != 1 || *o.violations[0].Count != 5 || *o.violations[0].Limit != 2 {
		t.Fatalf("Z in progress, P unarchived: %s", o.body)
	}
	p.check("C in progress: both counts are over", "422 WIP_GLOBAL,WIP_PROJECT", tr("C", "ip"))
	p.check("net zero while over: A out, C in", "200", tr("A", "ns"), tr("C", "ip"))
	p.check("lowering while over: B out", "200", tr("B", "ns"))
	for _, a := range []*answers{p, q} {
		if len(a.failed) > 0 || len(a.mismatches) > 0 || a.oracle() != "clean" {
			t.Errorf("failed %q; the oracle and the rows: %q; the oracle: %s", a.failed, a.mismatches, a.oracle())
		}
	}
}

// An archive and an unarchive hold two locks: the project's, exclusive, and
// the WIP lock.
func TestTheLocksOfAnArchive(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := e.newProject(t)
	want := []lock{{"ExclusiveLock", fmt.Sprint(-taskKey(project) - 1)}, {"ExclusiveLock", "1464422448,0"}}
	for _, archive := range []bool{true, false} {
		runner, held := e.watchLocks(t)
		r := runner.Run(t.Context(), archiveCall(project, archive, newKey()))
		slices.SortFunc(*held, func(a, b lock) int { return strings.Compare(a.key, b.key) })
		if r.Status != 201 || !slices.Equal(*held, want) {
			t.Errorf("archive %v: %d; held %v, want %v", archive, r.Status, *held, want)
		}
	}
}

// Every statement of an archive, failing, fails it: 500, nothing written,
// the error logged.
func TestAFailedArchiveWritesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := e.newProject(t)
	before := e.counts(t)
	names := []string{"LockExclusive", "LockWIP", "ProjectArchived", "InsertArchiveChange"}
	for _, name := range names {
		runner := *e.runner
		runner.DB = faultyDB{DB: e.pool, name: name}
		if r := runner.Run(t.Context(), archiveCall(project, true, newKey())); r.Status != 500 || e.counts(t) != before {
			t.Errorf("%s failing: %d %s", name, r.Status, r.Body)
		}
	}
	if n := strings.Count(e.logged.String(), errFault.Error()); n != len(names) {
		t.Fatalf("logged %d failures: %s", n, e.logged)
	}
}

// A change sent while an archive of its project has not committed waits for
// the project's lock and is refused, whether it takes that lock shared or
// exclusive. The control takes no lock: it does not see the archive, and
// writes into the archived project.
func TestAChangeWaitsForAnArchive(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	services := controls()
	for _, c := range []struct {
		service              string
		op                   sop
		waited, want, oracle string
	}{
		{"service", tr("T", "ip"), "advisory", "409 PROJECT_ARCHIVED", "clean"},
		{"service", dep("T", "U"), "advisory", "409 PROJECT_ARCHIVED", "clean"},
		{"no project or task lock", tr("T", "cx"), "", "200", "VIOLATED ARCHIVED_WRITE T"},
		{"no project or task lock", dep("T", "U"), "", "200", "VIOLATED ARCHIVED_WRITE T"},
	} {
		sc := e.newScene(t)
		sc.do(mk("T", "v1", ""), mk("U", "v1", ""))
		change := e.racerCall(t, sc.project, racer{s: services[c.service], key: newKey(), req: sc.request([]sop{c.op})})
		res := e.raceCalls(t, archiveCall(sc.project, true, newKey()), change)
		if res.waited != c.waited || res.a.status != 201 || code(res.b) != c.want || sc.oracle() != c.oracle {
			t.Errorf("%s with %s: waited for %q; %s and %s; the oracle: %s", *c.op.Op, c.service, res.waited, res.a.body, res.b.body, sc.oracle())
		}
	}
}

// An archive sent while a change of its project has not committed waits for
// it, and comes after it: both are taken.
func TestAnArchiveWaitsForAChange(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, ops := range [][]sop{{tr("T", "cx")}, {dep("T", "U")}} {
		sc := e.newScene(t)
		sc.do(mk("T", "v1", ""), mk("U", "v1", ""))
		res := e.raceCalls(t, e.racerCall(t, sc.project, racer{s: e.service, key: newKey(), req: sc.request(ops)}), archiveCall(sc.project, true, newKey()))
		if res.waited != "advisory" || res.a.status != 200 || res.b.status != 201 || sc.oracle() != "clean" {
			t.Errorf("waited for %q; %s and %s; the oracle: %s", res.waited, res.a.body, res.b.body, sc.oracle())
		}
	}
}

// Two archives of one project at once: the second waits, and repeats the
// first (409), or with the first's key gets its answer. The control takes no
// lock, and archives the project twice.
func TestTwoArchivesAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, c := range []struct {
		name             string
		sameKey, control bool
		want, oracle     string
	}{
		{"two keys", false, false, "409 PROJECT_ALREADY_ARCHIVED", "clean"},
		{"one key", true, false, "201", "clean"},
		{"no lock", false, true, "201", "VIOLATED ARCHIVE_ALTERNATION"},
	} {
		sc := e.newScene(t)
		a, b := archiveCall(sc.project, true, newKey()), archiveCall(sc.project, true, newKey())
		if c.sameKey {
			b = a
		}
		if c.control {
			b = lockedBy(b, nil)
		}
		res := e.raceCalls(t, a, b)
		if (res.waited == "advisory") == c.control || res.a.status != 201 || code(res.b) != c.want || (res.a.body == res.b.body) != c.sameKey || sc.oracle() != c.oracle {
			t.Errorf("%s: waited for %q; %s and %s; the oracle: %s", c.name, res.waited, res.a.body, res.b.body, sc.oracle())
		}
	}
}

// A call of another project that raises the global count at its limit, while
// an archive or an unarchive has not committed, waits for the WIP lock and
// counts after it: the archived tasks are out of the count, the unarchived
// ones in it. The control's archive takes the project's lock alone, and the
// call counts without it.
func TestAGlobalCountWaitsForAnArchive(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		archive      bool
		locks        func(rules.ID) func(context.Context, pgx.Tx) error
		waited, want string
	}{
		{"an archive", true, New(100).LockArchive, "advisory", "200"},
		{"an unarchive", false, New(100).LockArchive, "advisory", "422"},
		{"an archive without the WIP lock", true, projectOnly, "", "422"},
		{"an unarchive without the WIP lock", false, projectOnly, "", "200"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			p, q := e.newScene(t), e.newScene(t)
			p.do(mk("A", "vi", ""))
			q.do(mk("X", "v1", ""))
			e.limit(t, nil, 1)
			if !c.archive {
				e.checkArchive(t, p.project, true, "201")
			}
			first := lockedBy(archiveCall(p.project, c.archive, newKey()), c.locks(p.project))
			res := e.raceCalls(t, first, e.racerCall(t, q.project, racer{s: e.service, key: newKey(), req: q.request([]sop{tr("X", "ip")})}))
			if res.waited != c.waited || res.a.status != 201 || code(res.b) != c.want {
				t.Errorf("waited for %q; %s and %s", res.waited, res.a.body, res.b.body)
			}
		})
	}
}

// The control of the lock order: an archive that takes the WIP lock before
// the project's, and a call of the project that raises the count, each
// hold what the other asks for. PostgreSQL finds the deadlock, and one
// fails with 503.
func TestTheWIPLockBeforeTheProjectsDeadlocks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := e.newScene(t)
	sc.do(mk("T", "v1", ""))
	changeHas, archiveHas := make(chan struct{}), make(chan struct{})
	s := New(100)
	s.raise = func(ctx context.Context, tx pgx.Tx, s *Service, w *work, res rules.Result) (int, any, error) {
		close(changeHas)
		<-archiveHas
		return lockThenCount(ctx, tx, s, w, res)
	}
	archive := lockedBy(archiveCall(sc.project, true, newKey()), func(ctx context.Context, tx pgx.Tx) error {
		err := queries.LockWIP(ctx, tx)
		close(archiveHas)
		<-changeHas
		if err == nil {
			err = queries.LockExclusive(ctx, tx, s.projectKey(sc.project))
		}
		return err
	})
	change := e.racerCall(t, sc.project, racer{s: s, key: newKey(), req: sc.request([]sop{tr("T", "ip")})})
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	for i, c := range []call.Call{change, archive} {
		wg.Go(func() { statuses[i] = e.runner.Run(context.WithoutCancel(t.Context()), c).Status })
	}
	wg.Wait()
	if (statuses[0] == 503) == (statuses[1] == 503) || !strings.Contains(e.logged.String(), "40P01") {
		t.Fatalf("the control: %v; logged %s", statuses, e.logged)
	}
}

// randomArchiveOrChange is, at random, an archive or an unarchive of sc's
// project, a dependency added or removed between two of tasks, or moves of
// three.
func (e *env) randomArchiveOrChange(t *testing.T, rng *rand.Rand, sc *scene, tasks []string) call.Call {
	t.Helper()
	ops := moves(rng, tasks)
	switch x := rng.IntN(10); {
	case x < 3:
		return archiveCall(sc.project, rng.IntN(2) == 0, newKey())
	case x < 5:
		pair, op := rng.Perm(len(tasks)), []func(string, string) sop{dep, undep}[rng.IntN(2)]
		ops = []sop{op(tasks[pair[0]], tasks[pair[1]])}
	}
	return e.racerCall(t, sc.project, racer{s: e.service, key: newKey(), req: sc.resolved(ops)})
}

// Eight workers at once move the tasks of two projects, add and remove
// their dependencies, and archive and unarchive both: no call deadlocks or
// fails otherwise, and the oracle finds no row made in an archived project.
func TestArchivesAtOnceWithChanges(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	logged := &syncBuffer{}
	runner := &call.Runner{DB: e.quickDeadlocks(t), Log: slog.New(slog.NewTextHandler(logged, nil))}
	tasks, scenes := []string{"T0", "T1", "T2", "T3"}, []*scene{e.newScene(t), e.newScene(t)}
	for _, sc := range scenes {
		sc.do(mk("T0", "v1", ""), mk("T1", "v1", ""), mk("T2", "v1", ""), mk("T3", "v1", ""))
	}
	e.limit(t, nil, 5)
	calls := 25
	if *long {
		calls = 150
	}
	var mu sync.Mutex
	answers := map[string]int{}
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(w), 2))
			for range calls {
				c := e.randomArchiveOrChange(t, rng, scenes[rng.IntN(len(scenes))], tasks)
				got := code(read(t, runner.Run(context.WithoutCancel(t.Context()), c)))
				mu.Lock()
				answers[got]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	t.Logf("answers %v", answers)
	if a, b := scenes[0].oracle(), scenes[1].oracle(); a != "clean" || b != "clean" {
		t.Errorf("the oracle: %s; %s", a, b)
	}
	if logged.String() != "" || answers["200"] == 0 || answers["201"] == 0 || answers["409 PROJECT_ARCHIVED"] == 0 {
		t.Fatalf("answers %v; logged %s", answers, logged)
	}
}
