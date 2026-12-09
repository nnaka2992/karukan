package search

import (
	"errors"
	"flag"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/idempotency"
	"github.com/nnaka2992/karukan/internal/problem"
)

// TestMain bounds how many tests run at once (dbtest.Parallel), since they
// share the server with the other packages' tests.
func TestMain(m *testing.M) {
	flag.Parse()
	dbtest.LimitParallel(flag.CommandLine)
	os.Exit(m.Run())
}

// parse reads a query and a sort written as JSON ("" for none).
func parse(query, sort string) (*Search, error) {
	read := func(s string) any {
		if s == "" {
			return nil
		}
		v, err := idempotency.Parse([]byte(s))
		if err != nil {
			panic(err)
		}
		return v
	}
	return Parse(read(query), read(sort))
}

// nest wraps a field condition in n conditions made by wrap.
func nest(n int, wrap func(string) string) string {
	leaf := `{"field": "a", "eq": 1}`
	for range n {
		leaf = wrap(leaf)
	}
	return leaf
}

func not(c string) string { return `{"not": ` + c + `}` }

func elemMatch(c string) string { return `{"field": "a", "elem_match": ` + c + `}` }

func TestParseTakesTheConditions(t *testing.T) {
	const schema = `"01a25aed-0059-70a3-8279-4918f486404b"`
	const leaf = `{"field": "a", "eq": 1}`
	for _, query := range []string{
		nest(MaxDepth-1, not),
		nest(MaxDepth-1, elemMatch),
		`{"or": [` + strings.Repeat(leaf+`, `, MaxConditions-2) + leaf + `]}`,
		`{"field": "title", "eq": "x"}`,
		`{"field": "title", "eq": null}`,
		`{"field": "n", "eq": [1, {"a": 2}]}`,
		`{"field": "title", "contains": "x"}`,
		`{"field": "title", "exists": true}`,
		`{"field": "title", "string": {"gte": "a", "lt": "b"}}`,
		`{"field": "n", "number": {"gt": 1.5e3, "lte": -2}}`,
		`{"field": "due", "date": {"gte": "0001-01-01"}}`,
		`{"field": "due", "date-time": {"lt": "2026-06-10t09:00:00.5z"}}`,
		`{"field": "due", "date-time": {"gte": "2026-06-10T23:59:59+15:59", "lte": "2026-06-10T00:00:00-15:59"}}`,
		`{"field": "checks", "elem_match": {"and": [{"field": "state", "eq": "ng"}, {"not": {"field": "n", "exists": true}}]}}`,
		`{"and": [{"schema": ` + schema + `}, {"or": [{"not": {"same_document": {"schema": ` + schema + `}}}]}]}`,
		`{"same_document": {"same_document": {"field": "a", "eq": 1}}}`,
	} {
		if _, err := parse(query, ""); err != nil {
			t.Errorf("Parse(%s): %v", query, err)
		}
	}
}

func TestParseRefusesWhatIsNotACondition(t *testing.T) {
	deep := nest(MaxDepth, not)
	many := strings.Repeat(`{"field": "a", "eq": 1}, `, MaxConditions)
	for query, want := range map[string]string{
		`[]`:                        "query: a condition is an object",
		`{}`:                        "query: a condition has and, or",
		`{"and": [], "or": []}`:     "query: and is the condition's only member",
		`{"and": []}`:               "query.and: and is an array of at least one condition",
		`{"or": {}}`:                "query.or: or is an array",
		`{"and": [{"field": "a"}]}`: "query.and[0]: a field condition has field and one of",
		`{"field": "a", "eq": 1, "contains": "x"}`: "query: a field condition has field and one of",
		`{"field": "a", "like": "x"}`:              "query: a field condition has field and one of",
		`{"field": "", "eq": 1}`:                   "query.field: a field is a dot path",
		`{"field": 1, "eq": 1}`:                    "query.field: a field is a dot path",
		`{"schema": "x"}`:                          "query.schema: a content schema's id is a UUID",
		`{"schema": "01a25aed-0059-70a3-8279-4918f486404b", "field": "a"}`:                                       "query: schema is the condition's only member",
		`{"field": "a", "contains": ""}`:                                                                         "query.contains: contains is a string of at least one character",
		`{"field": "a", "contains": 1}`:                                                                          "query.contains: contains is a string",
		`{"field": "a", "exists": false}`:                                                                        "query.exists: exists is true",
		`{"field": "a", "number": {}}`:                                                                           "query.number: a range is an object",
		`{"field": "a", "number": 1}`:                                                                            "query.number: a range is an object",
		`{"field": "a", "number": {"gt": 1, "gte": 1}}`:                                                          "query.number: a range has at most one of gt and gte",
		`{"field": "a", "number": {"lt": 1, "lte": 1}}`:                                                          "query.number: a range has at most one of gt and gte",
		`{"field": "a", "number": {"gt": 1, "eq": 1}}`:                                                           "query.number: a range is an object",
		`{"field": "a", "number": {"gt": "1"}}`:                                                                  "query.number.gt: a number range's operand is a number",
		`{"field": "a", "string": {"gt": 1}}`:                                                                    "query.string.gt: a string range's operand is a string",
		`{"field": "a", "date": {"gt": "2026-02-30"}}`:                                                           `query.date.gt: "2026-02-30" is not a date`,
		`{"field": "a", "date": {"gt": "0000-01-01"}}`:                                                           `query.date.gt: "0000-01-01" is not a date`,
		`{"field": "a", "date": {"gt": "2026-06-10T00:00:00Z"}}`:                                                 "is not a date",
		`{"field": "a", "date-time": {"gt": "2026-06-10T09:00:00"}}`:                                             "is not a date-time",
		`{"field": "a", "date-time": {"gt": "today"}}`:                                                           "is not a date-time",
		`{"field": "a", "date-time": {"gt": "2026-06-10T09:00:00+16:00"}}`:                                       "is not a date-time",
		`{"field": "a", "date-time": {"gt": "2026-06-10T09:00:00-05:60"}}`:                                       "is not a date-time",
		`{"field": "a", "date-time": {"gt": "2026-06-10T23:59:60Z"}}`:                                            "is not a date-time",
		`{"field": "a", "elem_match": {"schema": "01a25aed-0059-70a3-8279-4918f486404b"}}`:                       "query.elem_match: a schema condition is not inside elem_match",
		`{"field": "a", "elem_match": {"same_document": {"field": "b", "eq": 1}}}`:                               "query.elem_match.same_document: same_document is not inside elem_match",
		`{"field": "a", "elem_match": {"field": "b", "elem_match": {"same_document": {"field": "c", "eq": 1}}}}`: "same_document is not inside elem_match",
		deep:                       "conditions nest at most 8 deep",
		nest(MaxDepth, elemMatch):  "conditions nest at most 8 deep",
		`{"or": [` + many + `{}]}`: "a query has at most 100 conditions",
	} {
		_, err := parse(query, "")
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != 400 || !strings.Contains(p.Detail, want) {
			t.Errorf("Parse(%s) = %v; want %q", query, err, want)
		}
	}
	for query, code := range map[string]string{`{"or": [` + many + `{}]}`: "TOO_MANY_CONDITIONS", `{}`: "BAD_SEARCH"} {
		if _, err := parse(query, ""); !strings.Contains(err.Error(), " "+code+": ") {
			t.Errorf("Parse(%.20s) = %v; want %s", query, err, code)
		}
	}
}

func TestParseReadsTheSort(t *testing.T) {
	s, err := parse("", `[{"field": "due", "date-time": "asc"}, {"field": "n", "number": "desc"}, {"field": "t", "string": "asc"}, {"field": "d", "date": "desc"}, {"field": "e", "number": "asc"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Sorted() || len(s.keys) != MaxSortKeys || s.keys[0].typ != typeDateTime || s.keys[0].desc || !s.keys[1].desc || s.keys[3].typ != typeDate {
		t.Fatalf("keys = %+v", s.keys)
	}
	if s, _ := parse("", "[]"); s.Sorted() {
		t.Fatal("an empty sort sorts")
	}
	for sort, want := range map[string]string{
		`{}`: "sort: a sort is an array",
		`[{"field": "a", "number": "asc"}, {"field": "a", "number": "asc"}, {"field": "a", "number": "asc"}, {"field": "a", "number": "asc"}, {"field": "a", "number": "asc"}, {"field": "a", "number": "asc"}]`: "at most 5 keys",
		`[1]`:                              "sort[0].field: a field is a dot path",
		`[{"field": "a"}]`:                 "sort[0]: a sort key has field and a type",
		`[{"field": "a", "number": "up"}]`: "sort[0]: a sort key has field and a type",
		`[{"field": "a", "number": "asc", "x": 1}]`:         "sort[0]: a sort key has field and a type",
		`[{"field": "a", "number": "asc"}, {"field": "."}]`: "sort[1].field",
	} {
		_, err := parse("", sort)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(sort %s) = %v; want %q", sort, err, want)
		}
	}
}

func TestDigestTellsSearchesApart(t *testing.T) {
	a, _ := parse(`{"field": "a", "eq": 1}`, "")
	b, _ := parse(`{"field": "a", "eq": 2}`, "")
	c, _ := parse(`{"field": "a", "eq": 1}`, `[{"field": "a", "number": "asc"}]`)
	again, _ := parse(`{"eq": 1, "field": "a"}`, "")
	digests := map[[8]byte]bool{a.Digest(): true, b.Digest(): true, c.Digest(): true, a.Digest("tasks"): true, a.Digest("tasks", "p"): true, a.Digest("tasksp"): true}
	if len(digests) != 6 {
		t.Fatalf("%d distinct digests of 6 searches", len(digests))
	}
	if again.Digest() != a.Digest() {
		t.Fatal("the same search has another digest")
	}
}

func TestParsePathReadsDotPaths(t *testing.T) {
	for s, want := range map[string]path{
		"title":          {{name: "title"}},
		"checks.0.state": {{name: "checks"}, {name: "0", position: true}, {name: "state"}},
		"a.01.123456789": {{name: "a"}, {name: "01"}, {name: "123456789", position: true}},
		"a.1234567890":   {{name: "a"}, {name: "1234567890"}},
		`a["b.c"].d`:     {{name: "a"}, {name: "b.c"}, {name: "d"}},
		`["1"]["x\"]y"]`: {{name: "1"}, {name: `x"]y`}},
		`[""].x`:         {{name: ""}, {name: "x"}},
		`["あ\n"]`:        {{name: "あ\n"}},
		"件名.担当":          {{name: "件名"}, {name: "担当"}},
		"a.0.1.2.3":      {{name: "a"}, {name: "0", position: true}, {name: "1", position: true}, {name: "2", position: true}, {name: "3", position: true}},
		strings.Repeat("a.", 31) + "a": func() path {
			p := make(path, 32)
			for i := range p {
				p[i] = segment{name: "a"}
			}
			return p
		}(),
	} {
		if got, err := parsePath(s); err != nil || !slices.Equal(got, want) {
			t.Errorf("parsePath(%q) = %+v, %v; want %+v", s, got, err, want)
		}
	}
	for _, s := range []string{"", ".", "a.", ".a", "a..b", "a[", `a["b`, `a["b"`, `a["b"]c`, `a[b]`, `a["\x"]`, "a]", `a"b`,
		`a.["b"]`, `["\u0000"]`, strings.Repeat("a.", 32) + "a", "a.0.1.2.3.4", `a["\`} {
		if p, err := parsePath(s); err == nil {
			t.Errorf("parsePath(%q) = %v", s, p)
		}
	}
}

func TestJSONPathsReadEachPositionBothWays(t *testing.T) {
	p, err := parsePath(`checks.1.a["b\"c\\d\u0001 e"].2`)
	if err != nil {
		t.Fatal(err)
	}
	got := p.jsonpaths(true)
	want := []string{
		`lax $."checks"."1"."a"."b\"c\\d\u0001 e"."2"[*]`,
		`lax $."checks"."1"."a"."b\"c\\d\u0001 e"[2][*]`,
		`lax $."checks"[1]."a"."b\"c\\d\u0001 e"."2"[*]`,
		`lax $."checks"[1]."a"."b\"c\\d\u0001 e"[2][*]`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("jsonpaths =\n%s", strings.Join(got, "\n"))
	}
	if got := p.jsonpaths(false); got[0] != strings.TrimSuffix(want[0], "[*]") {
		t.Fatalf("jsonpaths(false)[0] = %s", got[0])
	}
}

func TestArgsNumberThePlaceholders(t *testing.T) {
	a := &Args{}
	if a.Add("x") != "$1" || a.Add(2) != "$2" || len(a.Values()) != 2 || a.Values()[1] != 2 {
		t.Fatalf("Args = %v", a.Values())
	}
}

func TestWithoutQueryEveryRecordMatchesAndNoDocument(t *testing.T) {
	s, _ := parse("", "")
	a := &Args{}
	if s.Where(Target{"project_documents", "project_id"}, "x.id", a) != "true" || s.Matched("d", a) != "false" || len(a.Values()) != 0 {
		t.Fatal("an empty search reads something")
	}
	only, _ := parse(`{"not": {"field": "a", "exists": true}}`, "")
	if only.Matched("d", a) != "false" {
		t.Fatal("a document matched a condition under not")
	}
}
