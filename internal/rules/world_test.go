package rules_test

import (
	"github.com/nnaka2992/karukan/internal/rules"
)

// world is a project as the database holds it: the rows of the tables the
// rules read (tasks with task_parents, task_status, waits, wait_closes,
// dependency_changes), in the order they were written, each with the call
// and op that wrote it. The test oracle (oracle_test.go) judges these rows
// as oracle.sql judges the tables; it shares no code with the package.
type world struct {
	rows  rows
	calls int // the calls written so far; the next call is number calls
	ids   int // ids made so far
}

type rows struct {
	tasks    []taskRow
	statuses []statusRow
	waits    []waitRow
	closes   []closeRow
	changes  []changeRow
	seq      int // rows written so far: seq orders rows across tables, as uuidv7 ids do
}

type taskRow struct {
	key, parent rules.TaskKey
	call, op    int
}

type statusRow struct {
	seq            int
	task           rules.TaskKey
	version, state rules.ID
	call, op       int
}

// waitRow's id is the zero ID until its call is written.
type waitRow struct {
	id       rules.ID
	task     rules.TaskKey
	call, op int
}

type closeRow struct {
	wait     rules.ID
	call, op int
}

type changeRow struct {
	seq             int
	task, dependsOn rules.TaskKey
	add             bool
	call, op        int
}

// latest is the task's latest status row.
func (r *rows) latest(k rules.TaskKey) statusRow {
	var out statusRow
	for _, s := range r.statuses {
		if s.task == k {
			out = s
		}
	}
	return out
}

func (r *rows) closed(wait rules.ID) bool {
	for _, c := range r.closes {
		if c.wait == wait {
			return true
		}
	}
	return false
}

func (r *rows) status(k rules.TaskKey, version, state rules.ID, call, op int) {
	r.seq++
	r.statuses = append(r.statuses, statusRow{seq: r.seq, task: k, version: version, state: state, call: call, op: op})
}

func (r *rows) change(k, on rules.TaskKey, add bool, call, op int) {
	r.seq++
	r.changes = append(r.changes, changeRow{seq: r.seq, task: k, dependsOn: on, add: add, call: call, op: op})
}

// replay writes the rows of the call's ops after the world's, one op at a
// time, as the service writes them, and stops at an op that leaves no state
// to write: it returns all the rows, and that op's violation or nil.
func (w *world) replay(ops []rules.Op) (rows, *rules.Violation) {
	r := w.rows
	r.tasks, r.statuses, r.waits = append([]taskRow(nil), r.tasks...), append([]statusRow(nil), r.statuses...), append([]waitRow(nil), r.waits...)
	r.closes, r.changes = append([]closeRow(nil), r.closes...), append([]changeRow(nil), r.changes...)
	for i, op := range ops {
		if rule, task := w.write(&r, i, op); rule != "" {
			return r, &rules.Violation{Rule: rule, Op: i, Task: task}
		}
	}
	return r, nil
}

// write writes the rows of op i, or returns the stopping rule and its task.
func (w *world) write(r *rows, i int, op rules.Op) (rules.Rule, rules.TaskKey) {
	switch o := op.(type) {
	case rules.CreateTask:
		k := rules.TaskKey{Ref: o.Ref}
		r.tasks = append(r.tasks, taskRow{key: k, parent: o.Parent, call: w.calls, op: i})
		r.status(k, o.Version, fx.defs[o.Version].Initial, w.calls, i)
	case rules.Transition:
		cur := r.latest(o.Task)
		if !fx.defs[cur.version].States[o.ToState] {
			return rules.StateNotInVersion, o.Task
		}
		r.status(o.Task, cur.version, o.ToState, w.calls, i)
	case rules.MoveVersion:
		return w.move(r, i, o)
	case rules.OpenWait:
		r.waits = append(r.waits, waitRow{task: o.Task, call: w.calls, op: i})
	case rules.CloseWait:
		if r.closed(o.Wait) {
			return rules.WaitAlreadyClosed, o.Task
		}
		r.closes = append(r.closes, closeRow{wait: o.Wait, call: w.calls, op: i})
	case rules.AddDependency:
		r.change(o.Task, o.DependsOn, true, w.calls, i)
	case rules.RemoveDependency:
		r.change(o.Task, o.DependsOn, false, w.calls, i)
	}
	return "", rules.TaskKey{}
}

// move writes move_version's status row: to the state named, else to the
// task's state, which must be one of the new version's.
func (w *world) move(r *rows, i int, o rules.MoveVersion) (rules.Rule, rules.TaskKey) {
	cur := r.latest(o.Task)
	states := fx.defs[o.Version].States
	to := o.ToState
	switch {
	case o.Version == cur.version:
		return rules.VersionUnchanged, o.Task
	case to == rules.ID{} && !states[cur.state]:
		return rules.StateRequired, o.Task
	case to == rules.ID{}:
		to = cur.state
	}
	if !states[to] {
		return rules.StateNotInVersion, o.Task
	}
	r.status(o.Task, o.Version, to, w.calls, i)
	return "", rules.TaskKey{}
}

// written is what commit made of a call's refs: each new task's id by ref,
// and each new wait's id by the op that opened it.
type written struct {
	tasks map[string]rules.ID
	waits map[int]rules.ID
}

// commit writes the call: r are the world's rows and the call's, from
// replay. The database gives the new tasks and waits their ids.
func (w *world) commit(r rows) written {
	out := written{tasks: map[string]rules.ID{}, waits: map[int]rules.ID{}}
	for _, t := range r.tasks {
		if t.call == w.calls {
			out.tasks[t.key.Ref] = w.newID()
		}
	}
	key := func(k rules.TaskKey) rules.TaskKey {
		if k.Ref == "" {
			return k
		}
		return rules.TaskKey{ID: out.tasks[k.Ref]}
	}
	for i := range r.tasks {
		r.tasks[i].key, r.tasks[i].parent = key(r.tasks[i].key), key(r.tasks[i].parent)
	}
	for i := range r.statuses {
		r.statuses[i].task = key(r.statuses[i].task)
	}
	for i := range r.changes {
		r.changes[i].task, r.changes[i].dependsOn = key(r.changes[i].task), key(r.changes[i].dependsOn)
	}
	w.commitWaits(r.waits, key, out.waits)
	w.rows, w.calls = r, w.calls+1
	return out
}

func (w *world) commitWaits(waits []waitRow, key func(rules.TaskKey) rules.TaskKey, ids map[int]rules.ID) {
	for i := range waits {
		waits[i].task = key(waits[i].task)
		if waits[i].call == w.calls {
			waits[i].id = w.newID()
			ids[waits[i].op] = waits[i].id
		}
	}
}

// newID is a new task's or wait's id: later ones are larger.
func (w *world) newID() rules.ID {
	w.ids++
	return rules.ID{0x01, 0x9b, 14: byte(w.ids >> 8), 15: byte(w.ids)}
}

// project is the rules' view of the rows: each task's latest status row,
// parent, waits (open while no close row) and current dependencies (the
// pairs whose latest change is an add); and, by task, the ops of call that
// opened a wait (those have no id yet).
func (r *rows) project(call int) (rules.Project, map[rules.TaskKey][]int) {
	p := rules.Project{}
	var opened map[rules.TaskKey][]int
	for _, t := range r.tasks {
		cur := r.latest(t.key)
		p[t.key] = &rules.Task{Version: cur.version, State: cur.state, Parent: t.parent,
			Waits: map[rules.ID]bool{}, Deps: map[rules.TaskKey]struct{}{}}
	}
	for _, wt := range r.waits {
		if wt.call != call {
			p[wt.task].Waits[wt.id] = !r.closed(wt.id)
			continue
		}
		if opened == nil {
			opened = map[rules.TaskKey][]int{}
		}
		opened[wt.task] = append(opened[wt.task], wt.op)
	}
	for k, deps := range r.curDeps() {
		for _, d := range deps {
			p[k].Deps[d] = struct{}{}
		}
	}
	return p, opened
}
