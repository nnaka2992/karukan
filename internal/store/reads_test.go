package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/dbtest"
)

// readNames are a fixture's ids by name, in the order named: a later name
// has a greater id.
func readNames(names ...string) pgx.NamedArgs {
	args := pgx.NamedArgs{}
	for i, name := range names {
		args[name] = pgtype.UUID{Bytes: [16]byte{0: 1, 6: 0x70, 8: 0x80, 14: byte(i >> 8), 15: byte(i + 1)}, Valid: true}
	}
	return args
}

// readFixture is two workflows whose versions finish in different states,
// and a project p whose tasks depend across them:
//   - workflow a has the states a1, a2 and a3. Version va1 has a1 (initial,
//     and counted as WIP) and a2 (finished); va2 has all three, a1 initial
//     and only a3 finished. Workflow b's version vb1 has b1 (initial) and
//     b2 (finished).
//   - t1 (va1 a1) depends on d1 (vb1 b2), finished in its own version but
//     not in t1's: ready.
//   - t2 (va1 a1) depends on d2 (va2 a2), finished in t2's version but not
//     in its own: not ready.
//   - t3 (va1 a1) has no dependency: ready. t4 moved from va1 a1 to va2 a3:
//     not in the initial state. t5 moved from va2 a2 to va1 a1 and depended
//     on d1 until it was removed: ready. t6 depends on d2 again (add,
//     remove, add): not ready.
//   - Project q's q1 is ready; project r has no task.
//
// p has a document and a WIP limit; t1 has t2 as its child, documents, a
// status document, a wait closed with documents, an open wait, and a
// dependency change with a document; t2 has a closed wait.
var readFixture = []string{
	`INSERT INTO workflows (id) VALUES (@wa), (@wb)`,
	`INSERT INTO versions (workflow_id, id, initial_state) VALUES (@wa, @va1, @a1), (@wa, @va2, @a1), (@wb, @vb1, @b1)`,
	`INSERT INTO version_states (version_id, state_id, name) VALUES (@va1, @a1, 'todo'), (@va1, @a2, 'done'),
	   (@va2, @a1, 'todo'), (@va2, @a2, 'done'), (@va2, @a3, 'review'), (@vb1, @b1, 'new'), (@vb1, @b2, 'end')`,
	`INSERT INTO finished_states (version_id, state_id) VALUES (@va1, @a2), (@va2, @a3), (@vb1, @b2)`,
	`INSERT INTO wip_states (version_id, state_id) VALUES (@va1, @a1)`,
	`INSERT INTO projects (id) VALUES (@p), (@q), (@r)`,
	`INSERT INTO tasks (id, project_id, workflow_id) VALUES (@t1, @p, @wa), (@t2, @p, @wa), (@d1, @p, @wb), (@d2, @p, @wa),
	   (@t3, @p, @wa), (@t4, @p, @wa), (@t5, @p, @wa), (@t6, @p, @wa), (@q1, @q, @wa)`,
	`INSERT INTO task_parents (project_id, task_id, parent_id) VALUES (@p, @t2, @t1)`,
	`INSERT INTO task_status (task_id, id, prev_id, workflow_id, version_id, state_id) VALUES
	   (@t1, @s1, NULL, @wa, @va1, @a1), (@t2, @s2, NULL, @wa, @va1, @a1), (@d1, @s3, NULL, @wb, @vb1, @b2),
	   (@d2, @s4, NULL, @wa, @va2, @a2), (@t3, @s5, NULL, @wa, @va1, @a1), (@t4, @s6, NULL, @wa, @va1, @a1),
	   (@t4, @s7, @s6, @wa, @va2, @a3), (@t5, @s8, NULL, @wa, @va2, @a2), (@t5, @s9, @s8, @wa, @va1, @a1),
	   (@t6, @s10, NULL, @wa, @va1, @a1), (@q1, @s11, NULL, @wa, @va1, @a1)`,
	`INSERT INTO dependency_changes (project_id, task_id, depends_on, id, change) VALUES
	   (@p, @t1, @d1, @c1, 'add'), (@p, @t2, @d2, @c2, 'add'), (@p, @t5, @d1, @c3, 'add'), (@p, @t5, @d1, @c4, 'remove'),
	   (@p, @t6, @d2, @c5, 'add'), (@p, @t6, @d2, @c6, 'remove'), (@p, @t6, @d2, @c7, 'add')`,
	`INSERT INTO waits (task_id, id) VALUES (@t1, @w1), (@t1, @w2), (@t2, @w3)`,
	`INSERT INTO wait_closes (wait_id, id) VALUES (@w1, @x1), (@w3, @x2)`,
	`INSERT INTO content_schemas (id, target, schema) VALUES (@schema, 'task', '{}')`,
	`INSERT INTO documents (id, schema_id, content) VALUES (@doc1, @schema, '{"n": 1}'), (@doc2, @schema, '{"n": 2}')`,
	`INSERT INTO task_documents VALUES (@t1, @doc1), (@t1, @doc2)`,
	`INSERT INTO task_status_documents VALUES (@s1, @doc1)`,
	`INSERT INTO wait_documents VALUES (@w1, @doc1)`,
	`INSERT INTO wait_close_documents VALUES (@w1, @doc2)`,
	`INSERT INTO dependency_change_documents VALUES (@c1, @doc1)`,
	`INSERT INTO project_documents VALUES (@p, @doc2)`,
	`INSERT INTO workflow_documents VALUES (@wa, @doc1)`,
	`INSERT INTO version_documents VALUES (@va2, @doc2)`,
	`INSERT INTO version_depth_limits VALUES (@va2, 2)`,
	`INSERT INTO project_wip_limits (project_id, id, max_wip) VALUES (@p, @l1, 9), (@p, @l2, 4)`,
}

var readIDs = readNames("wa", "wb", "a1", "a2", "a3", "b1", "b2", "va1", "va2", "vb1", "p", "q", "r",
	"t1", "t2", "d1", "d2", "t3", "t4", "t5", "t6", "q1", "s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8", "s9", "s10", "s11",
	"c1", "c2", "c3", "c4", "c5", "c6", "c7", "w1", "w2", "w3", "x1", "x2", "schema", "doc1", "doc2", "l1", "l2")

func readID(name string) pgtype.UUID { return readIDs[name].(pgtype.UUID) }

// readDB is a new database with readFixture, written as its administrator,
// and a connection to it as the service.
func readDB(t *testing.T) *pgx.Conn {
	t.Helper()
	db := dbtest.New(t)
	admin, err := pgx.Connect(t.Context(), db)
	if err == nil {
		err = pgx.BeginFunc(t.Context(), admin, func(tx pgx.Tx) error {
			for _, sql := range readFixture {
				if _, err := tx.Exec(t.Context(), sql, readIDs); err != nil {
					return err
				}
			}
			return nil
		})
		_ = admin.Close(context.Background())
	}
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), dbtest.Service(t, db))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func readNamesOf(ids []pgtype.UUID) []string {
	var names []string
	for _, id := range ids {
		for name, v := range readIDs {
			if v == id {
				names = append(names, name)
			}
		}
		if !id.Valid {
			names = append(names, "null")
		}
	}
	return names
}

// The ready tasks of p are t1, t3 and t5. The control looks finished up in
// the version of the task that depends, not of the dependency: it drops t1
// and adds t2 and t6.
func TestReadReadyTasksLooksFinishedUpInTheDependencysVersion(t *testing.T) {
	t.Parallel()
	ctx, db, q := t.Context(), readDB(t), New()
	ready := func(after pgtype.UUID, limit int32, project string) []string {
		t.Helper()
		ids := must(q.ReadReadyTasks(ctx, db, ReadReadyTasksParams{Project: readID(project), After: after, PageLimit: limit}))(t)
		return readNamesOf(ids)
	}
	for _, c := range []struct {
		got  []string
		want []string
	}{
		{ready(pgtype.UUID{}, 10, "p"), []string{"t1", "t3", "t5"}},
		{ready(readID("t1"), 1, "p"), []string{"t3"}},
		{ready(readID("t3"), 10, "p"), []string{"t5"}},
		{ready(pgtype.UUID{}, 10, "q"), []string{"q1"}},
		// The project has none: one row with no task.
		{ready(pgtype.UUID{}, 10, "r"), []string{"null"}},
		{ready(readID("t5"), 10, "p"), []string{"null"}},
		// No project: no row.
		{ready(pgtype.UUID{}, 10, "t1"), nil},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Fatalf("ready %v, want %v", c.got, c.want)
		}
	}
	control := strings.Replace(readReadyTasks, "f.version_id = o.version_id", "f.version_id = c.version_id", 1)
	if control == readReadyTasks {
		t.Fatal("the control is the query")
	}
	rows, _ := db.Query(ctx, control, nil, 10, readID("p"))
	ids, err := pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
	if got := readNamesOf(ids); err != nil || !slices.Equal(got, []string{"t2", "t3", "t5", "t6"}) {
		t.Fatalf("the control's ready tasks %v, %v", got, err)
	}
}

func TestTheProjectReadQueries(t *testing.T) {
	t.Parallel()
	ctx, db, q := t.Context(), readDB(t), New()
	project := must(q.ReadProject(ctx, db, readID("p")))(t)
	if !slices.Equal(readNamesOf(project.Documents), []string{"doc2"}) {
		t.Fatalf("ReadProject = %+v", project)
	}
	tasks := must(q.ReadTasks(ctx, db, ReadTasksParams{Project: readID("p"), State: readID("a1"), After: readID("t1"), PageLimit: 3}))(t)
	if len(tasks) != 3 || tasks[0].ID != readID("t2") || tasks[0].ParentID != readID("t1") || tasks[0].VersionID != readID("va1") || tasks[0].HasOpenWait ||
		tasks[1].ID != readID("t3") || tasks[2].ID != readID("t5") || tasks[2].HasOpenWait {
		t.Fatalf("ReadTasks = %+v", tasks)
	}
	tasks = must(q.ReadTasks(ctx, db, ReadTasksParams{Project: readID("p"), PageLimit: 1}))(t)
	if len(tasks) != 1 || tasks[0].ID != readID("t1") || !tasks[0].HasOpenWait || tasks[0].StateID != readID("a1") || tasks[0].WorkflowID != readID("wa") {
		t.Fatalf("ReadTasks = %+v", tasks)
	}
	// p counts t1, t2, t3, t5 and t6; all of karukan q1 too.
	wip := must(q.ReadProjectWIP(ctx, db, readID("p")))(t)
	global := must(q.ReadGlobalWIP(ctx, db))(t)
	if wip.Count != 5 || wip.MaxWip.Int32 != 4 || global.Count != 6 || global.MaxWip.Valid {
		t.Fatalf("ReadProjectWIP = %+v, ReadGlobalWIP = %+v", wip, global)
	}
}

func TestTheTaskReadQuery(t *testing.T) {
	t.Parallel()
	ctx, db, q := t.Context(), readDB(t), New()
	task := must(q.ReadTask(ctx, db, ReadTaskParams{Project: readID("p"), Task: readID("t1")}))(t)
	if task.StatusID != readID("s1") || !slices.Equal(readNamesOf(task.Children), []string{"t2"}) ||
		!slices.Equal(readNamesOf(task.Dependencies), []string{"d1"}) || !slices.Equal(readNamesOf(task.OpenWaits), []string{"w2"}) ||
		!slices.Equal(readNamesOf(task.Documents), []string{"doc1", "doc2"}) || len(task.Dependents) != 0 {
		t.Fatalf("ReadTask = %+v", task)
	}
}

func TestTheTaskListQueries(t *testing.T) {
	t.Parallel()
	ctx, db, q := t.Context(), readDB(t), New()
	params := ReadTaskStatusesParams{Project: readID("p"), Task: readID("t1"), PageLimit: 10}
	statuses := must(q.ReadTaskStatuses(ctx, db, params))(t)
	if len(statuses) != 1 || statuses[0].ID != readID("s1") || !slices.Equal(readNamesOf(statuses[0].Documents), []string{"doc1"}) {
		t.Fatalf("ReadTaskStatuses = %+v", statuses)
	}
	waits := must(q.ReadTaskWaits(ctx, db, ReadTaskWaitsParams(params)))(t)
	if len(waits) != 2 || !waits[0].Closed || waits[0].CloseID != readID("x1") || !slices.Equal(readNamesOf(waits[0].CloseDocuments), []string{"doc2"}) ||
		waits[1].Closed || waits[1].CloseID.Valid {
		t.Fatalf("ReadTaskWaits = %+v", waits)
	}
	changes := must(q.ReadTaskDependencyChanges(ctx, db, ReadTaskDependencyChangesParams(params)))(t)
	if len(changes) != 1 || changes[0].Change != "add" || changes[0].DependsOn != readID("d1") {
		t.Fatalf("ReadTaskDependencyChanges = %+v", changes)
	}
	documents := must(q.ReadTaskDocuments(ctx, db, ReadTaskDocumentsParams(params)))(t)
	if len(documents) != 2 || string(documents[1].Content) != `{"n": 2}` || documents[1].SchemaID != readID("schema") {
		t.Fatalf("ReadTaskDocuments = %+v", documents)
	}
	// A task of another project: one row with no task.
	params.Task = readID("q1")
	if changes := must(q.ReadTaskDependencyChanges(ctx, db, ReadTaskDependencyChangesParams(params)))(t); len(changes) != 1 ||
		changes[0].TaskID.Valid || changes[0].ID.Valid || changes[0].Change != "" {
		t.Fatalf("ReadTaskDependencyChanges of another project's task = %+v", changes)
	}
}

func TestTheDefinitionReadQueries(t *testing.T) {
	t.Parallel()
	ctx, db, q := t.Context(), readDB(t), New()
	document := must(q.ReadDocument(ctx, db, readID("doc1")))(t)
	workflow := must(q.ReadWorkflow(ctx, db, readID("wa")))(t)
	if string(document.Content) != `{"n": 1}` || !slices.Equal(readNamesOf(workflow.Versions), []string{"va1", "va2"}) {
		t.Fatalf("ReadDocument = %+v, ReadWorkflow = %+v", document, workflow)
	}
	version := must(q.ReadVersion(ctx, db, ReadVersionParams{Workflow: readID("wa"), Version: readID("va2")}))(t)
	if version.InitialState != readID("a1") || !slices.Equal(readNamesOf(version.FinishedStates), []string{"a3"}) ||
		version.MaxDepth.Int32 != 2 || !strings.Contains(string(version.States), `"name": "review"`) {
		t.Fatalf("ReadVersion = %+v", version)
	}
}

// readFake is a database whose Query fails with query, or answers rows.
type readFake struct {
	DBTX
	query error
	rows  pgx.Rows
}

func (f readFake) Query(context.Context, string, ...any) (pgx.Rows, error) { return f.rows, f.query }

// readFakeRows has one row when row is set. Its Scan fails with scan, and
// its Err is err.
type readFakeRows struct {
	pgx.Rows
	row       bool
	scan, err error
}

func (r *readFakeRows) Next() bool {
	next := r.row
	r.row = false
	return next
}

func (r *readFakeRows) Scan(...any) error { return r.scan }
func (r *readFakeRows) Err() error        { return r.err }
func (r *readFakeRows) Close()            {}

// Each list's query fails when its statement does, when a row cannot be
// read, and when reading the rows fails.
func TestTheReadListsFail(t *testing.T) {
	t.Parallel()
	ctx, q, failed := t.Context(), New(), errors.New("failed")
	for _, list := range []func(DBTX) (any, error){
		func(db DBTX) (any, error) { return q.ReadReadyTasks(ctx, db, ReadReadyTasksParams{}) },
		func(db DBTX) (any, error) { return q.ReadTasks(ctx, db, ReadTasksParams{}) },
		func(db DBTX) (any, error) { return q.ReadTaskStatuses(ctx, db, ReadTaskStatusesParams{}) },
		func(db DBTX) (any, error) { return q.ReadTaskWaits(ctx, db, ReadTaskWaitsParams{}) },
		func(db DBTX) (any, error) {
			return q.ReadTaskDependencyChanges(ctx, db, ReadTaskDependencyChangesParams{})
		},
		func(db DBTX) (any, error) { return q.ReadTaskDocuments(ctx, db, ReadTaskDocumentsParams{}) },
	} {
		for _, db := range []readFake{{query: failed}, {rows: &readFakeRows{row: true, scan: failed}}, {rows: &readFakeRows{err: failed}}} {
			if _, err := list(db); !errors.Is(err, failed) {
				t.Fatalf("a failed list: %v", err)
			}
		}
	}
}

// readPlan is what TestTheReadPlansUseTheirIndexes reads of a plan: its
// nodes' index names, index conditions and filters.
type readPlan struct {
	indexes, conditions, filters []string
}

func (p *readPlan) add(node map[string]any) {
	for key, list := range map[string]*[]string{"Index Name": &p.indexes, "Index Cond": &p.conditions, "Filter": &p.filters} {
		if v, ok := node[key].(string); ok {
			*list = append(*list, v)
		}
	}
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		p.add(child.(map[string]any))
	}
}

// The reads' generic plans, which pgx's prepared statements run from their
// sixth run on, forced here with plan_cache_mode, and with sequential scans
// off so that the fixture's small tables plan as large ones would. Each
// list's page bound (after) is an index condition, not a filter, so a page
// reads only from its bound. The lists of a project's tasks, its WIP, and
// a task's children and dependents use 0004's indexes.
func TestTheReadPlansUseTheirIndexes(t *testing.T) {
	t.Parallel()
	ctx, db := t.Context(), readDB(t)
	if _, err := db.Exec(ctx, "SET plan_cache_mode = force_generic_plan; SET enable_seqscan = off"); err != nil {
		t.Fatal(err)
	}
	p, task := "'"+readID("p").String()+"'", "'"+readID("t1").String()+"'"
	for i, c := range []struct {
		sql, args string
		indexes   []string
		bounded   bool
	}{
		{readReadyTasks, "(NULL, 11, " + p + ")", []string{"tasks_project_id_id_idx"}, true},
		{readTasks, "(NULL, NULL, 11, " + p + ")", []string{"tasks_project_id_id_idx"}, true},
		{readTaskStatuses, "(" + task + ", NULL, 11, " + p + ")", nil, true},
		{readTaskWaits, "(" + task + ", NULL, 11, " + p + ")", nil, true},
		{readTaskDependencyChanges, "(" + task + ", NULL, 11, " + p + ")", nil, true},
		{readTaskDocuments, "(" + task + ", NULL, 11, " + p + ")", nil, true},
		{readProjectWIP, "(" + p + ")", []string{"tasks_project_id_id_idx"}, false},
		{readTask, "(" + task + ", " + p + ")", []string{"task_parents_parent_id_idx", "dependency_changes_depends_on_idx"}, false},
		// A write's lookup: attach_documents names a wait's close by its own id (0005).
		{waitCloseInProject, "(" + task + ", " + p + ")", []string{"wait_closes_id_key"}, false},
	} {
		plan := readExplain(t, db, "read_plan_"+strconv.Itoa(i), c.sql, c.args)
		bound := func(conds []string) bool {
			return slices.ContainsFunc(conds, func(s string) bool { return strings.Contains(s, "COALESCE($") })
		}
		if bound(plan.conditions) != c.bounded || bound(plan.filters) || !readContainsAll(plan.indexes, c.indexes) {
			t.Fatalf("plan %d: %+v", i, plan)
		}
	}
}

// readExplain prepares sql as name and reads the plan of its run with args.
func readExplain(t *testing.T, db *pgx.Conn, name, sql, args string) readPlan {
	t.Helper()
	var raw []byte
	_, err := db.Exec(t.Context(), "PREPARE "+name+" AS "+sql)
	if err == nil {
		err = db.QueryRow(t.Context(), "EXPLAIN (FORMAT JSON) EXECUTE "+name+args).Scan(&raw)
	}
	var doc []map[string]any
	if err == nil {
		err = json.Unmarshal(raw, &doc)
	}
	if err != nil {
		t.Fatal(err)
	}
	var plan readPlan
	plan.add(doc[0]["Plan"].(map[string]any))
	return plan
}

func readContainsAll(have, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}
