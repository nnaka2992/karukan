package request

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nnaka2992/karukan/internal/problem"
)

// The numbers a request may hold. PostgreSQL's numeric takes far more (up
// to 10^131072), but such a number's text runs to thousands of digits, and
// comparing documents with it takes seconds. These bounds are well inside
// numeric's own: an exponent within ±(INT_MAX/2), at most 16383 digits after
// the decimal point, and a value below 10^131072.
const (
	maxDigits   = 100
	maxExponent = 400
)

// storable checks every value of tree (a JSON value as idempotency.Parse
// reads it). No string, nor a member's name, may hold U+0000, which jsonb
// refuses at the INSERT. Every number must be one that number takes.
func storable(tree any) error {
	switch v := tree.(type) {
	case string:
		return text(v)
	case json.Number:
		return number(string(v))
	case []any:
		return all(v)
	case map[string]any:
		return object(v)
	}
	return nil
}

func object(v map[string]any) error {
	for _, name := range slices.Sorted(maps.Keys(v)) {
		if err := text(name); err != nil {
			return err
		}
		if err := storable(v[name]); err != nil {
			return err
		}
	}
	return nil
}

func all(values []any) error {
	for _, v := range values {
		if err := storable(v); err != nil {
			return err
		}
	}
	return nil
}

func text(s string) error {
	if strings.ContainsRune(s, 0) {
		return problem.Invalid("BAD_JSON", "a string holds U+0000, which PostgreSQL's jsonb does not take")
	}
	return nil
}

// number checks a JSON number, as written. Its mantissa has at most
// maxDigits digits, its exponent is within ±maxExponent, and its value is
// within float64's range.
func number(s string) error {
	mantissa, exponent, scientific := strings.Cut(strings.ToLower(strings.TrimPrefix(s, "-")), "e")
	if scientific {
		exp, err := strconv.Atoi(exponent)
		if err != nil || exp > maxExponent || exp < -maxExponent {
			return outOfRange(s)
		}
	}
	if len(mantissa)-strings.Count(mantissa, ".") > maxDigits {
		return outOfRange(s)
	}
	if _, err := strconv.ParseFloat(s, 64); err != nil {
		return outOfRange(s)
	}
	return nil
}

func outOfRange(s string) error {
	return problem.Invalid("BAD_JSON", "the number %.40s is out of range: at most %d digits, an exponent within %d either way, and a value float64 holds",
		s, maxDigits, maxExponent)
}
