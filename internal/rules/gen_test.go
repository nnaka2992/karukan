package rules_test

import (
	"bytes"
	"fmt"
	"slices"

	"pgregory.net/rapid"

	"github.com/nnaka2992/karukan/internal/rules"
)

// gen draws one call on a project. Its calls keep what the caller guarantees
// (the package doc): refs of earlier create_tasks, one transition or
// move_version per task, one change per dependency pair, a version of the
// task's workflow, waits of the task. They are often accepted and break each
// rule now and then: a state chosen outside the transitions, the version or
// the workflow, a move to an older or the same version, a dependency on the
// task itself, on a dependent, on a dependency it has or on a non-sibling,
// a wait closed twice, a finished task's dependents resumed or not.
type gen struct {
	t *rapid.T
	// view is the project before the call, and the tasks the call creates
	// as they are created (their state is the initial one until their one
	// state op).
	view   map[rules.TaskKey]*rules.Task
	order  []rules.TaskKey // view's keys: the existing tasks by id, then the refs
	ops    []rules.Op
	stated map[rules.TaskKey]bool
	pairs  map[[2]rules.TaskKey]bool
}

// draw is a call on p, which it does not change.
func draw(t *rapid.T, p rules.Project) []rules.Op {
	g := &gen{t: t, view: map[rules.TaskKey]*rules.Task{}, stated: map[rules.TaskKey]bool{},
		pairs: map[[2]rules.TaskKey]bool{}}
	for k, task := range p {
		g.view[k] = task
		g.order = append(g.order, k)
	}
	slices.SortFunc(g.order, func(a, b rules.TaskKey) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	for range rapid.IntRange(1, 4).Draw(t, "units") {
		g.unit()
	}
	if len(g.ops) == 0 {
		g.ops = append(g.ops, rules.AttachDocuments{})
	}
	return g.ops
}

func (g *gen) percent(label string) int {
	return rapid.IntRange(0, 99).Draw(g.t, label)
}

func (g *gen) task() rules.TaskKey {
	return rapid.SampledFrom(g.order).Draw(g.t, "task")
}

func (g *gen) unit() {
	if len(g.order) == 0 {
		g.create()
		return
	}
	switch k := g.percent("unit"); {
	case k < 16:
		g.create()
	case k < 37:
		g.transition(g.task(), nil)
	case k < 51:
		g.move()
	case k < 56:
		g.openWait(g.task())
	case k < 64:
		g.closeWait()
	case k < 74:
		g.addDependency(g.task())
	case k < 79:
		g.removeDependency()
	case k < 89:
		g.finish()
	case k < 96:
		g.family()
	default:
		g.ops = append(g.ops, rules.AttachDocuments{})
	}
}

// create is a create_task in any version, under any task or none, now and
// then with a first op on the new task.
func (g *gen) create() {
	v := rapid.SampledFrom(fx.versions).Draw(g.t, "version")
	var parent rules.TaskKey
	if len(g.order) > 0 && g.percent("has parent") < 50 {
		parent = g.task()
	}
	k := rules.TaskKey{Ref: fmt.Sprintf("n%d", len(g.ops))}
	g.ops = append(g.ops, rules.CreateTask{Ref: k.Ref, Version: v, Parent: parent})
	g.view[k] = &rules.Task{Version: v, State: fx.defs[v].Initial, Parent: parent}
	g.order = append(g.order, k)
	switch g.percent("first op") {
	case 0, 1, 2, 3, 4, 5, 6, 7, 8, 9:
		g.transition(k, nil)
	case 10, 11, 12, 13, 14:
		g.openWait(k)
	case 15, 16, 17, 18, 19, 20, 21, 22, 23, 24:
		g.addDependency(k)
	}
}

// transition moves the task to the state given, or to one it draws; it
// closes the open waits first when the state is not blocked, and opens one
// after when it is, most of the time.
func (g *gen) transition(k rules.TaskKey, to *rules.ID) {
	if g.stated[k] {
		return
	}
	g.stated[k] = true
	t := g.view[k]
	state := g.state(t)
	if to != nil {
		state = *to
	}
	blocked := fx.defs[t.Version].Blocked[state]
	if !blocked && g.percent("close waits") < 85 {
		g.closeOpen(k)
	}
	g.ops = append(g.ops, rules.Transition{Task: k, ToState: state})
	if blocked && !hasOpen(t) && g.percent("open a wait") < 70 {
		g.openWait(k)
	}
}

// state is a state for the task: mostly one it has a transition to (one
// with a way on, if there is one), else any of its version's, its
// workflow's or any workflow's.
func (g *gen) state(t *rules.Task) rules.ID {
	next := successors(t.Version, t.State)
	live := slices.DeleteFunc(slices.Clone(next), func(s rules.ID) bool { return len(successors(t.Version, s)) == 0 })
	switch p := g.percent("state"); {
	case p < 60 && len(live) > 0:
		return rapid.SampledFrom(live).Draw(g.t, "live")
	case p < 75 && len(next) > 0:
		return rapid.SampledFrom(next).Draw(g.t, "next")
	case p < 87:
		return rapid.SampledFrom(fx.stateList(t.Version)).Draw(g.t, "of the version")
	case p < 96:
		return rapid.SampledFrom(fx.wfStates[t.Version]).Draw(g.t, "of the workflow")
	}
	return rapid.SampledFrom(fx.allStates).Draw(g.t, "any")
}

func hasOpen(t *rules.Task) bool {
	for _, open := range t.Waits {
		if open {
			return true
		}
	}
	return false
}

func (g *gen) closeOpen(k rules.TaskKey) {
	for _, w := range waitIDs(g.view[k]) {
		if g.view[k].Waits[w] {
			g.ops = append(g.ops, rules.CloseWait{Task: k, Wait: w})
		}
	}
}

func waitIDs(t *rules.Task) []rules.ID {
	var out []rules.ID
	for w := range t.Waits {
		out = append(out, w)
	}
	return sortedIDs(out)
}

// move is a move_version: mostly to the next version of the task's
// workflow, else to any of them (an older one, its own), or, with no state,
// to one without the task's state; with no state, its own, one of the new
// version's or of the workflow's.
func (g *gen) move() {
	k := g.task()
	if g.stated[k] {
		return
	}
	g.stated[k] = true
	t := g.view[k]
	vs := fx.workflow[t.Version]
	v := rapid.SampledFrom(vs).Draw(g.t, "to version")
	if i := slices.Index(vs, t.Version); i+1 < len(vs) && g.percent("next version") < 45 {
		v = vs[i+1]
	}
	lacking := slices.DeleteFunc(slices.Clone(vs), func(v rules.ID) bool { return fx.defs[v].States[t.State] })
	if len(lacking) > 0 && g.percent("a version without the state") < 50 {
		g.ops = append(g.ops, rules.MoveVersion{Task: k, Version: rapid.SampledFrom(lacking).Draw(g.t, "lacking")})
		return
	}
	var to rules.ID
	switch p := g.percent("to state"); {
	case p < 15:
		to = t.State
	case p < 35:
		to = rapid.SampledFrom(fx.stateList(v)).Draw(g.t, "state of the version")
	case p < 45:
		to = rapid.SampledFrom(fx.wfStates[v]).Draw(g.t, "state of the workflow")
	}
	g.ops = append(g.ops, rules.MoveVersion{Task: k, Version: v, ToState: to})
}

func (g *gen) openWait(k rules.TaskKey) {
	g.ops = append(g.ops, rules.OpenWait{Task: k})
}

// closeWait closes a wait of a task that has one: mostly an open one.
func (g *gen) closeWait() {
	var with []rules.TaskKey
	for _, k := range g.order {
		if len(g.view[k].Waits) > 0 {
			with = append(with, k)
		}
	}
	if len(with) == 0 {
		return
	}
	k := rapid.SampledFrom(with).Draw(g.t, "task with waits")
	waits := waitIDs(g.view[k])
	w := rapid.SampledFrom(waits).Draw(g.t, "wait")
	for _, open := range waits {
		if g.view[k].Waits[open] && g.percent("an open one") < 60 {
			w = open
		}
	}
	g.ops = append(g.ops, rules.CloseWait{Task: k, Wait: w})
}

// addDependency adds a dependency of k: on any task, one that reaches k by
// dependencies (a cycle), k itself, a dependency k has, a sibling, or a task
// in another version of k's workflow (whose finished states differ from k's
// version's).
func (g *gen) addDependency(k rules.TaskKey) {
	on := g.task()
	var pick []rules.TaskKey
	switch p := g.percent("depends on"); {
	case p < 15:
		pick = g.reaching(k)
	case p < 20:
		pick = []rules.TaskKey{k}
	case p < 30:
		pick = g.deps(k)
	case p < 45:
		pick = g.siblings(k)
	case p < 70:
		pick = g.where(func(u rules.TaskKey) bool {
			return g.view[u].Version != g.view[k].Version && fx.wf[g.view[u].Version] == fx.wf[g.view[k].Version]
		})
	}
	if len(pick) > 0 {
		on = rapid.SampledFrom(pick).Draw(g.t, "picked")
	}
	g.change(rules.AddDependency{Task: k, DependsOn: on}, k, on)
}

// removeDependency removes a dependency a task has, or one it has not.
func (g *gen) removeDependency() {
	k, on := g.task(), g.task()
	if deps := g.deps(k); len(deps) > 0 && g.percent("one it has") < 80 {
		on = rapid.SampledFrom(deps).Draw(g.t, "dependency")
	}
	g.change(rules.RemoveDependency{Task: k, DependsOn: on}, k, on)
}

func (g *gen) change(op rules.Op, k, on rules.TaskKey) {
	if pair := [2]rules.TaskKey{k, on}; !g.pairs[pair] {
		g.pairs[pair] = true
		g.ops = append(g.ops, op)
	}
}

func (g *gen) deps(k rules.TaskKey) []rules.TaskKey {
	return g.where(func(u rules.TaskKey) bool { _, ok := g.view[k].Deps[u]; return ok })
}

func (g *gen) dependents(k rules.TaskKey) []rules.TaskKey {
	return g.where(func(u rules.TaskKey) bool { _, ok := g.view[u].Deps[k]; return ok })
}

// reaching is the tasks other than k from which dependencies lead to k.
func (g *gen) reaching(k rules.TaskKey) []rules.TaskKey {
	found := map[rules.TaskKey]bool{k: true}
	for grown := true; grown; {
		grown = false
		for _, u := range g.order {
			if !found[u] && slices.ContainsFunc(g.deps(u), func(d rules.TaskKey) bool { return found[d] }) {
				found[u], grown = true, true
			}
		}
	}
	return g.where(func(u rules.TaskKey) bool { return found[u] && u != k })
}

func (g *gen) siblings(k rules.TaskKey) []rules.TaskKey {
	return g.where(func(u rules.TaskKey) bool { return u != k && g.view[u].Parent == g.view[k].Parent })
}

func (g *gen) children(k rules.TaskKey) []rules.TaskKey {
	return g.where(func(u rules.TaskKey) bool { return g.view[u].Parent == k })
}

func (g *gen) where(f func(rules.TaskKey) bool) []rules.TaskKey {
	var out []rules.TaskKey
	for _, u := range g.order {
		if f(u) {
			out = append(out, u)
		}
	}
	return out
}

// finish moves a task to a finished state it has a transition to, and
// resumes its blocked dependents that wait for nothing else, most of the
// time.
func (g *gen) finish() {
	k := g.task()
	t := g.view[k]
	finished := slices.DeleteFunc(successors(t.Version, t.State), func(s rules.ID) bool { return !fx.defs[t.Version].Finished[s] })
	if len(finished) == 0 {
		g.transition(k, nil)
	} else {
		to := rapid.SampledFrom(finished).Draw(g.t, "finished")
		g.transition(k, &to)
	}
	for _, d := range g.dependents(k) {
		dt := g.view[d]
		if fx.defs[dt.Version].Blocked[dt.State] && !hasOpen(dt) && g.percent("resume") < 80 {
			g.resume(d)
		}
	}
}

// resume moves a blocked task to a state it has a transition to that is not
// blocked.
func (g *gen) resume(k rules.TaskKey) {
	t := g.view[k]
	for _, s := range successors(t.Version, t.State) {
		if !fx.defs[t.Version].Blocked[s] {
			g.transition(k, &s)
			return
		}
	}
}

// family moves a task and its children to one state, where they have it.
func (g *gen) family() {
	k := g.task()
	t := g.view[k]
	to := g.state(t)
	g.transition(k, &to)
	for _, c := range g.children(k) {
		if fx.defs[g.view[c].Version].States[to] {
			g.transition(c, &to)
		}
	}
}

// successors is the states the version has a transition to from state, by
// id.
func successors(v, state rules.ID) []rules.ID {
	var out []rules.ID
	for t := range fx.defs[v].Transitions {
		if t[0] == state {
			out = append(out, t[1])
		}
	}
	return sortedIDs(out)
}
