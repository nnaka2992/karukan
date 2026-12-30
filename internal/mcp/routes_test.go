package mcp

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// everyCall are calls of the tools that together reach every route of the
// API, each with a success; the writes with new keys.
func everyCall(o *office) []struct {
	tool string
	args args
} {
	documents := func(target string) []any { return []any{o.doc("d", target, args{"n": 1})} }
	calls := []struct {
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
		{"search", args{"kind": "tasks", "project_id": o.p, "query": args{"field": "name", "contains": "a"}}},
		{"search", args{"kind": "projects", "sort": []any{args{"field": "name", "string": "asc"}}}},
		{"search", args{"kind": "workflows"}},
		{"register_content_schema", args{"target": "wait", "schema": true}},
		{"create_workflow", args{"documents": documents("workflow")}},
		{"register_workflow_version", args{"workflow_id": o.w, "states": []any{state0("only")}, "initial_state": "only", "finished_states": []string{"only"}}},
		{"attach_workflow_documents", args{"workflow_id": o.w, "documents": documents("workflow")}},
		{"attach_workflow_documents", args{"workflow_id": o.w, "version_id": o.v2, "documents": documents("version")}},
		{"create_project", args{"documents": documents("project")}},
		{"apply_changes", args{"project_id": o.p, "operations": []any{args{"op": "create_task", "ref": "n", "version": o.v2}}}},
		{"set_wip_limit", args{"project_id": o.p, "max_wip": 9}},
		{"set_wip_limit", args{"max_wip": 9}},
		{"archive_project", args{"project_id": o.p}},
		{"unarchive_project", args{"project_id": o.p}},
	}
	for _, c := range calls {
		if !slices.Contains(readNames, c.tool) {
			c.args[keyArgument] = newKey()
		}
	}
	return calls
}

// schemasOf are the schemas cs is given, by tool: each input schema, or
// each output schema.
func schemasOf(t *testing.T, cs *sdk.ClientSession, output bool) map[string]*jsonschema.Resolved {
	t.Helper()
	schemas := map[string]*jsonschema.Resolved{}
	for name, tool := range listTools(t, cs) {
		schema := tool.InputSchema
		if output {
			schema = tool.OutputSchema
		}
		schemas[name] = resolvedSchema(t, schema)
	}
	return schemas
}

// The tools reach every route of the API, each with a success: an agent
// can do all that a client of the API can. Each call's arguments are valid
// against its tool's input schema, and its answer against its output
// schema.
func TestTheToolsReachTheAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	o := newOffice(t, e)
	cs := e.session(t, fullPath, nil)
	inputs, outputs := schemasOf(t, cs, false), schemasOf(t, cs, true)
	for _, c := range everyCall(o) {
		if err := inputs[c.tool].Validate(asJSON(t, c.args)); err != nil {
			t.Errorf("%s %v: %v", c.tool, c.args, err)
		}
		got := call[any](t, cs, c.tool, c.args)
		// The server does not check its output; this does, for every tool.
		if err := outputs[c.tool].Validate(got); err != nil {
			t.Errorf("%s %v: %v", c.tool, c.args, err)
		}
	}
	patterns := e.api.Patterns()
	for _, pattern := range patterns {
		if e.reached.count(pattern) == 0 {
			t.Errorf("no tool reaches %s", pattern)
		}
	}
	gatePasses(t, patterns)
	// The API's routes, as api/openapi.yaml has them: 12 reads, 3
	// searches and 11 writes.
	if len(patterns) != 26 {
		t.Fatalf("%d routes to reach", len(patterns))
	}
}

// gatePasses fails the test unless /mcp/readonly's gate, which lets a POST
// through when its path ends in /search, passes the searches only: only
// they end so, and no POST ends in a path value, which a request could give
// as "search".
func gatePasses(t *testing.T, patterns []string) {
	t.Helper()
	searches := slices.Sorted(maps.Values(searchKinds))
	for _, pattern := range patterns {
		method, path, _ := strings.Cut(pattern, " ")
		if strings.HasSuffix(path, "/search") != slices.Contains(searches, path) || (method == "POST" && strings.HasSuffix(path, "}")) {
			t.Errorf("%s could pass /mcp/readonly's gate", pattern)
		}
	}
}
