-- The reads of a project, its tasks and the WIP (internal/api/reads*.go),
-- one statement each, as in reads_tasks.sql (which says what a current
-- status and a current dependency are, and how a page is read).

-- ReadProject reads the project's documents, and whether it is archived: its
-- latest change (the row with the largest id) is an archive.
-- name: ReadProject :one
SELECT p.id,
  ARRAY(SELECT pd.document_id FROM project_documents AS pd WHERE pd.project_id = p.id ORDER BY pd.document_id)::uuid[] AS documents,
  coalesce((SELECT a.change = 'archive' FROM project_archive_changes AS a
             WHERE a.project_id = p.id ORDER BY a.id DESC LIMIT 1), false)::boolean AS archived
FROM projects AS p
WHERE p.id = sqlc.arg(project);

-- ReadProjectWIP reads the project's WIP: how many of its tasks are in a
-- state their current version counts (wip_states), none when it is archived,
-- and its limit now (the row with the largest id; NULL: no limit). EXISTS on
-- wip_states inside the subquery that finds the current status keeps the plan
-- probing wip_states' primary key per task (the API specification's
-- operations notes).
-- name: ReadProjectWIP :one
SELECT
  (SELECT count(*) FROM tasks AS t
   CROSS JOIN LATERAL (
     SELECT EXISTS (SELECT FROM wip_states AS w WHERE w.version_id = s.version_id AND w.state_id = s.state_id) AS counted
     FROM task_status AS s WHERE s.task_id = t.id ORDER BY s.id DESC LIMIT 1) AS c
   WHERE t.project_id = p.id AND c.counted
     AND NOT coalesce((SELECT a.change = 'archive' FROM project_archive_changes AS a
                        WHERE a.project_id = p.id ORDER BY a.id DESC LIMIT 1), false)) AS count,
  l.max_wip
FROM projects AS p
LEFT JOIN project_wip_limits AS l
  ON l.project_id = p.id
 AND l.id = (SELECT m.id FROM project_wip_limits AS m WHERE m.project_id = p.id ORDER BY m.id DESC LIMIT 1)
WHERE p.id = sqlc.arg(project);

-- ReadGlobalWIP reads the WIP of all of karukan, as ReadProjectWIP reads a
-- project's: the tasks of the archived projects do not count. NOT IN, as no
-- project_id is NULL: PostgreSQL 18.7 expects one or two archived projects
-- of a few hundred, and with NOT EXISTS chose a nested loop over them, three
-- times as slow at 100,000 WIP tasks.
-- name: ReadGlobalWIP :one
SELECT
  (SELECT count(*) FROM tasks AS t
   CROSS JOIN LATERAL (
     SELECT EXISTS (SELECT FROM wip_states AS w WHERE w.version_id = s.version_id AND w.state_id = s.state_id) AS counted
     FROM task_status AS s WHERE s.task_id = t.id ORDER BY s.id DESC LIMIT 1) AS c
   WHERE c.counted
     AND t.project_id NOT IN (
       SELECT a.project_id FROM (SELECT DISTINCT ON (h.project_id) h.project_id, h.change
                                   FROM project_archive_changes AS h ORDER BY h.project_id, h.id DESC) AS a
        WHERE a.change = 'archive')) AS count,
  l.max_wip
FROM (SELECT) AS one
LEFT JOIN global_wip_limits AS l ON l.id = (SELECT m.id FROM global_wip_limits AS m ORDER BY m.id DESC LIMIT 1);
