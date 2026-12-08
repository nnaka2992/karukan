package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/rules"
)

// vdef is a version's registration in short form: its states by name, each
// new one with its name as its ref, unless carried holds its id;
// transitions as "from>to" and conditions as "state|relation".
type vdef struct {
	states                 []string
	carried                map[string]string
	initial                string
	trans, conds           []string
	blocked, finished, wip []string
	maxDepth               int
	siblingOnly            bool
	documents              json.RawMessage
}

// key is the request's key of the state named n.
func (d vdef) key(n string) string {
	if id, ok := d.carried[n]; ok {
		return id
	}
	return n
}

func (d vdef) keys(names []string) []string {
	out := []string{}
	for _, n := range names {
		out = append(out, d.key(n))
	}
	return out
}

// body is the registration's request.
func (d vdef) body() string {
	var states []map[string]string
	for _, n := range d.states {
		if id, ok := d.carried[n]; ok {
			states = append(states, map[string]string{"id": id, "name": n})
		} else {
			states = append(states, map[string]string{"ref": n, "name": n})
		}
	}
	req := map[string]any{"states": states, "initial_state": d.key(d.initial), "transitions": d.transitions(),
		"blocked_states": d.keys(d.blocked), "finished_states": d.keys(d.finished), "wip_states": d.keys(d.wip),
		"sibling_only_dependencies": d.siblingOnly}
	var conds []map[string]string
	for _, c := range d.conds {
		state, rel, _ := strings.Cut(c, "|")
		conds = append(conds, map[string]string{"state": d.key(state), "relation": rel})
	}
	req["conditions"] = conds
	if d.maxDepth > 0 {
		req["max_depth"] = d.maxDepth
	}
	if d.documents != nil {
		req["documents"] = d.documents
	}
	b, _ := json.Marshal(req)
	return string(b)
}

func (d vdef) transitions() [][2]string {
	out := [][2]string{}
	for _, t := range d.trans {
		from, to, _ := strings.Cut(t, ">")
		out = append(out, [2]string{d.key(from), d.key(to)})
	}
	return out
}

// registration is what CheckVersion reads of d.
func (d vdef) registration() rules.Registration[string] {
	return rules.Registration[string]{States: d.keys(d.states), Transitions: d.transitions(), Blocked: d.keys(d.blocked), Finished: d.keys(d.finished)}
}

// stored is a version as the tables hold it, its states by name, each list
// sorted.
type stored struct {
	Initial                string
	States, Trans, Conds   []string
	Blocked, Finished, WIP []string
	MaxDepth               int
	SiblingOnly            bool
}

// want is what the tables should hold of d.
func (d vdef) want() stored {
	s := stored{Initial: d.initial, States: sorted(d.states), Trans: sorted(d.trans), Conds: sorted(d.conds),
		Blocked: sorted(d.blocked), Finished: sorted(d.finished), WIP: sorted(d.wip), MaxDepth: d.maxDepth, SiblingOnly: d.siblingOnly}
	return s
}

func sorted(s []string) []string {
	return slices.Sorted(slices.Values(append([]string{}, s...)))
}

// stored reads a version back from the tables.
func (e *env) stored(t tb, version string) stored {
	t.Helper()
	var s stored
	name := func(state string) string {
		return `(SELECT name FROM version_states n WHERE n.version_id = $1 AND n.state_id = ` + state + `)`
	}
	if err := e.admin.QueryRow(t.Context(), `SELECT `+name("v.initial_state")+`,
		array(SELECT name FROM version_states WHERE version_id = $1 ORDER BY 1),
		array(SELECT `+name("x.from_state")+` || '>' || `+name("x.to_state")+` FROM transitions x WHERE x.version_id = $1 ORDER BY 1),
		array(SELECT `+name("c.state_id")+` || '|' || c.relation FROM conditions c WHERE c.version_id = $1 ORDER BY 1),
		array(SELECT `+name("b.state_id")+` FROM blocked_states b WHERE b.version_id = $1 ORDER BY 1),
		array(SELECT `+name("f.state_id")+` FROM finished_states f WHERE f.version_id = $1 ORDER BY 1),
		array(SELECT `+name("w.state_id")+` FROM wip_states w WHERE w.version_id = $1 ORDER BY 1),
		coalesce((SELECT max_depth FROM version_depth_limits WHERE version_id = $1), 0),
		EXISTS (SELECT FROM version_sibling_only_dependencies WHERE version_id = $1)
		FROM versions v WHERE v.id = $1`, version).Scan(&s.Initial, &s.States, &s.Trans, &s.Conds, &s.Blocked, &s.Finished, &s.WIP,
		&s.MaxDepth, &s.SiblingOnly); err != nil {
		t.Fatalf("version %s: %v", version, err)
	}
	return s
}

// register posts d as a version of workflow.
func (e *env) register(t tb, workflow string, d vdef) result {
	t.Helper()
	return post(t, e.server, "/workflows/"+workflow+"/versions", newKey(), d.body())
}

// registered registers d, which must be accepted, and returns its answer.
func (e *env) registered(t *testing.T, workflow string, d vdef) map[string]any {
	t.Helper()
	return e.created(t, "/workflows/"+workflow+"/versions", d.body())
}

// stateIDs are the ids of a version's states by name.
func (e *env) stateIDs(t *testing.T, version string) map[string]string {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `SELECT name, state_id::text FROM version_states WHERE version_id = $1`, version)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for rows.Next() {
		var name, state string
		if err := rows.Scan(&name, &state); err != nil {
			t.Fatal(err)
		}
		out[name] = state
	}
	return out
}

var v1 = vdef{states: []string{"todo", "doing", "waiting", "done", "dropped"}, initial: "todo",
	trans:   []string{"todo>doing", "doing>waiting", "waiting>doing", "doing>done", "todo>dropped", "doing>dropped"},
	conds:   []string{"done|child", "doing|dependency", "dropped|child"},
	blocked: []string{"waiting"}, finished: []string{"done", "dropped"}, wip: []string{"doing", "waiting"}, maxDepth: 3}

func TestAVersionIsRegistered(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	schema := e.schema(t, "version", goal)
	d := v1
	d.documents = json.RawMessage(`[{"ref": "d1", "schema_id": "` + schema + `", "content": {"goal": "a"}}]`)
	got := e.registered(t, workflow, d)
	version := got["id"].(string)
	states := e.stateIDs(t, version)
	if want := map[string]any{"id": version, "states": anyMap(states), "documents": got["documents"]}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("answered %v, want %v", got, want)
	}
	if s := e.stored(t, version); fmt.Sprint(s) != fmt.Sprint(d.want()) {
		t.Fatalf("stored %+v, want %+v", s, d.want())
	}
	e.attachedTo(t, got, "version_documents", "version_id", version, `{"goal": "a"}`)
	// The next version carries four states over, one named anew and one in
	// capitals, and adds one; only the new one is answered.
	d2 := vdef{states: []string{"todo", "doing", "review", "finished", "dropped"}, initial: "todo",
		carried: map[string]string{"todo": states["todo"], "doing": strings.ToUpper(states["doing"]), "finished": states["done"], "dropped": states["dropped"]},
		trans:   []string{"todo>doing", "doing>review", "review>finished", "todo>dropped"}, finished: []string{"finished", "dropped"},
		siblingOnly: true}
	got = e.registered(t, workflow, d2)
	next := e.stateIDs(t, got["id"].(string))
	if len(got) != 2 || fmt.Sprint(got["states"]) != fmt.Sprint(map[string]any{"review": next["review"]}) ||
		next["finished"] != states["done"] || next["doing"] != states["doing"] || next["review"] == states["waiting"] {
		t.Fatalf("answered %v; states %v, before %v", got, next, states)
	}
	if s := e.stored(t, got["id"].(string)); fmt.Sprint(s) != fmt.Sprint(d2.want()) {
		t.Fatalf("stored %+v, want %+v", s, d2.want())
	}
	if got["id"].(string) <= version {
		t.Fatalf("version %s registered after %s", got["id"], version)
	}
	// The bounds of max_depth.
	for _, depth := range []int{1, 2147483647} {
		d := v1
		d.maxDepth = depth
		if s := e.stored(t, e.registered(t, workflow, d)["id"].(string)); s.MaxDepth != depth {
			t.Fatalf("max_depth %d stored as %d", depth, s.MaxDepth)
		}
	}
}

func anyMap(m map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// The same registration again with its key is answered as before and
// writes nothing; with other content, the key is refused.
func TestARegistrationIsIdempotent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	key := newKey()
	first := e.post(t, "/workflows/"+workflow+"/versions", key, v1.body())
	before := e.written(t)
	if again := e.post(t, "/workflows/"+workflow+"/versions", key, v1.body()); again != first || first.status != 201 {
		t.Fatalf("POST = %v, then %v", first, again)
	}
	other := v1
	other.maxDepth = 2
	e.post(t, "/workflows/"+workflow+"/versions", key, other.body()).refused(t, 422, "idempotency-key-reused", "")
	e.unchanged(t, before)
}

// A registration's shape is checked before the transaction (400); nothing
// is written.
func TestARegistrationsShapeIsChecked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	schema := e.schema(t, "task", goal)
	one := `"states": [{"ref": "a", "name": "A"}], "initial_state": "a"`
	before := e.written(t)
	for body, code := range map[string]string{
		`{"initial_state": "a"}`:                                                                                  "NO_STATES",
		`{"states": [], "initial_state": "a"}`:                                                                    "NO_STATES",
		`{"states": [{"ref": "a", "name": "A"}]}`:                                                                 "MISSING_FIELD",
		`{"states": [{"name": "A"}], "initial_state": "a"}`:                                                       "MISSING_FIELD",
		`{"states": [{"ref": "", "name": "A"}], "initial_state": "a"}`:                                            "MISSING_FIELD",
		`{"states": [{"ref": "a"}], "initial_state": "a"}`:                                                        "MISSING_FIELD",
		`{"states": [{"ref": "a", "name": ""}], "initial_state": "a"}`:                                            "MISSING_FIELD",
		`{"states": [{"ref": "a", "id": "` + newKey() + `", "name": "A"}], "initial_state": "a"}`:                 "BAD_STATE",
		`{"states": [{"id": "x", "name": "A"}], "initial_state": "x"}`:                                            "BAD_ID",
		`{"states": [{"ref": "` + newKey() + `", "name": "A"}], "initial_state": "a"}`:                            "BAD_REF",
		`{"states": [{"ref": "a", "name": "A"}, {"ref": "a", "name": "B"}], "initial_state": "a"}`:                "BAD_STATE",
		`{"states": [{"ref": "a", "name": "A"}, {"ref": "b", "name": "A"}], "initial_state": "a"}`:                "BAD_STATE",
		`{"states": [{"ref": "a", "name": "A"}], "initial_state": "b"}`:                                           "UNKNOWN_STATE",
		`{` + one + `, "transitions": [["a"]]}`:                                                                   "BAD_TRANSITION",
		`{` + one + `, "transitions": [["a", "a", "a"]]}`:                                                         "BAD_TRANSITION",
		`{` + one + `, "transitions": [["a", "b"]]}`:                                                              "UNKNOWN_STATE",
		`{` + one + `, "transitions": [["b", "a"]]}`:                                                              "UNKNOWN_STATE",
		`{` + one + `, "transitions": [["a", "a"], ["a", "a"]]}`:                                                  "BAD_TRANSITION",
		`{` + one + `, "conditions": [{"relation": "child"}]}`:                                                    "MISSING_FIELD",
		`{` + one + `, "conditions": [{"state": "a"}]}`:                                                           "MISSING_FIELD",
		`{` + one + `, "conditions": [{"state": "a", "relation": "parent"}]}`:                                     "BAD_RELATION",
		`{` + one + `, "conditions": [{"state": "b", "relation": "child"}]}`:                                      "UNKNOWN_STATE",
		`{` + one + `, "conditions": [{"state": "a", "relation": "child"}, {"state": "a", "relation": "child"}]}`: "BAD_CONDITION",
		`{` + one + `, "blocked_states": ["b"]}`:                                                                  "UNKNOWN_STATE",
		`{` + one + `, "blocked_states": ["a", "a"]}`:                                                             "BAD_STATE",
		`{` + one + `, "finished_states": ["a", "b"]}`:                                                            "UNKNOWN_STATE",
		`{` + one + `, "finished_states": ["a", "a"]}`:                                                            "BAD_STATE",
		`{` + one + `, "wip_states": ["b"]}`:                                                                      "UNKNOWN_STATE",
		`{` + one + `, "wip_states": ["a", "a"]}`:                                                                 "BAD_STATE",
		`{` + one + `, "max_depth": 0}`:                                                                           "BAD_MAX_DEPTH",
		`{` + one + `, "max_depth": 2147483648}`:                                                                  "BAD_MAX_DEPTH",
		`{` + one + `, "max_depth": 1.5}`:                                                                         "BAD_JSON",
		`{` + one + `, "Transitions": []}`:                                                                        "BAD_JSON",
		`{` + one + `, "documents": [{"ref": "d1", "schema_id": "` + schema + `", "content": {"goal": "a"}}]}`:    "DOCUMENT_TARGET_MISMATCH",
	} {
		e.post(t, "/workflows/"+workflow+"/versions", newKey(), body).refused(t, 400, "invalid-request", code)
	}
	e.post(t, "/workflows/w/versions", newKey(), `{`+one+`}`).refused(t, 400, "invalid-request", "BAD_ID")
	e.unchanged(t, before)
}

// What the request alone does not show is found after the key: the
// workflow (404) and the carried-over states (400), before R2 and R3.
func TestARegistrationIsCheckedAgainstTheWorkflow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	other := e.created(t, "/workflows", `{}`)["id"].(string)
	states := e.stateIDs(t, e.registered(t, other, v1)["id"].(string))
	before := e.written(t)
	e.register(t, newKey(), v1).refused(t, 404, "not-found", "WORKFLOW_NOT_FOUND")
	stuck := vdef{states: []string{"a", "b"}, initial: "a", carried: map[string]string{"b": states["doing"]}}
	e.register(t, workflow, stuck).refused(t, 400, "invalid-request", "STATE_NOT_IN_WORKFLOW")
	stuck.carried["b"] = newKey()
	e.register(t, workflow, stuck).refused(t, 400, "invalid-request", "STATE_NOT_IN_WORKFLOW")
	e.unchanged(t, before)
	// A state of the workflow's earlier version is carried over.
	stuck.carried["b"], stuck.trans, stuck.finished = states["done"], []string{"a>b"}, []string{"b"}
	e.registered(t, other, stuck)
}

// answer is the verdict of a registration: its status, and for a 422 each
// violation as rule:state.
func answer(t tb, r result) string {
	t.Helper()
	if r.status != 422 {
		return fmt.Sprint(r.status)
	}
	var body struct {
		Type       string `json:"type"`
		Violations []struct {
			Rule  string `json:"rule"`
			State string `json:"state"`
		} `json:"violations"`
	}
	if err := json.Unmarshal([]byte(r.body), &body); err != nil || body.Type != "/problems/rule-violation" {
		t.Fatalf("%s: %v", r.body, err)
	}
	out := "422"
	for _, v := range body.Violations {
		out += " " + v.Rule + ":" + v.State
	}
	return out
}

// registrationAnswers runs the prototype's known answers about R2 and R3
// (exp.go's trap, agenda.go's R3 rows) and returns the rows that do not
// answer as known. A refused registration writes nothing.
func registrationAnswers(t *testing.T, e *env) []string {
	t.Helper()
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	var failed []string
	for _, c := range []struct {
		label, want string
		d           vdef
	}{
		{"a blocked state without a way out", "422 R2:st R3:st",
			vdef{states: []string{"a", "st"}, initial: "a", trans: []string{"a>st"}, blocked: []string{"st"}, finished: []string{"a"}}},
		{"a loop without a way to a finished state", "422 R3:b R3:c",
			vdef{states: []string{"a", "b", "c", "d"}, initial: "a", trans: []string{"a>b", "b>c", "c>b", "a>d"}, finished: []string{"d"}}},
		{"no finished state at all", "422 R3:x R3:y", vdef{states: []string{"x", "y"}, initial: "x", trans: []string{"x>y"}}},
		{"a finished state with a way out", "201",
			vdef{states: []string{"x", "y"}, initial: "x", trans: []string{"x>y", "y>x"}, finished: []string{"y"}}},
	} {
		before := e.written(t)
		got := answer(t, e.register(t, workflow, c.d))
		if got != c.want || (got != "201" && !maps.Equal(before, e.written(t))) {
			failed = append(failed, c.label+": "+got)
		}
	}
	var unreachable int
	if err := e.admin.QueryRow(t.Context(), `SELECT count(*) FROM unreachable_states()`).Scan(&unreachable); err != nil {
		t.Fatal(err)
	}
	if unreachable != 0 {
		failed = append(failed, fmt.Sprintf("the oracle: %d states of registered versions reach no finished state", unreachable))
	}
	return failed
}

func newOracleEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	dbtest.Oracle(t, e.admin.Config().ConnString())
	return e
}

func TestR2AndR3KnownAnswers(t *testing.T) {
	t.Parallel()
	if failed := registrationAnswers(t, newOracleEnv(t)); len(failed) > 0 {
		t.Fatalf("failed: %v", failed)
	}
}

// The control: without R3, the rows about R3 fail, the oracle's included.
func TestWithoutR3TheKnownAnswersFail(t *testing.T) {
	t.Parallel()
	e := newOracleEnv(t)
	e.server.checkVersion = func(r rules.Registration[string]) []rules.StateViolation[string] {
		return slices.DeleteFunc(rules.CheckVersion(r), func(v rules.StateViolation[string]) bool { return v.Rule == rules.R3 })
	}
	failed := registrationAnswers(t, e)
	if want := []string{"a blocked state without a way out: 422 R2:st", "a loop without a way to a finished state: 201",
		"no finished state at all: 201", "the oracle: 4 states of registered versions reach no finished state"}; !slices.Equal(failed, want) {
		t.Fatalf("failed: %q, want %q", failed, want)
	}
}

// The property: a registration is refused with exactly CheckVersion's
// violations and writes nothing, or is stored as it was sent, and then
// every state of it reaches a finished state (the oracle).
func TestCheckVersionsVerdictIsWhatIsStored(t *testing.T) {
	t.Parallel()
	e := newOracleEnv(t)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	base := e.stateIDs(t, e.registered(t, workflow, vdef{states: []string{"a", "b", "c"}, initial: "a",
		trans: []string{"a>b", "b>c"}, finished: []string{"c"}})["id"].(string))
	accepted, refused := 0, 0
	rapid.Check(t, func(rt *rapid.T) {
		if e.judgeRegistration(rt, workflow, drawVersion(rt, base)) {
			accepted++
		} else {
			refused++
		}
	})
	t.Logf("accepted %d, refused %d", accepted, refused)
	if accepted == 0 || refused == 0 {
		t.Fatalf("accepted %d, refused %d", accepted, refused)
	}
}

// judgeRegistration registers d and checks the answer against
// CheckVersion's verdict; it reports whether d was accepted.
func (e *env) judgeRegistration(t *rapid.T, workflow string, d vdef) bool {
	before := e.written(t)
	r := e.register(t, workflow, d)
	want := "201"
	if found := rules.CheckVersion(d.registration()); len(found) > 0 {
		want = "422"
		for _, f := range found {
			want += " " + string(f.Rule) + ":" + f.State
		}
	}
	if got := answer(t, r); got != want {
		t.Fatalf("%s: %s, want %s", d.body(), r.body, want)
	}
	if r.status != 201 {
		if after := e.written(t); !maps.Equal(before, after) {
			t.Fatalf("a refused registration wrote %v, before %v", after, before)
		}
		return false
	}
	e.checkStored(t, r, d)
	return true
}

// checkStored checks that the version r answered is d, and that the oracle
// finds every state of it reaching a finished state.
func (e *env) checkStored(t *rapid.T, r result, d vdef) {
	var got registered
	if err := json.Unmarshal([]byte(r.body), &got); err != nil {
		t.Fatal(err)
	}
	version := got.ID.String()
	if s := e.stored(t, version); fmt.Sprint(s) != fmt.Sprint(d.want()) {
		t.Fatalf("stored %+v, want %+v", s, d.want())
	}
	var refs []string
	for _, n := range d.states {
		if _, ok := d.carried[n]; !ok {
			refs = append(refs, n)
		}
	}
	if !slices.Equal(slices.Sorted(maps.Keys(got.States)), sorted(refs)) {
		t.Fatalf("answered states %v, want the refs %v", got.States, refs)
	}
	var unreachable int
	if err := e.admin.QueryRow(t.Context(), `SELECT count(*) FROM unreachable_states() WHERE version_id = $1`, version).Scan(&unreachable); err != nil || unreachable != 0 {
		t.Fatalf("the oracle finds %d unreachable states, %v", unreachable, err)
	}
}

// drawVersion draws a registration of up to five states, some carried over
// from base (by id), with any transitions, conditions, blocked, finished and
// WIP states.
func drawVersion(t *rapid.T, base map[string]string) vdef {
	names := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"a", "b", "c", "p", "q", "r"}), 1, 5, rapid.ID).Draw(t, "states")
	d := vdef{states: names, carried: map[string]string{}, initial: rapid.SampledFrom(names).Draw(t, "initial")}
	for _, n := range names {
		if base[n] != "" && rapid.Bool().Draw(t, "carried "+n) {
			d.carried[n] = base[n]
		}
	}
	var pairs, conds []string
	for _, from := range names {
		for _, to := range names {
			pairs = append(pairs, from+">"+to)
		}
		conds = append(conds, from+"|dependency", from+"|child")
	}
	subset := func(label string, of []string) []string {
		return rapid.SliceOfDistinct(rapid.SampledFrom(of), rapid.ID).Draw(t, label)
	}
	d.trans, d.conds = subset("transitions", pairs), subset("conditions", conds)
	d.blocked, d.finished, d.wip = subset("blocked", names), subset("finished", names), subset("wip", names)
	d.maxDepth = rapid.IntRange(0, 3).Draw(t, "max depth")
	d.siblingOnly = rapid.Bool().Draw(t, "sibling only")
	return d
}

// A registered version's id in another case names the same version; the
// ids of the states it answers are uuidv7s.
func TestTheAnsweredIDsAreUUIDv7s(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	got := e.registered(t, strings.ToUpper(workflow), v1)
	ids := []string{got["id"].(string)}
	for _, s := range got["states"].(map[string]any) {
		ids = append(ids, s.(string))
	}
	for _, s := range ids {
		if u, ok := id.Parse(s); !ok || !id.IsV7(u) || u.String() != s {
			t.Fatalf("id %q", s)
		}
	}
}

// Documents are attached to a version of a workflow.
func TestDocumentsAreAttachedToAVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	schema := e.schema(t, "version", goal)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	version := e.registered(t, workflow, v1)["id"].(string)
	path := "/workflows/" + workflow + "/versions/" + version + "/documents"
	got := e.created(t, path, documents(schema, `{"goal": "a"}`, `{"goal": "b"}`))
	if len(got) != 1 {
		t.Fatalf("answered %v", got)
	}
	e.attachedTo(t, got, "version_documents", "version_id", version, `{"goal": "a"}`, `{"goal": "b"}`)
	other := e.created(t, "/workflows", `{}`)["id"].(string)
	workflowSchema := e.schema(t, "workflow", goal)
	before := e.written(t)
	body := documents(schema, `{"goal": "a"}`)
	e.post(t, "/workflows/"+other+"/versions/"+version+"/documents", newKey(), body).refused(t, 404, "not-found", "VERSION_NOT_FOUND")
	e.post(t, "/workflows/"+newKey()+"/versions/"+version+"/documents", newKey(), body).refused(t, 404, "not-found", "WORKFLOW_NOT_FOUND")
	e.post(t, "/workflows/w/versions/"+version+"/documents", newKey(), body).refused(t, 400, "invalid-request", "BAD_ID")
	e.post(t, "/workflows/"+workflow+"/versions/v/documents", newKey(), body).refused(t, 400, "invalid-request", "BAD_ID")
	e.post(t, path, newKey(), `{}`).refused(t, 400, "invalid-request", "NO_DOCUMENTS")
	e.post(t, path, newKey(), `[]`).refused(t, 400, "invalid-request", "BAD_JSON")
	e.post(t, path, newKey(), documents(workflowSchema, `{"goal": "a"}`)).refused(t, 400, "invalid-request", "DOCUMENT_TARGET_MISMATCH")
	e.unchanged(t, before)
}

// A version's size is bounded before the transaction: 256 states, 4096
// transitions, and a state's name of 1000 bytes of UTF-8.
func TestAVersionsSizeIsBounded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	chain := func(n int) vdef {
		d := vdef{initial: "s0"}
		for i := range n {
			d.states = append(d.states, fmt.Sprintf("s%d", i))
			if i > 0 {
				d.trans = append(d.trans, fmt.Sprintf("s%d>s%d", i-1, i))
			}
		}
		d.finished = []string{d.states[n-1]}
		return d
	}
	e.registered(t, workflow, chain(MaxStates))
	e.register(t, workflow, chain(MaxStates+1)).refused(t, 400, "invalid-request", "TOO_MANY_STATES")
	all := chain(64)
	all.trans = nil
	for _, from := range all.states {
		for _, to := range all.states {
			all.trans = append(all.trans, from+">"+to)
		}
	}
	e.registered(t, workflow, all)
	before := e.written(t)
	all.trans = append(all.trans, "s0>s1")
	e.register(t, workflow, all).refused(t, 400, "invalid-request", "TOO_MANY_TRANSITIONS")
	for _, name := range []string{strings.Repeat("a", MaxStateName+1), strings.Repeat("é", MaxStateName/2+1)} {
		long := vdef{states: []string{"a", name}, initial: "a", trans: []string{"a>" + name}, finished: []string{name}}
		e.register(t, workflow, long).refused(t, 400, "invalid-request", "BAD_STATE")
	}
	e.unchanged(t, before)
	fits := vdef{states: []string{"a", strings.Repeat("é", MaxStateName/2)}, initial: "a"}
	fits.finished = fits.states
	e.registered(t, workflow, fits)
}

// An R2 or R3 violation names its state as the request writes it: a
// carried-over state's id in the case the client sent.
func TestAViolationNamesTheStateAsWritten(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	done := strings.ToUpper(e.stateIDs(t, e.registered(t, workflow, v1)["id"].(string))["done"])
	d := vdef{states: []string{"a", "done"}, carried: map[string]string{"done": done}, initial: "a", trans: []string{"a>done"}}
	if got := answer(t, e.register(t, workflow, d)); got != "422 R3:a R3:"+done {
		t.Fatalf("answered %s", got)
	}
}
