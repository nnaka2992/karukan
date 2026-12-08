package mcp

import (
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// mustReach says whether the tools must reach the API's route of pattern:
// the reads, while the tools only read. With the tools that write, every
// route.
func mustReach(pattern string) bool {
	return strings.HasPrefix(pattern, "GET ")
}

// everyCall are calls of the tools that together reach every route they
// have.
func everyCall(o *office) []struct {
	tool string
	args args
} {
	return []struct {
		tool string
		args args
	}{
		{"get_content_schema", args{"schema_id": o.schema["task"]}},
		{"get_documents", args{"document_ids": []string{o.ta}}},
		{"get_global_wip", args{}},
		{"get_project", args{"project_id": o.p}},
		{"get_task", args{"project_id": o.p, "task_id": o.b}},
		{"get_workflow", args{"workflow_id": o.w}},
		{"list_task_records", args{"project_id": o.p, "task_id": o.b, "kind": "statuses"}},
		{"list_task_records", args{"project_id": o.p, "task_id": o.b, "kind": "waits"}},
		{"list_task_records", args{"project_id": o.p, "task_id": o.d, "kind": "dependency_changes"}},
		{"list_task_records", args{"project_id": o.p, "task_id": o.a, "kind": "documents"}},
		{"list_tasks", args{"project_id": o.p}},
		{"list_tasks", args{"project_id": o.p, "ready_only": true}},
	}
}

// outputSchemas are the output schemas cs is given, by tool.
func outputSchemas(t *testing.T, cs *sdk.ClientSession) map[string]*jsonschema.Resolved {
	t.Helper()
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	schemas := map[string]*jsonschema.Resolved{}
	for _, tool := range list.Tools {
		s := decode[*jsonschema.Schema](t, tool.OutputSchema)
		if schemas[tool.Name], err = s.Resolve(nil); err != nil {
			t.Fatalf("%s: %v", tool.Name, err)
		}
	}
	return schemas
}

// The tools reach every route of the API they must, each with a success: an
// agent can read all that a client of the API can. Each answer is valid
// against its tool's output schema.
func TestTheToolsReachTheAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, fullPath, nil)
	schemas := outputSchemas(t, cs)
	for _, c := range everyCall(o) {
		got := call[any](t, cs, c.tool, c.args)
		// The server does not check its output; this does, for every tool.
		if err := schemas[c.tool].Validate(got); err != nil {
			t.Errorf("%s %v: %v", c.tool, c.args, err)
		}
	}
	var must int
	for _, pattern := range e.api.Patterns() {
		if !mustReach(pattern) {
			continue
		}
		must++
		if e.reached.count(pattern) == 0 {
			t.Errorf("no tool reaches %s", pattern)
		}
	}
	// The API's reads, as api/openapi.yaml has them.
	if must != 14 {
		t.Fatalf("%d routes to reach", must)
	}
}
