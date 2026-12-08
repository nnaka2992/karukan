-- migrate:up
-- requests' daily partitions, made and dropped by pg_partman (with
-- pg_partman_bgw in shared_preload_libraries in production). Like every
-- migration, this runs as postgres, the role pg_partman's worker runs as, so
-- one role owns the tables and the partitions (docs/deployment.md).
CREATE SCHEMA partman;
CREATE EXTENSION pg_partman SCHEMA partman;
SELECT partman.create_parent(
  p_parent_table  := 'public.requests',
  p_control       := 'key',
  p_interval      := '1 day',
  p_default_table := false,                          -- a key outside the partitions fails its INSERT
  p_time_encoder  := 'partman.uuid7_time_encoder',
  p_time_decoder  := 'partman.uuid7_time_decoder');  -- premake is the default 4 (four days ahead)
UPDATE partman.part_config
   SET retention = '1 day',            -- a day's partition is dropped the day after next
       retention_keep_table = false,   -- the default, true, only detaches it
       -- The default, false, stops making today's partition once writes pause
       -- for longer than premake's days, and every INSERT then fails.
       infinite_time_partitions = true
 WHERE parent_table = 'public.requests';

-- migrate:down
-- Forward only: a migration is undone by a new one, or from a backup.
