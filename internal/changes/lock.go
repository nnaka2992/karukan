package changes

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/nnaka2992/karukan/internal/rules"
)

// Lock is the call's locks (call.Call's Lock).
func (s *Service) Lock(c *Changes) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error { return s.lock(ctx, tx, s, c) }
}

// projectKey is a project's lock key: negative, apart from the tasks'.
func (s *Service) projectKey(project rules.ID) int64 {
	return -s.key(project) - 1
}

// takeLocks takes c's locks. The project's comes first: exclusive when an
// op adds or removes a dependency, and then no other call of the project
// runs, so no task's lock is needed. Under a shared one, the dependencies
// and the parents cannot change, so it reads them after the project's lock:
// the call locks the tasks it writes, the tasks that depend on one whose
// state it changes, and that one's parent. Their keys are taken one
// statement each, smallest first: two calls take their common keys in one
// order, so they never wait for each other in a cycle.
func takeLocks(ctx context.Context, tx pgx.Tx, s *Service, c *Changes) error {
	project := s.projectKey(c.project)
	if c.exclusive {
		return queries.LockExclusive(ctx, tx, project)
	}
	if err := queries.LockShared(ctx, tx, project); err != nil {
		return err
	}
	tasks, err := c.lockedTasks(ctx, tx)
	if err != nil {
		return err
	}
	var keys []int64
	for _, t := range tasks {
		keys = append(keys, s.key(t))
	}
	slices.Sort(keys)
	for _, k := range slices.Compact(keys) {
		if err := queries.LockExclusive(ctx, tx, k); err != nil {
			return err
		}
	}
	return nil
}

// lockedTasks are the tasks a call that adds or removes no dependency
// locks: the tasks it writes a status row or a wait of, the parents of the
// tasks it creates, and the dependents and the parent of each task whose
// state it changes. A task the call creates has no lock: no other call can
// name it.
func (c *Changes) lockedTasks(ctx context.Context, tx pgx.Tx) ([]rules.ID, error) {
	var out []rules.ID
	for _, o := range c.ops {
		switch o.kind {
		case transition, moveVersion, openWait, closeWait:
			out = appendID(out, o.task)
		case createTask:
			out = appendID(out, o.parent)
		}
	}
	changed := c.changed()
	if len(changed) == 0 {
		return out, nil
	}
	around, err := queries.Neighbours(ctx, tx, uuids(changed))
	for _, t := range around {
		out = append(out, t.Bytes)
	}
	return out, err
}

// changed are the tasks there before the call whose state it changes.
func (c *Changes) changed() []rules.ID {
	var out []rules.ID
	for _, o := range c.ops {
		if o.kind == transition || o.kind == moveVersion {
			out = appendID(out, o.task)
		}
	}
	return out
}

// appendID appends k's id to ids, unless k is a task the call creates (or
// none).
func appendID(ids []rules.ID, k rules.TaskKey) []rules.ID {
	if k.ID == (rules.ID{}) {
		return ids
	}
	return append(ids, k.ID)
}
