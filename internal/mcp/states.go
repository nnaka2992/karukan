package mcp

import "context"

// The API names a state by its id. The tools give each state as {id, name},
// with its name in the version of the record that names it: a name is
// unique only within a version, and a state carried over into a later
// version can be renamed there, so one id can have a name in each version.

// state is a state as the tools give it.
type state struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// names are the names of a version's states, by id.
type names map[string]string

// namesOf are the names of states, a version's.
func namesOf(states []state) names {
	n := make(names, len(states))
	for _, s := range states {
		n[s.ID] = s.Name
	}
	return n
}

// state is the state id, with its name.
func (n names) state(id string) state {
	return state{ID: id, Name: n[id]}
}

// states are the states ids, each with its name.
func (n names) states(ids []string) []state {
	states := make([]state, len(ids))
	for i, id := range ids {
		states[i] = n.state(id)
	}
	return states
}

// apiVersion is a version as the API gives it: its states with their names,
// and every other state by its id.
type apiVersion struct {
	ID                      string         `json:"id"`
	Workflow                string         `json:"workflow"`
	InitialState            string         `json:"initial_state"`
	States                  []state        `json:"states"`
	Transitions             [][2]string    `json:"transitions"`
	Conditions              []apiCondition `json:"conditions"`
	BlockedStates           []string       `json:"blocked_states"`
	FinishedStates          []string       `json:"finished_states"`
	WIPStates               []string       `json:"wip_states"`
	MaxDepth                *int64         `json:"max_depth"`
	SiblingOnlyDependencies bool           `json:"sibling_only_dependencies"`
	Documents               []string       `json:"documents"`
}

type apiCondition struct {
	State    string `json:"state"`
	Relation string `json:"relation"`
}

// version is a version's whole definition, every state with its name.
type version struct {
	ID                      string      `json:"id"`
	Workflow                string      `json:"workflow"`
	InitialState            state       `json:"initial_state" jsonschema:"The state a new task is in."`
	States                  []state     `json:"states" jsonschema:"The version's states, ordered by id."`
	Transitions             [][2]state  `json:"transitions" jsonschema:"The moves a task may make, as [from, to] pairs."`
	Conditions              []condition `json:"conditions" jsonschema:"While a task is in state, every task of relation must be in a finished state of its own current version."`
	BlockedStates           []state     `json:"blocked_states" jsonschema:"The states in which a task waits."`
	FinishedStates          []state     `json:"finished_states" jsonschema:"The states in which the work is finished."`
	WIPStates               []state     `json:"wip_states" jsonschema:"The states that count toward the WIP limits."`
	MaxDepth                *int64      `json:"max_depth" jsonschema:"The deepest a task may be created, a task without a parent being 1; null for no limit."`
	SiblingOnlyDependencies bool        `json:"sibling_only_dependencies" jsonschema:"Whether a task may depend only on tasks with the same parent."`
	Documents               []string    `json:"documents" jsonschema:"The version's documents, by id."`
}

// condition is a condition of a version.
type condition struct {
	State    state  `json:"state"`
	Relation string `json:"relation" jsonschema:"dependency or child."`
}

// named is v with every state's name.
func (v apiVersion) named() version {
	n := namesOf(v.States)
	transitions := make([][2]state, len(v.Transitions))
	for i, t := range v.Transitions {
		transitions[i] = [2]state{n.state(t[0]), n.state(t[1])}
	}
	conditions := make([]condition, len(v.Conditions))
	for i, c := range v.Conditions {
		conditions[i] = condition{n.state(c.State), c.Relation}
	}
	return version{
		ID: v.ID, Workflow: v.Workflow, InitialState: n.state(v.InitialState), States: v.States,
		Transitions: transitions, Conditions: conditions, BlockedStates: n.states(v.BlockedStates),
		FinishedStates: n.states(v.FinishedStates), WIPStates: n.states(v.WIPStates), MaxDepth: v.MaxDepth,
		SiblingOnlyDependencies: v.SiblingOnlyDependencies, Documents: v.Documents,
	}
}

// versions reads the names of the states of the versions a tool call's
// records are in, each version once.
type versions struct {
	c     caller
	names map[[2]string]names
}

func (c caller) versions() *versions {
	return &versions{c: c, names: map[[2]string]names{}}
}

// of are the names of the states of version, of workflow.
func (v *versions) of(ctx context.Context, workflow, version string) (names, error) {
	key := [2]string{workflow, version}
	if n, ok := v.names[key]; ok {
		return n, nil
	}
	var read struct {
		States []state `json:"states"`
	}
	if err := v.c.get(ctx, apiPath("workflows", workflow, "versions", version), nil, &read); err != nil {
		return nil, err
	}
	v.names[key] = namesOf(read.States)
	return v.names[key], nil
}
