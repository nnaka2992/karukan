// Command mutation mutation-tests the packages whose tests changed since
// where the branch left base (default main, or origin/main without a local
// main), the uncommitted and untracked files included, with gremlins:
// internal/mutation picks the packages and the excludes, runs gremlins and
// judges its report. Every mutant a test covers must be killed; the ones that
// timed out are listed.
//
// Usage: go run ./tools/mutation [base]
package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/mutation"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if err := os.Chdir(root[0]); err != nil {
		return err
	}
	given := ""
	if len(os.Args) > 1 {
		given = os.Args[1]
	}
	changed, err := changedFiles(mutation.Base(given, hasBranch("main")))
	if err != nil {
		return err
	}
	packages := mutation.Packages(changed, func(file string) bool {
		_, err := os.Stat(file)
		return err == nil
	})
	if len(packages) == 0 {
		fmt.Println("No changed tests.")
		return nil
	}
	return mutate(root[0], packages)
}

// mutate runs gremlins on packages and fails when a mutant was not killed.
func mutate(root string, packages []string) error {
	sources, err := goFiles()
	if err != nil {
		return err
	}
	n, err := workers()
	if err != nil {
		return err
	}
	fmt.Printf("Mutating %s, %d at once\n", strings.Join(packages, ", "), n)
	verdict, err := mutation.Mutate(mutation.Run{
		Gremlins: "gremlins",
		Dir:      root,
		Env:      mutation.Env(os.Environ(), filepath.Join(root, "db", "migrations")),
		Workers:  n,
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
	}, sources, packages)
	if err != nil {
		return err
	}
	if len(verdict.TimedOut) > 0 {
		fmt.Printf("Timed out (passed):\n%s\n", strings.Join(verdict.TimedOut, "\n"))
	}
	if len(verdict.Failed) > 0 {
		return fmt.Errorf("mutants not killed:\n%s", strings.Join(verdict.Failed, "\n"))
	}
	return nil
}

// workers is how many mutants gremlins tests at once (mutation.Workers): as
// many as the test server (KARUKAN_TEST_DATABASE_URL) has room for, at most
// one per CPU. Without a server, one per CPU: the tests that need it fail
// before any mutant is made.
func workers() (int, error) {
	url := os.Getenv("KARUKAN_TEST_DATABASE_URL")
	if url == "" {
		return runtime.NumCPU(), nil
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return 0, fmt.Errorf("the test server: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var free int
	// The tests' service roles are not superusers, and do not have
	// pg_use_reserved_connections: neither kind of reserved slot is theirs.
	err = conn.QueryRow(ctx, `SELECT current_setting('max_connections')::int - current_setting('superuser_reserved_connections')::int
		- current_setting('reserved_connections')::int
		- (SELECT count(*)::int FROM pg_stat_activity WHERE backend_type = 'client backend')`).Scan(&free)
	if err != nil {
		return 0, fmt.Errorf("the test server: %w", err)
	}
	return mutation.Workers(runtime.NumCPU(), free, dbtest.TestConnections)
}

// hasBranch reports whether the repository has a local branch named name.
func hasBranch(name string) bool {
	return exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/"+name).Run() == nil
}

// changedFiles are the files changed since where HEAD left base, and the
// untracked ones.
func changedFiles(base string) ([]string, error) {
	mergeBase, err := git("merge-base", base, "HEAD")
	if err != nil {
		return nil, err
	}
	diff, err := git("diff", "--name-only", mergeBase[0])
	if err != nil {
		return nil, err
	}
	untracked, err := git("ls-files", "--others", "--exclude-standard", "--full-name")
	if err != nil {
		return nil, err
	}
	return append(diff, untracked...), nil
}

// goFiles are the module's .go files, relative to its root.
func goFiles() ([]string, error) {
	var files []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (path == ".git" || path == "dist") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") {
			files = append(files, filepath.ToSlash(path))
		}
		return nil
	})
	return files, err
}

// git runs git and returns its output's lines.
func git(args ...string) ([]string, error) {
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	var lines []string
	for line := range strings.Lines(string(out)) {
		if line = strings.TrimSuffix(line, "\n"); line != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}
