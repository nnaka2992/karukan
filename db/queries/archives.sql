-- Archived projects. A change's row id is made by the database after the
-- project's lock, so a project's ids are in the order its rows commit.

-- ProjectArchived is whether the project is archived: its latest change is
-- an archive. No row when the project is not there.
-- name: ProjectArchived :one
SELECT coalesce((SELECT a.change = 'archive' FROM project_archive_changes AS a
                  WHERE a.project_id = p.id ORDER BY a.id DESC LIMIT 1), false)::boolean AS archived
  FROM projects AS p
 WHERE p.id = sqlc.arg(id);

-- InsertArchiveChange archives the project, or unarchives it.
-- name: InsertArchiveChange :one
INSERT INTO project_archive_changes (project_id, change)
VALUES (sqlc.arg(project_id), (CASE WHEN sqlc.arg(archive)::boolean THEN 'archive' ELSE 'unarchive' END)::archive_change)
RETURNING id;
