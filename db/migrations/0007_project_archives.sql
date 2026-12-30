-- migrate:up
-- Projects are archived and unarchived: a change adds a row, and a project
-- is archived when its latest row, the one with the largest id, is an
-- archive; no row, not archived. The id is made by the database after the
-- project's lock is taken.
CREATE TYPE archive_change AS ENUM ('archive', 'unarchive');
CREATE TABLE project_archive_changes (
  project_id uuid           NOT NULL REFERENCES projects (id) DEFERRABLE INITIALLY DEFERRED,
  id         uuid           NOT NULL DEFAULT uuidv7(),
  change     archive_change NOT NULL,
  PRIMARY KEY (project_id, id));

-- migrate:down
-- Forward only: a migration is undone by a new one, or from a backup.
