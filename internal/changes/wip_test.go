package changes

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/rules"
)

// limit sets a project's WIP limit, or all of karukan's (project nil), as
// POST /projects/{project}/wip-limits and POST /wip-limits do.
func (e *env) limit(t tb, project *rules.ID, n int) {
	t.Helper()
	if project == nil {
		e.exec(t, `INSERT INTO global_wip_limits (max_wip) VALUES ($1)`, n)
		return
	}
	e.exec(t, `INSERT INTO project_wip_limits (project_id, max_wip) VALUES ($1, $2)`, uuid(*project), n)
}

// locksHeld runs ops on the scene with a runner that, before the call
// commits, counts the advisory locks it holds.
func (sc *scene) locksHeld(ops ...sop) (outcome, int) {
	sc.t.Helper()
	held := 0
	runner := *sc.runner
	runner.Hold = func(ctx context.Context) {
		if err := sc.e.admin.QueryRow(ctx, `SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
			WHERE l.locktype = 'advisory' AND a.datname = current_database()`).Scan(&held); err != nil {
			sc.t.Fatal(err)
		}
	}
	saved := sc.runner
	sc.runner = &runner
	defer func() { sc.runner = saved }()
	return sc.do(ops...), held
}

// The prototype's known answers about the WIP limits (wipexp.go,
// cmdWipKnown), on two projects P and Q.
func TestWIPKnownAnswers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := &answers{scene: e.newScene(t)}
	q := &answers{scene: e.newScene(t)}
	p.check("create A (v1, not started): not counted", "200", mk("A", "v1", ""))
	if o, held := p.locksHeld(tr("A", "ip")); p.verdict(o) != "200" || held != 3 {
		t.Fatalf("A to in progress raises the count with no limit: %s, holding %d locks (the project's shared, A's, the WIP lock)", p.verdict(o), held)
	}
	e.limit(t, &p.project, 1)
	e.limit(t, nil, 10)
	p.check("create B, C, D (v1)", "200", mk("B", "v1", ""), mk("C", "v1", ""), mk("D", "v1", ""))
	p.check("B to in progress: P would be 2 > 1", "422 WIP_PROJECT", tr("B", "ip"))
	p.check("create a task in vi (its initial state counted)", "422 WIP_PROJECT", mk("Vi", "vi", ""))
	p.check("create a task in v1 and start it in the call", "422 WIP_PROJECT", mk("N", "v1", ""), tr("$N", "ip"))
	p.check("net zero at the limit: A out, B in", "200", tr("A", "ns"), tr("B", "ip"))
	e.limit(t, &p.project, 0)
	p.check("raising while over the limit of 0: C in", "422 WIP_PROJECT", tr("C", "ip"))
	p.check("net zero while over: B out, C in", "200", tr("B", "ns"), tr("C", "ip"))
	p.check("lowering while over: C out", "200", tr("C", "ns"))
	p.check("raising from 0 with a limit of 0: D in", "422 WIP_PROJECT", tr("D", "ip"))
	p.check("neither: D cancelled", "200", tr("D", "cx"))
	e.limit(t, &p.project, 5)
	p.check("F (v1) in progress", "200", mk("F", "v1", ""), tr("$F", "ip"))
	p.check("F pending with a wait: out of the count in v1", "200", tr("F", "pd"), ow("F"))
	e.limit(t, &p.project, 0)
	p.check("move F to v3, where pending counts: raising", "422 WIP_PROJECT", mv("F", "v3", ""))
	e.limit(t, &p.project, 5)
	p.check("  .. with room", "200", mv("F", "v3", ""))
	p.check("G (v2) in progress, then in review (both counted in v2)", "200", mk("G", "v2", ""), tr("$G", "ip"))
	p.check("  ..", "200", tr("G", "rv"))
	e.limit(t, &p.project, 0)
	p.check("move G from v2's in review to v3's in progress: net zero", "200", mv("G", "v3", "ip"))
	e.limit(t, &p.project, 4)
	p.check("X and its child Y in vi, both counted: 2 + 2 = 4 fits", "200", mk("X", "vi", ""), mk("Y", "vi", "$X"))
	p.check("E depends on F, which runs", "200", mk("E", "v1", ""), dep("$E", "F"))
	p.check("E in progress: W4_DEPENDENCY and WIP_PROJECT both", "422 W4_DEPENDENCY E,WIP_PROJECT", tr("E", "ip"))
	var global int
	if err := e.admin.QueryRow(t.Context(), `SELECT wip_count_global()`).Scan(&global); err != nil {
		t.Fatal(err)
	}
	e.limit(t, nil, global)
	q.check("create K in Q (v1)", "200", mk("K", "v1", ""))
	q.check("K in progress: only all of karukan is over", "422 WIP_GLOBAL", tr("K", "ip"))
	e.limit(t, &q.project, 0)
	q.check("K in progress: both are over", "422 WIP_GLOBAL,WIP_PROJECT", tr("K", "ip"))
	p.check("lowering in P while all of karukan is at its limit: X and Y cancelled", "200", tr("Y", "cx"), tr("X", "cx"))
	q.check("K in progress: room in all of karukan, Q still 0", "422 WIP_PROJECT", tr("K", "ip"))
	for _, a := range []*answers{p, q} {
		if len(a.failed) > 0 || len(a.mismatches) > 0 || a.oracle() != "clean" {
			t.Errorf("failed %q; the oracle and the rows: %q; the oracle: %s", a.failed, a.mismatches, a.oracle())
		}
	}
}

// A violation's members: W4's related task and its state, the WIP limits'
// count and limit, op; no status row's id.
func TestTheViolationsSay(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := e.newScene(t)
	sc.do(mk("A", "v1", ""), mk("B", "v1", ""), dep("$B", "$A"), mk("C", "v1", ""))
	sc.do(tr("A", "ip"))
	e.limit(t, &sc.project, 1)
	o := sc.do(tr("C", "ip"), tr("B", "ip"), mk("D", "v1", "C"), dep("$D", "$D"))
	got := show(o.violations)
	want := `[{"rule":"W4_DEPENDENCY","op":1,"task":"` + sc.ids["B"] + `","related":{"task":"` + sc.ids["A"] + `","state":"` + idText(e.fx.state["ip"]) + `"}},` +
		`{"rule":"WIP_PROJECT","op":1,"count":3,"limit":1},{"rule":"CYCLE","op":3,"task":"D","related":{"task":"D"}}]`
	if got != want {
		t.Fatalf("violations %s\nwant %s", got, want)
	}
	rows, err := e.admin.Query(t.Context(), `SELECT id::text FROM task_status`)
	for _, s := range collect(t, rows, err) {
		if strings.Contains(o.body, s) {
			t.Fatalf("the 422 names status row %s: %s", s, o.body)
		}
	}
}

// lock is an advisory lock a call holds: its mode, and its key, a bigint
// or the int4 pair (the WIP lock) as "classid,objid".
type lock struct {
	mode, key string
}

// heldLocks runs ops on the scene and returns the advisory locks the call
// holds before it commits.
func (sc *scene) heldLocks(ops ...sop) (outcome, []lock) {
	sc.t.Helper()
	runner, held := sc.e.watchLocks(sc.t)
	saved := sc.runner
	sc.runner = runner
	defer func() { sc.runner = saved }()
	return sc.do(ops...), *held
}

// watchLocks is a runner that keeps, in the list, the advisory locks its
// call holds before it commits.
func (e *env) watchLocks(t tb) (*call.Runner, *[]lock) {
	held := &[]lock{}
	runner := *e.runner
	runner.Hold = func(ctx context.Context) {
		rows, err := e.admin.Query(ctx, `SELECT l.mode || ' ' || CASE l.objsubid WHEN 1 THEN ((l.classid::bigint << 32) | l.objid::bigint)::text
			ELSE l.classid || ',' || l.objid END FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
			WHERE l.locktype = 'advisory' AND a.datname = current_database() ORDER BY 1`)
		for _, s := range collect(t, rows, err) {
			mode, key, _ := strings.Cut(s, " ")
			*held = append(*held, lock{mode, key})
		}
	}
	return &runner, held
}

// The keys of the locks: a project's is -k - 1 and a task's k, k being the
// last 8 bytes of its id with the sign bit cleared; the WIP lock is the
// int4 pair (0x57495030, 0). A transition locks the project shared, then
// the task, its parent and its dependents; a dependency change the project
// alone, exclusively; a call that raises the count the WIP lock too.
func TestTheLocksAndTheirKeys(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := e.newScene(t)
	sc.do(mk("P", "v1", ""), mk("C", "v1", "$P"), mk("X", "v1", ""), dep("$X", "$C"), mk("Y", "v1", ""), mk("W", "v1", ""))
	key := func(name string) string { return fmt.Sprint(taskKey(mustID(sc.ids[name]))) }
	project := fmt.Sprint(-taskKey(sc.project) - 1)
	for _, c := range []struct {
		ops  []sop
		want []lock
	}{
		{[]sop{tr("C", "cx")}, []lock{{"ExclusiveLock", key("C")}, {"ExclusiveLock", key("P")}, {"ExclusiveLock", key("X")}, {"ShareLock", project}}},
		{[]sop{dep("Y", "P")}, []lock{{"ExclusiveLock", project}}},
		{[]sop{tr("W", "ip")}, []lock{{"ExclusiveLock", "1464422448,0"}, {"ExclusiveLock", key("W")}, {"ShareLock", project}}},
		{[]sop{mk("Z", "v1", "P")}, []lock{{"ExclusiveLock", key("P")}, {"ShareLock", project}}},
	} {
		o, held := sc.heldLocks(c.ops...)
		slices.SortFunc(held, func(a, b lock) int { return strings.Compare(a.mode+a.key, b.mode+b.key) })
		slices.SortFunc(c.want, func(a, b lock) int { return strings.Compare(a.mode+a.key, b.mode+b.key) })
		if o.status != 200 || !slices.Equal(held, c.want) {
			t.Errorf("%s: %d; held %v, want %v", show(sc.request(c.ops).Operations), o.status, held, c.want)
		}
	}
	if p := taskKey(sc.project); p < 0 || -p-1 >= 0 {
		t.Fatalf("the project's key %d", p)
	}
}

// The WIP limits' violations come in one order, by op and rule, whether
// the call breaks them alone (checked under the WIP lock) or with another
// rule (read without it).
func TestTheWIPViolationsComeInOneOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := e.newScene(t)
	sc.do(mk("A", "v1", ""), mk("B", "v1", ""))
	e.limit(t, &sc.project, 0)
	e.limit(t, nil, 0)
	rules := func(o outcome) []string {
		var out []string
		for _, v := range o.violations {
			out = append(out, v.Rule)
		}
		return out
	}
	alone := sc.do(tr("A", "ip"))
	along := sc.do(tr("A", "ip"), tr("B", "cp"))
	if got, want := rules(alone), []string{"WIP_GLOBAL", "WIP_PROJECT"}; !slices.Equal(got, want) {
		t.Fatalf("alone: %v, want %v", got, want)
	}
	if got, want := rules(along), []string{"WIP_GLOBAL", "WIP_PROJECT", "W2"}; !slices.Equal(got, want) {
		t.Fatalf("with W2: %v, want %v", got, want)
	}
}
