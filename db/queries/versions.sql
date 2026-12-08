-- Versions: a version's registration writes every row of it in one call, and
-- documents are attached to it later. Each table's rows go in one statement,
-- from arrays; two arrays of one statement are of one length, and unnest in
-- the select list pairs their elements.

-- NewIDs makes n ids, in order: the ids of the records a call makes, before
-- it writes them (a version and its new states name each other).
-- name: NewIDs :one
SELECT array(SELECT uuidv7() FROM generate_series(1, sqlc.arg(n)::int))::uuid[] AS ids;

-- CarriedStates is those of the states that are a state of one of the
-- workflow's versions.
-- name: CarriedStates :one
SELECT array(
  SELECT DISTINCT s.state_id
    FROM version_states AS s
    JOIN versions AS v ON v.id = s.version_id
   WHERE v.workflow_id = sqlc.arg(workflow_id) AND s.state_id = ANY (sqlc.arg(states)::uuid[]))::uuid[] AS states;

-- name: InsertVersion :exec
INSERT INTO versions (workflow_id, id, initial_state)
VALUES (sqlc.arg(workflow_id), sqlc.arg(id), sqlc.arg(initial_state));

-- name: InsertVersionStates :exec
INSERT INTO version_states (version_id, state_id, name)
SELECT sqlc.arg(version_id), unnest(sqlc.arg(states)::uuid[]), unnest(sqlc.arg(names)::text[]);

-- name: InsertTransitions :exec
INSERT INTO transitions (version_id, from_state, to_state)
SELECT sqlc.arg(version_id), unnest(sqlc.arg(from_states)::uuid[]), unnest(sqlc.arg(to_states)::uuid[]);

-- name: InsertConditions :exec
INSERT INTO conditions (version_id, state_id, relation)
SELECT sqlc.arg(version_id), unnest(sqlc.arg(states)::uuid[]), unnest(sqlc.arg(relations)::text[])::relation;

-- name: InsertBlockedStates :exec
INSERT INTO blocked_states (version_id, state_id)
SELECT sqlc.arg(version_id), unnest(sqlc.arg(states)::uuid[]);

-- name: InsertFinishedStates :exec
INSERT INTO finished_states (version_id, state_id)
SELECT sqlc.arg(version_id), unnest(sqlc.arg(states)::uuid[]);

-- name: InsertWIPStates :exec
INSERT INTO wip_states (version_id, state_id)
SELECT sqlc.arg(version_id), unnest(sqlc.arg(states)::uuid[]);

-- name: InsertDepthLimit :exec
INSERT INTO version_depth_limits (version_id, max_depth)
VALUES (sqlc.arg(version_id), sqlc.arg(max_depth));

-- name: InsertSiblingOnly :exec
INSERT INTO version_sibling_only_dependencies (version_id) VALUES (sqlc.arg(version_id));

-- VersionExists says whether the workflow is there, and whether the version
-- is one of its versions.
-- name: VersionExists :one
SELECT EXISTS (SELECT FROM workflows AS w WHERE w.id = sqlc.arg(workflow_id)) AS workflow,
       EXISTS (SELECT FROM versions AS v WHERE v.workflow_id = sqlc.arg(workflow_id) AND v.id = sqlc.arg(version_id)) AS version;

-- name: InsertVersionDocument :exec
INSERT INTO version_documents (version_id, document_id)
VALUES (sqlc.arg(version_id), sqlc.arg(document_id));
