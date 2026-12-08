package rules

import "bytes"

// Op is one operation of a call: CreateTask, Transition, MoveVersion,
// OpenWait, CloseWait, AddDependency, RemoveDependency or AttachDocuments.
type Op interface {
	// apply applies the op, the i-th of the call, to c and checks its own
	// rules; a stopping one ends the call (call.halt).
	apply(c *call, i int)
}

// CreateTask is create_task: a task of Version's workflow, in its initial
// state, named Ref until the call is written. Parent is the zero TaskKey for
// a task without one. Its own rule is DEPTH.
type CreateTask struct {
	Ref     string
	Version ID
	Parent  TaskKey
}

// Transition is transition: a new status row in the task's version. Its own
// rules are STATE_NOT_IN_VERSION (stops) and W2.
type Transition struct {
	Task    TaskKey
	ToState ID
}

// MoveVersion is move_version: a new status row in Version, of the task's
// workflow. ToState is the zero ID when the request names none (the task
// keeps its state). Its own rules are VERSION_UNCHANGED, STATE_REQUIRED and
// STATE_NOT_IN_VERSION (each stops), W3_OLDER and W3_STATE.
type MoveVersion struct {
	Task    TaskKey
	Version ID
	ToState ID
}

// OpenWait is open_wait.
type OpenWait struct {
	Task TaskKey
}

// CloseWait is close_wait. Its own rule is WAIT_ALREADY_CLOSED (stops).
type CloseWait struct {
	Task TaskKey
	Wait ID
}

// AddDependency is add_dependency. Its own rules are DEP_ALTERNATION and
// SIBLING (with the task's version when the op is applied); CYCLE is checked
// on the final state.
type AddDependency struct {
	Task, DependsOn TaskKey
}

// RemoveDependency is remove_dependency. Its own rule is DEP_ALTERNATION.
type RemoveDependency struct {
	Task, DependsOn TaskKey
}

// AttachDocuments is attach_documents: documents only, which no rule reads.
// It is here so that the ops keep the request's numbering.
type AttachDocuments struct{}

func (o CreateTask) apply(c *call, i int) {
	v := c.defs[o.Version]
	key := TaskKey{Ref: o.Ref}
	c.project[key] = &Task{Version: o.Version, State: v.Initial, Parent: o.Parent,
		Waits: map[ID]bool{}, Deps: map[TaskKey]struct{}{}}
	c.status(i, key)
	if v.MaxDepth > 0 && c.depth(key) > v.MaxDepth {
		c.violate(Violation{Rule: Depth, Op: i, Task: key, Related: o.Parent})
	}
}

func (o Transition) apply(c *call, i int) {
	t := c.project[o.Task]
	v := c.defs[t.Version]
	if !v.States[o.ToState] {
		c.halt(Violation{Rule: StateNotInVersion, Op: i, Task: o.Task})
		return
	}
	if !v.Transitions[[2]ID{t.State, o.ToState}] {
		c.violate(Violation{Rule: W2, Op: i, Task: o.Task})
	}
	t.State = o.ToState
	c.status(i, o.Task)
}

func (o MoveVersion) apply(c *call, i int) {
	t := c.project[o.Task]
	if o.Version == t.Version {
		c.halt(Violation{Rule: VersionUnchanged, Op: i, Task: o.Task})
		return
	}
	v := c.defs[o.Version]
	to := o.ToState
	if to == (ID{}) {
		if !v.States[t.State] {
			c.halt(Violation{Rule: StateRequired, Op: i, Task: o.Task})
			return
		}
		to = t.State
	}
	if !v.States[to] {
		c.halt(Violation{Rule: StateNotInVersion, Op: i, Task: o.Task})
		return
	}
	// Equal ids stopped above, so -1 is the only order left that is older.
	if bytes.Compare(o.Version[:], t.Version[:]) == -1 {
		c.violate(Violation{Rule: W3Older, Op: i, Task: o.Task})
	}
	if v.States[t.State] && to != t.State {
		c.violate(Violation{Rule: W3State, Op: i, Task: o.Task})
	}
	t.Version, t.State = o.Version, to
	c.status(i, o.Task)
}

func (o OpenWait) apply(c *call, i int) {
	if c.opened == nil {
		c.opened = map[TaskKey][]int{}
	}
	c.opened[o.Task] = append(c.opened[o.Task], i)
	c.touched[o.Task] = i
}

func (o CloseWait) apply(c *call, i int) {
	t := c.project[o.Task]
	if !t.Waits[o.Wait] {
		c.halt(Violation{Rule: WaitAlreadyClosed, Op: i, Task: o.Task})
		return
	}
	t.Waits[o.Wait] = false
	c.touched[o.Task] = i
}

func (o AddDependency) apply(c *call, i int) {
	t := c.project[o.Task]
	if _, has := t.Deps[o.DependsOn]; has {
		c.violate(Violation{Rule: DepAlternation, Op: i, Task: o.Task, Related: o.DependsOn})
	}
	if c.defs[t.Version].SiblingOnly && t.Parent != c.project[o.DependsOn].Parent {
		c.violate(Violation{Rule: Sibling, Op: i, Task: o.Task, Related: o.DependsOn})
	}
	t.Deps[o.DependsOn] = struct{}{}
	c.adds = append(c.adds, added{op: i, task: o.Task, dependsOn: o.DependsOn})
	c.touched[o.Task] = i
}

func (o RemoveDependency) apply(c *call, i int) {
	t := c.project[o.Task]
	if _, has := t.Deps[o.DependsOn]; !has {
		c.violate(Violation{Rule: DepAlternation, Op: i, Task: o.Task, Related: o.DependsOn})
	}
	delete(t.Deps, o.DependsOn)
	c.touched[o.Task] = i
}

func (AttachDocuments) apply(*call, int) {}
