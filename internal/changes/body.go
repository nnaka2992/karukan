package changes

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/rules"
)

// Body is the call's body (call.Call's Body): it reads the project, applies
// the ops, checks the WIP limits and writes the rows.
func (s *Service) Body(c *Changes) func(context.Context, pgx.Tx) (int, any, error) {
	return func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		w, err := load(ctx, tx, c)
		if err == nil {
			err = w.current()
		}
		if err != nil {
			return 0, nil, err
		}
		return s.decide(ctx, tx, w, s.apply(w.defs, w.project, c.rules()))
	}
}

// current refuses the call (409) when an op's if_status is not its task's
// latest status row: read under the task's lock, so no other call moves
// the task until this one ends. It comes before the rules, which would
// otherwise judge a state the client never read.
func (w *work) current() error {
	for i, o := range w.c.ops {
		if o.ifStatus == (rules.ID{}) {
			continue
		}
		if latest := w.status[o.task.ID].Bytes; latest != o.ifStatus {
			return problem.StatusChanged(i, idText(o.task.ID), idText(o.ifStatus), idText(latest))
		}
	}
	return nil
}

// rules are c's ops as internal/rules applies them.
func (c *Changes) rules() []rules.Op {
	ops := make([]rules.Op, len(c.ops))
	for i, o := range c.ops {
		ops[i] = o.rule()
	}
	return ops
}

// decide answers what the rules made of the call: 422 with every
// violation, the WIP limits' included when the call raises the count; or
// the WIP step (raise) when only the limits are left to check; or the
// call's rows.
func (s *Service) decide(ctx context.Context, tx pgx.Tx, w *work, res rules.Result) (int, any, error) {
	violations := make([]problem.Violation, len(res.Violations))
	for i, v := range res.Violations {
		violations[i] = violation(v)
	}
	if res.WIP.Delta > 0 && len(violations) == 0 {
		return s.raise(ctx, tx, s, w, res)
	}
	if res.WIP.Delta > 0 {
		// Nothing is written, so the counts need no lock.
		over, err := w.overLimits(ctx, tx, res.WIP)
		if err != nil {
			return 0, nil, err
		}
		return 0, nil, problem.Rules(merge(violations, over))
	}
	if len(violations) > 0 {
		return 0, nil, problem.Rules(violations)
	}
	return s.write(ctx, tx, w, res)
}

// lockThenCount is the WIP step of a call that raises the count: it takes
// the WIP lock, then has the key looked up again (a call with the key may
// have committed while this one waited), then reads the limits and
// recounts, each in a new statement, which sees the calls that held the
// lock before.
func lockThenCount(ctx context.Context, tx pgx.Tx, s *Service, w *work, res rules.Result) (int, any, error) {
	if err := queries.LockWIP(ctx, tx); err != nil {
		return 0, nil, err
	}
	return 0, call.Relook(func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		return s.writeUnder(ctx, tx, w, res)
	}), nil
}

// writeUnder writes the call's rows unless they raise the WIP count above
// a limit (422).
func (s *Service) writeUnder(ctx context.Context, tx pgx.Tx, w *work, res rules.Result) (int, any, error) {
	over, err := w.overLimits(ctx, tx, res.WIP)
	if err != nil {
		return 0, nil, err
	}
	if len(over) > 0 {
		return 0, nil, problem.Rules(merge(nil, over))
	}
	return s.write(ctx, tx, w, res)
}

// overLimits are the WIP limits the call's change of the count goes over:
// the project's (WIP_PROJECT) and all of karukan's (WIP_GLOBAL). Only a
// scope with a limit is counted.
func (w *work) overLimits(ctx context.Context, tx pgx.Tx, wip rules.WIP) ([]problem.Violation, error) {
	limits, err := queries.WIPLimits(ctx, tx, uuid(w.c.project))
	if err != nil {
		return nil, err
	}
	var out []problem.Violation
	for _, scope := range []struct {
		rule  string
		limit int32
		count func(context.Context, pgx.Tx) (int32, error)
	}{
		{"WIP_PROJECT", limits.Project, func(ctx context.Context, tx pgx.Tx) (int32, error) {
			return queries.ProjectWIP(ctx, tx, uuid(w.c.project))
		}},
		{"WIP_GLOBAL", limits.Global, func(ctx context.Context, tx pgx.Tx) (int32, error) { return queries.GlobalWIP(ctx, tx) }},
	} {
		if scope.limit < 0 {
			continue
		}
		n, err := scope.count(ctx, tx)
		if err != nil {
			return nil, err
		}
		if count := int(n) + wip.Delta; count > int(scope.limit) {
			op, limit := wip.Op, int(scope.limit)
			out = append(out, problem.Violation{Rule: scope.rule, Op: &op, Count: &count, Limit: &limit})
		}
	}
	return out, nil
}

// violation is v as the answer has it.
func violation(v rules.Violation) problem.Violation {
	op := v.Op
	out := problem.Violation{Rule: string(v.Rule), Op: &op, Task: keyText(v.Task)}
	if v.Related != (rules.TaskKey{}) {
		out.Related = &problem.Related{Task: keyText(v.Related)}
	}
	if v.RelatedState != (rules.ID{}) {
		out.Related.State = idText(v.RelatedState)
	}
	return out
}

// merge puts the WIP violations among the others, by op and rule.
func merge(violations, wip []problem.Violation) []problem.Violation {
	out := append(violations, wip...)
	slices.SortStableFunc(out, func(a, b problem.Violation) int {
		return cmp.Or(cmp.Compare(*a.Op, *b.Op), cmp.Compare(a.Rule, b.Rule))
	})
	return out
}
