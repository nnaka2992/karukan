package rules

import (
	"maps"
	"slices"
)

// Result is what Apply makes of a call.
type Result struct {
	// Project is the project after the ops; tasks the call created are
	// under their refs. Nil when the call stopped.
	Project Project
	// Opened is, by task, the ops that opened a wait on it. Those waits are
	// open, and not in Project: they have no id until the call is written
	// (nor a ref, so no op of the call can close one). Nil when none did.
	Opened map[TaskKey][]int
	// Statuses are the status rows the ops write, in op order (a created
	// task's first row included). Nil when the call stopped.
	Statuses []Status
	// Violations, by op, rule, task and related task; none when the call
	// keeps every rule but the WIP limits.
	Violations []Violation
	// WIP is the change of the WIP count.
	WIP WIP
}

// Status is a status row a call writes: by op Op, task Task is in Version
// and State.
type Status struct {
	Op      int
	Task    TaskKey
	Version ID
	State   ID
}

// WIP is how a call changes the WIP count: the tasks whose state is one of
// their version's WIP states. A call touches one project, so the count of
// its project and of all of karukan change alike.
type WIP struct {
	Delta int
	// Op is, when Delta is above 0, the last op that brought a task into the
	// count (WIP_PROJECT and WIP_GLOBAL's op); otherwise -1.
	Op int
}

// call is a call being applied.
type call struct {
	defs     Definitions
	project  Project
	statuses []Status
	// touched is, by task, the last op that wrote a row of it.
	touched    map[TaskKey]int
	opened     map[TaskKey][]int
	adds       []added
	violations []Violation
	// stop is the violation that stopped the call, if one did.
	stop *Violation
}

// added is an add_dependency of the call.
type added struct {
	op              int
	task, dependsOn TaskKey
}

// Apply applies ops, in order, to a copy of project (project is not changed)
// and checks the rules: each op's own as it is applied (see the op types),
// and W4, W5 and CYCLE on the state after the last op. A STATE_REQUIRED,
// STATE_NOT_IN_VERSION, VERSION_UNCHANGED or WAIT_ALREADY_CLOSED stops it:
// the ops after it have no state to apply to, so that violation is the only
// one and the Result has nothing else (WIP.Op is -1). The call is accepted
// when Violations is empty, the WIP limits aside: comparing the count with
// them needs the database.
func Apply(defs Definitions, project Project, ops []Op) Result {
	c := &call{defs: defs, project: clone(project), touched: map[TaskKey]int{}}
	for i, op := range ops {
		op.apply(c, i)
		if c.stop != nil {
			return Result{Violations: []Violation{*c.stop}, WIP: WIP{Op: -1}}
		}
	}
	c.checkFinal()
	slices.SortFunc(c.violations, compareViolations)
	return Result{Project: c.project, Opened: c.opened, Statuses: c.statuses, Violations: c.violations,
		WIP: wipDelta(defs, project, c.project, c.statuses)}
}

// clone copies p deeply enough that applying ops to the copy leaves p as it
// was.
func clone(p Project) Project {
	out := make(Project, len(p))
	for k, t := range p {
		c := *t
		c.Waits = make(map[ID]bool, len(t.Waits))
		maps.Copy(c.Waits, t.Waits)
		c.Deps = make(map[TaskKey]struct{}, len(t.Deps))
		maps.Copy(c.Deps, t.Deps)
		out[k] = &c
	}
	return out
}

// status records the status row op i wrote for task k.
func (c *call) status(i int, k TaskKey) {
	t := c.project[k]
	c.statuses = append(c.statuses, Status{Op: i, Task: k, Version: t.Version, State: t.State})
	c.touched[k] = i
}

func (c *call) violate(v Violation) {
	c.violations = append(c.violations, v)
}

// halt stops the call with v: the ops after it have no state to apply to.
func (c *call) halt(v Violation) {
	c.stop = &v
}

// depth is the task's level: 1 without a parent, its parent's level plus 1
// otherwise.
func (c *call) depth(k TaskKey) int {
	n := 0
	for ; k != (TaskKey{}); k = c.project[k].Parent {
		n++
	}
	return n
}

// checkFinal checks, on the final state, CYCLE for each add_dependency and
// W4 and W5 for each task whose rules the call can change.
func (c *call) checkFinal() {
	for _, a := range c.adds {
		if c.reaches(a.dependsOn, a.task) {
			c.violate(Violation{Rule: Cycle, Op: a.op, Task: a.task, Related: a.dependsOn})
		}
	}
	children, dependents := c.index()
	for k := range c.checked(dependents) {
		c.w4(k, Dependency, W4Dependency, slices.Collect(maps.Keys(c.project[k].Deps)))
		c.w4(k, Child, W4Child, children[k])
		c.w5(k)
	}
}

// index is each task's children and dependents.
func (c *call) index() (children, dependents map[TaskKey][]TaskKey) {
	children, dependents = map[TaskKey][]TaskKey{}, map[TaskKey][]TaskKey{}
	for k, t := range c.project {
		children[t.Parent] = append(children[t.Parent], k)
		for d := range t.Deps {
			dependents[d] = append(dependents[d], k)
		}
	}
	return children, dependents
}

// checked is the tasks whose W4 and W5 the call can change: each task it
// wrote a row of, and the dependents and the parent of each task it wrote a
// status row of.
func (c *call) checked(dependents map[TaskKey][]TaskKey) map[TaskKey]bool {
	out := map[TaskKey]bool{}
	for k := range c.touched {
		out[k] = true
	}
	for _, s := range c.statuses {
		for _, d := range dependents[s.Task] {
			out[d] = true
		}
		if p := c.project[s.Task].Parent; p != (TaskKey{}) {
			out[p] = true
		}
	}
	return out
}

// reaches reports whether a path of current dependencies leads from one task
// to another (or they are the same task).
func (c *call) reaches(from, to TaskKey) bool {
	seen := map[TaskKey]bool{}
	stack := []TaskKey{from}
	for len(stack) > 0 {
		k := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if k == to {
			return true
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		for d := range c.project[k].Deps {
			stack = append(stack, d)
		}
	}
	return false
}

// finished reports whether the task is in a finished state of its own
// version: W4 and W5 look a related task up in its version, not in the
// version of the task whose rule is checked.
func (c *call) finished(k TaskKey) bool {
	t := c.project[k]
	return c.defs[t.Version].Finished[t.State]
}

// lastOp is the last op that wrote a row of any of the tasks. A task the
// call did not write reads as op 0, which changes nothing: the project kept
// the rules before the call, so a violation it finds involves a task the
// call wrote.
func (c *call) lastOp(keys ...TaskKey) int {
	last := 0
	for _, k := range keys {
		last = max(last, c.touched[k])
	}
	return last
}

// w4 checks W4 for the task's relation: while its state has a condition on
// the relation, each related task must be finished.
func (c *call) w4(k TaskKey, rel Relation, rule Rule, related []TaskKey) {
	t := c.project[k]
	if !c.defs[t.Version].Conditions[Condition{State: t.State, Relation: rel}] {
		return
	}
	for _, u := range related {
		if !c.finished(u) {
			c.violate(Violation{Rule: rule, Op: c.lastOp(k, u), Task: k, Related: u,
				RelatedState: c.project[u].State})
		}
	}
}

// w5 checks W5: a task with an open wait is in a blocked state, and a task
// in a blocked state has an open wait or a dependency that is not finished.
func (c *call) w5(k TaskKey) {
	t := c.project[k]
	blocked := c.defs[t.Version].Blocked[t.State]
	open := len(c.opened[k]) > 0 || slices.Contains(slices.Collect(maps.Values(t.Waits)), true)
	if open && !blocked {
		c.violate(Violation{Rule: W5WaitNotBlocked, Op: c.lastOp(k), Task: k})
	}
	deps := slices.Collect(maps.Keys(t.Deps))
	if blocked && !open && !slices.ContainsFunc(deps, func(u TaskKey) bool { return !c.finished(u) }) {
		c.violate(Violation{Rule: W5BlockedNoReason, Op: c.lastOp(append(deps, k)...), Task: k})
	}
}

// wipDelta is the change of the WIP count from before to after, which differ
// only in the tasks of statuses.
func wipDelta(defs Definitions, before, after Project, statuses []Status) WIP {
	last := map[TaskKey]int{}
	for _, s := range statuses {
		last[s.Task] = s.Op
	}
	delta, raised := 0, -1
	for k, op := range last {
		was, is := counted(defs, before[k]), counted(defs, after[k])
		delta += is - was
		if is > was {
			raised = max(raised, op)
		}
	}
	if delta > 0 {
		return WIP{Delta: delta, Op: raised}
	}
	return WIP{Delta: delta, Op: -1}
}

// counted is 1 when the task is in a WIP state of its version, else 0 (also
// for a task that is not there yet).
func counted(defs Definitions, t *Task) int {
	if t != nil && defs[t.Version].WIP[t.State] {
		return 1
	}
	return 0
}
