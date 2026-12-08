package changes

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/rules"
	"github.com/nnaka2992/karukan/internal/store"
)

// work is a call's read of its project: what internal/rules' package doc
// lists, and what the call writes from.
type work struct {
	c *Changes
	// defs are the versions involved, and workflows their workflows.
	defs      rules.Definitions
	workflows map[rules.ID]rules.ID
	project   rules.Project
	// status is each loaded task's latest status row: a new row's prev_id.
	status map[rules.ID]pgtype.UUID
	// closes are, by op, the waits of the waits' closes attach_documents
	// names.
	closes map[int]pgtype.UUID
}

// load reads c's project as internal/rules' package doc lists, and checks
// what the request names: 404 for a project, task, wait or record that is
// not there (the project's), and 400 for a move_version to a version of
// another workflow. It reads:
//   - every task an op names, with the waits close_wait names;
//   - the dependents and the parent of each task whose state an op changes;
//   - the current dependencies and the children of the tasks above;
//   - every task reachable by current dependencies from one an
//     add_dependency depends on (CYCLE);
//   - the ancestors of each create_task's parent (DEPTH), and the tasks
//     attach_documents names (whether they are the project's);
//   - each task with its version, state, parent, open waits and current
//     dependencies, and the versions involved.
func load(ctx context.Context, tx pgx.Tx, c *Changes) (*work, error) {
	found, err := queries.ProjectExists(ctx, tx, uuid(c.project))
	if err == nil && !found {
		err = problem.NotFound("PROJECT_NOT_FOUND", "project %s is not there", idText(c.project))
	}
	if err != nil {
		return nil, err
	}
	keep, others, err := c.toLoad(ctx, tx)
	if err != nil {
		return nil, err
	}
	w := &work{c: c, defs: maps.Clone(c.defs), workflows: maps.Clone(c.workflows), project: rules.Project{}, status: map[rules.ID]pgtype.UUID{},
		closes: map[int]pgtype.UUID{}}
	if err := w.tasks(ctx, tx, append(keep, others...)); err != nil {
		return nil, err
	}
	_, _, reach, _ := c.named()
	if err := w.consistent(keep, reach, c.changed()); err != nil {
		return nil, err
	}
	if err := w.waits(ctx, tx); err != nil {
		return nil, err
	}
	if err := w.versions(ctx, tx); err != nil {
		return nil, err
	}
	return w, w.check(ctx, tx)
}

// toLoad are the ids of the tasks load reads (they may not be there): the
// tasks whose rules the call reads (keep), and the others: their
// dependencies and children, the tasks reachable from what add_dependency
// depends on, the ancestors of a create_task's parent (DEPTH reads their
// parents alone), and attach_documents' tasks (no rule reads them). A call
// that changes no task's state, and names no parent, sends no statement for
// their neighbours or ancestors: nothing is loaded that is not needed.
func (c *Changes) toLoad(ctx context.Context, tx pgx.Tx) (keep, others []pgtype.UUID, err error) {
	named, parents, reach, targets := c.named()
	keep = uuids(named)
	if changed := c.changed(); len(changed) > 0 {
		around, err := queries.Neighbours(ctx, tx, uuids(changed))
		if err != nil {
			return nil, nil, err
		}
		keep = append(keep, around...)
	}
	others = uuids(targets)
	if len(parents) > 0 {
		up, err := queries.Ancestors(ctx, tx, uuids(parents))
		if err != nil {
			return nil, nil, err
		}
		others = append(others, up...)
	}
	related, err := queries.Related(ctx, tx, store.RelatedParams{Tasks: keep, Reach: uuids(reach)})
	return keep, append(others, related...), err
}

// errInconsistent says the project changed between the reads of one call,
// which its locks forbid: a lock bug.
var errInconsistent = errors.New("a dependency changed while the call read the project: the locks did not keep it")

// consistent checks that the read holds every dependency internal/rules
// reads: those of the tasks in keep, of every task that depends on a
// changed one, and of every task reachable from reach. The locks keep the
// dependencies from changing between the reads; if one changed, the call
// fails (500) rather than apply the rules to tasks it did not read.
func (w *work) consistent(keep []pgtype.UUID, reach, changed []rules.ID) error {
	for _, k := range keep {
		if !w.loadedDeps(rules.TaskKey{ID: k.Bytes}) {
			return errInconsistent
		}
	}
	for k, t := range w.project {
		if dependsOnAny(t, changed) && !w.loadedDeps(k) {
			return errInconsistent
		}
	}
	return w.reachable(reach)
}

func dependsOnAny(t *rules.Task, tasks []rules.ID) bool {
	return slices.ContainsFunc(tasks, func(id rules.ID) bool {
		_, on := t.Deps[rules.TaskKey{ID: id}]
		return on
	})
}

// reachable checks the dependencies of every task reachable from reach.
func (w *work) reachable(reach []rules.ID) error {
	queue, seen := slices.Clone(reach), map[rules.ID]bool{}
	for ; len(queue) > 0; queue = queue[1:] {
		k := rules.TaskKey{ID: queue[0]}
		if seen[k.ID] || w.project[k] == nil {
			continue
		}
		seen[k.ID] = true
		if !w.loadedDeps(k) {
			return errInconsistent
		}
		for d := range w.project[k].Deps {
			queue = append(queue, d.ID)
		}
	}
	return nil
}

// loadedDeps says whether k's dependencies were read (true for a task that
// was not).
func (w *work) loadedDeps(k rules.TaskKey) bool {
	t := w.project[k]
	if t == nil {
		return true
	}
	for d := range t.Deps {
		if w.project[d] == nil {
			return false
		}
	}
	return true
}

// named are the tasks there before the call that the ops but
// attach_documents name; parents the create_tasks' parents among them,
// reach the tasks add_dependency depends on, and targets the tasks
// attach_documents names.
func (c *Changes) named() (named, parents, reach, targets []rules.ID) {
	for _, o := range c.ops {
		if o.kind == attachDocuments {
			targets = appendID(targets, o.task)
			continue
		}
		named = appendID(appendID(appendID(named, o.task), o.dependsOn), o.parent)
		parents = appendID(parents, o.parent)
		if o.kind == addDependency {
			reach = appendID(reach, o.dependsOn)
		}
	}
	return named, parents, reach, targets
}

// tasks reads those of ids that are the project's tasks.
func (w *work) tasks(ctx context.Context, tx pgx.Tx, ids []pgtype.UUID) error {
	rows, err := queries.LoadTasks(ctx, tx, store.LoadTasksParams{ProjectID: uuid(w.c.project), Tasks: ids})
	for _, r := range rows {
		t := &rules.Task{Version: r.VersionID.Bytes, State: r.StateID.Bytes, Waits: map[rules.ID]bool{}, Deps: map[rules.TaskKey]struct{}{}}
		if r.ParentID.Valid {
			t.Parent = rules.TaskKey{ID: r.ParentID.Bytes}
		}
		for _, d := range r.Dependencies {
			t.Deps[rules.TaskKey{ID: d.Bytes}] = struct{}{}
		}
		for _, wait := range r.OpenWaits {
			t.Waits[wait.Bytes] = true
		}
		w.project[rules.TaskKey{ID: r.ID.Bytes}], w.status[r.ID.Bytes] = t, r.StatusID
	}
	return err
}

// waits reads the waits close_wait names into their tasks' Waits, closed
// or open.
func (w *work) waits(ctx context.Context, tx pgx.Tx) error {
	var named []rules.ID
	for _, o := range w.c.ops {
		if o.kind == closeWait {
			named = append(named, o.wait)
		}
	}
	if len(named) == 0 {
		return nil
	}
	rows, err := queries.LoadWaits(ctx, tx, uuids(named))
	for _, r := range rows {
		if t := w.project[rules.TaskKey{ID: r.TaskID.Bytes}]; t != nil {
			t.Waits[r.ID.Bytes] = !r.Closed
		}
	}
	return err
}

// versions reads the versions of the loaded tasks that Versions did not.
func (w *work) versions(ctx context.Context, tx pgx.Tx) error {
	var missing []rules.ID
	for _, t := range w.project {
		if _, ok := w.defs[t.Version]; !ok {
			missing = append(missing, t.Version)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	defs, workflows, err := loadVersions(ctx, tx, missing)
	maps.Copy(w.defs, defs)
	maps.Copy(w.workflows, workflows)
	return err
}

// check finds, in op order, a task, a wait or a record an op names that is
// not there, and a move_version to a version of another workflow.
func (w *work) check(ctx context.Context, tx pgx.Tx) error {
	for i, o := range w.c.ops {
		var err error
		switch o.kind {
		case createTask:
			err = w.exists(i, "parent", o.parent)
		case transition, openWait:
			err = w.exists(i, "task", o.task)
		case moveVersion:
			err = w.move(i, o)
		case closeWait:
			err = w.close(i, o)
		case addDependency, removeDependency:
			err = w.exists(i, "task", o.task)
			if err == nil {
				err = w.exists(i, "depends_on", o.dependsOn)
			}
		default:
			err = w.target(ctx, tx, i, o)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// exists checks that task k, if it was there before the call, is the
// project's (TASK_NOT_FOUND).
func (w *work) exists(i int, field string, k rules.TaskKey) error {
	if k.ID != (rules.ID{}) && w.project[k] == nil {
		return notFound(i, "TASK_NOT_FOUND", "%s %s is not a task of project %s", field, idText(k.ID), idText(w.c.project))
	}
	return nil
}

// move checks a move_version: its task is there, and the version is of the
// task's workflow (VERSION_NOT_IN_WORKFLOW).
func (w *work) move(i int, o op) error {
	if err := w.exists(i, "task", o.task); err != nil || o.task.ID == (rules.ID{}) {
		return err
	}
	if w.workflows[w.project[o.task].Version] != w.workflows[o.version] {
		return wrongWorkflow(i, o)
	}
	return nil
}

// close checks a close_wait: the wait is one of the task's (WAIT_NOT_FOUND).
func (w *work) close(i int, o op) error {
	if err := w.exists(i, "task", o.task); err != nil {
		return err
	}
	if t := w.project[o.task]; t == nil || !hasWait(t, o.wait) {
		return notFound(i, "WAIT_NOT_FOUND", "wait %s is not a wait of task %s", idText(o.wait), keyText(o.task))
	}
	return nil
}

func hasWait(t *rules.Task, wait rules.ID) bool {
	_, ok := t.Waits[wait]
	return ok
}

// target checks that an attach_documents' target is a record of the
// project (RECORD_NOT_FOUND).
func (w *work) target(ctx context.Context, tx pgx.Tx, i int, o op) error {
	found, err := w.record(ctx, tx, i, o)
	if err == nil && !found {
		err = notFound(i, "RECORD_NOT_FOUND", "the target, %s %s, is not a record of project %s", o.target, targetText(o), idText(w.c.project))
	}
	return err
}

// targetText is the target's id or ref.
func targetText(o op) string {
	if o.target == "task" {
		return keyText(o.task)
	}
	return idText(o.record)
}

// record says whether op i's target is there and the project's. A wait's
// close gets its wait into closes: its documents attach to it by the wait.
func (w *work) record(ctx context.Context, tx pgx.Tx, i int, o op) (bool, error) {
	id, project := uuid(o.record), uuid(w.c.project)
	switch o.target {
	case "project":
		return o.record == w.c.project, nil
	case "task":
		return o.task.Ref != "" || w.project[o.task] != nil, nil
	case "status":
		return queries.StatusInProject(ctx, tx, store.StatusInProjectParams{ID: id, ProjectID: project})
	case "wait":
		return queries.WaitInProject(ctx, tx, store.WaitInProjectParams{ID: id, ProjectID: project})
	case "wait_close":
		waits, err := queries.WaitCloseInProject(ctx, tx, store.WaitCloseInProjectParams{ID: id, ProjectID: project})
		for _, wait := range waits {
			w.closes[i] = wait
		}
		return len(waits) > 0, err
	}
	return queries.DependencyChangeInProject(ctx, tx, store.DependencyChangeInProjectParams{ID: id, ProjectID: project})
}
