-- The tests' oracle: the rules written as SQL over the tables, apart from
-- the service's own reads and checks (internal/rules judges in Go; this
-- judges the rows). internal/dbtest's Oracle loads it into a test's
-- database; it is never part of the migrations. From the prototype that
-- tested the API specification.

CREATE VIEW cur AS SELECT DISTINCT ON (task_id) task_id, id, workflow_id, version_id, state_id FROM task_status ORDER BY task_id, id DESC;
CREATE VIEW cur_deps AS SELECT project_id, task_id, depends_on FROM
  (SELECT DISTINCT ON (task_id, depends_on) * FROM dependency_changes ORDER BY task_id, depends_on, id DESC) d WHERE change = 'add';
CREATE VIEW open_waits AS SELECT w.task_id, w.id FROM waits w
  WHERE NOT EXISTS (SELECT 1 FROM wait_closes z WHERE z.wait_id = w.id);

-- State rules over the whole history of the given tasks (ts NULL = every task). One statement, so one snapshot.
-- PREV_CHAIN: every status row's prev_id is the row just before it (the service fills prev_id).
CREATE FUNCTION violations(ts uuid[]) RETURNS TABLE (rule text, task uuid) LANGUAGE sql STABLE AS $$
  WITH a AS (SELECT id AS t FROM tasks WHERE ts IS NULL OR id = ANY (ts)),
  c AS (SELECT cur.* FROM cur JOIN a ON a.t = cur.task_id),
  r AS (SELECT s.task_id, s.id, s.prev_id, s.version_id, s.state_id, p.version_id AS pv, p.state_id AS ps,
               lag(s.id) OVER (PARTITION BY s.task_id ORDER BY s.id) AS before
        FROM task_status s JOIN a ON a.t = s.task_id LEFT JOIN task_status p ON p.task_id = s.task_id AND p.id = s.prev_id)
  SELECT 'W1', task_id FROM r WHERE prev_id IS NULL AND state_id <> (SELECT initial_state FROM versions v WHERE v.id = r.version_id)
  UNION ALL
  SELECT DISTINCT 'PREV_CHAIN', task_id FROM r WHERE prev_id IS DISTINCT FROM before
  UNION ALL
  SELECT DISTINCT 'W2', task_id FROM r WHERE prev_id IS NOT NULL AND pv = version_id
     AND NOT EXISTS (SELECT 1 FROM transitions x WHERE x.version_id = r.version_id AND x.from_state = r.ps AND x.to_state = r.state_id)
  UNION ALL
  SELECT DISTINCT 'W3_OLDER', task_id FROM r WHERE prev_id IS NOT NULL AND pv <> version_id AND version_id < pv
  UNION ALL
  SELECT DISTINCT 'W3_STATE', task_id FROM r WHERE prev_id IS NOT NULL AND pv <> version_id AND state_id <> ps
     AND EXISTS (SELECT 1 FROM version_states vs WHERE vs.version_id = r.version_id AND vs.state_id = r.ps)
  UNION ALL
  -- W4: a condition (state, relation) holds while every related task is in a finished state of ITS OWN current version
  SELECT DISTINCT 'W4_DEPENDENCY', c.task_id FROM c JOIN cur_deps d ON d.task_id = c.task_id JOIN cur o ON o.task_id = d.depends_on
   WHERE EXISTS (SELECT 1 FROM conditions q WHERE q.version_id = c.version_id AND q.state_id = c.state_id AND q.relation = 'dependency')
     AND NOT EXISTS (SELECT 1 FROM finished_states z WHERE z.version_id = o.version_id AND z.state_id = o.state_id)
  UNION ALL
  SELECT DISTINCT 'W4_CHILD', c.task_id FROM c JOIN task_parents p ON p.parent_id = c.task_id JOIN cur o ON o.task_id = p.task_id
   WHERE EXISTS (SELECT 1 FROM conditions q WHERE q.version_id = c.version_id AND q.state_id = c.state_id AND q.relation = 'child')
     AND NOT EXISTS (SELECT 1 FROM finished_states z WHERE z.version_id = o.version_id AND z.state_id = o.state_id)
  UNION ALL
  SELECT 'W5_WAIT_NOT_BLOCKED', c.task_id FROM c
   WHERE EXISTS (SELECT 1 FROM open_waits w WHERE w.task_id = c.task_id)
     AND NOT EXISTS (SELECT 1 FROM blocked_states b WHERE b.version_id = c.version_id AND b.state_id = c.state_id)
  UNION ALL
  SELECT 'W5_BLOCKED_NO_REASON', c.task_id FROM c
   WHERE EXISTS (SELECT 1 FROM blocked_states b WHERE b.version_id = c.version_id AND b.state_id = c.state_id)
     AND NOT EXISTS (SELECT 1 FROM open_waits w WHERE w.task_id = c.task_id)
     AND NOT EXISTS (SELECT 1 FROM cur_deps d JOIN cur o ON o.task_id = d.depends_on WHERE d.task_id = c.task_id
           AND NOT EXISTS (SELECT 1 FROM finished_states z WHERE z.version_id = o.version_id AND z.state_id = o.state_id))  -- the dependency's own version
  UNION ALL
  SELECT 'NO_STATUS', a.t FROM a WHERE NOT EXISTS (SELECT 1 FROM task_status s WHERE s.task_id = a.t) $$;

-- Link rules over one project (p NULL = all): cycle, add/remove alternation, sibling-only, depth.
CREATE FUNCTION link_violations(p uuid) RETURNS TABLE (rule text, task uuid) LANGUAGE sql STABLE AS $$
  WITH RECURSIVE reach(src, node) AS (
    SELECT task_id, depends_on FROM cur_deps WHERE p IS NULL OR project_id = p
    UNION SELECT reach.src, d.depends_on FROM reach JOIN cur_deps d ON d.task_id = reach.node),
  dp(task_id, depth) AS (
    SELECT t.id, 1 FROM tasks t WHERE (p IS NULL OR t.project_id = p) AND NOT EXISTS (SELECT 1 FROM task_parents tp WHERE tp.task_id = t.id)
    UNION ALL SELECT tp.task_id, dp.depth + 1 FROM dp JOIN task_parents tp ON tp.parent_id = dp.task_id)
  SELECT DISTINCT 'CYCLE', src FROM reach WHERE src = node
  UNION ALL
  SELECT DISTINCT 'DEP_ALTERNATION', task_id FROM
    (SELECT task_id, change, lag(change) OVER (PARTITION BY task_id, depends_on ORDER BY id) AS prev
       FROM dependency_changes WHERE p IS NULL OR project_id = p) x
   WHERE (prev IS NULL AND change = 'remove') OR prev = change
  UNION ALL
  SELECT DISTINCT 'SIBLING', d.task_id FROM dependency_changes d
   WHERE (p IS NULL OR d.project_id = p) AND d.change = 'add'
     AND EXISTS (SELECT 1 FROM version_sibling_only_dependencies so WHERE so.version_id =
           (SELECT s.version_id FROM task_status s WHERE s.task_id = d.task_id AND s.id < d.id ORDER BY s.id DESC LIMIT 1))
     AND (SELECT parent_id FROM task_parents tp WHERE tp.task_id = d.task_id) IS DISTINCT FROM
         (SELECT parent_id FROM task_parents tp WHERE tp.task_id = d.depends_on)
  UNION ALL
  SELECT 'DEPTH', dp.task_id FROM dp JOIN task_status s ON s.task_id = dp.task_id AND s.prev_id IS NULL
    JOIN version_depth_limits l ON l.version_id = s.version_id WHERE dp.depth > l.max_depth $$;

-- Documents: the schema's target matches the kind of the record each link points at, and no document is
-- left without a link (the service writes a document only together with the record it attaches to).
-- The task is reported when the record has one, else NULL. p NULL = all.
CREATE FUNCTION doc_violations(p uuid) RETURNS TABLE (rule text, task uuid) LANGUAGE sql STABLE AS $$
  WITH l(kind, task, doc) AS (
    SELECT 'workflow'::content_target, NULL::uuid, document_id FROM workflow_documents WHERE p IS NULL
    UNION ALL SELECT 'version', NULL, document_id FROM version_documents WHERE p IS NULL
    UNION ALL SELECT 'project', NULL, document_id FROM project_documents WHERE p IS NULL OR project_id = p
    UNION ALL SELECT 'task', x.task_id, document_id FROM task_documents x JOIN tasks t ON t.id = x.task_id WHERE p IS NULL OR t.project_id = p
    UNION ALL SELECT 'status', s.task_id, document_id FROM task_status_documents x JOIN task_status s ON s.id = x.status_id JOIN tasks t ON t.id = s.task_id WHERE p IS NULL OR t.project_id = p
    UNION ALL SELECT 'wait', w.task_id, document_id FROM wait_documents x JOIN waits w ON w.id = x.wait_id JOIN tasks t ON t.id = w.task_id WHERE p IS NULL OR t.project_id = p
    UNION ALL SELECT 'wait_close', w.task_id, document_id FROM wait_close_documents x JOIN waits w ON w.id = x.wait_id JOIN tasks t ON t.id = w.task_id WHERE p IS NULL OR t.project_id = p
    UNION ALL SELECT 'dependency_change', d.task_id, document_id FROM dependency_change_documents x JOIN dependency_changes d ON d.id = x.change_id JOIN tasks t ON t.id = d.task_id WHERE p IS NULL OR t.project_id = p)
  SELECT DISTINCT 'DOC_TARGET', l.task FROM l JOIN documents d ON d.id = l.doc JOIN content_schemas s ON s.id = d.schema_id WHERE s.target <> l.kind
  UNION ALL
  SELECT 'DOC_ORPHAN', NULL FROM documents d WHERE p IS NULL AND NOT EXISTS (
    SELECT 1 FROM workflow_documents WHERE document_id = d.id UNION ALL SELECT 1 FROM version_documents WHERE document_id = d.id
    UNION ALL SELECT 1 FROM project_documents WHERE document_id = d.id UNION ALL SELECT 1 FROM task_documents WHERE document_id = d.id
    UNION ALL SELECT 1 FROM task_status_documents WHERE document_id = d.id UNION ALL SELECT 1 FROM wait_documents WHERE document_id = d.id
    UNION ALL SELECT 1 FROM wait_close_documents WHERE document_id = d.id UNION ALL SELECT 1 FROM dependency_change_documents WHERE document_id = d.id) $$;

-- The ready set: tasks in the initial state of their current version whose current dependencies are all in
-- a finished state of the dependency's own current version, by tasks.id. Written from the oracle's views (cur, cur_deps), not with
-- the service's query (latest rows by LATERAL and an anti-join on dependency_changes).
CREATE FUNCTION ready(p uuid) RETURNS TABLE (task uuid) LANGUAGE sql STABLE AS $$
  SELECT c.task_id FROM cur c JOIN tasks t ON t.id = c.task_id JOIN versions v ON v.id = c.version_id
   WHERE t.project_id = p AND c.state_id = v.initial_state
     AND NOT EXISTS (SELECT 1 FROM cur_deps d JOIN cur o ON o.task_id = d.depends_on WHERE d.task_id = c.task_id
           AND NOT EXISTS (SELECT 1 FROM finished_states z WHERE z.version_id = o.version_id AND z.state_id = o.state_id))
   ORDER BY c.task_id $$;

-- Registration: states of a version from which no finished state can be reached by its transitions (R3). Empty for every
-- version the service accepted.
CREATE FUNCTION unreachable_states() RETURNS TABLE (version_id uuid, state_id uuid) LANGUAGE sql STABLE AS $$
  WITH RECURSIVE r(version_id, state_id) AS (
    SELECT version_id, state_id FROM finished_states
    UNION SELECT x.version_id, x.from_state FROM transitions x JOIN r ON r.version_id = x.version_id AND r.state_id = x.to_state)
  SELECT s.version_id, s.state_id FROM version_states s
   WHERE NOT EXISTS (SELECT 1 FROM r WHERE r.version_id = s.version_id AND r.state_id = s.state_id) $$;

-- Every data table, for "a rejected call writes nothing" (row counts before and after each call).
CREATE FUNCTION table_counts() RETURNS text LANGUAGE sql STABLE AS $$
  SELECT concat_ws(',', (SELECT count(*) FROM content_schemas), (SELECT count(*) FROM documents), (SELECT count(*) FROM workflows),
    (SELECT count(*) FROM versions), (SELECT count(*) FROM version_states), (SELECT count(*) FROM transitions),
    (SELECT count(*) FROM conditions), (SELECT count(*) FROM blocked_states), (SELECT count(*) FROM finished_states),
    (SELECT count(*) FROM version_depth_limits), (SELECT count(*) FROM version_sibling_only_dependencies),
    (SELECT count(*) FROM projects), (SELECT count(*) FROM tasks), (SELECT count(*) FROM task_parents),
    (SELECT count(*) FROM task_status), (SELECT count(*) FROM waits), (SELECT count(*) FROM wait_closes),
    (SELECT count(*) FROM dependency_changes), (SELECT count(*) FROM workflow_documents), (SELECT count(*) FROM version_documents),
    (SELECT count(*) FROM project_documents), (SELECT count(*) FROM task_documents), (SELECT count(*) FROM task_status_documents),
    (SELECT count(*) FROM wait_documents), (SELECT count(*) FROM wait_close_documents), (SELECT count(*) FROM dependency_change_documents),
    (SELECT count(*) FROM requests), (SELECT count(*) FROM wip_states), (SELECT count(*) FROM project_wip_limits),
    (SELECT count(*) FROM global_wip_limits), (SELECT count(*) FROM project_archive_changes)) $$;

-- Archives: the stretches of time a project was archived, each from an archive's row to the next row of the project (NULL:
-- until now). The ids are uuidv7s made under the project's locks, so they are in the order of time.
CREATE VIEW archived_spans AS SELECT project_id, id AS since, next AS until FROM
  (SELECT *, lead(id) OVER (PARTITION BY project_id ORDER BY id) AS next FROM project_archive_changes) x WHERE change = 'archive';
CREATE FUNCTION archived(p uuid) RETURNS boolean LANGUAGE sql STABLE AS $$
  SELECT EXISTS (SELECT 1 FROM archived_spans WHERE project_id = p AND until IS NULL) $$;
-- A project's changes alternate, an archive first, and no row of the project was made while it was archived (p NULL = all).
CREATE FUNCTION archive_violations(p uuid) RETURNS TABLE (rule text, task uuid) LANGUAGE sql STABLE AS $$
  WITH made(project_id, task, id) AS (
    SELECT project_id, id, id FROM tasks
    UNION ALL SELECT t.project_id, t.id, s.id FROM task_status s JOIN tasks t ON t.id = s.task_id
    UNION ALL SELECT t.project_id, t.id, w.id FROM waits w JOIN tasks t ON t.id = w.task_id
    UNION ALL SELECT t.project_id, t.id, z.id FROM wait_closes z JOIN waits w ON w.id = z.wait_id JOIN tasks t ON t.id = w.task_id
    UNION ALL SELECT project_id, task_id, id FROM dependency_changes
    UNION ALL SELECT project_id, NULL, document_id FROM project_documents
    UNION ALL SELECT project_id, NULL, id FROM project_wip_limits)
  SELECT DISTINCT 'ARCHIVED_WRITE', m.task FROM made m JOIN archived_spans a ON a.project_id = m.project_id
   WHERE (p IS NULL OR m.project_id = p) AND m.id > a.since AND (a.until IS NULL OR m.id < a.until)
  UNION ALL
  SELECT DISTINCT 'ARCHIVE_ALTERNATION', NULL::uuid FROM
    (SELECT change, lag(change) OVER (PARTITION BY project_id ORDER BY id) AS prev
       FROM project_archive_changes WHERE p IS NULL OR project_id = p) x
   WHERE (prev IS NULL AND change = 'unarchive') OR prev = change $$;

-- WIP limits. Counted from the oracle's own view cur (DISTINCT ON over the whole history), not with the
-- service's query (successor anti-join), so a mistake in one of the two forms shows up as a disagreement.
-- A limit is the max_wip of the row with the largest id; no row = NULL = no limit.
CREATE FUNCTION wip_limit_project(p uuid) RETURNS int LANGUAGE sql STABLE AS $$
  SELECT max_wip FROM project_wip_limits WHERE project_id = p ORDER BY id DESC LIMIT 1 $$;
CREATE FUNCTION wip_limit_global() RETURNS int LANGUAGE sql STABLE AS $$
  SELECT max_wip FROM global_wip_limits ORDER BY id DESC LIMIT 1 $$;
-- count(scope): tasks whose latest status row's (version, state) is in wip_states. Parents and children alike; none of an
-- archived project.
CREATE FUNCTION wip_count_project(p uuid) RETURNS int LANGUAGE sql STABLE AS $$
  SELECT count(*)::int FROM cur c JOIN tasks t ON t.id = c.task_id
    JOIN wip_states w ON w.version_id = c.version_id AND w.state_id = c.state_id
   WHERE t.project_id = p AND NOT archived(p) $$;
CREATE FUNCTION wip_count_global() RETURNS int LANGUAGE sql STABLE AS $$
  SELECT coalesce(sum(wip_count_project(p.id)), 0)::int FROM projects p $$;
-- every scope with its count and current limit: one row per project and one for the whole database.
-- STABLE: called in one statement, it sees one snapshot (used for the snapshots taken during the concurrent runs).
CREATE FUNCTION wip_scopes() RETURNS TABLE (scope text, project uuid, cnt int, lim int) LANGUAGE sql STABLE AS $$
  SELECT 'global', NULL::uuid, wip_count_global(), wip_limit_global()
  UNION ALL
  SELECT 'project', p.id, wip_count_project(p.id), wip_limit_project(p.id) FROM projects p $$;
-- the snapshot invariant (only meaningful while no limit is lowered and no project unarchived): no scope above its limit
CREATE FUNCTION wip_over() RETURNS TABLE (scope text, project uuid, cnt int, lim int) LANGUAGE sql STABLE AS $$
  SELECT * FROM wip_scopes() WHERE lim IS NOT NULL AND cnt > lim $$;
-- the WIP rule of one call, judged on the rows: before_p / before_g are the counts taken in the same transaction
-- before the call's rows were written. A scope is violated when its count went up and is above its limit now.
CREATE FUNCTION wip_violations(p uuid, before_p int, before_g int) RETURNS TABLE (rule text, task uuid) LANGUAGE sql STABLE AS $$
  SELECT 'WIP_PROJECT', NULL::uuid FROM (SELECT wip_count_project(p) AS n) x WHERE x.n > before_p AND x.n > wip_limit_project(p)
  UNION ALL
  SELECT 'WIP_GLOBAL', NULL::uuid FROM (SELECT wip_count_global() AS n) x WHERE x.n > before_g AND x.n > wip_limit_global() $$;
