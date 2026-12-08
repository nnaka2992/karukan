# karukan

karukan is a workflow-rule engine for kanban boards, with an HTTP JSON API and its records in PostgreSQL. It checks every change to a board against the workflow that you define. It refuses a change that breaks a rule, lists every violation, and writes nothing.

## Features

- Versioned workflows: states, transitions, finished and blocked states, conditions, WIP states.
- Many operations on a project in one transaction, checked against the rules as a whole.
- WIP limits per project and for the whole installation.
- Idempotency keys on every write, so a client can retry safely.
- Append-only records that keep every status, wait, and dependency change readable.
- Your own data as JSON documents, validated against JSON Schemas you register.
- One read lists the tasks that are ready to start.
- Optional HTTPS and mutual TLS, with certificates read again when they change.

## Requirements

- PostgreSQL 18.7 with pg_partman 5.5.1. `ci/postgres/Dockerfile` builds an image with both.
- Go and dbmate, at the versions in `mise.toml`.
- Node.js 22.18 or later, for the TypeScript example in `examples/`. CI runs the example on Node.js 26.13.1.

## Quick start

From the root of a clone, with Docker and [mise](https://mise.jdx.dev), start PostgreSQL and karukan:

```sh
mise install
docker build -t karukan-postgres ci/postgres
docker run -d --name karukan-postgres -p 127.0.0.1:5432:5432 \
	-e POSTGRES_PASSWORD=karukan -e POSTGRES_DB=karukan karukan-postgres \
	-c shared_preload_libraries=pg_partman_bgw \
	-c pg_partman_bgw.dbname=karukan -c pg_partman_bgw.role=postgres
until docker exec karukan-postgres pg_isready -q -h 127.0.0.1 -U postgres; do sleep 1; done
docker exec karukan-postgres psql -U postgres \
	-c 'CREATE ROLE karukan_service NOLOGIN' \
	-c "CREATE ROLE karukan LOGIN PASSWORD 'karukan' IN ROLE karukan_service"
DATABASE_URL='postgres://postgres:karukan@127.0.0.1:5432/karukan?sslmode=disable' \
	dbmate --migrations-dir db/migrations --no-dump-schema migrate
KARUKAN_DATABASE_URL='postgres://karukan:karukan@127.0.0.1:5432/karukan?sslmode=disable' \
KARUKAN_PORT=8080 go run .
```

In another terminal, run `node examples/quickstart.ts`. [The example](examples/quickstart.ts) creates a workflow and two tasks, and shows a change that karukan refuses. To remove the database, run `docker rm -f karukan-postgres`.

## Documentation

| Page | Contents |
| --- | --- |
| [Concepts](docs/concepts.md) | Workflows, versions, tasks, and when karukan checks the rules. |
| [API conventions](docs/api.md) | Request bodies, idempotency keys, errors, and pagination. |
| [OpenAPI document](api/openapi.yaml) | Every endpoint, with its requests, responses, errors, and limits. |
| [Configuration](docs/configuration.md) | Environment variables, TLS, timeouts, and logs. |
| [Deploy karukan](docs/deployment.md) | Prepare PostgreSQL, apply the migrations, and run karukan. |
| [CONTRIBUTING.md](CONTRIBUTING.md) | Set up the tools, run the checks, and pass CI. |

## Security

karukan has no authentication of its own. Any client that can connect can read and change every record, so let only trusted clients reach karukan. With `KARUKAN_TLS_CLIENT_CA_FILE`, only clients with a certificate from that CA can connect. See [Restrict who can connect](docs/deployment.md#restrict-who-can-connect).

## License

MIT. See [LICENSE](LICENSE).
