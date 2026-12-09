# karukan

karukan is a workflow-rule engine for kanban boards, with an HTTP JSON API and its records in PostgreSQL. It checks every change to a board against the workflow that you define. It refuses a change that breaks a rule, lists every violation, and writes nothing.

![Claude Code asks karukan to finish a release, is refused because a task it depends on is not done, finishes that task first, and finishes the release](docs/demo/mcp.gif)

## Features

- Versioned workflows: states, transitions, finished and blocked states, conditions, WIP states.
- Many operations on a project in one transaction, checked against the rules as a whole.
- WIP limits per project and for the whole installation.
- Idempotency keys on every write, so a client can retry safely.
- Append-only records that keep every status, wait, and dependency change readable.
- Your own data as JSON documents, validated against JSON Schemas you register.
- Search tasks, projects, and workflows by the fields of their documents, or list the ready tasks.
- MCP tools for AI agents at `/mcp`, and the read tools alone at `/mcp/readonly`.
- Optional HTTPS and mutual TLS, with certificates read again when they change.

## Requirements

- PostgreSQL 18, with no extension. The tests run on PostgreSQL 18.7.
- Go and dbmate, at the versions in `mise.toml`.
- Node.js 22.18 or later, for the TypeScript example in `examples/`. CI runs the example on Node.js 26.13.1.

## Quick start

From the root of a clone, with Docker and [mise](https://mise.jdx.dev), start PostgreSQL and karukan:

```sh
mise install
docker run -d --name karukan-postgres -p 127.0.0.1:5432:5432 \
	-e POSTGRES_PASSWORD=karukan -e POSTGRES_DB=karukan \
	docker.io/library/postgres:18.7-trixie@sha256:eb63372c1e05c755f55fa30cbd07aecc443676fc6c0fa90b9002d01537841e1a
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

## Connect an AI agent

karukan serves AI agents over the [Model Context Protocol](https://modelcontextprotocol.io) at `/mcp`, on the API's port. To add karukan to Claude Code:

```sh
claude mcp add --transport http karukan http://127.0.0.1:8080/mcp
```

[Connect an AI agent](docs/mcp.md) has the read-only endpoint, mutual TLS, the Claude Code plugin, and other clients.

[docs/demo](docs/demo) has the script that seeds the board of the demo above, and the VHS tape that records it.

## Documentation

| Page | Contents |
| --- | --- |
| [Concepts](docs/concepts.md) | Workflows, versions, tasks, and when karukan checks the rules. |
| [API conventions](docs/api.md) | Request bodies, idempotency keys, errors, and pagination. |
| [OpenAPI document](api/openapi.yaml) | Every endpoint, with its requests, responses, errors, and limits. |
| [Configuration](docs/configuration.md) | Environment variables, TLS, timeouts, and logs. |
| [Deploy karukan](docs/deployment.md) | Prepare PostgreSQL, apply the migrations, and run karukan. |
| [Connect an AI agent](docs/mcp.md) | The MCP endpoints, and how to connect Claude Code and other clients. |
| [CONTRIBUTING.md](CONTRIBUTING.md) | Set up the tools, run the checks, and pass CI. |

## Security

karukan has no authentication of its own. Any client that can connect can read and change every record, so let only trusted clients reach karukan. With `KARUKAN_TLS_CLIENT_CA_FILE`, only clients with a certificate from that CA can connect. See [Restrict who can connect](docs/deployment.md#restrict-who-can-connect).

## License

MIT. See [LICENSE](LICENSE).
