// Package changes runs a project's changes (POST
// /projects/{project}/changes): operations on one project, applied in order
// in one transaction, in the API specification's processing order.
//
//  1. Read checks the request's shape, with no database (400).
//  2. Versions reads the versions the ops name, outside the transaction, as
//     a version never changes: 404 for one that is not there, and 400
//     (VERSION_NOT_IN_WORKFLOW) where the request decides it, for a task the
//     call creates.
//  3. Lock takes the project's lock, exclusive when an op adds or removes a
//     dependency and shared otherwise. Under a shared one it then reads the
//     dependents and the parents of the tasks whose state the call changes
//     and takes the locks of the tasks it writes, their dependents and
//     their parents, one statement each, in ascending key order.
//     internal/call then looks the idempotency key up.
//  4. Body reads what internal/rules' package doc lists, finds the 404s
//     and the 400s left, refuses (409) an archived project, and an op whose
//     if_status is not its task's latest status row, and applies the ops
//     (rules.Apply). When the WIP
//     count rises and no other rule is broken, it takes the WIP lock (the
//     last lock), has internal/call look the key up again in a new
//     statement (call.Relook), reads the limits and recounts the scopes
//     that have one. When other rules are broken, the WIP violations go
//     with theirs, from counts read without the lock: the call writes
//     nothing. An accepted call writes its rows, its documents and their
//     links, and internal/call its key, in the same transaction.
//
// An archive or an unarchive of a project (archive.go) runs apart from the
// steps above: under the project's lock, exclusive, and then the WIP lock.
//
// The locks: a project's or a task's key is the last 8 bytes of its id
// with the sign bit cleared (taskKey), a project's then made negative
// (-key - 1), so tasks' and projects' keys never meet. The WIP lock is the
// int4 pair (0x57495030, 0), apart from both (store.LockWIP).
package changes

import (
	"context"
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/rules"
	"github.com/nnaka2992/karukan/internal/store"
)

var queries = store.New()

// Service runs projects' changes. Its functions are the processing order's
// steps; tests swap one for a control that must fail.
type Service struct {
	// MaxOperations is the most operations a call may have.
	MaxOperations int
	// key is a record's lock key (taskKey).
	key func(rules.ID) int64
	// lock takes a call's locks (takeLocks).
	lock func(ctx context.Context, tx pgx.Tx, s *Service, c *Changes) error
	// apply applies the ops (rules.Apply).
	apply func(rules.Definitions, rules.Project, []rules.Op) rules.Result
	// raise is the WIP step of a call that raises the count and breaks no
	// other rule (lockThenCount).
	raise func(ctx context.Context, tx pgx.Tx, s *Service, w *work, res rules.Result) (int, any, error)
	// ids makes the ids of the records a call writes (newIDs).
	ids func(ctx context.Context, tx pgx.Tx, n int) ([]pgtype.UUID, error)
}

// New is a service whose calls have at most maxOps operations.
func New(maxOps int) *Service {
	return &Service{MaxOperations: maxOps, key: taskKey, lock: takeLocks, apply: rules.Apply, raise: lockThenCount, ids: newIDs}
}

// taskKey is a record's lock key: the last 8 bytes of its id (of a uuidv7,
// random) with the sign bit cleared.
func taskKey(id rules.ID) int64 {
	return int64(binary.BigEndian.Uint64(id[8:]) &^ (1 << 63))
}

func newIDs(ctx context.Context, tx pgx.Tx, n int) ([]pgtype.UUID, error) {
	return queries.NewIDs(ctx, tx, int32(n))
}

// uuid is id as the database takes it.
func uuid(id rules.ID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

func uuids(ids []rules.ID) []pgtype.UUID {
	out := make([]pgtype.UUID, len(ids))
	for i, id := range ids {
		out[i] = uuid(id)
	}
	return out
}

// idText is id's text.
func idText(id rules.ID) string {
	return uuid(id).String()
}

// keyText is a task's text: its id, or its ref.
func keyText(k rules.TaskKey) string {
	if k.Ref != "" {
		return k.Ref
	}
	return idText(k.ID)
}

// Versions reads the definitions of the versions the ops name, outside the
// transaction: a version never changes. A version that is not there is a
// 404 (VERSION_NOT_FOUND). A move_version of a task the call creates to a
// version of another workflow is a 400 (VERSION_NOT_IN_WORKFLOW); for a
// task that is there, the body finds it.
func (s *Service) Versions(ctx context.Context, db store.DBTX, c *Changes) error {
	var named []rules.ID
	for _, o := range c.ops {
		if o.kind == createTask || o.kind == moveVersion {
			named = append(named, o.version)
		}
	}
	var err error
	c.defs, c.workflows, err = loadVersions(ctx, db, named)
	if err != nil {
		return err
	}
	created := map[string]rules.ID{}
	for i, o := range c.ops {
		if err := c.checkVersion(i, o, created); err != nil {
			return err
		}
	}
	return nil
}

// checkVersion checks op i's version; created gets the workflow of each
// task the call creates, by ref.
func (c *Changes) checkVersion(i int, o op, created map[string]rules.ID) error {
	if o.kind != createTask && o.kind != moveVersion {
		return nil
	}
	workflow, found := c.workflows[o.version]
	if !found {
		return notFound(i, "VERSION_NOT_FOUND", "version %s is not there", idText(o.version))
	}
	if o.kind == createTask {
		created[o.ref] = workflow
		return nil
	}
	if o.task.Ref != "" && created[o.task.Ref] != workflow {
		return wrongWorkflow(i, o)
	}
	return nil
}

func wrongWorkflow(i int, o op) error {
	return invalid(i, "VERSION_NOT_IN_WORKFLOW", "version %s is not of task %s's workflow; a task stays in its workflow", idText(o.version), keyText(o.task))
}

// notFound is a 404 of op i, whose detail names it as invalid's does.
func notFound(i int, code, format string, args ...any) *problem.Problem {
	p := problem.NotFound(code, "op %d: %s", i, fmt.Sprintf(format, args...))
	p.Op = &i
	return p
}

// loadVersions reads versions' definitions, and their workflows.
func loadVersions(ctx context.Context, db store.DBTX, ids []rules.ID) (rules.Definitions, map[rules.ID]rules.ID, error) {
	defs, workflows := rules.Definitions{}, map[rules.ID]rules.ID{}
	rows, err := queries.LoadVersions(ctx, db, uuids(slices.Compact(slices.SortedFunc(slices.Values(ids), compareIDs))))
	for _, r := range rows {
		defs[r.ID.Bytes], workflows[r.ID.Bytes] = definition(r), r.WorkflowID.Bytes
	}
	return defs, workflows, err
}

// definition is a version's rows as internal/rules reads them.
func definition(r store.LoadVersionsRow) rules.Version {
	v := rules.Version{Initial: r.InitialState.Bytes, States: set(r.States), Transitions: map[[2]rules.ID]bool{},
		Conditions: map[rules.Condition]bool{}, Blocked: set(r.Blocked), Finished: set(r.Finished), WIP: set(r.Wip),
		MaxDepth: int(r.MaxDepth), SiblingOnly: r.SiblingOnly}
	for i := range r.FromStates {
		v.Transitions[[2]rules.ID{r.FromStates[i].Bytes, r.ToStates[i].Bytes}] = true
	}
	for _, s := range r.DependencyConditions {
		v.Conditions[rules.Condition{State: s.Bytes, Relation: rules.Dependency}] = true
	}
	for _, s := range r.ChildConditions {
		v.Conditions[rules.Condition{State: s.Bytes, Relation: rules.Child}] = true
	}
	return v
}

func set(ids []pgtype.UUID) map[rules.ID]bool {
	out := make(map[rules.ID]bool, len(ids))
	for _, id := range ids {
		out[id.Bytes] = true
	}
	return out
}

func compareIDs(a, b rules.ID) int {
	return slices.Compare(a[:], b[:])
}
