package api

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/rules"
	"github.com/nnaka2992/karukan/internal/store"
)

// A workflow's versions. A version is registered whole, in one call, and
// never changes: its states (a new one by a ref, one of the workflow's
// earlier versions' by its id, which it keeps), the initial state, the
// transitions, the conditions, the blocked, finished and WIP states, the
// depth limit and whether dependencies are only between siblings. The
// request names a state by its key: a new state's ref, a carried-over
// state's id. A registration names no version it starts from, takes no
// lock, and is not serialized with other registrations.

type versionRequest struct {
	States         []stateRequest     `json:"states"`
	InitialState   *string            `json:"initial_state"`
	Transitions    [][]string         `json:"transitions"`
	Conditions     []conditionRequest `json:"conditions"`
	BlockedStates  []string           `json:"blocked_states"`
	FinishedStates []string           `json:"finished_states"`
	MaxDepth       *int64             `json:"max_depth"`
	SiblingOnly    bool               `json:"sibling_only_dependencies"`
	WIPStates      []string           `json:"wip_states"`
	Documents      []request.Document `json:"documents"`
}

type stateRequest struct {
	Ref  *string `json:"ref"`
	ID   *string `json:"id"`
	Name *string `json:"name"`
}

type conditionRequest struct {
	State    *string `json:"state"`
	Relation *string `json:"relation"`
}

// version is a registration whose shape was checked: every state it names
// is one of its states, once in each list. Its states are named by their
// keys; a carried-over state's key is its id in canonical form, so the
// request may write an id in either case.
type version struct {
	keys, names []string // in the request's order
	// states and named hold the keys and the names; written is each key as
	// the request writes it in states.
	states, named map[string]bool
	written       map[string]string
	// carried are the carried-over states by key, and refs the new
	// states' keys, in order.
	carried                map[string]pgtype.UUID
	refs                   []string
	initial                string
	transitions            [][2]string
	conditions             []condition
	blocked, finished, wip []string
	// maxDepth is 0 for no depth limit.
	maxDepth    int32
	siblingOnly bool
}

type condition struct {
	state, relation string
}

// registration is what R2 and R3 read of v.
func (v version) registration() rules.Registration[string] {
	return rules.Registration[string]{States: v.keys, Transitions: v.transitions, Blocked: v.blocked, Finished: v.finished}
}

// registered is the answer of a registration: the version's id, the ids of
// its new states by their refs, and the ids of its documents by their refs.
type registered struct {
	ID        pgtype.UUID            `json:"id"`
	States    map[string]pgtype.UUID `json:"states"`
	Documents map[string]pgtype.UUID `json:"documents,omitempty"`
}

// registerVersion registers a version of a workflow.
func (s *Server) registerVersion(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, func(ctx context.Context, raw []byte) (write, error) {
		workflow, err := request.ID("workflow", r.PathValue("workflow"))
		if err != nil {
			return write{}, err
		}
		var req versionRequest
		content, err := request.Decode(raw, &req)
		if err != nil {
			return write{}, err
		}
		v, err := readVersion(req)
		if err != nil {
			return write{}, err
		}
		docs, err := s.documents(ctx, req.Documents, "version")
		return write{name: "POST /workflows/" + workflow.String() + "/versions", content: content, body: s.register(workflow, v, docs)}, err
	})
}

// The most states and transitions a version may have, and the most bytes
// of a state's name. Each is checked before the transaction: a version
// is checked in time linear in its size, and its states' unique index
// takes a name of at most 2704 bytes.
const (
	MaxStates      = 256
	MaxTransitions = 4096
	MaxStateName   = 1000
)

// readVersion checks a registration's shape (400).
func readVersion(req versionRequest) (version, error) {
	if len(req.States) > MaxStates {
		return version{}, problem.Invalid("TOO_MANY_STATES", "%d states; a version has at most %d", len(req.States), MaxStates)
	}
	if len(req.Transitions) > MaxTransitions {
		return version{}, problem.Invalid("TOO_MANY_TRANSITIONS", "%d transitions; a version has at most %d", len(req.Transitions), MaxTransitions)
	}
	v, err := readStates(req.States)
	if err == nil {
		v.initial, err = initialState(v, req.InitialState)
	}
	if err == nil {
		v.transitions, err = readTransitions(v, req.Transitions)
	}
	if err == nil {
		v.conditions, err = readConditions(v, req.Conditions)
	}
	if err == nil {
		v.blocked, v.finished, v.wip, err = readStateLists(v, req)
	}
	if err == nil {
		v.maxDepth, err = readMaxDepth(req.MaxDepth)
	}
	v.siblingOnly = req.SiblingOnly
	return v, err
}

// readStates reads the states: at least one (NO_STATES), each with a ref or
// an id but not both, and a name; no key and no name twice.
func readStates(states []stateRequest) (version, error) {
	if len(states) == 0 {
		return version{}, problem.Invalid("NO_STATES", "states must hold at least one state")
	}
	v := version{carried: map[string]pgtype.UUID{}, states: map[string]bool{}, named: map[string]bool{}, written: map[string]string{}}
	for i, st := range states {
		if err := v.addState(fmt.Sprintf("states[%d]", i), st); err != nil {
			return version{}, err
		}
	}
	return v, nil
}

// addState reads one state, at says where, and adds it to v.
func (v *version) addState(at string, st stateRequest) error {
	key, err := stateKey(at, st, v.carried)
	if err == nil && (st.Name == nil || *st.Name == "") {
		err = request.Missing(at + ".name")
	}
	if err == nil {
		err = v.unique(at, key, *st.Name)
	}
	if err != nil {
		return err
	}
	v.keys, v.names, v.states[key], v.named[*st.Name] = append(v.keys, key), append(v.names, *st.Name), true, true
	if st.ID != nil {
		v.written[key] = *st.ID
	} else {
		v.written[key] = key
		v.refs = append(v.refs, key)
	}
	return nil
}

// unique checks a state's key and name: neither listed before, and the
// name at most MaxStateName bytes.
func (v *version) unique(at, key, name string) error {
	if v.states[key] {
		return problem.Invalid("BAD_STATE", "%s is state %q, which is listed before", at, key)
	}
	if len(name) > MaxStateName {
		return problem.Invalid("BAD_STATE", "%s's name is %d bytes; a state's name is at most %d bytes of UTF-8", at, len(name), MaxStateName)
	}
	if v.named[name] {
		return problem.Invalid("BAD_STATE", "%s is named %q, as a state listed before is; names are unique within a version", at, name)
	}
	return nil
}

// stateKey is a state's key: its ref, which is not empty and does not read
// as an id (BAD_REF), or its id, which is a UUID (BAD_ID) and goes in
// carried.
//
// Its conditions are ifs, not a tagless switch's cases: coverage counts no
// case expression, so the mutation tests could not tell that they ran.
func stateKey(at string, st stateRequest, carried map[string]pgtype.UUID) (string, error) {
	if st.Ref != nil && st.ID != nil {
		return "", problem.Invalid("BAD_STATE", "%s has a ref and an id; a new state has a ref, a carried-over one its id", at)
	}
	if st.ID != nil {
		u, err := request.ID(at+".id", *st.ID)
		if err != nil {
			return "", err
		}
		carried[u.String()] = u
		return u.String(), nil
	}
	if st.Ref == nil || *st.Ref == "" {
		return "", request.Missing(at + ".ref")
	}
	return *st.Ref, ref(at+".ref", *st.Ref)
}

// ref checks a ref: one that reads as a UUID would be taken for an id
// (BAD_REF).
func ref(at, r string) error {
	if _, ok := id.Parse(r); ok {
		return problem.Invalid("BAD_REF", "%s is %q, which reads as an id; a ref must not be a UUID", at, r)
	}
	return nil
}

// stateOf is the key of the state s names, which must be one of v's states
// (UNKNOWN_STATE).
func stateOf(v version, at, s string) (string, error) {
	if u, ok := id.Parse(s); ok {
		s = u.String()
	}
	if !v.states[s] {
		return "", problem.Invalid("UNKNOWN_STATE", "%s is %q, which is not a state of the version", at, s)
	}
	return s, nil
}

func initialState(v version, initial *string) (string, error) {
	if initial == nil {
		return "", request.Missing("initial_state")
	}
	return stateOf(v, "initial_state", *initial)
}

// readTransitions reads the transitions: each [from, to] (BAD_TRANSITION),
// none twice.
func readTransitions(v version, transitions [][]string) ([][2]string, error) {
	out := make([][2]string, 0, len(transitions))
	seen := map[[2]string]bool{}
	for i, t := range transitions {
		at := fmt.Sprintf("transitions[%d]", i)
		if len(t) != 2 {
			return nil, problem.Invalid("BAD_TRANSITION", "%s has %d states; a transition is [from, to]", at, len(t))
		}
		from, err := stateOf(v, at+"[0]", t[0])
		if err != nil {
			return nil, err
		}
		to, err := stateOf(v, at+"[1]", t[1])
		if err != nil {
			return nil, err
		}
		if seen[[2]string{from, to}] {
			return nil, problem.Invalid("BAD_TRANSITION", "%s is listed before", at)
		}
		out, seen[[2]string{from, to}] = append(out, [2]string{from, to}), true
	}
	return out, nil
}

// readConditions reads the conditions, none twice (BAD_CONDITION).
func readConditions(v version, conditions []conditionRequest) ([]condition, error) {
	out := make([]condition, 0, len(conditions))
	seen := map[condition]bool{}
	for i, c := range conditions {
		at := fmt.Sprintf("conditions[%d]", i)
		read, err := readCondition(v, at, c)
		if err != nil {
			return nil, err
		}
		if seen[read] {
			return nil, problem.Invalid("BAD_CONDITION", "%s is listed before", at)
		}
		out, seen[read] = append(out, read), true
	}
	return out, nil
}

// readCondition reads a condition: a state and a relation, dependency or
// child (BAD_RELATION).
func readCondition(v version, at string, c conditionRequest) (condition, error) {
	if c.State == nil {
		return condition{}, request.Missing(at + ".state")
	}
	if c.Relation == nil {
		return condition{}, request.Missing(at + ".relation")
	}
	if *c.Relation != "dependency" && *c.Relation != "child" {
		return condition{}, problem.Invalid("BAD_RELATION", "%s.relation is %q; a relation is dependency or child", at, *c.Relation)
	}
	state, err := stateOf(v, at+".state", *c.State)
	return condition{state, *c.Relation}, err
}

// readStateLists reads the blocked, finished and WIP states.
func readStateLists(v version, req versionRequest) (blocked, finished, wip []string, err error) {
	blocked, err = stateList(v, "blocked_states", req.BlockedStates)
	if err == nil {
		finished, err = stateList(v, "finished_states", req.FinishedStates)
	}
	if err == nil {
		wip, err = stateList(v, "wip_states", req.WIPStates)
	}
	return blocked, finished, wip, err
}

// stateList reads a list of states, none twice (BAD_STATE).
func stateList(v version, name string, list []string) ([]string, error) {
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	for i, s := range list {
		at := fmt.Sprintf("%s[%d]", name, i)
		state, err := stateOf(v, at, s)
		if err != nil {
			return nil, err
		}
		if seen[state] {
			return nil, problem.Invalid("BAD_STATE", "%s is %q, which is listed before", at, state)
		}
		out, seen[state] = append(out, state), true
	}
	return out, nil
}

// readMaxDepth reads the depth limit: none, or 1 to what the database's
// integer holds (BAD_MAX_DEPTH).
func readMaxDepth(depth *int64) (int32, error) {
	if depth == nil {
		return 0, nil
	}
	if *depth < 1 || *depth > math.MaxInt32 {
		return 0, problem.Invalid("BAD_MAX_DEPTH", "max_depth is %d; a depth limit is 1 to %d, or none", *depth, math.MaxInt32)
	}
	return int32(*depth), nil
}

// register is the call that registers v in workflow, with docs (check).
func (s *Server) register(workflow pgtype.UUID, v version, docs []request.Attached) func(context.Context, pgx.Tx) (int, any, error) {
	return func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		if err := s.checkRegistration(ctx, tx, workflow, v); err != nil {
			return 0, nil, err
		}
		ids, err := queries.NewIDs(ctx, tx, int32(len(v.refs)+1))
		if err != nil {
			return 0, nil, err
		}
		out := registered{ID: ids[0], States: map[string]pgtype.UUID{}}
		for i, ref := range v.refs {
			out.States[ref] = ids[i+1]
		}
		states := stateIDs(v, out.States)
		if err := insertVersion(ctx, tx, workflow, out.ID, v, states); err != nil {
			return 0, nil, err
		}
		out.Documents, err = insertDocuments(ctx, tx, docs, out.ID, linkVersion)
		return http.StatusCreated, out, err
	}
}

// checkRegistration checks what the request alone does not show: a 404
// (WORKFLOW_NOT_FOUND) when the workflow is not there, a 400
// (STATE_NOT_IN_WORKFLOW) for a carried-over state that is not a state of
// the workflow's versions, and then a 422 for R2 and R3.
func (s *Server) checkRegistration(ctx context.Context, tx pgx.Tx, workflow pgtype.UUID, v version) error {
	found, err := queries.WorkflowExists(ctx, tx, workflow)
	if err == nil && !found {
		err = problem.NotFound("WORKFLOW_NOT_FOUND", "workflow %s is not there", workflow.String())
	}
	if err == nil {
		err = carriedOver(ctx, tx, workflow, v)
	}
	if err == nil {
		err = s.checkRules(v)
	}
	return err
}

// carriedOver checks that v's carried-over states are states of the
// workflow's versions (STATE_NOT_IN_WORKFLOW).
func carriedOver(ctx context.Context, tx pgx.Tx, workflow pgtype.UUID, v version) error {
	var carried []pgtype.UUID
	for _, k := range v.keys {
		if u, ok := v.carried[k]; ok {
			carried = append(carried, u)
		}
	}
	found, err := queries.CarriedStates(ctx, tx, store.CarriedStatesParams{WorkflowID: workflow, States: carried})
	if err != nil {
		return err
	}
	for _, u := range carried {
		if !slices.Contains(found, u) {
			return problem.Invalid("STATE_NOT_IN_WORKFLOW", "state %s is not a state of workflow %s's versions", u.String(), workflow.String())
		}
	}
	return nil
}

// checkRules checks R2 and R3 (422); a violation names its state as the
// request writes it in states.
func (s *Server) checkRules(v version) error {
	found := s.checkVersion(v.registration())
	if len(found) == 0 {
		return nil
	}
	violations := make([]problem.Violation, len(found))
	for i, f := range found {
		violations[i] = problem.Violation{Rule: string(f.Rule), State: v.written[f.State]}
	}
	return problem.Rules(violations)
}

// stateIDs is the id of each of v's states by key: a carried-over state's
// own, a new state's in refs.
func stateIDs(v version, refs map[string]pgtype.UUID) map[string]pgtype.UUID {
	out := maps.Clone(refs)
	maps.Copy(out, v.carried)
	return out
}

// insertVersion writes the version's rows, its states by their ids.
func insertVersion(ctx context.Context, tx pgx.Tx, workflow, version pgtype.UUID, v version, states map[string]pgtype.UUID) error {
	of := func(keys []string) []pgtype.UUID {
		out := make([]pgtype.UUID, len(keys))
		for i, k := range keys {
			out[i] = states[k]
		}
		return out
	}
	var from, to, conditioned []string
	for _, t := range v.transitions {
		from, to = append(from, t[0]), append(to, t[1])
	}
	relations := make([]string, len(v.conditions))
	for i, c := range v.conditions {
		conditioned, relations[i] = append(conditioned, c.state), c.relation
	}
	steps := []func() error{
		func() error {
			return queries.InsertVersion(ctx, tx, store.InsertVersionParams{WorkflowID: workflow, ID: version, InitialState: states[v.initial]})
		},
		func() error {
			return queries.InsertVersionStates(ctx, tx, store.InsertVersionStatesParams{VersionID: version, States: of(v.keys), Names: v.names})
		},
		func() error {
			return queries.InsertTransitions(ctx, tx, store.InsertTransitionsParams{VersionID: version, FromStates: of(from), ToStates: of(to)})
		},
		func() error {
			return queries.InsertConditions(ctx, tx, store.InsertConditionsParams{VersionID: version, States: of(conditioned), Relations: relations})
		},
		func() error {
			return queries.InsertBlockedStates(ctx, tx, store.InsertBlockedStatesParams{VersionID: version, States: of(v.blocked)})
		},
		func() error {
			return queries.InsertFinishedStates(ctx, tx, store.InsertFinishedStatesParams{VersionID: version, States: of(v.finished)})
		},
		func() error {
			return queries.InsertWIPStates(ctx, tx, store.InsertWIPStatesParams{VersionID: version, States: of(v.wip)})
		},
	}
	if v.maxDepth > 0 {
		steps = append(steps, func() error {
			return queries.InsertDepthLimit(ctx, tx, store.InsertDepthLimitParams{VersionID: version, MaxDepth: v.maxDepth})
		})
	}
	if v.siblingOnly {
		steps = append(steps, func() error { return queries.InsertSiblingOnly(ctx, tx, version) })
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// attachVersionDocuments makes documents and attaches them to a version.
func (s *Server) attachVersionDocuments(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, func(ctx context.Context, raw []byte) (write, error) {
		workflow, err := request.ID("workflow", r.PathValue("workflow"))
		if err != nil {
			return write{}, err
		}
		version, err := request.ID("version", r.PathValue("version"))
		if err != nil {
			return write{}, err
		}
		var req documentsRequest
		content, err := request.Decode(raw, &req)
		if err == nil && len(req.Documents) == 0 {
			err = problem.Invalid("NO_DOCUMENTS", "documents must hold at least one document")
		}
		if err != nil {
			return write{}, err
		}
		docs, err := s.documents(ctx, req.Documents, "version")
		return write{name: "POST /workflows/" + workflow.String() + "/versions/" + version.String() + "/documents", content: content,
			body: versionDocuments(workflow, version, docs)}, err
	})
}

// versionDocuments is the call that attaches docs to a version of a
// workflow: a 404 when the workflow (WORKFLOW_NOT_FOUND) or the version
// (VERSION_NOT_FOUND) is not there.
func versionDocuments(workflow, version pgtype.UUID, docs []request.Attached) func(context.Context, pgx.Tx) (int, any, error) {
	return func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		found, err := queries.VersionExists(ctx, tx, store.VersionExistsParams{WorkflowID: workflow, VersionID: version})
		if err == nil && !found.Workflow {
			err = problem.NotFound("WORKFLOW_NOT_FOUND", "workflow %s is not there", workflow.String())
		}
		if err == nil && !found.Version {
			err = problem.NotFound("VERSION_NOT_FOUND", "version %s is not a version of workflow %s", version.String(), workflow.String())
		}
		if err != nil {
			return 0, nil, err
		}
		ids, err := insertDocuments(ctx, tx, docs, version, linkVersion)
		return http.StatusCreated, attached{ids}, err
	}
}

func linkVersion(ctx context.Context, tx pgx.Tx, record, document pgtype.UUID) error {
	return queries.InsertVersionDocument(ctx, tx, store.InsertVersionDocumentParams{VersionID: record, DocumentID: document})
}
