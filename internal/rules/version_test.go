package rules_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nnaka2992/karukan/internal/rules"
)

// registration is a Registration in short form: transitions as "from>to".
func registration(states, trans, blocked, finished []string) rules.Registration[string] {
	r := rules.Registration[string]{States: states, Blocked: blocked, Finished: finished}
	for _, t := range trans {
		from, to, _ := strings.Cut(t, ">")
		r.Transitions = append(r.Transitions, [2]string{from, to})
	}
	return r
}

func sv(rule rules.Rule, state string) rules.StateViolation[string] {
	return rules.StateViolation[string]{Rule: rule, State: state}
}

// The prototype's registrations (exp.go's trap, agenda.go's R3 rows): without
// R3, the first three fail.
func TestCheckVersionKnownAnswers(t *testing.T) {
	for _, c := range []struct {
		label string
		r     rules.Registration[string]
		want  []rules.StateViolation[string]
	}{
		{"a blocked state without a way out (R2) reaches no finished state either (R3)",
			registration([]string{"a", "st"}, []string{"a>st"}, []string{"st"}, []string{"a"}),
			[]rules.StateViolation[string]{sv(rules.R2, "st"), sv(rules.R3, "st")}},
		{"a loop without a way to a finished state",
			registration([]string{"a", "b", "c", "d"}, []string{"a>b", "b>c", "c>b", "a>d"}, nil, []string{"d"}),
			[]rules.StateViolation[string]{sv(rules.R3, "b"), sv(rules.R3, "c")}},
		{"no finished state at all",
			registration([]string{"x", "y"}, []string{"x>y"}, nil, nil),
			[]rules.StateViolation[string]{sv(rules.R3, "x"), sv(rules.R3, "y")}},
		{"a finished state with a way out is fine",
			registration([]string{"x", "y"}, []string{"x>y", "y>x"}, nil, []string{"y"}), nil},
		{"a finished state several transitions away",
			registration([]string{"a", "b", "c", "d"}, []string{"a>b", "b>c", "c>d"}, nil, []string{"d"}), nil},
		{"a blocked state whose ways out are to blocked states, itself included",
			registration([]string{"p", "q", "done"}, []string{"p>p", "p>q", "q>p", "q>done"}, []string{"p", "q"}, []string{"done"}),
			[]rules.StateViolation[string]{sv(rules.R2, "p")}},
		{"R2 in the order of Blocked, then R3 in the order of States",
			registration([]string{"z", "y", "x", "w"}, nil, []string{"x", "y"}, []string{"w"}),
			[]rules.StateViolation[string]{sv(rules.R2, "x"), sv(rules.R2, "y"), sv(rules.R3, "z"), sv(rules.R3, "y"), sv(rules.R3, "x")}},
	} {
		if got := rules.CheckVersion(c.r); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.label, got, c.want)
		}
	}
}

// Every version of the fixture could be registered.
func TestFixtureVersionsPassCheckVersion(t *testing.T) {
	for _, d := range versions {
		if got := rules.CheckVersion(registration(d.states, d.trans, d.blocked, d.finished)); len(got) > 0 {
			t.Errorf("%s: %v", d.name, got)
		}
	}
}

// Property C: R2 is each blocked state with no transition to a state that is
// not blocked, and R3 each state whose transitive closure under the
// transitions holds no finished state.
func TestCheckVersionMatchesBruteForce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 7).Draw(t, "states")
		state := rapid.IntRange(0, n-1)
		r := rules.Registration[int]{
			States:      rapid.Permutation(identity(n)).Draw(t, "order"),
			Transitions: rapid.SliceOfN(rapid.Custom(func(t *rapid.T) [2]int { return [2]int{state.Draw(t, "from"), state.Draw(t, "to")} }), 0, 12).Draw(t, "transitions"),
			Blocked:     rapid.SliceOfNDistinct(state, 0, n, rapid.ID[int]).Draw(t, "blocked"),
			Finished:    rapid.SliceOfNDistinct(state, 0, n, rapid.ID[int]).Draw(t, "finished"),
		}
		if got, want := rules.CheckVersion(r), bruteForce(r, n); !reflect.DeepEqual(got, want) {
			t.Fatalf("%+v: %v, want %v", r, got, want)
		}
	})
}

func identity(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

// bruteForce is CheckVersion by the definitions: R2 by looking for an exit,
// R3 by Floyd-Warshall's closure.
func bruteForce(r rules.Registration[int], n int) []rules.StateViolation[int] {
	var out []rules.StateViolation[int]
	blocked := make([]bool, n)
	for _, b := range r.Blocked {
		blocked[b] = true
	}
	for _, b := range r.Blocked {
		if !slices.ContainsFunc(r.Transitions, func(t [2]int) bool { return t[0] == b && !blocked[t[1]] }) {
			out = append(out, rules.StateViolation[int]{Rule: rules.R2, State: b})
		}
	}
	reach := closure(r.Transitions, n)
	for _, s := range r.States {
		if !slices.ContainsFunc(r.Finished, func(f int) bool { return reach[s][f] }) {
			out = append(out, rules.StateViolation[int]{Rule: rules.R3, State: s})
		}
	}
	return out
}

// closure is the reflexive, transitive closure of the transitions.
func closure(trans [][2]int, n int) [][]bool {
	reach := make([][]bool, n)
	for i := range reach {
		reach[i] = make([]bool, n)
		reach[i][i] = true
	}
	for _, t := range trans {
		reach[t[0]][t[1]] = true
	}
	for k := range n {
		for i := range n {
			for j := range n {
				reach[i][j] = reach[i][j] || (reach[i][k] && reach[k][j])
			}
		}
	}
	return reach
}
