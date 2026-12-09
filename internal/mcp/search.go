package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	apispec "github.com/nnaka2992/karukan/api"
)

// search finds records by their documents: it sends the API's search of
// the kind of record, its body the arguments but kind and project_id. Its
// input schema is the task search's body, from api/openapi.yaml, with
// those two first; the API checks the body. A task's state is given with
// its name, as the other tools give states.

const searchText = "Finds records by their documents, a page at a time, each with all its documents (matched: the document " +
	"meets a condition of the query): a project's tasks (kind tasks, with project_id), the projects, or the workflows. " +
	"query names a document's field by its dot path and says what its value is: eq, contains (folded), exists, a range of a type " +
	"(string, number, date, date-time), or elem_match for one element of an array; schema says which content schema the document " +
	"follows. A record meets a condition when one of its documents does; and, or and not combine them, and same_document makes one " +
	"document meet all inside it. Without query, every record, oldest first unless sort orders them. Use it to find a task, project " +
	"or workflow by its name or any other field, or to list a project's tasks in a state (state) or ready to start (ready). " +
	"Ask for a few at a time (page_size): each record comes with all its documents."

// searchKinds are the kinds of record search finds, and their routes.
var searchKinds = map[string]string{"tasks": "/projects/{project}/tasks/search", "projects": "/projects/search", "workflows": "/workflows/search"}

// searchOwn are search's own arguments.
var searchOwn = ownArgs{
	{"kind", object{{"enum", []any{"tasks", "projects", "workflows"}}, {"description", "The kind of record to find."}}, true},
	{"project_id", object{{"type", "string"}, {"minLength", json.Number("1")},
		{"description", "The project whose tasks to find: with kind tasks, and only then."}}, false},
}

// searchTool is search, its schema read from api/openapi.yaml.
func searchTool() tool {
	return must(searchToolOf(must(readSpec(apispec.OpenAPI))))
}

func searchToolOf(s spec) (tool, error) {
	body, err := s.requestBody(searchKinds["tasks"])
	var input []byte
	if err == nil {
		input, err = inputSchema(body, searchOwn)
	}
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	resolved := searchOwn.resolved()
	const title = "Search"
	t := sdk.Tool{
		Name: "search", Title: title, Description: searchText, InputSchema: json.RawMessage(input),
		OutputSchema: json.RawMessage(`{"type": "object"}`),
		Annotations:  &sdk.ToolAnnotations{Title: title, ReadOnlyHint: true, DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}
	return func(server *sdk.Server, c caller) {
		server.AddTool(&t, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			ctx, stop := whileRequested(ctx)
			defer stop()
			answer, err := c.search(ctx, req.Params.Arguments, resolved)
			return answered(answer, err), nil
		})
	}, nil
}

// errSearchProject is the error of a search with project_id where it
// does not take one, or without it where it does.
var errSearchProject = errors.New("project_id goes with kind tasks, and only with it")

// search sends a search's call to the API: raw, its arguments, whose own
// (kind, project_id) must be valid against own.
func (c caller) search(ctx context.Context, raw json.RawMessage, own *jsonschema.Resolved) (json.RawMessage, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var members map[string]json.RawMessage
	err := json.Unmarshal(raw, &members)
	values := map[string]any{}
	for _, name := range []string{"kind", "project_id"} {
		if value, ok := members[name]; ok {
			var v any
			_ = json.Unmarshal(value, &v) // a member of a JSON object: never fails
			values[name] = v
			delete(members, name)
		}
	}
	if err == nil {
		err = own.Validate(values)
	}
	if err != nil {
		return nil, fmt.Errorf("validating \"arguments\": %w", err)
	}
	kind := values["kind"].(string)
	project, given := values["project_id"].(string)
	if given != (kind == "tasks") {
		return nil, errSearchProject
	}
	path := searchKinds[kind]
	if given {
		path = apiPath("projects", project, "tasks", "search")
	}
	answer, err := c.post(ctx, path, "", body(members))
	if err != nil || kind != "tasks" {
		return answer, err
	}
	return c.nameStates(ctx, answer)
}

// nameStates is a task search's answer with each task's state named.
func (c caller) nameStates(ctx context.Context, answer json.RawMessage) (json.RawMessage, error) {
	var page map[string]json.RawMessage
	var tasks []map[string]json.RawMessage
	_ = json.Unmarshal(answer, &page)         // the API's JSON: never fails
	_ = json.Unmarshal(page["tasks"], &tasks) // the API's list of objects: never fails
	versions := c.versions()
	for _, t := range tasks {
		var workflow, version, id string
		_ = json.Unmarshal(t["workflow"], &workflow)
		_ = json.Unmarshal(t["version"], &version)
		_ = json.Unmarshal(t["state"], &id)
		n, err := versions.of(ctx, workflow, version)
		if err != nil {
			return nil, err
		}
		t["state"] = mustJSON(n.state(id))
	}
	page["tasks"] = mustJSON(tasks)
	return mustJSON(page), nil
}
