package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// list reads a search's path (a path of readListPath: with #ready, the
// ready tasks) as the service, with more members in its body (empty
// page_token members dropped), and returns its 200 answer.
func (s *readScene) list(path, more string) map[string]any {
	s.t.Helper()
	path, ready := strings.CutSuffix(path, "#ready")
	members := []string{}
	if ready {
		members = append(members, `"ready": true`)
	}
	if more = strings.ReplaceAll(more, `, "page_token": ""`, ""); more != "" {
		members = append(members, more)
	}
	r := post(s.t, s.server, path, "", "{"+strings.Join(members, ", ")+"}")
	var page map[string]any
	if r.status != http.StatusOK || json.Unmarshal([]byte(r.body), &page) != nil {
		s.t.Fatalf("POST %s %s = %d %s", path, more, r.status, r.body)
	}
	return page
}

// searched is the tasks the search of project's tasks with body finds,
// each without its documents.
func (s *readScene) searched(project pgtype.UUID, body string) []readJSON {
	s.t.Helper()
	r := post(s.t, s.server, "/projects/"+project.String()+"/tasks/search", "", body)
	var page struct {
		Tasks []readJSON `json:"tasks"`
	}
	if r.status != http.StatusOK || json.Unmarshal([]byte(r.body), &page) != nil {
		s.t.Fatalf("search %s: %d %s", body, r.status, r.body)
	}
	for _, task := range page.Tasks {
		delete(task, "documents")
	}
	return page.Tasks
}

// wantFound fails the test unless the search finds tasks, in their order.
func (s *readScene) wantFound(project pgtype.UUID, body string, tasks ...pgtype.UUID) {
	s.t.Helper()
	var got, want []string
	for _, task := range s.searched(project, body) {
		got = append(got, task["id"].(string))
	}
	for _, task := range tasks {
		want = append(want, task.String())
	}
	if !slices.Equal(got, want) {
		s.t.Fatalf("search %s found %v; want %v", body, got, want)
	}
}

// wantItems fails the test unless the search finds items, each as JSON.
func (s *readScene) wantItems(project pgtype.UUID, body string, items ...readJSON) {
	s.t.Helper()
	raw, _ := json.Marshal(append([]readJSON{}, items...))
	var want []readJSON
	_ = json.Unmarshal(raw, &want)
	if got := s.searched(project, body); !reflect.DeepEqual(got, want) && (len(got) != 0 || len(want) != 0) {
		gotRaw, _ := json.Marshal(got)
		s.t.Fatalf("search %s =\n%s\nwant\n%s", body, gotRaw, raw)
	}
}

// searchScene is a project's tasks with documents, for the searches.
type searchScene struct {
	*readScene
	project, version, state pgtype.UUID
	workflowID              pgtype.UUID
	pr, review, comment     pgtype.UUID // the content schemas
}

func newSearchScene(t *testing.T) *searchScene {
	e := newEnv(t)
	s := &searchScene{readScene: newReadScene(t, e)}
	states := s.states(2)
	s.workflowID = s.workflow()
	s.version = s.readScene.version(s.workflowID, readSceneVersion{states: states, initial: states[0], transitions: [][2]pgtype.UUID{{states[0], states[1]}}})
	s.state = states[0]
	s.project = s.readScene.project()
	s.pr, s.review, s.comment = s.schema("task"), s.schema("task"), s.schema("task")
	return s
}

// task is a new task of the scene's project with documents, each a schema
// and its content.
func (s *searchScene) task(docs ...any) pgtype.UUID {
	task := s.readScene.task(s.project, s.version, s.state)
	for i := 0; i < len(docs); i += 2 {
		s.attach("task_documents", task, s.document(docs[i].(pgtype.UUID), docs[i+1].(string)))
	}
	return task
}

// search posts a search to path and returns its 200 body.
func (s *searchScene) search(path, body string) map[string]any {
	s.t.Helper()
	r := post(s.t, s.server, path, "", body)
	if r.status != http.StatusOK {
		s.t.Fatalf("POST %s %s = %d %s", path, body, r.status, r.body)
	}
	return r.decode(s.t)
}

// found are the ids a task search finds.
func (s *searchScene) found(body string) []string {
	s.t.Helper()
	var ids []string
	for _, item := range s.search("/projects/"+s.project.String()+"/tasks/search", body)["tasks"].([]any) {
		ids = append(ids, item.(map[string]any)["id"].(string))
	}
	return ids
}

func (s *searchScene) want(body string, tasks ...pgtype.UUID) {
	s.t.Helper()
	want := []string{}
	for _, task := range tasks {
		want = append(want, task.String())
	}
	if got := s.found(body); !slices.Equal(append([]string{}, got...), want) {
		s.t.Errorf("%s found %v; want %v", body, got, want)
	}
}

func TestSearchFindsTasksByTheirDocuments(t *testing.T) {
	t.Parallel()
	s := newSearchScene(t)
	login := s.task(s.pr, `{"title": "Login のリダイレクト修正", "due": "2026-06-10T09:00:00+09:00", "tags": ["検索", "UI"], "url": "https://example.com/pr/1"}`,
		s.review, `{"reviewer": "alice"}`,
		s.comment, `{"author": "alice", "body": "LGTM"}`, s.comment, `{"author": "bob", "body": "要修正"}`)
	renamed := s.task(s.pr, `{"title": "ログインの修正", "due": "2026-06-01T00:00:00Z"}`, s.pr, `{"title": "認証の修正", "due": "2026-07-01T00:00:00Z"}`)
	other := s.task(s.pr, `{"title": "ﾛｸﾞｲﾝ画面", "description": "login"}`)
	s.commit()

	s.want(`{"query": {"field": "title", "contains": "login"}}`, login)
	s.want(`{"query": {"field": "title", "contains": "ＬＯＧＩＮ"}}`, login)
	s.want(`{"query": {"field": "title", "contains": "ログイン"}}`, renamed, other)
	s.want(`{"query": {"field": "url", "eq": "https://example.com/pr/1"}}`, login)
	s.want(`{"query": {"field": "url", "eq": "https://example.com/pr/"}}`)
	s.want(`{"query": {"field": "tags", "eq": "検索"}}`, login)
	s.want(`{"query": {"field": "title", "contains": "ログインの"}}`, renamed)
	s.want(`{"query": {"and": [{"field": "reviewer", "eq": "alice"}, {"field": "title", "contains": "login"}]}}`, login)
	s.want(`{"query": {"and": [{"field": "author", "eq": "alice"}, {"field": "body", "contains": "要修正"}]}}`, login)
	s.want(`{"query": {"same_document": {"and": [{"field": "author", "eq": "alice"}, {"field": "body", "contains": "要修正"}]}}}`)
	s.want(`{"query": {"not": {"schema": "`+s.review.String()+`"}}}`, renamed, other)
	s.want(`{"query": {"field": "due", "date-time": {"gte": "2026-06-01T00:00:00+09:00", "lt": "2026-06-05T00:00:00+09:00"}}}`, renamed)
	s.want(`{"query": {"not": {"field": "due", "exists": true}}}`, other)
	s.want(`{"sort": [{"field": "due", "date-time": "asc"}]}`, login, renamed, other)
	s.want(`{"sort": [{"field": "due", "date-time": "desc"}]}`, renamed, login, other)

	body := s.search("/projects/"+s.project.String()+"/tasks/search", `{"query": {"same_document": {"and": [{"field": "author", "eq": "bob"}]}}}`)
	raw, _ := json.Marshal(body)
	t.Log(string(raw))
}

// records adds four projects and four workflows, named web, api, Web app
// and batch, the projects ranked 0 to 3 and then api 9.
func (s *searchScene) records() (projects, workflows []pgtype.UUID) {
	about, workflowAbout := s.schema("project"), s.schema("workflow")
	for i, name := range []string{"web", "api", "Web app", "batch"} {
		p, w := s.readScene.project(), s.workflow()
		s.attach("project_documents", p, s.document(about, `{"name": "`+name+`", "rank": `+strconv.Itoa(i)+`}`))
		s.attach("workflow_documents", w, s.document(workflowAbout, `{"name": "`+name+`"}`))
		projects, workflows = append(projects, p), append(workflows, w)
	}
	s.attach("project_documents", projects[1], s.document(about, `{"rank": 9}`))
	s.commit()
	return projects, workflows
}

// ids are the ids of the items of the page, under key, of a search.
func (s *searchScene) ids(path, key, body string) []string {
	return readItemIDs(s.search(path, body)[key].([]any))
}

// wantIDs fails the test unless got are the ids of want.
func wantIDs(t *testing.T, what string, got []string, want ...pgtype.UUID) {
	t.Helper()
	if !slices.Equal(got, readStrings(want)) {
		t.Fatalf("%s: %v, want %v", what, got, readStrings(want))
	}
}

// Projects and workflows are searched as tasks are, by every document. The
// scene's project and workflow have no documents.
func TestSearchFindsProjectsAndWorkflows(t *testing.T) {
	t.Parallel()
	s := newSearchScene(t)
	projects, workflows := s.records()
	wantIDs(t, "web", s.ids("/projects/search", "projects", `{"query": {"field": "name", "contains": "web"}}`), projects[0], projects[2])
	// api's latest rank is 9; a project without one comes last.
	wantIDs(t, "by rank", s.ids("/projects/search", "projects", `{"sort": [{"field": "rank", "number": "desc"}]}`),
		projects[1], projects[3], projects[2], projects[0], s.project)
	wantIDs(t, "by name", s.ids("/workflows/search", "workflows", `{"query": {"not": {"field": "name", "eq": "api"}}, "sort": [{"field": "name", "string": "asc"}]}`),
		workflows[2], workflows[3], workflows[0], s.workflowID)
	// Each document says whether it met a condition outside not.
	page := s.search("/projects/search", `{"query": {"and": [{"field": "rank", "number": {"gte": 1}}, {"not": {"field": "name", "eq": "x"}}]}}`)
	docs := page["projects"].([]any)[0].(map[string]any)["documents"].([]any)
	if len(docs) != 2 || docs[0].(map[string]any)["matched"] != true || docs[1].(map[string]any)["matched"] != true {
		t.Fatalf("documents %v", docs)
	}
}

// A sort walks its pages by each record's latest value; a page token works
// with its own search only.
func TestASortedSearchIsPaged(t *testing.T) {
	t.Parallel()
	s := newSearchScene(t)
	projects, _ := s.records()
	wantIDs(t, "walked", readItemIDs(s.walk("/projects/search", "projects", 1)), append([]pgtype.UUID{s.project}, projects...)...)
	sorted := `"sort": [{"field": "rank", "number": "asc"}], "page_size": 2`
	var pages [][]string
	for token := ""; len(pages) == 0 || token != ""; {
		page := s.list("/projects/search", sorted+`, "page_token": "`+token+`"`)
		pages = append(pages, readItemIDs(page["projects"].([]any)))
		token, _ = page["next_page_token"].(string)
		if len(pages) == 1 {
			post(t, s.server, "/projects/search", "", `{"page_token": "`+token+`"}`).refused(t, 400, "invalid-request", "BAD_PAGE_TOKEN")
			post(t, s.server, "/workflows/search", "", `{`+sorted+`, "page_token": "`+token+`"}`).refused(t, 400, "invalid-request", "BAD_PAGE_TOKEN")
		}
	}
	wantIDs(t, "page 1", pages[0], projects[0], projects[2])
	wantIDs(t, "page 2", pages[1], projects[3], projects[1])
	wantIDs(t, "page 3", pages[2], s.project)
}

func TestSearchesCheckTheirRequests(t *testing.T) {
	t.Parallel()
	s := newSearchScene(t)
	s.task(s.pr, `{"title": "a"}`)
	s.commit()
	tasks := "/projects/" + s.project.String() + "/tasks/search"
	for _, c := range []struct {
		path, body string
		status     int
		code       string
	}{
		{tasks, `[]`, 400, "BAD_JSON"},
		{tasks, `{"q": {}}`, 400, "BAD_JSON"},
		{tasks, `{"query": {"field": "a", "eq": "\u0000"}}`, 400, "BAD_JSON"},
		{tasks, `{"query": {"field": "a"}}`, 400, "BAD_SEARCH"},
		{tasks, `{"sort": [{"field": "a"}]}`, 400, "BAD_SEARCH"},
		{tasks, `{"state": "s"}`, 400, "BAD_ID"},
		{tasks, `{"state": "` + s.state.String() + `", "ready": true}`, 400, "BAD_SEARCH"},
		{tasks, `{"page_size": 0}`, 400, "BAD_PAGE_SIZE"},
		{tasks, `{"page_token": "!"}`, 400, "BAD_PAGE_TOKEN"},
		{"/projects/p/tasks/search", `{}`, 400, "BAD_ID"},
		{"/projects/" + s.version.String() + "/tasks/search", `{}`, 404, "PROJECT_NOT_FOUND"},
		{"/projects/search", `{"state": "` + s.state.String() + `"}`, 400, "BAD_JSON"},
		{"/workflows/search", `{"ready": false}`, 400, "BAD_JSON"},
		{tasks, `{"query": {"or": [` + strings.Repeat(`{"field": "a", "eq": 1}, `, 100) + `{"field": "a", "eq": 1}]}}`, 400, "TOO_MANY_CONDITIONS"},
	} {
		typ := map[int]string{400: "invalid-request", 404: "not-found"}[c.status]
		post(t, s.server, c.path, "", c.body).refused(t, c.status, typ, c.code)
	}
	post(t, s.server, tasks, "", `{"query": {"field": "`+strings.Repeat("a", MaxBody)+`", "eq": 1}}`).refused(t, 413, "too-large", "BODY_TOO_LARGE")
	// state with ready false is the tasks in the state.
	if got := s.found(`{"state": "` + s.state.String() + `", "ready": false}`); len(got) != 1 {
		t.Fatalf("found %v", got)
	}
}

// A search that runs longer than its limit is a 422: the same search would
// again. One that the database fails is a 500.
func TestASlowOrFailedSearchIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	slow := e.newServer(e.pool)
	slow.searchTimeout = time.Nanosecond
	post(t, slow, "/projects/search", "", `{}`).refused(t, 422, "search-too-slow", "SEARCH_TOO_SLOW")
	e.created(t, "/workflows", `{}`)
	failed := errors.New("failed")
	for _, db := range []DB{
		searchFault{DB: e.pool, query: failed},
		searchFault{DB: e.pool, scan: failed},
		searchFault{DB: e.pool, rows: failed},
	} {
		post(t, e.newServer(db), "/workflows/search", "", `{}`).refused(t, 500, "internal", "")
	}
	e.exec(t, "REVOKE SELECT ON documents FROM karukan_service")
	post(t, e.server, "/projects/search", "", `{}`).refused(t, 500, "internal", "")
	if !strings.Contains(e.logged.String(), "permission denied") {
		t.Fatalf("logged %s", e.logged)
	}
	// Each search is logged with its time, and whether it failed.
	for _, line := range []string{"msg=search records=projects duration=", "error=true", "msg=search records=workflows duration="} {
		if !strings.Contains(e.logged.String(), line) {
			t.Fatalf("logged %s, without %q", e.logged, line)
		}
	}
	if strings.Contains(e.logged.String(), "error=false") {
		t.Fatalf("logged a search that did not fail as one that did: %s", e.logged)
	}
}

// searchFault is a database whose searches fail: the statement (query),
// a row's scan (scan), or the rows (rows).
type searchFault struct {
	DB
	query, scan, rows error
}

func (d searchFault) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if d.query != nil {
		return nil, d.query
	}
	r, err := d.DB.Query(ctx, sql, args...)
	return searchFaultRows{r, d}, err
}

type searchFaultRows struct {
	pgx.Rows
	d searchFault
}

func (r searchFaultRows) Scan(dest ...any) error {
	if r.d.scan != nil {
		return r.d.scan
	}
	return r.Rows.Scan(dest...)
}

func (r searchFaultRows) Err() error {
	if r.d.rows != nil {
		return r.d.rows
	}
	return r.Rows.Err()
}
