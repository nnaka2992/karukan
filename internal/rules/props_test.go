package rules_test

import (
	"flag"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nnaka2992/karukan/internal/rules"
)

// step is one call of explore: the project it was applied to (and a copy
// taken before), its ops and result, and the oracle's replay of it on the
// world's rows (the rows with the call's, and the violation that stopped the
// replay, if one did).
type step struct {
	call     int
	before   rules.Project
	snapshot rules.Project
	ops      []rules.Op
	res      rules.Result
	rows     rows
	stop     *rules.Violation
}

// explore applies random calls to a project that starts empty and is
// written only by the calls Apply accepted, and checks each call. An
// accepted call must be accepted by the oracle too, and the rows it leaves
// must keep every rule.
func explore(t *rapid.T, check func(*rapid.T, step)) {
	w := &world{}
	for range rapid.IntRange(1, 100).Draw(t, "calls") {
		p, _ := w.rows.project(w.calls)
		s := step{call: w.calls, before: p, snapshot: deepCopy(p)}
		s.ops = draw(t, p)
		s.res = rules.Apply(fx.defs, p, s.ops)
		s.rows, s.stop = w.replay(s.ops)
		check(t, s)
		if len(s.res.Violations) > 0 {
			continue
		}
		if found := judge(&s.rows, s.call); s.stop != nil || len(found) > 0 {
			t.Fatalf("Apply accepted %#v; the oracle stops at %v and finds %v", s.ops, s.stop, found)
		}
		w.commit(s.rows)
		if found := judgeAll(&w.rows); len(found) > 0 {
			t.Fatalf("the rows break the rules after an accepted call: %v", found)
		}
	}
}

func deepCopy(p rules.Project) rules.Project {
	out := rules.Project{}
	for k, t := range p {
		c := *t
		c.Waits, c.Deps = maps.Clone(t.Waits), maps.Clone(t.Deps)
		out[k] = &c
	}
	return out
}

// only is the violations of the rules given.
func only(vs []rules.Violation, rs ...rules.Rule) []rules.Violation {
	var out []rules.Violation
	for _, v := range vs {
		if slices.Contains(rs, v.Rule) {
			out = append(out, v)
		}
	}
	return out
}

var (
	finalRules = []rules.Rule{rules.W4Dependency, rules.W4Child, rules.W5WaitNotBlocked, rules.W5BlockedNoReason, rules.Cycle}
	opRules    = []rules.Rule{rules.W2, rules.W3Older, rules.W3State, rules.Depth, rules.Sibling, rules.DepAlternation}
	stopRules  = []rules.Rule{rules.StateRequired, rules.StateNotInVersion, rules.VersionUnchanged, rules.WaitAlreadyClosed}
)

// Property A: the rules checked on the final state (W4, W5, CYCLE), with
// their ops, related tasks and states, are what the oracle finds in all the
// rows with the call's, and the final project and status rows are the
// rows'.
func TestFinalStateRulesMatchTheOracle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { explore(t, checkFinalState) })
}

func checkFinalState(t *rapid.T, s step) {
	if s.stop != nil {
		return
	}
	got, want := only(s.res.Violations, finalRules...), only(judge(&s.rows, s.call), finalRules...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ops %#v\non %s\nApply: %v\noracle: %v", s.ops, show(s.before), got, want)
	}
	if p, opened := s.rows.project(s.call); !reflect.DeepEqual(s.res.Project, p) || !reflect.DeepEqual(s.res.Opened, opened) {
		t.Fatalf("ops %#v: Apply's project%s\nopened %v\nthe rows'%s\nopened %v", s.ops, show(s.res.Project), s.res.Opened, show(p), opened)
	}
	checkCycleTasks(t, s)
	if want := statusesOf(&s.rows, s.call); !reflect.DeepEqual(s.res.Statuses, want) {
		t.Fatalf("ops %#v: Apply's status rows %v, the rows' %v", s.ops, s.res.Statuses, want)
	}
}

// checkCycleTasks ties Apply's CYCLE, one per add, to link_violations':
// the call breaks it when the rows with the call's have a task on a cycle,
// and each add it names joins two such tasks.
func checkCycleTasks(t *rapid.T, s step) {
	onCycle := s.rows.cycleTasks()
	cycles := only(s.res.Violations, rules.Cycle)
	if (len(cycles) > 0) != (len(onCycle) > 0) {
		t.Fatalf("ops %#v on %s: CYCLE %v, tasks on a cycle %v", s.ops, show(s.before), cycles, onCycle)
	}
	for _, v := range cycles {
		if !onCycle[v.Task] || !onCycle[v.Related] {
			t.Fatalf("ops %#v on %s: %v is not between tasks on a cycle %v", s.ops, show(s.before), v, onCycle)
		}
	}
}

func statusesOf(r *rows, call int) []rules.Status {
	var out []rules.Status
	for _, s := range r.statuses {
		if s.call == call {
			out = append(out, rules.Status{Op: s.op, Task: s.task, Version: s.version, State: s.state})
		}
	}
	return out
}

// Property B: the rules of each op (W2, W3_*, DEPTH, SIBLING,
// DEP_ALTERNATION) are what the oracle finds in the rows the ops write one
// by one, and a call the replay stops (STATE_REQUIRED, STATE_NOT_IN_VERSION,
// VERSION_UNCHANGED, WAIT_ALREADY_CLOSED) has that violation alone.
func TestOpRulesMatchTheReplay(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		explore(t, func(t *rapid.T, s step) {
			if s.stop != nil {
				want := rules.Result{Violations: []rules.Violation{*s.stop}, WIP: rules.WIP{Op: -1}}
				if !reflect.DeepEqual(s.res, want) {
					t.Fatalf("ops %#v on %s: Apply %+v, the replay stops at %+v", s.ops, show(s.before), s.res, *s.stop)
				}
				return
			}
			got, want := only(s.res.Violations, append(opRules, stopRules...)...), only(judge(&s.rows, s.call), opRules...)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("ops %#v\non %s\nApply: %v\noracle: %v", s.ops, show(s.before), got, want)
			}
		})
	})
}

// Property D: the WIP delta is the count of the rows with the call's minus
// the count without, and its op is the last status row's op of a task the
// call brings into the count (-1 unless the delta is above 0).
func TestWIPDeltaIsTheCountsDifference(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		explore(t, func(t *rapid.T, s step) {
			if s.stop != nil {
				return
			}
			before := s.rows
			before.statuses = slices.DeleteFunc(slices.Clone(before.statuses), func(r statusRow) bool { return r.call == s.call })
			was, is := countedTasks(&before), countedTasks(&s.rows)
			want := rules.WIP{Delta: len(is) - len(was), Op: -1}
			if want.Delta > 0 {
				want.Op = raisingOp(&s.rows, s.call, was, is)
			}
			if s.res.WIP != want {
				t.Fatalf("ops %#v on %s: WIP %+v, want %+v", s.ops, show(s.before), s.res.WIP, want)
			}
		})
	})
}

// countedTasks is the tasks whose latest status row is in a WIP state of its
// version.
func countedTasks(r *rows) map[rules.TaskKey]bool {
	out := map[rules.TaskKey]bool{}
	for k, s := range r.cur() {
		if fx.defs[s.version].WIP[s.state] {
			out[k] = true
		}
	}
	return out
}

// raisingOp is the last op of call that wrote the latest status row of a
// task counted in is and not in was.
func raisingOp(r *rows, call int, was, is map[rules.TaskKey]bool) int {
	op := -1
	for _, s := range r.statuses {
		if s.call == call && is[s.task] && !was[s.task] {
			op = max(op, s.op)
		}
	}
	return op
}

// Property E: Apply changes neither the project nor the definitions it is
// given, and gives the same result for the same input; explore writes only
// accepted calls, so a rejected call's result is never applied to.
func TestApplyIsPure(t *testing.T) {
	defs := deepDefs(fx.defs)
	rapid.Check(t, func(t *rapid.T) {
		explore(t, func(t *rapid.T, s step) {
			if !reflect.DeepEqual(s.before, s.snapshot) {
				t.Fatalf("ops %#v changed the project:\n%s\nwas\n%s", s.ops, show(s.before), show(s.snapshot))
			}
			if again := rules.Apply(fx.defs, s.before, s.ops); !reflect.DeepEqual(again, s.res) {
				t.Fatalf("ops %#v on %s: %+v, then %+v", s.ops, show(s.before), s.res, again)
			}
			if !reflect.DeepEqual(fx.defs, defs) {
				t.Fatalf("ops %#v changed the definitions", s.ops)
			}
		})
	})
}

func deepDefs(d rules.Definitions) rules.Definitions {
	out := rules.Definitions{}
	for id, v := range d {
		v.States, v.Transitions, v.Conditions = maps.Clone(v.States), maps.Clone(v.Transitions), maps.Clone(v.Conditions)
		v.Blocked, v.Finished, v.WIP = maps.Clone(v.Blocked), maps.Clone(v.Finished), maps.Clone(v.WIP)
		out[id] = v
	}
	return out
}

// Under seed 1, the calls explore draws break every rule of a call at least
// once, and some are accepted, so the properties above do not hold for want
// of cases. The projects they build have what tells a wrong rule from a
// right one: dependencies and children across workflows, accepted version
// moves, blocked tasks with waits, and related tasks whose state is finished
// in their own version and not in the checking task's, or the other way.
func TestCallsReachEveryRule(t *testing.T) {
	if flag.Lookup("rapid.seed").Value.String() != "1" {
		t.Skip("counts the cases of seed 1")
	}
	seen := map[string]int{}
	rapid.Check(t, func(t *rapid.T) {
		explore(t, func(_ *rapid.T, s step) { count(s, seen) })
	})
	want := []string{"accepted", "accepted move_version", "dependency across workflows", "child across workflows",
		"blocked with an open wait", "finished only in the related task's version", "finished only in the checking task's version"}
	for _, r := range slices.Concat(finalRules, opRules, stopRules) {
		want = append(want, string(r))
	}
	for _, w := range want {
		if seen[w] == 0 {
			t.Errorf("no %s; seen %v", w, seen)
		}
	}
	t.Logf("%v", seen)
}

// count counts a call's violations, its project's shapes, and, when it is
// accepted, it and its version moves.
func count(s step, seen map[string]int) {
	for _, v := range s.res.Violations {
		seen[string(v.Rule)]++
	}
	for _, t := range s.res.Project {
		shapes(s.res.Project, t, seen)
	}
	if len(s.res.Violations) > 0 {
		return
	}
	seen["accepted"]++
	for _, op := range s.ops {
		if _, ok := op.(rules.MoveVersion); ok {
			seen["accepted move_version"]++
		}
	}
}

// shapes counts the shapes the properties need around a task of the project
// after a call.
func shapes(p rules.Project, t *rules.Task, seen map[string]int) {
	for d := range t.Deps {
		lookups(t, p[d], rules.Dependency, seen)
		if fx.wf[t.Version] != fx.wf[p[d].Version] {
			seen["dependency across workflows"]++
		}
	}
	if parent, ok := p[t.Parent]; ok {
		lookups(parent, t, rules.Child, seen)
		if fx.wf[t.Version] != fx.wf[parent.Version] {
			seen["child across workflows"]++
		}
	}
	if fx.defs[t.Version].Blocked[t.State] && hasOpen(t) {
		seen["blocked with an open wait"]++
	}
}

// lookups counts a related task u, which a rule of t reads (W4 for the
// relation, W5 for a dependency), whose state is finished in its own version
// and not in t's, or the other way round.
func lookups(t, u *rules.Task, rel rules.Relation, seen map[string]int) {
	v := fx.defs[t.Version]
	if !v.Conditions[rules.Condition{State: t.State, Relation: rel}] && (rel == rules.Child || !v.Blocked[t.State]) {
		return
	}
	own, other := fx.defs[u.Version].Finished[u.State], v.Finished[u.State]
	switch {
	case own && !other:
		seen["finished only in the related task's version"]++
	case other && !own:
		seen["finished only in the checking task's version"]++
	}
}

// show is a project in a failure message.
func show(p rules.Project) string {
	var lines []string
	for k, t := range p {
		var deps []string
		for d := range t.Deps {
			deps = append(deps, keyText(d))
		}
		slices.Sort(deps)
		lines = append(lines, fmt.Sprintf("%s %s/%s parent %s waits %v deps %v",
			keyText(k), fx.name[t.Version], fx.name[t.State], keyText(t.Parent), t.Waits, deps))
	}
	slices.Sort(lines)
	return "\n" + strings.Join(lines, "\n")
}

func keyText(k rules.TaskKey) string {
	if k.Ref != "" {
		return "$" + k.Ref
	}
	return fmt.Sprintf("%x", k.ID[14:])
}
