-- migrate:up
-- Idempotency keys become any string the client chooses (internal/idempotency),
-- and requests a plain table without pg_partman. A key keeps the time it was
-- stored, and delete_old_requests() deletes the keys older than a day; the
-- operator schedules it (docs/deployment.md). A database migrated before this
-- has requests partitioned by day, and pg_partman in the schema partman
-- (0002, before it was emptied); a new one has the empty partitioned table of
-- 0001. Both end here with the same schema: the rows are copied, each with
-- the time its UUIDv7 key carries.
--
-- pg_partman's maintenance locks its own tables, then requests; this locks
-- requests first, then pg_partman's tables (DROP EXTENSION). So the lock
-- that partman.run_maintenance() (pg_partman 5.5.1) tries first is taken
-- here before anything else: maintenance that holds it is waited for, and
-- maintenance that starts later does nothing. Without pg_partman, nothing
-- else takes it.
SELECT pg_advisory_xact_lock(hashtext('pg_partman run_maintenance'));
ALTER TABLE requests RENAME TO requests_by_day;
ALTER TABLE requests_by_day RENAME CONSTRAINT requests_pkey TO requests_by_day_pkey;
CREATE TABLE requests (
  key        text        NOT NULL,  -- 1 to 255 characters from 0x20 to 0x7E (the service)
  created_at timestamptz NOT NULL DEFAULT now(),
  digest     bytea       NOT NULL,  -- a hash of the request
  response   jsonb       NOT NULL,  -- the first response
  PRIMARY KEY (key));
CREATE INDEX requests_created_at_idx ON requests (created_at);
INSERT INTO requests (key, created_at, digest, response)
  SELECT key::text, uuid_extract_timestamp(key), digest, response FROM requests_by_day;
DROP TABLE requests_by_day;
-- pg_partman's template for requests' partitions is a table of its own,
-- which DROP EXTENSION leaves.
DROP TABLE IF EXISTS partman.template_public_requests;
DROP EXTENSION IF EXISTS pg_partman;
DROP SCHEMA IF EXISTS partman;
GRANT SELECT, INSERT ON requests TO karukan_service;

-- delete_old_requests deletes the keys stored more than a day ago, and returns
-- how many it deleted. It runs as the role that runs the migrations, which
-- owns requests: karukan_service may call it, and may not delete otherwise.
CREATE FUNCTION delete_old_requests() RETURNS bigint
  LANGUAGE sql
  SECURITY DEFINER
  SET search_path = pg_catalog, pg_temp
  AS $$
    WITH deleted AS (
      DELETE FROM public.requests WHERE created_at < now() - interval '1 day' RETURNING 1)
    SELECT count(*) FROM deleted
  $$;
REVOKE EXECUTE ON FUNCTION delete_old_requests() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION delete_old_requests() TO karukan_service;

-- migrate:down
-- Forward only: a migration is undone by a new one, or from a backup.
