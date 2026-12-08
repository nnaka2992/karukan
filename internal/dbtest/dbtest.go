// Package dbtest gives tests a database of their own: created from
// KARUKAN_TEST_DATABASE_URL, migrated with dbmate from the repository's
// db/migrations as production is, and dropped when the test ends. Service
// gives the same database as a role with the service's grants, so tests can
// run as the service does. Oracle loads the tests' oracle into it.
package dbtest

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// group is the role the service's grants go to (db/migrations/0003), which
// cannot log in; the role the service logs in as is a member of it. Roles
// belong to the server, not to a database, so the migrations do not make it:
// in production it is one of CloudNativePG's managed roles, and here Create
// makes it on the tests' server when it is not there. It stays there.
const group = "karukan_service"

// TestConnections is the most connections one test holds at once, at the
// tests' default size. internal/changes' concurrent tests hold the most: their
// environment's two pools of 4, the two pools of 4 the calls run on, closed
// when the calls end, and one of a second environment's; its deadlock tests
// hold two pools of 4 and one of 8. -changes.long runs 8 calls at once on
// each service and holds more. The tests keep to it by their pools' sizes;
// tools/mutation counts on it.
const TestConnections = 17

// Parallel is how many tests of a package run at once, at most (go test's
// -parallel). The tests of every package share one server, and go test runs
// the packages at once, by default as many tests of each as the machine has
// CPUs, so the connections grew with the CPUs until the server refused them.
// Bounded, the packages that use the server hold at most 83 at once by their
// pools' sizes (internal/changes 2 x 17, internal/api 2 x 8, internal/call
// 2 x 6, internal/mcp 2 x 4, internal/store 2 x 2, and internal/dbtest's 9,
// whose tests run one at a time), within PostgreSQL's default of 100.
// Measured, a whole run of the tests peaks at about 30.
const Parallel = 2

// limited says whether LimitParallel ran in this test binary; New fails a
// test until it has.
var limited atomic.Bool

// LimitParallel lowers fs's test.parallel (go test's -parallel) to Parallel,
// unless it was given. A package whose tests use the server calls it in
// TestMain, with flag.CommandLine, after flag.Parse; New fails its tests
// otherwise.
func LimitParallel(fs *flag.FlagSet) {
	limited.Store(true)
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "test.parallel" })
	f := fs.Lookup("test.parallel")
	if given || f == nil {
		return
	}
	if n, err := strconv.Atoi(f.Value.String()); err == nil {
		_ = f.Value.Set(strconv.Itoa(min(n, Parallel))) // an int flag takes an int
	}
}

// T is what New and Service need of a test; *testing.T has it.
type T interface {
	Helper()
	Context() context.Context
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
	Cleanup(f func())
}

// New creates a fresh, migrated database and returns its URL, as the
// administrator that migrated it; it is dropped when the test ends. The
// server's karukan_service role is made first when it is not there. The test
// fails at once without KARUKAN_TEST_DATABASE_URL. The migrations are
// KARUKAN_MIGRATIONS_DIR's, when set (tools/mutation sets it: gremlins tests
// a copy of the module, outside the repository), else the repository's
// db/migrations above the working directory.
func New(t T) string {
	t.Helper()
	if !limited.Load() {
		t.Fatalf("dbtest.LimitParallel has not run: call it in the package's TestMain, after flag.Parse, so that its tests stay within the server's connections.")
		return ""
	}
	admin := os.Getenv("KARUKAN_TEST_DATABASE_URL")
	if admin == "" {
		t.Fatalf("KARUKAN_TEST_DATABASE_URL is not set; integration tests need PostgreSQL.")
		return ""
	}
	dir := os.Getenv("KARUKAN_MIGRATIONS_DIR")
	var err error
	if dir == "" {
		cwd, _ := os.Getwd()
		dir, err = Migrations(cwd)
	}
	if err == nil {
		var db string
		var drop func(context.Context) error
		db, drop, err = Create(t.Context(), admin, dir)
		if err == nil {
			// The test's context is done by the time it is cleaned up.
			t.Cleanup(func() { report(t, "drop the test database", drop(context.Background())) })
			return db
		}
	}
	t.Fatalf("create the test database: %v", err)
	return ""
}

// Service returns db's URL as a new role with the service's grants: a
// member of karukan_service, as the service's role is in production, so it
// has what the migrations grant that role (db/migrations/0003): SELECT and
// INSERT on every table in the public schema, but no INSERT on dbmate's
// schema_migrations, and no other grant beyond what PostgreSQL gives every
// role (temporary tables, for one), so rows are only ever added.
// The role is dropped when the test ends, before db (cleanups run last
// first).
func Service(t T, db string) string {
	t.Helper()
	service, drop, err := Grant(t.Context(), db)
	if err != nil {
		t.Fatalf("create the service role: %v", err)
		return ""
	}
	t.Cleanup(func() { report(t, "drop the service role", drop(context.Background())) })
	return service
}

//go:embed oracle.sql
var oracle string

// Oracle loads the tests' oracle (oracle.sql: the rules as SQL views and
// functions over the tables, apart from the service's own reads) into db,
// as db's user: the administrator that New returns. The service's role may
// read the views and call the functions.
func Oracle(t T, db string) {
	t.Helper()
	if err := exec1(t.Context(), db, oracle); err != nil {
		t.Fatalf("load the oracle: %v", err)
	}
}

// report fails the test with a failed cleanup.
func report(t T, what string, err error) {
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

// Migrations finds db/migrations in dir or the nearest directory above it.
func Migrations(dir string) (string, error) {
	for {
		candidate := filepath.Join(dir, "db", "migrations")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no db/migrations above the working directory")
		}
		dir = parent
	}
}

// newName names a test database or role; unique, so tests running at once
// on one server never meet (a test of a failure names its own).
var newName = func(kind string) string { return "karukan_test_" + kind + "_" + strings.ToLower(rand.Text()) }

// Create makes a uniquely named database next to admin's, migrated with the
// migrations in dir (dbmate creates it as it migrates), and returns its URL
// and a function that drops it. The migrations grant to karukan_service, so
// it makes that role on admin's server first when it is not there. On
// failure it drops what it created, even when ctx is what ended it.
func Create(ctx context.Context, admin, dir string) (string, func(context.Context) error, error) {
	target, err := url.Parse(admin)
	if err != nil {
		return "", nil, err
	}
	name := newName("db")
	target.Path = "/" + name
	drop := func(ctx context.Context) error { return dropDatabase(ctx, admin, name) }
	err = makeGroup(ctx, admin, group)
	if err == nil {
		err = migrate(ctx, *target, dir)
	}
	if err != nil {
		return "", nil, errors.Join(err, drop(context.WithoutCancel(ctx)))
	}
	return target.String(), drop, nil
}

// makeGroup makes the role name, which cannot log in, on admin's server
// unless it is there. Tests make it at once on one server (test binaries run
// in parallel, and so do gremlins' copies of them), and one CREATE ROLE wins.
// Another finds the role there (42710, duplicate_object), or, when the
// winner has not committed yet, waits for it and then fails on the roles'
// unique index (23505, unique_violation).
func makeGroup(ctx context.Context, admin, name string) error {
	err := exec1(ctx, admin, "CREATE ROLE "+pgx.Identifier{name}.Sanitize()+" NOLOGIN")
	if code := sqlstate(err); code == "42710" || code == "23505" {
		return nil
	}
	return err
}

// migrate runs dbmate on the database, as production is migrated: the URL
// goes in the environment, with sslmode=disable unless it names one.
func migrate(ctx context.Context, target url.URL, dir string) error {
	query := target.Query()
	if !query.Has("sslmode") {
		query.Set("sslmode", "disable")
	}
	target.RawQuery = query.Encode()
	cmd := exec.CommandContext(ctx, "dbmate", "--migrations-dir", dir, "--no-dump-schema", "--migration-lock", "up")
	cmd.Env = append(os.Environ(), "DATABASE_URL="+target.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("dbmate: %w: %s", err, out)
	}
	return nil
}

func dropDatabase(ctx context.Context, admin, name string) error {
	return exec1(ctx, admin, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
}

// Grant makes a uniquely named role that logs in with a password and is a
// member of karukan_service (as db's own user), and returns db's URL as that
// role and a function that drops it. It grants nothing itself: the role has
// what the migrations granted karukan_service.
func Grant(ctx context.Context, db string) (string, func(context.Context) error, error) {
	target, err := url.Parse(db)
	if err != nil {
		return "", nil, err
	}
	role, password := newName("svc"), rand.Text()
	ident := pgx.Identifier{role}.Sanitize()
	// One statement, so a failure leaves no role to drop. rand.Text is
	// base32: nothing in the password needs quoting.
	if err := exec1(ctx, db, "CREATE ROLE "+ident+" LOGIN PASSWORD '"+password+"' IN ROLE "+pgx.Identifier{group}.Sanitize()); err != nil {
		return "", nil, err
	}
	drop := func(ctx context.Context) error {
		// DROP OWNED BY drops what the role came to own in db, which DROP
		// ROLE would refuse; it is granted nothing there itself.
		return errors.Join(exec1(ctx, db, "DROP OWNED BY "+ident), exec1(ctx, db, "DROP ROLE "+ident))
	}
	target.User = url.UserPassword(role, password)
	return target.String(), drop, nil
}

// sqlstate is the PostgreSQL error code of err, or "".
func sqlstate(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// exec1 runs one statement on a connection of its own.
func exec1(ctx context.Context, db, sql string) error {
	conn, err := pgx.Connect(ctx, db)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	_, err = conn.Exec(ctx, sql)
	return err
}
