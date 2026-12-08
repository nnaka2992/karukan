package contentschema

import (
	"encoding/json"
	"flag"
	"os"
	"strconv"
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

// value is a JSON value.
func value(depth int) *rapid.Generator[any] {
	leaves := []*rapid.Generator[any]{
		rapid.Just[any](nil),
		rapid.Map(rapid.Bool(), func(b bool) any { return b }),
		rapid.Map(rapid.Int(), func(n int) any { return json.Number(strconv.Itoa(n)) }),
		rapid.Map(rapid.String(), func(s string) any { return s }),
	}
	if depth == 0 {
		return rapid.OneOf(leaves...)
	}
	return rapid.OneOf(append(leaves,
		rapid.Map(rapid.SliceOfN(value(depth-1), 0, 3), func(s []any) any { return s }),
		rapid.Map(rapid.MapOfN(rapid.String(), value(depth-1), 0, 3), func(m map[string]any) any { return m }),
	)...)
}

func marshal(t *rapid.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Any document is valid against true and {"const": itself}, and not
// against false and {"not": {"const": itself}}.
func TestSchemasDecideAsJSONSchemaSays(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		doc := marshal(t, value(2).Draw(t, "document"))
		for schema, valid := range map[string]bool{
			`true`:                           true,
			`false`:                          false,
			`{"const": ` + string(doc) + `}`: true,
			`{"not": {"const": ` + string(doc) + `}}`:  false,
			`{"enum": [` + string(doc) + `, "other"]}`: true,
		} {
			s, err := Compile([]byte(schema))
			if err != nil {
				t.Fatalf("Compile(%s): %v", schema, err)
			}
			if err := s.Validate(doc); (err == nil) != valid {
				t.Fatalf("Validate(%s) against %s = %v", doc, schema, err)
			}
		}
	})
}

// No string but the targets is a target.
func TestOnlyTheTargetsAreTargets(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.String().Draw(t, "target")
		want := false
		for _, target := range Targets() {
			want = want || s == target
		}
		if IsTarget(s) != want {
			t.Fatalf("IsTarget(%q) = %v", s, !want)
		}
	})
}
