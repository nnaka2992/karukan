-- Definitions: content schemas, workflows and projects, and their documents.

-- name: InsertContentSchema :one
INSERT INTO content_schemas (target, schema)
VALUES (sqlc.arg(target)::text::content_target, sqlc.arg(schema))
RETURNING id;

-- name: GetContentSchema :one
SELECT target::text AS target, schema FROM content_schemas WHERE id = sqlc.arg(id);

-- name: InsertWorkflow :one
INSERT INTO workflows DEFAULT VALUES RETURNING id;

-- name: WorkflowExists :one
SELECT EXISTS (SELECT FROM workflows WHERE id = sqlc.arg(id));

-- name: InsertProject :one
INSERT INTO projects DEFAULT VALUES RETURNING id;

-- name: InsertDocument :one
INSERT INTO documents (schema_id, content)
VALUES (sqlc.arg(schema_id), sqlc.arg(content))
RETURNING id;

-- name: InsertWorkflowDocument :exec
INSERT INTO workflow_documents (workflow_id, document_id)
VALUES (sqlc.arg(workflow_id), sqlc.arg(document_id));

-- name: InsertProjectDocument :exec
INSERT INTO project_documents (project_id, document_id)
VALUES (sqlc.arg(project_id), sqlc.arg(document_id));
