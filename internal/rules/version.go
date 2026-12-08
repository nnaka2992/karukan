package rules

// Registration is what R2 and R3 read of a version's registration, its
// states named by the request's keys (a new state's ref, a carried-over
// state's id). The caller has checked its shape (400): there is at least one
// state, the initial state is one of States (CheckVersion does not read it),
// each state is once in States, Blocked and Finished, and each key a
// transition, Blocked or Finished names is in States. An empty Registration
// passes CheckVersion.
type Registration[S comparable] struct {
	States []S
	// Transitions holds each transition as {from, to}.
	Transitions [][2]S
	Blocked     []S
	Finished    []S
}

// StateViolation is a violation of a registration: Rule (R2 or R3) at State.
type StateViolation[S comparable] struct {
	Rule  Rule
	State S
}

// CheckVersion is a registration's violations: R2 for each blocked state
// without a transition to a state that is not blocked, in Blocked's order,
// then R3 for each state from which no finished state can be reached by the
// transitions, in States' order. A finished state reaches itself; without
// one, every state fails R3.
func CheckVersion[S comparable](r Registration[S]) []StateViolation[S] {
	var out []StateViolation[S]
	exits := exits(r)
	for _, s := range r.Blocked {
		if !exits[s] {
			out = append(out, StateViolation[S]{Rule: R2, State: s})
		}
	}
	finishing := finishing(r)
	for _, s := range r.States {
		if !finishing[s] {
			out = append(out, StateViolation[S]{Rule: R3, State: s})
		}
	}
	return out
}

// exits is the states with a transition to a state that is not blocked.
func exits[S comparable](r Registration[S]) map[S]bool {
	blocked := map[S]bool{}
	for _, s := range r.Blocked {
		blocked[s] = true
	}
	out := map[S]bool{}
	for _, t := range r.Transitions {
		if !blocked[t[1]] {
			out[t[0]] = true
		}
	}
	return out
}

// finishing is the states from which a finished state can be reached: the
// finished states, and, until no more are found, each state with a
// transition to one of them.
func finishing[S comparable](r Registration[S]) map[S]bool {
	out := map[S]bool{}
	for _, s := range r.Finished {
		out[s] = true
	}
	for grown := true; grown; {
		grown = false
		for _, t := range r.Transitions {
			if out[t[1]] && !out[t[0]] {
				out[t[0]], grown = true, true
			}
		}
	}
	return out
}
