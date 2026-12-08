package changes

import (
	"context"
	"encoding/json"
	"flag"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/idempotency"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/rules"
)

// TestMain fixes rapid's seed, so the properties check the same cases on
// every run (CI must not flake); -rapid.seed or RAPID_SEED picks another.
// It also bounds how many tests run at once (dbtest.Parallel), since they
// share the server with the other packages' tests.
func TestMain(m *testing.M) {
	flag.Parse()
	if os.Getenv("RAPID_SEED") == "" && flag.Lookup("rapid.seed").Value.String() == "0" {
		_ = flag.Set("rapid.seed", "1")
	}
	dbtest.LimitParallel(flag.CommandLine)
	os.Exit(m.Run())
}

// tb is what the helpers need of a test.
type tb interface {
	Helper()
	Context() context.Context
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

// env is a database with the oracle and the fixture's definitions, the
// service's pool on it (SELECT and INSERT only), and a service.
type env struct {
	adminURL string
	admin    *pgxpool.Pool
	pool     *pgxpool.Pool
	runner   *call.Runner
	service  *Service
	fx       *fixture
	logged   *syncBuffer
}

type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := dbtest.New(t)
	dbtest.Oracle(t, db)
	e := &env{adminURL: db, logged: &syncBuffer{}}
	e.admin, e.pool = connect(t, db, 4), connect(t, dbtest.Service(t, db), 4)
	e.runner = &call.Runner{DB: e.pool, Log: slog.New(slog.NewTextHandler(e.logged, nil))}
	e.service = New(100)
	e.fx = seed(t, e.admin)
	return e
}

// connect is a pool on url of at most conns connections: the tests of
// every package share one server (dbtest.Parallel, dbtest.TestConnections).
func connect(t *testing.T, url string, conns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = conns
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// exec runs a statement as the administrator.
func (e *env) exec(t tb, sql string, args ...any) {
	t.Helper()
	if _, err := e.admin.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// newProject makes a project.
func (e *env) newProject(t tb) rules.ID {
	t.Helper()
	var p pgtype.UUID
	if err := e.admin.QueryRow(t.Context(), `INSERT INTO projects DEFAULT VALUES RETURNING id`).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p.Bytes
}

// prepare is what internal/api does before the transaction, without HTTP:
// Read, the documents' targets (their contents are not checked here), Route
// and Versions; and the call.
func (e *env) prepare(t tb, s *Service, project rules.ID, key pgtype.UUID, req Request) (call.Call, error) {
	t.Helper()
	c, err := e.changes(t, s, project, req)
	if err != nil {
		return call.Call{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return call.Call{Key: key.String(), Digest: idempotency.Digest("POST /projects/"+idText(project)+"/changes", body),
		Lock: s.Lock(c), Body: s.Body(c)}, nil
}

// changes reads req as internal/api does before the transaction.
func (e *env) changes(t tb, s *Service, project rules.ID, req Request) (*Changes, error) {
	t.Helper()
	c, err := Read(project, req, s.MaxOperations)
	if err != nil {
		return nil, err
	}
	docs := c.Documents()
	for i := range docs {
		docs[i].Target = e.fx.targetOf[docs[i].Schema.Bytes]
	}
	if err := c.Route(docs); err != nil {
		return nil, err
	}
	return c, s.Versions(t.Context(), e.pool, c)
}

// run runs a call with runner as the service does.
func (e *env) run(t tb, runner *call.Runner, s *Service, project rules.ID, key pgtype.UUID, req Request) call.Response {
	t.Helper()
	c, err := e.prepare(t, s, project, key, req)
	if err != nil {
		return runner.Refuse(t.Context(), err)
	}
	return runner.Run(context.WithoutCancel(t.Context()), c)
}

func newKey() pgtype.UUID {
	return id.V7(time.Now())
}

// outcome is a response read back.
type outcome struct {
	status     int
	answer     Answer
	problem    problem.Problem
	body       string
	violations []problem.Violation
}

func read(t tb, r call.Response) outcome {
	t.Helper()
	o := outcome{status: r.Status, body: string(r.Body)}
	var err error
	if r.Problem {
		err = json.Unmarshal(r.Body, &o.problem)
		o.violations = o.problem.Violations
	} else {
		err = json.Unmarshal(r.Body, &o.answer)
	}
	if err != nil {
		t.Fatalf("%d %s: %v", r.Status, r.Body, err)
	}
	// A problem of an op names it in its detail too, as its first words:
	// a client that shows only the code and the detail still shows it.
	if op := o.problem.Op; op != nil && !strings.HasPrefix(o.problem.Detail, "op "+strconv.Itoa(*op)+": ") {
		t.Fatalf("%d %s: the detail does not name op %d", r.Status, r.Body, *op)
	}
	return o
}

// The fixture: the definitions the prototype that tested the API
// specification seeded. Workflow at has versions v1, v2 (a depth limit of 3),
// v3 (dependencies only between siblings) and vi (its initial state
// counted); workflow bt has b1 and b2, with state ids of its own, so a
// related task's state looked up in the checking task's version is never
// finished there.

// vdef is a version in short form: states by short name, transitions
// "from>to", conditions "state|relation".
type vdef struct {
	name, workflow, initial string
	states, trans, conds    []string
	blocked, finished, wip  []string
	maxDepth                int
	siblingOnly             bool
}

var (
	atBase = []string{"ns>ip", "ip>pd", "pd>ip", "pd>cp", "pd>ns", "ip>ns", "ns>cx", "ip>cx", "pd>cx"}
	btBase = []string{"td>dg", "dg>hd", "hd>dg", "dg>fi", "fi>dg", "td>dr", "dg>dr"}
)

var versionDefs = []vdef{
	{name: "v1", workflow: "at", initial: "ns", states: []string{"ns", "ip", "pd", "cp", "cx"}, trans: atBase,
		conds: []string{"ip|dependency", "cx|child", "cp|child"}, blocked: []string{"pd"}, finished: []string{"cp", "cx"}, wip: []string{"ip"}},
	{name: "v2", workflow: "at", initial: "ns", states: []string{"ns", "ip", "pd", "cp", "cx", "rv", "wn"},
		trans: append(slices.Clone(atBase), "ip>rv", "rv>ip", "rv>pd", "rv>cx", "pd>wn"),
		conds: []string{"ip|dependency", "cx|child", "cp|child", "ip|child"}, blocked: []string{"pd"},
		finished: []string{"cp", "wn", "cx"}, wip: []string{"ip", "rv"}, maxDepth: 3},
	{name: "v3", workflow: "at", initial: "ns", states: []string{"ns", "ip", "pd", "cp", "cx"}, trans: atBase,
		conds: []string{"ip|dependency", "cx|child", "cp|child"}, blocked: []string{"pd"}, finished: []string{"cp", "cx"},
		wip: []string{"ip", "pd"}, siblingOnly: true},
	{name: "vi", workflow: "at", initial: "ip", states: []string{"ns", "ip", "pd", "cp", "cx"}, trans: atBase,
		conds: []string{"ip|dependency", "cx|child", "cp|child"}, blocked: []string{"pd"}, finished: []string{"cp", "cx"},
		wip: []string{"ip", "pd"}},
	{name: "b1", workflow: "bt", initial: "td", states: []string{"td", "dg", "hd", "fi", "dr"}, trans: btBase,
		conds: []string{"dg|dependency", "fi|child"}, blocked: []string{"hd"}, finished: []string{"fi", "dr"}, wip: []string{"dg"}},
	{name: "b2", workflow: "bt", initial: "td", states: []string{"td", "dg", "hd", "fi", "dr", "rw"},
		trans: append(slices.Clone(btBase), "dg>rw", "rw>dg", "rw>fi"),
		conds: []string{"dg|dependency", "rw|child", "fi|child", "fi|dependency"}, blocked: []string{"hd"},
		finished: []string{"fi", "dr"}, wip: []string{"dg", "rw"}},
}

// fixture is the definitions as the database holds them.
type fixture struct {
	version  map[string]rules.ID // by name
	state    map[string]rules.ID // by short name (unique across the workflows)
	name     map[rules.ID]string // versions' and states' names
	defs     rules.Definitions
	workflow map[rules.ID]rules.ID // each version's
	// versions are each workflow's versions, oldest first, by workflow name.
	versions map[string][]rules.ID
	schema   map[string]pgtype.UUID // a content schema per target
	targetOf map[rules.ID]string
}

var targets = []string{"workflow", "version", "project", "task", "status", "wait", "wait_close", "dependency_change"}

// seed writes the fixture as the administrator, ids made by the database
// in order (a later version's id is larger).
func seed(t *testing.T, admin *pgxpool.Pool) *fixture {
	t.Helper()
	ctx := t.Context()
	fx := &fixture{version: map[string]rules.ID{}, state: map[string]rules.ID{}, name: map[rules.ID]string{}, defs: rules.Definitions{},
		workflow: map[rules.ID]rules.ID{}, versions: map[string][]rules.ID{}, schema: map[string]pgtype.UUID{}, targetOf: map[rules.ID]string{}}
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	newID := func(sql string, args ...any) rules.ID {
		var u pgtype.UUID
		if err := tx.QueryRow(ctx, sql, args...).Scan(&u); err != nil {
			t.Fatal(err)
		}
		return u.Bytes
	}
	for _, target := range targets {
		s := newID(`INSERT INTO content_schemas (target, schema) VALUES ($1::content_target, 'true') RETURNING id`, target)
		fx.schema[target], fx.targetOf[s] = uuid(s), target
	}
	workflows := map[string]rules.ID{}
	for _, d := range versionDefs {
		if _, ok := workflows[d.workflow]; !ok {
			workflows[d.workflow] = newID(`INSERT INTO workflows DEFAULT VALUES RETURNING id`)
		}
		fx.newStates(d.states, newID)
		v := newID(`SELECT uuidv7()`)
		fx.version[d.name], fx.name[v], fx.workflow[v] = v, d.name, workflows[d.workflow]
		fx.versions[d.workflow] = append(fx.versions[d.workflow], v)
		fx.defs[v] = fx.definition(d)
		fx.insert(t, tx, d, v, workflows[d.workflow])
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return fx
}

// newStates gives each state not named yet an id.
func (fx *fixture) newStates(states []string, newID func(string, ...any) rules.ID) {
	for _, s := range states {
		if _, ok := fx.state[s]; !ok {
			fx.state[s] = newID(`SELECT uuidv7()`)
			fx.name[fx.state[s]] = s
		}
	}
}

// definition is d as internal/rules reads it.
func (fx *fixture) definition(d vdef) rules.Version {
	set := func(names []string) map[rules.ID]bool {
		out := map[rules.ID]bool{}
		for _, n := range names {
			out[fx.state[n]] = true
		}
		return out
	}
	v := rules.Version{Initial: fx.state[d.initial], States: set(d.states), Transitions: map[[2]rules.ID]bool{},
		Conditions: map[rules.Condition]bool{}, Blocked: set(d.blocked), Finished: set(d.finished), WIP: set(d.wip),
		MaxDepth: d.maxDepth, SiblingOnly: d.siblingOnly}
	for _, tr := range d.trans {
		from, to, _ := strings.Cut(tr, ">")
		v.Transitions[[2]rules.ID{fx.state[from], fx.state[to]}] = true
	}
	for _, c := range d.conds {
		state, rel, _ := strings.Cut(c, "|")
		v.Conditions[rules.Condition{State: fx.state[state], Relation: map[string]rules.Relation{"dependency": rules.Dependency, "child": rules.Child}[rel]}] = true
	}
	return v
}

// insert writes version v of d.
func (fx *fixture) insert(t *testing.T, tx pgx.Tx, d vdef, v, workflow rules.ID) {
	t.Helper()
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO versions (workflow_id, id, initial_state) VALUES ($1, $2, $3)`, uuid(workflow), uuid(v), uuid(fx.state[d.initial]))
	for _, s := range d.states {
		exec(`INSERT INTO version_states VALUES ($1, $2, $3)`, uuid(v), uuid(fx.state[s]), s)
	}
	for _, tr := range d.trans {
		from, to, _ := strings.Cut(tr, ">")
		exec(`INSERT INTO transitions VALUES ($1, $2, $3)`, uuid(v), uuid(fx.state[from]), uuid(fx.state[to]))
	}
	for _, c := range d.conds {
		state, rel, _ := strings.Cut(c, "|")
		exec(`INSERT INTO conditions VALUES ($1, $2, $3::relation)`, uuid(v), uuid(fx.state[state]), rel)
	}
	for table, states := range map[string][]string{"blocked_states": d.blocked, "finished_states": d.finished, "wip_states": d.wip} {
		for _, s := range states {
			exec(`INSERT INTO `+table+` VALUES ($1, $2)`, uuid(v), uuid(fx.state[s]))
		}
	}
	if d.maxDepth > 0 {
		exec(`INSERT INTO version_depth_limits VALUES ($1, $2)`, uuid(v), d.maxDepth)
	}
	if d.siblingOnly {
		exec(`INSERT INTO version_sibling_only_dependencies VALUES ($1)`, uuid(v))
	}
}
