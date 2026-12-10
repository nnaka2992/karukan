package changes

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nnaka2992/karukan/internal/rules"
)

// answers runs known answers on a scene: each call's verdict against the
// one known, and failed gets the rows that do not answer so.
type answers struct {
	*scene
	failed []string
}

func (a *answers) check(label, want string, ops ...sop) outcome {
	a.t.Helper()
	o := a.do(ops...)
	if got := a.verdict(o); got != want {
		a.failed = append(a.failed, label+": "+got)
	}
	return o
}

// knownAnswers are the known answers about the rules from the prototype that
// tested the API specification, with s as the service.
func knownAnswers(t *testing.T, e *env, s *Service) *answers {
	a := &answers{scene: e.newScene(t)}
	a.s = s
	a.check("setup: A, B (B depends on A), Parent/Child, T", "200",
		mk("A", "v1", ""), mk("B", "v1", ""), dep("$B", "$A"), mk("Parent", "v1", ""), mk("Child", "v1", "$Parent"), mk("T", "v1", ""))
	a.check("start A", "200", tr("A", "ip"))
	a.check("S1a start B while A is running", "422 W4_DEPENDENCY B", tr("B", "ip"))
	a.check("S1b A reports (pending and a wait)", "200", tr("A", "pd"), ow("A"))
	a.check("A completes with its wait still open", "422 W5_WAIT_NOT_BLOCKED A", tr("A", "cp"))
	a.check("S1b A passes (close the wait, completed)", "200", cw("A", 0), tr("A", "cp"))
	a.check("close the same wait again", "422 WAIT_ALREADY_CLOSED A", cw("A", 0))
	a.check("S1b start B", "200", tr("B", "ip"))
	a.check("S6a the child starts, the parent has not (no condition)", "200", tr("Child", "ip"))
	a.check("S6b the parent starts", "200", tr("Parent", "ip"))
	a.check("S3a cancel the parent alone", "422 W4_CHILD Parent", tr("Parent", "cx"))
	a.check("S3b cancel the parent and the child", "200", tr("Parent", "cx"), tr("Child", "cx"))
	a.check("start T", "200", tr("T", "ip"))
	a.check("S4 pending with no reason", "422 W5_BLOCKED_NO_REASON T", tr("T", "pd"))
	a.check("S5 in_progress twice", "422 W2 T", tr("T", "ip"))
	a.check("B4 open a wait while running", "422 W5_WAIT_NOT_BLOCKED T", ow("T"))
	a.check("two status ops on one task in one call", "400 MULTIPLE_STATE_OPS", tr("T", "pd"), tr("T", "ip"))
	a.check("setup: U, Tdep running", "200", mk("U", "v1", ""), mk("Tdep", "v1", ""), tr("$Tdep", "ip"))
	a.check("B1 a dependency added mid-work, no wait", "200", dep("Tdep", "U"), tr("Tdep", "pd"))
	a.check("U starts", "200", tr("U", "ip"))
	a.check("U reports", "200", tr("U", "pd"), ow("U"))
	a.check("B2 U completes without resuming Tdep", "422 W5_BLOCKED_NO_REASON Tdep", cw("U", 0), tr("U", "cp"))
	a.check("B3 U completes and Tdep resumes", "200", cw("U", 0), tr("U", "cp"), tr("Tdep", "ip"))
	a.check("setup: Tmv pending with a wait", "200", mk("Tmv", "v1", ""), tr("$Tmv", "ip"))
	a.check("  ..", "200", tr("Tmv", "pd"), ow("Tmv"))
	a.check("V3 move to v2 and change a state that is there", "422 W3_STATE Tmv,W5_WAIT_NOT_BLOCKED Tmv", mv("Tmv", "v2", "ip"))
	a.check("V2 move to v2, the same state", "200", mv("Tmv", "v2", ""))
	a.check("V5 move back to v1", "422 W3_OLDER Tmv", mv("Tmv", "v1", ""))
	a.check("setup: Trv in v1 running", "200", mk("Trv", "v1", ""), tr("$Trv", "ip"))
	a.check("V4 move Trv to v2", "200", mv("Trv", "v2", ""))
	a.check("V4 Trv to in_review", "200", tr("Trv", "rv"))
	a.check("V4a move to v3 choosing no state", "422 STATE_REQUIRED Trv", mv("Trv", "v3", ""))
	a.check("V4b move to v3 choosing in_progress", "200", mv("Trv", "v3", "ip"))
	a.check("setup: Parent2/Child2 running in v1", "200", mk("Parent2", "v1", ""), mk("Child2", "v1", "$Parent2"), tr("$Parent2", "ip"), tr("$Child2", "ip"))
	a.check("V6 move the parent into the tighter v2", "422 W4_CHILD Parent2", mv("Parent2", "v2", ""))
	a.check("a cycle", "422 CYCLE", mk("C1", "v1", ""), mk("C2", "v1", ""), dep("$C1", "$C2"), dep("$C2", "$C1"))
	a.check("setup: C1 depends on C2", "200", mk("C1", "v1", ""), mk("C2", "v1", ""), dep("$C1", "$C2"))
	a.check("add a dependency that is there", "422 DEP_ALTERNATION", dep("C1", "C2"))
	a.check("remove a dependency that is not there", "422 DEP_ALTERNATION", undep("C2", "C1"))
	a.check("remove, then add again", "200", undep("C1", "C2"))
	a.check("  ..", "200", dep("C1", "C2"))
	a.check("a dependency on itself", "422 CYCLE", dep("C1", "C1"))
	a.check("v2's depth limit of 3: a fourth level", "422 DEPTH", mk("D1", "v2", ""), mk("D2", "v2", "$D1"), mk("D3", "v2", "$D2"), mk("D4", "v2", "$D3"))
	a.check("v2's depth limit of 3: a third level", "200", mk("D1", "v2", ""), mk("D2", "v2", "$D1"), mk("D3", "v2", "$D2"))
	a.check("v2's depth limit of 3: a fourth level under the third", "422 DEPTH", mk("D4", "v2", "D3"))
	a.check("setup: a chain E1 on E2 on E3", "200", mk("E1", "v1", ""), mk("E2", "v1", ""), mk("E3", "v1", ""), dep("$E1", "$E2"), dep("$E2", "$E3"))
	a.check("a cycle through the chain", "422 CYCLE", dep("E3", "E1"))
	a.check("v3 sibling-only: a dependency on a non-sibling", "422 SIBLING", mk("S1", "v3", "D1"), dep("$S1", "D3"))
	a.check("v3 sibling-only: a dependency on a sibling", "200", mk("S1", "v3", "D1"), dep("$S1", "D2"))
	a.check("a state of another workflow", "422 STATE_NOT_IN_VERSION T", tr("T", "fi"))
	a.check("a move to the version the task is in", "422 VERSION_UNCHANGED Trv", mv("Trv", "v3", ""))
	return a
}

// agendaAnswers are the prototype's known answers about the decisions of
// its agenda 2 (agenda.go): tasks of two workflows in one project, and W4
// and W5 looking a related task up in its own version.
func agendaAnswers(t *testing.T, e *env, s *Service) *answers {
	a := &answers{scene: e.newScene(t)}
	a.s = s
	a.check("tasks of two workflows in one project (Cb in bt under Pa in at)", "200",
		mk("Pa", "v1", ""), mk("Cb", "b1", "$Pa"), mk("Db", "v1", ""), mk("Eb", "b1", ""), dep("$Db", "$Eb"), mk("Fw", "v1", ""), mk("Gb", "b1", ""))
	a.check("Pa runs", "200", tr("Pa", "ip"))
	a.check("  .. and reports", "200", tr("Pa", "pd"), ow("Pa"))
	a.check("W4 child: Pa completes while Cb (b1) is todo", "422 W4_CHILD Pa", cw("Pa", 0), tr("Pa", "cp"))
	a.check("Cb starts", "200", tr("Cb", "dg"))
	a.check("  .. and finishes", "200", tr("Cb", "fi"))
	a.check("W4 child by the child's own version: Pa completes", "200", cw("Pa", 0), tr("Pa", "cp"))
	a.check("W4 dependency: Db starts while Eb (b1) is todo", "422 W4_DEPENDENCY Db", tr("Db", "ip"))
	a.check("Eb starts", "200", tr("Eb", "dg"))
	a.check("  .. and finishes", "200", tr("Eb", "fi"))
	a.check("W4 dependency by the dependency's own version: Db starts", "200", tr("Db", "ip"))
	a.check("Fw runs", "200", tr("Fw", "ip"))
	a.check("Fw waits for a new dependency Gb (b1, todo) without a wait", "200", dep("Fw", "Gb"), tr("Fw", "pd"))
	a.check("Gb starts", "200", tr("Gb", "dg"))
	a.check("W5 by the dependency's own version: Gb finishes, Fw stays", "422 W5_BLOCKED_NO_REASON Fw", tr("Gb", "fi"))
	a.check("Gb finishes and Fw resumes", "200", tr("Gb", "fi"), tr("Fw", "ip"))
	a.check("the workflow is fixed: move a bt task to a version of at", "400 VERSION_NOT_IN_WORKFLOW", mv("Eb", "v2", ""))
	a.check("  .. and a task the call creates", "400 VERSION_NOT_IN_WORKFLOW", mk("Hb", "b1", ""), mv("$Hb", "v2", ""))
	a.check("move a bt task to b2 (its own workflow; Db still sees Eb finished)", "200", mv("Eb", "b2", ""))
	if o := a.oracle(); o != "clean" {
		a.failed = append(a.failed, "the project after these calls: "+o)
	}
	return a
}

func TestKnownAnswers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, a := range []*answers{knownAnswers(t, e, e.service), agendaAnswers(t, e, e.service)} {
		if len(a.failed) > 0 || len(a.mismatches) > 0 {
			t.Errorf("failed %q; the oracle and the rows: %q", a.failed, a.mismatches)
		}
		if o := a.oracle(); o != "clean" {
			t.Errorf("the oracle: %s", o)
		}
	}
	var badPrev, rows int
	if err := e.admin.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE prev_id IS DISTINCT FROM before), count(*) FROM
		(SELECT prev_id, lag(id) OVER (PARTITION BY task_id ORDER BY id) AS before FROM task_status) x`).Scan(&badPrev, &rows); err != nil || badPrev != 0 || rows == 0 {
		t.Fatalf("status rows whose prev_id is not the row before: %d of %d, %v", badPrev, rows, err)
	}
}

// The control: with "finished" looked up in the version of the task whose
// rule is checked (as before the prototype's agenda 2), the rows about the
// related task's own version fail, and the oracle disagrees with them.
func TestLookingFinishedUpInTheCheckingTasksVersionFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := New(100)
	s.apply = checkingVersion
	known, agenda := knownAnswers(t, e, s), agendaAnswers(t, e, s)
	failed := append(known.failed, agenda.failed...)
	// Gb is finished already when the next row moves it there again (W2),
	// and the project is left with Fw blocked for no reason.
	want := []string{
		"W4 child by the child's own version: Pa completes: 422 W4_CHILD Pa",
		"W4 dependency by the dependency's own version: Db starts: 422 W4_DEPENDENCY Db",
		"W5 by the dependency's own version: Gb finishes, Fw stays: 200",
		"Gb finishes and Fw resumes: 422 W2 Gb,W4_DEPENDENCY Fw",
		"the project after these calls: VIOLATED W5_BLOCKED_NO_REASON Fw",
	}
	if !slices.Equal(failed, want) {
		t.Fatalf("failed:\n%s\nwant:\n%s", strings.Join(failed, "\n"), strings.Join(want, "\n"))
	}
	if len(known.mismatches) != 0 || len(agenda.mismatches) != 5 {
		t.Fatalf("the oracle disagrees with %q and %q", known.mismatches, agenda.mismatches)
	}
}

// checkingVersion is rules.Apply with W4 and W5 judged by looking a related
// task's state up in the finished states of the version of the task whose
// rule is checked: the control.
func checkingVersion(defs rules.Definitions, p rules.Project, ops []rules.Op) rules.Result {
	res := rules.Apply(defs, p, ops)
	if res.Project == nil {
		return res
	}
	res.Violations = slices.DeleteFunc(res.Violations, func(v rules.Violation) bool {
		return strings.HasPrefix(string(v.Rule), "W4") || v.Rule == rules.W5BlockedNoReason
	})
	for k := range checked(res, ops) {
		res.Violations = append(res.Violations, wrongW4W5(defs, res, k)...)
	}
	return res
}

// checked are the tasks whose W4 and W5 a call can change: those its ops
// write, and the dependents and the parent of each task with a new status
// row.
func checked(res rules.Result, ops []rules.Op) map[rules.TaskKey]bool {
	out := map[rules.TaskKey]bool{}
	for _, s := range res.Statuses {
		out[s.Task], out[res.Project[s.Task].Parent] = true, true
		for k, t := range res.Project {
			if _, on := t.Deps[s.Task]; on {
				out[k] = true
			}
		}
	}
	delete(out, rules.TaskKey{})
	for _, op := range ops {
		switch o := op.(type) {
		case rules.OpenWait:
			out[o.Task] = true
		case rules.CloseWait:
			out[o.Task] = true
		case rules.AddDependency:
			out[o.Task] = true
		case rules.RemoveDependency:
			out[o.Task] = true
		}
	}
	return out
}

// wrongW4 is task k's W4 of a relation with the wrong lookup.
func wrongW4(v rules.Version, t *rules.Task, k rules.TaskKey, rel rules.Relation, rule rules.Rule, related []rules.TaskKey, unfinished func(rules.TaskKey) bool) []rules.Violation {
	var out []rules.Violation
	for _, u := range related {
		if v.Conditions[rules.Condition{State: t.State, Relation: rel}] && unfinished(u) {
			out = append(out, rules.Violation{Rule: rule, Task: k, Related: u})
		}
	}
	return out
}

// wrongW4W5 is task k's W4 and W5_BLOCKED_NO_REASON with the wrong lookup.
func wrongW4W5(defs rules.Definitions, res rules.Result, k rules.TaskKey) []rules.Violation {
	p := res.Project
	t := p[k]
	v := defs[t.Version]
	unfinished := func(u rules.TaskKey) bool { return !v.Finished[p[u].State] }
	deps := slices.Collect(maps.Keys(t.Deps))
	var children []rules.TaskKey
	for c, child := range p {
		if child.Parent == k {
			children = append(children, c)
		}
	}
	out := append(wrongW4(v, t, k, rules.Dependency, rules.W4Dependency, deps, unfinished),
		wrongW4(v, t, k, rules.Child, rules.W4Child, children, unfinished)...)
	open := len(res.Opened[k]) > 0 || slices.Contains(slices.Collect(maps.Values(t.Waits)), true)
	if v.Blocked[t.State] && !slices.ContainsFunc(deps, unfinished) && !open {
		out = append(out, rules.Violation{Rule: rules.W5BlockedNoReason, Task: k})
	}
	return out
}

// A transition or move_version with if_status applies while its task's
// latest status row is that one; once another call has moved the task,
// the same if_status is a 409, before the rules (a transition to pending
// without a wait would break W5), and nothing is written.
func TestIfStatusIsTheLatestStatusRow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sc := e.newScene(t)
	ifStatus := func(o sop, s string) sop {
		o.IfStatus = &s
		return o
	}
	sc.do(mk("T", "v1", ""), mk("U", "v1", ""))
	read := sc.status("T")
	for _, c := range []struct {
		ops  []sop
		want string
	}{
		{[]sop{ifStatus(tr("T", "ip"), read)}, "200"},
		{[]sop{ifStatus(tr("T", "pd"), read)}, "409 STATUS_CHANGED"},
		{[]sop{ifStatus(mv("T", "v2", ""), read)}, "409 STATUS_CHANGED"},
		// The nil UUID is no task's latest row.
		{[]sop{ifStatus(tr("T", "pd"), "00000000-0000-0000-0000-000000000000")}, "409 STATUS_CHANGED"},
		// A call that changes a dependency locks the whole project; the row is checked all the same.
		{[]sop{dep("T", "U"), ifStatus(tr("T", "pd"), read)}, "409 STATUS_CHANGED"},
		// A task that is not there is found first.
		{[]sop{ifStatus(tr("T", "pd"), read), tr(fresh, "ip")}, "404 TASK_NOT_FOUND"},
	} {
		if got := sc.verdict(sc.do(c.ops...)); got != c.want {
			t.Errorf("%s: %s, want %s", show(c.ops), got, c.want)
		}
	}
	// The latest row moves the task to another version.
	if got := sc.verdict(sc.do(ifStatus(mv("T", "v2", ""), sc.status("T")))); got != "200" {
		t.Errorf("move_version from the latest row: %s", got)
	}
	if len(sc.mismatches) > 0 {
		t.Errorf("the oracle and the rows: %q", sc.mismatches)
	}
}
