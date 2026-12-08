# PostgreSQL with pg_partman, in two images built from the one base below:
# - tests, the last stage (so `podman build ci/postgres` gives it): the
#   official image with pg_partman, which the migrations create (CI's service
#   containers cannot add an extension). CI pushes it to
#   ghcr.io/<owner>/pg-partman-postgres (.github/workflows/ci.yml); locally:
#   README. The tests check that the server has the versions named here.
# - extension: pg_partman alone, laid out as CloudNativePG's image volume
#   extensions are, for production's CloudNativePG (README). CI pushes it to
#   ghcr.io/<owner>/pg-partman.
# postgres:18.7-trixie of 2026-11-20 (the later builds were not yet 15 days
# old); pg_partman 5.5.1 (2026-11-17), from PGDG as the image's PostgreSQL.
FROM docker.io/library/postgres:18.7-trixie@sha256:eb63372c1e05c755f55fa30cbd07aecc443676fc6c0fa90b9002d01537841e1a AS base
RUN apt-get update \
 && apt-get install -y --no-install-recommends postgresql-18-partman=5.5.1-1.pgdg13+1 \
 && rm -rf /var/lib/apt/lists/*

# What PostgreSQL loads of the package (dpkg -L postgresql-18-partman): the
# control file and SQL scripts under share/extension/, the background worker
# under lib/ (it needs only libc), and the license, as CloudNativePG's own
# extension images carry it. Not the package's Python scripts, nor the
# worker's JIT bitcode: it has no SQL function to inline. The paths name
# FROM's major again; with another, these COPYs find nothing and fail.
FROM scratch AS extension
COPY --from=base /usr/share/postgresql/18/extension/pg_partman* /share/extension/
COPY --from=base /usr/lib/postgresql/18/lib/pg_partman_bgw.so /lib/
COPY --from=base /usr/share/doc/postgresql-18-partman/copyright /licenses/postgresql-18-partman/

FROM base AS tests
