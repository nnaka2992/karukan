package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const goal = `{"$schema": "https://json-schema.org/draft/2020-12/schema", "type": "object",
	"properties": {"goal": {"type": "string"}}, "required": ["goal"], "additionalProperties": false}`

func TestAContentSchemaIsRegistered(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	got := e.created(t, "/content-schemas", `{"schema": {"type": "object", "required": ["goal"]}, "target": "task"}`)
	var target, schema string
	if err := e.pool.QueryRow(t.Context(), "SELECT target::text, schema::text FROM content_schemas WHERE id = $1", got["id"]).Scan(&target, &schema); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || target != "task" || schema != `{"type": "object", "required": ["goal"]}` {
		t.Fatalf("answered %v; stored %s %s", got, target, schema)
	}
}

func TestAContentSchemaIsChecked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for body, code := range map[string]string{
		`{"schema": {}}`:                                  "MISSING_FIELD",
		`{"target": "task"}`:                              "MISSING_FIELD",
		`{"target": "document", "schema": {}}`:            "BAD_TARGET",
		`{"target": "task", "schema": {"type": "strng"}}`: "SCHEMA_INVALID",
		`{"target": "task", "schema": null}`:              "SCHEMA_INVALID",
		`{"target": "task", "schema": {"$schema": "http://json-schema.org/draft-07/schema#"}}`: "SCHEMA_INVALID",
		`{"target": "task", "schema": {"$ref": "file:///etc/hostname"}}`:                       "SCHEMA_INVALID",
		`{"target": "task", "schema": {}, "name": "x"}`:                                        "BAD_JSON",
		`{"target": 1, "schema": {}}`:                                                          "BAD_JSON",
		`null`:                                                                                 "BAD_JSON",
	} {
		e.post(t, "/content-schemas", newKey(), body).refused(t, 400, "invalid-request", code)
	}
	e.unchanged(t, map[string]int{})
	r := e.post(t, "/content-schemas", newKey(), `{"target": "task", "schema": {"type": "strng"}}`)
	if !strings.Contains(r.body, "metaschema") {
		t.Fatalf("SCHEMA_INVALID says %s", r.body)
	}
}

func TestEveryTargetIsTaken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, target := range []string{"workflow", "version", "project", "task", "status", "wait", "wait_close", "dependency_change"} {
		e.schema(t, target, `true`)
	}
}

// documents is the documents member of a request, made against schema.
func documents(schema string, contents ...string) string {
	var docs []string
	for i, c := range contents {
		docs = append(docs, `{"ref": "d`+string(rune('1'+i))+`", "schema_id": "`+schema+`", "content": `+c+`}`)
	}
	return `{"documents": [` + strings.Join(docs, ", ") + `]}`
}

// attachedTo checks that the documents of got are in the database with
// contents, in order, and attached to record by table.
func (e *env) attachedTo(t *testing.T, got map[string]any, table, column, record string, contents ...string) {
	t.Helper()
	docs, _ := got["documents"].(map[string]any)
	if len(docs) != len(contents) {
		t.Fatalf("documents %v", got)
	}
	for i, want := range contents {
		var content string
		if err := e.pool.QueryRow(t.Context(), `SELECT d.content::text FROM documents d JOIN `+table+` l ON l.document_id = d.id
			WHERE d.id = $1 AND l.`+column+` = $2`, docs["d"+string(rune('1'+i))], record).Scan(&content); err != nil || content != want {
			t.Fatalf("document d%d: %s, %v; want %s", i+1, content, err, want)
		}
	}
}

func TestAWorkflowAndAProjectAreMade(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, c := range []struct{ path, kind, table, column string }{
		{"/workflows", "workflow", "workflow_documents", "workflow_id"},
		{"/projects", "project", "project_documents", "project_id"},
	} {
		if got := e.created(t, c.path, `{}`); len(got) != 1 || got["id"] == nil {
			t.Fatalf("POST %s = %v", c.path, got)
		}
		schema := e.schema(t, c.kind, goal)
		got := e.created(t, c.path, documents(schema, `{"goal": "a"}`, `{"goal": "b"}`))
		e.attachedTo(t, got, c.table, c.column, got["id"].(string), `{"goal": "a"}`, `{"goal": "b"}`)
		if got := e.created(t, c.path, `{"documents": []}`); len(got) != 1 {
			t.Fatalf("POST %s = %v", c.path, got)
		}
	}
	if n := e.rows(t, "workflows") + e.rows(t, "projects"); n != 6 {
		t.Fatalf("%d records", n)
	}
}

func TestTheDocumentsAreChecked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	workflow := e.schema(t, "workflow", goal)
	project := e.schema(t, "project", goal)
	for _, path := range []string{"/workflows", "/projects", "/workflows/" + e.created(t, "/workflows", `{}`)["id"].(string) + "/documents"} {
		before := e.written(t)
		schema, other := workflow, project
		if path == "/projects" {
			schema, other = project, workflow
		}
		for body, code := range map[string]string{
			documents(other, `{"goal": "x"}`):                                 "DOCUMENT_TARGET_MISMATCH",
			documents(schema, `{"goal": "x"}`, `{"why": "x"}`):                "DOCUMENT_INVALID",
			documents(schema, `{"goal": 1}`):                                  "DOCUMENT_INVALID",
			documents("s1", `{"goal": "x"}`):                                  "BAD_ID",
			`{"documents": [{"ref": "d1", "schema_id": "` + schema + `"}]}`:   "MISSING_FIELD",
			`{"documents": [{"ref": "d1", "content": {}}]}`:                   "MISSING_FIELD",
			`{"documents": [{"schema_id": "` + schema + `", "content": {}}]}`: "MISSING_FIELD",
			`{"documents": [{"ref": "d1", "schema_id": "` + schema + `", "content": {"goal": "x"}}, {"ref": "d1", "schema_id": "` + schema + `", "content": {"goal": "y"}}]}`: "DUPLICATE_REF",
			`{"documents": {}}`: "BAD_JSON",
		} {
			e.post(t, path, newKey(), body).refused(t, 400, "invalid-request", code)
		}
		e.post(t, path, newKey(), documents(newKey(), `{"goal": "x"}`)).refused(t, 404, "not-found", "SCHEMA_NOT_FOUND")
		e.unchanged(t, before)
	}
}

// format is asserted: a date-time without an offset breaks RFC 3339.
func TestADocumentBreakingAFormatIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	schema := e.schema(t, "project", `{"properties": {"due": {"type": "string", "format": "date-time"}}}`)
	before := e.written(t)
	e.post(t, "/projects", newKey(), documents(schema, `{"due": "2026-06-10T09:00:00"}`)).refused(t, 400, "invalid-request", "DOCUMENT_INVALID")
	e.unchanged(t, before)
	e.created(t, "/projects", documents(schema, `{"due": "2026-06-10T09:00:00+09:00"}`))
}

func TestDocumentsAreAttachedToAWorkflow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	schema := e.schema(t, "workflow", goal)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	got := e.created(t, "/workflows/"+workflow+"/documents", documents(schema, `{"goal": "a"}`))
	if len(got) != 1 {
		t.Fatalf("answered %v", got)
	}
	e.attachedTo(t, got, "workflow_documents", "workflow_id", workflow, `{"goal": "a"}`)
	before := e.written(t)
	e.post(t, "/workflows/w1/documents", newKey(), documents(schema, `{"goal": "a"}`)).refused(t, 400, "invalid-request", "BAD_ID")
	e.post(t, "/workflows/"+workflow+"/documents", newKey(), `{}`).refused(t, 400, "invalid-request", "NO_DOCUMENTS")
	e.post(t, "/workflows/"+workflow+"/documents", newKey(), `{"documents": []}`).refused(t, 400, "invalid-request", "NO_DOCUMENTS")
	e.post(t, "/workflows/"+workflow+"/documents", newKey(), `[]`).refused(t, 400, "invalid-request", "BAD_JSON")
	e.post(t, "/workflows/"+newKey()+"/documents", newKey(), documents(schema, `{"goal": "a"}`)).refused(t, 404, "not-found", "WORKFLOW_NOT_FOUND")
	e.unchanged(t, before)
}

// A path's id is read in either case; the call names it in one.
func TestAPathIDIsReadInEitherCase(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	schema := e.schema(t, "workflow", goal)
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	key := newKey()
	body := documents(schema, `{"goal": "a"}`)
	first := e.post(t, "/workflows/"+strings.ToUpper(workflow)+"/documents", key, body)
	again := e.post(t, "/workflows/"+workflow+"/documents", key, body)
	if first.status != 201 || again.status != 201 || again.body != first.body {
		t.Fatalf("POST = %d %s, then %d %s", first.status, first.body, again.status, again.body)
	}
}

// A request's numbers are bounded (100 digits, an exponent within 400,
// float64's range), and jsonb refuses U+0000: such requests are 400s
// before the transaction. The numbers at the bounds are stored.
func TestDocumentsAreWhatJsonbHolds(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	schema := e.schema(t, "project", `true`)
	hundred := "9" + strings.Repeat("0", 99)
	for _, number := range []string{"1.7976931348623157e308", "-1e-400", "0e400", hundred, "0." + strings.Repeat("0", 98) + "1"} {
		e.created(t, "/projects", documents(schema, `[`+number+`]`))
	}
	before := e.written(t)
	for _, content := range []string{"[2e308]", "[1e401]", "[0e-401]", "[" + hundred + "0]", "[1e131071]", `{"\u0000": 1}`, `["\u0000"]`} {
		e.post(t, "/projects", newKey(), documents(schema, content)).refused(t, 400, "invalid-request", "BAD_JSON")
	}
	e.post(t, "/content-schemas", newKey(), `{"target": "task", "schema": {"const": "\u0000"}}`).refused(t, 400, "invalid-request", "BAD_JSON")
	e.post(t, "/content-schemas", newKey(), `{"target": "task", "schema": {"enum": [1e131071]}}`).refused(t, 400, "invalid-request", "BAD_JSON")
	e.unchanged(t, before)
}

// encoding/json takes a member's name in any case; the API takes the exact
// names.
func TestMembersAreNamedExactly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	schema := e.schema(t, "workflow", goal)
	for path, body := range map[string]string{
		"/wip-limits":      `{"MAX_WIP": 0}`,
		"/workflows":       `{"Documents": []}`,
		"/content-schemas": `{"Target": "task", "schema": {}}`,
		"/projects":        `{"documents": [{"ref": "d1", "schema_id": "` + schema + `", "Content": {"goal": "x"}}]}`,
	} {
		e.post(t, path, newKey(), body).refused(t, 400, "invalid-request", "BAD_JSON")
	}
	e.unchanged(t, map[string]int{"content_schemas": 1, "requests": 1})
}

// counting is the pool, counting the content schemas it reads.
type counting struct {
	*pgxpool.Pool
	reads atomic.Int32
}

func (c *counting) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "-- name: GetContentSchema ") {
		c.reads.Add(1)
	}
	return c.Pool.QueryRow(ctx, sql, args...)
}

// A request reads and compiles each content schema once, however many of
// its documents use it, and makes at most 100 documents.
func TestEachSchemaIsReadOncePerRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a, b := e.schema(t, "project", goal), e.schema(t, "project", `true`)
	db := &counting{Pool: e.pool}
	s := e.newServer(db)
	body := `{"documents": [` + strings.Join([]string{
		`{"ref": "d1", "schema_id": "` + a + `", "content": {"goal": "1"}}`,
		`{"ref": "d2", "schema_id": "` + b + `", "content": 2}`,
		`{"ref": "d3", "schema_id": "` + a + `", "content": {"goal": "3"}}`,
		`{"ref": "d4", "schema_id": "` + b + `", "content": 4}`,
		`{"ref": "d5", "schema_id": "` + a + `", "content": {"goal": "5"}}`,
	}, ", ") + `]}`
	if r := post(t, s, "/projects", newKey(), body); r.status != 201 || db.reads.Load() != 2 {
		t.Fatalf("POST = %v; %d schema reads", r, db.reads.Load())
	}
	var docs []string
	for i := range 101 {
		docs = append(docs, `{"ref": "d`+strconv.Itoa(i)+`", "schema_id": "`+b+`", "content": 1}`)
	}
	before := e.written(t)
	post(t, s, "/projects", newKey(), `{"documents": [`+strings.Join(docs, ", ")+`]}`).refused(t, 400, "invalid-request", "TOO_MANY_DOCUMENTS")
	e.unchanged(t, before)
}

// A registered schema that no longer compiles is karukan's error: 500.
func TestAStoredSchemaThatDoesNotCompileIsAnInternalError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var schema string
	if err := e.admin.QueryRow(t.Context(), `INSERT INTO content_schemas (target, schema) VALUES ('project', '{"type": "strng"}') RETURNING id::text`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	e.post(t, "/projects", newKey(), documents(schema, `{}`)).refused(t, 500, "internal", "")
	if !strings.Contains(e.logged.String(), "content schema "+schema+": ") {
		t.Fatalf("logged %s", e.logged)
	}
}

// A schema that unfolds too far is refused when it is registered: 21 $defs,
// each referring twice to the next, made each document take seconds.
func TestASchemaThatUnfoldsTooFarIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var defs []string
	for i := range 21 {
		defs = append(defs, fmt.Sprintf(`"d%d": {"allOf": [{"$ref": "#/$defs/d%d"}, {"$ref": "#/$defs/d%d"}]}`, i, i+1, i+1))
	}
	defs = append(defs, `"d21": {"type": "string"}`)
	e.post(t, "/content-schemas", newKey(), `{"target": "task", "schema": {"$ref": "#/$defs/d0", "$defs": {`+strings.Join(defs, ", ")+`}}}`).
		refused(t, 400, "invalid-request", "SCHEMA_TOO_COMPLEX")
	e.post(t, "/content-schemas", newKey(), `{"target": "task", "schema": {"$defs": {"x": {"$id": "urn:x", "$schema": "http://json-schema.org/draft-07/schema#"}}}}`).
		refused(t, 400, "invalid-request", "SCHEMA_INVALID")
	e.unchanged(t, map[string]int{})
}
