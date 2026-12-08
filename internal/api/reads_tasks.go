package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/store"
)

// The reads of a project's tasks (reads.go says how a read and a page are
// read). A task's current status is its status row with the greatest id; a
// dependency is current when the latest change of its pair is an add; a
// wait is open until it is closed.

// taskItemView is a task in a list of tasks. Its fields are
// store.ReadTasksRow's.
type taskItemView struct {
	ID          pgtype.UUID `json:"id"`
	WorkflowID  pgtype.UUID `json:"workflow"`
	VersionID   pgtype.UUID `json:"version"`
	StateID     pgtype.UUID `json:"state"`
	ParentID    pgtype.UUID `json:"parent"`
	HasOpenWait bool        `json:"has_open_wait"`
}

func (v taskItemView) readID() pgtype.UUID { return v.ID }

// getTasks reads a page of a project's tasks, in the order they were made,
// each with its current version and state, its parent, and whether it has
// an open wait. state keeps only the tasks whose current state it is.
func (s *Server) getTasks(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, q url.Values) (any, error) {
		project, page, err := readProjectPage(r, q)
		var state pgtype.UUID
		if err == nil && q.Get("state") != "" {
			state, err = request.ID("state", q.Get("state"))
		}
		if err != nil {
			return nil, err
		}
		rows, err := queries.ReadTasks(ctx, s.db, store.ReadTasksParams{Project: project, State: state, After: page.after, PageLimit: page.limit()})
		views := readMap(rows, func(row store.ReadTasksRow) taskItemView { return taskItemView(row) })
		if views, err = readOf(views, err, project, taskItemView.readID); err != nil {
			return nil, err
		}
		views, next := readCut(views, page, taskItemView.readID)
		return readListBody("tasks", views, next), nil
	}, "page_size", "page_token", "state")
}

// readTaskPath is the project and the task a read's path names.
type readTaskPath struct{ project, task pgtype.UUID }

func readTaskPathOf(r *http.Request) (readTaskPath, error) {
	project, err := request.ID("project", r.PathValue("project"))
	if err != nil {
		return readTaskPath{}, err
	}
	task, err := request.ID("task", r.PathValue("task"))
	return readTaskPath{project, task}, err
}

func (p readTaskPath) noTask() error {
	return problem.NotFound("TASK_NOT_FOUND", "task %s is not in project %s", p.task.String(), p.project.String())
}

// taskView is a task: its current status (its id, version and state), its
// parent and children, its current dependencies both ways, its open waits,
// and its documents. Its fields are store.ReadTaskRow's.
type taskView struct {
	ID           pgtype.UUID   `json:"id"`
	WorkflowID   pgtype.UUID   `json:"workflow"`
	StatusID     pgtype.UUID   `json:"status"`
	VersionID    pgtype.UUID   `json:"version"`
	StateID      pgtype.UUID   `json:"state"`
	ParentID     pgtype.UUID   `json:"parent"`
	Children     []pgtype.UUID `json:"children"`
	Dependencies []pgtype.UUID `json:"dependencies"`
	Dependents   []pgtype.UUID `json:"dependents"`
	OpenWaits    []pgtype.UUID `json:"open_waits"`
	Documents    []pgtype.UUID `json:"documents"`
}

// getTask reads a task of a project.
func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, _ url.Values) (any, error) {
		p, err := readTaskPathOf(r)
		if err != nil {
			return nil, err
		}
		row, err := queries.ReadTask(ctx, s.db, store.ReadTaskParams{Project: p.project, Task: p.task})
		if err == nil && !row.ID.Valid {
			err = p.noTask()
		}
		return taskView(row), readFound(err, readNoProject(p.project))
	})
}

// readTaskParams are the parameters of a list under a task; their fields
// are those of each such query's parameters (store.ReadTaskStatusesParams,
// for one).
type readTaskParams struct {
	Task      pgtype.UUID
	After     pgtype.UUID
	PageLimit int32
	Project   pgtype.UUID
}

// readTaskItem is an item of a list under a task: its id, and the id of the
// task its row found (not Valid: the task is not the project's).
type readTaskItem interface {
	readID() pgtype.UUID
	readTask() pgtype.UUID
}

// readTaskList reads a page of a list under a task with query, and answers
// it under name, each row as view makes it.
func readTaskList[R any, V readTaskItem](r *http.Request, q url.Values, name string, query func(readTaskParams) ([]R, error), view func(R) V) (any, error) {
	p, err := readTaskPathOf(r)
	var page readPage
	if err == nil {
		page, err = readPageOf(q)
	}
	if err != nil {
		return nil, err
	}
	rows, err := query(readTaskParams{Task: p.task, After: page.after, PageLimit: page.limit(), Project: p.project})
	views := readMap(rows, view)
	if err == nil && len(views) > 0 && !views[0].readTask().Valid {
		err = p.noTask()
	}
	id := func(v V) pgtype.UUID { return v.readID() }
	if views, err = readOf(views, err, p.project, id); err != nil {
		return nil, err
	}
	views, next := readCut(views, page, id)
	return readListBody(name, views, next), nil
}

// statusView is a status row of a task. Its fields are
// store.ReadTaskStatusesRow's.
type statusView struct {
	TaskID    pgtype.UUID   `json:"-"`
	ID        pgtype.UUID   `json:"id"`
	VersionID pgtype.UUID   `json:"version"`
	StateID   pgtype.UUID   `json:"state"`
	Documents []pgtype.UUID `json:"documents"`
}

func (v statusView) readID() pgtype.UUID   { return v.ID }
func (v statusView) readTask() pgtype.UUID { return v.TaskID }

// getStatuses reads a page of a task's status rows, oldest first: its
// history.
func (s *Server) getStatuses(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, q url.Values) (any, error) {
		return readTaskList(r, q, "statuses", func(p readTaskParams) ([]store.ReadTaskStatusesRow, error) {
			return queries.ReadTaskStatuses(ctx, s.db, store.ReadTaskStatusesParams(p))
		}, func(row store.ReadTaskStatusesRow) statusView { return statusView(row) })
	}, readPageParams...)
}

// waitView is a wait of a task: closed, with the close's id (wait_close)
// and documents, or open, with a null wait_close. Its fields are
// store.ReadTaskWaitsRow's.
type waitView struct {
	TaskID         pgtype.UUID   `json:"-"`
	ID             pgtype.UUID   `json:"id"`
	Documents      []pgtype.UUID `json:"documents"`
	Closed         bool          `json:"closed"`
	CloseID        pgtype.UUID   `json:"wait_close"`
	CloseDocuments []pgtype.UUID `json:"wait_close_documents"`
}

func (v waitView) readID() pgtype.UUID   { return v.ID }
func (v waitView) readTask() pgtype.UUID { return v.TaskID }

// getWaits reads a page of a task's waits, oldest first.
func (s *Server) getWaits(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, q url.Values) (any, error) {
		return readTaskList(r, q, "waits", func(p readTaskParams) ([]store.ReadTaskWaitsRow, error) {
			return queries.ReadTaskWaits(ctx, s.db, store.ReadTaskWaitsParams(p))
		}, func(row store.ReadTaskWaitsRow) waitView { return waitView(row) })
	}, readPageParams...)
}

// dependencyChangeView is a change of one of a task's dependencies: add or
// remove. Its fields are store.ReadTaskDependencyChangesRow's.
type dependencyChangeView struct {
	TaskID    pgtype.UUID   `json:"-"`
	ID        pgtype.UUID   `json:"id"`
	DependsOn pgtype.UUID   `json:"depends_on"`
	Change    string        `json:"change"`
	Documents []pgtype.UUID `json:"documents"`
}

func (v dependencyChangeView) readID() pgtype.UUID   { return v.ID }
func (v dependencyChangeView) readTask() pgtype.UUID { return v.TaskID }

// getDependencyChanges reads a page of the changes of a task's own
// dependencies (those it depends on), oldest first.
func (s *Server) getDependencyChanges(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, q url.Values) (any, error) {
		return readTaskList(r, q, "dependency_changes", func(p readTaskParams) ([]store.ReadTaskDependencyChangesRow, error) {
			return queries.ReadTaskDependencyChanges(ctx, s.db, store.ReadTaskDependencyChangesParams(p))
		}, func(row store.ReadTaskDependencyChangesRow) dependencyChangeView { return dependencyChangeView(row) })
	}, readPageParams...)
}

// taskDocumentView is a document of a task.
type taskDocumentView struct {
	task pgtype.UUID
	documentView
}

func (v taskDocumentView) readID() pgtype.UUID   { return v.ID }
func (v taskDocumentView) readTask() pgtype.UUID { return v.task }

// getTaskDocuments reads a page of the documents attached to a task, in the
// order of their ids.
func (s *Server) getTaskDocuments(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, q url.Values) (any, error) {
		return readTaskList(r, q, "documents", func(p readTaskParams) ([]store.ReadTaskDocumentsRow, error) {
			return queries.ReadTaskDocuments(ctx, s.db, store.ReadTaskDocumentsParams(p))
		}, func(row store.ReadTaskDocumentsRow) taskDocumentView {
			return taskDocumentView{row.TaskID, documentView{row.ID, row.SchemaID, json.RawMessage(row.Content)}}
		})
	}, readPageParams...)
}
