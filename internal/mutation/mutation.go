// Package mutation picks what tools/mutation hands gremlins (the packages
// whose tests changed, and every other source to leave alone: gremlins
// mutates a whole module), runs it and judges its report: every mutant a test
// covers must be killed.
//
// The judging is here, not gremlins' --threshold-efficacy: gremlins 0.6.0
// reads that flag as a string and so ignores it (viper returns a float flag's
// value as text), and it fails an efficacy equal to the threshold, so 100
// could never pass.
package mutation

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Base is where a branch's changes are counted from: the base given, else
// main, else origin/main (a clone may have no local main).
func Base(given string, hasMain bool) string {
	if given != "" {
		return given
	}
	if hasMain {
		return "main"
	}
	return "origin/main"
}

// Packages are the directories, relative to the module's root and ending in
// "/" ("./" for the root), of the changed test files whose directory still
// exists; a Go test tests its whole package, so a deleted test file still
// picks its package (the tests left must kill what it killed). They are
// sorted, each once.
func Packages(changed []string, exists func(string) bool) []string {
	var dirs []string
	for _, file := range changed {
		if strings.HasSuffix(file, "_test.go") && exists(dirOf(file)) {
			dirs = append(dirs, dirOf(file))
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs)
}

// Excludes are gremlins' --exclude-files patterns: one for each source (a .go
// file that is not a test) outside packages.
func Excludes(sources, packages []string) []string {
	var patterns []string
	for _, file := range sources {
		if strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go") && !slices.Contains(packages, dirOf(file)) {
			patterns = append(patterns, "^"+regexp.QuoteMeta(file)+"$")
		}
	}
	return patterns
}

// Args are gremlins' arguments: time for the tests to kill each mutant
// (gremlins' default times most mutants out first), how many mutants are
// tested at once (Workers), the excluded sources left alone, and the
// machine-readable report written to output.
func Args(excludes []string, output string, workers int) []string {
	args := []string{"unleash", "--timeout-coefficient", "30", "--workers", strconv.Itoa(workers), "--output", output}
	for _, pattern := range excludes {
		args = append(args, "--exclude-files", pattern)
	}
	return append(args, ".")
}

// Env is gremlins' environment: environ, with tests that migrate a database
// told where the migrations are (gremlins tests a copy of the module outside
// the repository), and -count=1 -parallel=1 added to GOFLAGS. gremlins times
// each mutant against its first `go test` run, which Go's test cache can
// answer at once; the budget would then be too short and mutants would time
// out instead of being judged. -parallel=1 runs a package's tests one at a
// time, so a worker holds at most dbtest.TestConnections connections (Workers).
func Env(environ []string, migrations string) []string {
	flags := "-count=1 -parallel=1"
	env := make([]string, 0, len(environ)+2)
	for _, kv := range environ {
		if value, ok := strings.CutPrefix(kv, "GOFLAGS="); ok {
			flags = strings.TrimSpace(value + " " + flags)
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GOFLAGS="+flags, "KARUKAN_MIGRATIONS_DIR="+migrations)
}

// Workers is how many mutants gremlins tests at once: one per CPU, at most,
// and no more than the test server has room for. gremlins counts a test that
// fails as a kill, whatever made it fail, so a test the server refused a
// connection would hide a mutant that lived. Each worker runs a package's
// tests one at a time (Env), so it holds at most perWorker connections; free
// is how many the server takes beyond the ones in use and the ones it
// reserves (for superusers, and for pg_use_reserved_connections). An error
// when it has no room for one worker.
func Workers(cpus, free, perWorker int) (int, error) {
	w := min(cpus, free/perWorker)
	if w < 1 {
		return 0, fmt.Errorf("the test server has %d connections free; a gremlins worker needs %d", free, perWorker)
	}
	return w, nil
}

// report is the part of gremlins' --output report that is judged.
type report struct {
	Files []struct {
		Name      string `json:"file_name"`
		Mutations []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		} `json:"mutations"`
	} `json:"files"`
}

// Mutant is one mutant of gremlins' report.
type Mutant struct {
	// File is relative to the module's root.
	File         string
	Line, Column int
	Type, Status string
}

// Position is where the mutant is: file:line:column.
func (m Mutant) Position() string {
	return fmt.Sprintf("%s:%d:%d", m.File, m.Line, m.Column)
}

// String is the mutant's line in a verdict: file:line:column type status.
func (m Mutant) String() string {
	return m.Position() + " " + m.Type + " " + m.Status
}

// ParseReport reads gremlins' report: its mutants, in its order.
func ParseReport(data []byte) ([]Mutant, error) {
	var r report
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("gremlins' report: %w", err)
	}
	var mutants []Mutant
	for _, f := range r.Files {
		for _, m := range f.Mutations {
			mutants = append(mutants, Mutant{f.Name, m.Line, m.Column, m.Type, m.Status})
		}
	}
	return mutants, nil
}

// noResults is what gremlins prints, as a line of its own, when it made no
// mutant and so wrote no report.
const noResults = "No results to report."

// ReadReport reads the report gremlins wrote to path; output is what gremlins
// printed. No report is no mutant only when gremlins said so: gremlins 0.6.0
// also exits 0 without one when it is stopped (SIGTERM), and when it cannot
// write the file.
func ReadReport(read func(string) ([]byte, error), path, output string) ([]Mutant, error) {
	data, err := read(path)
	if errors.Is(err, fs.ErrNotExist) {
		if said(output) {
			return nil, nil
		}
		return nil, fmt.Errorf("gremlins wrote no report and did not say %q: %w", noResults, err)
	}
	if err != nil {
		return nil, err
	}
	return ParseReport(data)
}

// said reports whether output has noResults as a line of its own.
func said(output string) bool {
	for line := range strings.Lines(output) {
		if strings.TrimSpace(line) == noResults {
			return true
		}
	}
	return false
}

// Verdict is gremlins' report judged: the mutants that fail the gate and the
// ones that timed out, one line each: file:line:column type status.
type Verdict struct {
	Failed, TimedOut []string
}

// outcome is what one mutant's status means for the gate.
type outcome int

const (
	pass outcome = iota
	fail
	timedOut
)

// outcomeOf judges a mutant of file by its status (gremlins 0.6.0's
// mutator.Status names); inConst says whether it lies inside a const
// declaration. Killed and not viable (it did not compile) pass. Timed out
// passes, listed: a mutant that loops forever times out as it should (Judge
// fails it when the run killed nothing). Not covered passes only inside a
// const declaration in internal/: Go's coverage has no block for a constant,
// so no test can run its mutants, and the coverage check covers every
// statement of internal/. Any other mutant not covered may have run all the
// same (Go's coverage leaves a tagless switch's cases and a package-level
// variable's initialiser outside every block), so it fails; outside
// internal/ no check covers it. Lived fails, and so does any other status:
// runnable (never run), skipped (only with --diff) or one this gate does not
// know.
func outcomeOf(status, file string, inConst bool) outcome {
	switch status {
	case "KILLED", "NOT VIABLE":
		return pass
	case "TIMED OUT":
		return timedOut
	case "NOT COVERED":
		if strings.HasPrefix(file, "internal/") && inConst {
			return pass
		}
		return fail
	default:
		return fail
	}
}

// ConstCandidates are the positions to place (Consts): those of the mutants
// not covered in internal/, the only ones a const declaration lets pass.
func ConstCandidates(mutants []Mutant) []string {
	var positions []string
	for _, m := range mutants {
		if m.Status == "NOT COVERED" && strings.HasPrefix(m.File, "internal/") {
			positions = append(positions, m.Position())
		}
	}
	return positions
}

// Judge judges the mutants; consts are the positions inside a const
// declaration. A run that killed no mutant fails the ones that timed out: it
// tested nothing.
func Judge(mutants []Mutant, consts map[string]bool) Verdict {
	var v Verdict
	killed := false
	for _, m := range mutants {
		switch outcomeOf(m.Status, m.File, consts[m.Position()]) {
		case fail:
			v.Failed = append(v.Failed, m.String())
		case timedOut:
			v.TimedOut = append(v.TimedOut, m.String())
		case pass:
		}
		killed = killed || m.Status == "KILLED"
	}
	if !killed {
		v.Failed, v.TimedOut = append(v.Failed, v.TimedOut...), nil
	}
	return v
}

// dirOf is a file's directory, ending in "/" ("./" at the root).
func dirOf(file string) string {
	return path.Dir(file) + "/"
}
