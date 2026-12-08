package rules_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/nnaka2992/karukan/internal/rules"
)

// Property F: Apply on the project cut down to the package doc's loading
// list gives what it gives on the whole project: the same violations, status
// rows, opened waits and WIP, and the same tasks where the call changes
// them. The service loads by that list.
func TestApplyNeedsOnlyTheLoadingList(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { explore(t, checkLoad) })
}

func checkLoad(t *rapid.T, s step) {
	cut := rules.Apply(fx.defs, load(s.before, s.ops), s.ops)
	same := reflect.DeepEqual(cut.Violations, s.res.Violations) && reflect.DeepEqual(cut.Statuses, s.res.Statuses) &&
		reflect.DeepEqual(cut.Opened, s.res.Opened) && cut.WIP == s.res.WIP && (cut.Project == nil) == (s.res.Project == nil)
	if !same {
		t.Fatalf("ops %#v on %s\nloaded %s\nwhole: %+v\ncut: %+v", s.ops, show(s.before), show(load(s.before, s.ops)), s.res, cut)
	}
	for k, task := range cut.Project {
		if view(task) != view(s.res.Project[k]) {
			t.Fatalf("ops %#v on %s: %s is %s cut, %s whole", s.ops, show(s.before), keyText(k), view(task), view(s.res.Project[k]))
		}
	}
	for k, task := range s.res.Project {
		if view(task) != view(s.before[k]) && cut.Project[k] == nil {
			t.Fatalf("ops %#v on %s: the call changes %s, which is not loaded", s.ops, show(s.before), keyText(k))
		}
	}
}

// view is what the rules read of a task: its version, state, parent,
// dependencies and open waits.
func view(t *rules.Task) string {
	if t == nil {
		return "none"
	}
	open := maps.Clone(t.Waits)
	maps.DeleteFunc(open, func(_ rules.ID, isOpen bool) bool { return !isOpen })
	return fmt.Sprintf("%v %v %v %v %v", t.Version, t.State, t.Parent, t.Deps, open)
}

// loader keeps the tasks of a project that the package doc's loading list
// names for a call.
type loader struct {
	p    rules.Project
	keep map[rules.TaskKey]bool
	// chain are the ancestors of a create_task's parent: loaded, but not
	// their dependencies or children.
	chain map[rules.TaskKey]bool
	waits map[rules.ID]bool // the waits a close_wait names
}

// load is p as the service would load it for ops: the tasks the list
// names, each with its open waits and the waits a close_wait names.
func load(p rules.Project, ops []rules.Op) rules.Project {
	l := &loader{p: p, keep: map[rules.TaskKey]bool{}, chain: map[rules.TaskKey]bool{}, waits: map[rules.ID]bool{}}
	changed := map[rules.TaskKey]bool{}
	for _, op := range ops {
		l.named(op, changed)
	}
	l.around(changed)
	for _, k := range slices.Collect(maps.Keys(l.keep)) {
		l.related(k)
	}
	l.reachable(ops)
	maps.Copy(l.keep, l.chain)
	out := rules.Project{}
	for k := range l.keep {
		t := *p[k]
		t.Deps = maps.Clone(t.Deps)
		t.Waits = maps.Clone(t.Waits)
		maps.DeleteFunc(t.Waits, func(w rules.ID, open bool) bool { return !open && !l.waits[w] })
		out[k] = &t
	}
	return out
}

// add keeps k if it is a task of the project (not one the call creates).
func (l *loader) add(k rules.TaskKey) {
	if l.p[k] != nil {
		l.keep[k] = true
	}
}

// named keeps every task an op names and the wait a close_wait names, and
// chains the ancestors of a create_task's parent; changed gets the tasks
// whose state or version an op changes.
func (l *loader) named(op rules.Op, changed map[rules.TaskKey]bool) {
	switch o := op.(type) {
	case rules.CreateTask:
		l.add(o.Parent)
		for k := o.Parent; l.p[k] != nil; k = l.p[k].Parent {
			l.chain[k] = true
		}
	case rules.Transition:
		l.add(o.Task)
		changed[o.Task] = true
	case rules.MoveVersion:
		l.add(o.Task)
		changed[o.Task] = true
	case rules.OpenWait:
		l.add(o.Task)
	case rules.CloseWait:
		l.add(o.Task)
		l.waits[o.Wait] = true
	case rules.AddDependency:
		l.add(o.Task)
		l.add(o.DependsOn)
	case rules.RemoveDependency:
		l.add(o.Task)
		l.add(o.DependsOn)
	}
}

// around keeps every task that depends on, or is the parent of, a changed
// task.
func (l *loader) around(changed map[rules.TaskKey]bool) {
	for k, t := range l.p {
		if slices.ContainsFunc(slices.Collect(maps.Keys(t.Deps)), func(d rules.TaskKey) bool { return changed[d] }) {
			l.add(k)
		}
		if changed[k] {
			l.add(t.Parent)
		}
	}
}

// related keeps k's dependencies and children.
func (l *loader) related(k rules.TaskKey) {
	for d := range l.p[k].Deps {
		l.add(d)
	}
	for c, t := range l.p {
		if t.Parent == k {
			l.add(c)
		}
	}
}

// reachable keeps every task reachable by current dependencies from a task
// an add_dependency depends on.
func (l *loader) reachable(ops []rules.Op) {
	var queue []rules.TaskKey
	for _, op := range ops {
		if o, ok := op.(rules.AddDependency); ok {
			queue = append(queue, o.DependsOn)
		}
	}
	seen := map[rules.TaskKey]bool{}
	for ; len(queue) > 0; queue = queue[1:] {
		if k := queue[0]; !seen[k] && l.p[k] != nil {
			seen[k] = true
			l.add(k)
			queue = append(queue, slices.Collect(maps.Keys(l.p[k].Deps))...)
		}
	}
}
