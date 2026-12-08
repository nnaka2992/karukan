package store

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/id"
)

// service connects to a new database as the service's role (SELECT and
// INSERT only): every query here runs with the service's grants.
func service(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dbtest.Service(t, dbtest.New(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// must is v, failing the test on err.
func must[T any](v T, err error) func(t *testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func TestTheDefinitionQueries(t *testing.T) {
	t.Parallel()
	ctx, db, q := t.Context(), service(t), New()
	schema := must(q.InsertContentSchema(ctx, db, InsertContentSchemaParams{Target: "workflow", Schema: []byte(`{"type": "object"}`)}))(t)
	got := must(q.GetContentSchema(ctx, db, schema))(t)
	if got.Target != "workflow" || string(got.Schema) != `{"type": "object"}` {
		t.Fatalf("GetContentSchema = %+v", got)
	}
	if _, err := q.GetContentSchema(ctx, db, id.V7(time.Now())); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("GetContentSchema(another) = %v", err)
	}
	workflow := must(q.InsertWorkflow(ctx, db))(t)
	if !must(q.WorkflowExists(ctx, db, workflow))(t) || must(q.WorkflowExists(ctx, db, id.V7(time.Now())))(t) {
		t.Fatal("WorkflowExists")
	}
	project := must(q.InsertProject(ctx, db))(t)
	for _, link := range []func(pgtype.UUID) error{
		func(doc pgtype.UUID) error {
			return q.InsertWorkflowDocument(ctx, db, InsertWorkflowDocumentParams{WorkflowID: workflow, DocumentID: doc})
		},
		func(doc pgtype.UUID) error {
			return q.InsertProjectDocument(ctx, db, InsertProjectDocumentParams{ProjectID: project, DocumentID: doc})
		},
	} {
		doc := must(q.InsertDocument(ctx, db, InsertDocumentParams{SchemaID: schema, Content: []byte(`{"goal": "x"}`)}))(t)
		if err := link(doc); err != nil {
			t.Fatal(err)
		}
	}
	var docs, links int
	if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM documents), (SELECT count(*) FROM workflow_documents WHERE workflow_id = $1) + (SELECT count(*) FROM project_documents WHERE project_id = $2)`,
		workflow, project).Scan(&docs, &links); err != nil || docs != 2 || links != 2 {
		t.Fatalf("documents %d, links %d, %v", docs, links, err)
	}
}

// wipLock is the WIP lock's first key, "WIP0" (the API specification).
const wipLock = 0x57495030

// The query names the key in decimal.
func TestTheWIPLockIsWIP0(t *testing.T) {
	if wipLock != 1464422448 || string([]byte{0x57, 0x49, 0x50, 0x30}) != "WIP0" || !strings.Contains(lockWIP, "pg_advisory_xact_lock(1464422448, 0)") {
		t.Fatalf("the WIP lock is %d; LockWIP runs %s", wipLock, lockWIP)
	}
}

func TestTheWIPQueries(t *testing.T) {
	t.Parallel()
	ctx, db, q := t.Context(), service(t), New()
	project := must(q.InsertProject(ctx, db))(t)
	tx := must(db.Begin(ctx))(t)
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := q.LockWIP(ctx, tx); err != nil {
		t.Fatal(err)
	}
	var held int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()
		AND classid = $1 AND objid = 0 AND objsubid = 2 AND mode = 'ExclusiveLock' AND granted`, wipLock).Scan(&held); err != nil || held != 1 {
		t.Fatalf("the WIP lock: %d, %v", held, err)
	}
	limit := must(q.InsertProjectWIPLimit(ctx, tx, InsertProjectWIPLimitParams{ProjectID: project, MaxWip: 3}))(t)
	if _, err := q.InsertProjectWIPLimit(ctx, tx, InsertProjectWIPLimitParams{ProjectID: id.V7(time.Now()), MaxWip: 3}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a limit for no project: %v", err)
	}
	global := must(q.InsertGlobalWIPLimit(ctx, tx, 0))(t)
	var limits string
	if err := tx.QueryRow(ctx, `SELECT (SELECT string_agg(id::text || ':' || project_id::text || ':' || max_wip, ',') FROM project_wip_limits) || '/' ||
		(SELECT string_agg(id::text || ':' || max_wip, ',') FROM global_wip_limits)`).Scan(&limits); err != nil ||
		limits != limit.String()+":"+project.String()+":3/"+global.String()+":0" {
		t.Fatalf("limits %s, %v", limits, err)
	}
}

func TestTheRequestQueries(t *testing.T) {
	t.Parallel()
	ctx, db, q := t.Context(), service(t), New()
	key := "any key ~"
	if row, err := q.LookupRequest(ctx, db, key); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("LookupRequest of a new key = %+v, %v", row, err)
	}
	request := InsertRequestParams{Key: key, Digest: []byte{1, 2}, Response: []byte(`{"status": 201}`)}
	if n := must(q.InsertRequest(ctx, db, request))(t); n != 1 {
		t.Fatalf("InsertRequest = %d", n)
	}
	// The key again: nothing is inserted.
	request.Digest = []byte{3}
	if n := must(q.InsertRequest(ctx, db, request))(t); n != 0 {
		t.Fatalf("InsertRequest again = %d", n)
	}
	row := must(q.LookupRequest(ctx, db, key))(t)
	if string(row.Digest) != "\x01\x02" || string(row.Response) != `{"status": 201}` {
		t.Fatalf("LookupRequest = %+v", row)
	}
	// The key is the exact string, and keeps the time it was stored.
	if _, err := q.LookupRequest(ctx, db, "ANY KEY ~"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("LookupRequest of the key in another case = %v", err)
	}
	var age time.Duration
	if err := db.QueryRow(ctx, "SELECT now() - created_at FROM requests WHERE key = $1", key).Scan(&age); err != nil || age < 0 || age > time.Minute {
		t.Fatalf("stored %v ago, %v", age, err)
	}
	// A request without a digest fails its INSERT.
	_, err := q.InsertRequest(ctx, db, InsertRequestParams{Key: "another", Response: []byte(`{}`)})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23502" || pgErr.ColumnName != "digest" {
		t.Fatalf("InsertRequest without a digest = %v", err)
	}
}

func TestTheVersionQueries(t *testing.T) {
	t.Parallel()
	ctx, conn, q := t.Context(), service(t), New()
	// A version and its states name each other: the foreign keys hold at
	// the commit.
	db := must(conn.Begin(ctx))(t)
	defer func() { _ = db.Rollback(context.Background()) }()
	workflow := must(q.InsertWorkflow(ctx, db))(t)
	ids := must(q.NewIDs(ctx, db, 4))(t)
	if len(ids) != 4 || !slices.IsSortedFunc(ids, func(a, b pgtype.UUID) int { return bytes.Compare(a.Bytes[:], b.Bytes[:]) }) || ids[0] == ids[1] {
		t.Fatalf("NewIDs = %v", ids)
	}
	version, a, b, c := ids[0], ids[1], ids[2], ids[3]
	states := []pgtype.UUID{a, b, c}
	for _, insert := range []func() error{
		func() error {
			return q.InsertVersion(ctx, db, InsertVersionParams{WorkflowID: workflow, ID: version, InitialState: a})
		},
		func() error {
			return q.InsertVersionStates(ctx, db, InsertVersionStatesParams{VersionID: version, States: states, Names: []string{"a", "b", "c"}})
		},
		func() error {
			return q.InsertTransitions(ctx, db, InsertTransitionsParams{VersionID: version, FromStates: []pgtype.UUID{a, b}, ToStates: []pgtype.UUID{b, c}})
		},
		func() error {
			return q.InsertConditions(ctx, db, InsertConditionsParams{VersionID: version, States: []pgtype.UUID{b, c}, Relations: []string{"child", "dependency"}})
		},
		func() error {
			return q.InsertBlockedStates(ctx, db, InsertBlockedStatesParams{VersionID: version, States: []pgtype.UUID{b}})
		},
		func() error {
			return q.InsertFinishedStates(ctx, db, InsertFinishedStatesParams{VersionID: version, States: []pgtype.UUID{c}})
		},
		func() error {
			return q.InsertWIPStates(ctx, db, InsertWIPStatesParams{VersionID: version, States: []pgtype.UUID{a, b}})
		},
		func() error {
			return q.InsertDepthLimit(ctx, db, InsertDepthLimitParams{VersionID: version, MaxDepth: 3})
		},
		func() error { return q.InsertSiblingOnly(ctx, db, version) },
	} {
		if err := insert(); err != nil {
			t.Fatal(err)
		}
	}
	var rows string
	if err := db.QueryRow(ctx, `SELECT concat_ws(' ',
		(SELECT string_agg(name, ',' ORDER BY name) FROM version_states WHERE version_id = $1),
		(SELECT count(*) FROM transitions WHERE version_id = $1),
		(SELECT string_agg(relation::text, ',' ORDER BY relation) FROM conditions WHERE version_id = $1),
		(SELECT count(*) FROM blocked_states WHERE version_id = $1), (SELECT count(*) FROM finished_states WHERE version_id = $1),
		(SELECT count(*) FROM wip_states WHERE version_id = $1), (SELECT max_depth FROM version_depth_limits WHERE version_id = $1),
		(SELECT count(*) FROM version_sibling_only_dependencies WHERE version_id = $1))`, version).Scan(&rows); err != nil || rows != "a,b,c 2 dependency,child 1 1 2 3 1" {
		t.Fatalf("the version's rows: %q, %v", rows, err)
	}
	other := must(q.NewIDs(ctx, db, 1))(t)[0]
	checkCarriedStates(t, db, workflow, other, states)
	checkVersionExists(t, db, workflow, version, other)
	schema := must(q.InsertContentSchema(ctx, db, InsertContentSchemaParams{Target: "version", Schema: []byte(`true`)}))(t)
	doc := must(q.InsertDocument(ctx, db, InsertDocumentParams{SchemaID: schema, Content: []byte(`1`)}))(t)
	if err := q.InsertVersionDocument(ctx, db, InsertVersionDocumentParams{VersionID: version, DocumentID: doc}); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// checkCarriedStates checks CarriedStates on a workflow whose versions have
// states (a, b, c), and on another workflow.
func checkCarriedStates(t *testing.T, db DBTX, workflow, other pgtype.UUID, states []pgtype.UUID) {
	t.Helper()
	ctx, q := t.Context(), New()
	a, c := states[0], states[2]
	carried := must(q.CarriedStates(ctx, db, CarriedStatesParams{WorkflowID: workflow, States: []pgtype.UUID{c, other, a, a}}))(t)
	if !slices.Equal(carried, []pgtype.UUID{a, c}) && !slices.Equal(carried, []pgtype.UUID{c, a}) {
		t.Fatalf("CarriedStates = %v", carried)
	}
	if got := must(q.CarriedStates(ctx, db, CarriedStatesParams{WorkflowID: other, States: states}))(t); len(got) != 0 {
		t.Fatalf("CarriedStates of another workflow = %v", got)
	}
}

func checkVersionExists(t *testing.T, db DBTX, workflow, version, other pgtype.UUID) {
	t.Helper()
	for _, c := range []struct {
		workflow, version pgtype.UUID
		want              VersionExistsRow
	}{
		{workflow, version, VersionExistsRow{Workflow: true, Version: true}},
		{workflow, other, VersionExistsRow{Workflow: true}},
		{other, version, VersionExistsRow{}},
	} {
		if got := must(New().VersionExists(t.Context(), db, VersionExistsParams{WorkflowID: c.workflow, VersionID: c.version}))(t); got != c.want {
			t.Fatalf("VersionExists(%v, %v) = %+v", c.workflow, c.version, got)
		}
	}
}
