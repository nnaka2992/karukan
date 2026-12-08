-- migrate:up
-- A wait's close is named by its own id, as every other record is (the
-- attach_documents target, db/queries/changes.sql's WaitCloseInProject). The
-- ids of waits, status rows and dependency changes are unique (0001); this
-- makes the closes' ids unique too, and indexes the lookup.
CREATE UNIQUE INDEX wait_closes_id_key ON wait_closes (id);

-- migrate:down
-- Forward only: a migration is undone by a new one, or from a backup.
