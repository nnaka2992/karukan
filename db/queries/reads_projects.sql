-- The reads of a project, its tasks and the WIP (internal/api/reads*.go),
-- one statement each, as in reads_tasks.sql (which says what a current
-- status and a current dependency are, and how a page is read).

-- name: ReadProject :one
SELECT p.id,
  ARRAY(SELECT pd.document_id FROM project_documents AS pd WHERE pd.project_id = p.id ORDER BY pd.document_id)::uuid[] AS documents
FROM projects AS p
WHERE p.id = sqlc.arg(project);

-- ReadReadyTasks reads the project's ready tasks, in the order they were
-- made (tasks.id): each is in its current version's initial state, and each
-- of its current dependencies is in a finished state of the dependency's
-- own current version (finished_states of o.version_id, not of the task's).
-- name: ReadReadyTasks :many
SELECT r.id
FROM projects AS p
LEFT JOIN LATERAL (
  SELECT t.id
  FROM tasks AS t
  CROSS JOIN LATERAL (SELECT s.version_id, s.state_id FROM task_status AS s
                       WHERE s.task_id = t.id ORDER BY s.id DESC LIMIT 1) AS c
  JOIN versions AS v ON v.id = c.version_id AND v.initial_state = c.state_id
  WHERE t.project_id = p.id AND t.id > COALESCE(sqlc.narg(after)::uuid, '00000000-0000-0000-0000-000000000000')
    AND NOT EXISTS (
      SELECT FROM dependency_changes AS d
      CROSS JOIN LATERAL (SELECT s.version_id, s.state_id FROM task_status AS s
                           WHERE s.task_id = d.depends_on ORDER BY s.id DESC LIMIT 1) AS o
      WHERE d.task_id = t.id AND d.change = 'add'
        AND NOT EXISTS (SELECT FROM dependency_changes AS l
                         WHERE l.task_id = d.task_id AND l.depends_on = d.depends_on AND l.id > d.id)
        AND NOT EXISTS (SELECT FROM finished_states AS f
                         WHERE f.version_id = o.version_id AND f.state_id = o.state_id))
  ORDER BY t.id LIMIT sqlc.arg(page_limit)) AS r ON true
WHERE p.id = sqlc.arg(project)
ORDER BY r.id;

-- ReadTasks reads the project's tasks, in the order they were made, with
-- their current status, parent, and whether they have an open wait; only
-- those whose current state is state, when it is not NULL. The open wait is
-- probed per task (LIMIT 1 in a LATERAL): an EXISTS in the select list
-- planned as a hashed subplan over every wait and close. The row with no
-- task (an empty page) has no open wait.
-- name: ReadTasks :many
SELECT r.id, r.workflow_id, r.version_id, r.state_id, r.parent_id, COALESCE(r.has_open_wait, false)::boolean AS has_open_wait
FROM projects AS p
LEFT JOIN LATERAL (
  SELECT t.id, t.workflow_id, c.version_id, c.state_id, tp.parent_id, ow.id IS NOT NULL AS has_open_wait
  FROM tasks AS t
  CROSS JOIN LATERAL (SELECT s.version_id, s.state_id FROM task_status AS s
                       WHERE s.task_id = t.id ORDER BY s.id DESC LIMIT 1) AS c
  LEFT JOIN task_parents AS tp ON tp.task_id = t.id
  LEFT JOIN LATERAL (SELECT w.id FROM waits AS w
                      WHERE w.task_id = t.id AND NOT EXISTS (SELECT FROM wait_closes AS x WHERE x.wait_id = w.id)
                      LIMIT 1) AS ow ON true
  WHERE t.project_id = p.id AND t.id > COALESCE(sqlc.narg(after)::uuid, '00000000-0000-0000-0000-000000000000')
    AND (sqlc.narg(state)::uuid IS NULL OR c.state_id = sqlc.narg(state)::uuid)
  ORDER BY t.id LIMIT sqlc.arg(page_limit)) AS r ON true
WHERE p.id = sqlc.arg(project)
ORDER BY r.id;

-- ReadProjectWIP reads the project's WIP: how many of its tasks are in a
-- state their current version counts (wip_states), and its limit now (the
-- row with the largest id; NULL: no limit). EXISTS on wip_states inside the
-- subquery that finds the current status keeps the plan probing wip_states'
-- primary key per task (the API specification's operations notes).
-- name: ReadProjectWIP :one
SELECT
  (SELECT count(*) FROM tasks AS t
   CROSS JOIN LATERAL (
     SELECT EXISTS (SELECT FROM wip_states AS w WHERE w.version_id = s.version_id AND w.state_id = s.state_id) AS counted
     FROM task_status AS s WHERE s.task_id = t.id ORDER BY s.id DESC LIMIT 1) AS c
   WHERE t.project_id = p.id AND c.counted) AS count,
  l.max_wip
FROM projects AS p
LEFT JOIN project_wip_limits AS l
  ON l.project_id = p.id
 AND l.id = (SELECT m.id FROM project_wip_limits AS m WHERE m.project_id = p.id ORDER BY m.id DESC LIMIT 1)
WHERE p.id = sqlc.arg(project);

-- ReadGlobalWIP reads the WIP of all of karukan, as ReadProjectWIP reads a
-- project's.
-- name: ReadGlobalWIP :one
SELECT
  (SELECT count(*) FROM tasks AS t
   CROSS JOIN LATERAL (
     SELECT EXISTS (SELECT FROM wip_states AS w WHERE w.version_id = s.version_id AND w.state_id = s.state_id) AS counted
     FROM task_status AS s WHERE s.task_id = t.id ORDER BY s.id DESC LIMIT 1) AS c
   WHERE c.counted) AS count,
  l.max_wip
FROM (SELECT) AS one
LEFT JOIN global_wip_limits AS l ON l.id = (SELECT m.id FROM global_wip_limits AS m ORDER BY m.id DESC LIMIT 1);
