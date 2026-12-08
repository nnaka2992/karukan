package rules_test

import (
	"bytes"
	"slices"
	"strings"

	"github.com/nnaka2992/karukan/internal/rules"
)

// vdef is a version of the fixture in short form: states by short name,
// transitions as "from>to", conditions as "state|dependency" or
// "state|child".
type vdef struct {
	name, workflow, initial string
	id                      byte
	states, trans, conds    []string
	blocked, finished, wip  []string
	maxDepth                int
	siblingOnly             bool
}

var (
	atBase = []string{"ns>ip", "ip>pd", "pd>ip", "pd>cp", "pd>ns", "ip>ns", "ns>cx", "ip>cx", "pd>cx"}
	btBase = []string{"td>dg", "dg>hd", "hd>dg", "dg>fi", "fi>dg", "td>dr", "dg>dr"}
)

// versions are the prototype's seed (workflow at: v1, v2 with a depth limit
// of 3, v3 with sibling-only dependencies, vi starting in a WIP state;
// workflow bt: b1, b2), and two more where a state is finished that is not
// in the workflow's other versions: vq, where in_progress (the commonest
// state of a related task) is, and b3, where review is. The two workflows
// have other state ids, so a related task's state looked up in the checking
// task's version is never finished there; within a workflow, vq and b3 make
// the lookups disagree the other way too. Version ids grow in
// the order of registration, and v2 and v3 differ where a signed byte would
// order them the other way (0x7f, 0x80).
var versions = []vdef{
	{name: "v1", workflow: "at", id: 0x10, initial: "ns", states: []string{"ns", "ip", "pd", "cp", "cx"}, trans: atBase,
		conds: []string{"ip|dependency", "cx|child", "cp|child"}, blocked: []string{"pd"}, finished: []string{"cp", "cx"},
		wip: []string{"ip"}},
	{name: "v2", workflow: "at", id: 0x7f, initial: "ns", states: []string{"ns", "ip", "pd", "cp", "cx", "rv", "wn"},
		trans: append(slices.Clone(atBase), "ip>rv", "rv>ip", "rv>pd", "rv>cx", "pd>wn"),
		conds: []string{"ip|dependency", "cx|child", "cp|child", "ip|child"}, blocked: []string{"pd"},
		finished: []string{"cp", "wn", "cx"}, wip: []string{"ip", "rv"}, maxDepth: 3},
	{name: "v3", workflow: "at", id: 0x80, initial: "ns", states: []string{"ns", "ip", "pd", "cp", "cx"}, trans: atBase,
		conds: []string{"ip|dependency", "cx|child", "cp|child"}, blocked: []string{"pd"}, finished: []string{"cp", "cx"},
		wip: []string{"ip", "pd"}, siblingOnly: true},
	{name: "vi", workflow: "at", id: 0xf0, initial: "ip", states: []string{"ns", "ip", "pd", "cp", "cx"}, trans: atBase,
		conds: []string{"ip|dependency", "cx|child", "cp|child"}, blocked: []string{"pd"}, finished: []string{"cp", "cx"},
		wip: []string{"ip", "pd"}},
	{name: "vq", workflow: "at", id: 0xf8, initial: "ns", states: []string{"ns", "ip", "pd", "cp", "cx"}, trans: atBase,
		conds: []string{"ip|dependency", "cx|child", "cp|child"}, blocked: []string{"pd"}, finished: []string{"ip", "cp", "cx"}},
	{name: "b1", workflow: "bt", id: 0x20, initial: "td", states: []string{"td", "dg", "hd", "fi", "dr"}, trans: btBase,
		conds: []string{"dg|dependency", "fi|child"}, blocked: []string{"hd"}, finished: []string{"fi", "dr"},
		wip: []string{"dg"}},
	{name: "b2", workflow: "bt", id: 0x90, initial: "td", states: []string{"td", "dg", "hd", "fi", "dr", "rw"},
		trans: append(slices.Clone(btBase), "dg>rw", "rw>dg", "rw>fi"),
		conds: []string{"dg|dependency", "rw|child", "fi|child", "fi|dependency"}, blocked: []string{"hd"},
		finished: []string{"fi", "dr"}, wip: []string{"dg", "rw"}},
	{name: "b3", workflow: "bt", id: 0xa0, initial: "td", states: []string{"td", "dg", "hd", "fi", "dr", "rw"},
		trans: append(slices.Clone(btBase), "dg>rw", "rw>dg", "rw>fi"),
		conds: []string{"dg|dependency", "fi|child"}, blocked: []string{"hd"}, finished: []string{"fi", "dr", "rw"},
		wip: []string{"dg"}},
}

// stateIDs are the states' ids by short name: the same in every version of
// a workflow, other in the other workflow.
var stateIDs = func() map[string]rules.ID {
	out := map[string]rules.ID{}
	for i, n := range []string{"ns", "ip", "pd", "cp", "cx", "rv", "wn"} {
		out[n] = rules.ID{0x01, 0x9a, 'a', 7: byte(i + 1)}
	}
	for i, n := range []string{"td", "dg", "hd", "fi", "dr", "rw"} {
		out[n] = rules.ID{0x01, 0x9a, 'b', 7: byte(i + 1)}
	}
	return out
}()

// fixture is the versions as rules.Definitions, with what the tests look up
// by name.
type fixture struct {
	defs    rules.Definitions
	version map[string]rules.ID
	name    map[rules.ID]string // versions' and states' short names
	wf      map[rules.ID]string // each version's workflow
	// workflow is, by version, the versions of its workflow, oldest first.
	workflow map[rules.ID][]rules.ID
	// wfStates is, by version, every state of its workflow, by id.
	wfStates  map[rules.ID][]rules.ID
	versions  []rules.ID // every version, by id
	allStates []rules.ID // every state, by id
}

var fx = newFixture()

func newFixture() fixture {
	f := fixture{defs: rules.Definitions{}, version: map[string]rules.ID{}, name: map[rules.ID]string{}, wf: map[rules.ID]string{},
		workflow: map[rules.ID][]rules.ID{}, wfStates: map[rules.ID][]rules.ID{}}
	byWorkflow := map[string][]rules.ID{}
	for _, d := range versions {
		id := rules.ID{0x01, 0x9a, 0x7f, 0x00, 0x00, d.id, 0x70}
		f.defs[id], f.version[d.name], f.name[id], f.wf[id] = definition(d), id, d.name, d.workflow
		byWorkflow[d.workflow] = append(byWorkflow[d.workflow], id)
	}
	for n, id := range stateIDs {
		f.name[id] = n
		f.allStates = append(f.allStates, id)
	}
	for _, d := range versions {
		id := f.version[d.name]
		f.workflow[id] = sortedIDs(byWorkflow[d.workflow])
		f.versions = append(f.versions, id)
		for _, v := range byWorkflow[d.workflow] {
			f.wfStates[id] = append(f.wfStates[id], f.stateList(v)...)
		}
		f.wfStates[id] = slices.Compact(sortedIDs(f.wfStates[id]))
	}
	f.versions, f.allStates = sortedIDs(f.versions), sortedIDs(f.allStates)
	return f
}

// definition is the rules.Version of d.
func definition(d vdef) rules.Version {
	v := rules.Version{Initial: stateIDs[d.initial], States: set(d.states), Transitions: map[[2]rules.ID]bool{},
		Conditions: map[rules.Condition]bool{}, Blocked: set(d.blocked), Finished: set(d.finished),
		WIP: set(d.wip), MaxDepth: d.maxDepth, SiblingOnly: d.siblingOnly}
	for _, t := range d.trans {
		from, to, _ := strings.Cut(t, ">")
		v.Transitions[[2]rules.ID{stateIDs[from], stateIDs[to]}] = true
	}
	for _, c := range d.conds {
		state, rel, _ := strings.Cut(c, "|")
		v.Conditions[rules.Condition{State: stateIDs[state], Relation: map[string]rules.Relation{
			"dependency": rules.Dependency, "child": rules.Child}[rel]}] = true
	}
	return v
}

func set(names []string) map[rules.ID]bool {
	out := map[rules.ID]bool{}
	for _, n := range names {
		out[stateIDs[n]] = true
	}
	return out
}

// stateList is the version's states, by id.
func (f fixture) stateList(v rules.ID) []rules.ID {
	var out []rules.ID
	for s := range f.defs[v].States {
		out = append(out, s)
	}
	return sortedIDs(out)
}

func sortedIDs(ids []rules.ID) []rules.ID {
	slices.SortFunc(ids, func(a, b rules.ID) int { return bytes.Compare(a[:], b[:]) })
	return ids
}
