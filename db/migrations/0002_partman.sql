-- migrate:up
-- Empty: this migration once created pg_partman and requests' daily
-- partitions. karukan needs no extension now, so a new database must not
-- create it; 0006 removes it from a database that ran this before. The file
-- stays so that dbmate finds every version it recorded.

-- migrate:down
-- Forward only: a migration is undone by a new one, or from a backup.
