package mutation

import (
	"errors"
	"io/fs"
	"reflect"
	"testing"
)

func TestPackages(t *testing.T) {
	changed := []string{
		"internal/a/a_test.go", "internal/a/b_test.go", "main_test.go",
		"internal/gone/gone_test.go", "internal/deleted/x_test.go", "internal/b/b.go", "README.md", "internal/c/c_test.go",
	}
	// internal/deleted/x_test.go was deleted but its package is still there;
	// internal/gone/ went away whole.
	exists := func(dir string) bool { return dir != "internal/gone/" }
	got := Packages(changed, exists)
	if want := []string{"./", "internal/a/", "internal/c/", "internal/deleted/"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Packages = %q, want %q", got, want)
	}
	if got := Packages([]string{"README.md"}, exists); got != nil {
		t.Fatalf("Packages without tests = %q", got)
	}
}

func TestExcludes(t *testing.T) {
	sources := []string{"main.go", "internal/a/a.go", "internal/a/a_test.go", "internal/a/sub/s.go", "internal/b/b.go", "go.mod"}
	got := Excludes(sources, []string{"internal/a/"})
	if want := []string{`^main\.go$`, `^internal/a/sub/s\.go$`, `^internal/b/b\.go$`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Excludes = %q, want %q", got, want)
	}
}

func TestArgs(t *testing.T) {
	got := Args([]string{`^main\.go$`}, "/r/report.json", 5)
	want := []string{"unleash", "--timeout-coefficient", "30", "--workers", "5", "--output", "/r/report.json", "--exclude-files", `^main\.go$`, "."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Args = %q, want %q", got, want)
	}
}

func TestBase(t *testing.T) {
	for _, tt := range []struct {
		given   string
		hasMain bool
		want    string
	}{
		{"feature", true, "feature"},
		{"feature", false, "feature"},
		{"", true, "main"},
		{"", false, "origin/main"},
	} {
		if got := Base(tt.given, tt.hasMain); got != tt.want {
			t.Errorf("Base(%q, %v) = %q, want %q", tt.given, tt.hasMain, got, tt.want)
		}
	}
}

func TestParseReport(t *testing.T) {
	data := []byte(`{"go_module":"m","files":[
		{"file_name":"internal/a/a.go","mutations":[
			{"type":"CONDITIONALS_BOUNDARY","status":"LIVED","line":4,"column":9},
			{"type":"CONDITIONALS_NEGATION","status":"KILLED","line":5,"column":2}]},
		{"file_name":"main.go","mutations":[{"type":"ARITHMETIC_BASE","status":"NOT COVERED","line":3,"column":4}]}]}`)
	got, err := ParseReport(data)
	want := []Mutant{
		{"internal/a/a.go", 4, 9, "CONDITIONALS_BOUNDARY", "LIVED"},
		{"internal/a/a.go", 5, 2, "CONDITIONALS_NEGATION", "KILLED"},
		{"main.go", 3, 4, "ARITHMETIC_BASE", "NOT COVERED"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseReport = %v, %v; want %v", got, err, want)
	}
	if got, err := ParseReport([]byte(`{"files":[]}`)); err != nil || got != nil {
		t.Fatalf("ParseReport(no files) = %v, %v", got, err)
	}
	if _, err := ParseReport([]byte("Killed: 3")); err == nil {
		t.Fatal("ParseReport read text that is not a report")
	}
}

func TestMutantLines(t *testing.T) {
	m := Mutant{"internal/a/a.go", 12, 9, "CONDITIONALS_BOUNDARY", "NOT COVERED"}
	if m.Position() != "internal/a/a.go:12:9" || m.String() != "internal/a/a.go:12:9 CONDITIONALS_BOUNDARY NOT COVERED" {
		t.Fatalf("Position = %q, String = %q", m.Position(), m.String())
	}
}

func TestConstCandidates(t *testing.T) {
	got := ConstCandidates([]Mutant{
		{"internal/a/a.go", 4, 9, "T", "NOT COVERED"},
		{"internal/b/b.go", 7, 19, "T", "NOT COVERED"},
		{"internal/a/a.go", 5, 1, "T", "LIVED"},
		{"main.go", 1, 1, "T", "NOT COVERED"},
		{"internalx/a.go", 1, 1, "T", "NOT COVERED"},
	})
	if want := []string{"internal/a/a.go:4:9", "internal/b/b.go:7:19"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ConstCandidates = %q, want %q", got, want)
	}
}

func TestJudge(t *testing.T) {
	mutants := []Mutant{
		{"internal/a/a.go", 4, 9, "CONDITIONALS_BOUNDARY", "LIVED"},
		{"internal/a/a.go", 4, 9, "CONDITIONALS_NEGATION", "KILLED"},
		{"internal/a/a.go", 7, 2, "ARITHMETIC_BASE", "NOT COVERED"},
		{"internal/a/a.go", 12, 9, "ARITHMETIC_BASE", "NOT COVERED"},
		{"internal/a/a.go", 8, 3, "INCREMENT_DECREMENT", "TIMED OUT"},
		{"internal/a/a.go", 9, 1, "INVERT_LOGICAL", "NOT VIABLE"},
		{"tools/x/main.go", 3, 4, "ARITHMETIC_BASE", "NOT COVERED"},
		{"internal/b/b.go", 1, 2, "INVERT_NEGATIVES", "RUNNABLE"},
		{"internal/b/b.go", 2, 2, "INVERT_NEGATIVES", "SKIPPED"},
		{"internal/b/b.go", 3, 2, "INVERT_NEGATIVES", "SOMETHING NEW"},
	}
	// 7:2 and the tool's 3:4 lie in a const; 12:9 does not.
	got := Judge(mutants, map[string]bool{"internal/a/a.go:7:2": true, "tools/x/main.go:3:4": true})
	want := Verdict{
		Failed: []string{
			"internal/a/a.go:4:9 CONDITIONALS_BOUNDARY LIVED",
			"internal/a/a.go:12:9 ARITHMETIC_BASE NOT COVERED",
			"tools/x/main.go:3:4 ARITHMETIC_BASE NOT COVERED",
			"internal/b/b.go:1:2 INVERT_NEGATIVES RUNNABLE",
			"internal/b/b.go:2:2 INVERT_NEGATIVES SKIPPED",
			"internal/b/b.go:3:2 INVERT_NEGATIVES SOMETHING NEW",
		},
		TimedOut: []string{"internal/a/a.go:8:3 INCREMENT_DECREMENT TIMED OUT"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Judge = %q, want %q", got, want)
	}
	if got := Judge(nil, nil); !reflect.DeepEqual(got, Verdict{}) {
		t.Fatalf("Judge(nothing) = %q", got)
	}
}

// The review's case: gremlins 0.6.0 reports a tagless switch's cases NOT
// COVERED even when a test calls Sign, as it does a constant.
func TestJudgeSign(t *testing.T) {
	limit := Mutant{"internal/sign/sign.go", 4, 17, "ARITHMETIC_BASE", "NOT COVERED"}
	positive := Mutant{"internal/sign/sign.go", 12, 9, "CONDITIONALS_BOUNDARY", "NOT COVERED"}
	negative := Mutant{"internal/sign/sign.go", 15, 10, "INVERT_NEGATIVES", "KILLED"}
	consts, err := Consts(func(string) ([]byte, error) { return []byte(sign), nil }, ConstCandidates([]Mutant{limit, positive}))
	if err != nil {
		t.Fatal(err)
	}
	if got := Judge([]Mutant{limit, positive, negative}, consts); !reflect.DeepEqual(got.Failed, []string{positive.String()}) {
		t.Fatalf("Judge(switch) failed %q, want only the case", got.Failed)
	}
	if got := Judge([]Mutant{limit, negative}, consts); got.Failed != nil {
		t.Fatalf("Judge(const) failed %q", got.Failed)
	}
}

// A run that killed nothing tested nothing: what timed out fails.
func TestJudgeFailsARunThatKilledNothing(t *testing.T) {
	timedOut := Mutant{"internal/a/a.go", 1, 1, "T", "TIMED OUT"}
	constant := Mutant{"internal/a/c.go", 1, 1, "T", "NOT COVERED"}
	consts := map[string]bool{constant.Position(): true}
	if got := Judge([]Mutant{timedOut, constant}, consts); !reflect.DeepEqual(got, Verdict{Failed: []string{timedOut.String()}}) {
		t.Fatalf("Judge(timed out, const) = %q", got)
	}
	killed := Mutant{"internal/a/a.go", 2, 1, "T", "KILLED"}
	if got := Judge([]Mutant{timedOut, killed}, nil); !reflect.DeepEqual(got, Verdict{TimedOut: []string{timedOut.String()}}) {
		t.Fatalf("Judge(timed out, killed) = %q", got)
	}
	if got := Judge([]Mutant{constant}, consts); !reflect.DeepEqual(got, Verdict{}) {
		t.Fatalf("Judge(const) = %q", got)
	}
}

// files reads a report, a file that is missing, and one that cannot be read.
func files(name string) ([]byte, error) {
	switch name {
	case "report.json":
		return []byte(`{"files":[{"file_name":"internal/a/a.go","mutations":[{"type":"T","status":"LIVED","line":1,"column":1}]}]}`), nil
	case "missing.json":
		return nil, fs.ErrNotExist
	default:
		return nil, errors.New("disk on fire")
	}
}

func TestReadReport(t *testing.T) {
	got, err := ReadReport(files, "report.json", "")
	if want := []Mutant{{"internal/a/a.go", 1, 1, "T", "LIVED"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadReport(report) = %v, %v", got, err)
	}
	if _, err := ReadReport(files, "other.json", "No results to report.\n"); err == nil || err.Error() != "disk on fire" {
		t.Fatalf("ReadReport(unreadable) error = %v", err)
	}
	if _, err := ReadReport(func(string) ([]byte, error) { return []byte("x"), nil }, "r", ""); err == nil {
		t.Fatal("ReadReport read text that is not a report")
	}
}

// gremlins writes no report when there was no mutant, and says so.
func TestReadReportWithoutMutants(t *testing.T) {
	for _, output := range []string{"Starting...\n\nNo results to report.\n", " No results to report. \r\n"} {
		if got, err := ReadReport(files, "missing.json", output); err != nil || got != nil {
			t.Fatalf("ReadReport(missing, %q) = %v, %v", output, got, err)
		}
	}
}

// Stopped (SIGTERM) or unable to write the file, gremlins 0.6.0 exits 0
// without a report all the same, and does not say it had no mutant.
func TestReadReportWithoutAReport(t *testing.T) {
	for _, output := range []string{"", "Starting...\n", "Mutants: No results to report.\n", "No results to report\n"} {
		_, err := ReadReport(files, "missing.json", output)
		if !errors.Is(err, fs.ErrNotExist) || err.Error() != `gremlins wrote no report and did not say "No results to report.": file does not exist` {
			t.Fatalf("ReadReport(missing, %q) error = %v", output, err)
		}
	}
}

func TestWorkers(t *testing.T) {
	for _, tt := range []struct{ cpus, free, perWorker, want int }{
		{8, 97, 17, 5},   // PostgreSQL's default 100, 3 kept for superusers: room for 5
		{8, 1000, 17, 8}, // room for more than the CPUs: one per CPU
		{8, 17, 17, 1},   // room for exactly one
		{8, 136, 17, 8},  // room for exactly the CPUs
	} {
		if got, err := Workers(tt.cpus, tt.free, tt.perWorker); err != nil || got != tt.want {
			t.Errorf("Workers(%d, %d, %d) = %d, %v; want %d", tt.cpus, tt.free, tt.perWorker, got, err, tt.want)
		}
	}
	if _, err := Workers(8, 16, 17); err == nil || err.Error() != "the test server has 16 connections free; a gremlins worker needs 17" {
		t.Fatalf("Workers(no room) error = %v", err)
	}
}

func TestEnv(t *testing.T) {
	got := Env([]string{"HOME=/h", "GOFLAGS=-mod=mod", "PATH=/bin"}, "/repo/db/migrations")
	want := []string{"HOME=/h", "PATH=/bin", "GOFLAGS=-mod=mod -count=1 -parallel=1", "KARUKAN_MIGRATIONS_DIR=/repo/db/migrations"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Env = %q, want %q", got, want)
	}
	got = Env([]string{"HOME=/h"}, "/m")
	if want := []string{"HOME=/h", "GOFLAGS=-count=1 -parallel=1", "KARUKAN_MIGRATIONS_DIR=/m"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Env without GOFLAGS = %q, want %q", got, want)
	}
}
