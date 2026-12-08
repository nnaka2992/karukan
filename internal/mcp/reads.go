package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// The read tools' calls. Each one sends the API one GET or more, each
// statement of its own: a result read with several can see a write that
// committed between them, as a client of the API would.

// get_content_schema

type contentSchemaArgs struct {
	SchemaID string `json:"schema_id" jsonschema:"The content schema's id."`
}

type contentSchema struct {
	ID     string          `json:"id"`
	Target string          `json:"target" jsonschema:"The kind of record its documents attach to."`
	Schema json.RawMessage `json:"schema" jsonschema:"The JSON Schema (2020-12) its documents follow."`
}

func (c caller) getContentSchema(ctx context.Context, args contentSchemaArgs) (contentSchema, error) {
	var s contentSchema
	err := c.get(ctx, apiPath("content-schemas", args.SchemaID), nil, &s)
	return s, err
}

// get_documents

// maxDocuments is the most documents one call of get_documents reads.
const maxDocuments = 20

type documentsArgs struct {
	DocumentIDs []string `json:"document_ids" jsonschema:"The documents' ids, 1 to 20."`
}

type document struct {
	ID       string          `json:"id"`
	SchemaID string          `json:"schema_id" jsonschema:"The id of the content schema the document follows."`
	Content  json.RawMessage `json:"content" jsonschema:"The document as it was created."`
}

type documents struct {
	Documents []document `json:"documents" jsonschema:"The documents found, in the order asked for."`
	NotFound  []string   `json:"not_found" jsonschema:"The ids asked for that name no document."`
}

func (c caller) getDocuments(ctx context.Context, args documentsArgs) (documents, error) {
	found := documents{Documents: []document{}, NotFound: []string{}}
	for _, id := range args.DocumentIDs {
		var d document
		err := c.get(ctx, apiPath("documents", id), nil, &d)
		if isProblem(err, "DOCUMENT_NOT_FOUND") {
			found.NotFound = append(found.NotFound, id)
			continue
		}
		if err != nil {
			return documents{}, err
		}
		found.Documents = append(found.Documents, d)
	}
	return found, nil
}

// get_global_wip

type noArgs struct{}

type wip struct {
	Count int64  `json:"count" jsonschema:"How many tasks are in a state that their current version counts as WIP."`
	Limit *int64 `json:"limit" jsonschema:"The WIP limit, or null when there is none."`
}

func (c caller) getGlobalWIP(ctx context.Context, _ noArgs) (wip, error) {
	var w wip
	err := c.get(ctx, "/wip", nil, &w)
	return w, err
}

// get_project

type projectArgs struct {
	ProjectID string `json:"project_id" jsonschema:"The project's id."`
}

type project struct {
	ID        string   `json:"id"`
	Documents []string `json:"documents" jsonschema:"The project's documents, by id."`
	WIP       wip      `json:"wip" jsonschema:"The project's WIP and its limit."`
}

func (c caller) getProject(ctx context.Context, args projectArgs) (project, error) {
	var p project
	err := c.get(ctx, apiPath("projects", args.ProjectID), nil, &p)
	if err == nil {
		err = c.get(ctx, apiPath("projects", args.ProjectID, "wip"), nil, &p.WIP)
	}
	return p, err
}

// get_task

type taskArgs struct {
	ProjectID string `json:"project_id" jsonschema:"The project's id."`
	TaskID    string `json:"task_id" jsonschema:"The task's id."`
}

// taskFields are a task's fields but its state.
type taskFields struct {
	ID           string   `json:"id"`
	Workflow     string   `json:"workflow"`
	Status       string   `json:"status" jsonschema:"The task's latest status row."`
	Version      string   `json:"version" jsonschema:"The task's current version."`
	Parent       *string  `json:"parent" jsonschema:"The task's parent, or null."`
	Children     []string `json:"children"`
	Dependencies []string `json:"dependencies" jsonschema:"The tasks it depends on now."`
	Dependents   []string `json:"dependents" jsonschema:"The tasks that depend on it now."`
	OpenWaits    []string `json:"open_waits"`
	Documents    []string `json:"documents"`
}

// apiTask is a task as the API gives it; task is one as the tools give it.
type (
	apiTask struct {
		taskFields
		State string `json:"state"`
	}
	task struct {
		taskFields
		State state `json:"state" jsonschema:"The task's current state."`
	}
)

func (c caller) getTask(ctx context.Context, args taskArgs) (task, error) {
	var t apiTask
	if err := c.get(ctx, apiPath("projects", args.ProjectID, "tasks", args.TaskID), nil, &t); err != nil {
		return task{}, err
	}
	n, err := c.versions().of(ctx, t.Workflow, t.Version)
	return task{t.taskFields, n.state(t.State)}, err
}

// get_workflow

type workflowArgs struct {
	WorkflowID string `json:"workflow_id" jsonschema:"The workflow's id."`
	VersionID  string `json:"version_id,omitempty" jsonschema:"The id of one of the workflow's versions. By default, its newest."`
}

type workflow struct {
	ID        string   `json:"id"`
	Documents []string `json:"documents" jsonschema:"The workflow's documents, by id."`
	Versions  []string `json:"versions" jsonschema:"The workflow's versions, by id, oldest first."`
	Version   *version `json:"version,omitempty" jsonschema:"The version asked for, or the newest. Absent when the workflow has no version."`
}

func (c caller) getWorkflow(ctx context.Context, args workflowArgs) (workflow, error) {
	var w workflow
	if err := c.get(ctx, apiPath("workflows", args.WorkflowID), nil, &w); err != nil {
		return workflow{}, err
	}
	id := args.VersionID
	if id == "" && len(w.Versions) > 0 {
		id = w.Versions[len(w.Versions)-1]
	}
	if id == "" {
		return w, nil
	}
	var v apiVersion
	if err := c.get(ctx, apiPath("workflows", args.WorkflowID, "versions", id), nil, &v); err != nil {
		return workflow{}, err
	}
	named := v.named()
	w.Version = &named
	return w, nil
}

// list_task_records

// kinds are the kinds of records list_task_records lists: each is the
// name of the list under /projects/{project}/tasks/{task}/, with a dash
// for the underscore.
var kinds = []any{"statuses", "waits", "dependency_changes", "documents"}

type recordsArgs struct {
	ProjectID string `json:"project_id" jsonschema:"The project's id."`
	TaskID    string `json:"task_id" jsonschema:"The task's id."`
	Kind      string `json:"kind" jsonschema:"Which records: statuses, waits, dependency_changes or documents."`
	PageSize  *int   `json:"page_size,omitempty" jsonschema:"The most records the page holds, from 1; above 1000 is read as 1000. By default 100."`
	PageToken string `json:"page_token,omitempty" jsonschema:"The next_page_token of the page before, for the page after it."`
}

// records are a page of a task's records: only the kind asked for is there.
type records struct {
	Statuses          []status           `json:"statuses,omitzero" jsonschema:"The task's status rows: each version and state it was in."`
	Waits             []wait             `json:"waits,omitzero" jsonschema:"The task's waits."`
	DependencyChanges []dependencyChange `json:"dependency_changes,omitzero" jsonschema:"The additions and removals of the tasks it depends on."`
	Documents         []document         `json:"documents,omitzero" jsonschema:"The documents attached to the task itself."`
	NextPageToken     string             `json:"next_page_token,omitempty" jsonschema:"Present when there is a next page: send it as page_token."`
}

// apiRecords are a page as the API gives it: its statuses (the shallower
// field takes the JSON's) name their states by id.
type apiRecords struct {
	records
	Statuses []apiStatus `json:"statuses"`
}

type statusFields struct {
	ID        string   `json:"id"`
	Version   string   `json:"version"`
	Documents []string `json:"documents" jsonschema:"The status row's documents."`
}

type (
	apiStatus struct {
		statusFields
		State string `json:"state"`
	}
	status struct {
		statusFields
		State state `json:"state"`
	}
)

type wait struct {
	ID                 string   `json:"id"`
	Documents          []string `json:"documents"`
	Closed             bool     `json:"closed"`
	WaitClose          *string  `json:"wait_close" jsonschema:"The wait's closing, or null while it is open."`
	WaitCloseDocuments []string `json:"wait_close_documents"`
}

type dependencyChange struct {
	ID        string   `json:"id"`
	DependsOn string   `json:"depends_on"`
	Change    string   `json:"change" jsonschema:"add or remove."`
	Documents []string `json:"documents"`
}

func (c caller) listTaskRecords(ctx context.Context, args recordsArgs) (records, error) {
	var page apiRecords
	path := apiPath("projects", args.ProjectID, "tasks", args.TaskID, strings.ReplaceAll(args.Kind, "_", "-"))
	if err := c.get(ctx, path, pageQuery(args.PageSize, args.PageToken), &page); err != nil {
		return records{}, err
	}
	var err error
	if page.Statuses != nil {
		page.records.Statuses, err = c.statuses(ctx, args, page.Statuses)
	}
	return page.records, err
}

// statuses are a task's status rows with their states' names. The rows name
// their versions, which the API reads under the task's workflow.
func (c caller) statuses(ctx context.Context, args recordsArgs, rows []apiStatus) ([]status, error) {
	statuses := make([]status, len(rows))
	if len(rows) == 0 {
		return statuses, nil
	}
	var t apiTask
	if err := c.get(ctx, apiPath("projects", args.ProjectID, "tasks", args.TaskID), nil, &t); err != nil {
		return nil, err
	}
	versions := c.versions()
	for i, row := range rows {
		n, err := versions.of(ctx, t.Workflow, row.Version)
		if err != nil {
			return nil, err
		}
		statuses[i] = status{row.statusFields, n.state(row.State)}
	}
	return statuses, nil
}

// list_tasks

type tasksArgs struct {
	ProjectID string `json:"project_id" jsonschema:"The project's id."`
	StateID   string `json:"state_id,omitempty" jsonschema:"Only the tasks whose current state this is, by id. Not with ready_only."`
	ReadyOnly bool   `json:"ready_only,omitempty" jsonschema:"Only the ready tasks: in their version's initial state, with every task they depend on in a finished state."`
	PageSize  *int   `json:"page_size,omitempty" jsonschema:"The most tasks the page holds, from 1; above 1000 is read as 1000. By default 100."`
	PageToken string `json:"page_token,omitempty" jsonschema:"The next_page_token of the page before, for the page after it."`
}

type taskItemFields struct {
	ID          string  `json:"id"`
	Workflow    string  `json:"workflow"`
	Version     string  `json:"version" jsonschema:"The task's current version."`
	Parent      *string `json:"parent" jsonschema:"The task's parent, or null."`
	HasOpenWait bool    `json:"has_open_wait"`
}

type (
	apiTaskItem struct {
		taskItemFields
		State string `json:"state"`
	}
	taskItem struct {
		taskItemFields
		State state `json:"state" jsonschema:"The task's current state."`
	}
)

type tasks struct {
	Tasks         []taskItem `json:"tasks"`
	NextPageToken string     `json:"next_page_token,omitempty" jsonschema:"Present when there is a next page: send it as page_token."`
}

// errReadyInState is the error of a list_tasks with both state_id and
// ready_only.
var errReadyInState = errors.New("state_id and ready_only do not go together: a ready task is in its version's initial state")

func (c caller) listTasks(ctx context.Context, args tasksArgs) (tasks, error) {
	if args.ReadyOnly {
		return c.readyTasks(ctx, args)
	}
	q := pageQuery(args.PageSize, args.PageToken)
	if args.StateID != "" {
		q.Set("state", args.StateID)
	}
	var page struct {
		Tasks         []apiTaskItem `json:"tasks"`
		NextPageToken string        `json:"next_page_token"`
	}
	if err := c.get(ctx, apiPath("projects", args.ProjectID, "tasks"), q, &page); err != nil {
		return tasks{}, err
	}
	versions := c.versions()
	items := make([]taskItem, len(page.Tasks))
	for i, t := range page.Tasks {
		n, err := versions.of(ctx, t.Workflow, t.Version)
		if err != nil {
			return tasks{}, err
		}
		items[i] = taskItem{t.taskItemFields, n.state(t.State)}
	}
	return tasks{items, page.NextPageToken}, nil
}

// readyTasks lists a page of a project's ready tasks, each read as a task,
// so that its item is the same as list_tasks gives.
func (c caller) readyTasks(ctx context.Context, args tasksArgs) (tasks, error) {
	if args.StateID != "" {
		return tasks{}, errReadyInState
	}
	var page struct {
		Tasks         []string `json:"tasks"`
		NextPageToken string   `json:"next_page_token"`
	}
	if err := c.get(ctx, apiPath("projects", args.ProjectID, "ready-tasks"), pageQuery(args.PageSize, args.PageToken), &page); err != nil {
		return tasks{}, err
	}
	versions := c.versions()
	items := make([]taskItem, len(page.Tasks))
	for i, id := range page.Tasks {
		var t apiTask
		err := c.get(ctx, apiPath("projects", args.ProjectID, "tasks", id), nil, &t)
		var n names
		if err == nil {
			n, err = versions.of(ctx, t.Workflow, t.Version)
		}
		if err != nil {
			return tasks{}, err
		}
		items[i] = taskItem{taskItemFields{t.ID, t.Workflow, t.Version, t.Parent, len(t.OpenWaits) > 0}, n.state(t.State)}
	}
	return tasks{items, page.NextPageToken}, nil
}
