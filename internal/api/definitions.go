package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/contentschema"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/store"
)

// created is the answer of a call that makes a record: its id, and the ids
// of the documents the request made, by their refs.
type created struct {
	ID        pgtype.UUID            `json:"id"`
	Documents map[string]pgtype.UUID `json:"documents,omitempty"`
}

type contentSchemaRequest struct {
	Target *string         `json:"target"`
	Schema json.RawMessage `json:"schema"`
}

// createContentSchema registers a content schema: JSON Schema 2020-12,
// valid against the meta-schema (SCHEMA_INVALID), for documents of one
// kind of record (BAD_TARGET).
func (s *Server) createContentSchema(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, func(ctx context.Context, raw []byte) (write, error) {
		var req contentSchemaRequest
		content, err := request.Decode(raw, &req)
		if err == nil {
			err = checkContentSchema(req)
		}
		return write{name: "POST /content-schemas", content: content, body: func(ctx context.Context, tx pgx.Tx) (int, any, error) {
			made, err := queries.InsertContentSchema(ctx, tx, store.InsertContentSchemaParams{Target: *req.Target, Schema: req.Schema})
			return http.StatusCreated, created{ID: made}, err
		}}, err
	})
}

func checkContentSchema(req contentSchemaRequest) error {
	if req.Target == nil {
		return request.Missing("target")
	}
	if req.Schema == nil {
		return request.Missing("schema")
	}
	if !contentschema.IsTarget(*req.Target) {
		return problem.Invalid("BAD_TARGET", "target %q is not one of %s", *req.Target, strings.Join(contentschema.Targets(), ", "))
	}
	_, err := contentschema.Compile(req.Schema)
	if errors.Is(err, contentschema.ErrTooComplex) {
		return problem.Invalid("SCHEMA_TOO_COMPLEX", "%v", err)
	}
	if err != nil {
		return problem.Invalid("SCHEMA_INVALID", "%v", err)
	}
	return nil
}

type documentsRequest struct {
	Documents []request.Document `json:"documents"`
}

// createWorkflow makes a workflow, with the documents the request makes.
func (s *Server) createWorkflow(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, s.create("POST /workflows", "workflow", queries.InsertWorkflow, linkWorkflow))
}

// createProject makes a project, with the documents the request makes.
func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, s.create("POST /projects", "project", queries.InsertProject, linkProject))
}

// link attaches a document to a record.
type link func(ctx context.Context, tx pgx.Tx, record, document pgtype.UUID) error

// create is the call that makes a record of kind (insert), and the
// documents its request makes, attached to it (link).
func (s *Server) create(name, kind string, insert func(context.Context, store.DBTX) (pgtype.UUID, error), attach link) prepare {
	return func(ctx context.Context, raw []byte) (write, error) {
		var req documentsRequest
		content, err := request.Decode(raw, &req)
		if err != nil {
			return write{}, err
		}
		docs, err := s.documents(ctx, req.Documents, kind)
		return write{name: name, content: content, body: func(ctx context.Context, tx pgx.Tx) (int, any, error) {
			made, err := insert(ctx, tx)
			if err != nil {
				return 0, nil, err
			}
			ids, err := insertDocuments(ctx, tx, docs, made, attach)
			return http.StatusCreated, created{ID: made, Documents: ids}, err
		}}, err
	}
}

// attachWorkflowDocuments makes documents and attaches them to a workflow.
func (s *Server) attachWorkflowDocuments(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, func(ctx context.Context, raw []byte) (write, error) {
		workflow, err := request.ID("workflow", r.PathValue("workflow"))
		if err != nil {
			return write{}, err
		}
		var req documentsRequest
		content, err := request.Decode(raw, &req)
		if err == nil && len(req.Documents) == 0 {
			err = problem.Invalid("NO_DOCUMENTS", "documents must hold at least one document")
		}
		if err != nil {
			return write{}, err
		}
		docs, err := s.documents(ctx, req.Documents, "workflow")
		return write{name: "POST /workflows/" + workflow.String() + "/documents", content: content, body: workflowDocuments(workflow, docs)}, err
	})
}

// workflowDocuments is the call that attaches docs to workflow: a 404
// (WORKFLOW_NOT_FOUND) when it is not there.
func workflowDocuments(workflow pgtype.UUID, docs []request.Attached) func(context.Context, pgx.Tx) (int, any, error) {
	return func(ctx context.Context, tx pgx.Tx) (int, any, error) {
		found, err := queries.WorkflowExists(ctx, tx, workflow)
		if err == nil && !found {
			err = problem.NotFound("WORKFLOW_NOT_FOUND", "workflow %s is not there", workflow.String())
		}
		if err != nil {
			return 0, nil, err
		}
		ids, err := insertDocuments(ctx, tx, docs, workflow, linkWorkflow)
		return http.StatusCreated, attached{ids}, err
	}
}

// attached is the answer of a call that attaches documents: their ids, by
// their refs.
type attached struct {
	Documents map[string]pgtype.UUID `json:"documents"`
}

func linkWorkflow(ctx context.Context, tx pgx.Tx, record, document pgtype.UUID) error {
	return queries.InsertWorkflowDocument(ctx, tx, store.InsertWorkflowDocumentParams{WorkflowID: record, DocumentID: document})
}

func linkProject(ctx context.Context, tx pgx.Tx, record, document pgtype.UUID) error {
	return queries.InsertProjectDocument(ctx, tx, store.InsertProjectDocumentParams{ProjectID: record, DocumentID: document})
}

// documents checks the documents a definition call attaches to a record of
// kind: their shape, then each against its content schema (check).
func (s *Server) documents(ctx context.Context, docs []request.Document, kind string) ([]request.Attached, error) {
	uses := make(map[string][]string, len(docs))
	for _, d := range docs {
		uses[d.Ref] = []string{kind}
	}
	attached, err := request.Documents(docs, uses)
	if err != nil {
		return nil, err
	}
	return attached, s.checkAll(ctx, attached)
}

// checkAll checks each document against its content schema. A schema is
// read outside the transaction, since a registered schema never changes,
// and read and compiled once per request. A schema that is not there is a
// 404 (SCHEMA_NOT_FOUND).
func (s *Server) checkAll(ctx context.Context, attached []request.Attached) error {
	schemas := map[pgtype.UUID]*schema{}
	for i := range attached {
		if err := s.check(ctx, &attached[i], schemas); err != nil {
			return err
		}
	}
	return nil
}

// schema is a registered content schema, compiled.
type schema struct {
	target   string
	compiled *contentschema.Schema
}

// check checks a against its schema, which schemas keeps once it is read.
func (s *Server) check(ctx context.Context, a *request.Attached, schemas map[pgtype.UUID]*schema) error {
	sch, ok := schemas[a.Schema]
	if !ok {
		var err error
		if sch, err = s.schema(ctx, a); err != nil {
			return err
		}
		schemas[a.Schema] = sch
	}
	return a.Check(sch.target, sch.compiled)
}

// schema reads and compiles a's schema. A registered schema that does not
// compile is karukan's error, not the request's.
func (s *Server) schema(ctx context.Context, a *request.Attached) (*schema, error) {
	row, err := queries.GetContentSchema(ctx, s.db, a.Schema)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, problem.NotFound("SCHEMA_NOT_FOUND", "content schema %s of document %q is not there", a.Schema.String(), a.Ref)
	}
	if err != nil {
		return nil, err
	}
	compiled, err := contentschema.Compile(row.Schema)
	if err != nil {
		return nil, fmt.Errorf("content schema %s: %w", a.Schema.String(), err)
	}
	return &schema{row.Target, compiled}, nil
}

// insertDocuments writes documents, in the request's order, and attaches
// each to record; it returns their ids by their refs.
func insertDocuments(ctx context.Context, tx pgx.Tx, docs []request.Attached, record pgtype.UUID, attach link) (map[string]pgtype.UUID, error) {
	ids := make(map[string]pgtype.UUID, len(docs))
	for _, d := range docs {
		made, err := queries.InsertDocument(ctx, tx, store.InsertDocumentParams{SchemaID: d.Schema, Content: d.Content})
		if err == nil {
			err = attach(ctx, tx, record, made)
		}
		if err != nil {
			return nil, err
		}
		ids[d.Ref] = made
	}
	return ids, nil
}
