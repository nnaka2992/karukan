// Package rules is karukan's rules as pure functions: the check of a version
// at its registration (R2, R3, CheckVersion), and one call's operations
// applied in order to the project in memory, with the rules checked and the
// change of the WIP count worked out (Apply). Nothing here reads the
// database, the clock or randomness: the caller loads what the rules read
// and writes what they allow. The rules and their codes are the API specification's
// (rule codes, the operations, how op is chosen); a version and a task are
// db/migrations/0001_schema.sql's.
//
// # What the caller guarantees
//
// The caller answers these with 400 or 404 before it calls Apply, so Apply
// does not check them. It finds every one of them first, from the request
// and the rows it loads, so a 400 or 404 (VERSION_NOT_IN_WORKFLOW and the
// not-found codes included) wins over a 422 that an earlier op would stop
// the call with:
//   - Every task, version and wait an op names exists and is the project's:
//     an existing task is in the Project, a version is in the Definitions,
//     and a wait (open or closed) is in its task's Waits (404).
//   - A ref names a task created by an earlier create_task of the call
//     (UNKNOWN_REF), and each create_task has a new ref that is not empty.
//   - At most one transition or move_version per task (MULTIPLE_STATE_OPS),
//     and at most one add_dependency or remove_dependency per (task,
//     depends_on) pair (MULTIPLE_DEPENDENCY_CHANGES).
//   - move_version's version is of the task's workflow
//     (VERSION_NOT_IN_WORKFLOW).
//   - The Definitions hold every version involved: each task's current one
//     and each one an op names. A max_depth is at least 1 (the schema's
//     CHECK).
//   - The project satisfied the rules before the call (every earlier call
//     was accepted): Apply checks W4 and W5 only on the tasks whose rules the
//     call can change.
//
// The Project need not be the whole project, but it must hold what the
// rules read, each task with its version, state, parent, open waits and
// current dependencies:
//   - every task an op names (task, depends_on, parent), with the wait a
//     close_wait names;
//   - every task that depends on, or is the parent of, a task whose state or
//     version an op changes;
//   - the dependencies and the children of each task above (W4, W5);
//   - the ancestors of every parent a create_task names (DEPTH), with no
//     more than their parents: their dependencies and children are not
//     read;
//   - every task reachable by current dependencies from a task an
//     add_dependency depends on (CYCLE; an add leads to a task an
//     add_dependency depends on, so this covers the paths through adds).
//
// CheckVersion's caller guarantees the Registration's shape likewise (see
// Registration).
package rules

import (
	"bytes"
	"cmp"
	"strings"
)

// ID is a record's id: a uuid's 16 bytes. IDs order as PostgreSQL orders
// uuid, byte by byte; karukan's ids are uuidv7, so a later one is larger.
// The zero ID names nothing.
type ID [16]byte

// TaskKey names a task: an existing task by its ID, a task created by the
// call by its ref (the database gives it an id when the call is written).
// The zero TaskKey names no task.
type TaskKey struct {
	ID  ID
	Ref string
}

// Relation is what a condition is on.
type Relation int

const (
	// Dependency is the tasks a task depends on.
	Dependency Relation = iota
	// Child is a task's children.
	Child
)

// Condition is a row of conditions: while a task is in State, every task of
// its Relation is in a finished state of that task's own current version
// (W4).
type Condition struct {
	State    ID
	Relation Relation
}

// Version is a registered version's definition, from the version tables. A
// set holds its members as true.
type Version struct {
	Initial ID
	States  map[ID]bool
	// Transitions holds each transition as {from, to}.
	Transitions map[[2]ID]bool
	Conditions  map[Condition]bool
	Blocked     map[ID]bool
	Finished    map[ID]bool
	// WIP is the states counted as WIP (wip_states).
	WIP map[ID]bool
	// MaxDepth is version_depth_limits' max_depth; 0 is no limit.
	MaxDepth int
	// SiblingOnly is a row of version_sibling_only_dependencies.
	SiblingOnly bool
}

// Definitions are registered versions by id.
type Definitions map[ID]Version

// Task is a task as the rules see it.
type Task struct {
	// Version and State are of the task's latest status row.
	Version, State ID
	// Parent is the zero TaskKey for a task without one.
	Parent TaskKey
	// Waits are the task's waits by id, true while open.
	Waits map[ID]bool
	// Deps are the tasks it depends on now.
	Deps map[TaskKey]struct{}
}

// Project is a project's tasks by key.
type Project map[TaskKey]*Task

// Rule is a violation's code.
type Rule string

// The rule codes.
const (
	W2                Rule = "W2"
	W3Older           Rule = "W3_OLDER"
	W3State           Rule = "W3_STATE"
	StateRequired     Rule = "STATE_REQUIRED"
	StateNotInVersion Rule = "STATE_NOT_IN_VERSION"
	VersionUnchanged  Rule = "VERSION_UNCHANGED"
	W4Dependency      Rule = "W4_DEPENDENCY"
	W4Child           Rule = "W4_CHILD"
	W5WaitNotBlocked  Rule = "W5_WAIT_NOT_BLOCKED"
	W5BlockedNoReason Rule = "W5_BLOCKED_NO_REASON"
	Cycle             Rule = "CYCLE"
	Depth             Rule = "DEPTH"
	Sibling           Rule = "SIBLING"
	DepAlternation    Rule = "DEP_ALTERNATION"
	WaitAlreadyClosed Rule = "WAIT_ALREADY_CLOSED"
	R2                Rule = "R2"
	R3                Rule = "R3"
)

// Violation is one violation of a call's rules.
type Violation struct {
	Rule Rule
	// Op is the op's index in the call. An op's own violation (W2, W3_*,
	// the stopping codes, DEP_ALTERNATION, and CYCLE and SIBLING of the
	// add_dependency) is that op's; DEPTH is the create_task's. W4 and W5,
	// checked on the final state, are the last op that wrote a row of the
	// task or of a related task (for W5_BLOCKED_NO_REASON, every
	// dependency); attach_documents writes none.
	Op   int
	Task TaskKey
	// Related is the other task: for W4_*, the dependency or child that is
	// not finished; for CYCLE, SIBLING and DEP_ALTERNATION, depends_on; for
	// DEPTH, the parent. The zero TaskKey for the other rules.
	Related TaskKey
	// RelatedState is, for W4_*, Related's state.
	RelatedState ID
}

// compareViolations orders violations by op, rule, task and related task.
func compareViolations(a, b Violation) int {
	return cmp.Or(cmp.Compare(a.Op, b.Op), strings.Compare(string(a.Rule), string(b.Rule)),
		compareKeys(a.Task, b.Task), compareKeys(a.Related, b.Related))
}

// compareKeys orders tasks by id, then ref.
func compareKeys(a, b TaskKey) int {
	return cmp.Or(bytes.Compare(a.ID[:], b.ID[:]), strings.Compare(a.Ref, b.Ref))
}
