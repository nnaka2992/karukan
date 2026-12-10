# Deploy karukan

## Prepare PostgreSQL

karukan needs PostgreSQL 18, with no extension.

### Create the roles

Create both roles before you apply the migrations:

```sql
CREATE ROLE karukan_service NOLOGIN;
CREATE ROLE karukan LOGIN PASSWORD '<password>' IN ROLE karukan_service;
```

The migrations grant `karukan_service` only `SELECT` and `INSERT`. karukan logs in as the second role, which owns nothing. Never give karukan a role that owns the database, its schema, or its tables, such as the `app` role of CloudNativePG.

### Apply the migrations

Create the database. Then apply `db/migrations` with [dbmate](https://github.com/amacneil/dbmate), at the version in `mise.toml`, on the primary, always as one role that may create tables, such as `postgres`:

```sh
DATABASE_URL='postgres://postgres:<password>@<primary>:5432/karukan?sslmode=require' \
	dbmate --migrations-dir db/migrations --no-dump-schema --migration-lock migrate
```

After a lost connection, run the command again. There are no down migrations.

An installation from before migration 0006 used pg_partman, which 0006 drops. After 0006, remove `pg_partman_bgw` from `shared_preload_libraries`, and remove the files of pg_partman.

### Delete old idempotency keys

karukan deletes no idempotency key itself. Call `delete_old_requests()` in karukan's database periodically, as `karukan` or another member of `karukan_service`. It deletes the keys stored more than a day ago, and returns how many it deleted. Hourly is enough. With [pg_cron](https://github.com/citusdata/pg_cron), in the database where pg_cron is installed:

```sql
SELECT cron.schedule_in_database('karukan-delete-old-requests', '0 * * * *',
	'SELECT delete_old_requests()', 'karukan', 'karukan');
```

Any scheduler that can run this statement works, such as cron with psql, or a Kubernetes CronJob.

## Run karukan

CD pushes the image of every commit on `main` that passed CI to `ghcr.io/<owner>/karukan:<commit SHA>`. The image has no shell and runs as the user 65532. To build it yourself:

```sh
docker build -t karukan .
```

Apply the migrations of a commit before you start its image, with the settings in [Configuration](configuration.md):

```sh
docker run -d --name karukan -p 8080:8080 \
	-e KARUKAN_DATABASE_URL='postgres://karukan:<password>@<host>:5432/karukan?sslmode=verify-full' \
	-e KARUKAN_PORT=8080 \
	ghcr.io/<owner>/karukan:<commit SHA>
```

Several instances can share one database.

## Restrict who can connect

karukan has no accounts, so any client that can connect can read and change every record. Limit who can connect in one of these ways:

- Require client certificates with `KARUKAN_TLS_CLIENT_CA_FILE`, as [TLS](configuration.md#tls) describes. karukan checks no CRL and no OCSP, so to revoke a certificate, remove its CA from the file.
- Run karukan on a network that only trusted clients can reach, or behind a proxy that authenticates clients. Over HTTP, also list the names that clients use in `KARUKAN_ALLOWED_HOSTS`, as [Configuration](configuration.md) describes.

## Run on CloudNativePG

The minimal operand images of [CloudNativePG](https://cloudnative-pg.io), `ghcr.io/cloudnative-pg/postgresql:<version>-minimal-trixie`, are enough. This `Cluster` declares the roles of karukan:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: karukan-db
spec:
  instances: 3
  imageName: ghcr.io/cloudnative-pg/postgresql:<version>-minimal-trixie
  # The -superuser secret, for applying the migrations as postgres.
  enableSuperuserAccess: true
  storage:
    size: 10Gi
  managed:
    roles:
      - name: karukan_service
        login: false
      - name: karukan
        login: true
        inRoles:
          - karukan_service
        passwordSecret:
          name: karukan-db-karukan
```

`karukan-db-karukan` is a `kubernetes.io/basic-auth` secret whose `username` is `karukan`. Give karukan these credentials, never the `karukan-db-app` secret.

Apply the migrations as `postgres`, with the password in the `karukan-db-superuser` secret:

```sh
DATABASE_URL='postgres://postgres:<password>@karukan-db-rw:5432/app?sslmode=require' \
	dbmate --migrations-dir db/migrations --no-dump-schema --migration-lock migrate
```

karukan connects to the same service as `karukan`:

```text
postgres://karukan:<password>@karukan-db-rw:5432/app?sslmode=require
```
