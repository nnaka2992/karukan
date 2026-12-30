package changes

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/rules"
)

// scene runs calls on one project, its tasks, waits, versions and states
// by name, as the prototype's known answers do (exp.go's H). A task the
// call creates is "$X"; one there before, "X". A wait is "w:X:k", task X's
// k-th wait. Each call is also judged by the SQL oracle (judge), and must
// write nothing when it is refused.
type scene struct {
	t       tb
	e       *env
	s       *Service
	runner  *call.Runner
	project rules.ID
	ids     map[string]string // tasks' and waits' ids by name
	names   map[string]string // the names by id
	docs    []request.Document
	// mismatches are the calls the oracle judged otherwise than the
	// service, and the refused calls that wrote rows.
	mismatches []string
}

func (e *env) newScene(t tb) *scene {
	return &scene{t: t, e: e, s: e.service, runner: e.runner, project: e.newProject(t), ids: map[string]string{}, names: map[string]string{}}
}

func str(s string) *string { return &s }

// sop is an op of a scene, its records by name.
type sop = Operation

func mk(name, version, parent string) sop {
	o := Operation{Op: str(createTask), Ref: str(name), Version: str(version)}
	if parent != "" {
		o.Parent = str(parent)
	}
	return o
}

func tr(task, state string) sop {
	return Operation{Op: str(transition), Task: str(task), ToState: str(state)}
}

func mv(task, version, state string) sop {
	o := Operation{Op: str(moveVersion), Task: str(task), Version: str(version)}
	if state != "" {
		o.ToState = str(state)
	}
	return o
}

func ow(task string) sop { return Operation{Op: str(openWait), Task: str(task)} }

func cw(task string, k int) sop {
	return Operation{Op: str(closeWait), Task: str(task), Wait: str(fmt.Sprintf("w:%s:%d", task, k))}
}

func dep(task, on string) sop {
	return Operation{Op: str(addDependency), Task: str(task), DependsOn: str(on)}
}

func undep(task, on string) sop {
	return Operation{Op: str(removeDependency), Task: str(task), DependsOn: str(on)}
}

func att(tg Target, docs ...string) sop {
	return Operation{Op: str(attachDocuments), Target: &tg, Documents: docs}
}

func withDocs(o sop, docs ...string) sop {
	o.Documents = docs
	return o
}

// name resolves a name: a task created by the call ("$X") is its ref X; a
// task or wait there before is its id; a version or a state its id;
// "project" the scene's project; anything else is itself.
func (sc *scene) name(s *string) *string {
	if s == nil {
		return nil
	}
	if ref, ok := strings.CutPrefix(*s, "$"); ok {
		return &ref
	}
	if id, ok := sc.ids[*s]; ok {
		return &id
	}
	fx := sc.e.fx
	if v, ok := fx.version[*s]; ok {
		return str(idText(v))
	}
	if st, ok := fx.state[*s]; ok {
		return str(idText(st))
	}
	if *s == "project" {
		return str(idText(sc.project))
	}
	return s
}

// request is ops resolved, with the documents given since the last call.
func (sc *scene) request(ops []sop) Request {
	req := sc.resolved(ops)
	req.Documents, sc.docs = sc.docs, nil
	return req
}

// resolved is ops resolved: a request without documents, which calls
// running at once may make.
func (sc *scene) resolved(ops []sop) Request {
	var req Request
	for _, o := range ops {
		o.Ref, o.Task, o.Parent, o.Version, o.ToState = sc.name(o.Ref), sc.name(o.Task), sc.name(o.Parent), sc.name(o.Version), sc.name(o.ToState)
		o.Wait, o.DependsOn = sc.name(o.Wait), sc.name(o.DependsOn)
		if o.Target != nil {
			tg := *o.Target
			tg.ID = sc.name(tg.ID)
			o.Target = &tg
		}
		req.Operations = append(req.Operations, o)
	}
	return req
}

// doc adds a document of target to the next call.
func (sc *scene) doc(ref, target string) string {
	sc.docs = append(sc.docs, request.Document{Ref: ref, SchemaID: sc.e.fx.schema[target].String(), Content: []byte(`{"note": "` + ref + `"}`)})
	return ref
}

// do runs ops as one call: the oracle judges it first (judge), then the
// service runs it; the outcome is remembered (record).
func (sc *scene) do(ops ...sop) outcome {
	sc.t.Helper()
	req := sc.request(ops)
	before := sc.e.counts(sc.t)
	judged := sc.e.judge(sc.t, sc.s, sc.project, req, sc.named)
	o := read(sc.t, sc.e.run(sc.t, sc.runner, sc.s, sc.project, newKey(), req))
	got := sc.verdict(o)
	if comparable(o) && got != judged {
		sc.mismatches = append(sc.mismatches, fmt.Sprintf("the service says [%s], the oracle [%s]", got, judged))
	}
	if after := sc.e.counts(sc.t); (o.status == 200) == (after == before) {
		sc.mismatches = append(sc.mismatches, fmt.Sprintf("%s, and the rows changed: %v", got, after != before))
	}
	sc.record(ops, o)
	return o
}

// comparable says whether the oracle judges o: an accepted call or a rule
// violation other than one that stops the call (shared code before that).
func comparable(o outcome) bool {
	return o.status == 200 || (o.status == 422 && o.problem.Type == "/problems/rule-violation" && !stops(o.violations))
}

func stops(v []problem.Violation) bool {
	return len(v) == 1 && slices.Contains([]string{"STATE_REQUIRED", "STATE_NOT_IN_VERSION", "VERSION_UNCHANGED", "WAIT_ALREADY_CLOSED"}, v[0].Rule)
}

// record remembers the tasks and waits an accepted call made.
func (sc *scene) record(ops []sop, o outcome) {
	if o.status != 200 {
		return
	}
	for _, r := range o.answer.Results {
		op := ops[r.Op]
		switch {
		case r.Task != nil:
			sc.ids[*op.Ref], sc.names[r.Task.String()] = r.Task.String(), *op.Ref
		case r.Wait != nil:
			sc.ids[sc.nextWait(strings.TrimPrefix(*op.Task, "$"))] = r.Wait.String()
		}
	}
}

// nextWait is the name of task's next wait.
func (sc *scene) nextWait(task string) string {
	k := 0
	for sc.ids[fmt.Sprintf("w:%s:%d", task, k)] != "" {
		k++
	}
	return fmt.Sprintf("w:%s:%d", task, k)
}

// named is a task's name, or its text when it has none.
func (sc *scene) named(task string) string {
	if n, ok := sc.names[task]; ok {
		return n
	}
	return task
}

// verdict is an outcome in short form: the status and, for a 400 or a 404,
// the code; for a rule violation, each rule and its task by name, sorted,
// the rules about dependencies and depth without their task (the oracle
// names each task on a cycle) and the WIP limits' without one.
func (sc *scene) verdict(o outcome) string {
	switch {
	case o.status == 200:
		return "200"
	case o.problem.Type != "/problems/rule-violation":
		return fmt.Sprintf("%d %s", o.status, o.problem.Code)
	}
	var keys []string
	for _, v := range o.violations {
		keys = append(keys, ruleKey(v.Rule, sc.named(v.Task)))
	}
	return "422 " + strings.Join(slices.Compact(slices.Sorted(slices.Values(keys))), ",")
}

func ruleKey(rule, task string) string {
	if task == "" || slices.Contains([]string{"CYCLE", "DEP_ALTERNATION", "SIBLING", "DEPTH"}, rule) {
		return rule
	}
	return rule + " " + task
}

// status is a task's latest status row.
func (sc *scene) status(task string) string {
	var s pgtype.UUID
	if err := sc.e.admin.QueryRow(sc.t.Context(), `SELECT id FROM task_status WHERE task_id = $1 ORDER BY id DESC LIMIT 1`, sc.ids[task]).Scan(&s); err != nil {
		sc.t.Fatal(err)
	}
	return s.String()
}

// oracle is what the oracle finds in the scene's project: "clean" or the
// violations.
func (sc *scene) oracle() string {
	found := sc.e.oracleProject(sc.t, sc.project)
	if len(found) == 0 {
		return "clean"
	}
	for i, f := range found {
		rule, task, _ := strings.Cut(f, " ")
		found[i] = ruleKey(rule, sc.named(task))
	}
	return "VIOLATED " + strings.Join(found, ", ")
}

// counts are the rows of every table.
func (e *env) counts(t tb) string {
	t.Helper()
	var s string
	if err := e.admin.QueryRow(t.Context(), `SELECT table_counts()`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// oracleProject is the oracle's violations in a project, "rule task".
func (e *env) oracleProject(t tb, project rules.ID) []string {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `SELECT rule || ' ' || coalesce(task::text, '') FROM violations((SELECT array_agg(id) FROM tasks WHERE project_id = $1))
		WHERE EXISTS (SELECT FROM tasks WHERE project_id = $1)
		UNION ALL SELECT rule || ' ' || coalesce(task::text, '') FROM link_violations($1)
		UNION ALL SELECT rule || ' ' || coalesce(task::text, '') FROM doc_violations($1)
		UNION ALL SELECT rule || ' ' || coalesce(task::text, '') FROM archive_violations($1) ORDER BY 1`, uuid(project))
	return collect(t, rows, err)
}

// collect reads rows of one text column.
func collect(t tb, rows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close()
}, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(s))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// judge is the oracle's verdict on a call: its rows written without the
// rules (load, rules.Apply and write: the service's own steps) in a
// transaction that is rolled back, and the oracle run on the project in it
// (the prototype's judge, idem.go's oracleIn). A call refused before the
// rules, or stopped by one, is judged by the service's code (shared).
func (e *env) judge(t tb, s *Service, project rules.ID, req Request, named func(string) string) string {
	t.Helper()
	ctx := t.Context()
	c, err := e.changes(t, s, project, req)
	if err != nil {
		return refusal(err)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	w, err := load(ctx, tx, c)
	if err != nil {
		return refusal(err)
	}
	res := rules.Apply(w.defs, w.project, c.rules())
	if res.Project == nil {
		v := res.Violations[0]
		return "422 " + ruleKey(string(v.Rule), named(keyText(v.Task)))
	}
	var before [2]int
	if err := tx.QueryRow(ctx, `SELECT wip_count_project($1), wip_count_global()`, uuid(project)).Scan(&before[0], &before[1]); err != nil {
		t.Fatal(err)
	}
	_, answer, err := s.write(ctx, tx, w, res)
	if err != nil {
		t.Fatal(err)
	}
	return e.oracleIn(t, tx, project, before, created(c, answer.(Answer), named))
}

// created names the tasks a call created by their refs, the others by
// named.
func created(c *Changes, a Answer, named func(string) string) func(string) string {
	refs := map[string]string{}
	for _, r := range a.Results {
		if r.Task != nil {
			refs[r.Task.String()] = c.ops[r.Op].ref
		}
	}
	return func(task string) string {
		if ref, ok := refs[task]; ok {
			return ref
		}
		return named(task)
	}
}

// oracleIn is the oracle's verdict on the project in tx.
func (e *env) oracleIn(t tb, tx pgx.Tx, project rules.ID, before [2]int, named func(string) string) string {
	t.Helper()
	ctx := t.Context()
	if _, err := tx.Exec(ctx, `SET CONSTRAINTS ALL IMMEDIATE`); err != nil {
		return "CONSTRAINT " + err.Error()
	}
	rows, err := tx.Query(ctx, `SELECT rule || ' ' || coalesce(task::text, '') FROM violations((SELECT array_agg(id) FROM tasks WHERE project_id = $1))
		WHERE EXISTS (SELECT FROM tasks WHERE project_id = $1)
		UNION ALL SELECT rule || ' ' || coalesce(task::text, '') FROM link_violations($1)
		UNION ALL SELECT rule || ' ' || coalesce(task::text, '') FROM doc_violations($1)
		UNION ALL SELECT rule FROM wip_violations($1, $2, $3)`, uuid(project), before[0], before[1])
	found := collect(t, rows, err)
	if len(found) == 0 {
		return "200"
	}
	var keys []string
	for _, f := range found {
		rule, task, _ := strings.Cut(f, " ")
		keys = append(keys, ruleKey(rule, named(task)))
	}
	return "422 " + strings.Join(slices.Compact(slices.Sorted(slices.Values(keys))), ",")
}

// refusal is an error's verdict: its status and code.
func refusal(err error) string {
	p := problem.From(err)
	return fmt.Sprintf("%d %s", p.Status, p.Code)
}
