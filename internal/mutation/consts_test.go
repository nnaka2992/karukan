package mutation

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// sign is a package whose mutants gremlins 0.6.0 reports NOT COVERED at
// 4:17 (the const), 7:19 (the variable's initialiser), 12:9 and 14:9 (the
// switch's cases) even when a test calls Sign; 15:10 is in a block.
const sign = `package sign

// Limit is a constant expression.
const Limit = 2 * 3

// Twice is a package-level variable with an initializer.
var Twice = Limit * 2

// Sign is -1, 0 or 1.
func Sign(n int) int {
	switch {
	case n > 0:
		return 1
	case n < 0:
		return -1
	}
	return 0
}
`

// place is a line and a column, and whether it lies in a const declaration.
type place struct {
	line, column int
	want         bool
}

// checkPlaces checks inConst at every place of src.
func checkPlaces(t *testing.T, src string, places []place) {
	t.Helper()
	s, err := parseSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range places {
		if got, err := s.inConst(p.line, p.column); err != nil || got != p.want {
			t.Errorf("inConst(%d, %d) = %v, %v; want %v", p.line, p.column, got, err, p.want)
		}
	}
}

func TestSignOnlyTheConstPasses(t *testing.T) {
	checkPlaces(t, sign, []place{
		{4, 17, true},   // const Limit = 2 * 3
		{7, 19, false},  // var Twice = Limit * 2
		{12, 9, false},  // case n > 0
		{14, 9, false},  // case n < 0
		{15, 10, false}, // return -1
	})
}

func TestInConstSpansTheWholeDeclaration(t *testing.T) {
	checkPlaces(t, "package p\n\nconst (\n\ta = 1 + 2\n\tb = 3\n)\n\nfunc f() int {\n\tconst c = 4 * 5\n\treturn c - 1\n}", []place{
		{3, 1, true},    // the const keyword itself
		{3, 8, true},    // the newline after "const ("
		{4, 8, true},    // 1 + 2
		{6, 1, true},    // the closing parenthesis
		{6, 2, false},   // the newline after it, past the declaration's end
		{2, 1, false},   // the empty line before
		{9, 14, true},   // a const in a function
		{10, 11, false}, // c - 1, the last line, which has no newline
		{1, 1, false},   // package
	})
}

func TestInConstRejectsPlacesTheFileDoesNotHave(t *testing.T) {
	// Lines: "package p\n" (1), "const a = 1\n" (2), "var b = 2" (3, no newline).
	src := "package p\nconst a = 1\nvar b = 2"
	s, err := parseSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []place{{0, 1, false}, {-1, 1, false}, {4, 1, false}, {1, 0, false}, {1, 11, false}, {2, 13, false}, {3, 10, false}} {
		if got, err := s.inConst(p.line, p.column); err == nil {
			t.Errorf("inConst(%d, %d) = %v, want an error", p.line, p.column, got)
		}
	}
	// The last places of each line: its newline (outside the one-line const),
	// or the last line's last byte.
	checkPlaces(t, src, []place{{1, 10, false}, {2, 11, true}, {2, 12, false}, {3, 9, false}})
}

func TestParseSourceRejectsWhatIsNotGo(t *testing.T) {
	if _, err := parseSource([]byte("package p\nfunc (")); err == nil {
		t.Fatal("parseSource read a file that is not Go")
	}
}

func TestParsePosition(t *testing.T) {
	file, line, column, err := parsePosition("internal/a/a.go:12:9")
	if err != nil || file != "internal/a/a.go" || line != 12 || column != 9 {
		t.Fatalf("parsePosition = %q, %d, %d, %v", file, line, column, err)
	}
	if file, _, _, err := parsePosition("a:b.go:1:1"); err != nil || file != "a:b.go" {
		t.Fatalf("parsePosition(a:b.go:1:1) = %q, %v", file, err)
	}
	for _, tt := range []struct{ p, want string }{
		{"a.go:1:x", `position "a.go:1:x": "x" is not a line or column`},
		{"a.go:0:1", `position "a.go:0:1": not file:line:column`},
		{"a.go", `position "a.go": not file:line:column`},
		{"", `position "": not file:line:column`},
		{"a.go:1", `position "a.go:1": not file:line:column`},
		{":1:1", `position ":1:1": not file:line:column`},
		{"a.go:1:0", `position "a.go:1:0": "0" is not a line or column`},
		{"a.go:-1:1", `position "a.go:-1:1": not file:line:column`},
		{"a.go:1:", `position "a.go:1:": "" is not a line or column`},
	} {
		if _, _, _, err := parsePosition(tt.p); err == nil || err.Error() != tt.want {
			t.Errorf("parsePosition(%q) error = %v, want %q", tt.p, err, tt.want)
		}
	}
}

// lastNumber takes a colon at the very start: what is before it is empty.
func TestLastNumberAtTheStart(t *testing.T) {
	if head, n, err := lastNumber(":5"); err != nil || head != "" || n != 5 {
		t.Fatalf(`lastNumber(":5") = %q, %d, %v`, head, n, err)
	}
}

// module reads the files of a module with the sign package and a file that is
// not Go, counting the reads.
func module(reads map[string]int) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		reads[name]++
		switch name {
		case "internal/sign/sign.go":
			return []byte(sign), nil
		case "bad.go":
			return []byte("package"), nil
		default:
			return nil, errors.New("no such file")
		}
	}
}

func TestConsts(t *testing.T) {
	reads := map[string]int{}
	positions := []string{"internal/sign/sign.go:12:9", "internal/sign/sign.go:4:17", "internal/sign/sign.go:7:19", "internal/sign/sign.go:4:17"}
	got, err := Consts(module(reads), positions)
	if want := map[string]bool{"internal/sign/sign.go:4:17": true}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Consts = %v, %v; want %v", got, err, want)
	}
	if reads["internal/sign/sign.go"] != 1 {
		t.Fatalf("read the file %d times, want once", reads["internal/sign/sign.go"])
	}
	if got, err := Consts(module(reads), nil); err != nil || len(got) != 0 {
		t.Fatalf("Consts(nothing) = %v, %v", got, err)
	}
}

func TestConstsFailsOnWhatItCannotPlace(t *testing.T) {
	for _, tt := range []struct{ position, want string }{
		{"sign.go", `position "sign.go"`},
		{"gone.go:1:1", "no such file"},
		{"bad.go:1:1", "bad.go: "},
		{"internal/sign/sign.go:99:1", "internal/sign/sign.go:99:1: no line 99"},
	} {
		got, err := Consts(module(map[string]int{}), []string{"internal/sign/sign.go:4:17", tt.position})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Consts(%s) = %v, %v; want an error with %q", tt.position, got, err, tt.want)
		}
	}
}
