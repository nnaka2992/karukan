package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// tool adds one tool to server, its calls sent through c.
type tool func(server *sdk.Server, c caller)

// The read tools' descriptions: what each returns, and when to use it. The
// arguments are described in their schemas.
const (
	getContentSchemaText = "Returns a content schema: the kind of record its documents attach to (target), and the JSON Schema they follow. " +
		"Use it to read a document's content, or to write a document that must follow the schema."
	getDocumentsText = "Returns documents by id: each one's content and the id of its content schema. " +
		"Use it for the document ids that other results give. Ids that name no document are listed in not_found."
	getGlobalWIPText = "Returns the WIP of the whole installation: how many tasks are in a state that their version counts as WIP, " +
		"and the limit (null: none). Use it to see whether more work can start."
	getProjectText = "Returns a project: its documents, and its WIP: how many of its tasks are in a state that their version " +
		"counts as WIP, and the limit (null: none). Use it to see whether more work can start in the project."
	getTaskText = "Returns a task as it is now: its workflow, version and state, its latest status row, its parent and children, " +
		"the tasks it depends on and that depend on it, its open waits and its documents. Use it to see where a task stands."
	getWorkflowText = "Returns a workflow: its documents, its versions (oldest first), and one version in full, by default the newest: " +
		"its states, initial state, transitions, conditions, blocked, finished and WIP states, depth limit and documents. " +
		"Use it to learn which states a task of that version can move to."
	listTaskRecordsText = "Lists one kind of a task's records, oldest first, a page at a time: its status rows (each version " +
		"and state it was in), its waits, the changes of the tasks it depends on, or its documents. Use it for a task's history."
	listTasksText = "Lists a project's tasks, oldest first, a page at a time: each with its workflow, version, state and parent, " +
		"and whether it has an open wait. Use it to find tasks: those in one state (state_id), or those ready to start (ready_only)."
)

// readTools are the tools that only read. The SDK lists a server's tools by
// name, so this is their order too.
func readTools() []tool {
	return []tool{
		read("get_content_schema", "Get a content schema", getContentSchemaText, caller.getContentSchema),
		read("get_documents", "Get documents", getDocumentsText, caller.getDocuments, items("document_ids", 1, maxDocuments)),
		read("get_global_wip", "Get the global WIP", getGlobalWIPText, caller.getGlobalWIP),
		read("get_project", "Get a project", getProjectText, caller.getProject),
		read("get_task", "Get a task", getTaskText, caller.getTask),
		read("get_workflow", "Get a workflow", getWorkflowText, caller.getWorkflow),
		read("list_task_records", "List a task's records", listTaskRecordsText, caller.listTaskRecords, enum("kind", kinds...)),
		read("list_tasks", "List tasks", listTasksText, caller.listTasks),
	}
}

// read is a tool that only reads, of name, title and description, whose
// calls call answers (add).
func read[In, Out any](name, title, description string, call func(caller, context.Context, In) (Out, error), narrow ...func(*jsonschema.Schema)) tool {
	return add(sdk.Tool{
		Name: name, Title: title, Description: description,
		// It changes nothing, so a call made again answers the same while
		// nothing else writes, and it reaches nothing but karukan.
		Annotations: &sdk.ToolAnnotations{Title: title, ReadOnlyHint: true, DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}, call, narrow...)
}

// add is the tool t, whose calls call answers. Its input schema is In's,
// with every required id not empty (required), narrowed by narrow; its
// output schema is Out's.
//
// The JSON goes both ways as the client and the API wrote it. The SDK's
// typed tools (sdk.AddTool) decode the arguments and the output into Go's
// values for JSON, with every number a float64, and encode them again: a
// document's 9007199254740993 would come back, or be written, as
// 9007199254740992. Here the arguments are checked against the schema on
// a decoded copy, and In is decoded from the client's own bytes, so a
// json.RawMessage keeps them. The output is Out encoded once, as the
// structured content and as its text.
func add[In, Out any](t sdk.Tool, call func(caller, context.Context, In) (Out, error), narrow ...func(*jsonschema.Schema)) tool {
	return func(server *sdk.Server, c caller) {
		in := schemaOf[In]()
		required(in)
		for _, n := range narrow {
			n(in)
		}
		schema, _ := in.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true}) // inferred from a struct, without $ref: never fails
		t.InputSchema, t.OutputSchema = in, schemaOf[Out]()
		server.AddTool(&t, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			ctx, stop := whileRequested(ctx)
			defer stop()
			args, err := arguments[In](req.Params.Arguments, schema)
			var out Out
			if err == nil {
				out, err = call(c, ctx, args)
			}
			return result(out, err), nil
		})
	}
}

// arguments are a call's arguments, raw, as an In, when they are valid
// against schema: an error otherwise, which the tool gives as its error, as
// the SDK's typed tools do. No arguments are none: {}.
func arguments[In any](raw json.RawMessage, schema *jsonschema.Resolved) (In, error) {
	var in In
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	decoded := map[string]any{}
	err := json.Unmarshal(raw, &decoded)
	if err == nil {
		err = schema.Validate(decoded)
	}
	if err == nil {
		err = json.Unmarshal(raw, &in)
	}
	if err != nil {
		return in, fmt.Errorf("validating \"arguments\": %w", err)
	}
	return in, nil
}

// result is a call's result: out as JSON, in the structured content and as
// its one text, or err as an error result.
func result(out any, err error) *sdk.CallToolResult {
	res := &sdk.CallToolResult{}
	if err != nil {
		res.SetError(err)
		return res
	}
	raw, _ := json.Marshal(out) // strings, numbers, booleans and JSON the API gave: never fails
	res.StructuredContent, res.Content = json.RawMessage(raw), []sdk.Content{&sdk.TextContent{Text: string(raw)}}
	return res
}

// required narrows every required string, and the strings of every required
// array, to one character at least: they are ids, which an empty string
// cannot be (it is no path segment).
func required(s *jsonschema.Schema) {
	for _, name := range s.Required {
		p := s.Properties[name]
		if p.Items != nil {
			p = p.Items
		}
		if p.Type == "string" {
			p.MinLength = new(1)
		}
	}
}

// schemaOf is the JSON Schema of T as JSON: a json.RawMessage, which
// jsonschema.For would take for an array of bytes, is any JSON value.
func schemaOf[T any]() *jsonschema.Schema {
	opts := &jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{reflect.TypeFor[json.RawMessage](): {}}}
	s, _ := jsonschema.For[T](opts) // structs of strings, numbers, booleans and slices: never fails
	return s
}

// enum narrows the property name to values.
func enum(name string, values ...any) func(*jsonschema.Schema) {
	return func(s *jsonschema.Schema) { s.Properties[name].Enum = values }
}

// items narrows the array property name to from least to most items, and not
// null.
func items(name string, least, most int) func(*jsonschema.Schema) {
	return func(s *jsonschema.Schema) {
		p := s.Properties[name]
		p.Type, p.Types, p.MinItems, p.MaxItems = "array", nil, &least, &most
	}
}
