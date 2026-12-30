package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	apispec "github.com/nnaka2992/karukan/api"
)

// The write tools. Each sends the API one POST: its arguments are the
// idempotency key, the ids of the path, and the members of the request's
// body by their own names, flat. The API is the only validator of the
// body: the tool checks only the key and the ids, and sends every other
// member as the client wrote it. Its result is the API's answer, exact.

// keyArgument is the argument that every write takes: the request's
// Idempotency-Key.
const keyArgument = "idempotency_key"

// keyText describes keyArgument; its schema is the header's, in
// api/openapi.yaml.
const keyText = "The write's idempotency key. Make a new random UUID for each new write. " +
	"To retry a write safely, send the same key with the same arguments: karukan answers with the stored result and writes nothing more. " +
	"The same key with other arguments is an error."

// The write tools' descriptions: what each writes, and when to use it. The
// body's members are described in the schema, as api/openapi.yaml
// describes them.
const (
	registerContentSchemaText = "Registers a content schema: the JSON Schema (2020-12) that the documents attached to one kind of record " +
		"(target) follow. Use it before writing documents of a kind that has none yet. A content schema never changes."
	createWorkflowText = "Creates a workflow, with the documents the call creates for it. " +
		"A workflow has no states until register_workflow_version registers its first version."
	registerWorkflowVersionText = "Registers a new version of a workflow, whole: its states, initial state, transitions, conditions, " +
		"blocked, finished and WIP states, depth limit and documents. A new state takes a ref; a state of an earlier version keeps its id. " +
		"The result gives the new states' ids by ref. A version never changes: tasks move to it with apply_changes (move_version)."
	attachWorkflowDocumentsText = "Creates documents and attaches them to a workflow, or with version_id to one of its versions. " +
		"The result gives the documents' ids by ref."
	createProjectText = "Creates a project, with the documents the call creates for it. Its tasks are created with apply_changes."
	applyChangesText  = "Applies operations to a project's tasks, in order, in one transaction: create tasks, move them to another state " +
		"(transition) or version (move_version), open and close waits, add and remove dependencies, and attach documents. " +
		"karukan checks the rules on the whole batch: if any rule fails, it writes nothing, and the error lists every violation. " +
		"The result gives the records each operation wrote."
	archiveProjectText = "Archives a project that is no longer worked on: until unarchive_project, karukan refuses every write to it " +
		"(PROJECT_ARCHIVED), and its tasks do not count as WIP. The reads and search still work."
	unarchiveProjectText = "Unarchives a project: it takes writes again, and its tasks count as WIP again, even above a WIP limit."
	setWIPLimitText      = "Sets the WIP limit of a project, or without project_id of the whole installation: the most tasks that may be " +
		"in a WIP state. The latest limit is in force."
)

// pathID is an id that a write tool puts in its path.
type pathID struct {
	name, param, description string // its argument, and the path's parameter it fills
	optional                 bool
}

// write is a tool that writes. Its routes are api/openapi.yaml's paths of
// its POSTs, by how many of its optional ids a call gives: without the
// optional id, and with it.
type write struct {
	name, title, description string
	ids                      []pathID
	routes                   []string
}

// writes are the tools that write.
func writes() []write {
	workflow := pathID{name: "workflow_id", param: "workflow", description: "The workflow's id."}
	version := pathID{name: "version_id", param: "version", optional: true,
		description: "The id of one of the workflow's versions, to attach the documents to it. Without it, they attach to the workflow."}
	project := pathID{name: "project_id", param: "project", description: "The project's id."}
	limited := pathID{name: "project_id", param: "project", optional: true,
		description: "The project's id. Without it, the limit is the whole installation's."}
	return []write{
		{"register_content_schema", "Register a content schema", registerContentSchemaText, nil, []string{"/content-schemas"}},
		{"create_workflow", "Create a workflow", createWorkflowText, nil, []string{"/workflows"}},
		{"register_workflow_version", "Register a workflow version", registerWorkflowVersionText, []pathID{workflow},
			[]string{"/workflows/{workflow}/versions"}},
		{"attach_workflow_documents", "Attach documents to a workflow", attachWorkflowDocumentsText, []pathID{workflow, version},
			[]string{"/workflows/{workflow}/documents", "/workflows/{workflow}/versions/{version}/documents"}},
		{"create_project", "Create a project", createProjectText, nil, []string{"/projects"}},
		{"apply_changes", "Apply changes to a project", applyChangesText, []pathID{project}, []string{"/projects/{project}/changes"}},
		{"archive_project", "Archive a project", archiveProjectText, []pathID{project}, []string{"/projects/{project}/archive"}},
		{"unarchive_project", "Unarchive a project", unarchiveProjectText, []pathID{project}, []string{"/projects/{project}/unarchive"}},
		{"set_wip_limit", "Set a WIP limit", setWIPLimitText, []pathID{limited}, []string{"/wip-limits", "/projects/{project}/wip-limits"}},
	}
}

// writeTools are the tools that write, their schemas read from
// api/openapi.yaml.
func writeTools() []tool {
	s := must(readSpec(apispec.OpenAPI))
	tools := make([]tool, 0, len(writes()))
	for _, w := range writes() {
		tools = append(tools, must(w.tool(s)))
	}
	return tools
}

// must is v, or a panic with err: api/openapi.yaml is built into karukan,
// and its tests read it as the server does.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// tool is w, with its schemas from s: its input schema is the schema of
// its route's request body with the key and the ids first, and its output
// schema that of its success.
func (w write) tool(s spec) (tool, error) {
	body, err := s.requestBody(w.routes[0])
	var success, key object
	if err == nil {
		success, err = s.success(w.routes[0])
	}
	if err == nil {
		key, err = s.parameter("IdempotencyKey")
	}
	own := w.own(append(key, member{"description", keyText}))
	var input, output []byte
	if err == nil {
		input, err = inputSchema(body, own)
		output, _ = json.Marshal(success) // JSON values: never fails
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", w.name, err)
	}
	resolved := own.resolved()
	t := sdk.Tool{
		Name: w.name, Title: w.title, Description: w.description, InputSchema: json.RawMessage(input), OutputSchema: json.RawMessage(output),
		// It writes, but adds records and changes none, and a call made
		// again with its key is answered as the first was. It reaches
		// nothing but karukan.
		Annotations: &sdk.ToolAnnotations{Title: w.title, DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}
	return func(server *sdk.Server, c caller) {
		server.AddTool(&t, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			ctx, stop := whileRequested(ctx)
			defer stop()
			args, err := w.arguments(req.Params.Arguments, resolved)
			var answer json.RawMessage
			if err == nil {
				answer, err = c.post(ctx, w.path(args.ids), args.key, args.body)
			}
			return answered(answer, err), nil
		})
	}, nil
}

// answered is a write's result: the API's answer as the API wrote it, in
// the structured content and as its text, never decoded and encoded again;
// or err as an error result.
func answered(answer json.RawMessage, err error) *sdk.CallToolResult {
	if err != nil {
		return result(nil, err)
	}
	return &sdk.CallToolResult{StructuredContent: answer, Content: []sdk.Content{&sdk.TextContent{Text: string(answer)}}}
}

// argument is one of a write tool's own arguments: the key or an id.
type argument struct {
	name     string
	schema   object
	required bool
}

type ownArgs []argument

// own are w's own arguments, the key (of schema key) and the ids.
func (w write) own(key object) ownArgs {
	own := ownArgs{{keyArgument, key, true}}
	for _, id := range w.ids {
		// Not empty: an empty id is no path segment, and an optional
		// one would name the other route.
		schema := object{{"type", "string"}, {"minLength", json.Number("1")}, {"description", id.description}}
		own = append(own, argument{id.name, schema, !id.optional})
	}
	return own
}

// resolved is the schema the arguments a are checked against.
func (a ownArgs) resolved() *jsonschema.Resolved {
	raw, _ := json.Marshal(object{{"type", "object"}, {"properties", a.properties()}, {"required", a.required()}})
	var checks jsonschema.Schema
	_ = json.Unmarshal(raw, &checks)
	resolved, _ := checks.Resolve(nil) // enums, and strings with a length and a pattern: never fails
	return resolved
}

func (a ownArgs) properties() object {
	properties := make(object, len(a))
	for i, arg := range a {
		properties[i] = member{arg.name, arg.schema}
	}
	return properties
}

func (a ownArgs) required() []any {
	required := []any{}
	for _, arg := range a {
		if arg.required {
			required = append(required, arg.name)
		}
	}
	return required
}

// inputSchema is the input schema of a write tool: body, the schema of its
// request's body, with its own arguments first among the properties and
// the required. The body must be an object of named members, none of them
// one of own.
func inputSchema(body object, own ownArgs) ([]byte, error) {
	properties, _ := body.get("properties")
	members, isObject := properties.(object)
	if typ, _ := body.get("type"); typ != "object" || !isObject {
		return nil, fmt.Errorf("the body is not an object with properties: %s", mustJSON(body))
	}
	for _, arg := range own {
		if _, both := members.get(arg.name); both {
			return nil, fmt.Errorf("the body has a member %s, the name of an argument of the tool", arg.name)
		}
	}
	required, _ := body.get("required")
	names, _ := required.([]any)
	input := body.without("required")
	for i, m := range input {
		if m.name == "properties" {
			input[i].value = append(own.properties(), members...)
			input = slices.Insert(input, i+1, member{"required", append(own.required(), names...)})
			break
		}
	}
	return json.Marshal(input)
}

// mustJSON is v as JSON, a value of the document.
func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v) // JSON values: never fails
	return raw
}

// writeArgs are a write's arguments: its key, its ids by argument, and the
// body of its request.
type writeArgs struct {
	key  string
	ids  map[string]string
	body []byte
}

// arguments are a call's arguments, raw, when its own are valid against
// own: the members that are none of w's own arguments are the body, each
// as the client wrote it. No arguments are none: {}.
func (w write) arguments(raw json.RawMessage, own *jsonschema.Resolved) (writeArgs, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var members map[string]json.RawMessage
	err := json.Unmarshal(raw, &members)
	values := map[string]any{}
	for _, name := range append([]string{keyArgument}, w.idNames()...) {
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
		return writeArgs{}, fmt.Errorf("validating \"arguments\": %w", err)
	}
	args := writeArgs{key: values[keyArgument].(string), ids: map[string]string{}, body: body(members)}
	for _, name := range w.idNames() {
		if id, ok := values[name]; ok {
			args.ids[name] = id.(string)
		}
	}
	return args, nil
}

func (w write) idNames() []string {
	names := make([]string, len(w.ids))
	for i, id := range w.ids {
		names[i] = id.name
	}
	return names
}

// body is a JSON object of members, each as the client wrote it, in the
// order of their names: the API reads them in any order.
func body(members map[string]json.RawMessage) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, name := range slices.Sorted(maps.Keys(members)) {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(mustJSON(name))
		b.WriteByte(':')
		b.Write(members[name])
	}
	b.WriteByte('}')
	return b.Bytes()
}

// path is the API's path of the route that takes the ids given (by
// argument), each escaped as one segment: the route with as many of w's
// optional ids as are given.
func (w write) path(ids map[string]string) string {
	optional := len(ids)
	for _, id := range w.ids {
		if !id.optional {
			optional--
		}
	}
	route := w.routes[optional]
	for _, id := range w.ids {
		route = strings.ReplaceAll(route, "{"+id.param+"}", segment(ids[id.name]))
	}
	return route
}
