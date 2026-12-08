#!/bin/sh
# Checks karukan as CI does: golangci-lint (gofmt, goimports, gocognit <= 10),
# go vet, the tests with every statement of internal/ covered, a build of
# every command, the tools' versions in step (tools/consistency), and the
# text rules of AGENTS.md (tools/repolint). main packages only wire
# dependencies together; they are built, not unit-tested.
# With sqlc.yaml, the generated queries are checked against it and the
# migrations (sqlc diff). The tests need PostgreSQL (KARUKAN_TEST_DATABASE_URL,
# CONTRIBUTING.md) and dbmate.
#
# Usage: scripts/check.sh, from anywhere in the repository.
set -eu
cd "$(dirname "$0")/.."
if [ -f sqlc.yaml ]; then
  sqlc diff
fi
golangci-lint run ./...
go vet ./...
# With a C compiler (CI's job container has one), the race detector runs too.
race=""
if command -v cc > /dev/null 2>&1; then
  race="-race"
  export CGO_ENABLED=1
  echo "check.sh: the tests run with the race detector"
elif [ "${CI:-}" = "true" ]; then
  # CI must run the race detector: its Go image has a C compiler.
  echo "check.sh: CI has no C compiler, so the race detector cannot run" >&2
  exit 1
else
  echo "check.sh: no C compiler here; the tests run without the race detector" >&2
fi
go test $race -coverprofile=coverage.out ./internal/...
# Every block of the profile with a statement ran: a line's last two fields
# are its statements and how many times it ran. Not the rounded total, which
# shows 100.0% with one statement in 2,000 uncovered. A block without
# statements (an empty function's body) cannot run, so it does not count.
if ! awk 'NR > 1 && $(NF-1) > 0 && $NF == 0 { print; bad = 1 } END { exit bad }' coverage.out > coverage.missed; then
  echo "Not every statement of internal/ is covered:" >&2
  cat coverage.missed >&2
  exit 1
fi
# No VCS stamp: CI checks out as another user than the job runs as.
go build -buildvcs=false -trimpath -o dist/ ./...
go run ./tools/consistency
go run ./tools/repolint
