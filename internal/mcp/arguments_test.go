package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// exactNumbers are numbers that a float64 does not keep as written: past
// 2^53, with a fraction of zero, past float64's 17 digits, and 1e308, which
// jsonb writes out in full. (1e400 is past what the API stores: BAD_JSON.)
const exactNumbers = `{"big": 9007199254740993, "one": 1.0, "tenth": 0.1000000000000000055511151231257827, "huge": 1e308, "list": [1.50, -0.0]}`

// A document comes out of a tool as the API gives it, byte for byte, in
// the structured content and in the text: no number goes through a
// float64.
func TestToolJSONIsExact(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	attached := e.write(t, "/projects/"+o.p+"/changes", args{
		"documents":  []any{args{"ref": "x", "schema_id": o.schema["task"], "content": json.RawMessage(exactNumbers)}},
		"operations": []any{args{"op": "attach_documents", "target": args{"kind": "task", "id": o.a}, "documents": []string{"x"}}},
	})
	x := attached["documents"].(map[string]any)["x"].(string)
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/documents/"+x, nil))
	want := `{"documents":[` + w.Body.String() + `],"not_found":[]}`
	if !bytes.Contains(w.Body.Bytes(), []byte("9007199254740993")) {
		t.Fatalf("the API gave %s", w.Body)
	}
	status, body := e.exchange(t, fullPath, []byte(`{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "get_documents", "arguments": {"document_ids": ["`+x+`"]}}}`), nil)
	var answer struct {
		Result struct {
			StructuredContent json.RawMessage `json:"structuredContent"`
			Content           []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(eventData(t, body), &answer); err != nil || status != http.StatusOK {
		t.Fatalf("%d %s: %v", status, body, err)
	}
	if string(answer.Result.StructuredContent) != want || len(answer.Result.Content) != 1 || answer.Result.Content[0].Text != want {
		t.Fatalf("the tool gave\n%s\n%v\nwant\n%s", answer.Result.StructuredContent, answer.Result.Content, want)
	}
}

// eventData is the data of the one event of an answer in
// text/event-stream.
func eventData(t *testing.T, body []byte) []byte {
	t.Helper()
	for line := range bytes.Lines(body) {
		if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
			return bytes.TrimSpace(data)
		}
	}
	t.Fatalf("no event in %s", body)
	return nil
}

// A tool's arguments are decoded from the client's own bytes, once they
// are valid: a json.RawMessage is the bytes the client sent.
func TestArgumentsKeepTheirBytes(t *testing.T) {
	t.Parallel()
	type in struct {
		Content json.RawMessage `json:"content,omitempty"`
		Size    *int            `json:"size,omitempty"`
	}
	schema, err := schemaOf[in]().Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := arguments[in](json.RawMessage(`{"content": `+exactNumbers+`, "size": 3}`), schema)
	if err != nil || string(got.Content) != exactNumbers || *got.Size != 3 {
		t.Fatalf("%s %v: %v", got.Content, got.Size, err)
	}
	// No arguments are none.
	for _, raw := range []string{"", "null", "{}"} {
		if got, err := arguments[in](json.RawMessage(raw), schema); err != nil || got.Content != nil || got.Size != nil {
			t.Fatalf("%q: %+v %v", raw, got, err)
		}
	}
}

// Arguments the input schema does not take are an error result, before the
// API is asked: a property it does not have, a value of another type, a
// list for the object, a whole number written with an exponent (which the
// API does not take either), or an empty id where one is required. An id
// that may be left out may be empty.
func TestArgumentsAreChecked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, fullPath, nil)
	for _, c := range []struct {
		tool string
		args any
	}{
		{"get_project", args{"project_id": o.p, "projectid": o.p}},
		{"get_project", args{"project_id": 7}},
		{"get_project", []string{o.p}},
		{"search", args{"kind": "task", "project_id": o.p}},
		{"search", args{"kind": "tasks", "project_id": 7}},
		{"search", args{"project_id": o.p}},
		{"get_content_schema", args{"schema_id": ""}},
		{"get_workflow", args{"workflow_id": ""}},
		{"get_project", args{"project_id": ""}},
		{"get_task", args{"project_id": "", "task_id": o.a}},
		{"get_task", args{"project_id": o.p, "task_id": ""}},
		{"search", args{"kind": "tasks", "project_id": ""}},
		{"list_task_records", args{"project_id": o.p, "task_id": "", "kind": "waits"}},
		{"get_documents", args{"document_ids": []string{o.dp, ""}}},
	} {
		refused(t, cs, c.tool, c.args, `validating "arguments": `)
	}
	// The search's body is the API's to check: page_size written as 1e2
	// is refused there, and 100 taken.
	refused(t, cs, "search", json.RawMessage(`{"kind": "tasks", "project_id": "`+o.p+`", "page_size": 1e2}`), "BAD_JSON: page_size is the number 1e2")
	if got := call[tasks](t, cs, "search", json.RawMessage(`{"kind": "tasks", "project_id": "`+o.p+`", "page_size": 100}`)); len(got.Tasks) != 5 {
		t.Fatalf("%+v", got)
	}
	refused(t, cs, "search", args{"kind": "projects", "project_id": o.p}, "project_id goes with kind tasks, and only with it")
	refused(t, cs, "search", args{"kind": "tasks"}, "project_id goes with kind tasks, and only with it")
	// An empty id that may be left out is taken.
	if got := call[workflow](t, cs, "get_workflow", args{"workflow_id": o.w, "version_id": ""}); got.Version == nil || got.Version.ID != o.v2 {
		t.Fatalf("%+v", got)
	}
}

// Every required string of an input schema, and every string of a required
// list, takes one character at least; the others are as they were.
func TestRequiredIDsAreNotEmpty(t *testing.T) {
	t.Parallel()
	s := schemaOf[struct {
		ID    string   `json:"id"`
		IDs   []string `json:"ids"`
		Size  int      `json:"size"`
		Maybe string   `json:"maybe,omitempty"`
	}]()
	required(s)
	one := func(p *jsonschema.Schema) bool { return p.MinLength != nil && *p.MinLength == 1 }
	if !one(s.Properties["id"]) || !one(s.Properties["ids"].Items) || s.Properties["ids"].MinLength != nil ||
		s.Properties["size"].MinLength != nil || s.Properties["maybe"].MinLength != nil {
		t.Fatalf("%+v", s.Properties)
	}
}
