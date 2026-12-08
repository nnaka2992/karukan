package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/store"
)

// The reads (GET). Each one runs one SQL statement (db/queries/reads_*.sql)
// and takes no lock. At the default isolation level a statement reads one
// snapshot, so the answer is the records as one moment had them; two
// statements could read two moments, with a write committed in between.
// A record that is not there is a 404 found by the same statement.
//
// A list is read a page at a time, its items in the order of their ids,
// which is the order they were made (uuidv7). page_size is the most items a
// page has: readPageSize when it is not given, and readMaxPageSize when it
// is larger. A page that is not the last has a next_page_token, which the
// next request sends as page_token. The token is opaque: the base64url of
// the page's last id, so a page holds the items whose ids are greater. Rows
// are only ever added, so a token stays valid, and no walk gives an item
// twice. An item never leaves a project's tasks (with no state), nor a
// task's status rows, waits, dependency changes or documents: a walk of one
// of these gives each item committed before the walk began. A task can
// join or leave the ready tasks, or the tasks in a state, during a walk. An
// item whose id is below a page's last id but that commits after that page
// was read is on no later page: a writer makes the id before it commits.

const (
	readPageSize    = 100
	readMaxPageSize = 1000
)

// readPageParams are the query parameters of a list.
var readPageParams = []string{"page_size", "page_token"}

// readRoutes are the reads' routes.
func (s *Server) readRoutes() []route {
	return []route{
		{"GET /projects/{project}", s.getProject},
		{"GET /projects/{project}/ready-tasks", s.getReadyTasks},
		{"GET /projects/{project}/wip", s.getProjectWIP},
		{"GET /wip", s.getGlobalWIP},
		{"GET /projects/{project}/tasks", s.getTasks},
		{"GET /projects/{project}/tasks/{task}", s.getTask},
		{"GET /projects/{project}/tasks/{task}/statuses", s.getStatuses},
		{"GET /projects/{project}/tasks/{task}/waits", s.getWaits},
		{"GET /projects/{project}/tasks/{task}/dependency-changes", s.getDependencyChanges},
		{"GET /projects/{project}/tasks/{task}/documents", s.getTaskDocuments},
		{"GET /documents/{document}", s.getDocument},
		{"GET /content-schemas/{schema}", s.getContentSchema},
		{"GET /workflows/{workflow}", s.getWorkflow},
		{"GET /workflows/{workflow}/versions/{version}", s.getVersion},
	}
}

// reader reads what a GET answers; q holds only the query parameters the
// read takes.
type reader func(ctx context.Context, q url.Values) (any, error)

// serveRead answers a GET: get's value as JSON, or its error as a problem.
// The query may hold the parameters in names, each once (BAD_QUERY).
func (s *Server) serveRead(w http.ResponseWriter, r *http.Request, get reader, names ...string) {
	q, err := readQuery(r.URL.RawQuery, names)
	var v any
	if err == nil {
		v, err = get(r.Context(), q)
	}
	if err != nil {
		reply(w, refusal(s.readProblem(r.Context(), err)))
		return
	}
	body, _ := json.Marshal(v) // ids, numbers, strings and the database's JSON: never fails
	reply(w, call.Response{Status: http.StatusOK, Body: body})
}

// readDetails are the details of a read's 500 and 503, which
// problem.From's details give for writes.
var readDetails = map[int]string{
	http.StatusInternalServerError: "the read failed",
	http.StatusServiceUnavailable:  "the read failed for now; send it again",
}

// readProblem is the problem of a read that err stopped. A 500 or a 503 is
// logged.
func (s *Server) readProblem(ctx context.Context, err error) *problem.Problem {
	p := problem.From(err)
	if detail, ok := readDetails[p.Status]; ok {
		s.runner.Log.ErrorContext(ctx, "read failed", "status", p.Status, "error", err)
		p.Detail = detail
	}
	return p
}

// readQuery reads a GET's query: the parameters in names, each at most once
// (BAD_QUERY). An empty value is the same as none.
func readQuery(raw string, names []string) (url.Values, error) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return nil, problem.Invalid("BAD_QUERY", "the query cannot be read: %v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(q)) {
		if !slices.Contains(names, name) {
			return nil, problem.Invalid("BAD_QUERY", "this read takes no parameter %q", name)
		}
		if len(q[name]) > 1 {
			return nil, problem.Invalid("BAD_QUERY", "%s is given %d times; a parameter is given at most once", name, len(q[name]))
		}
	}
	return q, nil
}

// readPage is the page of a list a request asks for.
type readPage struct {
	size int32
	// after is the last id of the page before; not Valid on the first page.
	after pgtype.UUID
}

// limit is how many items a page's query reads: one more than the page
// shows, to know whether there is a next page.
func (p readPage) limit() int32 { return p.size + 1 }

// readPageOf reads a list's page_size and page_token.
func readPageOf(q url.Values) (readPage, error) {
	size, err := readPageSizeOf(q.Get("page_size"))
	if err != nil {
		return readPage{}, err
	}
	after, err := readAfter(q.Get("page_token"))
	return readPage{size: size, after: after}, err
}

// readPageSizeOf reads page_size: a whole number from 1 (BAD_PAGE_SIZE).
func readPageSizeOf(s string) (int32, error) {
	if s == "" {
		return readPageSize, nil
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n == 0 {
		return 0, problem.Invalid("BAD_PAGE_SIZE", "page_size is %q; it is a whole number from 1", s)
	}
	return int32(min(n, readMaxPageSize)), nil
}

// readToken is the page_token of the page after the one whose last id is
// last.
func readToken(last pgtype.UUID) string {
	return base64.RawURLEncoding.EncodeToString(last.Bytes[:])
}

// readAfter reads a page_token: the unpadded base64url of 16 bytes, as
// readToken makes it (BAD_PAGE_TOKEN). The bytes are taken as an id.
func readAfter(token string) (pgtype.UUID, error) {
	if token == "" {
		return pgtype.UUID{}, nil
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != len(pgtype.UUID{}.Bytes) {
		return pgtype.UUID{}, problem.Invalid("BAD_PAGE_TOKEN", "page_token %q is not the unpadded base64url of 16 bytes", token)
	}
	return pgtype.UUID{Bytes: [16]byte(raw), Valid: true}, nil
}

// readCut is a page of the items a list's query read, which are one more
// than the page shows when there is a next page: the page's items, and the
// next page's token ("" on the last page).
func readCut[T any](items []T, p readPage, id func(T) pgtype.UUID) ([]T, string) {
	if len(items) <= int(p.size) {
		return items, ""
	}
	return items[:p.size], readToken(id(items[p.size-1]))
}

// readOf is the items of a list under a project, from its query's rows: no
// row, the project is not there; one row with no item (its id not Valid),
// the page is empty.
func readOf[R any](rows []R, err error, project pgtype.UUID, id func(R) pgtype.UUID) ([]R, error) {
	if err == nil && len(rows) == 0 {
		err = readNoProject(project)
	}
	if err != nil {
		return nil, err
	}
	if !id(rows[0]).Valid {
		return rows[:0], nil
	}
	return rows, nil
}

// readFound is err of a read of one record, whose absence (pgx.ErrNoRows)
// is missing.
func readFound(err, missing error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return missing
	}
	return err
}

func readNoProject(project pgtype.UUID) error {
	return problem.NotFound("PROJECT_NOT_FOUND", "project %s is not there", project.String())
}

// readListBody is a page of a list: its items under the list's name, and
// next_page_token when there is a next page.
func readListBody(name string, items any, next string) map[string]any {
	body := map[string]any{name: items}
	if next != "" {
		body["next_page_token"] = next
	}
	return body
}

// readMap is the views of rows.
func readMap[R, V any](rows []R, view func(R) V) []V {
	views := make([]V, len(rows))
	for i, row := range rows {
		views[i] = view(row)
	}
	return views
}

// projectView is a project. Its fields are store.ReadProjectRow's.
type projectView struct {
	ID        pgtype.UUID   `json:"id"`
	Documents []pgtype.UUID `json:"documents"`
}

// getProject reads a project: its documents' ids.
func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, _ url.Values) (any, error) {
		project, err := request.ID("project", r.PathValue("project"))
		if err != nil {
			return nil, err
		}
		row, err := queries.ReadProject(ctx, s.db, project)
		return projectView(row), readFound(err, readNoProject(project))
	})
}

// getReadyTasks reads a page of a project's ready tasks: the ids of the
// tasks in their current version's initial state whose current dependencies
// are each in a finished state of their own current version, in the order
// the tasks were made.
func (s *Server) getReadyTasks(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, q url.Values) (any, error) {
		project, page, err := readProjectPage(r, q)
		if err != nil {
			return nil, err
		}
		ids, err := queries.ReadReadyTasks(ctx, s.db, store.ReadReadyTasksParams{Project: project, After: page.after, PageLimit: page.limit()})
		self := func(id pgtype.UUID) pgtype.UUID { return id }
		if ids, err = readOf(ids, err, project, self); err != nil {
			return nil, err
		}
		ids, next := readCut(ids, page, self)
		return readListBody("tasks", ids, next), nil
	}, readPageParams...)
}

// readProjectPage reads the project a list's path names and the page its
// query asks for.
func readProjectPage(r *http.Request, q url.Values) (pgtype.UUID, readPage, error) {
	project, err := request.ID("project", r.PathValue("project"))
	if err != nil {
		return project, readPage{}, err
	}
	page, err := readPageOf(q)
	return project, page, err
}

// wipView is a WIP count and its limit (null: none). Its fields are
// store.ReadProjectWIPRow's and store.ReadGlobalWIPRow's.
type wipView struct {
	Count  int64       `json:"count"`
	MaxWip pgtype.Int4 `json:"limit"`
}

// getProjectWIP reads a project's WIP: how many of its tasks are in a state
// their current version counts, and the project's limit now.
func (s *Server) getProjectWIP(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, _ url.Values) (any, error) {
		project, err := request.ID("project", r.PathValue("project"))
		if err != nil {
			return nil, err
		}
		row, err := queries.ReadProjectWIP(ctx, s.db, project)
		return wipView(row), readFound(err, readNoProject(project))
	})
}

// getGlobalWIP reads the WIP of all of karukan, as getProjectWIP reads a
// project's.
func (s *Server) getGlobalWIP(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, _ url.Values) (any, error) {
		row, err := queries.ReadGlobalWIP(ctx, s.db)
		return wipView(row), err
	})
}

// documentView is a document: its content is the client's JSON.
type documentView struct {
	ID       pgtype.UUID     `json:"id"`
	SchemaID pgtype.UUID     `json:"schema_id"`
	Content  json.RawMessage `json:"content"`
}

// getDocument reads a document: its content and its content schema's id.
func (s *Server) getDocument(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, _ url.Values) (any, error) {
		document, err := request.ID("document", r.PathValue("document"))
		if err != nil {
			return nil, err
		}
		row, err := queries.ReadDocument(ctx, s.db, document)
		missing := problem.NotFound("DOCUMENT_NOT_FOUND", "document %s is not there", document.String())
		return documentView{document, row.SchemaID, row.Content}, readFound(err, missing)
	})
}

// contentSchemaView is a content schema: the kind of record its documents
// are for, and the JSON Schema.
type contentSchemaView struct {
	ID     pgtype.UUID     `json:"id"`
	Target string          `json:"target"`
	Schema json.RawMessage `json:"schema"`
}

// getContentSchema reads a content schema.
func (s *Server) getContentSchema(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, _ url.Values) (any, error) {
		schema, err := request.ID("schema", r.PathValue("schema"))
		if err != nil {
			return nil, err
		}
		row, err := queries.GetContentSchema(ctx, s.db, schema)
		missing := problem.NotFound("SCHEMA_NOT_FOUND", "content schema %s is not there", schema.String())
		return contentSchemaView{schema, row.Target, row.Schema}, readFound(err, missing)
	})
}

// workflowView is a workflow: its documents' ids and its versions' ids,
// oldest first. Its fields are store.ReadWorkflowRow's.
type workflowView struct {
	ID        pgtype.UUID   `json:"id"`
	Documents []pgtype.UUID `json:"documents"`
	Versions  []pgtype.UUID `json:"versions"`
}

// getWorkflow reads a workflow.
func (s *Server) getWorkflow(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, _ url.Values) (any, error) {
		workflow, err := request.ID("workflow", r.PathValue("workflow"))
		if err != nil {
			return nil, err
		}
		row, err := queries.ReadWorkflow(ctx, s.db, workflow)
		return workflowView(row), readFound(err, readNoWorkflow(workflow))
	})
}

func readNoWorkflow(workflow pgtype.UUID) error {
	return problem.NotFound("WORKFLOW_NOT_FOUND", "workflow %s is not there", workflow.String())
}

// versionView is a version's whole definition, in the shape a version is
// registered with: states with their names, transitions as [from, to]
// pairs, conditions as {state, relation}, and the sets of states as ids.
// max_depth is null when the depth has no limit.
type versionView struct {
	ID                      pgtype.UUID     `json:"id"`
	Workflow                pgtype.UUID     `json:"workflow"`
	InitialState            pgtype.UUID     `json:"initial_state"`
	States                  json.RawMessage `json:"states"`
	Transitions             json.RawMessage `json:"transitions"`
	Conditions              json.RawMessage `json:"conditions"`
	BlockedStates           []pgtype.UUID   `json:"blocked_states"`
	FinishedStates          []pgtype.UUID   `json:"finished_states"`
	WIPStates               []pgtype.UUID   `json:"wip_states"`
	MaxDepth                pgtype.Int4     `json:"max_depth"`
	SiblingOnlyDependencies bool            `json:"sibling_only_dependencies"`
	Documents               []pgtype.UUID   `json:"documents"`
}

// getVersion reads a version of a workflow.
func (s *Server) getVersion(w http.ResponseWriter, r *http.Request) {
	s.serveRead(w, r, func(ctx context.Context, _ url.Values) (any, error) {
		workflow, err := request.ID("workflow", r.PathValue("workflow"))
		var version pgtype.UUID
		if err == nil {
			version, err = request.ID("version", r.PathValue("version"))
		}
		if err != nil {
			return nil, err
		}
		row, err := queries.ReadVersion(ctx, s.db, store.ReadVersionParams{Workflow: workflow, Version: version})
		if err == nil && !row.ID.Valid {
			err = problem.NotFound("VERSION_NOT_FOUND", "version %s is not one of workflow %s", version.String(), workflow.String())
		}
		return versionView{row.ID, workflow, row.InitialState, row.States, row.Transitions, row.Conditions, row.BlockedStates,
			row.FinishedStates, row.WipStates, row.MaxDepth, row.SiblingOnlyDependencies, row.Documents}, readFound(err, readNoWorkflow(workflow))
	})
}
