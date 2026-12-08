# Deploy karukan

## Prepare PostgreSQL

### Install pg_partman and load its worker

1. Install pg_partman, at the version in the [requirements](../README.md#requirements). The role that applies the migrations creates the extension, so it is usually a superuser.
2. Load the background worker of pg_partman for karukan's database, in `postgresql.conf`. Set `pg_partman_bgw.role` to the role that applies the migrations.

```ini
shared_preload_libraries = 'pg_partman_bgw'
pg_partman_bgw.dbname = 'karukan'
pg_partman_bgw.role = 'postgres'
pg_partman_bgw.interval = 3600
```

The worker creates and drops the daily partitions of the idempotency keys. Without it, every write fails with `500` once the partitions made up to four days ahead run out. If you cannot load the worker, run this statement in karukan's database at least once a day, as the role that applies the migrations:

```sql
CALL partman.run_maintenance_proc();
```

### Create the roles

Create both roles before you apply the migrations:

```sql
CREATE ROLE karukan_service NOLOGIN;
CREATE ROLE karukan LOGIN PASSWORD '<password>' IN ROLE karukan_service;
```

The migrations grant `karukan_service` only `SELECT` and `INSERT`. karukan logs in as the second role, which owns nothing. Never give karukan a role that owns the database, its schema, or its tables, such as the `app` role of CloudNativePG.

### Apply the migrations

Create the database. Then apply `db/migrations` with [dbmate](https://github.com/amacneil/dbmate), at the version in `mise.toml`, on the primary, as the role in `pg_partman_bgw.role`:

```sh
DATABASE_URL='postgres://postgres:<password>@<primary>:5432/karukan?sslmode=require' \
	dbmate --migrations-dir db/migrations --no-dump-schema --migration-lock migrate
```

After a lost connection, run the command again. There are no down migrations.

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
- Run karukan on a network that only trusted clients can reach, or behind a proxy that authenticates clients.

## Run on CloudNativePG

The minimal operand images of [CloudNativePG](https://cloudnative-pg.io), `ghcr.io/cloudnative-pg/postgresql:<version>-minimal-trixie`, do not include pg_partman. Add it as an [image volume extension](https://github.com/cloudnative-pg/cloudnative-pg/blob/main/docs/src/imagevolume_extensions.md), which needs versions of CloudNativePG and Kubernetes that support it.

The `extension` stage of `ci/postgres/Dockerfile` builds the pg_partman image:

```sh
docker build --target extension -t <registry>/pg-partman:<tag> ci/postgres
```

CI also pushes it as `ghcr.io/<owner>/pg-partman:<pg_partman version>-<hash>-<PostgreSQL major>-<Debian release>`, and writes its digest to the summary of the `extension` job. Name the image by its digest in the cluster.

This `Cluster` loads the worker for the `app` database, and declares the roles of karukan:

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
  # Only when the extension image is private.
  imagePullSecrets:
    - name: <pull secret>
  storage:
    size: 10Gi
  postgresql:
    extensions:
      - name: pg_partman
        image:
          reference: ghcr.io/<owner>/pg-partman:<tag>@sha256:<digest>
    shared_preload_libraries:
      - pg_partman_bgw
    parameters:
      pg_partman_bgw.dbname: app
      pg_partman_bgw.role: postgres
      pg_partman_bgw.interval: "3600"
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
