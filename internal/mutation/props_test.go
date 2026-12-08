package mutation

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestMain fixes rapid's seed, so the properties check the same cases on
// every run (CI must not flake); -rapid.seed or RAPID_SEED picks another.
func TestMain(m *testing.M) {
	flag.Parse()
	if os.Getenv("RAPID_SEED") == "" && flag.Lookup("rapid.seed").Value.String() == "0" {
		_ = flag.Set("rapid.seed", "1")
	}
	os.Exit(m.Run())
}

// file is a path in a small tree: a few directories, sources and tests.
var file = rapid.Custom(func(t *rapid.T) string {
	dir := rapid.SampledFrom([]string{"", "internal/a/", "internal/a/sub/", "internal/b.c/"}).Draw(t, "dir")
	name := rapid.SampledFrom([]string{"x.go", "x_test.go", "y.go", "README.md"}).Draw(t, "name")
	return dir + name
})

// Every source (a walk lists each file once) is either in a mutated package
// or excluded by exactly its own pattern, never both.
func TestEverySourceIsMutatedOrExcluded(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		files := rapid.SliceOfDistinct(file, func(f string) string { return f }).Draw(t, "files")
		changed := rapid.SliceOf(file).Draw(t, "changed")
		packages := Packages(changed, func(string) bool { return true })
		excludes := Excludes(files, packages)
		for _, f := range slices.DeleteFunc(files, func(f string) bool { return !isSource(f) }) {
			mutated := slices.Contains(packages, dirOf(f))
			if n := matching(excludes, f); mutated == (n > 0) || n > 1 {
				t.Fatalf("%s: mutated %v, matched by %d patterns of %q", f, mutated, n, excludes)
			}
		}
	})
}

// matching is how many of patterns match file.
func matching(patterns []string, file string) int {
	n := 0
	for _, p := range patterns {
		if regexp.MustCompile(p).MatchString(file) {
			n++
		}
	}
	return n
}

// isSource: a .go file that is not a test.
func isSource(file string) bool {
	return strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go")
}

// A package is picked exactly when a changed test file's directory exists,
// whether or not the file itself does.
func TestPackagesPickExistingDirectories(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		changed := rapid.SliceOf(file).Draw(t, "changed")
		gone := rapid.SliceOf(rapid.SampledFrom([]string{"./", "internal/a/", "internal/a/sub/", "internal/b.c/"})).Draw(t, "gone")
		got := Packages(changed, func(dir string) bool { return !slices.Contains(gone, dir) })
		for _, f := range changed {
			if strings.HasSuffix(f, "_test.go") && !slices.Contains(gone, dirOf(f)) && !slices.Contains(got, dirOf(f)) {
				t.Fatalf("%s's package is not picked: %q", f, got)
			}
		}
		if i := slices.IndexFunc(got, func(dir string) bool { return slices.Contains(gone, dir) }); i >= 0 {
			t.Fatalf("picked %s, which no longer exists", got[i])
		}
	})
}

var mutantGen = rapid.Custom(func(t *rapid.T) Mutant {
	return Mutant{
		File:   rapid.SampledFrom([]string{"internal/a/a.go", "internal/b/sub/b.go", "main.go", "tools/x/main.go", "internalx/y.go"}).Draw(t, "file"),
		Line:   rapid.IntRange(1, 3).Draw(t, "line"),
		Column: rapid.IntRange(1, 3).Draw(t, "column"),
		Type:   rapid.SampledFrom([]string{"ARITHMETIC_BASE", "CONDITIONALS_NEGATION"}).Draw(t, "type"),
		Status: rapid.SampledFrom([]string{"KILLED", "NOT VIABLE", "TIMED OUT", "NOT COVERED", "LIVED", "RUNNABLE", "SKIPPED", "", "killed", "NEW"}).Draw(t, "status"),
	}
})

// expected is how a mutant should come out, written out case by case apart
// from outcomeOf: "fail", "timedOut" or "" (passed).
func expected(m Mutant, consts map[string]bool) string {
	switch {
	case m.Status == "TIMED OUT":
		return "timedOut"
	case m.Status == "KILLED" || m.Status == "NOT VIABLE":
		return ""
	case m.Status == "NOT COVERED" && strings.HasPrefix(m.File, "internal/") && consts[m.Position()]:
		return ""
	default:
		return "fail"
	}
}

// expectedVerdict is the verdict on mutants, written out apart from Judge.
func expectedVerdict(mutants []Mutant, consts map[string]bool) Verdict {
	var want Verdict
	killed := false
	for _, m := range mutants {
		switch expected(m, consts) {
		case "fail":
			want.Failed = append(want.Failed, m.String())
		case "timedOut":
			want.TimedOut = append(want.TimedOut, m.String())
		}
		killed = killed || m.Status == "KILLED"
	}
	if !killed {
		want.Failed, want.TimedOut = append(want.Failed, want.TimedOut...), nil
	}
	return want
}

// Every mutant is failed, listed as timed out or passed, once and in order:
// failed are exactly the lived ones, the ones not covered outside a const in
// internal/ and every status the gate does not know, and, when the run killed
// nothing, the ones that timed out.
func TestJudgeSortsEveryMutant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		mutants := rapid.SliceOf(mutantGen).Draw(t, "mutants")
		consts := map[string]bool{}
		for _, m := range rapid.SliceOf(mutantGen).Draw(t, "inConst") {
			consts[m.Position()] = true
		}
		if got, want := Judge(mutants, consts), expectedVerdict(mutants, consts); !reflect.DeepEqual(got, want) {
			t.Fatalf("Judge(%v) = %q, want %q", mutants, got, want)
		}
	})
}

// gremlins' report reads back as the mutants written into it.
func TestParseReportRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		mutants := rapid.SliceOf(mutantGen).Draw(t, "mutants")
		type entry struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		}
		type fileEntry struct {
			Name      string  `json:"file_name"`
			Mutations []entry `json:"mutations"`
		}
		files := make([]fileEntry, len(mutants))
		for i, m := range mutants {
			files[i] = fileEntry{m.File, []entry{{m.Type, m.Status, m.Line, m.Column}}}
		}
		data, err := json.Marshal(map[string]any{"files": files})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ParseReport(data); err != nil || !slices.Equal(got, mutants) {
			t.Fatalf("ParseReport = %v, %v; want %v", got, err, mutants)
		}
	})
}

// decl is one generated declaration with an operator in its expression: a
// const or a var, alone or in parentheses, at the package's level or in a
// function.
type decl struct {
	isConst, grouped, inFunc bool
}

var declGen = rapid.Custom(func(t *rapid.T) decl {
	return decl{rapid.Bool().Draw(t, "const"), rapid.Bool().Draw(t, "grouped"), rapid.Bool().Draw(t, "inFunc")}
})

// lines are the i-th declaration's lines.
func (d decl) lines(i int) []string {
	keyword := map[bool]string{false: "var", true: "const"}[d.isConst]
	spec := fmt.Sprintf("x%d = %d + 1", i, i)
	block := []string{keyword + " " + spec}
	if d.grouped {
		block = []string{keyword + " (", "\t" + spec, ")"}
	}
	if !d.inFunc {
		return block
	}
	body := []string{fmt.Sprintf("func f%d() {", i)}
	for _, line := range block {
		body = append(body, "\t"+line)
	}
	return append(body, "}")
}

// goSource is a file of decls, an empty line after each, and where each
// one's operator is: its line and column.
func goSource(decls []decl) (string, [][2]int) {
	lines := []string{"package p", ""}
	var at [][2]int
	for i, d := range decls {
		for _, line := range d.lines(i) {
			if column := strings.Index(line, "+"); column >= 0 {
				at = append(at, [2]int{len(lines) + 1, column + 1})
			}
			lines = append(lines, line)
		}
		lines = append(lines, "")
	}
	return strings.Join(append(lines, "// end"), "\n"), at
}

// Every operator is inside a const declaration exactly when its declaration
// is a const, wherever it is and however it is written; the package clause
// and the empty line after it are in none.
func TestInConstIsTheDeclarationsKind(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		decls := rapid.SliceOf(declGen).Draw(t, "decls")
		src, at := goSource(decls)
		s, err := parseSource([]byte(src))
		if err != nil {
			t.Fatalf("%v\n%s", err, src)
		}
		want := []bool{false, false}
		places := [][2]int{{1, 1}, {2, 1}}
		for i, d := range decls {
			want, places = append(want, d.isConst), append(places, at[i])
		}
		for i, p := range places {
			if got, err := s.inConst(p[0], p[1]); err != nil || got != want[i] {
				t.Fatalf("inConst(%d, %d) = %v, %v; want %v\n%s", p[0], p[1], got, err, want[i], src)
			}
		}
	})
}

// A position written file:line:column reads back as itself, whatever the file
// is called, colons included.
func TestParsePositionRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		file := rapid.StringMatching(`[a-z/:.]{0,8}[a-z.]`).Draw(t, "file")
		line, column := rapid.IntRange(1, 1<<20).Draw(t, "line"), rapid.IntRange(1, 1<<20).Draw(t, "column")
		gotFile, gotLine, gotColumn, err := parsePosition(fmt.Sprintf("%s:%d:%d", file, line, column))
		if err != nil || gotFile != file || gotLine != line || gotColumn != column {
			t.Fatalf("parsePosition = %q, %d, %d, %v; want %q, %d, %d", gotFile, gotLine, gotColumn, err, file, line, column)
		}
	})
}

// Consts keeps exactly the positions inside a const declaration.
func TestConstsKeepsTheConsts(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		decls := rapid.SliceOfN(declGen, 1, 6).Draw(t, "decls")
		src, at := goSource(decls)
		picks := rapid.SliceOf(rapid.IntRange(0, len(decls)-1)).Draw(t, "picks")
		var positions []string
		want := map[string]bool{}
		for _, i := range picks {
			p := fmt.Sprintf("a.go:%d:%d", at[i][0], at[i][1])
			positions = append(positions, p)
			if decls[i].isConst {
				want[p] = true
			}
		}
		got, err := Consts(func(string) ([]byte, error) { return []byte(src), nil }, positions)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Consts(%q) = %v, %v; want %v\n%s", positions, got, err, want, src)
		}
	})
}

// gremlins' environment keeps every other variable, has GOFLAGS once with
// -count=1 after the flags it had, and the migrations last.
func TestEnvKeepsAndAdds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names := rapid.SliceOfDistinct(rapid.SampledFrom([]string{"A", "B", "GOFLAGS", "HOME", "PATH"}), func(s string) string { return s }).Draw(t, "names")
		var environ, others []string
		flags := ""
		for _, n := range names {
			value := rapid.StringMatching(`[a-z=-]{0,6}`).Draw(t, n)
			environ = append(environ, n+"="+value)
			if n == "GOFLAGS" {
				flags = value
			} else {
				others = append(others, n+"="+value)
			}
		}
		got := Env(environ, "/m")
		if !slices.Equal(got[:len(others)], others) {
			t.Fatalf("Env(%q) = %q: the other variables changed", environ, got)
		}
		want := []string{"GOFLAGS=" + strings.TrimSpace(flags+" -count=1 -parallel=1"), "KARUKAN_MIGRATIONS_DIR=/m"}
		if !slices.Equal(got[len(others):], want) {
			t.Fatalf("Env(%q) = %q, want it to end with %q", environ, got, want)
		}
	})
}
