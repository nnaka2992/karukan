package dbtest

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nnaka2992/karukan/internal/consistency"
)

// fake is a test whose failures and cleanups are recorded, not acted on.
type fake struct {
	*testing.T
	fatal    []string
	errors   []string
	cleanups []func()
}

func (f *fake) Fatalf(format string, args ...any) {
	f.fatal = append(f.fatal, fmt.Sprintf(format, args...))
}
func (f *fake) Errorf(format string, args ...any) {
	f.errors = append(f.errors, fmt.Sprintf(format, args...))
}
func (f *fake) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }

// cleanUp runs the cleanups last first, as testing does.
func (f *fake) cleanUp() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
}

// count is the number of rows of an admin query with one argument.
func count(t *testing.T, sql, arg string) int {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), os.Getenv("KARUKAN_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var n int
	if err := conn.QueryRow(t.Context(), sql, arg).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func databases(t *testing.T, name string) int {
	t.Helper()
	return count(t, "SELECT count(*) FROM pg_database WHERE datname = $1", name)
}

func roles(t *testing.T, name string) int {
	t.Helper()
	return count(t, "SELECT count(*) FROM pg_roles WHERE rolname = $1", name)
}

func dbName(t *testing.T, url string) string {
	t.Helper()
	i := strings.LastIndex(url, "/")
	return strings.SplitN(url[i+1:], "?", 2)[0]
}

// own names the next database or role newName makes.
func own(t *testing.T, name string) {
	t.Helper()
	made := newName
	newName = func(string) string { return name }
	t.Cleanup(func() { newName = made })
}

func TestNewMakesAMigratedDatabaseThatIsDroppedAfterTheTest(t *testing.T) {
	f := &fake{T: t}
	url := New(f)
	name := dbName(t, url)
	if !strings.HasPrefix(name, "karukan_test_db_") || name != strings.ToLower(name) || len(f.fatal) > 0 {
		t.Fatalf("New() = %q, %v", url, f.fatal)
	}
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	var tables, partitioned int
	err = conn.QueryRow(t.Context(), `SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename IN ('task_status', 'finished_states')`).Scan(&tables)
	if err == nil {
		err = conn.QueryRow(t.Context(), `SELECT count(*) FROM partman.part_config WHERE parent_table = 'public.requests' AND infinite_time_partitions`).Scan(&partitioned)
	}
	_ = conn.Close(t.Context())
	if err != nil || tables != 2 || partitioned != 1 {
		t.Fatalf("tables %d, requests' partitions %d, %v", tables, partitioned, err)
	}
	if databases(t, name) != 1 || len(f.cleanups) != 1 {
		t.Fatal("the database is not there, or not cleaned up")
	}
	f.cleanUp()
	if databases(t, name) != 0 || len(f.errors) > 0 {
		t.Fatalf("the database is still there: %v", f.errors)
	}
}

// The migrations grant to karukan_service, which New makes on the server.
func TestNewMakesTheServicesGroup(t *testing.T) {
	New(t)
	if count(t, "SELECT count(*) FROM pg_roles WHERE rolname = $1 AND NOT rolcanlogin", group) != 1 {
		t.Fatalf("no %s that cannot log in", group)
	}
}

func TestEachDatabaseIsNew(t *testing.T) {
	first, second := New(t), New(t)
	if dbName(t, first) == dbName(t, second) {
		t.Fatal("one name twice")
	}
}

func TestNewFailsWithoutTheAdminURL(t *testing.T) {
	t.Setenv("KARUKAN_TEST_DATABASE_URL", "")
	f := &fake{T: t}
	if url := New(f); url != "" || len(f.fatal) != 1 || f.fatal[0] != "KARUKAN_TEST_DATABASE_URL is not set; integration tests need PostgreSQL." {
		t.Fatalf("New() = %q, %v", url, f.fatal)
	}
}

func TestNewTakesTheMigrationsDirectoryFromItsVariable(t *testing.T) {
	t.Setenv("KARUKAN_MIGRATIONS_DIR", broken(t))
	f := &fake{T: t}
	if url := New(f); url != "" || len(f.fatal) != 1 || !strings.Contains(f.fatal[0], "nonsense") {
		t.Fatalf("New() = %q, %v", url, f.fatal)
	}
}

func TestNewFailsWithoutMigrations(t *testing.T) {
	t.Setenv("KARUKAN_MIGRATIONS_DIR", "")
	t.Chdir(t.TempDir())
	f := &fake{T: t}
	if url := New(f); url != "" || len(f.fatal) != 1 || !strings.Contains(f.fatal[0], "no db/migrations above") {
		t.Fatalf("New() = %q, %v", url, f.fatal)
	}
}

func TestAFailedCleanupIsReported(t *testing.T) {
	f := &fake{T: t}
	report(f, "drop it", nil)
	report(f, "drop it", errors.New("gone"))
	if len(f.errors) != 1 || f.errors[0] != "drop it: gone" {
		t.Fatalf("reported %v", f.errors)
	}
}

func TestMigrationsIsFoundAboveTheDirectory(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(filepath.Join(root, "db", "migrations"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{root, deep} {
		if got, err := Migrations(dir); err != nil || got != filepath.Join(root, "db", "migrations") {
			t.Fatalf("Migrations(%q) = %q, %v", dir, got, err)
		}
	}
	// A file of that name is no directory.
	if err := os.WriteFile(filepath.Join(deep, "db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Migrations(filepath.Join(deep, "db")); err != nil || got != filepath.Join(root, "db", "migrations") {
		t.Fatalf("Migrations() = %q, %v", got, err)
	}
}

// broken is a migrations directory whose migration fails.
func broken(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "1_broken.sql"), []byte("-- migrate:up\nSELECT nonsense;\n-- migrate:down\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// repository is the repository's migrations; where tools/mutation says
// they are, as its copy of the module is outside the repository.
func repository(t *testing.T) string {
	t.Helper()
	if dir := os.Getenv("KARUKAN_MIGRATIONS_DIR"); dir != "" {
		return dir
	}
	cwd, _ := os.Getwd()
	dir, err := Migrations(cwd)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

const unreachable = "postgres://postgres@127.0.0.1:1/postgres?connect_timeout=1"

func TestCreateRejectsAnAdminURLThatIsNoURL(t *testing.T) {
	if _, _, err := Create(t.Context(), "postgres://a b:%zz@x", repository(t)); err == nil {
		t.Fatal("no error")
	}
}

func TestAFailedMigrationDropsTheDatabaseItMade(t *testing.T) {
	// Its own name: other tests make and drop databases on the same server
	// meanwhile, so a count of them all would not tell.
	name := "karukan_test_failed_" + strings.ToLower(rand.Text())
	own(t, name)
	url, drop, err := Create(t.Context(), os.Getenv("KARUKAN_TEST_DATABASE_URL"), broken(t))
	if url != "" || drop != nil || err == nil || !strings.Contains(err.Error(), "nonsense") {
		t.Fatalf("Create() = %q, %v", url, err)
	}
	if databases(t, name) != 0 {
		t.Fatal("the database was left")
	}
}

// A Create that ctx ended still drops the database: the drop does not use
// the ended ctx. The database is made first, as dbmate would have; the ended
// ctx stops Create at its first step, making karukan_service.
func TestACancelledCreateDropsTheDatabase(t *testing.T) {
	name := "karukan_test_cancelled_" + strings.ToLower(rand.Text())
	own(t, name)
	admin := os.Getenv("KARUKAN_TEST_DATABASE_URL")
	if err := exec1(t.Context(), admin, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Create(ctx, admin, repository(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Create() = %v, want context.Canceled", err)
	}
	if databases(t, name) != 0 {
		t.Fatal("the database was left")
	}
}

// The tests run on the PostgreSQL and pg_partman ci/postgres/Dockerfile
// names. Its FROM pins a digest, which is what is pulled, and
// tools/consistency reads only the tag next to it.
func TestTheServerIsTheDockerfiles(t *testing.T) {
	dockerfile, err := os.ReadFile(filepath.Join(repository(t), "..", "..", "ci", "postgres", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	pg, partman := consistency.TestDBVersions(string(dockerfile))
	conn, err := pgx.Connect(t.Context(), New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var server, extension string
	if err := conn.QueryRow(t.Context(), `SELECT split_part(current_setting('server_version'), ' ', 1),
		(SELECT extversion FROM pg_extension WHERE extname = 'pg_partman')`).Scan(&server, &extension); err != nil {
		t.Fatal(err)
	}
	if server != pg || extension != partman {
		t.Fatalf("the server is PostgreSQL %s with pg_partman %s; ci/postgres/Dockerfile names %s and %s", server, extension, pg, partman)
	}
}

// Both failures are reported: making karukan_service, before the
// migrations, and the drop.
func TestAnUnreachableServerFailsTheRoleAndTheDrop(t *testing.T) {
	_, _, err := Create(t.Context(), unreachable, repository(t))
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) || len(joined.Unwrap()) != 2 || strings.Contains(err.Error(), "dbmate") || !strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("Create() = %v", err)
	}
}

// groupName is a role name of a test's own, dropped when the test ends.
func groupName(t *testing.T) string {
	t.Helper()
	name := "karukan_test_group_" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		if err := exec1(context.Background(), os.Getenv("KARUKAN_TEST_DATABASE_URL"), "DROP ROLE IF EXISTS "+name); err != nil {
			t.Error(err)
		}
	})
	return name
}

func TestMakeGroupMakesARoleThatCannotLogIn(t *testing.T) {
	name := groupName(t)
	if err := makeGroup(t.Context(), os.Getenv("KARUKAN_TEST_DATABASE_URL"), name); err != nil {
		t.Fatal(err)
	}
	if count(t, "SELECT count(*) FROM pg_roles WHERE rolname = $1 AND NOT rolcanlogin", name) != 1 {
		t.Fatal("no such role")
	}
}

// A role that is there (42710, duplicate_object) is left as it is.
func TestMakeGroupLeavesARoleThatIsThere(t *testing.T) {
	name, admin := groupName(t), os.Getenv("KARUKAN_TEST_DATABASE_URL")
	if err := exec1(t.Context(), admin, "CREATE ROLE "+name+" NOLOGIN"); err != nil {
		t.Fatal(err)
	}
	if err := makeGroup(t.Context(), admin, name); err != nil {
		t.Fatal(err)
	}
}

// Another session's CREATE ROLE that has not committed holds up makeGroup's
// on the roles' unique index; when it commits, makeGroup's fails with 23505,
// unique_violation, and the role it wanted is there.
func TestMakeGroupWaitsForAnotherSessionThatMakesTheRole(t *testing.T) {
	name, admin := groupName(t), os.Getenv("KARUKAN_TEST_DATABASE_URL")
	conn, err := pgx.Connect(t.Context(), admin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "CREATE ROLE "+name+" NOLOGIN"); err != nil {
		t.Fatal(err)
	}
	made := make(chan error, 1)
	go func() { made <- makeGroup(t.Context(), admin, name) }()
	waiting := `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query = $1`
	for count(t, waiting, `CREATE ROLE "`+name+`" NOLOGIN`) == 0 {
		select {
		case err := <-made:
			t.Fatalf("makeGroup() = %v without waiting for the other session", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-made; err != nil {
		t.Fatalf("makeGroup() = %v", err)
	}
}

// Test binaries and gremlins' copies of them make karukan_service at once on
// one server: every one of them succeeds, and there is one role.
func TestMakeGroupAtOnce(t *testing.T) {
	name, admin := groupName(t), os.Getenv("KARUKAN_TEST_DATABASE_URL")
	const n = 8
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			errs[i] = makeGroup(t.Context(), admin, name)
		})
	}
	close(start)
	wg.Wait()
	if err := errors.Join(errs...); err != nil || roles(t, name) != 1 {
		t.Fatalf("makeGroup() = %v; %d roles", err, roles(t, name))
	}
}

func TestMakeGroupFailsWithTheServer(t *testing.T) {
	if err := makeGroup(t.Context(), unreachable, "karukan_test_group_unreachable"); err == nil {
		t.Fatal("no error")
	}
}

// The service only adds rows: it reads and inserts, and may not update or
// delete (42501, insufficient_privilege). Its grants are the migrations'.
func TestTheServiceRoleOnlyAddsRows(t *testing.T) {
	service := Service(t, New(t))
	conn, err := pgx.Connect(t.Context(), service)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var id string
	if err := conn.QueryRow(t.Context(), "INSERT INTO workflows DEFAULT VALUES RETURNING id").Scan(&id); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var n int
	if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM workflows WHERE id = $1", id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("select: %d, %v", n, err)
	}
	for _, sql := range []string{"UPDATE workflows SET id = id", "DELETE FROM workflows", "TRUNCATE workflows"} {
		if _, err := conn.Exec(t.Context(), sql); sqlstate(err) != "42501" {
			t.Errorf("%s: %v, want insufficient_privilege", sql, err)
		}
	}
}

func TestTheServiceRoleIsDroppedBeforeItsDatabase(t *testing.T) {
	f := &fake{T: t}
	db := New(f)
	role := "karukan_test_svcrole_" + strings.ToLower(rand.Text())
	own(t, role)
	service := Service(f, db)
	if service == "" || !strings.Contains(service, role+":") || len(f.fatal) > 0 || roles(t, role) != 1 {
		t.Fatalf("Service() = %q, %v", service, f.fatal)
	}
	f.cleanUp()
	if roles(t, role) != 0 || databases(t, dbName(t, db)) != 0 || len(f.errors) > 0 {
		t.Fatalf("left behind: %v", f.errors)
	}
}

func TestServiceFailsTheTestWhenTheRoleCannotBeMade(t *testing.T) {
	f := &fake{T: t}
	if service := Service(f, unreachable); service != "" || len(f.fatal) != 1 || !strings.Contains(f.fatal[0], "create the service role") || len(f.cleanups) != 0 {
		t.Fatalf("Service() = %q, %v", service, f.fatal)
	}
}

func TestGrantRejectsAURLThatIsNoURL(t *testing.T) {
	if _, _, err := Grant(t.Context(), "postgres://a b:%zz@x"); err == nil {
		t.Fatal("no error")
	}
}

// connect connects to url, closing the connection when the test ends.
func connect(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// The service adds an idempotency key through requests, the partitioned
// parent: the row goes to a partition pg_partman made.
func TestTheServiceRoleAddsRequests(t *testing.T) {
	conn := connect(t, Service(t, New(t)))
	var partition string
	if err := conn.QueryRow(t.Context(), `INSERT INTO requests VALUES (uuidv7(), '\x00', '{}') RETURNING tableoid::regclass::text`).Scan(&partition); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if !strings.HasPrefix(partition, "requests_p") {
		t.Fatalf("the row went to %s", partition)
	}
	if _, err := conn.Exec(t.Context(), "DELETE FROM requests"); sqlstate(err) != "42501" {
		t.Fatalf("delete: %v, want insufficient_privilege", err)
	}
}

// The service may read which migrations ran, not record one.
func TestTheServiceRoleCannotRecordAMigration(t *testing.T) {
	conn := connect(t, Service(t, New(t)))
	var n int
	if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM schema_migrations").Scan(&n); err != nil || n == 0 {
		t.Fatalf("select: %d, %v", n, err)
	}
	if _, err := conn.Exec(t.Context(), "INSERT INTO schema_migrations VALUES ('99999999999999')"); sqlstate(err) != "42501" {
		t.Fatalf("insert: %v, want insufficient_privilege", err)
	}
}

// A table the migrating role makes later in public, as a later migration or
// pg_partman's maintenance does, gets the same grants (default privileges).
func TestTheServiceRoleGetsTheTablesMadeLater(t *testing.T) {
	db := New(t)
	if err := exec1(t.Context(), db, "CREATE TABLE later (n int)"); err != nil {
		t.Fatal(err)
	}
	conn := connect(t, Service(t, db))
	if _, err := conn.Exec(t.Context(), "INSERT INTO later VALUES (1)"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var n int
	if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM later").Scan(&n); err != nil || n != 1 {
		t.Fatalf("select: %d, %v", n, err)
	}
	if _, err := conn.Exec(t.Context(), "UPDATE later SET n = 2"); sqlstate(err) != "42501" {
		t.Fatalf("update: %v, want insufficient_privilege", err)
	}
}

// The oracle loads into a test's database, and the service's role reads it:
// a fresh database keeps every rule.
func TestTheOracleLoads(t *testing.T) {
	db := New(t)
	Oracle(t, db)
	conn := connect(t, Service(t, db))
	var n int
	if err := conn.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM violations(NULL)) + (SELECT count(*) FROM link_violations(NULL))
		+ (SELECT count(*) FROM doc_violations(NULL)) + (SELECT count(*) FROM unreachable_states()) + wip_count_global()`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the oracle: %d, %v", n, err)
	}
	f := &fake{T: t}
	if Oracle(f, db); len(f.fatal) != 1 || !strings.Contains(f.fatal[0], "load the oracle") {
		t.Fatalf("loading it twice: %v", f.fatal)
	}
}

// parallelFlags is a flag set with go test's test.parallel at value, given on
// the command line or not, and another flag that is given.
func parallelFlags(t *testing.T, value string, given bool) *flag.FlagSet {
	t.Helper()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.String("test.parallel", value, "")
	fs.Bool("test.v", false, "")
	args := []string{"-test.v"}
	if given {
		args = append(args, "-test.parallel="+value)
	}
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestLimitParallel(t *testing.T) {
	for _, tt := range []struct {
		value string
		given bool
		want  string
	}{
		{"14", false, strconv.Itoa(Parallel)}, // the default, one per CPU, lowered
		{"1", false, "1"},                     // a machine with fewer CPUs keeps its own
		{"14", true, "14"},                    // given on the command line, kept
		{"many", false, "many"},               // not a number, left alone
	} {
		fs := parallelFlags(t, tt.value, tt.given)
		LimitParallel(fs)
		if got := fs.Lookup("test.parallel").Value.String(); got != tt.want {
			t.Errorf("LimitParallel(%s, given %v): test.parallel = %s, want %s", tt.value, tt.given, got, tt.want)
		}
	}
	// A flag set without test.parallel is left as it is.
	fs := flag.NewFlagSet("other", flag.ContinueOnError)
	LimitParallel(fs)
	if fs.Lookup("test.parallel") != nil {
		t.Fatal("LimitParallel made a test.parallel flag")
	}
}

// New fails a test whose package's TestMain did not call LimitParallel: its
// tests would take more of the server the more CPUs the machine has.
func TestNewNeedsLimitParallel(t *testing.T) {
	limited.Store(false)
	defer limited.Store(true)
	f := &fake{T: t}
	if url := New(f); url != "" || len(f.fatal) != 1 || !strings.HasPrefix(f.fatal[0], "dbtest.LimitParallel has not run") {
		t.Fatalf("New() = %q, failures %q", url, f.fatal)
	}
	if len(f.cleanups) != 0 {
		t.Fatal("New made a database without LimitParallel")
	}
}
