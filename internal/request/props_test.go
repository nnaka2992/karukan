package request

import (
	"encoding/json"
	"flag"
	"math"
	"math/big"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"

	"github.com/nnaka2992/karukan/internal/idempotency"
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

// Every finite float64, as encoding/json writes it, is taken.
func TestFloatsAreTaken(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := rapid.Float64().Filter(func(f float64) bool { return !math.IsInf(f, 0) && !math.IsNaN(f) }).Draw(t, "float")
		s, _ := json.Marshal(f)
		if err := number(string(s)); err != nil {
			t.Fatalf("number(%s) = %v", s, err)
		}
	})
}

// numeric is 10^131072, the first value PostgreSQL's numeric does not hold.
var numeric = sync.OnceValue(func() *big.Rat {
	return new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(131072), nil))
})

// A number that is taken is short and numeric holds it: by exact
// arithmetic, its value is below 10^131072, it has at most 16383 digits
// after the decimal point, and its decimal text is at most 1000 characters.
func TestTakenNumbersAreShort(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		whole := rapid.StringMatching(`[1-9][0-9]{0,119}`).Draw(t, "whole")
		fraction := rapid.StringMatching(`[0-9]{0,20}`).Draw(t, "fraction")
		exp := rapid.IntRange(-1000, 1000).Draw(t, "exponent")
		s := whole + "." + fraction + "e" + strconv.Itoa(exp)
		if number(s) != nil {
			return
		}
		value, _ := new(big.Rat).SetString(s)
		scale := max(0, len(fraction)-exp)
		if text := value.FloatString(scale); value.Cmp(numeric()) >= 0 || scale > 16383 || len(text) > 1000 {
			t.Fatalf("number(%s) takes %d characters, scale %d", s, len(text), scale)
		}
	})
}

// value is a JSON value jsonb holds, as idempotency.Parse reads one.
func value(depth int) *rapid.Generator[any] {
	leaves := []*rapid.Generator[any]{
		rapid.Just[any](nil),
		rapid.Map(rapid.Bool(), func(b bool) any { return b }),
		rapid.Map(rapid.Int(), func(n int) any { return json.Number(strconv.Itoa(n)) }),
		rapid.Map(strs, func(s string) any { return s }),
	}
	if depth == 0 {
		return rapid.OneOf(leaves...)
	}
	return rapid.OneOf(append(leaves,
		rapid.Map(rapid.SliceOfN(value(depth-1), 0, 3), func(s []any) any { return s }),
		rapid.Map(rapid.MapOfN(strs, value(depth-1), 0, 3), func(m map[string]any) any { return m }),
	)...)
}

// strs are the strings jsonb holds: no U+0000.
var strs = rapid.StringOf(rapid.Rune().Filter(func(r rune) bool { return r != 0 }))

// A request written as JSON decodes to itself, and its canonical form is
// the body's.
func TestDecodeRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var want body
		if rapid.Bool().Draw(t, "named") {
			name := strs.Draw(t, "name")
			want.Name = &name
		}
		for i := range rapid.IntRange(0, 3).Draw(t, "documents") {
			content, _ := json.Marshal(value(2).Draw(t, "content"))
			want.Docs = append(want.Docs, Document{Ref: strconv.Itoa(i), SchemaID: strs.Draw(t, "schema"), Content: content})
		}
		raw, _ := json.Marshal(want)
		var got body
		canonical, err := Decode(raw, &got)
		if err != nil {
			t.Fatalf("Decode(%s): %v", raw, err)
		}
		if again, _ := idempotency.Canonical(raw); string(again) != string(canonical) {
			t.Fatalf("Decode(%s) = %s, the canonical form is %s", raw, canonical, again)
		}
		normalize(&want)
		normalize(&got)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Decode(%s) = %+v", raw, got)
		}
	})
}

// normalize writes the documents' contents canonically.
func normalize(b *body) {
	for i := range b.Docs {
		b.Docs[i].Content, _ = idempotency.Canonical(b.Docs[i].Content)
	}
	if len(b.Docs) == 0 {
		b.Docs = nil
	}
}

// A member whose name differs from a field's only in case is refused.
func TestDecodeRefusesANameInAnotherCase(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.SampledFrom([]string{"name", "documents"}).Draw(t, "member")
		upper := rapid.SliceOfNDistinct(rapid.IntRange(0, len(name)-1), 1, len(name), rapid.ID).Draw(t, "upper")
		other := []byte(name)
		for _, i := range upper {
			other[i] = strings.ToUpper(name[i : i+1])[0]
		}
		var b body
		if _, err := Decode([]byte(`{"`+string(other)+`": null}`), &b); !refused(err, "BAD_JSON", `has a member "`+string(other)+`"`) {
			t.Fatalf("Decode(%s) = %v", other, err)
		}
	})
}
