package changes

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/rules"
	"github.com/nnaka2992/karukan/internal/store"
)

// A statement that fails: the query of internal/store that name names
// fails before it reaches the database.

var errFault = errors.New("the statement failed")

func hit(name, sql string) bool {
	return strings.Contains(sql, "-- name: "+name+" ")
}

type faultRow struct{}

func (faultRow) Scan(...any) error { return errFault }

// faulty is a store.DBTX whose statement name fails, or, with before,
// runs after before.
type faulty struct {
	store.DBTX
	name   string
	before func()
}

func (f faulty) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if hit(f.name, sql) {
		return pgconn.CommandTag{}, errFault
	}
	return f.DBTX.Exec(ctx, sql, args...)
}

func (f faulty) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if hit(f.name, sql) && f.before != nil {
		f.before()
	} else if hit(f.name, sql) {
		return nil, errFault
	}
	return f.DBTX.Query(ctx, sql, args...)
}

func (f faulty) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if hit(f.name, sql) {
		return faultRow{}
	}
	return f.DBTX.QueryRow(ctx, sql, args...)
}

// faultyTx is a transaction whose statement name fails.
type faultyTx struct {
	pgx.Tx
	f faulty
}

func (tx faultyTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return tx.f.Exec(ctx, sql, args...)
}

func (tx faultyTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return tx.f.Query(ctx, sql, args...)
}

func (tx faultyTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return tx.f.QueryRow(ctx, sql, args...)
}

// faultyDB begins faulty transactions.
type faultyDB struct {
	call.DB
	name   string
	before func()
}

func (d faultyDB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := d.DB.Begin(ctx)
	return faultyTx{Tx: tx, f: faulty{DBTX: tx, name: d.name, before: d.before}}, err
}

// Every statement a call runs, failing, fails the call: 500, nothing
// written, the error logged. A call that takes no lock (the control) gets
// to the reads the locks also make.
func TestAFailedStatementWritesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	noLocks := controls()["no project or task lock"]
	sc := e.newScene(t)
	sc.do(mk("P", "v1", ""), mk("T", "v1", "$P"), mk("U", "v1", ""), tr("$U", "ip"))
	sc.do(tr("U", "pd"), ow("U"), dep("T", "U"))
	e.limit(t, &sc.project, 5)
	e.limit(t, nil, 9)
	sc.doc("d1", "task")
	withDoc := sc.request([]sop{withDocs(mk("N", "v1", "P"), "d1")})
	var change string
	if err := e.admin.QueryRow(t.Context(), `SELECT id::text FROM dependency_changes`).Scan(&change); err != nil {
		t.Fatal(err)
	}
	attach := func(tg Target) Request {
		sc.doc("d1", *tg.Kind)
		return sc.request([]sop{att(tg, "d1")})
	}
	for _, c := range []struct {
		name string
		s    *Service
		req  Request
	}{
		{"LockShared", e.service, sc.request([]sop{tr("T", "ip")})},
		{"LockExclusive", e.service, sc.request([]sop{tr("T", "ip")})},
		{"Neighbours", e.service, sc.request([]sop{tr("T", "ip")})},
		{"Neighbours", noLocks, sc.request([]sop{tr("T", "ip")})},
		{"ProjectArchived", e.service, sc.request([]sop{tr("T", "ip")})},
		{"Ancestors", e.service, sc.request([]sop{mk("N", "v1", "T")})},
		{"Related", e.service, sc.request([]sop{tr("T", "ip")})},
		{"LoadTasks", e.service, sc.request([]sop{tr("T", "ip")})},
		{"LoadWaits", e.service, sc.request([]sop{cw("U", 0)})},
		{"LoadVersions", e.service, sc.request([]sop{tr("T", "ip")})},
		{"StatusInProject", e.service, attach(Target{Kind: str("status"), ID: str(sc.status("T"))})},
		{"WaitInProject", e.service, attach(Target{Kind: str("wait"), ID: str("w:U:0")})},
		{"WaitCloseInProject", e.service, attach(Target{Kind: str("wait_close"), ID: str("w:U:0")})},
		{"DependencyChangeInProject", e.service, attach(Target{Kind: str("dependency_change"), ID: &change})},
		{"LockWIP", e.service, sc.request([]sop{tr("P", "ip")})},
		{"WIPLimits", e.service, sc.request([]sop{tr("P", "ip")})},
		{"WIPLimits", e.service, sc.request([]sop{tr("P", "ip"), tr("T", "cp")})},
		{"ProjectWIP", e.service, sc.request([]sop{tr("P", "ip")})},
		{"GlobalWIP", e.service, sc.request([]sop{tr("P", "ip")})},
		{"NewIDs", e.service, sc.request([]sop{tr("T", "cx")})},
		{"InsertDocuments", e.service, withDoc},
		{"InsertTasks", e.service, sc.request([]sop{mk("N", "v1", "")})},
		{"InsertTaskParents", e.service, sc.request([]sop{mk("N", "v1", "P")})},
		{"InsertStatuses", e.service, sc.request([]sop{tr("T", "cx")})},
		{"InsertWaits", e.service, sc.request([]sop{ow("U")})},
		{"InsertWaitCloses", e.service, sc.request([]sop{cw("U", 0), tr("U", "ip")})},
		{"InsertDependencyChanges", e.service, sc.request([]sop{undep("T", "U")})},
		{"InsertLinks", e.service, withDoc},
	} {
		before := e.counts(t)
		runner := *e.runner
		runner.DB = faultyDB{DB: e.pool, name: c.name}
		if r := e.run(t, &runner, c.s, sc.project, newKey(), c.req); r.Status != 500 || e.counts(t) != before {
			t.Errorf("%s failing: %d %s", c.name, r.Status, r.Body)
		}
	}
	if n := strings.Count(e.logged.String(), errFault.Error()); n != 28 {
		t.Fatalf("logged %d failures: %s", n, e.logged)
	}
	c, err := Read(sc.project, sc.request([]sop{mk("N", "v1", "")}), 100)
	if err == nil {
		err = e.service.Versions(t.Context(), faulty{DBTX: e.pool, name: "LoadVersions"}, c)
	}
	if !errors.Is(err, errFault) {
		t.Fatalf("Versions = %v", err)
	}
}

// A read that misses a dependency the rules read (a lock bug let it change
// between the reads) fails the call rather than apply the rules to it.
func TestAnInconsistentReadFails(t *testing.T) {
	a, b, c := rules.TaskKey{ID: rules.ID{1}}, rules.TaskKey{ID: rules.ID{2}}, rules.TaskKey{ID: rules.ID{3}}
	task := func(deps ...rules.TaskKey) *rules.Task {
		t := &rules.Task{Deps: map[rules.TaskKey]struct{}{}}
		for _, d := range deps {
			t.Deps[d] = struct{}{}
		}
		return t
	}
	w := &work{project: rules.Project{a: task(b), b: task(c)}}
	for _, k := range []struct {
		keep, reach, changed []rules.ID
		err                  error
	}{
		{[]rules.ID{a.ID}, nil, nil, nil},
		{[]rules.ID{b.ID}, nil, nil, errInconsistent},
		{[]rules.ID{c.ID}, nil, nil, nil},
		{nil, []rules.ID{a.ID}, nil, errInconsistent},
		{nil, []rules.ID{c.ID, a.ID, a.ID}, nil, errInconsistent},
		{nil, nil, []rules.ID{b.ID}, nil},
		{nil, nil, []rules.ID{a.ID, c.ID}, errInconsistent},
	} {
		if err := w.consistent(uuids(k.keep), k.reach, k.changed); !errors.Is(err, k.err) {
			t.Errorf("consistent(%v, %v, %v) = %v", k.keep, k.reach, k.changed, err)
		}
	}
	w.project[c] = task(a)
	if err := w.consistent(nil, []rules.ID{a.ID, c.ID}, []rules.ID{a.ID}); err != nil {
		t.Fatalf("a cycle of loaded tasks: %v", err)
	}
}

// A dependency another call adds between a call's reads (its locks broken
// for the test: none) fails the call (500) and writes nothing.
func TestADependencyAddedBetweenTheReadsFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := e.newScene(t)
	sc.do(mk("T", "v1", ""), mk("V", "v1", ""))
	before := e.counts(t)
	runner := *e.runner
	runner.DB = faultyDB{DB: e.pool, name: "LoadTasks", before: func() {
		e.exec(t, `INSERT INTO dependency_changes (project_id, task_id, depends_on, change) VALUES ($1, $2, $3, 'add')`,
			uuid(sc.project), sc.ids["T"], sc.ids["V"])
	}}
	noLocks := controls()["no project or task lock"]
	if r := e.run(t, &runner, noLocks, sc.project, newKey(), sc.request([]sop{ow("T")})); r.Status != 500 || !strings.Contains(e.logged.String(), errInconsistent.Error()) {
		t.Fatalf("%d %s; logged %s", r.Status, r.Body, e.logged)
	}
	if after := e.counts(t); after == before {
		t.Fatal("the dependency was not added")
	}
}
