-- The reads of a project's tasks (internal/api/reads*.go). Each read is one
-- statement: the default isolation level (READ COMMITTED) reads a snapshot
-- per statement, so one statement answers from one moment.
--
-- A task's current status is its task_status row with the greatest id. A
-- dependency is current when the latest dependency_changes row of its (task,
-- depends_on) pair is an add. A wait is open while it has no wait_closes row.
--
-- A read whose path names a project starts from that project: no row, the
-- project is not there. A list under a task joins the task and the page with
-- LEFT JOINs, so it has one row, with no item, when the task is not the
-- project's or the page is empty. A page asks for one item more than it
-- shows, to know whether there is a next one; after is the last item of the
-- page before (NULL: the first page, whose bound is the nil UUID, which no
-- record has). The bound is an index condition in pgx's prepared plans:
-- "after IS NULL OR id > after" would plan as a filter in the generic plan
-- PostgreSQL uses from a statement's sixth run, and a page would read every
-- item before it.

-- name: ReadTask :one
SELECT t.id, t.workflow_id, c.id AS status_id, c.version_id, c.state_id, tp.parent_id,
  ARRAY(SELECT k.task_id FROM task_parents AS k WHERE k.parent_id = t.id ORDER BY k.task_id)::uuid[] AS children,
  ARRAY(SELECT d.depends_on FROM dependency_changes AS d
         WHERE d.task_id = t.id AND d.change = 'add'
           AND NOT EXISTS (SELECT FROM dependency_changes AS l
                            WHERE l.task_id = d.task_id AND l.depends_on = d.depends_on AND l.id > d.id)
         ORDER BY d.depends_on)::uuid[] AS dependencies,
  ARRAY(SELECT d.task_id FROM dependency_changes AS d
         WHERE d.depends_on = t.id AND d.change = 'add'
           AND NOT EXISTS (SELECT FROM dependency_changes AS l
                            WHERE l.task_id = d.task_id AND l.depends_on = d.depends_on AND l.id > d.id)
         ORDER BY d.task_id)::uuid[] AS dependents,
  ARRAY(SELECT w.id FROM waits AS w
         WHERE w.task_id = t.id AND NOT EXISTS (SELECT FROM wait_closes AS x WHERE x.wait_id = w.id)
         ORDER BY w.id)::uuid[] AS open_waits,
  ARRAY(SELECT td.document_id FROM task_documents AS td WHERE td.task_id = t.id ORDER BY td.document_id)::uuid[] AS documents
FROM projects AS p
LEFT JOIN tasks AS t ON t.id = sqlc.arg(task) AND t.project_id = p.id
LEFT JOIN LATERAL (SELECT s.id, s.version_id, s.state_id FROM task_status AS s
                    WHERE s.task_id = t.id ORDER BY s.id DESC LIMIT 1) AS c ON true
LEFT JOIN task_parents AS tp ON tp.task_id = t.id
WHERE p.id = sqlc.arg(project);

-- name: ReadTaskStatuses :many
SELECT t.id AS task_id, r.id, r.version_id, r.state_id, r.documents
FROM projects AS p
LEFT JOIN tasks AS t ON t.id = sqlc.arg(task) AND t.project_id = p.id
LEFT JOIN LATERAL (
  SELECT s.id, s.version_id, s.state_id,
    ARRAY(SELECT sd.document_id FROM task_status_documents AS sd WHERE sd.status_id = s.id ORDER BY sd.document_id)::uuid[] AS documents
  FROM task_status AS s
  WHERE s.task_id = t.id AND s.id > COALESCE(sqlc.narg(after)::uuid, '00000000-0000-0000-0000-000000000000')
  ORDER BY s.id LIMIT sqlc.arg(page_limit)) AS r ON true
WHERE p.id = sqlc.arg(project)
ORDER BY r.id;

-- ReadTaskWaits reads the task's waits, oldest first, each with its close
-- (wait_closes) when it is closed. The row with no wait (an empty page) is
-- not closed.
-- name: ReadTaskWaits :many
SELECT t.id AS task_id, r.id, r.documents, COALESCE(r.closed, false)::boolean AS closed, r.close_id, r.close_documents
FROM projects AS p
LEFT JOIN tasks AS t ON t.id = sqlc.arg(task) AND t.project_id = p.id
LEFT JOIN LATERAL (
  SELECT w.id,
    ARRAY(SELECT wd.document_id FROM wait_documents AS wd WHERE wd.wait_id = w.id ORDER BY wd.document_id)::uuid[] AS documents,
    x.wait_id IS NOT NULL AS closed, x.id AS close_id,
    ARRAY(SELECT xd.document_id FROM wait_close_documents AS xd WHERE xd.wait_id = x.wait_id ORDER BY xd.document_id)::uuid[] AS close_documents
  FROM waits AS w
  LEFT JOIN wait_closes AS x ON x.wait_id = w.id
  WHERE w.task_id = t.id AND w.id > COALESCE(sqlc.narg(after)::uuid, '00000000-0000-0000-0000-000000000000')
  ORDER BY w.id LIMIT sqlc.arg(page_limit)) AS r ON true
WHERE p.id = sqlc.arg(project)
ORDER BY r.id;

-- ReadTaskDependencyChanges reads the changes of the task's own dependencies
-- (its rows as dependency_changes.task_id), oldest first. The row with no
-- change (an empty page) has an empty kind.
-- name: ReadTaskDependencyChanges :many
SELECT t.id AS task_id, r.id, r.depends_on, COALESCE(r.change, '') AS change, r.documents
FROM projects AS p
LEFT JOIN tasks AS t ON t.id = sqlc.arg(task) AND t.project_id = p.id
LEFT JOIN LATERAL (
  SELECT d.id, d.depends_on, d.change::text AS change,
    ARRAY(SELECT dd.document_id FROM dependency_change_documents AS dd WHERE dd.change_id = d.id ORDER BY dd.document_id)::uuid[] AS documents
  FROM dependency_changes AS d
  WHERE d.task_id = t.id AND d.id > COALESCE(sqlc.narg(after)::uuid, '00000000-0000-0000-0000-000000000000')
  ORDER BY d.id LIMIT sqlc.arg(page_limit)) AS r ON true
WHERE p.id = sqlc.arg(project)
ORDER BY r.id;

-- name: ReadTaskDocuments :many
SELECT t.id AS task_id, r.id, r.schema_id, r.content
FROM projects AS p
LEFT JOIN tasks AS t ON t.id = sqlc.arg(task) AND t.project_id = p.id
LEFT JOIN LATERAL (
  SELECT d.id, d.schema_id, d.content
  FROM task_documents AS td
  JOIN documents AS d ON d.id = td.document_id
  WHERE td.task_id = t.id AND td.document_id > COALESCE(sqlc.narg(after)::uuid, '00000000-0000-0000-0000-000000000000')
  ORDER BY td.document_id LIMIT sqlc.arg(page_limit)) AS r ON true
WHERE p.id = sqlc.arg(project)
ORDER BY r.id;
