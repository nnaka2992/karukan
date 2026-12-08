package changes

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/rules"
)

// The random calls of the prototype (gen.go): read from the project's rows
// without locks, often legal, sometimes wrong (rules, documents), sometimes
// overtaken by other writers.

// gtask is a task as the generator reads it.
type gtask struct {
	id             string
	version, state rules.ID
	parent         string
	deps           []string
	waits          map[string]bool // by id, true while open
}

func (t *gtask) openWaits() []string {
	var out []string
	for w, open := range t.waits {
		if open {
			out = append(out, w)
		}
	}
	slices.Sort(out)
	return out
}

// gstate is a project as the generator reads it, from the oracle's views.
type gstate struct {
	project rules.ID
	tasks   map[string]*gtask
	ids     []string // sorted
}

func (e *env) readState(t tb, project rules.ID) *gstate {
	t.Helper()
	ctx := t.Context()
	st := &gstate{project: project, tasks: map[string]*gtask{}}
	rows, err := e.admin.Query(ctx, `SELECT t.id::text, c.version_id, c.state_id, coalesce(p.parent_id::text, '')
		FROM tasks t JOIN cur c ON c.task_id = t.id LEFT JOIN task_parents p ON p.task_id = t.id WHERE t.project_id = $1`, uuid(project))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		g := &gtask{waits: map[string]bool{}}
		var version, state pgtype.UUID
		if err := rows.Scan(&g.id, &version, &state, &g.parent); err != nil {
			t.Fatal(err)
		}
		g.version, g.state = version.Bytes, state.Bytes
		st.tasks[g.id] = g
		st.ids = append(st.ids, g.id)
	}
	rows.Close()
	slices.Sort(st.ids)
	e.readLinks(t, st)
	return st
}

// readLinks reads st's dependencies and waits. Each read is a statement of
// its own: a task another call committed between them is not part of the
// state.
func (e *env) readLinks(t tb, st *gstate) {
	project := st.project
	for _, pair := range e.pairs(t, `SELECT task_id::text, depends_on::text FROM cur_deps WHERE project_id = $1 ORDER BY 1, 2`, project) {
		if g := st.tasks[pair[0]]; g != nil && st.tasks[pair[1]] != nil {
			g.deps = append(g.deps, pair[1])
		}
	}
	for _, pair := range e.pairs(t, `SELECT w.id::text, w.task_id::text || (EXISTS (SELECT FROM wait_closes z WHERE z.wait_id = w.id))::text
		FROM waits w JOIN tasks t ON t.id = w.task_id WHERE t.project_id = $1`, project) {
		if g := st.tasks[pair[1][:36]]; g != nil {
			g.waits[pair[0]] = pair[1][36:] != "true"
		}
	}
}

func (e *env) pairs(t tb, sql string, project rules.ID) [][2]string {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), sql, uuid(project))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			t.Fatal(err)
		}
		out = append(out, [2]string{a, b})
	}
	return out
}

func (st *gstate) dependents(id string) []string {
	var out []string
	for _, k := range st.ids {
		if slices.Contains(st.tasks[k].deps, id) {
			out = append(out, k)
		}
	}
	return out
}

func (st *gstate) children(id string) []string {
	var out []string
	for _, k := range st.ids {
		if st.tasks[k].parent == id {
			out = append(out, k)
		}
	}
	return out
}

// gen draws calls.
type gen struct {
	rng  *rand.Rand
	fx   *fixture
	docP float64 // how often an op has a document
	req  Request
	n    int
}

func (g *gen) p(x float64) bool { return g.rng.Float64() < x }

func pick[X any](g *gen, xs []X) X { return xs[g.rng.IntN(len(xs))] }

// doc adds a document for a record of kind; now and then of a schema for
// another kind.
func (g *gen) doc(kind string) string {
	ref := fmt.Sprintf("d%d", len(g.req.Documents)+1)
	target := kind
	if g.p(0.03) {
		target = pick(g, []string{"project", "wait"})
	}
	g.req.Documents = append(g.req.Documents, request.Document{Ref: ref, SchemaID: g.fx.schema[target].String(),
		Content: []byte(fmt.Sprintf(`{"call": %d}`, g.n))})
	return ref
}

func (g *gen) withDoc(o Operation, kind string) Operation {
	if g.p(g.docP) {
		o.Documents = []string{g.doc(kind)}
	}
	return o
}

func (g *gen) add(ops ...Operation) {
	g.req.Operations = append(g.req.Operations, ops...)
}

// stateOps moves t to target (none: one of its version's transitions, now
// and then any state), closing its open waits when the state is not
// blocked and opening one when it is.
func (g *gen) stateOps(t *gtask, target rules.ID) []Operation {
	v := g.fx.defs[t.version]
	to := target
	if to == (rules.ID{}) || !v.Transitions[[2]rules.ID{t.state, to}] && g.p(0.9) {
		to = g.nextState(t)
	}
	var ops []Operation
	open := t.openWaits()
	if len(open) > 0 && !v.Blocked[to] && g.p(0.8) {
		for _, w := range open {
			ops = append(ops, g.withDoc(Operation{Op: str(closeWait), Task: str(t.id), Wait: str(w)}, "wait_close"))
		}
	}
	ops = append(ops, g.withDoc(tr(t.id, idText(to)), "status"))
	if v.Blocked[to] && len(open) == 0 && g.p(0.7) {
		ops = append(ops, g.withDoc(ow(t.id), "wait"))
	}
	return ops
}

// nextState is one of t's version's transitions from its state; now and
// then, or when there is none, any state of the version.
func (g *gen) nextState(t *gtask) rules.ID {
	v := g.fx.defs[t.version]
	var choice []rules.ID
	if g.p(0.8) {
		for tr := range v.Transitions {
			if tr[0] == t.state {
				choice = append(choice, tr[1])
			}
		}
	}
	if len(choice) == 0 {
		choice = slices.Collect(maps.Keys(v.States))
	}
	slices.SortFunc(choice, compareIDs)
	return pick(g, choice)
}

func (g *gen) attach(st *gstate, t *gtask) Operation {
	var tg Target
	switch x := g.rng.IntN(4); {
	case x == 0:
		tg = Target{Kind: str("project"), ID: str(idText(st.project))}
	case x == 1 && len(t.waits) > 0:
		var ws []string
		for w := range t.waits {
			ws = append(ws, w)
		}
		slices.Sort(ws)
		tg = Target{Kind: str("wait"), ID: str(pick(g, ws))}
	default:
		tg = Target{Kind: str("task"), ID: str(t.id)}
	}
	return att(tg, g.doc(*tg.Kind))
}

// start is the working state of a version: in progress in workflow at,
// doing in bt.
func (g *gen) start(version rules.ID) rules.ID {
	if g.fx.defs[version].States[g.fx.state["ip"]] {
		return g.fx.state["ip"]
	}
	return g.fx.state["dg"]
}

// create adds a create_task, now and then with an op on the new task.
func (g *gen) create(ids []string, local *int) {
	*local++
	ref := fmt.Sprintf("n%d", *local)
	at, bt := g.fx.versions["at"], g.fx.versions["bt"]
	var version rules.ID
	switch x := g.rng.Float64(); {
	case x < 0.15:
		version = pick(g, bt)
	case x < 0.45:
		version = at[0]
	case x < 0.7:
		version = at[1]
	case x < 0.85:
		version = at[2]
	default:
		version = at[3]
	}
	parent := ""
	if len(ids) > 0 && g.p(0.45) {
		parent = pick(g, ids)
	}
	o := mk(ref, idText(version), parent)
	if g.p(g.docP) {
		o.Documents = []string{g.doc(pick(g, []string{"task", "task", "status"}))}
	}
	g.add(o)
	if g.p(0.3) && len(ids) > 0 {
		switch g.rng.IntN(3) {
		case 0:
			g.add(dep(ref, pick(g, ids)))
		case 1:
			g.add(tr(ref, idText(g.start(version))))
		default:
			g.add(ow(ref))
		}
	}
}

// call draws one call on st.
func (g *gen) call(st *gstate) Request {
	g.n++
	g.req = Request{}
	local := 0
	if len(st.ids) < 3 {
		g.create(st.ids, &local)
		return g.req
	}
	used := map[string]bool{}
	units := 1
	if x := g.rng.Float64(); x > 0.8 {
		units = 3
	} else if x > 0.5 {
		units = 2
	}
	for range units {
		g.unit(st, used, &local)
	}
	if len(g.req.Operations) == 0 {
		g.add(g.attach(st, st.tasks[pick(g, st.ids)]))
	}
	return g.req
}

// unit adds one of the prototype's kinds of change.
func (g *gen) unit(st *gstate, used map[string]bool, local *int) {
	t := st.tasks[pick(g, st.ids)]
	x := g.rng.IntN(100)
	moves := x >= 10 && x < 50 || x >= 84
	for k := 0; k < 8 && moves && g.terminal(t); k++ {
		t = st.tasks[pick(g, st.ids)]
	}
	if moves && used[t.id] && g.p(0.97) {
		return
	}
	switch {
	case x < 10:
		if len(st.ids) < 60 {
			g.create(st.ids, local)
		}
	case x < 45:
		used[t.id] = true
		g.add(g.stateOps(t, rules.ID{})...)
	case x < 50:
		used[t.id] = true
		g.add(g.withDoc(g.move(t), "status"))
	default:
		g.other(st, t, used, x)
	}
}

func (g *gen) other(st *gstate, t *gtask, used map[string]bool, x int) {
	switch {
	case x < 57:
		g.add(g.withDoc(ow(t.id), "wait"))
	case x < 64:
		g.closeAny(t)
	case x < 74:
		u := pick(g, st.ids)
		if ds := st.dependents(t.id); len(ds) > 0 && g.p(0.2) {
			u = pick(g, ds) // a cycle, now and then
		}
		g.add(g.withDoc(dep(t.id, u), "dependency_change"))
	case x < 80:
		u := pick(g, st.ids)
		if len(t.deps) > 0 && g.p(0.8) {
			u = pick(g, t.deps)
		}
		g.add(g.withDoc(undep(t.id, u), "dependency_change"))
	case x < 84:
		g.add(g.attach(st, t))
	case x < 92:
		g.finish(st, t, used)
	default:
		g.family(st, t, used)
	}
}

// closeAny closes one of t's waits, now and then a closed one.
func (g *gen) closeAny(t *gtask) {
	var ws []string
	for w, open := range t.waits {
		if open || g.p(0.15) {
			ws = append(ws, w)
		}
	}
	if len(ws) > 0 {
		slices.Sort(ws)
		g.add(g.withDoc(Operation{Op: str(closeWait), Task: str(t.id), Wait: str(pick(g, ws))}, "wait_close"))
	}
}

// finish finishes t and resumes the tasks that were only waiting for it.
func (g *gen) finish(st *gstate, t *gtask, used map[string]bool) {
	used[t.id] = true
	v := g.fx.defs[t.version]
	var target rules.ID
	for _, f := range slices.SortedFunc(maps.Keys(v.Finished), compareIDs) {
		if v.Transitions[[2]rules.ID{t.state, f}] {
			target = f
		}
	}
	g.add(g.stateOps(t, target)...)
	for _, d := range st.dependents(t.id) {
		dt := st.tasks[d]
		if g.fx.defs[dt.version].Blocked[dt.state] && len(dt.openWaits()) == 0 && !used[d] {
			used[d] = true
			g.add(g.stateOps(dt, g.start(dt.version))...)
		}
	}
}

// family moves a parent and its children to one state.
func (g *gen) family(st *gstate, t *gtask, used map[string]bool) {
	used[t.id] = true
	ops := g.stateOps(t, rules.ID{})
	var target rules.ID
	for _, o := range ops {
		if *o.Op == transition {
			target = mustID(*o.ToState)
		}
	}
	g.add(ops...)
	for _, c := range st.children(t.id) {
		if !used[c] {
			used[c] = true
			g.add(g.stateOps(st.tasks[c], target)...)
		}
	}
}

func (g *gen) terminal(t *gtask) bool {
	for tr := range g.fx.defs[t.version].Transitions {
		if tr[0] == t.state {
			return false
		}
	}
	return true
}

// move is a move_version, mostly to the next version of t's workflow; now
// and then to any version (of another workflow: 400), sometimes choosing a
// state. (The prototype mostly moved even those to the next version.)
func (g *gen) move(t *gtask) Operation {
	same := g.fx.versions["at"]
	if !slices.Contains(same, t.version) {
		same = g.fx.versions["bt"]
	}
	version := pick(g, same)
	if g.p(0.1) {
		version = pick(g, append(slices.Clone(g.fx.versions["at"]), g.fx.versions["bt"]...))
	} else if g.p(0.8) {
		for _, v := range same {
			if compareIDs(v, t.version) > 0 {
				version = v
				break
			}
		}
	}
	state := ""
	if g.p(0.25) {
		state = idText(pick(g, slices.SortedFunc(maps.Keys(g.fx.defs[version].States), compareIDs)))
	}
	return mv(t.id, idText(version), state)
}
