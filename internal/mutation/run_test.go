package mutation

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// stub stands in for gremlins: it reads its standard input to the end (it
// hangs if gremlins is given an input it never closes), writes its
// arguments, working directory, GOFLAGS and migrations to $STUB_SEEN, prints
// $STUB_SAY, writes $STUB_REPORT (when set) where --output says, and exits
// $STUB_EXIT.
const stub = `#!/bin/sh
cat > /dev/null
{ printf '%s\n' "$@"; printf 'cwd=%s\nGOFLAGS=%s\nmigrations=%s\n' "$PWD" "$GOFLAGS" "$KARUKAN_MIGRATIONS_DIR"; } > "$STUB_SEEN"
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = --output ]; then out=$2; fi
  shift
done
printf '%s' "$STUB_SAY"
if [ -n "$STUB_REPORT" ]; then printf '%s' "$STUB_REPORT" > "$out"; fi
exit "${STUB_EXIT:-0}"
`

// stubbed is a module (the root package, internal/a mutated, internal/b), the
// stub, and a Run of it with env; what the stub printed goes to out.
func stubbed(t *testing.T, out *bytes.Buffer, env ...string) (Run, []string) {
	t.Helper()
	dir := t.TempDir()
	sources := []string{"main.go", "internal/a/a.go", "internal/a/a_test.go", "internal/b/b.go", "internal/b/b_test.go"}
	for _, f := range sources {
		if err := os.MkdirAll(filepath.Join(dir, "module", filepath.Dir(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "module", f), []byte("package x\n\nconst c = 2 * 3\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "gremlins"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	environ := Env(append([]string{"PATH=" + os.Getenv("PATH"), "GOFLAGS=-mod=mod", "STUB_SEEN=" + filepath.Join(dir, "seen")}, env...), "/repo/db/migrations")
	return Run{filepath.Join(dir, "gremlins"), filepath.Join(dir, "module"), environ, 3, out, &bytes.Buffer{}}, sources
}

// reportJSON is gremlins' report of one file's mutants, each with its status, at
// line i+1, column 1 (the first mutant on line 1, and so on).
func reportJSON(file string, statuses ...string) string {
	var b strings.Builder
	b.WriteString(`{"files":[{"file_name":"` + file + `","mutations":[`)
	for i, s := range statuses {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"type":"T","status":"` + s + `","line":` + strconv.Itoa(i+1) + `,"column":1}`)
	}
	b.WriteString("]}]}")
	return b.String()
}

func TestMutateRunsGremlinsInTheModule(t *testing.T) {
	var out bytes.Buffer
	r, sources := stubbed(t, &out, "STUB_SAY=Killed: 1\n", "STUB_REPORT="+reportJSON("internal/a/a.go", "KILLED"))
	v, err := Mutate(r, sources, []string{"internal/a/"})
	if err != nil || !reflect.DeepEqual(v, Verdict{}) {
		t.Fatalf("Mutate = %q, %v", v, err)
	}
	if out.String() != "Killed: 1\n" {
		t.Fatalf("printed %q", out.String())
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(r.Gremlins), "seen"))
	if err != nil {
		t.Fatal(err)
	}
	seen := strings.Split(strings.TrimSpace(string(data)), "\n")
	output := seen[6]
	want := []string{"unleash", "--timeout-coefficient", "30", "--workers", "3", "--output", output,
		"--exclude-files", `^main\.go$`, "--exclude-files", `^internal/b/b\.go$`, ".",
		"cwd=" + r.Dir, "GOFLAGS=-mod=mod -count=1 -parallel=1", "migrations=/repo/db/migrations"}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("gremlins ran as %q, want %q", seen, want)
	}
	// The report's directory is removed.
	if _, err := os.Stat(filepath.Dir(output)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the report's directory is left: %v", err)
	}
}

func TestMutateWithoutAReport(t *testing.T) {
	r, sources := stubbed(t, &bytes.Buffer{}, "STUB_SAY=Starting...\n")
	if v, err := Mutate(r, sources, []string{"internal/a/"}); err == nil || !strings.Contains(err.Error(), "gremlins wrote no report") {
		t.Fatalf("Mutate(no report, nothing said) = %q, %v; want an error", v, err)
	}
	for _, said := range []string{"Starting...\n\nNo results to report.\n", "No results to report.\n"} {
		r, sources := stubbed(t, &bytes.Buffer{}, "STUB_SAY="+said)
		if v, err := Mutate(r, sources, []string{"internal/a/"}); err != nil || !reflect.DeepEqual(v, Verdict{}) {
			t.Fatalf("Mutate(no report, %q) = %q, %v", said, v, err)
		}
	}
}

func TestMutateJudgesTheReport(t *testing.T) {
	// a.go's line 3 is a const; line 1 is the package clause.
	r, sources := stubbed(t, &bytes.Buffer{}, "STUB_REPORT="+reportJSON("internal/a/a.go", "NOT COVERED", "LIVED", "NOT COVERED", "TIMED OUT", "KILLED"))
	v, err := Mutate(r, sources, []string{"internal/a/"})
	want := Verdict{
		Failed:   []string{"internal/a/a.go:1:1 T NOT COVERED", "internal/a/a.go:2:1 T LIVED"},
		TimedOut: []string{"internal/a/a.go:4:1 T TIMED OUT"},
	}
	if err != nil || !reflect.DeepEqual(v, want) {
		t.Fatalf("Mutate = %q, %v; want %q", v, err, want)
	}
}

func TestMutateFails(t *testing.T) {
	for name, env := range map[string][]string{
		"gremlins fails":          {"STUB_EXIT=3", "STUB_REPORT=" + reportJSON("internal/a/a.go", "KILLED")},
		"the report is not JSON":  {"STUB_REPORT=Killed: 1"},
		"a position is not there": {"STUB_REPORT=" + `{"files":[{"file_name":"internal/a/a.go","mutations":[{"type":"T","status":"NOT COVERED","line":99,"column":1}]}]}`},
	} {
		r, sources := stubbed(t, &bytes.Buffer{}, env...)
		if v, err := Mutate(r, sources, []string{"internal/a/"}); err == nil {
			t.Errorf("%s: Mutate = %q, want an error", name, v)
		}
	}
	r, sources := stubbed(t, &bytes.Buffer{})
	r.Gremlins = filepath.Join(r.Dir, "no-gremlins")
	if _, err := Mutate(r, sources, []string{"internal/a/"}); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Mutate(no gremlins) error = %v", err)
	}
	var exit *exec.ExitError
	r, sources = stubbed(t, &bytes.Buffer{}, "STUB_EXIT=3")
	if _, err := Mutate(r, sources, []string{"internal/a/"}); !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("Mutate(exit 3) error = %v", err)
	}
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "gone"))
	if _, err := Mutate(r, sources, []string{"internal/a/"}); err == nil {
		t.Fatal("Mutate ran without a directory for the report")
	}
}
