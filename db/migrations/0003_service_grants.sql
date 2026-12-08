-- migrate:up
-- The service's grants: it reads and adds rows, and nothing else (0001). They
-- go to karukan_service, a NOLOGIN group role that the role the service logs
-- in as is a member of. Roles belong to the cluster, not to a database, so
-- they are made before the migrations (production: CloudNativePG's managed
-- roles; the tests: internal/dbtest) and this one assumes it.
GRANT SELECT, INSERT ON ALL TABLES IN SCHEMA public TO karukan_service;
-- dbmate's own table: the service may read which migrations ran, not add one.
REVOKE INSERT ON schema_migrations FROM karukan_service;
-- The tables made later in public get the same: later migrations' and
-- requests' partitions, which pg_partman makes (0002; INSERT and SELECT
-- through requests check only its own grants, so this is for reading a
-- partition directly). Default privileges cover only the tables of the role
-- that runs this: postgres, which runs the migrations and pg_partman's
-- background worker (docs/deployment.md).
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT ON TABLES TO karukan_service;

-- migrate:down
-- Forward only: a migration is undone by a new one, or from a backup.
