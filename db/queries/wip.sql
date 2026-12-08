-- WIP limits. A limit's row id is made by the database after the WIP lock,
-- so the ids are in the order the rows commit.

-- LockWIP takes the WIP lock, one for all of karukan, exclusively until the
-- transaction ends: the int4 pair (0x57495030, 0), apart from the projects'
-- and tasks' bigint keys. 1464422448 is 0x57495030 ("WIP0").
-- name: LockWIP :exec
SELECT pg_advisory_xact_lock(1464422448, 0);

-- InsertProjectWIPLimit adds a project's limit; no row when the project is
-- not there.
-- name: InsertProjectWIPLimit :one
INSERT INTO project_wip_limits (project_id, max_wip)
SELECT p.id, sqlc.arg(max_wip) FROM projects AS p WHERE p.id = sqlc.arg(project_id)
RETURNING id;

-- name: InsertGlobalWIPLimit :one
INSERT INTO global_wip_limits (max_wip) VALUES (sqlc.arg(max_wip)) RETURNING id;
