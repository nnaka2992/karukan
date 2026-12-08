package rules_test

import (
	"bytes"
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/nnaka2992/karukan/internal/rules"
)

// The test oracle: the statements of internal/dbtest/oracle.sql
// over the whole of a world's rows, in Go. It shares no code with the
// package: it reads the rows, not a rules.Project, and judges every task, not
// the ones a call touched. Rows of earlier calls keep the rules (the tests
// check that after every call they write), so what it finds is the judged
// call's.

// cur is each task's latest status row (oracle.sql's cur).
func (r *rows) cur() map[rules.TaskKey]statusRow {
	out := map[rules.TaskKey]statusRow{}
	for _, s := range r.statuses {
		out[s.task] = s
	}
	return out
}

// curDeps is each task's current dependencies: the pairs whose latest change
// is an add (cur_deps).
func (r *rows) curDeps() map[rules.TaskKey][]rules.TaskKey {
	last := map[[2]rules.TaskKey]bool{}
	for _, c := range r.changes {
		last[[2]rules.TaskKey{c.task, c.dependsOn}] = c.add
	}
	out := map[rules.TaskKey][]rules.TaskKey{}
	for pair, add := range last {
		if add {
			out[pair[0]] = append(out[pair[0]], pair[1])
		}
	}
	return out
}

// openWaits is how many open waits each task has (open_waits).
func (r *rows) openWaits() map[rules.TaskKey]int {
	out := map[rules.TaskKey]int{}
	for _, w := range r.waits {
		if !r.closed(w.id) {
			out[w.task]++
		}
	}
	return out
}

func finishedRow(s statusRow) bool {
	return fx.defs[s.version].Finished[s.state]
}

// judge is every violation oracle.sql's violations and link_violations find
// in the rows, with the op of the judged call's rows: an op's own rules name
// the row's op; W4 and W5 name the last op of call that wrote a row of the
// task or of a related task (-1 when none did).
func judge(r *rows, call int) []rules.Violation {
	out := slices.Concat(statusRules(r), linkRules(r, call), stateRules(r, call))
	slices.SortFunc(out, func(a, b rules.Violation) int {
		return cmp.Or(cmp.Compare(a.Op, b.Op), strings.Compare(string(a.Rule), string(b.Rule)),
			keyOrder(a.Task, b.Task), keyOrder(a.Related, b.Related))
	})
	return out
}

func keyOrder(a, b rules.TaskKey) int {
	return cmp.Or(bytes.Compare(a.ID[:], b.ID[:]), strings.Compare(a.Ref, b.Ref))
}

// statusRules are W2, W3_OLDER and W3_STATE: each status row against the
// task's row before it.
func statusRules(r *rows) []rules.Violation {
	var out []rules.Violation
	prev := map[rules.TaskKey]statusRow{}
	for _, s := range r.statuses {
		if p, ok := prev[s.task]; ok {
			out = append(out, statusRowRules(p, s)...)
		}
		prev[s.task] = s
	}
	return out
}

func statusRowRules(p, s statusRow) []rules.Violation {
	var out []rules.Violation
	v := func(rule rules.Rule) { out = append(out, rules.Violation{Rule: rule, Op: s.op, Task: s.task}) }
	if p.version == s.version && !fx.defs[s.version].Transitions[[2]rules.ID{p.state, s.state}] {
		v(rules.W2)
	}
	if p.version != s.version && bytes.Compare(s.version[:], p.version[:]) < 0 {
		v(rules.W3Older)
	}
	if p.version != s.version && s.state != p.state && fx.defs[s.version].States[p.state] {
		v(rules.W3State)
	}
	return out
}

// linkRules are DEP_ALTERNATION, SIBLING (with the task's version when the
// add was written), DEPTH (with the version the task was created in) and
// CYCLE as Apply names it: an add of call (task, depends_on) on a cycle,
// that is, with depends_on reaching the task (reach holds (t, t) for a task
// on itself).
func linkRules(r *rows, call int) []rules.Violation {
	out := slices.Concat(alternations(r), siblings(r), depths(r))
	reach := r.reach()
	for _, c := range r.changes {
		if c.call == call && c.add && reach[[2]rules.TaskKey{c.dependsOn, c.task}] {
			out = append(out, rules.Violation{Rule: rules.Cycle, Op: c.op, Task: c.task, Related: c.dependsOn})
		}
	}
	return out
}

// reach is link_violations' recursive reach(src, node): each current
// dependency, and each pair it leads on to.
func (r *rows) reach() map[[2]rules.TaskKey]bool {
	deps := r.curDeps()
	out := map[[2]rules.TaskKey]bool{}
	for src, ds := range deps {
		for _, d := range ds {
			out[[2]rules.TaskKey{src, d}] = true
		}
	}
	for grown := true; grown; {
		grown = false
		for _, pair := range slices.Collect(maps.Keys(out)) {
			grown = extend(out, pair, deps[pair[1]]) || grown
		}
	}
	return out
}

// extend adds to reach (src, d) for each d the pair's node depends on, and
// reports whether it added one.
func extend(reach map[[2]rules.TaskKey]bool, pair [2]rules.TaskKey, next []rules.TaskKey) bool {
	grown := false
	for _, d := range next {
		if p := [2]rules.TaskKey{pair[0], d}; !reach[p] {
			reach[p], grown = true, true
		}
	}
	return grown
}

// cycleTasks is link_violations' CYCLE: the tasks src with (src, src) in
// reach.
func (r *rows) cycleTasks() map[rules.TaskKey]bool {
	out := map[rules.TaskKey]bool{}
	for pair := range r.reach() {
		if pair[0] == pair[1] {
			out[pair[0]] = true
		}
	}
	return out
}

// judgeAll is everything the oracle finds in the rows, whoever wrote them:
// judge's statements, and CYCLE for each task on a cycle.
func judgeAll(r *rows) []rules.Violation {
	out := judge(r, -1)
	for k := range r.cycleTasks() {
		out = append(out, rules.Violation{Rule: rules.Cycle, Op: -1, Task: k})
	}
	return out
}

func alternations(r *rows) []rules.Violation {
	var out []rules.Violation
	prev := map[[2]rules.TaskKey]changeRow{}
	for _, c := range r.changes {
		pair := [2]rules.TaskKey{c.task, c.dependsOn}
		p, ok := prev[pair]
		prev[pair] = c
		if (!ok && !c.add) || (ok && p.add == c.add) {
			out = append(out, rules.Violation{Rule: rules.DepAlternation, Op: c.op, Task: c.task, Related: c.dependsOn})
		}
	}
	return out
}

func siblings(r *rows) []rules.Violation {
	var out []rules.Violation
	parent := map[rules.TaskKey]rules.TaskKey{}
	for _, t := range r.tasks {
		parent[t.key] = t.parent
	}
	for _, c := range r.changes {
		if c.add && fx.defs[versionAt(r, c.task, c.seq)].SiblingOnly && parent[c.task] != parent[c.dependsOn] {
			out = append(out, rules.Violation{Rule: rules.Sibling, Op: c.op, Task: c.task, Related: c.dependsOn})
		}
	}
	return out
}

// versionAt is the version of the task's latest status row written before
// the row seq.
func versionAt(r *rows, k rules.TaskKey, seq int) rules.ID {
	var out rules.ID
	for _, s := range r.statuses {
		if s.task == k && s.seq < seq {
			out = s.version
		}
	}
	return out
}

// depths is DEPTH: a task deeper than the limit of the version it was
// created in (its first status row's).
func depths(r *rows) []rules.Violation {
	var out []rules.Violation
	parent, created := map[rules.TaskKey]rules.TaskKey{}, map[rules.TaskKey]rules.ID{}
	for _, t := range r.tasks {
		parent[t.key] = t.parent
	}
	for i := len(r.statuses) - 1; i >= 0; i-- {
		created[r.statuses[i].task] = r.statuses[i].version
	}
	for _, t := range r.tasks {
		depth := 1
		for p := t.parent; p != (rules.TaskKey{}); p = parent[p] {
			depth++
		}
		if limit := fx.defs[created[t.key]].MaxDepth; limit > 0 && depth > limit {
			out = append(out, rules.Violation{Rule: rules.Depth, Op: t.op, Task: t.key, Related: t.parent})
		}
	}
	return out
}

// stateRules are W4_DEPENDENCY, W4_CHILD, W5_WAIT_NOT_BLOCKED and
// W5_BLOCKED_NO_REASON on every task's latest status row, a related task
// looked up in its own version.
func stateRules(r *rows, call int) []rules.Violation {
	var out []rules.Violation
	cur, deps, open, last := r.cur(), r.curDeps(), r.openWaits(), r.lastOps(call)
	children := map[rules.TaskKey][]rules.TaskKey{}
	for _, t := range r.tasks {
		children[t.parent] = append(children[t.parent], t.key)
	}
	for k, c := range cur {
		out = append(out, w4Rows(cur, last, k, rules.Dependency, deps[k])...)
		out = append(out, w4Rows(cur, last, k, rules.Child, children[k])...)
		blocked := fx.defs[c.version].Blocked[c.state]
		if open[k] > 0 && !blocked {
			out = append(out, rules.Violation{Rule: rules.W5WaitNotBlocked, Op: opOf(last, k), Task: k})
		}
		if blocked && open[k] == 0 && !slices.ContainsFunc(deps[k], func(d rules.TaskKey) bool { return !finishedRow(cur[d]) }) {
			out = append(out, rules.Violation{Rule: rules.W5BlockedNoReason, Op: opOf(last, append([]rules.TaskKey{k}, deps[k]...)...), Task: k})
		}
	}
	return out
}

// w4Rows is W4 for task k's relation: while k's state has a condition on
// it, each related task not in a finished state of its own version.
func w4Rows(cur map[rules.TaskKey]statusRow, last map[rules.TaskKey]int, k rules.TaskKey, rel rules.Relation, related []rules.TaskKey) []rules.Violation {
	c := cur[k]
	if !fx.defs[c.version].Conditions[rules.Condition{State: c.state, Relation: rel}] {
		return nil
	}
	rule := map[rules.Relation]rules.Rule{rules.Dependency: rules.W4Dependency, rules.Child: rules.W4Child}[rel]
	var out []rules.Violation
	for _, u := range related {
		if !finishedRow(cur[u]) {
			out = append(out, rules.Violation{Rule: rule, Op: opOf(last, k, u), Task: k, Related: u, RelatedState: cur[u].state})
		}
	}
	return out
}

// lastOps is, by task, the last op of call that wrote a row of it: its task
// row, a status row, a wait, a wait's close, or a dependency change of it.
func (r *rows) lastOps(call int) map[rules.TaskKey]int {
	out := map[rules.TaskKey]int{}
	note := func(k rules.TaskKey, c, op int) {
		if c == call {
			out[k] = max(out[k], op)
		}
	}
	waitTask := map[rules.ID]rules.TaskKey{}
	for _, w := range r.waits {
		waitTask[w.id] = w.task
		note(w.task, w.call, w.op)
	}
	for _, t := range r.tasks {
		note(t.key, t.call, t.op)
	}
	for _, s := range r.statuses {
		note(s.task, s.call, s.op)
	}
	for _, c := range r.closes {
		note(waitTask[c.wait], c.call, c.op)
	}
	for _, c := range r.changes {
		note(c.task, c.call, c.op)
	}
	return out
}

// opOf is the last of the tasks' ops in last, -1 when none has one.
func opOf(last map[rules.TaskKey]int, keys ...rules.TaskKey) int {
	out := -1
	for _, k := range keys {
		if op, ok := last[k]; ok {
			out = max(out, op)
		}
	}
	return out
}
