# Contributing to karukan

Issues are welcome: report a bug or propose a change in an issue. This repository does not accept pull requests from outside contributors; only collaborators can open them.

## Set up

```sh
mise install
```

You also need Docker. The tests need PostgreSQL with pg_partman, and a superuser in `KARUKAN_TEST_DATABASE_URL`:

```sh
docker build -t karukan-postgres ci/postgres
docker run -d --name karukan-test-postgres -p 127.0.0.1:5432:5432 \
	-e POSTGRES_PASSWORD=karukan karukan-postgres
export KARUKAN_TEST_DATABASE_URL='postgres://postgres:karukan@127.0.0.1:5432/postgres'
```

## Run the checks

```sh
scripts/check.sh
```

The script runs `sqlc diff`, golangci-lint, `go vet`, the tests of `internal/` with every statement covered, a build of every command, `tools/consistency`, and `tools/repolint`, which checks the rules in `AGENTS.md`. CI also runs the tests with the race detector, which needs a C compiler. After you change `db/queries` or a migration, run `sqlc generate`.

The tests share one server. A test holds at most `dbtest.TestConnections` (17) connections. Each package that uses the server calls `dbtest.LimitParallel` in its `TestMain`, after `flag.Parse`.

Pure functions need property tests with [rapid](https://pkg.go.dev/pgregory.net/rapid), which use the seed 1. To try another seed, pass `-rapid.seed` or set `RAPID_SEED`. To run the random tests of `internal/changes` at full size, in several minutes:

```sh
go test ./internal/changes/ -run 'Random|Services' -args -changes.long
```

## Run the mutation tests

CI does not run the mutation tests, so run them before you push. A run can take several gigabytes of memory.

```sh
go run ./tools/mutation          # compared with main
go run ./tools/mutation <base>   # compared with another branch
```

The tool mutates the packages whose tests changed since the branch left the base. A run fails when a mutant survives, or when gremlins cannot run a mutant outside a `const` declaration. Go's coverage has no block for the cases of a `switch` without a tag, or for the initial value of a package-level `var`. Write such code as an `if`, or inside a function.

## Change the API or the database

- Change `api/openapi.yaml` with the API, with examples recorded from a running karukan. The tests of `internal/api` fail until the document matches the server.
- Add each schema change as a new migration in `db/migrations`. Migrations only go forward. karukan's database role can only read and add rows, so write new state as new rows.

## Check the container image

```sh
docker build -t karukan:dev . && ./smoke.sh karukan:dev
```

For Podman, set `DOCKER=podman`.

## Pass CI

Open the pull request from a branch against `main`. The `ci` job must pass. The jobs run only for pushes and runs that the owner of the repository starts. They use the runner that the repository variable `KARUKAN_RUNNER` names, or else `ubuntu-latest`. A self-hosted runner needs Docker. A push that changes only Markdown files, `docs/` or `LICENSE` runs no CI, so run `scripts/check.sh` for it yourself.
