-- A project's changes (internal/changes). A dependency is current when the
-- latest change of its (task, depends_on) pair is an add.

-- LockShared and LockExclusive take a bigint advisory lock until the
-- transaction ends: a project's (shared or exclusive) or a task's
-- (exclusive). internal/changes derives the keys from the ids.
-- name: LockShared :exec
SELECT pg_advisory_xact_lock_shared(sqlc.arg(key)::bigint);

-- name: LockExclusive :exec
SELECT pg_advisory_xact_lock(sqlc.arg(key)::bigint);

-- Neighbours is the tasks that depend on one of the tasks now, and the
-- tasks' parents.
-- name: Neighbours :one
SELECT array(
  SELECT d.task_id
    FROM (SELECT DISTINCT ON (c.task_id, c.depends_on) c.task_id, c.change
            FROM dependency_changes AS c
           WHERE c.depends_on = ANY (sqlc.arg(tasks)::uuid[])
           ORDER BY c.task_id, c.depends_on, c.id DESC) AS d
   WHERE d.change = 'add'
  UNION
  SELECT p.parent_id FROM task_parents AS p WHERE p.task_id = ANY (sqlc.arg(tasks)::uuid[]))::uuid[] AS tasks;

-- Ancestors is the tasks and their ancestors.
-- name: Ancestors :one
WITH RECURSIVE up (id) AS (
  SELECT unnest(sqlc.arg(tasks)::uuid[])
  UNION
  SELECT p.parent_id FROM up JOIN task_parents AS p ON p.task_id = up.id)
SELECT array(SELECT id FROM up)::uuid[] AS tasks;

-- Related is the current dependencies and the children of the tasks, and
-- the tasks reachable from reach by current dependencies (reach included).
-- name: Related :one
WITH RECURSIVE reachable (id) AS (
  SELECT unnest(sqlc.arg(reach)::uuid[])
  UNION
  SELECT d.depends_on
    FROM reachable AS r
    CROSS JOIN LATERAL (SELECT DISTINCT ON (c.depends_on) c.depends_on, c.change
                          FROM dependency_changes AS c
                         WHERE c.task_id = r.id
                         ORDER BY c.depends_on, c.id DESC) AS d
   WHERE d.change = 'add')
SELECT array(
  SELECT d.depends_on
    FROM (SELECT DISTINCT ON (c.task_id, c.depends_on) c.depends_on, c.change
            FROM dependency_changes AS c
           WHERE c.task_id = ANY (sqlc.arg(tasks)::uuid[])
           ORDER BY c.task_id, c.depends_on, c.id DESC) AS d
   WHERE d.change = 'add'
  UNION
  SELECT p.task_id FROM task_parents AS p WHERE p.parent_id = ANY (sqlc.arg(tasks)::uuid[])
  UNION
  SELECT id FROM reachable)::uuid[] AS tasks;

-- LoadTasks is those of the tasks that are the project's, each with its
-- workflow, its parent (NULL: none), its latest status row, its current
-- dependencies and its open waits.
-- name: LoadTasks :many
SELECT t.id, t.workflow_id, p.parent_id, s.id AS status_id, s.version_id, s.state_id,
       array(SELECT d.depends_on
               FROM (SELECT DISTINCT ON (c.depends_on) c.depends_on, c.change
                       FROM dependency_changes AS c
                      WHERE c.task_id = t.id
                      ORDER BY c.depends_on, c.id DESC) AS d
              WHERE d.change = 'add')::uuid[] AS dependencies,
       array(SELECT w.id FROM waits AS w
              WHERE w.task_id = t.id AND NOT EXISTS (SELECT FROM wait_closes AS z WHERE z.wait_id = w.id))::uuid[] AS open_waits
  FROM tasks AS t
  LEFT JOIN task_parents AS p ON p.task_id = t.id
  CROSS JOIN LATERAL (SELECT x.id, x.version_id, x.state_id FROM task_status AS x
                       WHERE x.task_id = t.id ORDER BY x.id DESC LIMIT 1) AS s
 WHERE t.project_id = sqlc.arg(project_id) AND t.id = ANY (sqlc.arg(tasks)::uuid[]);

-- LoadWaits is those of the waits that are there: each one's task, and
-- whether it is closed.
-- name: LoadWaits :many
SELECT w.id, w.task_id, EXISTS (SELECT FROM wait_closes AS z WHERE z.wait_id = w.id) AS closed
  FROM waits AS w
 WHERE w.id = ANY (sqlc.arg(waits)::uuid[]);

-- LoadVersions is the versions' definitions: their rows, a list per table.
-- name: LoadVersions :many
SELECT v.id, v.workflow_id, v.initial_state,
       array(SELECT s.state_id FROM version_states AS s WHERE s.version_id = v.id)::uuid[] AS states,
       array(SELECT x.from_state FROM transitions AS x WHERE x.version_id = v.id ORDER BY x.from_state, x.to_state)::uuid[] AS from_states,
       array(SELECT x.to_state FROM transitions AS x WHERE x.version_id = v.id ORDER BY x.from_state, x.to_state)::uuid[] AS to_states,
       array(SELECT c.state_id FROM conditions AS c WHERE c.version_id = v.id AND c.relation = 'dependency')::uuid[] AS dependency_conditions,
       array(SELECT c.state_id FROM conditions AS c WHERE c.version_id = v.id AND c.relation = 'child')::uuid[] AS child_conditions,
       array(SELECT b.state_id FROM blocked_states AS b WHERE b.version_id = v.id)::uuid[] AS blocked,
       array(SELECT f.state_id FROM finished_states AS f WHERE f.version_id = v.id)::uuid[] AS finished,
       array(SELECT w.state_id FROM wip_states AS w WHERE w.version_id = v.id)::uuid[] AS wip,
       coalesce((SELECT l.max_depth FROM version_depth_limits AS l WHERE l.version_id = v.id), 0)::int AS max_depth,
       EXISTS (SELECT FROM version_sibling_only_dependencies AS o WHERE o.version_id = v.id) AS sibling_only
  FROM versions AS v
 WHERE v.id = ANY (sqlc.arg(versions)::uuid[]);

-- The records attach_documents names by their ids: each is there and of
-- the project.
-- name: StatusInProject :one
SELECT EXISTS (SELECT FROM task_status AS s JOIN tasks AS t ON t.id = s.task_id
                WHERE s.id = sqlc.arg(id) AND t.project_id = sqlc.arg(project_id));

-- name: WaitInProject :one
SELECT EXISTS (SELECT FROM waits AS w JOIN tasks AS t ON t.id = w.task_id
                WHERE w.id = sqlc.arg(id) AND t.project_id = sqlc.arg(project_id));

-- WaitCloseInProject is the wait a wait's close (by its own id) closes, if
-- the close is there and of the project; documents attach to a close by
-- its wait (wait_close_documents). wait_closes_id_key (0005) finds the close.
-- name: WaitCloseInProject :one
SELECT array(SELECT z.wait_id FROM wait_closes AS z JOIN waits AS w ON w.id = z.wait_id JOIN tasks AS t ON t.id = w.task_id
              WHERE z.id = sqlc.arg(id) AND t.project_id = sqlc.arg(project_id))::uuid[] AS waits;

-- name: DependencyChangeInProject :one
SELECT EXISTS (SELECT FROM dependency_changes WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id));

-- WIPLimits is the project's limit and all of karukan's: the row with the
-- largest id of each; -1: no limit (a limit is 0 or more).
-- name: WIPLimits :one
SELECT coalesce((SELECT l.max_wip FROM project_wip_limits AS l WHERE l.project_id = sqlc.arg(project_id) ORDER BY l.id DESC LIMIT 1), -1)::int AS project,
       coalesce((SELECT g.max_wip FROM global_wip_limits AS g ORDER BY g.id DESC LIMIT 1), -1)::int AS global;

-- ProjectWIP counts the project's tasks whose latest status row is in a WIP
-- state of its version. Only a change counts them, and an archived project
-- takes none, so it does not read whether the project is archived. The
-- latest row itself answers whether it counts (EXISTS inside the subquery
-- that picks it): joining wip_states to the latest rows made PostgreSQL 18.7
-- choose a plan that took 96 ms, not 61, at 1,000,000 rows (the API
-- specification's operations note).
-- name: ProjectWIP :one
SELECT count(*)::int
  FROM tasks AS t
  CROSS JOIN LATERAL (SELECT EXISTS (SELECT FROM wip_states AS w WHERE w.version_id = s.version_id AND w.state_id = s.state_id) AS counted
                        FROM task_status AS s
                       WHERE s.task_id = t.id
                       ORDER BY s.id DESC LIMIT 1) AS c
 WHERE t.project_id = sqlc.arg(project_id) AND c.counted;

-- GlobalWIP counts every task whose latest status row (the row no row
-- follows: UNIQUE (task_id, prev_id)) is in a WIP state of its version,
-- but the tasks of the archived projects (each project's latest change is
-- an archive).
-- name: GlobalWIP :one
SELECT count(*)::int
  FROM task_status AS s
  JOIN wip_states AS w ON w.version_id = s.version_id AND w.state_id = s.state_id
 WHERE NOT EXISTS (SELECT FROM task_status AS n WHERE n.task_id = s.task_id AND n.prev_id = s.id)
   AND NOT EXISTS (
     SELECT FROM (SELECT DISTINCT ON (c.project_id) c.project_id, c.change
                    FROM project_archive_changes AS c ORDER BY c.project_id, c.id DESC) AS a
       JOIN tasks AS t ON t.project_id = a.project_id
      WHERE a.change = 'archive' AND t.id = s.task_id);

-- InsertDocuments and the queries below write a call's rows, a statement
-- per table, from arrays; the arrays of one statement are of one length.
-- name: InsertDocuments :exec
INSERT INTO documents (id, schema_id, content)
SELECT unnest(sqlc.arg(ids)::uuid[]), unnest(sqlc.arg(schema_ids)::uuid[]), unnest(sqlc.arg(contents)::jsonb[]);

-- name: InsertTasks :exec
INSERT INTO tasks (id, project_id, workflow_id)
SELECT unnest(sqlc.arg(ids)::uuid[]), sqlc.arg(project_id), unnest(sqlc.arg(workflow_ids)::uuid[]);

-- name: InsertTaskParents :exec
INSERT INTO task_parents (project_id, task_id, parent_id)
SELECT sqlc.arg(project_id), unnest(sqlc.arg(task_ids)::uuid[]), unnest(sqlc.arg(parent_ids)::uuid[]);

-- InsertStatuses writes status rows; a NULL prev_id is a task's first row.
-- name: InsertStatuses :exec
INSERT INTO task_status (task_id, id, prev_id, workflow_id, version_id, state_id)
SELECT unnest(sqlc.arg(task_ids)::uuid[]), unnest(sqlc.arg(ids)::uuid[]), unnest(sqlc.arg(prev_ids)::uuid[]),
       unnest(sqlc.arg(workflow_ids)::uuid[]), unnest(sqlc.arg(version_ids)::uuid[]), unnest(sqlc.arg(state_ids)::uuid[]);

-- name: InsertWaits :exec
INSERT INTO waits (task_id, id)
SELECT unnest(sqlc.arg(task_ids)::uuid[]), unnest(sqlc.arg(ids)::uuid[]);

-- name: InsertWaitCloses :exec
INSERT INTO wait_closes (wait_id, id)
SELECT unnest(sqlc.arg(wait_ids)::uuid[]), unnest(sqlc.arg(ids)::uuid[]);

-- name: InsertDependencyChanges :exec
INSERT INTO dependency_changes (project_id, task_id, depends_on, id, change)
SELECT sqlc.arg(project_id), unnest(sqlc.arg(task_ids)::uuid[]), unnest(sqlc.arg(depends_on)::uuid[]),
       unnest(sqlc.arg(ids)::uuid[]), unnest(sqlc.arg(changes)::text[])::dependency_change;

-- InsertLinks attaches documents to records: a link per (kind, record,
-- document), the kind one of the targets of content_schemas.
-- name: InsertLinks :exec
WITH l (kind, record, document) AS (
  SELECT unnest(sqlc.arg(kinds)::text[]), unnest(sqlc.arg(records)::uuid[]), unnest(sqlc.arg(documents)::uuid[])),
project AS (INSERT INTO project_documents (project_id, document_id) SELECT record, document FROM l WHERE kind = 'project'),
task AS (INSERT INTO task_documents (task_id, document_id) SELECT record, document FROM l WHERE kind = 'task'),
status AS (INSERT INTO task_status_documents (status_id, document_id) SELECT record, document FROM l WHERE kind = 'status'),
wait AS (INSERT INTO wait_documents (wait_id, document_id) SELECT record, document FROM l WHERE kind = 'wait'),
wait_close AS (INSERT INTO wait_close_documents (wait_id, document_id) SELECT record, document FROM l WHERE kind = 'wait_close')
INSERT INTO dependency_change_documents (change_id, document_id) SELECT record, document FROM l WHERE kind = 'dependency_change';
