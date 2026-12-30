package dbtest

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nnaka2992/karukan/internal/consistency"
	"github.com/nnaka2992/karukan/internal/id"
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
	// The tables, requests a plain one, and no extension but PostgreSQL's own.
	var tables int
	var requests, extensions string
	err = conn.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename IN ('task_status', 'finished_states')),
		(SELECT relkind::text FROM pg_class WHERE oid = 'public.requests'::regclass),
		(SELECT string_agg(extname, ',') FROM pg_extension)`).Scan(&tables, &requests, &extensions)
	_ = conn.Close(t.Context())
	if err != nil || tables != 2 || requests != "r" || extensions != "plpgsql" {
		t.Fatalf("tables %d, requests of kind %s, extensions %s, %v", tables, requests, extensions, err)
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

// The tests run on the PostgreSQL the CI workflow names. Its image pins a
// digest, which is what is pulled, and tools/consistency reads only the tag
// next to it.
func TestTheServerIsCIs(t *testing.T) {
	workflow, err := os.ReadFile(filepath.Join(repository(t), "..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	pg := consistency.TestDBVersion(string(workflow))
	conn, err := pgx.Connect(t.Context(), New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var server string
	if err := conn.QueryRow(t.Context(), `SELECT split_part(current_setting('server_version'), ' ', 1)`).Scan(&server); err != nil {
		t.Fatal(err)
	}
	if server != pg {
		t.Fatalf("the server is PostgreSQL %s; ci.yml names %s", server, pg)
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

// The service adds an idempotency key, any string, which keeps the time it
// was stored; it may not delete one itself.
func TestTheServiceRoleAddsRequests(t *testing.T) {
	conn := connect(t, Service(t, New(t)))
	var age time.Duration
	if err := conn.QueryRow(t.Context(), `INSERT INTO requests (key, digest, response) VALUES ('any key ~', '\x00', '{}')
		RETURNING now() - created_at`).Scan(&age); err != nil || age != 0 {
		t.Fatalf("insert: %v, %v", age, err)
	}
	if _, err := conn.Exec(t.Context(), "DELETE FROM requests"); sqlstate(err) != "42501" {
		t.Fatalf("delete: %v, want insufficient_privilege", err)
	}
}

// delete_old_requests deletes the keys stored more than a day before now(),
// as the service may call it, and says how many it deleted.
func TestDeleteOldRequestsDeletesTheKeysOlderThanADay(t *testing.T) {
	conn := connect(t, Service(t, New(t)))
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// One transaction: now() is the same in every statement.
	if _, err := tx.Exec(t.Context(), `INSERT INTO requests (key, created_at, digest, response) VALUES
		('now', now(), '\x00', '{}'),
		('a day', now() - interval '1 day', '\x00', '{}'),
		('a day and a microsecond', now() - interval '1 day 1 microsecond', '\x00', '{}'),
		('a week', now() - interval '7 days', '\x00', '{}')`); err != nil {
		t.Fatal(err)
	}
	var deleted int64
	var left string
	if err := tx.QueryRow(t.Context(), "SELECT delete_old_requests()").Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), "SELECT string_agg(key, ',' ORDER BY key) FROM requests").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if deleted != 2 || left != "a day,now" {
		t.Fatalf("deleted %d, left %s", deleted, left)
	}
}

// delete_old_requests runs as its owner, with a search_path of its own, so
// a caller's schemas cannot stand in for what it calls; besides its owner,
// only karukan_service may execute it.
func TestDeleteOldRequestsIsLockedDown(t *testing.T) {
	conn := connect(t, New(t))
	var definer bool
	var config, executors string
	if err := conn.QueryRow(t.Context(), `SELECT p.prosecdef, array_to_string(p.proconfig, ';'),
		(SELECT string_agg(CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END, ',' ORDER BY 1)
		   FROM aclexplode(p.proacl) a WHERE a.privilege_type = 'EXECUTE' AND a.grantee <> p.proowner)
		FROM pg_proc p WHERE p.oid = 'public.delete_old_requests()'::regprocedure`).Scan(&definer, &config, &executors); err != nil {
		t.Fatal(err)
	}
	if !definer || config != "search_path=pg_catalog, pg_temp" || executors != group {
		t.Fatalf("SECURITY DEFINER %v, settings %q, executed by %q", definer, config, executors)
	}
}

// uuidAt is the smallest UUID whose first 48 bits are at's Unix time in
// milliseconds: the bound of a day's partition of requests, as pg_partman
// made them before 0006.
func uuidAt(at time.Time) string {
	ms := at.UnixMilli()
	return fmt.Sprintf("%08x-%04x-0000-0000-000000000000", ms>>16, ms&0xffff)
}

// migratedTo0005 is a new database that the repository's migrations up to
// 0005 migrated, dropped when the test ends.
func migratedTo0005(t *testing.T) string {
	t.Helper()
	before := t.TempDir()
	files, err := filepath.Glob(filepath.Join(repository(t), "000[1-5]_*.sql"))
	if err != nil || len(files) != 5 {
		t.Fatalf("the migrations up to 0005: %v, %v", files, err)
	}
	for _, f := range files {
		text, err := os.ReadFile(f)
		if err == nil {
			err = os.WriteFile(filepath.Join(before, filepath.Base(f)), text, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	db, drop, err := Create(t.Context(), os.Getenv("KARUKAN_TEST_DATABASE_URL"), before)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { report(t, "drop the test database", drop(context.Background())) })
	return db
}

// requestsByDay gives requests a partition for day and one for the next, as
// pg_partman did, and adds keys to both; it returns the rows as
// requestRows reads them after 0006.
func requestsByDay(t *testing.T, conn *pgx.Conn, day time.Time) []string {
	t.Helper()
	for i, name := range []string{"requests_by_day_1", "requests_by_day_2"} {
		if _, err := conn.Exec(t.Context(), fmt.Sprintf("CREATE TABLE %s PARTITION OF requests FOR VALUES FROM ('%s') TO ('%s')",
			name, uuidAt(day.AddDate(0, 0, i)), uuidAt(day.AddDate(0, 0, i+1)))); err != nil {
			t.Fatal(err)
		}
	}
	var rows []string
	for i, at := range []time.Duration{time.Minute, 23*time.Hour + 999*time.Millisecond, 24 * time.Hour, 30*time.Hour + 7*time.Millisecond} {
		key, response := id.V7(day.Add(at)), fmt.Sprintf(`{"body": {"n": %d}, "status": 201}`, i)
		if _, err := conn.Exec(t.Context(), "INSERT INTO requests VALUES ($1, $2, $3)", key, []byte{byte(i)}, response); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, fmt.Sprintf("%s %s %x %s", key, day.Add(at).Format(time.RFC3339Nano), []byte{byte(i)}, response))
	}
	return rows
}

// requestRows are requests' rows, in the order of their keys.
func requestRows(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()
	rows, _ := conn.Query(t.Context(), "SELECT key, created_at, digest, response::text FROM requests ORDER BY key")
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var key, response string
		var at time.Time
		var digest []byte
		err := row.Scan(&key, &at, &digest, &response)
		return fmt.Sprintf("%s %s %x %s", key, at.UTC().Format(time.RFC3339Nano), digest, response), err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A database that 0001 to 0005 migrated with pg_partman has requests
// partitioned by day. 0006 copies every row into the plain table, each
// with the time its UUIDv7 key carries. The tests' PostgreSQL has no
// pg_partman, so this test makes the partitions.
func TestTheKeysOfARequestsByDayAreCopied(t *testing.T) {
	db := migratedTo0005(t)
	conn := connect(t, db)
	want := requestsByDay(t, conn, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC))
	target, _ := url.Parse(db) // Create made it
	if err := migrate(t.Context(), *target, repository(t)); err != nil {
		t.Fatal(err)
	}
	if got := requestRows(t, conn); !slices.Equal(got, want) {
		t.Fatalf("requests after 0006:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Only karukan_service may call delete_old_requests: not every role.
func TestDeleteOldRequestsIsTheServices(t *testing.T) {
	db, other := New(t), groupName(t)
	if err := exec1(t.Context(), db, "CREATE ROLE "+other+" NOLOGIN"); err != nil {
		t.Fatal(err)
	}
	conn := connect(t, db)
	if _, err := conn.Exec(t.Context(), "SET ROLE "+other); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), "SELECT delete_old_requests()"); sqlstate(err) != "42501" {
		t.Fatalf("call: %v, want insufficient_privilege", err)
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

// A table the migrating role makes later in public, as a later migration
// does, gets the same grants (default privileges).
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
		+ (SELECT count(*) FROM doc_violations(NULL)) + (SELECT count(*) FROM archive_violations(NULL)) + (SELECT count(*) FROM unreachable_states()) + wip_count_global()`).Scan(&n); err != nil || n != 0 {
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
