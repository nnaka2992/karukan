package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nnaka2992/karukan/internal/id"
)

// readScene adds records to a test's database as its administrator, with SQL
// that keeps the schema's constraints, for the reads to read as the
// service. Its records are queued and written in one transaction by
// commit (the foreign keys are checked at COMMIT). Its ids are uuidv7s an
// hour old, a millisecond apart: in the order the scene made them, and
// below the ids the database makes now.
type readScene struct {
	t        *testing.T
	admin    *pgxpool.Pool
	server   *Server
	clock    time.Time
	batch    *pgx.Batch
	versions map[pgtype.UUID]pgtype.UUID // each version's workflow
	tasks    map[pgtype.UUID]readSceneTask
}

// readSceneTask is what the scene knows of a task: its workflow and latest
// status row.
type readSceneTask struct{ workflow, status pgtype.UUID }

func newReadScene(t *testing.T, e *env) *readScene {
	return &readScene{t: t, admin: e.admin, server: e.server, clock: time.Now().Add(-time.Hour), batch: &pgx.Batch{},
		versions: map[pgtype.UUID]pgtype.UUID{}, tasks: map[pgtype.UUID]readSceneTask{}}
}

// id is a new id, greater than every id the scene made before.
func (s *readScene) id() pgtype.UUID {
	s.clock = s.clock.Add(time.Millisecond)
	return id.V7(s.clock)
}

func (s *readScene) queue(sql string, args ...any) {
	s.batch.Queue(sql, args...)
}

// commit writes what the scene queued, in one transaction.
func (s *readScene) commit() {
	s.t.Helper()
	b := s.batch
	s.batch = &pgx.Batch{}
	if err := pgx.BeginFunc(s.t.Context(), s.admin, func(tx pgx.Tx) error { return tx.SendBatch(s.t.Context(), b).Close() }); err != nil {
		s.t.Fatal(err)
	}
}

func (s *readScene) schema(target string) pgtype.UUID {
	schema := s.id()
	s.queue(`INSERT INTO content_schemas (id, target, schema) VALUES ($1, $2, '{"type": "object"}')`, schema, target)
	return schema
}

func (s *readScene) document(schema pgtype.UUID, content string) pgtype.UUID {
	document := s.id()
	s.queue("INSERT INTO documents (id, schema_id, content) VALUES ($1, $2, $3)", document, schema, content)
	return document
}

// attach links documents to a record in table, one of the link tables:
// each has the columns (record, document).
func (s *readScene) attach(table string, record pgtype.UUID, documents ...pgtype.UUID) {
	for _, document := range documents {
		s.queue("INSERT INTO "+table+" VALUES ($1, $2)", record, document)
	}
}

func (s *readScene) workflow() pgtype.UUID {
	workflow := s.id()
	s.queue("INSERT INTO workflows (id) VALUES ($1)", workflow)
	return workflow
}

// states are n new state ids.
func (s *readScene) states(n int) []pgtype.UUID {
	states := make([]pgtype.UUID, n)
	for i := range states {
		states[i] = s.id()
	}
	return states
}

// readSceneVersion is a version's definition. A state's name is its index in
// states, unless names gives one.
type readSceneVersion struct {
	states                 []pgtype.UUID
	names                  []string
	initial                pgtype.UUID
	transitions            [][2]pgtype.UUID
	conditions             []readSceneCondition
	blocked, finished, wip []pgtype.UUID
	maxDepth               int32 // 0: no limit
	siblingOnly            bool
	documents              []pgtype.UUID
}

type readSceneCondition struct {
	state    pgtype.UUID
	relation string
}

func (v readSceneVersion) name(i int) string {
	if i < len(v.names) {
		return v.names[i]
	}
	return "s" + strconv.Itoa(i)
}

func (s *readScene) version(workflow pgtype.UUID, v readSceneVersion) pgtype.UUID {
	version := s.id()
	s.versions[version] = workflow
	s.queue("INSERT INTO versions (workflow_id, id, initial_state) VALUES ($1, $2, $3)", workflow, version, v.initial)
	for i, state := range v.states {
		s.queue("INSERT INTO version_states (version_id, state_id, name) VALUES ($1, $2, $3)", version, state, v.name(i))
	}
	for _, x := range v.transitions {
		s.queue("INSERT INTO transitions (version_id, from_state, to_state) VALUES ($1, $2, $3)", version, x[0], x[1])
	}
	for _, c := range v.conditions {
		s.queue("INSERT INTO conditions (version_id, state_id, relation) VALUES ($1, $2, $3)", version, c.state, c.relation)
	}
	s.attach("blocked_states", version, v.blocked...)
	s.attach("finished_states", version, v.finished...)
	s.attach("wip_states", version, v.wip...)
	s.attach("version_documents", version, v.documents...)
	if v.maxDepth > 0 {
		s.queue("INSERT INTO version_depth_limits (version_id, max_depth) VALUES ($1, $2)", version, v.maxDepth)
	}
	if v.siblingOnly {
		s.queue("INSERT INTO version_sibling_only_dependencies (version_id) VALUES ($1)", version)
	}
	return version
}

func (s *readScene) project() pgtype.UUID {
	project := s.id()
	s.queue("INSERT INTO projects (id) VALUES ($1)", project)
	return project
}

// task makes a task of project in version and state (its first status row),
// the child of parent when one is given.
func (s *readScene) task(project, version, state pgtype.UUID, parent ...pgtype.UUID) pgtype.UUID {
	task, workflow := s.id(), s.versions[version]
	s.queue("INSERT INTO tasks (id, project_id, workflow_id) VALUES ($1, $2, $3)", task, project, workflow)
	for _, p := range parent {
		s.queue("INSERT INTO task_parents (project_id, task_id, parent_id) VALUES ($1, $2, $3)", project, task, p)
	}
	s.tasks[task] = readSceneTask{workflow: workflow}
	s.move(task, version, state)
	return task
}

// move adds a status row to task, after its latest: version and state.
func (s *readScene) move(task, version, state pgtype.UUID) pgtype.UUID {
	status, t := s.id(), s.tasks[task]
	s.queue("INSERT INTO task_status (task_id, id, prev_id, workflow_id, version_id, state_id) VALUES ($1, $2, $3, $4, $5, $6)",
		task, status, t.status, t.workflow, version, state)
	s.tasks[task] = readSceneTask{t.workflow, status}
	return status
}

func (s *readScene) wait(task pgtype.UUID) pgtype.UUID {
	wait := s.id()
	s.queue("INSERT INTO waits (task_id, id) VALUES ($1, $2)", task, wait)
	return wait
}

func (s *readScene) closeWait(wait pgtype.UUID) pgtype.UUID {
	closed := s.id()
	s.queue("INSERT INTO wait_closes (wait_id, id) VALUES ($1, $2)", wait, closed)
	return closed
}

// depend adds a change, add or remove, of task's dependency on on.
func (s *readScene) depend(project, task, on pgtype.UUID, change string) pgtype.UUID {
	made := s.id()
	s.queue("INSERT INTO dependency_changes (project_id, task_id, depends_on, id, change) VALUES ($1, $2, $3, $4, $5)",
		project, task, on, made, change)
	return made
}

// get reads path as the service and returns its 200 answer, decoded.
func (s *readScene) get(path string) any {
	s.t.Helper()
	r := do(s.t, s.server, http.MethodGet, path, "", nil)
	if r.status != http.StatusOK || r.contentType != "application/json" {
		s.t.Fatalf("GET %s = %d %s %s", path, r.status, r.contentType, r.body)
	}
	var v any
	if err := json.Unmarshal([]byte(r.body), &v); err != nil {
		s.t.Fatalf("GET %s: %v", path, err)
	}
	return v
}

// want fails the test unless GET path answers want, as JSON.
func (s *readScene) want(path string, want any) {
	s.t.Helper()
	got := s.get(path)
	raw, err := json.Marshal(want)
	var expected any
	if err == nil {
		err = json.Unmarshal(raw, &expected)
	}
	if err != nil {
		s.t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		body, _ := json.Marshal(got)
		s.t.Fatalf("GET %s =\n%s\nwant\n%s", path, body, raw)
	}
}

// readIDs is ids as a JSON array: [] when there are none.
func readIDs(ids ...pgtype.UUID) []pgtype.UUID {
	return append([]pgtype.UUID{}, ids...)
}
