package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/call"
	"github.com/nnaka2992/karukan/internal/idempotency"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/search"
)

// The searches (POST .../search): records found by their documents
// (internal/search), each with all its documents, a page at a time. A
// search reads and writes nothing else, so it takes no Idempotency-Key. It
// runs one SQL statement, as a read does, within searchTimeout; a search
// that runs longer is a 422 (/problems/search-too-slow), and each search's
// time is logged.
//
// A page token is the page's last record and a digest of the search, so it
// is refused with another search (BAD_PAGE_TOKEN). The next page is the
// records after that one in the search's order, its sort values read anew:
// records are only ever added, so the record is always there. A record's
// sort values change when a document is attached to it, so a walk with a
// sort can give a record twice, or miss one, when documents are attached
// during the walk.

// searchTimeout is how long a search may run.
const searchTimeout = 10 * time.Second

// readyTask is the condition a task (t, its current status c) meets when
// it is ready (docs/concepts.md): in its current version's initial state,
// each current dependency in a finished state of the dependency's own
// current version.
const readyTask = "EXISTS (SELECT FROM versions AS v WHERE v.id = c.version_id AND v.initial_state = c.state_id) AND NOT EXISTS (" +
	"SELECT FROM dependency_changes AS d CROSS JOIN LATERAL (SELECT s.version_id, s.state_id FROM task_status AS s " +
	"WHERE s.task_id = d.depends_on ORDER BY s.id DESC LIMIT 1) AS o WHERE d.task_id = t.id AND d.change = 'add' " +
	"AND NOT EXISTS (SELECT FROM dependency_changes AS l WHERE l.task_id = d.task_id AND l.depends_on = d.depends_on AND l.id > d.id) " +
	"AND NOT EXISTS (SELECT FROM finished_states AS f WHERE f.version_id = o.version_id AND f.state_id = o.state_id))"

// searchKind is a kind of record a search finds.
type searchKind struct {
	// name is the list's member in the response.
	name   string
	target search.Target
	// from is the records (alias t) and what their items show; columns
	// are those items, the id first.
	from    string
	columns []string
}

// taskFrom is the task search's records: each task with its latest status
// row (c), its parent and an open wait. A constant: Go's coverage has no
// block for a variable's initialiser, so its mutants could not run.
const taskFrom = "tasks AS t CROSS JOIN LATERAL (SELECT s.id, s.version_id, s.state_id FROM task_status AS s WHERE s.task_id = t.id ORDER BY s.id DESC LIMIT 1) AS c " +
	"LEFT JOIN task_parents AS tp ON tp.task_id = t.id " +
	"LEFT JOIN LATERAL (SELECT w.id FROM waits AS w WHERE w.task_id = t.id AND NOT EXISTS (SELECT FROM wait_closes AS x WHERE x.wait_id = w.id) LIMIT 1) AS ow ON true"

var (
	taskSearch = searchKind{
		name:    "tasks",
		target:  search.Target{Link: "task_documents", Column: "task_id"},
		from:    taskFrom,
		columns: []string{"t.id", "t.workflow_id", "c.id", "c.version_id", "c.state_id", "tp.parent_id", "ow.id IS NOT NULL"},
	}
	projectSearch = searchKind{
		name:    "projects",
		target:  search.Target{Link: "project_documents", Column: "project_id"},
		from:    "projects AS t",
		columns: []string{"t.id"},
	}
	workflowSearch = searchKind{
		name:    "workflows",
		target:  search.Target{Link: "workflow_documents", Column: "workflow_id"},
		from:    "workflows AS t",
		columns: []string{"t.id"},
	}
)

// searchBody is a search's body. state and ready are the task search's
// only.
type searchBody struct {
	Query     json.RawMessage `json:"query"`
	Sort      json.RawMessage `json:"sort"`
	State     *string         `json:"state"`
	Ready     *bool           `json:"ready"`
	PageSize  *int64          `json:"page_size"`
	PageToken *string         `json:"page_token"`
}

// searchRequest is a search's body, read and checked.
type searchRequest struct {
	search *search.Search
	state  pgtype.UUID
	ready  bool
	size   int32
	// after is the last record of the page before; not Valid on the first.
	after  pgtype.UUID
	digest [8]byte
}

// searchTaskItem is a task a search found: a task list's item, with its
// documents.
type searchTaskItem struct {
	taskItemView
	Documents json.RawMessage `json:"documents"`
}

// searchItem is a project or a workflow a search found.
type searchItem struct {
	ID        pgtype.UUID     `json:"id"`
	Documents json.RawMessage `json:"documents"`
}

// searchTasks searches a project's tasks.
func (s *Server) searchTasks(w http.ResponseWriter, r *http.Request) {
	s.serveSearch(w, r, taskSearch, func(row pgx.Rows) (any, pgtype.UUID, error) {
		var t searchTaskItem
		var wait pgtype.Bool // NULL on the one row of a page without tasks
		err := row.Scan(&t.ID, &t.WorkflowID, &t.StatusID, &t.VersionID, &t.StateID, &t.ParentID, &wait, &t.Documents)
		t.HasOpenWait = wait.Bool
		return t, t.ID, err
	})
}

// searchProjects searches the projects.
func (s *Server) searchProjects(w http.ResponseWriter, r *http.Request) {
	s.serveSearch(w, r, projectSearch, scanSearchItem)
}

// searchWorkflows searches the workflows.
func (s *Server) searchWorkflows(w http.ResponseWriter, r *http.Request) {
	s.serveSearch(w, r, workflowSearch, scanSearchItem)
}

func scanSearchItem(row pgx.Rows) (any, pgtype.UUID, error) {
	var item searchItem
	err := row.Scan(&item.ID, &item.Documents)
	return item, item.ID, err
}

// serveSearch answers a search of kind: its items as scan reads each row.
func (s *Server) serveSearch(w http.ResponseWriter, r *http.Request, kind searchKind, scan func(pgx.Rows) (any, pgtype.UUID, error)) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
	body, err := s.search(r, kind, scan)
	if err != nil {
		reply(w, refusal(s.readProblem(r.Context(), err)))
		return
	}
	raw, _ := json.Marshal(body) // ids, booleans and the database's JSON: never fails
	reply(w, call.Response{Status: http.StatusOK, Body: raw})
}

// search reads a search's request, runs it and makes its body.
func (s *Server) search(r *http.Request, kind searchKind, scan func(pgx.Rows) (any, pgtype.UUID, error)) (any, error) {
	var project pgtype.UUID
	var err error
	if kind.name == taskSearch.name {
		project, err = request.ID("project", r.PathValue("project"))
	}
	if err != nil {
		return nil, err
	}
	raw, err := read(r)
	if err != nil {
		return nil, err
	}
	req, err := readSearch(raw, kind, project)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.searchTimeout)
	defer cancel()
	start := time.Now()
	items, next, err := runSearch(ctx, s.db, kind, project, req, scan)
	s.runner.Log.InfoContext(r.Context(), "search", "records", kind.name, "duration", time.Since(start), "error", err != nil)
	if errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil {
		err = problem.SearchTooSlow(s.searchTimeout)
	}
	if err != nil {
		return nil, err
	}
	return readListBody(kind.name, items, searchToken(next, req.digest)), nil
}

// readSearch reads a search's body.
func readSearch(raw []byte, kind searchKind, project pgtype.UUID) (searchRequest, error) {
	body, err := readSearchBody(raw, kind)
	if err != nil {
		return searchRequest{}, err
	}
	query, _ := idempotency.Parse(nullable(body.Query)) // Decode read it
	sort, _ := idempotency.Parse(nullable(body.Sort))
	q, err := search.Parse(query, sort)
	if err != nil {
		return searchRequest{}, err
	}
	req := searchRequest{search: q, size: readPageSize, ready: body.Ready != nil && *body.Ready}
	if body.State != nil {
		if req.state, err = request.ID("state", *body.State); err != nil {
			return searchRequest{}, err
		}
	}
	req.digest = q.Digest(kind.name, project.String(), req.state.String(), fmt.Sprint(req.ready))
	return req, req.page(body)
}

// readSearchBody decodes a search's body: state and ready are the task
// search's, and go one without the other.
func readSearchBody(raw []byte, kind searchKind) (searchBody, error) {
	var body searchBody
	if _, err := request.Decode(raw, &body); err != nil {
		return searchBody{}, err
	}
	if (body.State != nil || body.Ready != nil) && kind.name != taskSearch.name {
		return searchBody{}, problem.Invalid("BAD_JSON", "state and ready are a task search's only")
	}
	if body.State != nil && body.Ready != nil && *body.Ready {
		return searchBody{}, problem.Invalid("BAD_SEARCH", "state and ready do not go together: a ready task is in its version's initial state")
	}
	return body, nil
}

// page reads the body's page_size and page_token into r.
func (r *searchRequest) page(body searchBody) error {
	if body.PageSize != nil {
		if *body.PageSize < 1 {
			return problem.Invalid("BAD_PAGE_SIZE", "page_size is %d; it is a whole number from 1", *body.PageSize)
		}
		r.size = int32(min(*body.PageSize, readMaxPageSize))
	}
	var err error
	if body.PageToken != nil {
		r.after, err = searchAfter(*body.PageToken, r.digest)
	}
	return err
}

// nullable is a member's JSON, null when it is absent.
func nullable(raw json.RawMessage) []byte {
	if raw == nil {
		return []byte("null")
	}
	return raw
}

// searchToken is the page_token of the page after the one whose last
// record is last ("" when there is none): the base64url of its id and the
// search's digest.
func searchToken(last pgtype.UUID, digest [8]byte) string {
	if !last.Valid {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(append(last.Bytes[:], digest[:]...))
}

// searchAfter reads a page_token of the search whose digest is digest
// (BAD_PAGE_TOKEN).
func searchAfter(token string, digest [8]byte) (pgtype.UUID, error) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 24 || [8]byte(raw[16:]) != digest {
		return pgtype.UUID{}, problem.Invalid("BAD_PAGE_TOKEN", "page_token %q is not a token of this search", token)
	}
	return pgtype.UUID{Bytes: [16]byte(raw[:16]), Valid: true}, nil
}

// runSearch runs a search: a page's items, and the last one's id when
// there is a next page.
func runSearch(ctx context.Context, db DB, kind searchKind, project pgtype.UUID, req searchRequest, scan func(pgx.Rows) (any, pgtype.UUID, error)) ([]any, pgtype.UUID, error) {
	a := &search.Args{}
	rows, err := db.Query(ctx, searchStatement(kind, project, req, a), a.Values()...)
	if err != nil {
		return nil, pgtype.UUID{}, err
	}
	defer rows.Close()
	items, ids, read := []any{}, []pgtype.UUID{}, false
	for rows.Next() {
		read = true
		item, id, err := scan(rows)
		if err != nil {
			return nil, pgtype.UUID{}, err
		}
		if id.Valid {
			items, ids = append(items, item), append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, pgtype.UUID{}, err
	}
	if !read && kind.name == taskSearch.name {
		return nil, pgtype.UUID{}, readNoProject(project)
	}
	if len(items) <= int(req.size) {
		return items, pgtype.UUID{}, nil
	}
	return items[:req.size], ids[req.size-1], nil
}

// searchStatement is the SQL of a search of kind, its arguments added to
// a. The page's records are those of kind.from (alias t) that meet the
// query, in its order; the outer statement adds each one's documents. The
// task search reads the project's row: a project that is not there gives
// no row, and a page without tasks one row of NULLs.
func searchStatement(kind searchKind, project pgtype.UUID, req searchRequest, a *search.Args) string {
	q := req.search
	keys := q.Keys(kind.target, "t.id", a)
	cols := make([]string, len(keys))
	for i := range keys {
		cols[i] = fmt.Sprintf("sk.s%d", i)
	}
	// Without keys, (SELECT) is one row of no columns.
	from := kind.from + " CROSS JOIN LATERAL (SELECT " + aliased(keys, "s") + ") AS sk"
	anchor, conds := searchConditions(kind, req, a, cols)
	selected := append(slices.Clone(kind.columns), cols...)
	page := fmt.Sprintf("SELECT %s FROM %s%s WHERE %s ORDER BY %s LIMIT %d",
		aliased(selected, "c"), from, anchor, strings.Join(conds, " AND "), q.Order(cols, "t.id"), req.size+1)
	docs := fmt.Sprintf("SELECT jsonb_agg(jsonb_build_object('id', d.id, 'schema_id', d.schema_id, 'content', d.content, 'matched', %s) ORDER BY d.id) AS documents "+
		"FROM %s AS l JOIN documents AS d ON d.id = l.document_id WHERE l.%s = r.c0", q.Matched("d", a), kind.target.Link, kind.target.Column)
	out := make([]string, len(selected))
	for i := range out {
		out[i] = fmt.Sprintf("r.c%d", i)
	}
	order := q.Order(out[len(kind.columns):], "r.c0")
	shown := strings.Join(out[:len(kind.columns)], ", ")
	if kind.name != taskSearch.name {
		return fmt.Sprintf("SELECT %s, COALESCE(docs.documents, '[]') FROM (%s) AS r LEFT JOIN LATERAL (%s) AS docs ON true ORDER BY %s",
			shown, page, docs, order)
	}
	return fmt.Sprintf("SELECT %s, COALESCE(docs.documents, '[]') FROM projects AS p LEFT JOIN LATERAL (%s) AS r ON true "+
		"LEFT JOIN LATERAL (%s) AS docs ON true WHERE p.id = %s::uuid ORDER BY %s", shown, page, docs, a.Add(project), order)
}

// searchConditions are the conditions a record of a search's page meets,
// cols being its sort values, and what the page's FROM adds to read the
// page token's record (its sort values, an).
func searchConditions(kind searchKind, req searchRequest, a *search.Args, cols []string) (string, []string) {
	q := req.search
	conds := []string{q.Where(kind.target, "t.id", a)}
	if kind.name == taskSearch.name {
		conds = append(conds, "t.project_id = p.id")
	}
	if req.state.Valid {
		conds = append(conds, "c.state_id = "+a.Add(req.state)+"::uuid")
	}
	if req.ready {
		conds = append(conds, readyTask)
	}
	if !req.after.Valid {
		return "", conds
	}
	anchor := a.Add(req.after) + "::uuid"
	anchors := q.Keys(kind.target, anchor, a)
	names := make([]string, len(anchors))
	for i := range anchors {
		names[i] = fmt.Sprintf("an.a%d", i)
	}
	return " CROSS JOIN (SELECT " + aliased(anchors, "a") + ") AS an", append(conds, q.After(cols, names, "t.id", anchor))
}

// aliased is exprs, each named prefix and its index.
func aliased(exprs []string, prefix string) string {
	parts := make([]string, len(exprs))
	for i, e := range exprs {
		parts[i] = fmt.Sprintf("%s AS %s%d", e, prefix, i)
	}
	return strings.Join(parts, ", ")
}
