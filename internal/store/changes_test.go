package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// world writes, in tx, a workflow with one version (states a, b; a WIP
// state a; finished b), a project with tasks p, c (p's child) and d, their
// status rows, d's dependency on c, a wait of c and its close, a wait of d,
// a document on each kind of record, and returns the ids by name.
func world(t *testing.T, tx pgx.Tx) map[string]pgtype.UUID {
	t.Helper()
	ctx, q := t.Context(), New()
	ids := must(q.NewIDs(ctx, tx, 18))(t)
	n := map[string]pgtype.UUID{}
	for i, name := range []string{"version", "a", "b", "p", "c", "d", "sp", "sc", "sd", "sc2", "wc", "wd", "zc", "dc", "doc1", "doc2", "doc3", "doc4"} {
		n[name] = ids[i]
	}
	n["workflow"] = must(q.InsertWorkflow(ctx, tx))(t)
	n["project"] = must(q.InsertProject(ctx, tx))(t)
	schema := must(q.InsertContentSchema(ctx, tx, InsertContentSchemaParams{Target: "task", Schema: []byte(`true`)}))(t)
	uuids := func(names ...string) []pgtype.UUID {
		out := []pgtype.UUID{}
		for _, name := range names {
			out = append(out, n[name])
		}
		return out
	}
	none := pgtype.UUID{}
	for _, step := range []func() error{
		func() error {
			return q.InsertVersion(ctx, tx, InsertVersionParams{WorkflowID: n["workflow"], ID: n["version"], InitialState: n["a"]})
		},
		func() error {
			return q.InsertVersionStates(ctx, tx, InsertVersionStatesParams{VersionID: n["version"], States: uuids("a", "b"), Names: []string{"a", "b"}})
		},
		func() error {
			return q.InsertTransitions(ctx, tx, InsertTransitionsParams{VersionID: n["version"], FromStates: uuids("a"), ToStates: uuids("b")})
		},
		func() error {
			return q.InsertConditions(ctx, tx, InsertConditionsParams{VersionID: n["version"], States: uuids("a", "b"), Relations: []string{"dependency", "child"}})
		},
		func() error {
			return q.InsertBlockedStates(ctx, tx, InsertBlockedStatesParams{VersionID: n["version"], States: uuids("a")})
		},
		func() error {
			return q.InsertFinishedStates(ctx, tx, InsertFinishedStatesParams{VersionID: n["version"], States: uuids("b")})
		},
		func() error {
			return q.InsertWIPStates(ctx, tx, InsertWIPStatesParams{VersionID: n["version"], States: uuids("a")})
		},
		func() error {
			return q.InsertDepthLimit(ctx, tx, InsertDepthLimitParams{VersionID: n["version"], MaxDepth: 2})
		},
		func() error {
			return q.InsertTasks(ctx, tx, InsertTasksParams{Ids: uuids("p", "c", "d"), ProjectID: n["project"], WorkflowIds: uuids("workflow", "workflow", "workflow")})
		},
		func() error {
			return q.InsertTaskParents(ctx, tx, InsertTaskParentsParams{ProjectID: n["project"], TaskIds: uuids("c"), ParentIds: uuids("p")})
		},
		func() error {
			return q.InsertStatuses(ctx, tx, InsertStatusesParams{TaskIds: uuids("p", "c", "d", "c"), Ids: uuids("sp", "sc", "sd", "sc2"),
				PrevIds: []pgtype.UUID{none, none, none, n["sc"]}, WorkflowIds: uuids("workflow", "workflow", "workflow", "workflow"),
				VersionIds: uuids("version", "version", "version", "version"), StateIds: uuids("a", "a", "a", "b")})
		},
		func() error {
			return q.InsertWaits(ctx, tx, InsertWaitsParams{TaskIds: uuids("c", "d"), Ids: uuids("wc", "wd")})
		},
		func() error {
			return q.InsertWaitCloses(ctx, tx, InsertWaitClosesParams{WaitIds: uuids("wc"), Ids: uuids("zc")})
		},
		func() error {
			return q.InsertDependencyChanges(ctx, tx, InsertDependencyChangesParams{ProjectID: n["project"], TaskIds: uuids("d"), DependsOn: uuids("c"),
				Ids: uuids("dc"), Changes: []string{"add"}})
		},
		func() error {
			return q.InsertDocuments(ctx, tx, InsertDocumentsParams{Ids: uuids("doc1", "doc2", "doc3", "doc4"), SchemaIds: []pgtype.UUID{schema, schema, schema, schema},
				Contents: [][]byte{[]byte(`1`), []byte(`2`), []byte(`3`), []byte(`4`)}})
		},
		func() error {
			return q.InsertLinks(ctx, tx, InsertLinksParams{
				Kinds:     []string{"project", "task", "status", "wait", "wait_close", "dependency_change"},
				Records:   uuids("project", "p", "sp", "wd", "wc", "dc"),
				Documents: uuids("doc1", "doc2", "doc3", "doc4", "doc1", "doc2")})
		},
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	return n
}

func TestTheChangeQueries(t *testing.T) {
	t.Parallel()
	ctx, conn := t.Context(), service(t)
	tx := must(conn.Begin(ctx))(t)
	defer func() { _ = tx.Rollback(context.Background()) }()
	n := world(t, tx)
	var links string
	if err := tx.QueryRow(ctx, `SELECT concat_ws(',', (SELECT count(*) FROM project_documents), (SELECT count(*) FROM task_documents),
		(SELECT count(*) FROM task_status_documents), (SELECT count(*) FROM wait_documents), (SELECT count(*) FROM wait_close_documents),
		(SELECT count(*) FROM dependency_change_documents))`).Scan(&links); err != nil || links != "1,1,1,1,1,1" {
		t.Fatalf("links %s, %v", links, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	checkReads(t, conn, n)
	checkLoads(t, conn, n)
	checkWIP(t, conn, n)
	checkArchives(t, conn, n)
}

// checkArchives archives and unarchives the project: its latest change says
// whether it is archived, and its tasks are in the global count while it is
// not.
func checkArchives(t *testing.T, db DBTX, n map[string]pgtype.UUID) {
	t.Helper()
	ctx, q, project := t.Context(), New(), n["project"]
	if _, err := q.ProjectArchived(ctx, db, n["p"]); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("ProjectArchived of no project: %v", err)
	}
	counted := must(q.GlobalWIP(ctx, db))(t)
	if must(q.ProjectArchived(ctx, db, project))(t) || counted == 0 {
		t.Fatalf("a project without a change is archived, or none of its tasks is counted: %d", counted)
	}
	last := pgtype.UUID{Valid: true}
	for _, archive := range []bool{true, false, true} {
		made := must(q.InsertArchiveChange(ctx, db, InsertArchiveChangeParams{ProjectID: project, Archive: archive}))(t)
		want := counted
		if archive {
			want = 0
		}
		if archived, count := must(q.ProjectArchived(ctx, db, project))(t), must(q.GlobalWIP(ctx, db))(t); archived != archive || count != want ||
			slices.Compare(made.Bytes[:], last.Bytes[:]) <= 0 {
			t.Fatalf("archive %v: archived %v, %d in the global count; row %s after %s", archive, archived, count, made, last)
		}
		last = made
	}
	checkClockWentBack(t, db, project)
}

// checkClockWentBack: a change whose id is not above the project's latest
// would not be the latest, and is none.
func checkClockWentBack(t *testing.T, db DBTX, project pgtype.UUID) {
	t.Helper()
	ctx, q := t.Context(), New()
	if _, err := db.Exec(ctx, `INSERT INTO project_archive_changes (project_id, id, change) VALUES ($1, uuidv7(interval '1 hour'), 'unarchive')`, project); err != nil {
		t.Fatal(err)
	}
	if made, err := q.InsertArchiveChange(ctx, db, InsertArchiveChangeParams{ProjectID: project, Archive: true}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a change below the latest: %s, %v", made, err)
	}
}

func same(a, b []pgtype.UUID) bool {
	cmp := func(x, y pgtype.UUID) int { return slices.Compare(x.Bytes[:], y.Bytes[:]) }
	return slices.Equal(slices.SortedFunc(slices.Values(a), cmp), slices.SortedFunc(slices.Values(b), cmp))
}

// checkReads checks the reads that pick which tasks a call locks and loads,
// and the records attach_documents names.
func checkReads(t *testing.T, db DBTX, n map[string]pgtype.UUID) {
	t.Helper()
	ctx, q := t.Context(), New()
	if got := must(q.Neighbours(ctx, db, []pgtype.UUID{n["c"]}))(t); !same(got, []pgtype.UUID{n["d"], n["p"]}) {
		t.Fatalf("Neighbours = %v", got)
	}
	if got := must(q.Ancestors(ctx, db, []pgtype.UUID{n["c"]}))(t); !same(got, []pgtype.UUID{n["c"], n["p"]}) {
		t.Fatalf("Ancestors = %v", got)
	}
	if got := must(q.Related(ctx, db, RelatedParams{Tasks: []pgtype.UUID{n["p"]}, Reach: []pgtype.UUID{n["d"]}}))(t); !same(got, []pgtype.UUID{n["c"], n["d"]}) {
		t.Fatalf("Related = %v", got)
	}
	project, other := n["project"], n["workflow"]
	for name, found := range map[string]bool{
		"status": must(q.StatusInProject(ctx, db, StatusInProjectParams{ID: n["sp"], ProjectID: project}))(t) &&
			!must(q.StatusInProject(ctx, db, StatusInProjectParams{ID: n["sp"], ProjectID: other}))(t) &&
			!must(q.StatusInProject(ctx, db, StatusInProjectParams{ID: n["wc"], ProjectID: project}))(t),
		"wait": must(q.WaitInProject(ctx, db, WaitInProjectParams{ID: n["wc"], ProjectID: project}))(t) &&
			!must(q.WaitInProject(ctx, db, WaitInProjectParams{ID: n["wc"], ProjectID: other}))(t) &&
			!must(q.WaitInProject(ctx, db, WaitInProjectParams{ID: n["sp"], ProjectID: project}))(t),
		"close": slices.Equal(must(q.WaitCloseInProject(ctx, db, WaitCloseInProjectParams{ID: n["zc"], ProjectID: project}))(t), []pgtype.UUID{n["wc"]}) &&
			len(must(q.WaitCloseInProject(ctx, db, WaitCloseInProjectParams{ID: n["zc"], ProjectID: other}))(t)) == 0 &&
			len(must(q.WaitCloseInProject(ctx, db, WaitCloseInProjectParams{ID: n["wc"], ProjectID: project}))(t)) == 0,
		"change": must(q.DependencyChangeInProject(ctx, db, DependencyChangeInProjectParams{ID: n["dc"], ProjectID: project}))(t) &&
			!must(q.DependencyChangeInProject(ctx, db, DependencyChangeInProjectParams{ID: n["dc"], ProjectID: other}))(t) &&
			!must(q.DependencyChangeInProject(ctx, db, DependencyChangeInProjectParams{ID: n["sp"], ProjectID: project}))(t),
	} {
		if !found {
			t.Fatalf("%s: the record is not told from another", name)
		}
	}
}

// checkLoads checks what a call loads: tasks, waits and versions.
func checkLoads(t *testing.T, db DBTX, n map[string]pgtype.UUID) {
	t.Helper()
	ctx, q := t.Context(), New()
	tasks := must(q.LoadTasks(ctx, db, LoadTasksParams{ProjectID: n["project"], Tasks: []pgtype.UUID{n["c"], n["d"], n["version"]}}))(t)
	slices.SortFunc(tasks, func(a, b LoadTasksRow) int { return slices.Compare(a.ID.Bytes[:], b.ID.Bytes[:]) })
	want := []LoadTasksRow{
		{ID: n["c"], WorkflowID: n["workflow"], ParentID: n["p"], StatusID: n["sc2"], VersionID: n["version"], StateID: n["b"], Dependencies: []pgtype.UUID{}, OpenWaits: []pgtype.UUID{}},
		{ID: n["d"], WorkflowID: n["workflow"], StatusID: n["sd"], VersionID: n["version"], StateID: n["a"], Dependencies: []pgtype.UUID{n["c"]}, OpenWaits: []pgtype.UUID{n["wd"]}},
	}
	if !slices.EqualFunc(tasks, want, func(a, b LoadTasksRow) bool { return fmtRow(a) == fmtRow(b) }) {
		t.Fatalf("LoadTasks = %+v", tasks)
	}
	if waits := must(q.LoadWaits(ctx, db, []pgtype.UUID{n["wc"], n["wd"], n["p"]}))(t); len(waits) != 2 {
		t.Fatalf("LoadWaits = %+v", waits)
	} else if closed := map[pgtype.UUID]bool{waits[0].ID: waits[0].Closed, waits[1].ID: waits[1].Closed}; !closed[n["wc"]] || closed[n["wd"]] {
		t.Fatalf("LoadWaits = %+v", waits)
	}
	versions := must(q.LoadVersions(ctx, db, []pgtype.UUID{n["version"], n["p"]}))(t)
	v := versions[0]
	if len(versions) != 1 || v.WorkflowID != n["workflow"] || v.InitialState != n["a"] || !same(v.States, []pgtype.UUID{n["a"], n["b"]}) ||
		!same(v.FromStates, []pgtype.UUID{n["a"]}) || !same(v.ToStates, []pgtype.UUID{n["b"]}) || !same(v.DependencyConditions, []pgtype.UUID{n["a"]}) ||
		!same(v.ChildConditions, []pgtype.UUID{n["b"]}) || !same(v.Blocked, []pgtype.UUID{n["a"]}) || !same(v.Finished, []pgtype.UUID{n["b"]}) ||
		!same(v.Wip, []pgtype.UUID{n["a"]}) || v.MaxDepth != 2 || v.SiblingOnly {
		t.Fatalf("LoadVersions = %+v", versions)
	}
}

func fmtRow(r LoadTasksRow) string {
	return pgtype.UUID.String(r.ID) + r.ParentID.String() + r.StatusID.String() + r.StateID.String() + r.WorkflowID.String() + r.VersionID.String() +
		uuidsText(r.Dependencies) + uuidsText(r.OpenWaits)
}

func uuidsText(ids []pgtype.UUID) string {
	out := "["
	for _, id := range ids {
		out += id.String() + " "
	}
	return out + "]"
}

// checkWIP checks the WIP limits and counts: p and d are in a WIP state.
func checkWIP(t *testing.T, conn *pgx.Conn, n map[string]pgtype.UUID) {
	t.Helper()
	ctx, q := t.Context(), New()
	if got := must(q.WIPLimits(ctx, conn, n["project"]))(t); got != (WIPLimitsRow{Project: -1, Global: -1}) {
		t.Fatalf("WIPLimits with none = %+v", got)
	}
	tx := must(conn.Begin(ctx))(t)
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, limit := range []int32{3, 2} {
		must(q.InsertProjectWIPLimit(ctx, tx, InsertProjectWIPLimitParams{ProjectID: n["project"], MaxWip: limit}))(t)
		must(q.InsertGlobalWIPLimit(ctx, tx, limit+5))(t)
	}
	if got := must(q.WIPLimits(ctx, tx, n["project"]))(t); got != (WIPLimitsRow{Project: 2, Global: 7}) {
		t.Fatalf("WIPLimits = %+v", got)
	}
	if p, g := must(q.ProjectWIP(ctx, tx, n["project"]))(t), must(q.GlobalWIP(ctx, tx))(t); p != 2 || g != 2 {
		t.Fatalf("ProjectWIP %d, GlobalWIP %d", p, g)
	}
	if err := q.LockShared(ctx, tx, -5); err != nil {
		t.Fatal(err)
	}
	if err := q.LockExclusive(ctx, tx, 7); err != nil {
		t.Fatal(err)
	}
	var held string
	if err := tx.QueryRow(ctx, `SELECT string_agg(mode || ':' || ((classid::bigint << 32) | objid::bigint), ',' ORDER BY mode)
		FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid() AND objsubid = 1 AND granted`).Scan(&held); err != nil || held != "ExclusiveLock:7,ShareLock:-5" {
		t.Fatalf("the locks: %s, %v", held, err)
	}
}

var errFailing = errors.New("failing")

// failing is a DBTX whose Query fails: at once ("query"), at Scan
// ("scan"), or after the rows ("rows").
type failing struct {
	DBTX
	how string
}

func (f failing) Query(context.Context, string, ...any) (pgx.Rows, error) {
	if f.how == "query" {
		return nil, errFailing
	}
	return &failingRows{scan: f.how == "scan"}, nil
}

type failingRows struct {
	pgx.Rows
	scan, done bool
}

func (r *failingRows) Next() bool {
	more := r.scan && !r.done
	r.done = true
	return more
}

func (r *failingRows) Scan(...any) error { return errFailing }

func (r *failingRows) Err() error {
	if r.scan {
		return nil
	}
	return errFailing
}

func (r *failingRows) Close() {}

func (r *failingRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }

// The queries that read many rows fail with their rows.
func TestManyRowsFail(t *testing.T) {
	ctx, q := t.Context(), New()
	for _, how := range []string{"query", "scan", "rows"} {
		db := failing{how: how}
		_, a := q.LoadTasks(ctx, db, LoadTasksParams{})
		_, b := q.LoadWaits(ctx, db, nil)
		_, c := q.LoadVersions(ctx, db, nil)
		for _, err := range []error{a, b, c} {
			if !errors.Is(err, errFailing) {
				t.Fatalf("%s: %v", how, err)
			}
		}
	}
}
