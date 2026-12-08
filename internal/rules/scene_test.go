package rules_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nnaka2992/karukan/internal/rules"
)

// scene runs known answers on one project, its tasks and waits by name. Each
// call is checked against its known answer and against the test oracle; an
// accepted call is written, and the rows after it must keep every rule.
type scene struct {
	t     *testing.T
	w     *world
	ids   map[string]rules.ID
	names map[rules.ID]string
	waits map[string][]rules.ID // each task's waits, in the order opened
}

func newScene(t *testing.T) *scene {
	return &scene{t: t, w: &world{}, ids: map[string]rules.ID{}, names: map[rules.ID]string{}, waits: map[string][]rules.ID{}}
}

// sop is an op of a scene, its tasks by name: "X" is the task X, "$X" the
// task X that the call creates.
type sop func(*scene) rules.Op

func (s *scene) key(name string) rules.TaskKey {
	if ref, ok := strings.CutPrefix(name, "$"); ok {
		return rules.TaskKey{Ref: ref}
	}
	if name == "" {
		return rules.TaskKey{}
	}
	id, ok := s.ids[name]
	if !ok {
		s.t.Fatalf("no task %s", name)
	}
	return rules.TaskKey{ID: id}
}

func (s *scene) name(k rules.TaskKey) string {
	if k.Ref != "" {
		return "$" + k.Ref
	}
	return s.names[k.ID]
}

func mk(name, version, parent string) sop {
	return func(s *scene) rules.Op {
		return rules.CreateTask{Ref: name, Version: fx.version[version], Parent: s.key(parent)}
	}
}

func tr(task, state string) sop {
	return func(s *scene) rules.Op { return rules.Transition{Task: s.key(task), ToState: stateIDs[state]} }
}

// mv is a move_version; state "" names none.
func mv(task, version, state string) sop {
	return func(s *scene) rules.Op {
		return rules.MoveVersion{Task: s.key(task), Version: fx.version[version], ToState: stateIDs[state]}
	}
}

func ow(task string) sop {
	return func(s *scene) rules.Op { return rules.OpenWait{Task: s.key(task)} }
}

// cw closes the task's n-th wait.
func cw(task string, n int) sop {
	return func(s *scene) rules.Op {
		if n >= len(s.waits[task]) {
			s.t.Fatalf("%s has %d waits", task, len(s.waits[task]))
		}
		return rules.CloseWait{Task: s.key(task), Wait: s.waits[task][n]}
	}
}

func dep(task, on string) sop {
	return func(s *scene) rules.Op { return rules.AddDependency{Task: s.key(task), DependsOn: s.key(on)} }
}

func undep(task, on string) sop {
	return func(s *scene) rules.Op { return rules.RemoveDependency{Task: s.key(task), DependsOn: s.key(on)} }
}

func att() sop {
	return func(*scene) rules.Op { return rules.AttachDocuments{} }
}

// do applies the call and checks its violations: want is "200", or "422 "
// and each violation as "RULE op task", then " related" and ":its state"
// where the violation has them.
func (s *scene) do(label, want string, ops ...sop) rules.Result {
	s.t.Helper()
	call := make([]rules.Op, len(ops))
	for i, o := range ops {
		call[i] = o(s)
	}
	p, _ := s.w.rows.project(s.w.calls)
	res := rules.Apply(fx.defs, p, call)
	got := s.verdict(res.Violations)
	if got != want {
		s.t.Errorf("%s: %s, want %s", label, got, want)
	}
	r, stop := s.w.replay(call)
	oracle := judge(&r, s.w.calls)
	if stop != nil {
		oracle = []rules.Violation{*stop}
	}
	if o := s.verdict(oracle); o != got {
		s.t.Errorf("%s: Apply %s, the oracle %s", label, got, o)
	}
	if len(res.Violations) == 0 {
		s.write(call, r)
	}
	return res
}

// wip is do, and checks the call's WIP delta and op.
func (s *scene) wip(label, want string, delta, op int, ops ...sop) {
	s.t.Helper()
	if got := s.do(label, want, ops...).WIP; got != (rules.WIP{Delta: delta, Op: op}) {
		s.t.Errorf("%s: WIP %+v, want delta %d op %d", label, got, delta, op)
	}
}

func (s *scene) write(call []rules.Op, r rows) {
	ids := s.w.commit(r)
	for ref, id := range ids.tasks {
		s.ids[ref], s.names[id] = id, ref
	}
	for i, op := range call {
		if o, ok := op.(rules.OpenWait); ok {
			name := strings.TrimPrefix(s.name(o.Task), "$")
			s.waits[name] = append(s.waits[name], ids.waits[i])
		}
	}
	if found := judgeAll(&s.w.rows); len(found) > 0 {
		s.t.Errorf("the rows break the rules: %s", s.verdict(found))
	}
}

func (s *scene) verdict(vs []rules.Violation) string {
	if len(vs) == 0 {
		return "200"
	}
	var out []string
	for _, v := range vs {
		x := fmt.Sprintf("%s %d %s", v.Rule, v.Op, s.name(v.Task))
		if v.Related != (rules.TaskKey{}) {
			x += " " + s.name(v.Related)
		}
		if v.RelatedState != (rules.ID{}) {
			x += ":" + fx.name[v.RelatedState]
		}
		out = append(out, x)
	}
	return "422 " + strings.Join(out, ", ")
}
