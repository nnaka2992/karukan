package mcp

import (
	"context"
	"encoding/json"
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
// calls call answers. The input schema is In's, narrowed by narrow; the
// output schema is Out's.
func read[In, Out any](name, title, description string, call func(caller, context.Context, In) (Out, error), narrow ...func(*jsonschema.Schema)) tool {
	return func(server *sdk.Server, c caller) {
		in := schemaOf[In]()
		for _, n := range narrow {
			n(in)
		}
		t := &sdk.Tool{
			Name: name, Title: title, Description: description, InputSchema: in, OutputSchema: schemaOf[Out](),
			// It changes nothing, so a call made again answers the same
			// while nothing else writes, and it reaches nothing but karukan.
			Annotations: &sdk.ToolAnnotations{Title: title, ReadOnlyHint: true, DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
		}
		sdk.AddTool(server, t, func(ctx context.Context, _ *sdk.CallToolRequest, args In) (*sdk.CallToolResult, Out, error) {
			out, err := call(c, ctx, args)
			return nil, out, err
		})
	}
}

// schemaOf is the JSON Schema of T as JSON: a json.RawMessage, which the SDK
// would take for an array of bytes, is any JSON value.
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
