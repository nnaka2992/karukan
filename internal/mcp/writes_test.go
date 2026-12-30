package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// newKey is a new idempotency key.
func newKey() string { return missing() }

// writeSession calls the write tools of a session, each call's arguments first
// checked against the tool's input schema, as a client may check them.
type writeSession struct {
	cs     *sdk.ClientSession
	inputs map[string]*jsonschema.Resolved
}

func newWriteSession(t *testing.T, cs *sdk.ClientSession) writeSession {
	t.Helper()
	inputs := map[string]*jsonschema.Resolved{}
	for name, tool := range listTools(t, cs) {
		inputs[name] = resolvedSchema(t, tool.InputSchema)
	}
	return writeSession{cs, inputs}
}

// write calls the tool name with args, valid against its input schema, and
// a new key; the call must succeed.
func (w writeSession) write(t *testing.T, name string, a args) map[string]any {
	t.Helper()
	a = asJSON(t, a).(map[string]any)
	a[keyArgument] = newKey()
	if err := w.inputs[name].Validate(a); err != nil {
		t.Fatalf("%s %v: not valid against its input schema: %v", name, a, err)
	}
	return call[map[string]any](t, w.cs, name, a)
}

// Each write tool writes through the API, for a client of 2026-07-28 and
// for one of 2025-11-25: its result is the API's answer, and the reads see
// what it wrote.
func TestTheWriteTools(t *testing.T) {
	t.Parallel()
	for _, opts := range []*sdk.ClientSessionOptions{nil, {ProtocolVersion: "2025-11-25"}} {
		e := newEnv(t)
		o := newOffice(t, e)
		cs := e.session(t, fullPath, opts)
		w := newWriteSession(t, cs)
		writeDefinitions(t, o, w)
		writeProjects(t, o, w)
	}
}

func writeDefinitions(t *testing.T, o *office, w writeSession) {
	t.Helper()
	schema := w.write(t, "register_content_schema", args{"target": "task", "schema": args{"type": "object", "required": []string{"title"}}})
	if got := call[contentSchema](t, w.cs, "get_content_schema", args{"schema_id": schema["id"]}); got.Target != "task" || len(schema) != 1 {
		t.Fatalf("%v: %+v", schema, got)
	}
	created := w.write(t, "create_workflow", args{"documents": []any{o.doc("about", "workflow", args{"n": 1})}})
	got := call[workflow](t, w.cs, "get_workflow", args{"workflow_id": created["id"]})
	if about := created["documents"].(map[string]any)["about"]; !slices.Equal(got.Documents, []string{about.(string)}) || got.Version != nil {
		t.Fatalf("%v: %+v", created, got)
	}
	version := w.write(t, "register_workflow_version", args{
		"workflow_id":   o.w,
		"states":        []any{args{"id": o.todo, "name": "todo"}, args{"id": o.doing, "name": "doing"}, args{"id": o.done, "name": "done"}, state0("review")},
		"initial_state": o.todo, "transitions": [][2]string{{o.todo, o.doing}, {o.doing, "review"}, {"review", o.done}},
		"finished_states": []string{o.done}, "wip_states": []string{o.doing, "review"},
	})
	review := version["states"].(map[string]any)["review"].(string)
	v := call[workflow](t, w.cs, "get_workflow", args{"workflow_id": o.w}).Version
	if v.ID != version["id"] || !slices.Contains(v.States, state{review, "review"}) || len(v.Transitions) != 3 {
		t.Fatalf("%v: %+v", version, v)
	}
	onWorkflow := w.write(t, "attach_workflow_documents", args{"workflow_id": o.w, "documents": []any{o.doc("more", "workflow", args{})}})
	onVersion := w.write(t, "attach_workflow_documents", args{"workflow_id": o.w, "version_id": o.v1, "documents": []any{o.doc("v", "version", args{})}})
	got = call[workflow](t, w.cs, "get_workflow", args{"workflow_id": o.w, "version_id": o.v1})
	more, vd := onWorkflow["documents"].(map[string]any)["more"].(string), onVersion["documents"].(map[string]any)["v"].(string)
	if !slices.Equal(got.Documents, []string{o.dw, more}) || !slices.Equal(got.Version.Documents, []string{vd}) {
		t.Fatalf("%v %v: %+v", onWorkflow, onVersion, got)
	}
}

func writeProjects(t *testing.T, o *office, w writeSession) {
	t.Helper()
	p := w.write(t, "create_project", args{})["id"].(string)
	if got := call[project](t, w.cs, "get_project", args{"project_id": p}); len(got.Documents) != 0 || got.WIP.Limit != nil {
		t.Fatalf("%+v", got)
	}
	changed := w.write(t, "apply_changes", args{
		"project_id": p,
		"documents":  []any{o.doc("t", "task", args{"title": "write"})},
		"operations": []any{
			args{"op": "create_task", "ref": "a", "version": o.v1, "documents": []string{"t"}},
			args{"op": "create_task", "ref": "b", "version": o.v1},
			args{"op": "add_dependency", "task": "b", "depends_on": "a"},
			args{"op": "transition", "task": "a", "to_state": o.doing},
		},
	})
	results := changed["results"].([]any)
	a := results[0].(map[string]any)["task"].(string)
	if got := call[task](t, w.cs, "get_task", args{"project_id": p, "task_id": a}); got.State != (state{o.doing, "doing"}) || len(got.Dependents) != 1 ||
		len(results) != 4 || len(got.Documents) != 1 {
		t.Fatalf("%v: %+v", changed, got)
	}
	if limit := w.write(t, "set_wip_limit", args{"project_id": p, "max_wip": 3}); len(limit) != 1 {
		t.Fatalf("%v", limit)
	}
	if got := call[project](t, w.cs, "get_project", args{"project_id": p}); got.WIP.Count != 1 || got.WIP.Limit == nil || *got.WIP.Limit != 3 {
		t.Fatalf("%+v", got.WIP)
	}
	w.write(t, "set_wip_limit", args{"max_wip": 0})
	writeArchives(t, w, p)
}

// writeArchives archives and unarchives project p, one of whose tasks is WIP,
// as one of another project is.
func writeArchives(t *testing.T, w writeSession, p string) {
	t.Helper()
	for _, c := range []struct {
		tool              string
		archived          bool
		inProject, global int64
	}{{"archive_project", true, 0, 1}, {"unarchive_project", false, 1, 2}} {
		made := w.write(t, c.tool, args{"project_id": p})
		if got := call[project](t, w.cs, "get_project", args{"project_id": p}); len(made) != 1 || got.Archived != c.archived || got.WIP.Count != c.inProject {
			t.Fatalf("%s: %v: %+v", c.tool, made, got)
		}
		if got := call[map[string]any](t, w.cs, "get_global_wip", args{}); !jsonEqual(got, args{"count": c.global, "limit": 0}) {
			t.Fatalf("%s: %v", c.tool, got)
		}
	}
}

// A write sent again with its key and the same arguments is answered as
// it was the first time, and writes nothing more; from a client of either
// protocol.
func TestAWriteIsReplayed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs, legacy := e.session(t, fullPath, nil), e.session(t, fullPath, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	created := args{keyArgument: newKey(), "project_id": o.p, "operations": []any{
		args{"op": "create_task", "ref": "x", "version": o.v1}, args{"op": "create_task", "ref": "y", "version": o.v2},
	}}
	first := callText(t, cs, "apply_changes", created)
	for _, session := range []*sdk.ClientSession{cs, legacy} {
		if again := callText(t, session, "apply_changes", created); again != first {
			t.Fatalf("%s, then %s", first, again)
		}
	}
	if got := call[tasks](t, cs, "search", args{"kind": "tasks", "project_id": o.p}); len(got.Tasks) != 7 {
		t.Fatalf("%d tasks", len(got.Tasks))
	}
	project := args{keyArgument: newKey(), "documents": nil}
	if a, b := callText(t, cs, "create_project", project), callText(t, legacy, "create_project", project); a != b {
		t.Fatalf("%s, then %s", a, b)
	}
}

// callText calls the tool name with args, which must succeed, and returns
// its text.
func callText(t *testing.T, cs *sdk.ClientSession, name string, a any) string {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: a})
	if err != nil || res.IsError {
		t.Fatalf("%s %v: %v %v", name, a, err, res)
	}
	return text(t, res)
}

// The text of a reused key's error: the problem's title and detail.
const keyReused = "The idempotency key was used with other content: a request with this idempotency key and other content was answered before"

// A key sent again with other arguments, or to the other route of a tool,
// is refused, and nothing is written.
func TestAReusedKeyIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, fullPath, nil)
	key := newKey()
	call[map[string]any](t, cs, "create_project", args{keyArgument: key})
	refused(t, cs, "create_project", args{keyArgument: key, "documents": []any{o.doc("d", "project", args{})}}, keyReused)
	key = newKey()
	call[map[string]any](t, cs, "set_wip_limit", args{keyArgument: key, "project_id": o.p, "max_wip": 1})
	refused(t, cs, "set_wip_limit", args{keyArgument: key, "max_wip": 1}, keyReused)
	if got := call[map[string]any](t, cs, "get_global_wip", args{}); !jsonEqual(got, args{"count": 1, "limit": nil}) {
		t.Fatalf("%v", got)
	}
}

// post sends body to the API's path with a new key, and returns the
// answer's status and body.
func (e *env) postAPI(t *testing.T, path, body string) (int, []byte) {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Idempotency-Key", newKey())
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	return w.Code, w.Body.Bytes()
}

// A batch that breaks more rules than an error lists: the error gives the
// problem's detail, then the first violations, as the API gives them, one
// a line, then how many more there are.
func TestManyViolations(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, fullPath, nil)
	// v1 has no transition from todo to done (W2).
	var operations []string
	for i := range 25 {
		ref := "t" + strconv.Itoa(i)
		operations = append(operations, `{"op": "create_task", "ref": "`+ref+`", "version": "`+o.v1+`"}`,
			`{"op": "transition", "task": "`+ref+`", "to_state": "`+o.done+`"}`)
	}
	batch := `[` + strings.Join(operations, ", ") + `]`
	status, answer := e.postAPI(t, "/projects/"+o.p+"/changes", `{"operations": `+batch+`}`)
	var p struct {
		Detail     string
		Violations []json.RawMessage
	}
	if err := json.Unmarshal(answer, &p); err != nil || status != http.StatusUnprocessableEntity || len(p.Violations) != 25 {
		t.Fatalf("%d %s", status, answer)
	}
	want := []string{"25 violations of the rules"}
	for i, v := range p.Violations[:maxViolations] {
		if !bytes.Contains(v, []byte(`"rule":"W2","op":`+strconv.Itoa(2*i+1)+`,`)) {
			t.Fatalf("violation %d: %s", i, v)
		}
		want = append(want, string(v))
	}
	want = append(want, "... and 5 more violations")
	refused(t, cs, "apply_changes", json.RawMessage(`{"idempotency_key": "`+newKey()+`", "project_id": "`+o.p+`", "operations": `+batch+`}`),
		strings.Join(want, "\n"))
	if got := call[tasks](t, cs, "search", args{"kind": "tasks", "project_id": o.p}); len(got.Tasks) != 5 {
		t.Fatalf("%d tasks", len(got.Tasks))
	}
	// A registration that breaks a rule (R3: no finished state can be
	// reached from doing) lists it the same way.
	refused(t, cs, "register_workflow_version", args{keyArgument: newKey(), "workflow_id": o.w, "states": []any{state0("todo"), state0("doing"), state0("done")},
		"initial_state": "todo", "transitions": [][2]string{{"todo", "done"}}, "finished_states": []string{"done"}},
		"1 violation of the rules\n{\"rule\":\"R3\",\"state\":\"doing\"}")
}

// exactSchema is a content schema whose numbers a float64 does not keep:
// past 2^53, with a fraction of zero, and with 34 digits.
const exactSchema = `{"type": "number", "maximum": 9007199254740993, "multipleOf": 1.0, "exclusiveMinimum": 0.1000000000000000055511151231257827}`

// A document and a content schema written through a tool read back through
// the API byte for byte as the same written to the API: no number goes
// through a float64.
func TestWriteJSONIsExact(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	document := `{"ref": "x", "schema_id": "` + o.schema["project"] + `", "content": ` + exactNumbers + `}`
	for _, c := range []struct {
		tool, path, arguments, read, member string
	}{
		{"create_project", "/projects", `{"documents": [` + document + `]}`, "/documents/", "content"},
		{"register_content_schema", "/content-schemas", `{"target": "task", "schema": ` + exactSchema + `}`, "/content-schemas/", "schema"},
	} {
		status, answer := e.postAPI(t, c.path, c.arguments)
		if status != http.StatusCreated {
			t.Fatalf("%d %s", status, answer)
		}
		written, _ := e.callRaw(t, c.tool, `{"idempotency_key": "`+newKey()+`", `+c.arguments[1:])
		want, got := e.read(t, c.read, answer, c.member), e.read(t, c.read, written, c.member)
		if !bytes.Equal(got, want) || !bytes.Contains(got, []byte("9007199254740993")) || !bytes.Contains(got, []byte("1.0")) ||
			!bytes.Contains(got, []byte("0.1000000000000000055511151231257827")) {
			t.Fatalf("%s wrote\n%s\nthe API\n%s", c.tool, got, want)
		}
	}
}

// A write's result is the API's answer, byte for byte: the same request
// sent to the API with the same key gets the answer the API stored, and
// the tool's text is it. Its structured content is the same JSON.
func TestAWritesResultIsTheAPIsAnswer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	key := newKey()
	body := `{"documents": [{"ref": "<a&b>", "schema_id": "` + o.schema["project"] + `", "content": ` + exactNumbers + `}]}`
	structured, text := e.callRaw(t, "create_project", `{"idempotency_key": "`+key+`", `+body[1:])
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/projects", strings.NewReader(body))
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	var compact bytes.Buffer
	if err := json.Compact(&compact, structured); err != nil || w.Code != http.StatusCreated || text != w.Body.String() || compact.String() != text ||
		!strings.Contains(text, "{\"\\u003ca\\u0026b\\u003e\":") {
		t.Fatalf("the tool gave\n%s\n%s\nthe API %d\n%s", structured, text, w.Code, w.Body)
	}
}

// nonCanonical is an answer as no encoding/json would write it: with space,
// its members out of order, a number past 2^53 and one with a fraction of
// zero.
const nonCanonical = "{ \"id\" : \"x\",\n  \"documents\": {\"z\": \"1\", \"a\": \"2\"}, \"n\": 9007199254740993, \"f\": 1.0 }"

// A write's result is the API's answer as it was written: its text is the
// answer's bytes, and its structured content the same, which the
// transport's JSON writes without its space. Nothing decodes the answer
// and encodes it again.
func TestAWritesResultIsTheAnswersBytes(t *testing.T) {
	t.Parallel()
	api := stub{"/projects": func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(nonCanonical))
	}}
	res := answered(json.RawMessage(nonCanonical), nil)
	if raw, ok := res.StructuredContent.(json.RawMessage); !ok || string(raw) != nonCanonical || text(t, res) != nonCanonical || res.IsError {
		t.Fatalf("%+v", res)
	}
	server := httptest.NewServer(Mount(api))
	t.Cleanup(server.Close)
	structured, got := (&env{url: server.URL}).callRaw(t, "create_project", `{"idempotency_key": "k"}`)
	var compact bytes.Buffer
	_ = json.Compact(&compact, []byte(nonCanonical))
	if got != nonCanonical || string(structured) != compact.String() {
		t.Fatalf("the tool gave\n%s\n%s", structured, got)
	}
}

// callRaw calls the tool name with arguments, raw JSON, in a request of
// its own, and returns the structured content and the text of its success.
func (e *env) callRaw(t *testing.T, name, arguments string) (json.RawMessage, string) {
	t.Helper()
	status, body := e.exchange(t, fullPath, []byte(`{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "`+name+`", "arguments": `+arguments+`}}`), nil)
	var res struct {
		Result struct {
			StructuredContent json.RawMessage
			Content           []struct{ Text string }
			IsError           bool
		} `json:"result"`
	}
	if err := json.Unmarshal(eventData(t, body), &res); err != nil || status != http.StatusOK || res.Result.IsError || len(res.Result.Content) != 1 {
		t.Fatalf("%d %s: %v", status, body, err)
	}
	return res.Result.StructuredContent, res.Result.Content[0].Text
}

// read is the member of the record at prefix whose id the answer of its
// write gives: the id, or the one document's.
func (e *env) read(t *testing.T, prefix string, answer []byte, member string) []byte {
	t.Helper()
	var written struct {
		ID        string
		Documents map[string]string
	}
	if err := json.Unmarshal(answer, &written); err != nil {
		t.Fatal(err)
	}
	id := written.ID
	if prefix == "/documents/" {
		id = written.Documents["x"]
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, prefix+id, nil))
	var record map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &record); err != nil || record[member] == nil {
		t.Fatalf("%s%s: %s", prefix, id, w.Body)
	}
	return record[member]
}

// A write tool checks its own arguments, the key and the ids: the key is 1
// to 255 characters from 0x20 to 0x7E, with none of the spaces at its ends
// that HTTP would drop; an id is a string of one character at least, and
// the optional ones too, when given. Else the call is refused before the
// API is asked.
func TestWriteArgumentsAreChecked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, fullPath, nil)
	documents := []any{o.doc("d", "workflow", args{})}
	for _, c := range []struct {
		tool string
		args any
	}{
		{"create_project", args{}},
		{"create_project", args{keyArgument: ""}},
		{"create_project", args{keyArgument: " k"}},
		{"create_project", args{keyArgument: "k "}},
		{"create_project", args{keyArgument: "a\tb"}},
		{"create_project", args{keyArgument: "café"}},
		{"create_project", args{keyArgument: strings.Repeat("k", 256)}},
		{"create_project", args{keyArgument: 7}},
		{"create_project", args{keyArgument: nil}},
		{"create_project", []string{"k"}},
		{"create_project", nil},
		{"apply_changes", args{keyArgument: newKey(), "operations": []any{}}},
		{"apply_changes", args{keyArgument: newKey(), "project_id": ""}},
		{"register_workflow_version", args{keyArgument: newKey(), "workflow_id": 1}},
		{"attach_workflow_documents", args{keyArgument: newKey(), "documents": documents}},
		{"attach_workflow_documents", args{keyArgument: newKey(), "workflow_id": o.w, "version_id": "", "documents": documents}},
		{"attach_workflow_documents", args{keyArgument: newKey(), "workflow_id": o.w, "version_id": nil, "documents": documents}},
		{"set_wip_limit", args{keyArgument: newKey(), "project_id": "", "max_wip": 1}},
		{"set_wip_limit", args{keyArgument: newKey(), "project_id": nil, "max_wip": 1}},
	} {
		refused(t, cs, c.tool, c.args, `validating "arguments": `)
	}
	if got := call[map[string]any](t, cs, "get_global_wip", args{}); got["limit"] != nil {
		t.Fatalf("%v", got)
	}
	// A key with spaces inside, and one of 255 characters, are keys.
	for _, key := range []string{"a key", strings.Repeat("~", 255), "!"} {
		call[map[string]any](t, cs, "create_project", args{keyArgument: key})
	}
}

// The API alone checks a write's body: members that the input schema does
// not take go to the API, whose problem is the error, and so does a
// problem with a record the path names.
func TestTheAPIChecksTheBody(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, fullPath, nil)
	for _, c := range []struct {
		tool string
		args args
		want string
	}{
		{"set_wip_limit", args{"max_wip": "many"}, "BAD_JSON: "},
		{"set_wip_limit", args{"max_wip": -1}, "BAD_MAX_WIP: "},
		{"create_project", args{"owner": "me"}, "BAD_JSON: "},
		{"create_project", args{"Documents": []any{}}, "BAD_JSON: "},
		{"register_content_schema", args{"target": "task"}, "MISSING_FIELD: "},
		{"apply_changes", args{"project_id": o.p, "operations": []any{}}, "NO_OPERATIONS: "},
		{"apply_changes", args{"project_id": missing(), "operations": []any{args{"op": "open_wait", "task": o.a}}}, "PROJECT_NOT_FOUND: "},
		// A problem of an op names it.
		{"apply_changes", args{"project_id": o.p, "operations": []any{args{"op": "create_task", "ref": "n", "version": o.v1},
			args{"op": "open_wait", "task": missing()}}}, "TASK_NOT_FOUND: op 1: task "},
		{"apply_changes", args{"project_id": o.p, "operations": []any{args{"op": "transition", "task": "n", "to_state": o.doing}}},
			`UNKNOWN_REF: op 0: task is "n"`},
		{"apply_changes", args{"project_id": "p", "operations": []any{args{"op": "open_wait", "task": o.a}}}, `BAD_ID: project is not a UUID: "p"`},
		{"register_workflow_version", args{"workflow_id": missing(), "states": []any{state0("s")}, "initial_state": "s"}, "WORKFLOW_NOT_FOUND: "},
		{"register_workflow_version", args{"workflow_id": "a/b", "states": []any{state0("s")}, "initial_state": "s"}, `BAD_ID: workflow is not a UUID: "a/b"`},
		{"attach_workflow_documents", args{"workflow_id": o.w, "version_id": "..", "documents": []any{o.doc("d", "version", args{})}},
			`BAD_ID: version is not a UUID: ".."`},
		{"set_wip_limit", args{"project_id": missing(), "max_wip": 1}, "PROJECT_NOT_FOUND: "},
		{"unarchive_project", args{"project_id": o.p}, "PROJECT_NOT_ARCHIVED: "},
		{"archive_project", args{"project_id": o.p, "why": "done"}, `BAD_JSON: the body has a member "why"`},
	} {
		c.args[keyArgument] = newKey()
		refused(t, cs, c.tool, c.args, c.want)
	}
}

// A write's answer that is neither a success in JSON nor a problem fails
// the call, naming what was sent and what came.
func TestAWritesAnswerThatIsNoneFailsTheCall(t *testing.T) {
	t.Parallel()
	c := caller{api: stub{
		"/projects": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("created"))
		},
		"/workflows": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		},
		"/wip-limits": ok(`{"id": "x"}`),
	}}
	ctx := t.Context()
	if _, err := c.post(ctx, "/projects", "k", []byte("{}")); err == nil || err.Error() != `karukan answered POST /projects with "created", which is not JSON` {
		t.Fatalf("%v", err)
	}
	if _, err := c.post(ctx, "/workflows", "k", []byte("{}")); err == nil || err.Error() != "karukan answered POST /workflows with 500 Internal Server Error" {
		t.Fatalf("%v", err)
	}
	if got, err := c.post(ctx, "/wip-limits", "k", []byte("{}")); err != nil || string(got) != `{"id": "x"}` {
		t.Fatalf("%s %v", got, err)
	}
	if _, err := c.post(ctx, "/projects/p/changes", "k", []byte("{}")); err == nil || err.Error() != unavailable {
		t.Fatalf("%v", err)
	}
}
